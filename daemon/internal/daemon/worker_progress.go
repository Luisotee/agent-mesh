package daemon

// An agent that works long without progress: WORKING, with no edit, commit or message and many tool calls
// (repeated or not) for `accountability.progress_after` seconds. The first crossing sends it a `[mesh checkpoint]`
// info into its running turn (noticeInTurn) and tells its parent. A second window that passes the same way sends
// its parent/lead a loud `stuck` alert with minutes, calls, distinct files, its checkpoint answer or last words and
// model/CLI; the parent decides and may move a worker with `mesh switch` (meshd neither moves nor retires it), and
// a lead is reported to the user. Judged from the store, git and the transcript only, so it holds across a restart.

import (
	"context"
	"fmt"
	"strings"
	"time"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/agy"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/copilot"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// checkpointText is the daemon's checkpoint line and what the agent should do next, by role.
func checkpointText(a *v1.Agent, minutes, calls int) string {
	head := fmt.Sprintf("%s %d min of work, %d tool calls with no edit, commit or message.\n", checkpointMark, minutes, calls)
	switch {
	case a.Role == v1.AgentRole_AGENT_ROLE_ROOT:
		return head + "Send the user an `info` with what you have found and what is left (`mesh send user --type info`), " +
			"or delegate what is left to a worker; don't keep reading without acting. A second window like this is reported to the user."
	case a.Role == v1.AgentRole_AGENT_ROLE_ASKER:
		return head + "Send your answer now (`mesh send parent --type done --body @<file>`) with what you have, or an `info` saying " +
			"what you still must check and why; don't keep reading without answering. A second window like this alerts your parent, which decides what to do."
	case a.Role == v1.AgentRole_AGENT_ROLE_RESEARCHER:
		return head + "Send your findings now (`mesh send parent --type done --body @<file>`) with what you have, or an `info` saying " +
			"what you still must check and why; don't keep reading without reporting. A second window like this alerts your parent, which decides what to do."
	case a.Phase == v1.AgentPhase_AGENT_PHASE_PLANNING:
		return head + "Send the plan now (`mesh send parent --type plan --body @\"$(mesh dir)/plans/<your-name>.md\"`), or an `info` " +
			"saying what you still must read and why. Don't keep reading without acting: a second window like this alerts your parent, which decides whether to move you."
	default:
		return head + "Send your parent an `info` with your findings so far, what is left and how long it will take, or a `question` " +
			"if you are blocked; then edit and commit, or finish. Don't keep reading without acting: a second window like this alerts your parent, which decides whether to move you."
	}
}

// checkpointAgent sends a working agent with no progress a checkpoint inside its running turn and tells its parent
// once (kind `noprogress`). The checkpoint is a `[mesh ...]` line, so the episode measures from it afterwards.
func (d *Daemon) checkpointAgent(ctx context.Context, a *v1.Agent, w callWalk, quiet time.Duration) {
	minutes := int(quiet.Round(time.Minute) / time.Minute)
	if minutes < 1 {
		minutes = 1
	}
	text := checkpointText(a, minutes, w.progressCalls)
	tokens, hasTokens := d.sessionTokens(ctx, a)
	note := fmt.Sprintf("%s has gone %d min of work on %s/%s with no progress: %d tool calls with no edit, commit or message. "+
		"Sent a `[mesh checkpoint]` asking it to report or act.", a.Name, minutes, a.Kind, orDefaultModel(modelOf(a)), w.progressCalls)
	if hasTokens {
		note += " Session tokens: " + tokensShort(tokens) + "."
	}

	mu := d.agentLock(a.Id)
	mu.Lock()
	var told, stored *v1.Message
	err := d.store.Write(ctx, meshActor, "", func(tx *store.Tx) error {
		cur, err := tx.GetAgent(a.Id)
		if err != nil {
			return err
		}
		if !d.stuckCandidate(cur) {
			return nil
		}
		if stored, err = storeMessage(tx, cur, v1.MessageType_MESSAGE_TYPE_INFO, text); err != nil {
			return err
		}
		told, err = d.noteParentTx(tx, cur, "noprogress", note, true) // step 1: quiet (no doorbell)
		return err
	})
	mu.Unlock()
	if err != nil {
		if ctx.Err() == nil {
			d.log.Warn("checkpointing an agent with no progress", "agent", a.Id, "err", err)
		}
		return
	}
	if stored == nil {
		return
	}
	d.ringMsg(told)
	d.noticeInTurn(ctx, a, stored, true)
}

// noticeInTurn tells a stored daemon notice (an overlap note, a checkpoint, a slow-reviewer nudge) to a working
// agent without cutting its turn: the message stays in the inbox, and deliverSoon lets the busy channel tell the
// working agent it waits (busynotice.go) — a line naming sender and type only, never typed in — and lets the idle
// doorbell ring the whole body at the next prompt. Nothing is typed, so no tool call is cancelled and the notice
// is never recorded as the user's words. The one exception is a checkpoint to a CLI with no busy channel
// (Copilot): that agent has no other way to hear the checkpoint while it works, and a no-progress agent may never
// go idle, so it keeps the same-model reopen, which stops the turn and rings the checkpoint at the new prompt.
// escalate is set only by the checkpoint; the overlap note and the nudge never reopen.
func (d *Daemon) noticeInTurn(ctx context.Context, a *v1.Agent, msg *v1.Message, escalate bool) {
	if msg == nil {
		return
	}
	ring := func() {
		if ctx.Err() == nil {
			d.deliverSoon(a.Id)
		}
	}
	mu := d.agentLock(a.Id)
	mu.Lock()
	cur, err := d.store.Read(ctx).GetAgent(a.Id)
	if err != nil {
		mu.Unlock()
		ring()
		return
	}
	// A checkpoint to a CLI with no busy channel (Copilot) keeps the reopen: its agent has no other way to hear
	// the checkpoint while it works. It reopens only while the agent still works and no reopen is pending. Every
	// other notice is left to the busy channel and the idle doorbell: nothing is typed, so no tool call is cut
	// and the notice is never recorded as the user's words.
	if !escalate || busyChannel(cur.Kind) || cur.PendingReopen != nil ||
		(cur.State != v1.AgentState_AGENT_STATE_WORKING && cur.State != v1.AgentState_AGENT_STATE_UNKNOWN) {
		mu.Unlock()
		ring()
		return
	}
	err = d.store.Write(ctx, meshActor, "", func(tx *store.Tx) error {
		cur, err := tx.GetAgent(a.Id)
		if err != nil {
			return err
		}
		if cur.PendingReopen != nil || (cur.State != v1.AgentState_AGENT_STATE_WORKING && cur.State != v1.AgentState_AGENT_STATE_UNKNOWN) {
			return nil
		}
		if _, err := requestReopen(tx, cur, modelOf(cur), cur.Effort, cur.DenyEdits, stuckWhy, checkpointReopenReason); err != nil {
			return err
		}
		return tx.PutAgent(cur)
	})
	mu.Unlock()
	if err != nil && ctx.Err() == nil {
		d.log.Warn("reopening for a checkpoint", "agent", a.Name, "err", err)
	}
	ring()
}

// sessionTokens is the tokens the agent's session has used, from the CLI's per-session cost record: read for Claude,
// agy, OpenCode and Copilot; absent (false) for Codex, Cursor and when no record is found. It never fails a checkpoint.
func (d *Daemon) sessionTokens(ctx context.Context, a *v1.Agent) (int64, bool) {
	if a == nil || a.SessionId == "" {
		return 0, false
	}
	switch a.Kind {
	case claude.Kind:
		files := claudeSessionFiles(d.claudeProjectsDir(), a.SessionId, []string{a.Worktree, a.Repo})
		if len(files) == 0 {
			return 0, false
		}
		var total int64
		for _, p := range files {
			total += claudeSessionTokens(p)
		}
		return total, true
	case agy.Kind:
		calls := agy.ConversationCalls(d.agyConversationsDir(), a.SessionId)
		if len(calls) == 0 {
			return 0, false
		}
		var total int64
		for _, c := range calls {
			total += c.Input + c.Read + c.Output
		}
		return total, true
	case opencode.Kind:
		for _, p := range d.opencodeDBPathsForCost() {
			calls := opencode.SessionCalls(p, a.SessionId)
			if len(calls) == 0 {
				continue
			}
			var total int64
			for _, c := range calls {
				total += c.Input + c.Write + c.Read + c.Output
			}
			return total, true
		}
	case copilot.Kind:
		env := d.copilotEnvForCost()
		if env == nil {
			return 0, false
		}
		calls := copilot.SessionCalls(env, a.SessionId)
		if len(calls) == 0 {
			return 0, false
		}
		var total int64
		for _, c := range calls {
			total += c.Input + c.Read + c.Write + c.Output
		}
		return total, true
	}
	return 0, false
}

// claudeSessionTokens is the token count of a Claude session's transcript and its subagents' transcripts.
func claudeSessionTokens(path string) int64 {
	calls, _ := readClaudeCalls(path)
	var total int64
	for _, c := range calls {
		total += tokenTotal(c.input, c.w1, c.w5, c.output)
	}
	for _, sp := range subagentFiles(path) {
		total += claudeSessionTokens(sp)
	}
	return total
}

// stuckNoProgress is step 2 of the no-progress ladder, a second window after the checkpoint with no progress: the
// agent is not moved or retired automatically. A worker, asker or researcher's parent gets a loud `stuck` alert with
// the minutes, tool calls, distinct files, checkpoint answer (or last words) and model/CLI, and decides with
// `mesh switch --now` or `mesh retire`; a lead is reported to the user.
func (d *Daemon) stuckNoProgress(ctx context.Context, a *v1.Agent, w callWalk, quiet time.Duration, since time.Time) {
	minutes := int(quiet.Round(time.Minute) / time.Minute)
	if minutes < 1 {
		minutes = 1
	}
	loop := loopRead{calls: w.progressCalls, distinct: w.progressDistinct, why: "no progress since checkpoint"}
	if a.Role == v1.AgentRole_AGENT_ROLE_ROOT {
		d.noticeStuckRoot(ctx, a, loop, since)
		return
	}
	advice := "It looks stuck: judge from its transcript and, if it is, move it to the next model on its chain with `mesh switch " + a.Name +
		" --next --now` (`--now` stops its turn, which a plain switch waits for; on a named model, which has no chain, give `--model <id> --now`; `--kind <cli> --now` moves it to another CLI)."
	if a.Role == v1.AgentRole_AGENT_ROLE_ASKER || a.Role == v1.AgentRole_AGENT_ROLE_RESEARCHER {
		advice = "It looks stuck: judge from its transcript; it was not retired (retire it with `mesh retire <name>` if it will not finish)."
	}
	text := fmt.Sprintf("%s has gone %d min of work with no progress on %s/%s: %d tool calls, %d distinct files, no edit, commit or message since its checkpoint. It was not moved automatically. %s",
		a.Name, minutes, a.Kind, orDefaultModel(modelOf(a)), w.progressCalls, w.files, advice)
	if answer := d.checkpointAnswer(ctx, a, since); answer != "" {
		text += "\n\nIts checkpoint answer / last words:\n" + answer
	}
	d.alertStuck(ctx, a, loop, since, text)
}

// checkpointAnswer is what the agent sent after the checkpoint, or "" and its last assistant words when it sent no
// message since.
func (d *Daemon) checkpointAnswer(ctx context.Context, a *v1.Agent, since time.Time) string {
	if msgs, err := d.store.Read(ctx).RunMessages(a.RunId, "", -1); err == nil {
		var body string
		for _, m := range msgs {
			if m.From.GetId() == a.Id && m.CreatedAt != nil && !m.CreatedAt.AsTime().Before(since) && strings.TrimSpace(m.Body) != "" {
				body = strings.TrimSpace(m.Body)
			}
		}
		if body != "" {
			return body
		}
	}
	return d.partialAnswer(ctx, a)
}

// escalateStuck acts on an agent judged looping: a worker is moved as a loop would; an asker or researcher not in a
// collected ask sends its last words to its parent and is retired; a lead is reported to the user.
func (d *Daemon) escalateStuck(ctx context.Context, a *v1.Agent, loop loopRead, quiet time.Duration, since time.Time) {
	switch a.Role {
	case v1.AgentRole_AGENT_ROLE_ROOT:
		d.noticeStuckRoot(ctx, a, loop, since)
	case v1.AgentRole_AGENT_ROLE_ASKER, v1.AgentRole_AGENT_ROLE_RESEARCHER:
		d.retireStalledHelper(ctx, a, loop, quiet, since)
	default:
		d.moveStuck(ctx, a.Id, loop, quiet.Round(time.Minute))
	}
}

// retireStalledHelper sends a stalled asker's or researcher's last words to its parent as a `stuck` alert and
// retires it: it has no model chain to walk, and a follow-up ask resumes its conversation.
func (d *Daemon) retireStalledHelper(ctx context.Context, a *v1.Agent, loop loopRead, quiet time.Duration, since time.Time) {
	words := d.partialAnswer(ctx, a)
	mu := d.agentLock(a.Id)
	mu.Lock()
	var ring *v1.Message
	retired := false
	err := d.store.Write(ctx, meshActor, "", func(tx *store.Tx) error {
		cur, err := tx.GetAgent(a.Id)
		if err != nil {
			return err
		}
		if !d.stuckCandidate(cur) {
			return nil
		}
		text := fmt.Sprintf("%s has been %s for %s of work on %s/%s (%s) with no message, and is retired: ask it again (a follow-up resumes the conversation).",
			cur.Name, loopWhat(loop), quiet.Round(time.Minute), cur.Kind, orDefaultModel(modelOf(cur)), loop)
		if words != "" {
			text += "\n\nIts last words:\n" + words
		} else {
			text += " It had written nothing the daemon can read."
		}
		if ring, err = d.alertParentTx(tx, cur, "stuck", text, since, false); err != nil {
			return err
		}
		if retired, err = d.retireTx(tx, cur, cur.Name+" was "+loopWhat(loop)+" on "+orDefaultModel(cur.Model)); err != nil || !retired {
			return err
		}
		return settleSingleRetired(tx, cur)
	})
	mu.Unlock()
	if err != nil {
		if ctx.Err() == nil {
			d.log.Warn("retiring a stalled helper", "agent", a.Id, "err", err)
		}
		return
	}
	d.ringMsg(ring)
	if retired {
		if err := d.finishRetire(ctx, a.Id); err != nil && ctx.Err() == nil {
			d.log.Warn("finishing the retire of a stalled helper", "agent", a.Id, "err", err)
		}
	}
}
