package daemon

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The folders the daemon's own tests, checks and builds leave under the temp dirs when they are killed before their cleanup
// ran (a `go test` that was killed, a desktop e2e run, an old check script). Each can hold tens of MB (the built fakes, 54 MB
// each), and /tmp is memory on some hosts. Once a day old, the daemon removes them (`housekeeping.tmp_sweep_hours`).
//
// What is removed is told by the name those tools give it, never by being old and in /tmp: a folder is only taken when it
// is a real directory (not a symlink) owned by the user the daemon runs as, matches one of the names below (or holds the
// `.shortdir` marker `shortdir.Make` writes), and neither it nor anything directly in it was touched within the age.
var (
	tmpSweepPrefixes = []string{
		"amd-", "amh-", // the desktop's e2e runs and unit tests (desktop/e2e, desktop/electron)
		"meshd-bins-", "meshd-e2e-bins-", // the built fakes of the Go suites' TestMain
		"oc-guard.", "capture-", // the live-check and hook-capture scripts (daemon/scripts)
		"mesh-audit.", // the server audit's collection folder (share/skills/server-audit)
	}
	tmpSweepNames = regexp.MustCompile(`^(Test[A-Za-z0-9_]*[0-9]{5,}|go-build[0-9]+|ck\.[A-Za-z0-9]{6}|am[0-9]{8,})$`)
)

// shortdirMarker is the file every folder `shortdir.Make` creates holds (internal/testutil/shortdir).
const shortdirMarker = ".shortdir"

// tmpSweepName reports whether a folder's name is one of the daemon's own tools'.
func tmpSweepName(name string) bool {
	for _, p := range tmpSweepPrefixes {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return tmpSweepNames.MatchString(name)
}

// tmpSweepPass removes the leftover temp folders older than `housekeeping.tmp_sweep_hours` from $TMPDIR, /tmp and /var/tmp.
func (d *Daemon) tmpSweepPass(ctx context.Context) {
	hours, err := d.settingInt(d.store.Read(ctx), "housekeeping.tmp_sweep_hours")
	if err != nil || hours <= 0 {
		return
	}
	bases := d.rt.cfg.TmpDirs
	if bases == nil {
		if testing.Testing() {
			return // a test daemon never sweeps the host's own temp dirs
		}
		bases = []string{os.TempDir(), "/tmp", "/var/tmp"}
	}
	if n := sweepTmp(ctx, bases, d.now().Add(-time.Duration(hours)*time.Hour), os.Getuid()); n > 0 {
		d.log.Info("removed leftover temp folders", "count", n, "older_than_hours", hours)
	}
}

// sweepTmp removes the matching folders of the user uid under each base that were not touched since cutoff, and says how
// many went.
func sweepTmp(ctx context.Context, bases []string, cutoff time.Time, uid int) int {
	removed := 0
	seen := map[string]bool{}
	for _, base := range bases {
		base = filepath.Clean(base)
		if base == "" || base == "." || seen[base] {
			continue
		}
		seen[base] = true
		entries, err := os.ReadDir(base)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if ctx.Err() != nil {
				return removed
			}
			if !e.IsDir() { // a symlink or a file is never taken
				continue
			}
			dir := filepath.Join(base, e.Name())
			if !tmpSweepName(e.Name()) {
				if _, err := os.Lstat(filepath.Join(dir, shortdirMarker)); err != nil {
					continue
				}
			}
			if !oursAndOld(dir, cutoff, uid) {
				continue
			}
			if err := removeAllWritable(dir); err == nil {
				removed++
			}
		}
	}
	return removed
}

// oursAndOld reports whether dir is owned by uid and neither it nor an entry directly in it changed since cutoff (a run
// still working in a subfolder keeps the newest entry fresh).
func oursAndOld(dir string, cutoff time.Time, uid int) bool {
	st, err := os.Lstat(dir)
	if err != nil || !st.IsDir() || st.ModTime().After(cutoff) {
		return false
	}
	if s, ok := st.Sys().(*syscall.Stat_t); !ok || int(s.Uid) != uid {
		return false
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if info, err := e.Info(); err == nil && info.ModTime().After(cutoff) {
			return false
		}
	}
	return true
}

// removeAllWritable is os.RemoveAll that first makes read-only folders writable (a Go module cache or a test's own
// read-only dir would otherwise stay).
func removeAllWritable(dir string) error {
	if err := os.RemoveAll(dir); err == nil {
		return nil
	}
	_ = filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if e != nil && e.IsDir() && e.Type()&fs.ModeSymlink == 0 {
			_ = os.Chmod(p, 0o700)
		}
		return nil
	})
	return os.RemoveAll(dir)
}
