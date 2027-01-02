package daemon

// Retiring: an agent that has nothing left to do stops its process and keeps its conversation (design §18). Its
// state is RETIRED, its token revoked, its worktree and branch kept; a message to it, or ResumeAgent, reopens
// the same conversation. Retire is called by hand (RetireAgent), by StopRun for a whole run, and by the daemon
// itself for an agent idle after its report.

import (
	"context"
	"errors"
	"fmt"
	"github.com/Luisotee/agent-mesh/daemon/internal/proc"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"

	termv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/term/v1"
	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// retireTx marks an agent retired: the state, a pending reopen dropped, the token revoked, and the event. Its
// process is stopped afterwards (finishRetire), so that anything the dying process says finds a retired agent.
// Any still-pending non-collected ask of the agent is settled as retired. It reports whether anything changed.
func (d *Daemon) retireTx(tx *store.Tx, a *v1.Agent, reason string) (bool, error) {
	return d.retireAgentTx(tx, a, reason, false)
}

// retireAgentTx is retireTx; forWake keeps a non-collected ask pending when the agent is only parked at a usage limit
// to be resumed at its reset (`retireLimited`).
func (d *Daemon) retireAgentTx(tx *store.Tx, a *v1.Agent, reason string, forWake bool) (bool, error) {
	if a.Waits != nil && !forWake { // retired or archived, so it is not brought back when there is room
		if err := setWaitsTx(tx, a, nil); err != nil {
			return false, err
		}
		if err := tx.PutAgent(a); err != nil {
			return false, err
		}
	}
	if stopped(a) {
		// Already stopped, but a resume may be on its way (stored, not launched yet): retiring ends that too, or
		// it would launch into a retired agent, or a closed run. One the daemon retired at a usage limit is marked to
		// be resumed when the limit ends (`limitRetiredUntil`): a retire means it stays retired, so the mark goes (#697).
		_, limitWake := limitRetiredUntil(a)
		if a.PendingReopen == nil && !limitWake {
			return false, nil
		}
		if limitWake {
			a.StateDetail = ""
		}
		if err := cancelReopen(tx, a, "retired"); err != nil {
			return false, err
		}
		if err := tx.PutAgent(a); err != nil {
			return false, err
		}
		if !forWake {
			if err := settleSingleMember(tx, a, v1.AskMemberStatus_ASK_MEMBER_STATUS_SETTLED, "retired", orDefault(lineOf(reason), "was retired before it answered")); err != nil {
				return false, err
			}
		}
		return false, nil
	}
	if err := cancelReopen(tx, a, "retired"); err != nil {
		return false, err
	}
	a.State, a.NeedsInput, a.StateDetail = v1.AgentState_AGENT_STATE_RETIRED, 0, ""
	a.StateBeforeCompact = v1.AgentState_AGENT_STATE_UNSPECIFIED
	if err := tx.RevokeTokens(a.Id); err != nil {
		return false, err
	}
	if _, err := tx.AppendEvent(&v1.Event{RunId: a.RunId, AgentId: a.Id, Payload: &v1.Event_AgentRetired{
		AgentRetired: &v1.AgentRetired{Reason: reason}}}); err != nil {
		return false, err
	}
	if err := tx.PutAgent(a); err != nil {
		return false, err
	}
	if !forWake {
		if err := settleSingleMember(tx, a, v1.AskMemberStatus_ASK_MEMBER_STATUS_SETTLED, "retired", orDefault(lineOf(reason), "was retired before it answered")); err != nil {
			return false, err
		}
	}
	return true, nil
}

// retireStoppedTx marks a stopped agent retired anyway. retireTx leaves an EXITED one as it was (a crash is not a
// retire), but a run's lead that a successor replaced must not keep a state `runRoot` reads as the live root, or the
// run would keep answering to the agent the switch retired. Its mail and children are moved by the caller.
func (d *Daemon) retireStoppedTx(tx *store.Tx, a *v1.Agent, reason string) error {
	if err := cancelReopen(tx, a, "retired"); err != nil {
		return err
	}
	a.State, a.NeedsInput, a.StateDetail = v1.AgentState_AGENT_STATE_RETIRED, 0, ""
	a.StateBeforeCompact = v1.AgentState_AGENT_STATE_UNSPECIFIED
	if err := tx.RevokeTokens(a.Id); err != nil {
		return err
	}
	if _, err := tx.AppendEvent(&v1.Event{RunId: a.RunId, AgentId: a.Id, Payload: &v1.Event_AgentRetired{
		AgentRetired: &v1.AgentRetired{Reason: reason}}}); err != nil {
		return err
	}
	if err := tx.PutAgent(a); err != nil {
		return err
	}
	return nil
}

// retireWithHelpersTx is retireTx and its reviewers and peer askers too, in the same write
// (stopping a run retires every agent of it on its own, so it uses retireTx).
func (d *Daemon) retireWithHelpersTx(tx *store.Tx, a *v1.Agent, reason string) (bool, error) {
	wasRetired := a.State == v1.AgentState_AGENT_STATE_RETIRED
	changed, err := d.retireTx(tx, a, reason)
	if err != nil {
		return false, err
	}
	return changed, d.retireHelpersTx(tx, a, !wasRetired) // also for one retired before: helpers it left running go now
}

// helpersOf are the reviewers, researchers and peer askers a worker spawned that are still running: a reviewer answers to it and
// has no use once it is gone, a researcher is browser-capable and does not outlive its parent (see parentRetired),
// and a peer asker was for its answer. (A plain asker may carry on a conversation with a
// parent that is resumed, so it stays; it is still never revived once that parent is retired, see parentRetired.)
func helpersOf(r store.Reader, parent *v1.Agent) ([]*v1.Agent, error) {
	if adapter.ReadOnly(parent.Role) {
		return nil, nil
	}
	all, err := r.ListAgents(parent.RunId)
	if err != nil {
		return nil, err
	}
	if parent.Role == v1.AgentRole_AGENT_ROLE_ROOT { // and those it has in the other runs it leads
		led, err := ledRuns(r, parent.Id)
		if err != nil {
			return nil, err
		}
		for _, run := range led {
			more, err := r.ListAgents(run.Id)
			if err != nil {
				return nil, err
			}
			all = append(all, more...)
		}
	}
	var out []*v1.Agent
	for _, c := range all {
		helper := c.Role == v1.AgentRole_AGENT_ROLE_REVIEWER || c.Role == v1.AgentRole_AGENT_ROLE_RESEARCHER || (c.Role == v1.AgentRole_AGENT_ROLE_ASKER && c.Peer)
		if c.ParentId == parent.Id && helper && (!stopped(c) || c.PendingReopen != nil) {
			out = append(out, c)
		}
	}
	return out, nil
}

// retireHelpersTx retires a retired worker's reviewers, researchers and peer askers in the same write; their processes are stopped
// after it (stopRetiredHelpers). Its planner goes only with a retire of an executor that was not retired already
// (justRetired; an exited one counts): a retire of an executor retired before must not take a planner that has since
// gone on to other work (#697).
func (d *Daemon) retireHelpersTx(tx *store.Tx, parent *v1.Agent, justRetired bool) error {
	hs, err := helpersOf(tx.Reader, parent)
	if err != nil {
		return err
	}
	for _, h := range hs {
		if _, err := d.retireTx(tx, h, "its parent "+parent.Name+" was retired"); err != nil {
			return err
		}
	}
	// An executor's planner is still planning, read-only, waiting to answer its questions: it goes with it.
	if justRetired && parent.PlannerId != "" {
		if p, perr := tx.Reader.GetAgent(parent.PlannerId); perr == nil && p.State != v1.AgentState_AGENT_STATE_RETIRED &&
			p.Phase == v1.AgentPhase_AGENT_PHASE_PLANNING {
			if _, err := d.retireTx(tx, p, "its executor "+parent.Name+" was retired"); err != nil {
				return err
			}
		}
	}
	return nil
}

// stopRetiredHelpers stops the processes of the reviewers, researchers and peer askers a retire of parent retired with it.
func (d *Daemon) stopRetiredHelpers(ctx context.Context, parentID string) error {
	r := d.store.Read(ctx)
	all, err := r.ListAgents("")
	if err != nil {
		return err
	}
	var errs []error // one that cannot be stopped does not leave the others running
	for _, c := range all {
		helper := c.Role == v1.AgentRole_AGENT_ROLE_REVIEWER || c.Role == v1.AgentRole_AGENT_ROLE_RESEARCHER || (c.Role == v1.AgentRole_AGENT_ROLE_ASKER && c.Peer)
		if c.ParentId == parentID && c.State == v1.AgentState_AGENT_STATE_RETIRED && c.TerminalId != "" && helper {
			errs = append(errs, d.stopRetiredProcess(ctx, c.Id))
		}
	}
	// A planner linked to a retired executor is not its child: stop it here too, or it keeps its model process
	// under a retired agent and holds its terminal and memory slot.
	if p, perr := r.GetAgent(parentID); perr == nil && p.PlannerId != "" {
		if pl, perr := r.GetAgent(p.PlannerId); perr == nil && pl.State == v1.AgentState_AGENT_STATE_RETIRED && pl.TerminalId != "" {
			errs = append(errs, d.stopRetiredProcess(ctx, pl.Id))
		}
	}
	return errors.Join(errs...)
}

// mayRetire is who may retire an agent: a device, its parent, or the root of its run (a worker's reviewer outlives
// the worker, and its parent is gone or busy; the root answers for the whole run).
func mayRetire(actor *v1.Actor, a *v1.Agent) error {
	if actor.Class == v1.ActorClass_ACTOR_CLASS_ROOT && actor.RunId == a.RunId && a.Role != v1.AgentRole_AGENT_ROLE_ROOT {
		return nil
	}
	return mayMove(actor, a, "retire")
}

// stopRetiredProcess stops a retired agent's process and lets the terminal go, under the agent's lock. An exit
// the host reports meanwhile finds the agent retired and only acknowledges the terminal.
func (d *Daemon) stopRetiredProcess(ctx context.Context, agentID string) error {
	// Its launch no longer counts against the memory guard, and a caller that gives up now would leave the process
	// running under a retired agent: the stop is bounded by StopWait, not by the caller.
	d.rt.guard.release(agentID)
	_ = os.Remove(d.leanMCPFile(agentID))
	ctx = context.WithoutCancel(ctx)
	if a, err := d.store.Read(ctx).GetAgent(agentID); err == nil && isAdopted(a) {
		d.agyCreds.Delete(agentID)
		_ = os.Remove(d.paths.Adopted(int(a.AdoptedPid))) // its token is revoked: the file names nothing
		d.removeAdoptMarker(int(a.AdoptedPid), a.AdoptedPidStart)
	}
	if d.rt.term == nil {
		d.closeAgentTabs(ctx, agentID) // no host, so no process of its can be running either
		return nil                     // no host: nothing to stop; the terminal id stays, for a boot with one
	}
	a, err := d.store.Read(ctx).GetAgent(agentID)
	if err != nil {
		return err
	}
	if a.State != v1.AgentState_AGENT_STATE_RETIRED || a.TerminalId == "" {
		if a.State == v1.AgentState_AGENT_STATE_RETIRED {
			d.closeAgentTabs(ctx, agentID) // its process is already gone
		}
		return nil
	}
	if err := d.stopTerminal(ctx, a.TerminalId); err != nil {
		return err
	}
	if err := d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		cur, err := tx.GetAgent(agentID)
		if err != nil || cur.State != v1.AgentState_AGENT_STATE_RETIRED || cur.TerminalId != a.TerminalId {
			return err
		}
		cur.TerminalId = ""
		return tx.PutAgent(cur)
	}); err != nil {
		return err
	}
	// After the stop, not before: a still-running process could open another tab after the snapshot, and its
	// exit is then suppressed as a retired agent's, so nothing would close that one.
	d.closeAgentTabs(ctx, agentID)
	return nil
}

