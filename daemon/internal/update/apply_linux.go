//go:build linux

package update

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"
)

// Available says whether this host can install an update unattended: a transient systemd user unit must be startable.
func Available() error {
	if _, err := exec.LookPath("systemd-run"); err != nil {
		return fmt.Errorf("systemd-run is missing: an update cannot run outside the daemon's own service")
	}
	return nil
}

// Launch starts the applier as a transient systemd user unit, so it outlives the daemon it replaces. The unit gets
// the daemon's resolved PATH (the login shell's), so the installer's PATH drop-in is not narrowed to systemd's own.
func Launch(exe, planPath string) error {
	run, err := exec.LookPath("systemd-run")
	if err != nil {
		return err
	}
	unit := "agent-mesh-update-" + strconv.FormatInt(time.Now().Unix(), 10)
	args := []string{"--user", "--quiet", "--collect", "--unit=" + unit,
		"--setenv=PATH=" + os.Getenv("PATH")}
	for _, key := range []string{"HOME", "XDG_RUNTIME_DIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME"} {
		if v := os.Getenv(key); v != "" {
			args = append(args, "--setenv="+key+"="+v)
		}
	}
	args = append(args, exe, "--apply-update", planPath)
	cmd := exec.Command(run, args...) //nolint:gosec // G702: run is systemd-run from PATH; every argument is a flag or a path this daemon owns.
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("systemd-run: %v: %s", err, out)
	}
	return nil
}

func unitDir() string {
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		home, _ := os.UserHomeDir()
		base = filepath.Join(home, ".config")
	}
	return filepath.Join(base, "systemd", "user")
}

func serviceFiles() []string {
	dir := unitDir()
	var out []string
	for _, unit := range []string{"agent-mesh.service", "agent-mesh-term.service"} {
		out = append(out, filepath.Join(dir, unit), filepath.Join(dir, unit+".d", "path.conf"))
	}
	return out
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
	if out, err := exec.Command("systemctl", "--user", "stop", "agent-mesh.service").CombinedOutput(); err != nil {
		logf("systemctl --user stop agent-mesh.service: %v: %s", err, out)
	}
}

func restartService(p Plan, logf func(string, ...any)) error {
	if err := exec.Command("systemctl", "--user", "daemon-reload").Run(); err != nil {
		logf("daemon-reload: %v", err)
	}
	out, err := exec.Command("systemctl", "--user", "restart", "agent-mesh.service").CombinedOutput()
	if err != nil {
		return fmt.Errorf("systemctl --user restart agent-mesh.service: %v: %s", err, out)
	}
	return nil
}
