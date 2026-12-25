package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/notice"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// A full disk stops every agent at once (a worktree, a build, a conversation file all fail to write), and agent-mesh is one
// of the things that fills it: a worktree per agent with its dependencies and builds. So when a watched disk (the one with the
// daemon's state or its temp dir, the Windows drive under WSL, the build host's) passes `housekeeping.disk_alert_percent` used, the root of each open run gets one
// `[mesh alert disk]` info and the user one notice. A disk's alert is not repeated while it stays over the line, nor
// after a restart (the daemon keeps that it was sent in the store's meta table): only after it dropped below and passed it again.

// diskAlertMeta is the meta key (with each watched disk's own ending) that holds "1" while an alert for the disk being over the line was sent.
const diskAlertMeta = "disk_alerted"

// diskUsedPercent is how full the filesystem that holds path is, as `df` counts it: what is used of what the user can use.
func diskUsedPercent(path string) (used float64, ok bool) {
	total, free, avail, ok := diskSpace(path)
	if !ok {
		return 0, false
	}
	usedBlocks := total - free
	usable := usedBlocks + avail
	if usable <= 0 {
		return 0, false
	}
	return 100 * usedBlocks / usable, true
}

// watchedDisk is one disk (or a group told of as one) with an alert of its own: one that stays full does not silence another.
type watchedDisk struct {
	key   string  // what the meta key of its alert ends in
	used  float64 // percent
	where string
	leads bool   // the open runs' roots are told too, not only the user
	what  string // what the reader can do
}

func (d *Daemon) watchedDisks() []watchedDisk {
	var out []watchedDisk
	// Both the state's disk and the temp dir: /tmp is memory on some hosts and fills long before the state's disk.
	own := watchedDisk{leads: true, what: "Agents stop when it is full. The daemon removes retired agents' worktrees, old database backups, idle " +
		"worktrees' dependency folders, unused build folders, the Go cache over its cap and leftover temp folders by itself (the `housekeeping.*` settings); " +
		"`mesh disk` lists what is left, by part, with the worktrees that hold work and the command that removes each, and the open runs, which are the user's to close or delete."}
	for _, w := range []struct{ path, where string }{{d.paths.Dir, "The disk that holds the daemon's state"}, {os.TempDir(), "The temp dir"}} {
		if u, ok := diskUsedPercent(w.path); ok && (own.where == "" || u > own.used) {
			own.used, own.where = u, w.where
		}
	}
	if own.where == "The temp dir" {
		if note := deletedTempNote(os.TempDir()); note != "" {
			own.what += " " + note
		}
	}
	if own.where != "" {
		out = append(out, own)
	}
	if hkHome() == "" {
		return out
	}
	if drive := windowsDrive(); drive != "" {
		if u, ok := diskUsedPercent(drive); ok {
			out = append(out, watchedDisk{key: "_windows", used: u, where: "The Windows drive C:",
				what: "WSL and every agent stop when it is full. WSL's disk is a file on it that does not shrink by itself: `mesh disk` shows the sizes, https://github.com/Luisotee/agent-mesh/blob/main/docs/wsl-disk.md how to compact it."})
		}
	}
	if r, ok := d.offloadDisk(); ok {
		out = append(out, watchedDisk{key: "_build_host", used: r.UsedPercent, where: "The disk of the build host " + r.Host, leads: true,
			what: fmt.Sprintf("The offload user's files hold %s of it, and `mesh offload` cleans what it leaves there by itself: the rest is the host's own.", sizeText(r.OwnBytes))})
	}
	return out
}

// diskAlertPass is the check, run with the reserve alerts.
func (d *Daemon) diskAlertPass(ctx context.Context) {
	r := d.store.Read(ctx)
	limit, err := d.settingInt(r, "housekeeping.disk_alert_percent")
	if err != nil || limit <= 0 {
		return
	}
	for _, w := range d.watchedDisks() {
		key := diskAlertMeta + w.key
		v, merr := r.Meta(key)
		if merr != nil && !errors.Is(merr, store.ErrNotFound) {
			return // unread: an alert is not sent on a guess
		}
		if w.used < float64(limit) {
			if v == "1" {
				_ = d.putDiskAlerted(ctx, key, "")
			}
			continue
		}
		if v == "1" {
			continue
		}
		// Marked before it is told: a failed send does not repeat every pass, a restart in between is told once more at most.
		if err := d.putDiskAlerted(ctx, key, "1"); err != nil {
			return
		}
		d.sendDiskAlert(ctx, w, limit)
		// Room is needed now, not at the next pass; but never as the first pass of an install (housekeepingStart).
		if w.key == "" && d.hkPassed.Load() {
			d.goBG(func() {
				d.tmpSweepPass(ctx, "disk_pressure")
				d.housekeepingPassTrigger(ctx, "disk_pressure")
			})
		}
	}
}

func (d *Daemon) putDiskAlerted(ctx context.Context, key, v string) error {
	return d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error { return tx.PutMeta(key, v) })
}

func (d *Daemon) sendDiskAlert(ctx context.Context, w watchedDisk, limit int) {
	r := d.store.Read(ctx)
	runs, err := r.ListRuns(false) // the open ones
	if err != nil {
		return
	}
	agents, err := r.ListAgents("")
	if err != nil {
		return
	}
	open := map[string]bool{}
	firstRun := ""
	for _, run := range runs {
		open[run.Id] = true
		if firstRun == "" {
			firstRun = run.Id
		}
	}
	body := fmt.Sprintf("[mesh alert disk] %s is %.0f%% used (the line is %d%%). Tell the user. %s Nothing for you to send; this is told once until the disk drops below the line and passes it again.",
		w.where, w.used, limit, w.what)
	for _, a := range agents {
		if !w.leads || a.Role != v1.AgentRole_AGENT_ROLE_ROOT || !open[a.RunId] || stopped(a) {
			continue
		}
		delivered := false
		err := d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error {
			cur, err := tx.GetAgent(a.Id)
			if err != nil || stopped(cur) {
				return nil
			}
			if _, err := storeMessage(tx, cur, v1.MessageType_MESSAGE_TYPE_INFO, body); err != nil {
				return err
			}
			delivered = true
			return nil
		})
		if err == nil && delivered {
			d.deliverSoon(a.Id)
		}
	}
	n := &notice.Notice{Kind: notice.Error, Title: fmt.Sprintf("%s is %.0f%% full", w.where, w.used),
		Body: w.what,
		Tab:  notice.TabOverview, ForUser: true, Tag: "disk" + w.key}
	if d.push != nil {
		d.push.announce(ctx, &v1.Event{RunId: firstRun}, n)
	} else {
		_, _ = d.record(ctx, firstRun, n)
	}
}
