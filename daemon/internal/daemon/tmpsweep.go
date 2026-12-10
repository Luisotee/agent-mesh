package daemon

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// The folders the daemon's own tests, checks and builds leave under the temp dirs when they are killed before their cleanup
// ran (a `go test` that was killed, a desktop e2e run, an old check script). Each can hold tens of MB (the built fakes, 54 MB
// each), and /tmp is memory on some hosts. Once old, the daemon removes them (`housekeeping.tmp_sweep_hours`), and the
// transient folders a tool recreates (go-build, .pnpm-store, Claude Code's) sooner (`housekeeping.tmp_sweep_short_hours`),
// when no process of the user has anything open in one. Each agent's own temp dir lives under the state dir instead, and
// goes when that agent's process does.
//
// What is removed is told by the name those tools give it, never by being old and in /tmp: a folder is only taken when it
// is a real directory (not a symlink) owned by the user the daemon runs as, its name is exactly a tool's prefix and random
// suffix (below; a bare prefix such as `amd-` is not enough) or it holds the `.shortdir` marker `shortdir.Make` writes, and
// neither it nor anything directly in it was touched within the age.
var tmpSweepNames = regexp.MustCompile(`^(` + strings.Join([]string{
	`Test[A-Za-z0-9_]*[0-9]{5,}`,                    // t.TempDir of a Go test
	`go-build[0-9]+`,                                // the go tool's build folder
	`meshd-(e2e-)?bins-[0-9]+`,                      // the built fakes of the Go suites' TestMain
	`amd-(bins|projects|w|r|h[0-9])-[A-Za-z0-9]{6}`, // the desktop's e2e runs (desktop/e2e)
	`amd-[A-Za-z0-9]{6}`,
	`amh-(local-)?[A-Za-z0-9]{6}`,           // the desktop's unit tests (desktop/electron)
	`ck\.[A-Za-z0-9]{6}`,                    // an old check script's scratch folder
	`(oc-guard|mesh-audit)\.[A-Za-z0-9]{6}`, // the live-check scripts and the server audit's collection folder
	`capture(-agy)?-[A-Za-z0-9]{6}`,         // the hook-capture scripts
}, "|") + `)$`)

// shortdirMarker is the file every folder `shortdir.Make` creates holds (internal/testutil/shortdir).
const shortdirMarker = ".shortdir"

// tmpTransientNames are the temp folders a running tool recreates and can leave behind when it is killed: Go's build
// folder and a pnpm store made under the temp dir. They are taken sooner than the folders above
// (`housekeeping.tmp_sweep_short_hours`), and only when no process of the user has an open file or its working directory
// in one.
var tmpTransientNames = regexp.MustCompile(`^(go-build[0-9]+|\.pnpm-store)$`)

// tmpSweepName reports whether a folder's name is one of the daemon's own tools'.
func tmpSweepName(name string) bool { return tmpSweepNames.MatchString(name) }

// The names Claude Code gives its scratch folders under the temp dir: one folder for the user, then a session folder for
// each conversation under `s`, and one per working directory named `-home-…`. They grow with every session and are not
// removed when a session ends.
func claudeTempName(uid int) string { return "claude-" + strconv.Itoa(uid) }

// tmpSweepPass removes the leftover temp folders older than `housekeeping.tmp_sweep_hours` from $TMPDIR, /tmp and /var/tmp,
// the transient ones older than `housekeeping.tmp_sweep_short_hours`, and the temp dirs of agents that are gone or stopped.
func (d *Daemon) tmpSweepPass(ctx context.Context) {
	r := d.store.Read(ctx)
	hours, err := d.settingInt(r, "housekeeping.tmp_sweep_hours")
	if err != nil {
		return
	}
	short, err := d.settingInt(r, "housekeeping.tmp_sweep_short_hours")
	if err != nil {
		return
	}
	bases := d.rt.cfg.TmpDirs
	if bases == nil {
		if testing.Testing() {
			bases = nil // a test daemon never sweeps the host's own temp dirs
		} else {
			bases = []string{os.TempDir(), "/tmp", "/var/tmp"}
		}
	}
	now := d.now()
	if hours > 0 && bases != nil {
		if n := sweepTmp(ctx, bases, now.Add(-time.Duration(hours)*time.Hour), os.Getuid()); n > 0 {
			d.log.Info("removed leftover temp folders", "count", n, "older_than_hours", hours)
		}
	}
	live := snapshotLivePaths()
	if short > 0 && bases != nil && live.known {
		if n := sweepTransient(ctx, bases, now.Add(-time.Duration(short)*time.Hour), os.Getuid(), live); n > 0 {
			d.log.Info("removed stale transient temp folders", "count", n, "older_than_hours", short)
		}
	}
	if n := d.sweepAgentTemps(ctx, now, time.Duration(short)*time.Hour, live); n > 0 {
		d.log.Info("removed agents' temp folders", "count", n)
	}
}

