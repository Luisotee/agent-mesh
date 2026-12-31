package daemon

import (
	"context"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// A run nobody came back to stays open for ever: only StopRun closes one, and an idle retire leaves the run around its
// agents open. Each open run is polled by the apps and by the PR feedback pass, and none is ever pruned. So once a
// run has had no event for `housekeeping.close_idle_runs_hours` (`housekeeping.close_waiting_runs_days` when something
// still waits on the user), and nothing in it can run, the pass closes it as a stop by hand would. The user undoes it by
// writing to one of its agents or resuming one (`reopenRunForUser`); the existing `prune_ended_runs_days` is the only
// way it is ever lost.

// closeIdleRunsMax bounds the closes of one pass (each removes worktrees and stops remote mirrors); the rest wait for the next hour.
const closeIdleRunsMax = 10

// closeIdleRunsPass closes the forgotten runs (see the comment above), one after another.
func (d *Daemon) closeIdleRunsPass(ctx context.Context) {
	r := d.store.Read(ctx)
	idleHours, err := d.settingInt(r, "housekeeping.close_idle_runs_hours")
	if err != nil || idleHours <= 0 {
		return
	}
	waitDays, err := d.settingInt(r, "housekeeping.close_waiting_runs_days")
	if err != nil {
		return // nothing is closed on a guess
	}
	runs, err := r.ListRuns(false)
	if err != nil {
		return
	}
	now := d.now()
	idleCutoff := now.Add(-time.Duration(idleHours) * time.Hour)
	waitCutoff := now.Add(-time.Duration(waitDays) * 24 * time.Hour)
	if waitCutoff.After(idleCutoff) {
		waitCutoff = idleCutoff // the wait is never shorter than the idle time
	}
	closed := 0
	for _, run := range runs {
		if ctx.Err() != nil || closed >= closeIdleRunsMax {
			break
		}
		if run.Status != v1.RunStatus_RUN_STATUS_OPEN || run.Setup || run.CreatedBy.GetClass() == v1.ActorClass_ACTOR_CLASS_HOST {
			continue // the setup run stays, and a guest run is the guest reaper's
		}
		last, err := r.RunLastEventAt(run.Id)
		if err != nil {
			continue
		}
		if last.IsZero() {
			last = run.CreatedAt.AsTime()
		}
		if last.After(idleCutoff) {
			continue
		}
		busy, waiting := d.runPending(r, run)
		if busy || (waiting && (waitDays <= 0 || last.After(waitCutoff))) {
			continue // waitDays 0: a run with something waiting on the user is never closed
		}
		// requireEnded: re-checked under every agent's lock, so a run with a process since the read is refused, not stopped.
		d.idleClosed.Store(run.Id, true)
		if _, _, err := d.stopRun(auth.WithActor(ctx, meshdActor), connect.NewRequest(&v1.StopRunRequest{RunId: run.Id}), true); err != nil {
			d.idleClosed.Delete(run.Id)
			d.log.Info("an idle run was not closed", "run", run.Id, "err", firstLine(err.Error()))
			continue
		}
		closed++
		d.log.Info("closed a forgotten run", "run", run.Id, "title", run.Title, "idle_since", last)
	}
	if closed > 0 {
		d.log.Info("forgotten runs closed", "closed", closed)
	}
}

// runPending says whether something in an open run could still run or fire (busy: a process, a held task, a queued
// prompt, an open or queued ask, a project start not done, an enabled schedule aimed at it), and whether something waits on the user (a plan or
// question no answer followed). A read that fails counts as busy: nothing is closed on a guess.
func (d *Daemon) runPending(r store.Reader, run *v1.Run) (busy, waiting bool) {
	agents, err := r.ListAgents(run.Id)
	if err != nil {
		return true, false
	}
	if run.LeadId != "" {
		lead, err := r.GetAgent(run.LeadId)
		if err != nil {
			return true, false
		}
		agents = append(agents, lead) // the lead of a run it was handed: its process, prompts and mail keep the run open
	}
	for _, a := range agents {
		if led, err := ledRuns(r, a.Id); err != nil || len(led) > 0 && a.Id != run.LeadId {
			return true, false // it leads another open run
		}
		if hasProcess(a) || a.Waits != nil {
			return true, false
		}
		qs, err := r.QueuedPrompts(a.Id)
		if err != nil || len(qs) > 0 {
			return true, false
		}
		// An open pull request still gets its reviews and failing checks told to the worker while the run is open.
		prs, err := r.AgentPRs(a.Id)
		if err != nil {
			return true, false
		}
		for _, pr := range prs {
			waiting = waiting || pr.State == "open"
		}
		if a.Role == v1.AgentRole_AGENT_ROLE_ROOT {
			open, err := r.Waiting(a.Id)
			if err != nil {
				return true, false
			}
			waiting = waiting || len(open) > 0
		}
	}
	if held, err := r.HeldTasks(run.Id); err != nil || len(held) > 0 {
		return true, false
	}
	asks, err := r.RunAsks(run.Id)
	if err != nil {
		return true, false
	}
	for _, a := range asks {
		if a.Status == v1.AskStatus_ASK_STATUS_OPEN || a.Status == v1.AskStatus_ASK_STATUS_QUEUED {
			return true, false
		}
	}
	starts, err := r.ListProjectStarts()
	if err != nil {
		return true, false
	}
	for _, s := range starts {
		if s.RunId == run.Id && s.State != v1.ProjectStartState_PROJECT_START_STATE_DONE && !startIsOld(s, d.now()) {
			return true, false // a clone on its way, or a failed start whose message waits to be tried again
		}
	}
	scheds, err := r.ListSchedules()
	if err != nil {
		return true, false
	}
	for _, s := range scheds {
		if s.Enabled && (s.GetTarget().GetRunId() == run.Id || s.GetTrigger().GetEvent().GetRunId() == run.Id) {
			return true, false
		}
	}
	if ps, err := r.OpenPromises(); err != nil {
		return true, false
	} else {
		for _, p := range ps {
			if p.WaiterRunId == run.Id || p.PromiserRunId == run.Id {
				return true, false // word is owed or waited on in this run: not forgotten
			}
		}
	}
	asked, err := r.Waiting(userRecipient)
	if err != nil {
		return true, false
	}
	for _, m := range asked {
		if m.RunId == run.Id {
			waiting = true
		}
	}
	return false, waiting
}

// reopenRunForUser opens the closed run of an agent the user is writing to or resuming, so the agent comes back in it:
// the undo of `closeIdleRunsPass` (and of a stop by hand). Only a user's own call does it (a device, never an agent or a
// daemon pass); the setup run and a guest run stay as they are. The apps take the run from its `RunStarted` event.
func (d *Daemon) reopenRunForUser(ctx context.Context, actor *v1.Actor, a *v1.Agent) error {
	if actor == nil || actor.Class != v1.ActorClass_ACTOR_CLASS_DEVICE || a == nil {
		return nil
	}
	run, err := d.store.Read(ctx).GetRun(a.RunId)
	if err != nil || run.Status != v1.RunStatus_RUN_STATUS_CLOSED || run.Setup || run.CreatedBy.GetClass() == v1.ActorClass_ACTOR_CLASS_HOST {
		return nil
	}
	d.idleClosed.Delete(run.Id)
	return d.store.Write(ctx, actor, "", func(tx *store.Tx) error {
		cur, err := tx.GetRun(run.Id)
		if err != nil || cur.Status != v1.RunStatus_RUN_STATUS_CLOSED {
			return nil
		}
		cur.Status = v1.RunStatus_RUN_STATUS_OPEN
		if err := tx.UpdateRun(cur); err != nil {
			return err
		}
		_, err = tx.AppendEvent(&v1.Event{RunId: cur.Id, Payload: &v1.Event_RunStarted{RunStarted: &v1.RunStarted{Run: cur}}})
		return err
	})
}
