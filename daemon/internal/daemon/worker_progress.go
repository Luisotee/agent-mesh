package daemon

// An agent that works long without progress: WORKING, with no edit, commit or message and many tool calls
// (repeated or not) for `accountability.progress_after` seconds. The first crossing sends it a `[mesh checkpoint]`
// info inside its running turn (pushIntoTurn) and tells its parent; a second window passes the same way moves it
// as a loop would (worker: moveStuck; asker or researcher: last words to the parent, then retired; lead: reported
// to the user). Judged from the store, git and the transcript only, so it holds across a restart.

import (
	"context"
	"fmt"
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
	head := fmt.Sprintf("%s %d min, %d tool calls with no edit, commit or message.\n", checkpointMark, minutes, calls)
	switch {
	case a.Role == v1.AgentRole_AGENT_ROLE_ROOT:
		return head + "Send the user an `info` with what you have found and what is left (`mesh send user --type info`), " +
			"or delegate what is left to a worker; don't keep reading without acting. A second window like this is reported to the user."
	case a.Role == v1.AgentRole_AGENT_ROLE_ASKER:
		return head + "Send your answer now (`mesh send parent --type done --body @<file>`) with what you have, or an `info` saying " +
			"what you still must check and why; don't keep reading without answering. A second window like this retires you and sends your last words to your parent."
	case a.Role == v1.AgentRole_AGENT_ROLE_RESEARCHER:
		return head + "Send your findings now (`mesh send parent --type done --body @<file>`) with what you have, or an `info` saying " +
			"what you still must check and why; don't keep reading without reporting. A second window like this retires you and sends your last words to your parent."
	case a.Phase == v1.AgentPhase_AGENT_PHASE_PLANNING:
		return head + "Send the plan now (`mesh send parent --type plan --body @\"$(mesh dir)/plans/<your-name>.md\"`), or an `info` " +
			"saying what you still must read and why. Don't keep reading without acting: a second window like this moves you to the next model."
	default:
		return head + "Send your parent an `info` with your findings so far, what is left and how long it will take, or a `question` " +
			"if you are blocked; then edit and commit, or finish. Don't keep reading without acting: a second window like this moves you to the next model."
	}
}

// checkpointAgent sends a working agent with no progress a checkpoint inside its running turn and tells its parent
// once (kind `noprogress`). The checkpoint is a `[mesh ...]` line, so the episode measures from it afterwards.
func (d *Daemon) checkpointAgent(ctx context.Context, a *v1.Agent, w callWalk, quiet time.Duration) {
	minutes := int(quiet.Round(time.Minute) / time.Minute)
	if minutes < 1 {
		minutes = 1
	}
	text := checkpointText(a, minutes, w.calls)
	tokens, hasTokens := d.sessionTokens(ctx, a)
	note := fmt.Sprintf("%s has gone %d min on %s/%s with no progress: %d tool calls with no edit, commit or message. "+
		"Sent a `[mesh checkpoint]` asking it to report or act.", a.Name, minutes, a.Kind, orDefaultModel(modelOf(a)), w.calls)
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
		told, err = d.noteParentTx(tx, cur, "noprogress", note)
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
	if told != nil && d.notify != nil {
		d.notify(told.ToId)
	}
	if err := d.pushIntoTurn(ctx, a, stored); err != nil && ctx.Err() == nil {
		d.log.Warn("pushing a checkpoint into its turn", "agent", a.Name, "err", err)
	}
}

// pushIntoTurn delivers a stored info into an agent's running turn: the send-now path where the CLI has one (at a
// prompt it is typed as any prompt, never queued and never over a draft), else a same-model reopen with `stuckWhy`,
// which stops the turn and rings the info at the new prompt. The conversation and context are kept. Once pushed
// straight into the turn, the message is marked delivered so no later doorbell rings it again.
func (d *Daemon) pushIntoTurn(ctx context.Context, a *v1.Agent, msg *v1.Message) error {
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

// escalateStuck acts on an agent judged stuck by a loop or by a second window with no progress after a checkpoint: a
// worker moves as a loop would; an asker or researcher not in a collected ask sends its last words to its parent and
// is retired; a lead is reported to the user.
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
		text := fmt.Sprintf("%s has been %s for %s on %s/%s (%s) with no message, and is retired: ask it again (a follow-up resumes the conversation).",
			cur.Name, loopWhat(loop), quiet.Round(time.Minute), cur.Kind, orDefaultModel(modelOf(cur)), loop)
		if words != "" {
			text += "\n\nIts last words:\n" + words
		} else {
			text += " It had written nothing the daemon can read."
		}
		if ring, err = d.alertParentTx(tx, cur, "stuck", text, since); err != nil {
			return err
		}
		retired, err = d.retireTx(tx, cur, cur.Name+" was "+loopWhat(loop)+" on "+orDefaultModel(cur.Model))
		return err
	})
	mu.Unlock()
	if err != nil {
		if ctx.Err() == nil {
			d.log.Warn("retiring a stalled helper", "agent", a.Id, "err", err)
		}
		return
	}
	if ring != nil && d.notify != nil {
		d.notify(ring.ToId)
	}
	if retired {
		if err := d.finishRetire(ctx, a.Id); err != nil && ctx.Err() == nil {
			d.log.Warn("finishing the retire of a stalled helper", "agent", a.Id, "err", err)
		}
	}
}
