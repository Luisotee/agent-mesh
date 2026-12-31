package update

import (
	"context"
	"errors"
	"fmt"
	"github.com/Luisotee/agent-mesh/daemon/internal/proc"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/client"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
	"github.com/Luisotee/agent-mesh/daemon/internal/version"
)

// Apply runs the install from the plan file: download, verify, snapshot, install, wait for the new daemon, and roll
// back to the snapshot when it does not answer with the target version in time. It is run by the helper process the
// daemon starts (meshd --apply-update), never in the daemon itself.
func Apply(planPath string) error {
	var p Plan
	if err := ReadJSON(planPath, &p); err != nil {
		_ = os.Remove(planPath)
		return err
	}
	started := time.Now()
	if info, statErr := os.Stat(planPath); statErr == nil {
		started = info.ModTime()
	}
	dir := Dir(p.State)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		_ = os.Remove(planPath)
		return err
	}
	logFile, err := os.OpenFile(filepath.Join(dir, "apply.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		res := Result{Version: p.Version, At: time.Now(), Error: err.Error()}
		_ = WriteJSON(filepath.Join(dir, "result.json"), res)
		_ = os.Remove(planPath)
		return err
	}
	defer logFile.Close()
	logf := func(format string, args ...any) {
		fmt.Fprintf(logFile, "%s %s\n", time.Now().Format(time.RFC3339), fmt.Sprintf(format, args...))
	}
	logf("applying %s over %s (from %s)", p.Version, p.Current, planPath)
	res := Result{Version: p.Version, At: time.Now()}
	fail := func(err error, rolled bool) error {
		res.Error, res.RolledBack, res.OK = err.Error(), rolled, false
		_ = WriteJSON(filepath.Join(dir, "result.json"), res)
		_ = os.Remove(planPath)
		logf("failed: %v (rolled back: %v)", err, rolled)
		return err
	}

	staging := filepath.Join(dir, "staging-"+safeName(p.Version))
	_ = os.RemoveAll(staging)
	rel := &Release{Tag: p.Version, Assets: []Asset{
		{Name: p.ArchiveName, URL: p.ArchiveURL},
		{Name: p.SumsName, URL: p.SumsURL},
		{Name: p.SumsSigName, URL: p.SumsSigURL},
	}}
	tree, err := Download(context.Background(), HTTPClient(), rel, staging)
	if err != nil {
		return fail(err, false)
	}
	logf("verified and extracted %s", tree)

	prev := filepath.Join(dir, "prev", safeName(p.Current))
	_ = os.RemoveAll(prev)
	if err := snapshot(p, prev); err != nil {
		return fail(fmt.Errorf("snapshot: %w", err), false)
	}
	if err := snapshotService(p, prev); err != nil {
		logf("service snapshot: %v", err)
	}

	installErr := installRelease(p, tree, logf)
	if installErr == nil {
		installErr = waitVersion(p.State, p.Version, p.PriorInstance, 90*time.Second)
	}
	if installErr != nil {
		stopServiceForRestore(p, logf)
		moved, dbBackup := databaseMoved(p, started)
		if moved && dbBackup == "" {
			// The new build migrated the database past what the old one knows and left no pre-upgrade copy: keeping
			// the new files is the only state an old build could not open, so keep them rather than leave no daemon.
			logf("database moved to a newer schema and no pre-upgrade backup was found; keeping %s", p.Version)
			if rerr := restartService(p, logf); rerr != nil {
				logf("restart %s: %v", p.Version, rerr)
			}
			res.Message = fmt.Sprintf("kept %s: %v; its database schema is newer than %s and no pre-upgrade backup was found", p.Version, installErr, p.Current)
			return fail(fmt.Errorf("%v; kept the new release because its database schema is newer and no backup exists", installErr), false)
		}
		logf("install failed: %v; rolling back to %s", installErr, p.Current)
		if err := rollback(p, prev, dbBackup, logf); err != nil {
			return fail(fmt.Errorf("%v; rollback failed: %w", installErr, err), false)
		}
		if err := waitVersion(p.State, p.Current, "", 90*time.Second); err != nil {
			return fail(fmt.Errorf("%v; rolled back but the old daemon did not answer: %w", installErr, err), true)
		}
		res.Message = fmt.Sprintf("rolled back to %s: %v", p.Current, installErr)
		if moved {
			res.Message += "; restored the pre-upgrade database"
		}
		res.Message += "; the terminal host was left running its current program"
		return fail(installErr, true)
	}
	_ = os.RemoveAll(staging)
	_ = pruneSnapshots(filepath.Join(dir, "prev"), safeName(p.Current))
	res.OK = true
	res.Message = "updated to " + p.Version
	werr := WriteJSON(filepath.Join(dir, "result.json"), res)
	_ = os.Remove(planPath)
	if werr != nil {
		return werr
	}
	logf("done: now %s", p.Version)
	return nil
}

