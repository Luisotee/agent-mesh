package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/notice"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// A full disk stops every agent at once (a worktree, a build, a conversation file all fail to write), and agent-mesh is one
// of the things that fills it: a worktree per agent with its dependencies and builds. So when the filesystem that holds the
// daemon's state or its temp dir passes `housekeeping.disk_alert_percent` used, the root of each open run gets one
// `[mesh alert disk]` info and the user one notice. The alert is not repeated while a watched disk stays over the line, nor
// after a restart (the daemon keeps that it was sent in the store's meta table): only after every watched disk dropped below
// and one passed it again.

// diskAlertMeta is the meta key that holds "1" while an alert for the disk being over the line was sent.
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

// diskAlertPass is the check, run with the reserve alerts.
func (d *Daemon) diskAlertPass(ctx context.Context) {
	r := d.store.Read(ctx)
	limit, err := d.settingInt(r, "housekeeping.disk_alert_percent")
	if err != nil || limit <= 0 {
		return
	}
	// Both the state's disk and the temp dir: /tmp is memory on some hosts and fills long before the state's disk.
	watched := []struct{ path, where string }{
		{d.paths.Dir, "The disk that holds the daemon's state"},
		{os.TempDir(), "The temp dir"},
	}
	used, where := 0.0, ""
	seen := map[string]bool{}
	for _, w := range watched {
		p := filepath.Clean(w.path)
		if p == "" || p == "." || seen[p] {
			continue
		}
		seen[p] = true
		u, ok := diskUsedPercent(p)
		if !ok {
			continue
		}
		if where == "" || u > used {
			used, where = u, w.where
		}
	}
	if where == "" {
		return
	}
	v, merr := r.Meta(diskAlertMeta)
	if merr != nil && !errors.Is(merr, store.ErrNotFound) {
		return // unread: an alert is not sent on a guess
	}
	alerted := v == "1"
	if used < float64(limit) {
		if alerted {
			_ = d.putDiskAlerted(ctx, "")
		}
		return
	}
	if alerted {
		return
	}
	// Marked before it is told: a failed send does not repeat every pass, a restart in between is told once more at most.
	if err := d.putDiskAlerted(ctx, "1"); err != nil {
		return
	}
	d.sendDiskAlert(ctx, used, limit, where)
}

func (d *Daemon) putDiskAlerted(ctx context.Context, v string) error {
	return d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error { return tx.PutMeta(diskAlertMeta, v) })
}

func (d *Daemon) sendDiskAlert(ctx context.Context, used float64, limit int, where string) {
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
	body := fmt.Sprintf("[mesh alert disk] %s is %.0f%% used (the line is %d%%). "+
		"Tell the user: agents stop when it is full. The daemon removes retired agents' worktrees, old database backups, idle "+
		"worktrees' dependency folders, the Go cache over its cap and its own leftover temp folders by itself (`retired.archive_after_hours`, "+
		"the `housekeeping.*` settings); `mesh disk` lists what is left, by part, and the open runs with their size, which are the "+
		"user's to close or delete; anything else big is theirs to decide on. Nothing for you to send; this is told once until the disk drops below the line and passes it again.", where, used, limit)
	for _, a := range agents {
		if a.Role != v1.AgentRole_AGENT_ROLE_ROOT || !open[a.RunId] || stopped(a) {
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
	n := &notice.Notice{Kind: notice.Error, Title: fmt.Sprintf("The disk is %.0f%% full", used),
		Body: "A disk agent-mesh uses passed the warning line. It removes retired agents' worktrees, old backups, idle dependency folders and its leftover temp folders by itself; `mesh disk` shows what is left.",
		Tab:  notice.TabOverview, ForUser: true, Tag: "disk"}
	if d.push != nil {
		d.push.announce(ctx, &v1.Event{RunId: firstRun}, n)
	} else {
		_, _ = d.record(ctx, firstRun, n)
	}
}