// sweepAgentTemps removes the temp dirs of agents that have no process any more, and of agents whose row is gone once
// they are `short` old. A live agent's dir stays.
func (d *Daemon) sweepAgentTemps(ctx context.Context, now time.Time, short time.Duration, live livePaths) int {
	entries, err := os.ReadDir(d.paths.AgentTemps())
	if err != nil {
		return 0
	}
	agents, err := d.store.Read(ctx).ListAgents("")
	if err != nil {
		return 0
	}
	byID := map[string]*v1.Agent{}
	for _, a := range agents {
		byID[a.Id] = a
	}
	cutoff := now.Add(-short)
	removed := 0
	for _, e := range entries {
		if ctx.Err() != nil {
			return removed
		}
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(d.paths.AgentTemps(), e.Name())
		a := byID[e.Name()]
		if a != nil {
			if isAdopted(a) || (a.State == v1.AgentState_AGENT_STATE_RETIRED && a.TerminalId != "") || hasProcess(a) {
				continue
			}
		} else if short <= 0 || !oursAndOld(dir, cutoff, os.Getuid()) {
			continue
		}
		if inUse, _ := live.inUse(dir); inUse {
			continue
		}
		if removeAllWritable(dir) == nil {
			removed++
		}
	}
	return removed
}

// removeAgentTemp removes an agent's temp dir once the store says it has no process (and no stop still in flight). A
// resume that comes at the same moment makes the dir again, since its launch names it.
func (d *Daemon) removeAgentTemp(ctx context.Context, id string) {
	if id == "" {
		return
	}
	a, err := d.store.Read(ctx).GetAgent(id)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return
	}
	if err == nil {
		if isAdopted(a) || (a.State == v1.AgentState_AGENT_STATE_RETIRED && a.TerminalId != "") || hasProcess(a) {
			return
		}
	}
	dir := d.paths.AgentTemp(id)
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		return
	}
	if inUse, _ := snapshotLivePaths().inUse(dir); inUse {
		return
	}
	if err := removeAllWritable(dir); err != nil {
		d.log.Warn("removing an agent's temp dir", "agent", id, "err", err)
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

// sweepTransient removes the transient tool folders and Claude Code's scratch folders under each base that were not
// touched since cutoff, when no process has an open file or its working directory in them. It runs only where that can
// be told (Linux); elsewhere a folder may still be in use, so it is left.
func sweepTransient(ctx context.Context, bases []string, cutoff time.Time, uid int, live livePaths) int {
	if !live.known {
		return 0
	}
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
			dir := filepath.Join(base, e.Name())
			switch {
			case tmpTransientNames.MatchString(e.Name()):
				if e.IsDir() && oursAndOld(dir, cutoff, uid) {
					if inUse, _ := live.inUse(dir); !inUse && removeAllWritable(dir) == nil {
						removed++
					}
				}
			case uid >= 0 && e.Name() == claudeTempName(uid):
				if e.IsDir() {
					removed += sweepClaudeTmp(ctx, dir, cutoff, uid, live)
				}
			}
		}
	}
	return removed
}

// sweepClaudeTmp removes Claude Code's stale session folders (`s/<id>`) and scratch folders (`-home-…`) inside its
// per-user temp folder, keeping the folder itself.
func sweepClaudeTmp(ctx context.Context, dir string, cutoff time.Time, uid int, live livePaths) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	removed := 0
	for _, e := range entries {
		if ctx.Err() != nil {
			return removed
		}
		if !e.IsDir() {
			continue
		}
		p := filepath.Join(dir, e.Name())
		if e.Name() == "s" {
			sessions, err := os.ReadDir(p)
			if err != nil {
				continue
			}
			for _, s := range sessions {
				if ctx.Err() != nil {
					return removed
				}
				if s.IsDir() && sweepTmpDir(filepath.Join(p, s.Name()), cutoff, uid, live) {
					removed++
				}
			}
			continue
		}
		if strings.HasPrefix(e.Name(), "-home-") && sweepTmpDir(p, cutoff, uid, live) {
			removed++
		}
	}
	return removed
}

// sweepTmpDir removes one old folder nothing uses, and says whether it went.
func sweepTmpDir(dir string, cutoff time.Time, uid int, live livePaths) bool {
	if !oursAndOld(dir, cutoff, uid) {
		return false
	}
	if inUse, _ := live.inUse(dir); inUse {
		return false
	}
	return removeAllWritable(dir) == nil
}

// oursAndOld reports whether dir is owned by uid and neither it nor an entry directly in it changed since cutoff (a run
// still working in a subfolder keeps the newest entry fresh).
func oursAndOld(dir string, cutoff time.Time, uid int) bool {
	st, err := os.Lstat(dir)
	if err != nil || !st.IsDir() || st.ModTime().After(cutoff) {
		return false
	}
	if !ownedBy(st, uid) {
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
			_ = os.Chmod(p, 0o700) //nolint:gosec // G122: chmod of a directory the sweep itself walks, symlinks skipped by the check above
		}
		return nil
	})
	return os.RemoveAll(dir)
}
