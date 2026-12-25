package daemon

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/fsutil"
)

// The desktop app builds outside the worktrees, in `~/.cache/agent-mesh-app-*` (app/scripts/cargo.sh, app/scripts/package.sh,
// app/packaging/tools.sh, and what agents name beside them), so that worktrees share one build. No worktree's removal takes
// those folders, so they have a rule of their own.

const (
	appCachePrefix = "agent-mesh-app-"
	// blindCacheDays is how old a build folder must be when only its age speaks: nobody can say whether a file in it is open
	// and it has no Cargo lock. A program that runs from a folder, or a package waiting there to be copied, writes nothing, so
	// the days are longer than a week off.
	blindCacheDays = 14
)

// appCacheDirs are the app's build folders of the user's home.
func appCacheDirs(home string) []string {
	base := filepath.Join(home, ".cache")
	entries, _ := os.ReadDir(base)
	var out []string
	for _, e := range entries {
		// `-ui` holds a line per running sample (app/scripts/ui.sh), which `ui.sh stop` reads.
		if e.IsDir() && strings.HasPrefix(e.Name(), appCachePrefix) && e.Name() != appCachePrefix+"ui" {
			out = append(out, filepath.Join(base, e.Name()))
		}
	}
	return out
}

// hkBuildCaches deletes the parts of the app's build folders nobody used for `housekeeping.build_cache_days`: a Cargo profile
// folder (told by its `.cargo-lock`), the old incremental sessions of one still used, and whatever else lies beside them. The
// tools folder goes whole or not at all.
func (d *Daemon) hkBuildCaches(ctx context.Context, apply bool) []*v1.HousekeepingItem {
	home := hkHome()
	days, err := d.settingInt(d.store.Read(ctx), "housekeeping.build_cache_days")
	if home == "" || err != nil || days <= 0 {
		return nil
	}
	dirs := appCacheDirs(home)
	if len(dirs) == 0 {
		return nil
	}
	now := d.now()
	s := cacheSweep{apply: apply, live: snapshotLivePaths(), cutoff: now.AddDate(0, 0, -days), blind: now.AddDate(0, 0, -max(days, blindCacheDays))}
	for _, dir := range dirs {
		if strings.HasSuffix(dir, "-tools") {
			s.folder(ctx, dir)
			continue
		}
		s.target(ctx, dir, 0)
		if apply {
			_ = os.Remove(dir) // only when nothing is left in it
		}
	}
	return s.items
}

type cacheSweep struct {
	apply         bool
	live          livePaths
	cutoff, blind time.Time
	items         []*v1.HousekeepingItem
}

// cargoLocks are the lock files Cargo holds in a profile folder while it builds there.
func cargoLocks(dir string) []string {
	locks, _ := filepath.Glob(filepath.Join(globEscape(dir), ".cargo*-lock"))
	return locks
}

// target looks at what lies in a build folder, and says whether a profile in it is in use. Profiles lie up to three folders
// down (`check/<system>/release`).
func (s *cacheSweep) target(ctx context.Context, dir string, depth int) (used bool) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return true
	}
	var rest []string
	for _, e := range entries {
		p := filepath.Join(dir, e.Name())
		switch {
		case ctx.Err() != nil:
			return true
		case !e.IsDir():
			rest = append(rest, p)
		case len(cargoLocks(p)) > 0:
			used = s.profile(ctx, p) || used
		case depth < 2 && holdsProfile(p, 2-depth):
			used = s.target(ctx, p, depth+1) || used
			if s.apply {
				_ = os.Remove(p)
			}
		default:
			rest = append(rest, p)
		}
	}
	for _, p := range rest {
		// Zig's packages and Cargo's own files serve every profile beside them, and a build that only reads them leaves no trace.
		if name := filepath.Base(p); used && (name == "zig-global" || !realDir(p)) {
			continue
		}
		s.folder(ctx, p)
	}
	return used
}

func realDir(p string) bool {
	fi, err := os.Lstat(p)
	return err == nil && fi.IsDir()
}

