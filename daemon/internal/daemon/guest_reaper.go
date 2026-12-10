package daemon

import (
	"context"
	"errors"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// guestReapEvery is how often this host looks at its guest runs; the age setting decides when one goes.
const guestReapEvery = time.Hour

// guestReaperLoop closes guest runs nobody leads any more: the calling host's token is revoked or gone (a removed
// pairing, a reinstalled daemon), or the run has only its bridge root and no event for the configured hours. A
// run with any agent of its own is never closed by age.
func (d *Daemon) guestReaperLoop(ctx context.Context) {
	t := time.NewTicker(guestReapEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			d.reapGuestRuns(ctx)
		}
	}
}

// reapGuestRuns makes one pass of the guest-run reaper.
func (d *Daemon) reapGuestRuns(ctx context.Context) {
	rows, err := d.store.Read(ctx).ListGuestRuns()
	if err != nil {
		d.log.Warn("guest runs: read the table", "err", err)
		return
	}
	hours, err := d.settingInt(d.store.Read(ctx), "hosts.guest_run_stale_hours")
	if err != nil {
		d.log.Warn("guest runs: read the age setting", "err", err)
	}
	for _, g := range rows {
		r := d.store.Read(ctx)
		run, err := r.GetRun(g.RunID)
		if errors.Is(err, store.ErrNotFound) || (err == nil && run.Status != v1.RunStatus_RUN_STATUS_OPEN) {
			// Its run is closed already: the row is only a retry key nothing will use again.
			d.forgetGuestRun(ctx, g)
			continue
		}
		if err != nil {
			d.log.Warn("guest runs: read a run", "run", g.RunID, "err", err)
			continue
		}
		live, err := r.HasActiveToken(g.HostID)
		if err != nil {
			d.log.Warn("guest runs: read the creator token", "host", g.HostID, "err", err)
			continue
		}
		why := ""
		if !live {
			why = "the host that led it has no live token here"
		} else if hours > 0 {
			agents, err := r.ListAgents(g.RunID)
			if err != nil {
				d.log.Warn("guest runs: read its agents", "run", g.RunID, "err", err)
				continue
			}
			if len(agents) <= 1 { // only the bridge root, or nothing at all
				last, err := r.RunLastEventAt(g.RunID)
				if err != nil {
					d.log.Warn("guest runs: read its last event", "run", g.RunID, "err", err)
					continue
				}
				if d.now().Sub(last) > time.Duration(hours)*time.Hour {
					why = "it was left idle"
				}
			}
		}
		if why == "" {
			continue
		}
		// Close it as the host that created it: the same path CloseGuestRun takes, without the call.
		host := &v1.Actor{Class: v1.ActorClass_ACTOR_CLASS_HOST, Id: g.HostID, Name: "host " + g.HostID}
		ictx := auth.WithActor(ctx, host)
		if _, _, err := d.stopRun(ictx, connect.NewRequest(&v1.StopRunRequest{RunId: g.RunID}), false); err != nil {
			d.log.Warn("guest runs: close one", "run", g.RunID, "why", why, "err", err)
			continue
		}
		d.forgetGuestRun(ctx, g)
		d.log.Info("guest run closed", "run", g.RunID, "host", g.HostID, "why", why)
	}
}

// forgetGuestRun drops a guest run's retry row.
func (d *Daemon) forgetGuestRun(ctx context.Context, g store.GuestRun) {
	actor := &v1.Actor{Class: v1.ActorClass_ACTOR_CLASS_HOST, Id: g.HostID, Name: "host " + g.HostID}
	if err := d.store.Write(ctx, actor, "", func(t *store.Tx) error {
		return t.DeleteGuestRun(g.HostID, g.LocalRunID)
	}); err != nil {
		d.log.Warn("guest runs: forget one", "run", g.RunID, "err", err)
	}
}