// sweepAsync runs sweepWorktrees in a daemon-tracked goroutine that aborts on daemon shutdown (d.stopping),
// keeping RetireAgent, autoRetire, and boot adopt off the sweep's poll wait.
func (d *Daemon) sweepAsync(agents []*v1.Agent) {
	if len(agents) == 0 {
		return
	}
	// Refused once close() began (a retire that finishes during shutdown): the leftover processes are then the
	// next start's to find, not a goroutine reading a store that is closing.
	d.goBG(func() {
		ctx, cancel := d.stopCtx()
		defer cancel()
		d.sweepWorktrees(ctx, agents)
	})
}

// finishRetire stops a retired agent's process synchronously and sweeps any leftover processes in its worktree
// in the background.
func (d *Daemon) finishRetire(ctx context.Context, agentID string) error {
	ctx = context.WithoutCancel(ctx)
	if a, err := d.store.Read(ctx).GetAgent(agentID); err == nil && a.Role == v1.AgentRole_AGENT_ROLE_WORKER {
		d.lastRefusal(ctx, a) // while its terminal is there: keeps a person's refusal that nothing has read yet
	}
	// The reviewers are stopped whether or not the worker's own stop worked: they are retired, token gone, and
	// no later pass would stop them.
	stopErr := errors.Join(d.stopRetiredProcess(ctx, agentID), d.stopRetiredHelpers(ctx, agentID))
	if stopErr != nil {
		return stopErr
	}
	// Its process is gone and its terminal let go: its temp dir has nothing left to keep, nor a helper's or planner's.
	d.removeAgentTempLocked(ctx, agentID)
	d.removeRetiredFamilyTemps(ctx, agentID)
	d.leaveServersSoon(agentID)
	if a, err := d.store.Read(ctx).GetAgent(agentID); err == nil {
		d.sweepAsync([]*v1.Agent{a})
	}
	return nil
}