func holdsProfile(dir string, depth int) bool {
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		p := filepath.Join(dir, e.Name())
		if e.IsDir() && (len(cargoLocks(p)) > 0 || depth > 1 && holdsProfile(p, depth-1)) {
			return true
		}
	}
	return false
}

// profile empties a Cargo profile folder nobody used, and says whether it is in use. Cargo's own locks are held meanwhile, which also
// covers a build in a container, whose open files can't be seen from here. The lock files stay: a build that waits for them goes on
// in the emptied folder.
func (s *cacheSweep) profile(ctx context.Context, dir string) (used bool) {
	locks := cargoLocks(dir)
	for _, l := range locks {
		lock, err := fsutil.TryLock(l)
		if err != nil {
			s.keep(ctx, dir, "a build runs in it")
			return true
		}
		defer lock.Release()
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return true
	}
	if len(entries) <= len(locks) {
		return false
	}
	st := readTree(ctx, dir, s.cutoff)
	if inUse, _ := s.live.inUse(dir); st.fresh || st.err != nil || inUse {
		s.keep(ctx, dir, "used in the last days")
		sessions, _ := os.ReadDir(filepath.Join(dir, "incremental"))
		for _, e := range sessions {
			s.folder(ctx, filepath.Join(dir, "incremental", e.Name()))
		}
		return true
	}
	if s.apply {
		for _, e := range entries {
			p := filepath.Join(dir, e.Name())
			if strings.HasPrefix(e.Name(), ".cargo") && strings.HasSuffix(e.Name(), "-lock") {
				continue
			}
			if err := removeAllWritable(p); err != nil {
				s.items = append(s.items, keepItem("build_caches", p, 0, firstLine(err.Error())))
			}
		}
	}
	s.items = append(s.items, removeItem("build_caches", dir, st.bytes))
	return false
}

// folder removes a folder or file nothing changed for the days, and that no process has open where that can be told.
func (s *cacheSweep) folder(ctx context.Context, p string) {
	cutoff := s.cutoff
	inUse, known := s.live.inUse(p)
	underLock := filepath.Base(filepath.Dir(p)) == "incremental" // the caller holds Cargo's lock
	if !known && !underLock {
		cutoff = s.blind
	}
	st := readTree(ctx, p, cutoff)
	switch {
	case errors.Is(st.err, fs.ErrNotExist):
		return
	case st.err != nil:
		s.items = append(s.items, keepItem("build_caches", p, 0, firstLine(st.err.Error())))
		return
	case inUse || st.fresh:
		if !underLock {
			s.keep(ctx, p, "used in the last days")
		}
		return
	}
	if s.apply {
		if err := removeAllWritable(p); err != nil {
			s.items = append(s.items, keepItem("build_caches", p, st.bytes, firstLine(err.Error())))
			return
		}
	}
	s.items = append(s.items, removeItem("build_caches", p, st.bytes))
}

// keep lists what stays, in the dry run only: a pass has no reason to measure it.
func (s *cacheSweep) keep(ctx context.Context, p, why string) {
	if !s.apply {
		s.items = append(s.items, keepItem("build_caches", p, cachedSize(ctx, p), why))
	}
}

type treeRead struct {
	bytes int64
	fresh bool // something in it changed after the cutoff: the walk stopped there
	err   error
}

// readTree walks a folder (or looks at a file) for its size, until it meets something changed after the cutoff.
func readTree(ctx context.Context, root string, cutoff time.Time) (t treeRead) {
	seen := map[[2]uint64]bool{}
	t.err = filepath.WalkDir(root, func(_ string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		fi, err := e.Info()
		if err != nil {
			return err
		}
		if fi.ModTime().After(cutoff) {
			t.fresh = true
			return fs.SkipAll
		}
		if key, ok := hardlinkKey(fi); ok {
			if seen[key] {
				return nil
			}
			seen[key] = true
		}
		if !fi.IsDir() {
			t.bytes += fi.Size()
		}
		return nil
	})
	return t
}
