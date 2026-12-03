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

// retiredSince is when an agent was retired: its newest `AgentRetired` event, else its last activity.
func (d *Daemon) retiredSince(ctx context.Context, a *v1.Agent) time.Time {
	t := a.LastActivity.AsTime()
	evs, err := d.store.Read(ctx).ListEvents(a.RunId)
	if err != nil {
		return t
	}
	for _, ev := range evs {
		if ev.AgentId == a.Id && ev.GetAgentRetired() != nil && ev.Time != nil && ev.Time.AsTime().After(t) {
			t = ev.Time.AsTime()
		}
	}
	return t
}

// archiveRetiredPass archives the retired workers and roots older than their settings. A refusal is the work it protects: it is
// skipped, and told once per agent in the log.
func (d *Daemon) archiveRetiredPass(ctx context.Context) { d.archiveRetiredAt(ctx, d.now()) }

// archiveRetiredAt is the pass as of a time (a test moves it).
func (d *Daemon) archiveRetiredAt(ctx context.Context, now time.Time) {
	workerHours, err := d.settingInt(d.store.Read(ctx), "retired.archive_after_hours")
	if err != nil {
		workerHours = 0
	}
	leadHours, err := d.settingInt(d.store.Read(ctx), "retired.archive_after_hours_lead")
	if err != nil {
		leadHours = 0
	}
	if workerHours <= 0 && leadHours <= 0 {
		return
	}
	agents, err := d.store.Read(ctx).AllAgents()
	if err != nil {
		return
	}
	actx := auth.WithActor(ctx, &v1.Actor{Class: v1.ActorClass_ACTOR_CLASS_DEVICE, Id: "retire-ttl", Name: "mesh"})
	for _, a := range agents {
		if ctx.Err() != nil {
			return
		}
		hours := workerHours
		switch a.Role {
		case v1.AgentRole_AGENT_ROLE_WORKER:
		case v1.AgentRole_AGENT_ROLE_ROOT:
			hours = leadHours
		default:
			continue
		}
		cutoff := now.Add(-time.Duration(hours) * time.Hour)
		if hours <= 0 || a.State != v1.AgentState_AGENT_STATE_RETIRED || a.Archived || a.PendingReopen != nil ||
			a.LastActivity.AsTime().After(cutoff) || a.Worktree == "" {
			continue
		}
		if d.archivable(ctx, a) != nil || d.retiredSince(ctx, a).After(cutoff) {
			continue
		}
		if _, err := d.ArchiveAgent(actx, connect.NewRequest(&v1.ArchiveAgentRequest{Agent: a.Id})); err != nil {
			if _, told := d.archiveTold.LoadOrStore(a.Id, true); !told {
				d.log.Info("a retired agent's worktree stays", "agent", a.Name, "why", errMessage(err))
			}
			continue
		}
		d.log.Info("archived a retired agent", "agent", a.Name, "after_hours", hours)
	}
}