// removeRetiredFamilyTemps removes the temp dirs of the reviewers, researchers, peer askers and planner retired with parentID. It
// goes by the store, so a helper whose stop has not let its terminal go yet is left for the next pass.
func (d *Daemon) removeRetiredFamilyTemps(ctx context.Context, parentID string) {
	r := d.store.Read(ctx)
	all, err := r.ListAgents("")
	if err != nil {
		return
	}
	for _, c := range all {
		helper := c.Role == v1.AgentRole_AGENT_ROLE_REVIEWER || c.Role == v1.AgentRole_AGENT_ROLE_RESEARCHER || (c.Role == v1.AgentRole_AGENT_ROLE_ASKER && c.Peer)
		if c.ParentId == parentID && c.State == v1.AgentState_AGENT_STATE_RETIRED && helper {
			d.removeAgentTemp(ctx, c.Id)
		}
	}
	if p, err := r.GetAgent(parentID); err == nil && p.PlannerId != "" {
		if pl, err := r.GetAgent(p.PlannerId); err == nil && pl.State == v1.AgentState_AGENT_STATE_RETIRED {
			d.removeAgentTemp(ctx, pl.Id)
		}
	}
}

// RetireAgent retires an agent: its process stops, its conversation stays.
func (d *Daemon) RetireAgent(ctx context.Context, req *connect.Request[v1.RetireAgentRequest]) (*connect.Response[v1.RetireAgentResponse], error) {
	actor := auth.ActorFrom(ctx)
	found, err := d.FindAgent(d.store.Read(ctx), actor, req.Msg.Agent)
	if err != nil {
		return nil, err
	}
	if found.RemoteId != "" {
		if err := mayRetire(actor, found); err != nil {
			return nil, err
		}
		if err := d.remoteStop(ctx, found, true); err != nil {
			return nil, err
		}
	}
	mu := d.agentLock(found.Id)
	mu.Lock()
	defer mu.Unlock()
	out := &v1.RetireAgentResponse{}
	replayed, err := d.write(ctx, req.Msg.Meta, agentmeshv1connect.MeshServiceRetireAgentProcedure, out, func(tx *store.Tx) error {
		a, err := tx.GetAgent(found.Id)
		if err != nil {
			return err
		}
		if err := mayRetire(tx.Actor, a); err != nil {
			return err
		}
		if !stopped(a) {
			out.LeftUndone = append(leftUndone(tx.Reader, msgsOf(tx.Reader, a), a, true), ledUndone(tx.Reader, a)...)
		}
		if _, err := d.retireWithHelpersTx(tx, a, "requested"); err != nil {
			return err
		}
		// A pending member of an open collected review round that is retired before it answered is replaced by the
		// router under the run's pace (`replaceStuckReviewers`), never by a caller's improvised re-ask: mark it
		// `retired` and leave it pending for that pass (a run-wide stop retires through retireTx, not here, so it
		// never spawns a replacement). A member that already reported is settled by its report, not this mark, and
		// one another pass already marked (`silent` keeps its partial-answer rescue, `limited`, `exited`, `failed`)
		// keeps that mark and its own handling.
		if ask, idx, cerr := collecting(tx.Reader, a.Id, a.ParentId); cerr == nil && ask != nil && ask.Kind == v1.AskKind_ASK_KIND_REVIEW && replacedIn(ask) < stuckReplacements && ask.Members[idx].Type == "" {
			if rep, rerr := lastReport(tx.Reader, a); rerr == nil && rep == nil {
				ask.Members[idx].Type, ask.Members[idx].Line = "retired", "was retired before it answered"
				if err := tx.PutAsk(ask); err != nil {
					return err
				}
			}
		}
		out.Agent = a
		return nil
	})
	if err != nil {
		return nil, err
	}
	// A bridge root has no process, so stopping it closes nothing: drop the host's Watch stream with the token.
	d.disconnectActor(found.Id)
	if replayed {
		return connect.NewResponse(out), nil // what the first call answered, not the agent as it is now
	}
	if err := d.finishRetire(ctx, found.Id); err != nil {
		return nil, err
	}
	cur, err := d.store.Read(ctx).GetAgent(found.Id)
	if err != nil {
		return nil, err
	}
	if k, stands := keptRefusalOf(d.store.Read(ctx), cur.Id); stands && cur.Role == v1.AgentRole_AGENT_ROLE_WORKER && IsAgent(actor.GetClass()) {
		d.tellRefusalStands(ctx, cur, k, "")
	}
	out.Agent = cur
	return connect.NewResponse(out), nil
}

// ── idle retire ──

// The reasons the idle pass gives for a retire. A planner retired for its plan is told by its reason: ApproveAgent
// wakes it (`retiredAwaitingPlan`), but never one that was stopped by hand.
const (
	retireIdleReason         = "idle after its report"
	retireAwaitingPlanReason = "idle while its plan waited for approval"
)

// retireQuiet is how often the retire pass runs by default.
const retireQuiet = 10 * time.Second