// pruneSnapshots keeps the snapshot just taken and removes earlier ones: after a successful install none is needed, and
// a full copy per version would grow the update directory without bound.
func pruneSnapshots(dir, keep string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.Name() == keep {
			continue
		}
		_ = os.RemoveAll(filepath.Join(dir, e.Name()))
	}
	return nil
}

func safeName(v string) string {
	out := make([]rune, 0, len(v))
	for _, r := range v {
		if r == '/' || r == '\\' || r == ':' || r == ' ' {
			out = append(out, '_')
		} else {
			out = append(out, r)
		}
	}
	return string(out)
}

func installRelease(p Plan, tree string, logf func(string, ...any)) error {
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		mesh := filepath.Join(tree, "bin", "mesh.exe")
		cmd = proc.Command(mesh, "service", "install", "--from", tree)
	} else {
		// --versioned asks for the releases/<name> + current layout. A versioned install can be rolled back by
		// flipping current; a legacy one is snapshotted whole, and the installer keeps it in place.
		cmd = proc.Command("bash", filepath.Join(tree, "install.sh"), "--versioned")
	}
	cmd.Dir = tree
	cmd.Env = os.Environ()
	out, err := cmd.CombinedOutput()
	logf("installer: %v\n%s", err, out)
	return err
}

// waitVersion polls the daemon until it answers Hello with want, from a different instance than notInstance (when
// given). It is how the applier knows the new daemon is up, not just that a file was replaced.
func waitVersion(state, want, notInstance string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	token, _ := os.ReadFile(filepath.Join(state, "device.token"))
	tokenStr := strings.TrimSpace(string(token))
	var last error
	for {
		c, err := client.Dial(state, tokenStr, client.Options{DialTimeout: 3 * time.Second})
		if err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			h, herr := c.Mesh.Hello(ctx, connect.NewRequest(&v1.HelloRequest{}))
			cancel()
			switch {
			case herr != nil:
				last = herr
			case h.Msg.Version != want:
				last = fmt.Errorf("daemon answers %s, want %s", h.Msg.Version, want)
			case notInstance != "" && h.Msg.InstanceId == notInstance:
				last = errors.New("the old daemon still answers")
			default:
				return nil
			}
		} else {
			last = err
		}
		if time.Now().After(deadline) {
			if last == nil {
				last = errors.New("no answer")
			}
			return fmt.Errorf("waited %s for version %s: %w", timeout, want, last)
		}
		time.Sleep(2 * time.Second)
	}
}

func rollback(p Plan, prev, dbBackup string, logf func(string, ...any)) error {
	if err := restoreService(p, prev, logf); err != nil {
		logf("restore service files: %v", err)
	}
	stopServiceForRestore(p, logf)
	if target, err := os.ReadFile(filepath.Join(prev, "current")); err == nil {
		// Versioned: the release dirs were not touched, so pointing current back restores daemon, CLI and protocol.
		if err := setCurrent(p.Lib, string(target)); err != nil {
			return fmt.Errorf("restore current: %w", err)
		}
	} else {
		for _, part := range []string{"bin", "share", "rules"} {
			src := filepath.Join(prev, part)
			if _, err := os.Stat(src); err != nil {
				continue
			}
			if err := replaceTree(src, filepath.Join(p.Lib, part)); err != nil {
				return fmt.Errorf("restore %s: %w", part, err)
			}
		}
		// A migration that failed after it made current would leave the links pointing into it: keep them resolving
		// to the legacy tree just restored, as they did before the update (current -> .).
		if _, lerr := os.Lstat(filepath.Join(p.Lib, "current")); lerr == nil {
			if err := setCurrent(p.Lib, "."); err != nil {
				logf("point current back at the legacy tree: %v", err)
			}
		}
	}
	if dbBackup != "" {
		if err := restoreDatabase(p, dbBackup, logf); err != nil {
			return fmt.Errorf("restore the database: %w", err)
		}
	}
	if err := restartService(p, logf); err != nil {
		return err
	}
	logf("terminal host: not restarted (the installers leave it running its current program)")
	return nil
}

// databaseMoved says whether the new build migrated the database past p.Schema, and the newest pre-upgrade backup if
// one exists. The daemon is stopped before the backup is used.
func databaseMoved(p Plan, since time.Time) (bool, string) {
	if p.Schema <= 0 {
		return false, ""
	}
	dbPath := filepath.Join(p.State, "meshd.db")
	have, err := store.FileSchemaVersion(dbPath)
	if err != nil {
		// An unreadable version is not proof the schema moved: restore a pre-upgrade copy when one exists, and
		// otherwise roll back as usual rather than keep a build that failed on a guess.
		backup := newestBackup(dbPath, since)
		return backup != "", backup
	}
	if have <= p.Schema {
		return false, ""
	}
	return true, newestBackup(dbPath, since)
}

