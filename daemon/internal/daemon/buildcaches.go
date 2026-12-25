package daemon

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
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
// folder (told by its `.cargo-lock`), stale incremental sessions (> 6h) of one still used, and whatever else lies beside them.
// The tools folder goes whole or not at all. When still over `housekeeping.build_cache_max_gb` (halved on a full disk), least
// recently used unlocked profiles and staging folders untouched within the grace window (1h normal, 10m when full) are evicted.
func (d *Daemon) hkBuildCaches(ctx context.Context, apply bool) []*v1.HousekeepingItem {
	home := hkHome()
	r := d.store.Read(ctx)
	days, err := d.settingInt(r, "housekeeping.build_cache_days")
	if home == "" || err != nil {
		return nil
	}
	maxGB, _ := d.settingInt(r, "housekeeping.build_cache_max_gb")
	if days <= 0 && maxGB <= 0 {
		return nil
	}
	dirs := appCacheDirs(home)
	if len(dirs) == 0 {
		return nil
	}
	now := d.now()
	pressured := d.diskPressured(r)
	var cutoff, blind time.Time
	if days > 0 {
		cutoff = now.AddDate(0, 0, -days)
		blind = now.AddDate(0, 0, -max(days, blindCacheDays))
	}
	s := cacheSweep{
		apply:       apply,
		live:        snapshotLivePaths(),
		cutoff:      cutoff,
		blind:       blind,
		incCutoff:   now.Add(-6 * time.Hour),
		evictCutoff: now.Add(-time.Hour),
	}
	if pressured {
		s.evictCutoff = now.Add(-10 * time.Minute)
	}
	if days > 0 {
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
	}
	if maxGB > 0 {
		if days <= 0 {
			// Even when age eviction is turned off, trim stale incremental sessions before evicting whole profiles.
			for _, dir := range dirs {
				if strings.HasSuffix(dir, "-tools") {
					continue
				}
				s.trimIncrementals(ctx, dir, 0)
			}
		}
		capGB := maxGB
		if pressured {
			capGB = fullDiskCap(maxGB)
		}
		s.enforceCap(ctx, dirs, int64(capGB)<<30)
	}
	return s.items
}

func (s *cacheSweep) trimIncrementals(ctx context.Context, dir string, depth int) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if ctx.Err() != nil || !e.IsDir() {
			continue
		}
		p := filepath.Join(dir, e.Name())
		switch {
		case len(cargoLocks(p)) > 0:
			if release, ok := tryLockCargo(p); ok {
				sessions, _ := os.ReadDir(filepath.Join(p, "incremental"))
				for _, se := range sessions {
					s.folderAt(ctx, filepath.Join(p, "incremental", se.Name()), s.incCutoff)
				}
				release()
			}
		case depth < 2 && holdsProfile(p, 2-depth):
			s.trimIncrementals(ctx, p, depth+1)
		}
	}
}

type cacheSweep struct {
	apply                    bool
	live                     livePaths
	cutoff, blind, incCutoff time.Time
	evictCutoff              time.Time
	removed                  map[string]bool
	items                    []*v1.HousekeepingItem
}

func (s *cacheSweep) markRemoved(p string) {
	if s.removed == nil {
		s.removed = map[string]bool{}
	}
	s.removed[p] = true
}

type cacheCand struct {
	path    string
	profile bool
	bytes   int64
	newest  time.Time
}

// enforceCap trims unlocked profiles and non-profile staging dirs across agent-mesh-app-* (excluding -tools)
// oldest-first until total size is at or under limit, sparing anything touched after s.evictCutoff or open in a process.
func (s *cacheSweep) enforceCap(ctx context.Context, dirs []string, limit int64) {
	var total int64
	var cands []cacheCand
	for _, dir := range dirs {
		if ctx.Err() != nil || strings.HasSuffix(dir, "-tools") {
			continue
		}
		if !pathExists(dir) || s.removed[dir] {
			continue
		}
		total += s.collectCands(ctx, dir, 0, &cands)
	}
	if total <= limit {
		return
	}
	sort.Slice(cands, func(i, j int) bool { return cands[i].newest.Before(cands[j].newest) })
	for _, c := range cands {
		if ctx.Err() != nil || total <= limit {
			break
		}
		if c.newest.After(s.evictCutoff) {
			break
		}
		// Where open files can't be read, a program may still run from the folder: it waits a day.
		inUse, known := s.live.inUse(c.path)
		if inUse || (!known && (!c.profile || c.newest.After(s.evictCutoff.Add(-24*time.Hour)))) {
			continue
		}
		if c.profile {
			if !s.evictProfile(ctx, c.path, c.bytes) {
				continue
			}
		} else {
			if s.apply {
				if err := removeAllWritable(c.path); err != nil {
					s.items = append(s.items, keepItem("build_caches", c.path, c.bytes, firstLine(err.Error())))
					continue
				}
			}
			s.items = append(s.items, removeItem("build_caches", c.path, c.bytes))
		}
		s.markRemoved(c.path)
		total -= c.bytes
	}
}

