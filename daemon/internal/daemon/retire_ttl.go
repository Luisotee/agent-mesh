package daemon

import (
	"context"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
)

// A retired worker costs its worktree (tens of MB to over a GB with its dependencies and builds), not its rows (about
// 50 KB with its messages and events) or its conversation (Claude Code keeps it 30 days). So after `retired.archive_after_hours`
// the daemon archives it (`ArchiveAgent`: the worktree goes, the branch and the rows stay, a message or ResumeAgent
// makes the worktree again). A retired root or plain agent waits longer (`retired.archive_after_hours_lead`): the user comes
// back to a lead's conversation more often. It never forces: an agent with uncommitted or unpushed work keeps its worktree
// and is tried again at the next pass; the user's own checkout (an adopted root) is never one of the daemon's worktrees,
// so it is skipped.
//
// The pass has no cap: one run archives every retired agent that is due, one after another, and says how many it archived
// and kept. An asker or reviewer is read-only and holds nothing to keep, so its worktree goes at once, not after hours
// (`archiveReadOnlyPass`, every retire tick); only a refusal (uncommitted changes, a shared worktree) keeps it, and it is
// tried again an hour later.

// archiveRetryAfter is how long a read-only agent whose archive was refused waits before the next try.
const archiveRetryAfter = time.Hour

// retiredTimes holds, per run, when each of its agents was last retired (its newest `AgentRetired` event), read once per run
// for a pass, not once per agent.
type retiredTimes map[string]map[string]time.Time

// retiredAt is when an agent was retired: its newest `AgentRetired` event, else its last activity.
func (d *Daemon) retiredAt(ctx context.Context, cache retiredTimes, a *v1.Agent) time.Time {
	byAgent, ok := cache[a.RunId]
	if !ok {
		byAgent = map[string]time.Time{}
		cache[a.RunId] = byAgent
		if evs, err := d.store.Read(ctx).ListEvents(a.RunId); err == nil {
			for _, ev := range evs {
				if ev.GetAgentRetired() != nil && ev.Time != nil && ev.Time.AsTime().After(byAgent[ev.AgentId]) {
					byAgent[ev.AgentId] = ev.Time.AsTime()
				}
			}
		}
	}
	t := a.LastActivity.AsTime()
	if r := byAgent[a.Id]; r.After(t) {
		t = r
	}
	return t
}

// archiveRetiredPass archives the retired workers and roots older than their settings (a closed run's sooner). A refusal is the work it protects: it is
// skipped, and told once per agent in the log.
func (d *Daemon) archiveRetiredPass(ctx context.Context) { d.archiveRetiredAt(ctx, d.now()) }

// archiveRetiredAt is the pass as of a time (a test moves it).
func (d *Daemon) archiveRetiredAt(ctx context.Context, now time.Time) {
	due := d.dueArchives(ctx, now)
	if len(due) == 0 {
		return
	}
	actx := auth.WithActor(ctx, &v1.Actor{Class: v1.ActorClass_ACTOR_CLASS_DEVICE, Id: "retire-ttl", Name: "mesh"})
	archived, kept := 0, 0
	for _, du := range due {
		if ctx.Err() != nil {
			break
		}
		if d.tryArchive(actx, du.agent) {
			archived++
			d.log.Info("archived a retired agent", "agent", du.agent.Name, "after_hours", du.hours)
		} else {
			kept++
		}
	}
	if archived+kept > 0 {
		d.log.Info("retired agents' worktrees", "archived", archived, "kept", kept)
	}
}

// dueArchive is a retired agent whose worktree is due to go, and the wait that made it due.
type dueArchive struct {
	agent *v1.Agent
	hours int
}

