//go:build darwin

package daemon

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"time"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

// ── the daemon's log ──

// launchdLogCap is the size over which a LaunchAgent's log file is emptied: launchd writes StandardOutPath and
// StandardErrorPath and never rotates them.
const launchdLogCap = 64 << 20

// hkJournal is the macOS counterpart of the weekly `journalctl --vacuum-time`: the daemon's log is a file of the
// LaunchAgent (`~/Library/Logs/agent-mesh/`, packaging/launchd), which nothing rotates, so each log over 64 MB is emptied
// once a week. `housekeeping.journal_days` > 0 switches it on, as it does the journal's (the number itself has no use here).
func (d *Daemon) hkJournal(ctx context.Context, apply bool) []*v1.HousekeepingItem {
	days, err := d.settingInt(d.store.Read(ctx), "housekeeping.journal_days")
	home := hkHome()
	if err != nil || days <= 0 || home == "" {
		return nil
	}
	dir := filepath.Join(home, "Library", "Logs", "agent-mesh")
	logs, _ := filepath.Glob(filepath.Join(dir, "*.log"))
	var big []string
	for _, p := range logs {
		if fi, err := os.Stat(p); err == nil && fi.Size() > launchdLogCap {
			big = append(big, p)
		}
	}
	if len(big) == 0 {
		return nil
	}
	if !apply {
		return []*v1.HousekeepingItem{runItem("journal", dir, 0, strconv.Itoa(len(big))+" log file(s) over 64 MB are emptied, weekly")}
	}
	if !d.hkDue(ctx, "journal", 7*24*time.Hour) {
		return nil
	}
	var items []*v1.HousekeepingItem
	for _, p := range big {
		if err := os.Truncate(p, 0); err != nil {
			items = append(items, keepItem("journal", p, 0, err.Error()))
			continue
		}
		items = append(items, runItem("journal", p, 0, "emptied"))
	}
	return items
}
