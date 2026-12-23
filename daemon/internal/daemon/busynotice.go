package daemon

// A busy agent learns that an answer it waits on is waiting, without its turn being cut: one line, naming the
// sender and type only (never the body), within a tool call or two. The line never marks a message delivered or
// read: if the agent reads it, the idle doorbell never rings; if the line was lost or ignored, the doorbell rings
// as before. Channels: a hook's reply context (Claude Code, Codex and Grok Build at PostToolUse; Antigravity at
// PreInvocation, whose injectSteps is the shape its strict parser accepts), and OpenCode's plugin `steer`, which
// joins the running turn. Copilot has no channel: its mail waits for idle, as before.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/agy"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/codex"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/cursor"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
)

// busyNoticeRepeatAfter is how long an unread noticed message waits before one repeat line; after that, silence
// until it is read (a daemon restart forgets the marks and may give one extra line).
const busyNoticeRepeatAfter = 10 * time.Minute

// busyHookMaxAge skips a hook that fired longer ago than this: a spooled replay's reply is printed by nobody, so
// claiming its notice would use the line up unseen.
const busyHookMaxAge = 3 * time.Second

// noticeMark is one message's busy notices: how many lines claimed it, and when the last was.
type noticeMark struct {
	count int
	at    time.Time
}

// busyHookEvent reports whether a hook event carries the daemon's reply context to the model as a busy notice.
func busyHookEvent(kind, event string) bool {
	switch kind {
	case claude.Kind, codex.Kind, cursor.Kind:
		return event == "PostToolUse"
	case agy.Kind:
		return event == "PreInvocation"
	}
	return false
}

// busyNoticeSubagent reports whether a hook payload is a subagent's: the main session's tool calls carry no
// subagent identity (Claude and Codex name `agent_id`, Grok `subagentType`/`agent_type`), a subagent's do.
func busyNoticeSubagent(payload []byte) bool {
	var p struct {
		AgentID       string `json:"agent_id"`
		AgentType     string `json:"agent_type"`
		SubagentType  string `json:"subagentType"`
		SubagentSnake string `json:"subagent_type"`
	}
	if json.Unmarshal(payload, &p) != nil {
		return false
	}
	return p.AgentID != "" || p.AgentType != "" || p.SubagentType != "" || p.SubagentSnake != ""
}

// wantsNow reports whether a message deserves a busy notice: somebody is stopped on it, or it changes the work in
// hand. A `done` counts only from a read-only helper this agent started (its work is the caller's next step); the
// daemon's `[mesh answers …]` and `[mesh permission …]` infos count, other mail waits for idle.
func (d *Daemon) wantsNow(ctx context.Context, m *v1.Message) bool {
	if m.Quiet {
		return false
	}
	switch m.Type {
	case v1.MessageType_MESSAGE_TYPE_ANSWER, v1.MessageType_MESSAGE_TYPE_TASK,
		v1.MessageType_MESSAGE_TYPE_QUESTION, v1.MessageType_MESSAGE_TYPE_PLAN,
		v1.MessageType_MESSAGE_TYPE_FAILED:
		return true
	case v1.MessageType_MESSAGE_TYPE_INFO:
		body := m.Body
		return strings.HasPrefix(body, answersTag) || strings.HasPrefix(body, permissionTag)
	case v1.MessageType_MESSAGE_TYPE_DONE:
		if m.From.GetId() == "" || m.From.GetId() == m.ToId {
			return false
		}
		sender, err := d.store.Read(ctx).GetAgent(m.From.GetId())
		return err == nil && sender.ParentId == m.ToId && adapter.ReadOnly(sender.Role)
	}
	return false
}

// busyNoticeLine is the one line a busy agent is given: sender and type only, worded as a fact (an imperative in
// hook text can read as an injection to Claude).
func busyNoticeLine(msgs []*v1.Message) string {
	kind := func(m *v1.Message) string {
		s := strings.ToLower(strings.TrimPrefix(m.Type.String(), "MESSAGE_TYPE_")) + " from " + m.From.GetName()
		switch {
		case m.GetLateral():
			s += " (a sibling worker of your run)"
		case foreignMsg(m):
			s += " (another run, " + m.From.GetRunId() + ")"
		}
		return s
	}
	var list string
	if len(msgs) == 1 {
		list = kind(msgs[0]) + " is"
	} else {
		parts := make([]string, len(msgs))
		for i, m := range msgs {
			parts[i] = kind(m)
		}
		list = fmt.Sprintf("%d messages (%s) are", len(msgs), strings.Join(parts, ", "))
	}
	return "📬 [mesh] " + list + " waiting in your inbox. Nothing was stopped: `mesh inbox` reads it when your current step allows, then carry on."
}