// newestBackup is the newest meshd.db.bak-v* copy in the state dir, or "".
func newestBackup(dbPath string, since time.Time) string {
	matches, _ := filepath.Glob(dbPath + ".bak-v*")
	var newest string
	var at time.Time
	for _, m := range matches {
		info, err := os.Stat(m)
		if err != nil || info.ModTime().Before(since) {
			continue
		}
		if newest == "" || info.ModTime().After(at) {
			newest, at = m, info.ModTime()
		}
	}
	return newest
}

// restoreDatabase puts a pre-upgrade copy back over the database with the daemon stopped, dropping the WAL files the
// new build wrote beside it. The backup is kept.
func restoreDatabase(p Plan, backup string, logf func(string, ...any)) error {
	dbPath := filepath.Join(p.State, "meshd.db")
	tmp := dbPath + ".restore-tmp"
	if err := copyFile(backup, tmp, 0o600); err != nil {
		return err
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		_ = os.Remove(dbPath + suffix)
	}
	if err := os.Rename(tmp, dbPath); err != nil {
		_ = os.Remove(dbPath)
		if err2 := os.Rename(tmp, dbPath); err2 != nil {
			_ = os.Remove(tmp)
			return err2
		}
	}
	logf("restored the database from %s", backup)
	return nil
}

// snapshot records what a rollback restores. A versioned install is rolled back by pointing current at the release
// it named before, so only that target is kept; releases are never modified in place. A legacy install is copied
// whole, as it may be replaced in place.
func snapshot(p Plan, prev string) error {
	if target, ok := currentTarget(p.Lib); ok {
		if err := os.MkdirAll(prev, 0o755); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(prev, "current"), []byte(target), 0o600)
	}
	for _, part := range []string{"bin", "share", "rules"} {
		src := filepath.Join(p.Lib, part)
		if _, err := os.Stat(src); err != nil {
			continue
		}
		if err := copyTree(src, filepath.Join(prev, part)); err != nil {
			return err
		}
	}
	return nil
}

// copyTree copies src to dst: folders and regular files, symlinks as links, modes kept.
func copyTree(src, dst string) error {
	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			_ = os.Remove(target)
			return os.Symlink(link, target) //nolint:gosec // G122: both paths are under this install or its snapshot dir, never an archive path.
		case info.IsDir():
			return os.MkdirAll(target, info.Mode().Perm())
		default:
			return copyFile(path, target, info.Mode().Perm())
		}
	})
}

func copyFile(src, dst string, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// replaceTree copies src over dst without writing into a file another process has open: each file is made beside it
// and renamed into place, and a running program keeps its old inode (as install.sh's mv does).
func replaceTree(src, dst string) error {
	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			_ = os.Remove(target)
			return os.Symlink(link, target) //nolint:gosec // G122: both paths are under this install or its snapshot dir, never an archive path.
		case info.IsDir():
			return os.MkdirAll(target, info.Mode().Perm())
		default:
			tmp := target + ".restore-tmp"
			if err := copyFile(path, tmp, info.Mode().Perm()); err != nil {
				return err
			}
			if runtime.GOOS == "windows" && strings.EqualFold(filepath.Ext(target), ".exe") {
				// A running .exe cannot be overwritten in place; move it aside as the installer does, restoring it if
				// the new file cannot take its place.
				aside := target + ".old"
				_ = os.Remove(aside)
				if _, statErr := os.Stat(target); statErr == nil {
					if err := os.Rename(target, aside); err != nil {
						_ = os.Remove(tmp)
						return err
					}
					if err := os.Rename(tmp, target); err != nil {
						_ = os.Rename(aside, target)
						_ = os.Remove(tmp)
						return err
					}
					return nil
				}
			}
			if err := os.Rename(tmp, target); err != nil {
				_ = os.Remove(tmp)
				return err
			}
			return nil
		}
	})
}

// UnsupportedReason is why Available failed, for a status line.
func UnsupportedReason() string {
	if err := Available(); err != nil {
		return err.Error()
	}
	return ""
}

// CurrentKind says what this build is, for a status line and the decision whether it may update itself.
func CurrentKind(managed bool) string {
	if version.Version == "" || strings.HasSuffix(version.Version, "-dev") { // a checkout's build: `0.1.0-dev`, or install.sh's `<release>-dev`
		return "dev"
	}
	if !managed {
		return "unmanaged"
	}
	if err := Available(); err != nil {
		return "unsupported"
	}
	return "release"
}
