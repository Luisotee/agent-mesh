//go:build linux

package daemon

import (
	"context"
	"fmt"
	"os/exec"
	"strconv"
	"time"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

// ── the user journal ──

// hkJournal runs `journalctl --user --vacuum-time` weekly: the user journal holds the daemon's own log.
func (d *Daemon) hkJournal(ctx context.Context, apply bool) []*v1.HousekeepingItem {
	days, err := d.settingInt(d.store.Read(ctx), "housekeeping.journal_days")
	if err != nil || days <= 0 || hkHome() == "" {
		return nil
	}
	bin, err := exec.LookPath("journalctl")
	if err != nil {
		return nil
	}
	if !apply {
		return []*v1.HousekeepingItem{runItem("journal", "journalctl --user", 0, "drop the user journal older than "+strconv.Itoa(days)+" days, weekly")}
	}
	if !d.hkDue(ctx, "journal", 7*24*time.Hour) {
		return nil
	}
	cctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if out, err := exec.CommandContext(cctx, bin, "--user", fmt.Sprintf("--vacuum-time=%dd", days)).CombinedOutput(); err != nil {
		return []*v1.HousekeepingItem{keepItem("journal", "journalctl --user", 0, firstLine(string(out)))}
	}
	return []*v1.HousekeepingItem{runItem("journal", "journalctl --user", 0, "")}
}
