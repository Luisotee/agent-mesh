//go:build darwin

package update

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
)

// Available says whether this host can install an update unattended.
func Available() error { return nil }

// Launch starts the applier in its own session, so it is not killed when the daemon it replaces is stopped.
func Launch(exe, planPath string) error {
	cmd := exec.Command(exe, "--apply-update", planPath)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Env = os.Environ()
	if devNull, err := os.OpenFile(os.DevNull, os.O_RDWR, 0); err == nil {
		cmd.Stdin, cmd.Stdout, cmd.Stderr = devNull, devNull, devNull
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

func launchDir() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "Library", "LaunchAgents")
}

func serviceFiles() []string {
	dir := launchDir()
	return []string{
		filepath.Join(dir, "dev.agentmesh.meshd.plist"),
		filepath.Join(dir, "dev.agentmesh.term.plist"),
	}
}

func snapshotService(p Plan, prev string) error {
	for _, f := range serviceFiles() {
		if _, err := os.Stat(f); err != nil {
			continue
		}
		if err := copyTree(f, filepath.Join(prev, "service", f)); err != nil {
			return err
		}
	}
	return nil
}

func restoreService(p Plan, prev string, logf func(string, ...any)) error {
	for _, f := range serviceFiles() {
		src := filepath.Join(prev, "service", f)
		if _, err := os.Stat(src); err != nil {
			continue
		}
		if err := replaceTree(src, f); err != nil {
			return err
		}
	}
	return nil
}

func stopServiceForRestore(p Plan, logf func(string, ...any)) {
	_ = exec.Command("launchctl", "bootout", "gui/"+strconv.Itoa(os.Getuid())+"/dev.agentmesh.meshd").Run()
}

func restartService(p Plan, logf func(string, ...any)) error {
	domain := "gui/" + strconv.Itoa(os.Getuid())
	_ = exec.Command("launchctl", "bootout", domain+"/dev.agentmesh.meshd").Run()
	// bootout returns before the label is free; bootstrap right after it fails with an I/O error (as install.sh notes).
	for i := 0; i < 10; i++ {
		if err := exec.Command("launchctl", "print", domain+"/dev.agentmesh.meshd").Run(); err != nil {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	plist := filepath.Join(launchDir(), "dev.agentmesh.meshd.plist")
	if out, err := exec.Command("launchctl", "bootstrap", domain, plist).CombinedOutput(); err != nil {
		return fmt.Errorf("launchctl bootstrap: %v: %s", err, out)
	}
	return nil
}
