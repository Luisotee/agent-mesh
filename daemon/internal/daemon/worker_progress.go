package daemon

// An agent that works long without progress: WORKING, with no edit, commit or message and many tool calls
// (repeated or not) for `accountability.progress_after` seconds. The first crossing sends it a `[mesh checkpoint]`
// info inside its running turn (pushIntoTurn) and tells its parent. A second window that passes the same way sends
// its parent/lead a loud `stuck` alert with minutes, calls, distinct files, its checkpoint answer or last words and
// model/CLI; the parent decides and may move a worker with `mesh switch` (meshd neither moves nor retires it), and
// a lead is reported to the user. Judged from the store, git and the transcript only, so it holds across a restart.

import (
	"context"
	"fmt"
	"strings"
	"time"

	"connectrpc.com/connect"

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
	if err := d.pushIntoTurn(ctx, a, stored, false); err != nil && ctx.Err() == nil {
		d.log.Warn("pushing a checkpoint into its turn", "agent", a.Name, "err", err)
	}
}

// pushIntoTurn delivers a stored info into an agent's running turn: the send-now path where the CLI has one (at a
// prompt it is typed as any prompt, never queued and never over a draft), else a same-model reopen with `stuckWhy`,
// which stops the turn and rings the info at the new prompt. The conversation and context are kept. Once pushed
// straight into the turn, the message is marked delivered so no later doorbell rings it again. With noReopen (a
// collected round member, whose ask would settle it on a reopen) only the send-now path is used: a refusal leaves
// the message to ring at the agent's next prompt.
func (d *Daemon) pushIntoTurn(ctx context.Context, a *v1.Agent, msg *v1.Message, noReopen bool) error {
	if msg == nil {
		return nil
	}
	mu := d.agentLock(a.Id)
	mu.Lock()
	// A message that could not be pushed stays undelivered: ring it when the agent is next at its prompt.
	deliverLater := func(err error) error {
		if ctx.Err() == nil {
			d.deliverSoon(a.Id)
		}
		return err
	}
	cur, err := d.store.Read(ctx).GetAgent(a.Id)
	if err != nil {
		mu.Unlock()
		return deliverLater(err)
	}
	free := d.ringOf(cur.Id) == nil && !d.promptInFlight(cur) && cur.PendingReopen == nil && cur.PendingCompaction == nil && cur.PendingReset == nil
	fn, err := d.planSendNow(ctx, cur, free)
	if err == nil {
		send := d.typePrompt
		if fn != nil {
			send = fn
		}
		err = send(ctx, cur, msg.Body)
		if err == nil {
			if merr := d.markDelivered(ctx, []*v1.Message{msg}, "push", 1); merr != nil && ctx.Err() == nil {
				d.log.Warn("recording a pushed message delivered", "agent", cur.Name, "err", merr)
			}
			mu.Unlock()
			return nil
		}
		if connect.CodeOf(err) != connect.CodeFailedPrecondition {
			mu.Unlock()
			return deliverLater(err)
		}
	} else if connect.CodeOf(err) != connect.CodeFailedPrecondition {
		mu.Unlock()
		return deliverLater(err)
	}

	if noReopen {
		mu.Unlock()
		return deliverLater(nil)
	}
	// Send-now refused (or the CLI has none): a same-model reopen stops the running turn and rings the stored info
	// at the new prompt. A refused prompt at an idle agent (a draft in its box) is not reopened; the ring waits for
	// the prompt. Once the message was typed into the turn it is not rung again.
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
	if err != nil {
		return deliverLater(err)
	}
	d.deliverSoon(a.Id)
	return nil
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