// claimBusyNotice claims the line for msgs not already noticed (or due their one repeat), under rt.mu, so
// parallel tool calls give one line. Marks for messages no longer unread are dropped.
func (d *Daemon) claimBusyNotice(agentID string, msgs []*v1.Message, now time.Time) []*v1.Message {
	d.rt.mu.Lock()
	defer d.rt.mu.Unlock()
	if d.rt.noticed == nil {
		d.rt.noticed = map[string]map[string]noticeMark{}
	}
	marks := d.rt.noticed[agentID]
	if marks == nil {
		marks = map[string]noticeMark{}
		d.rt.noticed[agentID] = marks
	}
	present := make(map[string]bool, len(msgs))
	for _, m := range msgs {
		present[m.Id] = true
	}
	for id := range marks {
		if !present[id] {
			delete(marks, id)
		}
	}
	var claimed []*v1.Message
	for _, m := range msgs {
		mark, ok := marks[m.Id]
		if ok && (mark.count >= 2 || now.Sub(mark.at) < busyNoticeRepeatAfter) {
			continue
		}
		marks[m.Id] = noticeMark{count: mark.count + 1, at: now}
		claimed = append(claimed, m)
	}
	return claimed
}

// busyNotice gathers an agent's unread mail that wants a busy notice, claims the line for it and returns it (""
// when nothing is claimed, off, or every such message was already noticed). exclude holds messages a doorbell
// already in flight announced.
func (d *Daemon) busyNotice(ctx context.Context, a *v1.Agent, msgs []*v1.Message, exclude map[string]bool) string {
	on, err := d.Setting(d.store.Read(ctx), "delivery.busy_notice")
	if err != nil || on != true {
		return ""
	}
	var wanted []*v1.Message
	for _, m := range msgs {
		if exclude[m.Id] {
			continue
		}
		if d.wantsNow(ctx, m) {
			wanted = append(wanted, m)
		}
	}
	if len(wanted) == 0 {
		return ""
	}
	claimed := d.claimBusyNotice(a.Id, wanted, d.now())
	if len(claimed) == 0 {
		return ""
	}
	return busyNoticeLine(claimed)
}

// ringExclude is the set of messages a doorbell in flight already announced.
func ringExclude(rg *ring) map[string]bool {
	if rg == nil {
		return nil
	}
	out := make(map[string]bool, len(rg.msgIDs))
	for _, id := range rg.msgIDs {
		out[id] = true
	}
	return out
}

// tryBusyNoticeOpenCode steers the busy-notice line into a working OpenCode agent's turn through its plugin: the
// server joins it before the next model call and nothing is typed, so no draft is touched and the turn is not
// cut. A plugin that refuses or does not answer keeps the claim (it is not asked again for busyNoticeRepeatAfter),
// and the turn is never interrupted as a fallback: at idle the doorbell rings as before. The caller holds the
// agent's lock (deliver does).
func (d *Daemon) tryBusyNoticeOpenCode(ctx context.Context, a *v1.Agent, msgs []*v1.Message, rg *ring) {
	if a.Kind != opencode.Kind || takesDoorbell(a.State) {
		return
	}
	line := d.busyNotice(ctx, a, msgs, ringExclude(rg))
	if line == "" {
		return
	}
	if _, err := opencode.SendControl(ctx, d.agentEnv(a, ""), opencode.ControlCommand{Op: "steer", Text: line}); err != nil && ctx.Err() == nil {
		d.log.Debug("busy notice not steered into the turn", "agent", a.Name, "err", err)
	}
}

// busyNoticeFromHook is the busy notice a hook carries back to its model, "" when the agent is at its prompt (the
// doorbell serves it there), the hook is a subagent's or a stale replay, or the agent's lock is held (a delivery
// or reopen is typing into it; the next tool call gets the line). The caller does not hold the agent's lock.
func (d *Daemon) busyNoticeFromHook(ctx context.Context, a *v1.Agent, payload []byte, fired time.Time) string {
	if busyNoticeSubagent(payload) || d.now().Sub(fired) > busyHookMaxAge {
		return ""
	}
	mu := d.agentLock(a.Id)
	if !mu.TryLock() {
		return ""
	}
	defer mu.Unlock()
	cur, err := d.store.Read(ctx).GetAgent(a.Id)
	if err != nil || takesDoorbell(cur.State) {
		return ""
	}
	msgs, err := d.store.Read(ctx).Undelivered(a.Id)
	if err != nil {
		return ""
	}
	return d.busyNotice(ctx, cur, msgs, ringExclude(d.ringOf(a.Id)))
}