func (s *cacheSweep) collectCands(ctx context.Context, dir string, depth int, out *[]cacheCand) int64 {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	var total int64
	for _, e := range entries {
		if ctx.Err() != nil {
			return total
		}
		p := filepath.Join(dir, e.Name())
		if s.removed[p] {
			continue
		}
		switch {
		case !e.IsDir():
			if fi, err := e.Info(); err == nil {
				total += fi.Size()
			}
		case len(cargoLocks(p)) > 0:
			sz, newest := treeStats(ctx, p, s.removed)
			total += sz
			if sz > 0 {
				*out = append(*out, cacheCand{path: p, profile: true, bytes: sz, newest: newest})
			}
		case depth < 2 && holdsProfile(p, 2-depth):
			total += s.collectCands(ctx, p, depth+1, out)
		default:
			sz, newest := treeStats(ctx, p, s.removed)
			total += sz
			if sz > 0 && filepath.Base(p) != "zig-global" {
				*out = append(*out, cacheCand{path: p, profile: false, bytes: sz, newest: newest})
			}
		}
	}
	return total
}

func (s *cacheSweep) evictProfile(ctx context.Context, dir string, bytes int64) bool {
	release, ok := tryLockCargo(dir)
	if !ok {
		return false
	}
	defer release()
	if inUse, _ := s.live.inUse(dir); inUse {
		return false
	}
	if _, newest := treeStats(ctx, dir, s.removed); newest.After(s.evictCutoff) {
		return false // a build ran in it since it was measured
	}
	if s.apply {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return false
		}
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".cargo") && strings.HasSuffix(e.Name(), "-lock") {
				continue
			}
			p := filepath.Join(dir, e.Name())
			if err := removeAllWritable(p); err != nil {
				s.items = append(s.items, keepItem("build_caches", p, 0, firstLine(err.Error())))
				return false
			}
		}
	}
	s.items = append(s.items, removeItem("build_caches", dir, bytes))
	return true
}

// treeStats is the size and the newest change of a tree, without the parts in skip (what a dry run would have removed).
func treeStats(ctx context.Context, root string, skip map[string]bool) (bytes int64, newest time.Time) {
	seen := map[[2]uint64]bool{}
	_ = filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
		if err != nil || ctx.Err() != nil {
			return nil
		}
		if skip[p] {
			if e.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		fi, err := e.Info()
		if err != nil {
			return nil
		}
		if fi.ModTime().After(newest) {
			newest = fi.ModTime()
		}
		if fi.IsDir() {
			return nil
		}
		if key, ok := hardlinkKey(fi); ok {
			if seen[key] {
				return nil
			}
			seen[key] = true
		}
		bytes += fi.Size()
		return nil
	})
	return bytes, newest
}

// cargoLocks are the lock files Cargo holds in a profile folder while it builds there.
func cargoLocks(dir string) []string {
	locks, _ := filepath.Glob(filepath.Join(globEscape(dir), ".cargo*-lock"))
	return locks
}

// tryLockCargo acquires all Cargo lock files in dir non-blockingly, returning a release function on success.
func tryLockCargo(dir string) (func(), bool) {
	locks := cargoLocks(dir)
	held := make([]*fsutil.Lock, 0, len(locks))
	for _, l := range locks {
		lk, err := fsutil.TryLock(l)
		if err != nil {
			for _, h := range held {
				h.Release()
			}
			return nil, false
		}
		held = append(held, lk)
	}
	return func() {
		for _, h := range held {
			h.Release()
		}
	}, true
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
	release, ok := tryLockCargo(dir)
	if !ok {
		s.keep(ctx, dir, "a build runs in it")
		return true
	}
	defer release()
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
			s.folderAt(ctx, filepath.Join(dir, "incremental", e.Name()), s.incCutoff)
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
	s.markRemoved(dir)
	s.items = append(s.items, removeItem("build_caches", dir, st.bytes))
	return false
}

// folder removes a folder or file nothing changed for the days, and that no process has open where that can be told.
func (s *cacheSweep) folder(ctx context.Context, p string) {
	s.folderAt(ctx, p, s.cutoff)
}

func (s *cacheSweep) folderAt(ctx context.Context, p string, cutoff time.Time) {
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
	s.markRemoved(p)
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