// retireIdle retires the agents that reported done or failed and then stayed idle `idle_retire` seconds (0 never), a
// reviewer or an asker after `idle_retire.review` instead when that is the shorter (nothing comes back for it: a
// re-review or a follow-up ask resumes the same conversation). Not: a root; one with a reopen pending; one with
// unread mail (work is coming, or a doorbell was lost); one whose newest report since its last task or answer isn't
// done or failed (a plan or question waits on its parent: see below for the question); or one a client with input rights is attached to
// (the viewer rule: someone is looking); nor one that declared a wait to its parent after its report (`mesh send parent
// --type wait`: it is still at work on a gate or a review, and a retire would end that); nor one with an ask of its own
// still queued or open (`holdsAsk`: a retire would stop its reviewers in the middle of their work).
//
// An agent whose newest report is a `question` or a `plan` is waiting on its parent: after `idle_retire.waiting` (0
// never) it is retired too. An answer to the question (a message that resumes a stopped agent) brings it back in its own
// conversation in a few seconds, and so does `mesh approve` for a plan (ApproveAgent wakes a planner retired for its
// plan, on the execution model and effort the approval names; `retiredAwaitingPlan`). Never one that would lose its wake or its work
// (`holdsWaiting`): a worker that asked a review round (the round's last message is an `info`, which does not resume),
// a planner an executor may ask, a queued prompt, or a background command (it dies with the process); never one with
// no conversation id to resume; and never an asker or reviewer (their rounds are the ask logic's).
func (d *Daemon) retireIdle(ctx context.Context) {
	if d.rt.term == nil {
		return
	}
	r := d.store.Read(ctx).WithMessageCache() // a run's messages are read once for the pass, not once per agent
	v, err := d.Setting(r, "idle_retire")
	if err != nil {
		return
	}
	afterWork := time.Duration(v.(float64) * float64(time.Second))
	if afterWork <= 0 {
		return
	}
	afterReview := afterWork
	if v, err := d.Setting(r, "idle_retire.review"); err == nil {
		if f, ok := v.(float64); ok && f > 0 {
			afterReview = min(afterWork, time.Duration(f*float64(time.Second)))
		}
	}
	var afterWaiting time.Duration // 0: a question waits open
	if v, err := d.Setting(r, "idle_retire.waiting"); err == nil {
		if f, ok := v.(float64); ok && f > 0 {
			afterWaiting = time.Duration(f * float64(time.Second))
		}
	}
	agents, err := r.ListAgents("")
	if err != nil {
		return
	}
	var viewed map[string]bool
	for _, a := range agents {
		if !atPrompt(a.State) || a.Role == v1.AgentRole_AGENT_ROLE_ROOT || a.PendingReopen != nil ||
			a.TerminalId == "" && !asleep(a) {
			continue
		}
		report, err := lastReport(r, a)
		if err != nil || report == nil {
			continue
		}
		reason := retireIdleReason
		waiting := report.Type == v1.MessageType_MESSAGE_TYPE_QUESTION
		if report.Type == v1.MessageType_MESSAGE_TYPE_PLAN {
			waiting, reason = true, retireAwaitingPlanReason
		}
		if !waiting && report.Type != v1.MessageType_MESSAGE_TYPE_DONE && report.Type != v1.MessageType_MESSAGE_TYPE_FAILED {
			continue
		}
		if waitedSince(r, a, report) {
			continue
		}
		after := afterWork
		// A researcher keeps the worker idle timers (`idle_retire`, `idle_retire.waiting`): research sessions
		// routinely involve a multi-minute read by the user followed by follow-up questions, so the 15-second
		// reviewer/asker retire (`idle_retire.review`) would drop a warm conversation and its prompt cache.
		switch {
		case waiting:
			if afterWaiting <= 0 || a.Role == v1.AgentRole_AGENT_ROLE_REVIEWER || a.Role == v1.AgentRole_AGENT_ROLE_ASKER ||
				a.SessionId == "" { // no conversation id: nothing to resume it from
				continue
			}
			after = afterWaiting
		case a.Role == v1.AgentRole_AGENT_ROLE_REVIEWER || a.Role == v1.AgentRole_AGENT_ROLE_ASKER:
			after = afterReview
		}
		since := report.CreatedAt.AsTime()
		if a.LastActivity != nil && a.LastActivity.AsTime().After(since) {
			since = a.LastActivity.AsTime()
		}
		// A person's start waits for room: a worker that is through makes it now.
		if !waiting && a.Role == v1.AgentRole_AGENT_ROLE_WORKER && d.personWaits.Load() {
			after = 0
		}
		if d.now().Sub(since) < after {
			continue
		}
		if unread, err := r.Inbox(a.Id, false); err != nil || len(ringable(unread)) > 0 {
			continue
		}
		if viewed == nil {
			if viewed, err = d.viewedTerminals(ctx); err != nil {
				return
			}
		}
		if viewed[a.TerminalId] {
			continue
		}
		if waiting && d.holdsWaiting(ctx, r, a, agents) || !waiting && holdsAsk(r, a, d.now()) {
			continue
		}
		// An open promise holds the retire: the word it waits on (or owes) must reach this agent, and a
		// retire with no successor would end it as lost on the next pass.
		if ps, err := r.OpenPromisesFor(a.Id); err != nil || len(ps) > 0 {
			continue
		}
		if err := d.autoRetire(ctx, a.Id, report.Id, after, waiting, reason); err != nil && ctx.Err() == nil {
			d.log.Warn("idle retire", "agent", a.Name, "err", err)
		}
	}
}

// waitedSince reports whether the agent declared a wait to its parent after its report (a worker that said `done` and
// then went back to work, waiting on a gate or a review): it is not idle, whatever its report says.
func waitedSince(r store.Reader, a *v1.Agent, report *v1.Message) bool {
	msgs, err := r.RunMessages(a.RunId, "", -1)
	if err != nil {
		return true // can't tell: leave it open
	}
	for _, m := range msgs {
		// An event wait (`--on-pr`) holds nothing: the daemon wakes the worker when its PR ends, retired or not.
		if m.From.GetId() == a.Id && m.ToId == a.ParentId && m.Type == v1.MessageType_MESSAGE_TYPE_WAIT && m.WaitOnPr == "" && m.CreatedAt.AsTime().After(report.CreatedAt.AsTime()) {
			return true
		}
	}
	return false
}

// holdsWaiting reports whether an agent waiting on its parent (a question) has something a retire would lose,
// which paseo's idle eviction lost (its CHANGELOG: crons and wakeups, a pending delivery): a prompt queued for it, an
// open ask it called (the round's closing message is an `info`, which never resumes a stopped agent), a planner a live
// executor may question, or a background command of its own (it dies with the process). `all` is the agents of the host.
func (d *Daemon) holdsWaiting(ctx context.Context, r store.Reader, a *v1.Agent, all []*v1.Agent) bool {
	return holdsWaitingInStore(r, a, all, d.now()) || d.backgroundWork(ctx, a)
}

// holdsWaitingInStore is holdsWaiting without the background command, which reads the terminals and the process table
// and so is asked outside a write; a store error counts as holding.
func holdsWaitingInStore(r store.Reader, a *v1.Agent, all []*v1.Agent, now time.Time) bool {
	if q, err := r.QueuedPrompts(a.Id); err != nil || len(q) > 0 {
		return true
	}
	if holdsAsk(r, a, now) {
		return true
	}
	for _, o := range all {
		if o.PlannerId == a.Id && !stopped(o) {
			return true
		}
	}
	return false
}

// holdsAsk reports whether an ask the agent called (a review round, a question to peers) is queued or still open: its
// reviewers would be retired with it and their work lost, whatever its own report says. An open one past its deadline holds nothing: a member
// that can neither answer nor be replaced can leave it open for good. A store error counts as holding.
func holdsAsk(r store.Reader, a *v1.Agent, now time.Time) bool {
	queued, err := r.QueuedAsks()
	if err != nil {
		return true
	}
	open, err := r.OpenAsks()
	if err != nil {
		return true
	}
	for _, k := range queued {
		if k.CallerId == a.Id {
			return true
		}
	}
	for _, k := range open {
		if k.CallerId == a.Id && (k.Deadline == nil || now.Before(k.Deadline.AsTime())) {
			return true
		}
	}
	return false
}

// retiredAwaitingPlan reports whether the idle pass retired a planner (its newest `AgentRetired` event) while its plan
// waited for approval: the one stopped agent an approval brings back.
func (d *Daemon) retiredAwaitingPlan(r store.Reader, a *v1.Agent) bool {
	if a.State != v1.AgentState_AGENT_STATE_RETIRED || a.PendingReopen != nil {
		return false
	}
	evs, err := r.AgentEvents(a.Id)
	if err != nil {
		return false
	}
	var at time.Time
	reason := ""
	for _, ev := range evs {
		if p := ev.GetAgentRetired(); p != nil && ev.AgentId == a.Id && ev.Time != nil && !ev.Time.AsTime().Before(at) {
			at, reason = ev.Time.AsTime(), p.Reason
		}
	}
	return reason == retireAwaitingPlanReason
}

// mayWake is the guards of a launch that wakes a retired agent, as a resume makes them (`revive`): it is not one whose
// parent is gone, has a conversation, its run is open, its conversation and worktree are not in use by another process,
// and the host's cap and memory floor leave room. Inside the write that stores the reopen, after `prepareWake`; the
// caller releases the launch's reservation (`guard.release`) when that write fails.
func (d *Daemon) mayWake(tx *store.Tx, a *v1.Agent, why string) error {
	if name, gone, err := parentRetired(tx.Reader, a); err != nil {
		return err
	} else if gone {
		return failedPrecondition("%s's parent %s was retired: it is not woken", a.Name, name)
	}
	if isAdopted(a) {
		return failedPrecondition("%s was your own %s session: it is not the daemon's to resume", a.Name, cliLabel(a.Kind))
	}
	if a.SessionId == "" {
		return failedPrecondition("%s never reported a conversation id, so there is nothing to resume", a.Name)
	}
	if run, err := tx.GetRun(a.RunId); err == nil && run.Status != v1.RunStatus_RUN_STATUS_OPEN {
		return failedPrecondition("run %s is closed", a.RunId)
	}
	if err := d.hasProcessOnSessionOrWorktree(tx.Reader, a); err != nil {
		return err
	}
	return d.mayLaunch(tx.Reader, why+" "+a.Name, a.Id)
}