// dueArchives lists the retired workers and roots whose wait is over: `retired.archive_after_hours` (workers) or
// `retired.archive_after_hours_lead` (roots), or `housekeeping.closed_run_worktree_hours` when it is shorter and the agent's run
// is closed.
func (d *Daemon) dueArchives(ctx context.Context, now time.Time) []dueArchive {
	r := d.store.Read(ctx)
	workerHours, err := d.settingInt(r, "retired.archive_after_hours")
	if err != nil {
		workerHours = 0
	}
	leadHours, err := d.settingInt(r, "retired.archive_after_hours_lead")
	if err != nil {
		leadHours = 0
	}
	closedHours, err := d.settingInt(r, "housekeeping.closed_run_worktree_hours")
	if err != nil {
		closedHours = 0
	}
	if workerHours <= 0 && leadHours <= 0 && closedHours <= 0 {
		return nil
	}
	agents, err := r.AllAgents()
	if err != nil {
		return nil
	}
	closed := map[string]bool{}
	if closedHours > 0 {
		if runs, err := r.ListRuns(true); err == nil {
			for _, run := range runs {
				closed[run.Id] = run.Status == v1.RunStatus_RUN_STATUS_CLOSED
			}
		}
	}
	times := retiredTimes{}
	var due []dueArchive
	for _, a := range agents {
		if ctx.Err() != nil {
			break
		}
		hours := workerHours
		switch a.Role {
		case v1.AgentRole_AGENT_ROLE_WORKER:
		case v1.AgentRole_AGENT_ROLE_ROOT:
			hours = leadHours
		default:
			continue // an asker's or reviewer's goes at once (archiveReadOnlyPass)
		}
		if closed[a.RunId] && closedHours > 0 && (hours <= 0 || closedHours < hours) {
			hours = closedHours
		}
		cutoff := now.Add(-time.Duration(hours) * time.Hour)
		if hours <= 0 || a.State != v1.AgentState_AGENT_STATE_RETIRED || a.Archived || a.PendingReopen != nil ||
			a.LastActivity.AsTime().After(cutoff) || !d.ownWorktree(a) {
			continue
		}
		if d.retiredAt(ctx, times, a).After(cutoff) {
			continue
		}
		due = append(due, dueArchive{agent: a, hours: hours})
	}
	return due
}

// archiveReadOnlyPass removes the worktree of every retired asker and reviewer as soon as it is retired: it reads only and
// holds nothing to keep, and a resume makes the worktree again. It runs at each retire tick, so it looks first at what is
// in memory and only then at git; one that was refused (uncommitted changes, a shared worktree) is tried again an hour later.
func (d *Daemon) archiveReadOnlyPass(ctx context.Context) {
	agents, err := d.store.Read(ctx).AllAgents()
	if err != nil {
		return
	}
	var actx context.Context
	now := d.now()
	for _, a := range agents {
		if ctx.Err() != nil {
			return
		}
		if !holdsNothing(a) || a.State != v1.AgentState_AGENT_STATE_RETIRED || a.Archived || a.PendingReopen != nil || !d.ownWorktree(a) {
			continue
		}
		if at, ok := d.archiveRetry.Load(a.Id); ok && now.Before(at.(time.Time)) {
			continue
		}
		if actx == nil {
			actx = auth.WithActor(ctx, &v1.Actor{Class: v1.ActorClass_ACTOR_CLASS_DEVICE, Id: "retire-ttl", Name: "mesh"})
		}
		if d.tryArchive(actx, a) {
			d.archiveRetry.Delete(a.Id)
			d.log.Info("archived a retired reader's worktree", "agent", a.Name, "role", a.Role.String())
		} else {
			d.archiveRetry.Store(a.Id, now.Add(archiveRetryAfter))
		}
	}
}

// tryArchive archives one retired agent the way a user's call would (`archiveAgent`, so the same safety rules, and it refuses an agent that
// was brought back since the pass read it), and
// tells a refusal once in the log. It reports whether the worktree is gone.
func (d *Daemon) tryArchive(ctx context.Context, a *v1.Agent) bool {
	if _, err := d.archiveAgent(ctx, connect.NewRequest(&v1.ArchiveAgentRequest{Agent: a.Id}), true); err != nil {
		if _, told := d.archiveTold.LoadOrStore(a.Id, true); !told {
			d.log.Info("a retired agent's worktree stays", "agent", a.Name, "why", errMessage(err))
		}
		return false
	}
	return true
}
