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
	"errors"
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

// busyChannel reports whether a CLI has a channel that joins a running turn without cutting it — a hook's reply
// context (Claude, Codex, Grok) or a plugin steer (OpenCode) — so a daemon notice can reach a working agent there
// as a line naming sender and type, instead of being typed into the turn. Copilot has none: its mail waits for
// idle, as before. A notice is typed only for a person (chat.go), never for the daemon.
func busyChannel(kind string) bool {
	switch kind {
	case claude.Kind, codex.Kind, cursor.Kind, agy.Kind, opencode.Kind:
		return true
	}
	return false
}

// busyNoticeSubagent reports whether a hook payload is a subagent's. Claude and Codex name a subagent by
// `agent_id` alone (a main session under a named agent carries `agent_type` with no `agent_id`); Grok names
// one by `subagentType`/`agent_type`. Antigravity carries neither here: its foreign conversations decode to
// no events, and reportHook gives those no notice.
func busyNoticeSubagent(kind string, payload []byte) bool {
	var p struct {
		AgentID       string `json:"agent_id"`
		AgentType     string `json:"agent_type"`
		SubagentType  string `json:"subagentType"`
		SubagentSnake string `json:"subagent_type"`
	}
	if json.Unmarshal(payload, &p) != nil {
		return false
	}
	if kind == cursor.Kind {
		return p.SubagentType != "" || p.SubagentSnake != "" || p.AgentType != ""
	}
	return p.AgentID != ""
}

// busyNoticeState reports whether an agent's turn is running: only then is there work to join without cutting
// it. A limited agent gets no steer (prompting it would start a turn on the exhausted quota, which
// takesDoorbell exists to prevent), nor a starting one ahead of its first doorbell.
func busyNoticeState(s v1.AgentState) bool {
	return s == v1.AgentState_AGENT_STATE_WORKING || s == v1.AgentState_AGENT_STATE_UNKNOWN
}

// wantsNow reports whether a message deserves a busy notice: somebody is stopped on it, or it changes the work in
// hand. A `done` counts only from a read-only helper this agent started (its work is the caller's next step); the
// daemon's own infos count — `[mesh answers …]`, `[mesh permission …]`, and its notices that reach a working agent
// through the busy channel instead of being typed in (an overlap note, a checkpoint, a slow-reviewer nudge) — while
// other mail waits for idle.
func (d *Daemon) wantsNow(ctx context.Context, m *v1.Message) bool {
	if m.Quiet {
		return false
	}
	switch m.Type {
	case v1.MessageType_MESSAGE_TYPE_ANSWER, v1.MessageType_MESSAGE_TYPE_TASK,
		v1.MessageType_MESSAGE_TYPE_PLAN, v1.MessageType_MESSAGE_TYPE_FAILED:
		return true
	case v1.MessageType_MESSAGE_TYPE_QUESTION:
		// A question from another run waits for the idle doorbell: no mid-work notice.
		if m.From != nil && IsAgent(m.From.Class) && m.From.RunId != "" && m.From.RunId != m.RunId && !m.GetLateral() {
			return false
		}
		return true
	case v1.MessageType_MESSAGE_TYPE_INFO:
		body := m.Body
		if strings.HasPrefix(body, answersTag) || strings.HasPrefix(body, permissionTag) {
			return true
		}
		// The daemon's own notices, told in a working agent's turn through the busy channel (noticeInTurn) so no
		// tool call is cut. Only the daemon's own: a peer's text that happens to start the same is no notice.
		if m.From.GetId() == meshActor.Id {
			return strings.HasPrefix(body, overlapMark) || strings.HasPrefix(body, checkpointMark) ||
				strings.HasPrefix(body, sharedMark) || body == nudgeText || body == nudgePeerText
		}
		return false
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
// parallel tool calls give one line. Marks are pruned against all, the agent's full unread list, so a message
// another claim excluded (a doorbell in flight announced it) does not lose its count and get a second line early.
func (d *Daemon) claimBusyNotice(agentID string, msgs, all []*v1.Message, now time.Time) []*v1.Message {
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
	present := make(map[string]bool, len(all))
	for _, m := range all {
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

// releaseBusyNotice drops the marks a claim just made, for a delivery that certainly sent nothing.
func (d *Daemon) releaseBusyNotice(agentID string, claimed []*v1.Message) {
	d.rt.mu.Lock()
	defer d.rt.mu.Unlock()
	for _, m := range claimed {
		delete(d.rt.noticed[agentID], m.Id)
	}
}

// busyNotice gathers an agent's unread mail that wants a busy notice, claims the line for it and returns it (""
// when nothing is claimed, off, or every such message was already noticed). exclude holds messages a doorbell
// already in flight announced.
func (d *Daemon) busyNotice(ctx context.Context, a *v1.Agent, msgs []*v1.Message, exclude map[string]bool) (string, []*v1.Message) {
	on, err := d.Setting(d.store.Read(ctx), "delivery.busy_notice")
	if err != nil || on != true {
		return "", nil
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
		return "", nil
	}
	claimed := d.claimBusyNotice(a.Id, wanted, msgs, d.now())
	if len(claimed) == 0 {
		return "", nil
	}
	return busyNoticeLine(claimed), claimed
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
// and the turn is never interrupted as a fallback: at idle the doorbell rings as before. A plugin with no
// channel ready sent nothing (ErrControlNotReady), so its claim is released and the next pass tries again —
// SendControl checks the channel first and writes nothing until it is ready. The caller holds the agent's lock
// (deliver does).
func (d *Daemon) tryBusyNoticeOpenCode(ctx context.Context, a *v1.Agent, msgs []*v1.Message, rg *ring) {
	if a.Kind != opencode.Kind || !busyNoticeState(a.State) {
		return
	}
	line, claimed := d.busyNotice(ctx, a, msgs, ringExclude(rg))
	if line == "" {
		return
	}
	d.noteTyped(ctx, a.Id, line)
	if _, err := opencode.SendControl(ctx, d.agentEnv(a, ""), opencode.ControlCommand{Op: "steer", Text: line}); err != nil {
		if errors.Is(err, opencode.ErrControlNotReady) {
			d.releaseBusyNotice(a.Id, claimed)
		} else if ctx.Err() == nil {
			d.log.Debug("busy notice not steered into the turn", "agent", a.Name, "err", err)
		}
	}
}

// busyNoticeFromHook is the busy notice a hook carries back to its model, "" when the agent's turn is not
// running (the doorbell serves it there), the hook is a subagent's or a stale replay, or the agent's lock is held (a delivery
// or reopen is typing into it; the next tool call gets the line). The caller does not hold the agent's lock.
func (d *Daemon) busyNoticeFromHook(ctx context.Context, a *v1.Agent, payload []byte, fired time.Time) string {
	if busyNoticeSubagent(a.Kind, payload) || d.now().Sub(fired) > busyHookMaxAge {
		return ""
	}
	mu := d.agentLock(a.Id)
	if !mu.TryLock() {
		return ""
	}
	defer mu.Unlock()
	cur, err := d.store.Read(ctx).GetAgent(a.Id)
	if err != nil || !busyNoticeState(cur.State) {
		return ""
	}
	msgs, err := d.store.Read(ctx).Undelivered(a.Id)
	if err != nil {
		return ""
	}
	line, _ := d.busyNotice(ctx, cur, msgs, ringExclude(d.ringOf(a.Id)))
	return line
}