// prepareWake makes the worktree of a retired agent about to be woken exist again (an archive removed it, as it does a
// retired reader's at once and a worker's after `retired.archive_after_hours`), as a resume does, and holds the
// worktree's lock until the returned function runs. Call it outside a write, before it; the function says whether the
// wake failed, in which case a worktree it made is removed again.
func (d *Daemon) prepareWake(ctx context.Context, a *v1.Agent) (func(failed bool), error) {
	if a.Worktree == "" {
		return func(bool) {}, nil
	}
	mu := d.worktreeLock(a.Worktree)
	mu.Lock()
	prep, err := d.prepareWorktreeForTask(ctx, a, a.RunId, false)
	if err != nil {
		mu.Unlock()
		return nil, failedPrecondition("preparing worktree for %s: %v", a.Name, err)
	}
	return func(failed bool) {
		if failed {
			prep.rollback(d, ctx, a.Repo, a.Worktree)
		}
		mu.Unlock()
	}, nil
}

// viewedTerminals are the terminals a client with input rights is attached to.
func (d *Daemon) viewedTerminals(ctx context.Context) (map[string]bool, error) {
	res, err := d.rt.term.API.ListTerminals(ctx, connect.NewRequest(&termv1.ListTerminalsRequest{}))
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, t := range res.Msg.Terminals {
		out[t.Id] = t.InputClients > 0
	}
	return out, nil
}

// autoRetire retires an agent the pass found due, re-checking under the agent's lock and inside the transaction
// that a message, a reopen or a turn didn't arrive since: either this sees it and the agent stays open, or the
// message finds it retired and resumes it.
func (d *Daemon) autoRetire(ctx context.Context, agentID, reportID string, after time.Duration, waiting bool, reason string) error {
	mu := d.agentLock(agentID)
	mu.Lock()
	defer mu.Unlock()
	// The pass read the viewers once, before earlier agents were stopped (which takes a while): ask again.
	if cur, err := d.store.Read(ctx).GetAgent(agentID); err == nil && cur.TerminalId != "" {
		if viewed, err := d.viewedTerminals(ctx); err != nil || viewed[cur.TerminalId] {
			return err
		}
		if waiting && d.backgroundWork(ctx, cur) {
			return nil
		}
	}
	retired := false
	var ring *v1.Message
	err := d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		a, err := tx.GetAgent(agentID)
		if err != nil {
			return err
		}
		if !atPrompt(a.State) || a.PendingReopen != nil {
			return nil
		}
		if waiting {
			// What would be lost is looked at again inside the write, under the agent's lock: an ask called, an
			// executor started or a prompt queued since the pass looked keeps it open.
			all, err := tx.Reader.ListAgents("")
			if err != nil {
				return err
			}
			if holdsWaitingInStore(tx.Reader, a, all, tx.Now()) {
				return nil
			}
		} else if holdsAsk(tx.Reader, a, tx.Now()) {
			return nil
		}
		report, err := lastReport(tx.Reader, a)
		if err != nil || report == nil || report.Id != reportID || waitedSince(tx.Reader, a, report) {
			return err
		}
		// A turn since the pass looked (a person typing into it makes no message) keeps it open.
		since := report.CreatedAt.AsTime()
		if a.LastActivity != nil && a.LastActivity.AsTime().After(since) {
			since = a.LastActivity.AsTime()
		}
		if tx.Now().Sub(since) < after {
			return nil
		}
		if unread, err := tx.Inbox(a.Id, false); err != nil || len(ringable(unread)) > 0 {
			return err
		}
		retired, err = d.retireWithHelpersTx(tx, a, reason)
		if err != nil || !retired {
			return err
		}
		if !waiting {
			// A done or failed agent retired by the pass: its parent is told what it left undone, if anything.
			if left := leftUndone(tx.Reader, msgsOf(tx.Reader, a), a, true); len(left) > 0 {
				ring, err = d.alertParentTx(tx, a, "left_undone", leftUndoneText(a, left, "retired after its report"), tx.Now(), false)
				return err
			}
			return nil
		}
		// Nobody answered its question, or approved its plan: tell its parent, who may have missed it (an answer
		// resumes the worker; an approval wakes a planner retired for its plan).
		var kind, text string
		switch report.Type {
		case v1.MessageType_MESSAGE_TYPE_QUESTION:
			kind = "unanswered"
			text = fmt.Sprintf("%s's question (sent %s ago) is still unanswered, so it was retired while it waits. An answer resumes it in its own conversation: `mesh send %s --type answer --body \"…\"`.",
				a.Name, ago(tx.Now().Sub(report.CreatedAt.AsTime())), a.Name)
		case v1.MessageType_MESSAGE_TYPE_PLAN:
			kind = "unapproved"
			text = fmt.Sprintf("%s's plan (sent %s ago) is still unapproved, so it was retired while it waits. Approving it wakes it on the execution model: `mesh approve %s`.",
				a.Name, ago(tx.Now().Sub(report.CreatedAt.AsTime())), a.Name)
		default:
			return nil
		}
		ring, err = d.alertParentTx(tx, a, kind, text, report.CreatedAt.AsTime(), false)
		return err
	})
	if err != nil || !retired {
		return err
	}
	d.ringMsg(ring)
	return d.finishRetire(ctx, agentID)
}

// leftUndone names what an agent leaves undone when it is retired: a task it was sent and has not reported on, an
// approved plan it has not reported built, and (held true, a worker's only: a reviewer or an asker builds nothing) the
// work held in its repo since it started that nobody has taken up. It is a
// warning for whoever retires it: nothing is refused. Nothing it names is read from the text of a report.
func leftUndone(r store.Reader, msgs []*v1.Message, a *v1.Agent, held bool) []string {
	var out []string
	if held && a.Role == v1.AgentRole_AGENT_ROLE_WORKER && a.Repo != "" {
		items, err := r.BacklogItems(a.RunId)
		if err == nil {
			for _, b := range items {
				if sameDir(b.Repo, a.Repo) && !b.CreatedAt.AsTime().Before(a.CreatedAt.AsTime()) {
					out = append(out, heldLine(b)+" (held for later in "+filepath.Base(a.Repo)+")")
				}
			}
		}
	}
	// The last task sent to it, and whether the agent reported (to its parent) after that task. An approval (an
	// answer to the agent) is not a task: it must not make the task unreported.
	var task *v1.Message
	taskAt := -1
	for i, m := range msgs {
		if !foreignMsg(m) && m.ToId == a.Id && m.Type == v1.MessageType_MESSAGE_TYPE_TASK {
			task, taskAt = m, i
		}
	}
	reported := false
	var report *v1.Message
	for i, m := range msgs {
		if !foreignMsg(m) && m.From.GetId() == a.Id && m.ToId == a.ParentId && isReport(m.Type) {
			report = m
			if i > taskAt {
				reported = true
			}
		}
	}
	if task != nil && !reported {
		out = append(out, "task not reported on: "+firstLineOf(task.Body, 100))
	}
	if a.Phase == v1.AgentPhase_AGENT_PHASE_EXECUTING && (report == nil || report.Type != v1.MessageType_MESSAGE_TYPE_DONE) {
		out = append(out, "approved plan not reported built")
	}
	return out
}

