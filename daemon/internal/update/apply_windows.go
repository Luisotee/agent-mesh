//go:build windows

package update

import (
	"fmt"
	"github.com/Luisotee/agent-mesh/daemon/internal/proc"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

const (
	createBreakawayFromJob = 0x01000000
	detachedProcess        = 0x00000008
	createNewProcessGroup  = 0x00000200
)

// Available says whether this host can install an update unattended. Whether the breakaway works is only known at
// launch: a job that forbids it makes CreateProcess fail, and the update is reported as unsupported then.
func Available() error { return nil }

// Launch starts the applier in its own process group, outside the logon task's job, strictly: if Windows refuses the
// breakaway (a job without JOB_OBJECT_LIMIT_BREAKAWAY_OK) the launch fails and is reported, never silently run in a
// job that stopping the task would kill.
func Launch(exe, planPath string) error {
	cmd := proc.Command(exe, "--apply-update", planPath)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: createBreakawayFromJob | detachedProcess | createNewProcessGroup,
	}
	cmd.Env = os.Environ()
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start the updater outside the task's job: %w", err)
	}
	return cmd.Process.Release()
}

func snapshotService(p Plan, prev string) error { return nil }

func restoreService(p Plan, prev string, logf func(string, ...any)) error { return nil }

func stopServiceForRestore(p Plan, logf func(string, ...any)) {
	_ = proc.Command("schtasks", "/End", "/TN", "agent-mesh").Run()
	time.Sleep(time.Second)
}

func restartService(p Plan, logf func(string, ...any)) error {
	mesh := filepath.Join(p.Lib, "bin", "mesh.exe")
	if _, err := os.Stat(mesh); err != nil {
		return err
	}
	out, err := proc.Command(mesh, "service", "install", "--from", p.Lib).CombinedOutput()
	if err != nil {
		return fmt.Errorf("mesh service install --from %s: %v: %s", p.Lib, err, out)
	}
	return nil
}