// msgsOf is one agent's run messages, read for its leftover check.
func msgsOf(r store.Reader, a *v1.Agent) []*v1.Message {
	msgs, _ := r.RunMessages(a.RunId, "", -1)
	return msgs
}

// heldLine is one held row as a warning names it.
func heldLine(b *v1.BacklogItem) string {
	return b.Id + " " + filepath.Base(b.Repo) + ": " + firstLineOf(b.Body, 100)
}

// leftUndoneText is the info a parent gets when an agent it owns is retired with work left undone.
func leftUndoneText(a *v1.Agent, left []string, how string) string {
	return fmt.Sprintf("%s was %s with work left undone: %s. Send it the task again (`mesh resume %s --task …`) or land it.",
		a.Name, how, strings.Join(left, "; "), a.Name)
}

// ── stopping a run ──

// StopRun retires every agent of a run and closes it. A clean worktree is removed, and its branch with it unless
// the branch moved past where it started or was pushed; a worktree with uncommitted changes stays, with its branch.
func (d *Daemon) StopRun(ctx context.Context, req *connect.Request[v1.StopRunRequest]) (*connect.Response[v1.StopRunResponse], error) {
	if err := d.requireTrustedRoot(ctx); err != nil {
		return nil, err
	}
	if a := auth.ActorFrom(ctx); a != nil && IsAgent(a.Class) && req.Msg.RunId != a.RunId {
		return nil, denied("an agent stops only its own run")
	}
	res, _, err := d.stopRun(ctx, req, false)
	return res, err
}

// stopRun is StopRun. With requireEnded (DeleteRun) it refuses, inside the transaction that holds every agent's lock, a run
// with an agent that has a process, so nothing is retired or stopped for a run that is refused; the second answer is the
// agents whose process could not be stopped, with why.
func (d *Daemon) stopRun(ctx context.Context, req *connect.Request[v1.StopRunRequest], requireEnded bool) (*connect.Response[v1.StopRunResponse], map[string]string, error) {
	out := &v1.StopRunResponse{}
	// Every agent of the run is locked first, in id order, so a reopen or a doorbell in flight finishes before the
	// run is closed, and none starts after (the reopen finds its request dropped). An agent spawned meanwhile
	// shows up inside the transaction, unlocked: the transaction is then undone, every lock is let go and the whole
	// set, with the new agent, is taken again in id order. Locking only the new one while holding the rest could
	// deadlock with a second StopRun that holds it and waits for one of ours.
	locked := map[string]bool{}
	var unlock []func()
	release := func() {
		for _, f := range unlock {
			f()
		}
		unlock = nil
	}
	defer release()
	lock := func(add []string) {
		release()
		for _, id := range add {
			locked[id] = true
		}
		ids := make([]string, 0, len(locked))
		for id := range locked {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			mu := d.agentLock(id)
			mu.Lock()
			unlock = append(unlock, mu.Unlock)
		}
	}
	before, err := d.store.Read(ctx).ListAgents(req.Msg.RunId)
	if err != nil {
		return nil, nil, err
	}
	var ids []string
	for _, a := range before {
		ids = append(ids, a.Id)
	}
	lock(ids)
	if stopRunLockedHook != nil {
		stopRunLockedHook()
	}
	errUnlocked := errors.New("an agent was started meanwhile")
	var agents []*v1.Agent
	var lateIDs []string
	var replayed bool
	for {
		lateIDs = nil
		replayed, err = d.write(ctx, req.Msg.Meta, agentmeshv1connect.MeshServiceStopRunProcedure, out, func(tx *store.Tx) error {
			run, err := tx.GetRun(req.Msg.RunId)
			if errors.Is(err, store.ErrNotFound) {
				return notFound("no run %q", req.Msg.RunId)
			}
			if err != nil {
				return err
			}
			all, err := tx.ListAgents(run.Id)
			if err != nil {
				return err
			}
			var late []string
			for _, a := range all {
				if !locked[a.Id] {
					late = append(late, a.Id)
				}
			}
			if len(late) > 0 {
				lateIDs = late
				return errUnlocked
			}
			agents = all
			out.LeftUndone = nil                                  // a write retried (errUnlocked) starts its warnings over
			runMsgs, err := tx.Reader.RunMessages(run.Id, "", -1) // read once for every agent's check
			if err != nil {
				return err
			}
			if requireEnded {
				for _, a := range all {
					if hasProcess(a) {
						return failedPrecondition("%s is still running: stop the run first", a.Name)
					}
				}
			}
			for _, a := range all {
				left := leftUndone(tx.Reader, runMsgs, a, false)
				changed, err := d.retireTx(tx, a, "run stopped")
				if err != nil {
					return err
				}
				if changed {
					out.Retired = append(out.Retired, a.Id)
					for _, l := range left {
						out.LeftUndone = append(out.LeftUndone, a.Name+": "+l)
					}
				}
			}
			held, err := tx.Reader.BacklogItems(run.Id)
			if err != nil {
				return err
			}
			for _, b := range held {
				out.LeftUndone = append(out.LeftUndone, heldLine(b)+" (not started: the lead lands it on the repo's open-work list)")
			}
			if run.Status != v1.RunStatus_RUN_STATUS_CLOSED {
				run.Status = v1.RunStatus_RUN_STATUS_CLOSED
				if err := tx.UpdateRun(run); err != nil {
					return err
				}
				if _, err := tx.AppendEvent(&v1.Event{RunId: run.Id, Payload: &v1.Event_RunStopped{RunStopped: &v1.RunStopped{}}}); err != nil {
					return err
				}
				if lead, err := tx.GetAgent(run.LeadId); run.LeadId != "" && err == nil && !stopped(lead) {
					if _, err := tellMsgTx(tx, inRun(lead, run.Id), handOverTag+" "+runLabel(run)+", which you led, was stopped: its agents are gone.", true); err != nil {
						return err
					}
				}
			}
			out.Run = run
			return nil
		})
		if errors.Is(err, errUnlocked) {
			lock(lateIDs)
			continue
		}
		break
	}
	if err != nil {
		return nil, nil, err
	}
	// Close the guest run on every paired host too: its mirrors are retired here now, and a worker left running
	// on B would spend that host's quota with no lead. Best effort, like the local stops below.
	d.remoteStopRun(ctx, req.Msg.RunId)
	// A bridge root has no process; its Watch stream is the resource stopping the run must close.
	for _, a := range before {
		d.disconnectActor(a.Id)
	}
	// Outside the transaction: stopping a process waits for it. All at once, so that the locks held meanwhile
	// are held for one stop (StopWait at most), not one per agent.
	notStopped := map[string]string{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, a := range agents {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := d.stopRetiredProcess(ctx, a.Id); err != nil {
				d.log.Warn("stopping an agent of a stopped run", "agent", a.Name, "err", err)
				mu.Lock()
				notStopped[a.Id] = err.Error()
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if replayed {
		// A replayed call's stored response already reports its stop; avoid repeating filesystem/sweep work or appending outcomes.
		return connect.NewResponse(out), notStopped, nil
	}
	for _, a := range agents {
		d.leaveServersSoon(a.Id)
	}
	// Sweep leftover processes workers left in their worktrees (already retired or exited ones too) before
	// removing those worktrees, skipping any worktree held by a live agent or another open run.
	busyWorktrees := map[string]bool{}
	openRuns := map[string]bool{}
	sr := d.store.Read(ctx)
	if runs, rerr := sr.ListRuns(false); rerr == nil {
		for _, r := range runs {
			openRuns[r.Id] = true
		}
	}
	if all, aerr := sr.AllAgents(); aerr == nil {
		for _, other := range all {
			if other.RunId != req.Msg.RunId && other.Worktree != "" &&
				(hasProcess(other) || openRuns[other.RunId]) {
				busyWorktrees[other.Worktree] = true
			}
		}
	}
	var sweepAgents []*v1.Agent
	seenSweep := map[string]bool{}
	for _, a := range agents {
		if a.Worktree != "" {
			seenSweep[a.Worktree] = true
		}
		if notStopped[a.Id] == "" && !busyWorktrees[a.Worktree] {
			sweepAgents = append(sweepAgents, a)
		}
	}
	wts, werr := sr.ListWorktrees(req.Msg.RunId)
	if werr == nil {
		for _, wt := range wts {
			if wt.Path != "" && !seenSweep[wt.Path] && !busyWorktrees[wt.Path] {
				seenSweep[wt.Path] = true
				sweepAgents = append(sweepAgents, &v1.Agent{
					Id:       wt.Id,
					RunId:    wt.RunId,
					Role:     v1.AgentRole_AGENT_ROLE_WORKER,
					Worktree: wt.Path,
				})
			}
		}
	}
	d.sweepWorktrees(context.WithoutCancel(ctx), sweepAgents)
	seenWT := map[string]bool{}
	for _, a := range agents {
		if a.Worktree != "" {
			seenWT[a.Worktree] = true
		}
		if why, bad := notStopped[a.Id]; bad {
			out.Worktrees = append(out.Worktrees, &v1.WorktreeOutcome{AgentId: a.Id, Worktree: a.Worktree, Branch: a.Branch,
				BranchKept: true, Reason: "its process could not be stopped, so its worktree stays: " + firstLine(why)})
			continue
		}
		if busyWorktrees[a.Worktree] {
			out.Worktrees = append(out.Worktrees, &v1.WorktreeOutcome{AgentId: a.Id, Worktree: a.Worktree, Branch: a.Branch,
				BranchKept: true, Reason: "worktree is held by another run (open or with a live agent)"})
			continue
		}
		out.Worktrees = append(out.Worktrees, d.lockedRemoveWorktree(ctx, a.Id, a.Repo, a.Worktree, a.Branch, a.BaseCommit, a.Peer, a.Plain))
	}
	if werr != nil {
		d.log.Warn("listing standalone worktrees on stop", "run", req.Msg.RunId, "err", werr)
		out.Worktrees = append(out.Worktrees, &v1.WorktreeOutcome{
			BranchKept: true,
			Reason:     "couldn't list standalone worktrees: " + firstLine(werr.Error()),
		})
	} else {
		for _, wt := range wts {
			if seenWT[wt.Path] {
				continue
			}
			seenWT[wt.Path] = true
			if busyWorktrees[wt.Path] {
				out.Worktrees = append(out.Worktrees, &v1.WorktreeOutcome{Worktree: wt.Path, Branch: wt.Branch,
					BranchKept: true, Reason: "worktree is held by another run (open or with a live agent)"})
				continue
			}
			outcome := d.lockedRemoveWorktree(ctx, "", wt.Repo, wt.Path, wt.Branch, wt.BaseCommit, false, false)
			if outcome.WorktreeRemoved {
				if derr := d.store.Write(ctx, auth.ActorFrom(ctx), "", func(tx *store.Tx) error {
					return tx.DeleteWorktree(wt.Id)
				}); derr != nil {
					d.log.Warn("deleting removed worktree row", "run", wt.RunId, "worktree", wt.Id, "err", derr)
				}
			}
			out.Worktrees = append(out.Worktrees, outcome)
		}
	}
	return connect.NewResponse(out), notStopped, nil
}

func (d *Daemon) lockedRemoveWorktree(ctx context.Context, agentID, repo, worktree, branch, baseCommit string, peer, plain bool) *v1.WorktreeOutcome {
	if worktree == "" {
		return d.removeWorktreePath(ctx, agentID, repo, worktree, branch, baseCommit, peer, plain)
	}
	wmu := d.worktreeLock(worktree)
	wmu.Lock()
	defer wmu.Unlock()
	return d.removeWorktreePath(ctx, agentID, repo, worktree, branch, baseCommit, peer, plain)
}

// removeWorktreePath removes a worktree when it is clean and deletes its branch unless it holds work. Nothing
// is ever forced: a dirty worktree, one with ignored data (ignoredData), or one git refuses to remove, stays. A plain agent's branch also goes once what it
// holds is in the repo's default branch (it was merged: its run and branch are made at each "New agent", and nothing
// else would ever clear them).
func (d *Daemon) removeWorktreePath(ctx context.Context, agentID, repo, worktree, branch, baseCommit string, peer, plain bool) *v1.WorktreeOutcome {
	o := &v1.WorktreeOutcome{AgentId: agentID, Worktree: worktree, Branch: branch, BranchKept: true}
	if worktree != "" {
		// The launch has ended: drop the worktree's entry from grok's trust store even when the worktree
		// itself stays (a kept branch, a peer's checkout), so a head or clone does not stay trusted in the
		// user's own grok between launches. The next launch's --trust re-adds it. Only the worktree entry:
		// its repo's may be the user's own interactive trust.
		d.pruneGrokTrust(worktree)
	}
	if worktree == "" || repo == "" {
		o.Reason = "no worktree recorded"
		return o
	}
	if peer {
		o.Reason = "a peer's worktree is kept: it is the peer's, not this run's"
		return o
	}
	var status string
	var err error
	_, statErr := os.Stat(worktree)
	gone := errors.Is(statErr, os.ErrNotExist) // not the text of git's error: it follows the locale
	if !gone {
		status, err = git(ctx, worktree, "status", "--porcelain")
	}
	switch {
	case err != nil:
		o.Reason = "can't read its status: " + firstLine(err.Error())
		return o
	case gone:
		// Git still lists it, and would not delete the branch of a worktree it lists.
		_, _ = git(ctx, repo, "worktree", "prune")
		o.WorktreeRemoved = true
		o.Reason = "its worktree was already gone"
	case status != "":
		o.Reason = "uncommitted changes: the worktree and its branch stay"
		return o
	default:
		// Deleting a run or an agent goes on without its row, so the answer says what stays, where, and how it goes.
		if why := ignoredData(ctx, repo, worktree); why != "" {
			o.Reason = fmt.Sprintf("%s: the worktree and its branch stay (`%s` removes it)", why, removeCommand(repo, worktree))
			return o
		}
		if _, err := git(ctx, repo, "worktree", "remove", worktree); err != nil {
			o.Reason = "git would not remove it: " + firstLine(err.Error())
			return o
		}
		o.WorktreeRemoved = true
	}
	if branch == "" {
		return o
	}
	// Its commits being in the default branch, deleting it loses nothing (a branch the default has not got stays).
	// A branch that is gone already (a run stopped before) has nothing to keep.
	// (Only when the repo itself reads: if it moved, the branch may be there.)
	_, gitDirErr := git(ctx, repo, "rev-parse", "--git-dir")
	if _, err := git(ctx, repo, "rev-parse", "--verify", "-q", "refs/heads/"+branch); err != nil && gone && gitDirErr == nil {
		o.BranchKept = false
		o.Reason = "its branch was already gone"
		return o
	}
	if !plain || !branchMerged(ctx, repo, branch) {
		if has, why := branchHasWork(ctx, repo, branch, baseCommit); has {
			o.Reason = why
			return o
		}
	}
	if _, err := git(ctx, repo, "branch", "-D", branch); err != nil {
		o.Reason = "couldn't delete its branch: " + firstLine(err.Error())
		return o
	}
	o.BranchKept = false
	return o
}

// branchMerged says whether a branch holds nothing a default branch of a remote of the repo (`origin/HEAD`, `origin/main`
// or `origin/master`, as the repo last saw them: any of those that exist) has not: every commit of it is in the default
// branch, or merging it into the default branch changes nothing (`merge-tree`: the merge's tree is the default's own),
// which is what a squash or a rebase merge leaves, as the branch's own commits are not in the default branch then.
func branchMerged(ctx context.Context, repo, branch string) bool {
	tip, err := git(ctx, repo, "rev-parse", "--verify", "-q", "refs/heads/"+branch)
	if err != nil || tip == "" {
		return false
	}
	for _, ref := range []string{"refs/remotes/origin/HEAD", "refs/remotes/origin/main", "refs/remotes/origin/master"} {
		if _, err := git(ctx, repo, "rev-parse", "--verify", "-q", ref); err != nil {
			continue
		}
		if gitIsAncestor(ctx, repo, tip, ref) || mergeAddsNothing(ctx, repo, ref, tip) {
			return true
		}
	}
	return false
}

// treeOf is the tree a commit has ("" when git can't say).
func treeOf(ctx context.Context, repo, commit string) string {
	out, err := gitRO(ctx, repo, "rev-parse", "--verify", "-q", commit+"^{tree}")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// mergeAddsNothing says whether merging `tip` into `ref` would leave `ref`'s tree as it is: the change the branch made is
// already there (a conflict, or a git too old for `merge-tree --write-tree`, says no).
func mergeAddsNothing(ctx context.Context, repo, ref, tip string) bool {
	// A branch whose commits change no file (empty ones) has no change that could be "already there": its commits are its
	// own work, kept as before.
	if base, err := gitRO(ctx, repo, "merge-base", ref, tip); err != nil || base == "" || treeOf(ctx, repo, base) == treeOf(ctx, repo, tip) {
		return false
	}
	merged, err := gitRO(ctx, repo, "merge-tree", "--write-tree", ref, tip)
	if err != nil {
		return false
	}
	own := treeOf(ctx, repo, ref)
	return own != "" && strings.TrimSpace(strings.SplitN(merged, "\n", 2)[0]) == own
}

// branchHasWork reports whether a branch is worth keeping: it moved past the commit it started at (its own work,
// even when another branch stacked on it reaches the same commits), or a remote branch of its name exists (it was
// pushed, so it may back a PR).
func branchHasWork(ctx context.Context, repo, branch, baseCommit string) (bool, string) {
	// A remote branch of its name means it was pushed. (Not "has an upstream": a worktree started from origin/main
	// has that one for free.)
	if refs, err := git(ctx, repo, "for-each-ref", "--format=%(refname)", "refs/remotes/*/"+branch); err == nil && refs != "" {
		return true, "its branch was pushed: kept"
	}
	tip, err := git(ctx, repo, "rev-parse", "--verify", "-q", "refs/heads/"+branch)
	if err != nil || tip == "" {
		return true, "can't read its branch: kept"
	}
	if baseCommit != "" {
		if tip != baseCommit {
			return true, "its branch has commits of its own: kept"
		}
		return false, ""
	}
	// An agent recorded without its start: commits reachable from the branch and from no other branch or remote.
	cmd := proc.CommandContext(ctx, "git", "-C", repo, "rev-list", "--count", "refs/heads/"+branch,
		"--not", "--exclude="+branch, "--branches", "--remotes")
	if b, err := cmd.Output(); err != nil || strings.TrimSpace(string(b)) != "0" {
		return true, "its branch has commits of its own: kept"
	}
	return false, ""
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// retireReviewersOfPR retires the reviewers of a PR that merged or closed: the review is over, and nothing will
// ask them again. A reviewer still on a turn, or with mail unread, is left: it is looked at again when the PR is
// next read.
func (d *Daemon) retireReviewersOfPR(ctx context.Context, runID, prURL, state string) {
	asks, err := prAsksByKey(d.store.Read(ctx), prURL)
	if err != nil {
		return
	}
	done := map[string]bool{}
	for _, ask := range asks {
		if ask.RunId != runID {
			continue
		}
		for _, m := range ask.Members {
			if m.AgentId == "" || done[m.AgentId] {
				continue
			}
			done[m.AgentId] = true
			if cur, err := d.store.Read(ctx).GetAgent(m.AgentId); err != nil || stopped(cur) {
				continue // the common case once a PR has merged: nothing to write
			}
			if err := d.retireReviewer(ctx, m.AgentId, "its PR "+state); err != nil && ctx.Err() == nil {
				d.log.Warn("retiring a reviewer of a finished PR", "agent", m.Name, "err", err)
			}
		}
	}
}

// retireReviewer retires one idle reviewer, re-checking under the agent's lock and inside the write that nothing
// arrived for it since (the rule autoRetire keeps).
func (d *Daemon) retireReviewer(ctx context.Context, agentID, reason string) error {
	mu := d.agentLock(agentID)
	mu.Lock()
	defer mu.Unlock()
	retired := false
	err := d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		a, err := tx.GetAgent(agentID)
		if errors.Is(err, store.ErrNotFound) {
			return nil // gone
		}
		if err != nil {
			return err
		}
		if a.Role != v1.AgentRole_AGENT_ROLE_REVIEWER || a.Peer || !atPrompt(a.State) || a.PendingReopen != nil {
			return nil
		}
		if unread, err := tx.Inbox(a.Id, false); err != nil || len(ringable(unread)) > 0 {
			return err
		}
		retired, err = d.retireTx(tx, a, reason)
		return err
	})
	if err != nil || !retired {
		return err
	}
	return d.finishRetire(ctx, agentID)
}
