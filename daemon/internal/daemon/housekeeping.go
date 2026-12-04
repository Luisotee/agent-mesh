package daemon

import (
	"context"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// Disk housekeeping, round 2. Each rule is one function `(ctx, apply) []*HousekeepingItem`: with apply false it only
// reports what it would remove (`mesh disk --plan`), with apply true it removes it (the hourly pass and `mesh housekeeping`).
// What every rule shares: it never removes a live agent's files, an open run's, uncommitted changes, or a commit no remote
// has; a git read that fails means "keep". Each is a `housekeeping.*` setting (`daemon/README.md`, "Disk housekeeping").

// hkRule is one rule, by the name its items carry.
type hkRule struct {
	name string
	run  func(ctx context.Context, apply bool) []*v1.HousekeepingItem
}

func (d *Daemon) housekeepingRules() []hkRule {
	return []hkRule{
		{"worktrees", d.hkWorktrees},
		{"orphan_worktrees", d.hkOrphanWorktrees},
		{"deps", d.hkDeps},
		{"agent_dirs", d.hkAgentDirs},
		{"db_backups", d.hkDBBackups},
		{"peers", d.hkPeers},
		{"go_cache", d.hkGoCache},
		{"audit_cache", d.hkAuditCache},
		{"legacy", d.hkLegacy},
	}
}

// hkMu serializes the passes: the hourly one and a `mesh housekeeping` never run together.
var hkMu sync.Mutex

// housekeepingPass is the hourly pass: every rule, applied.
func (d *Daemon) housekeepingPass(ctx context.Context) {
	hkMu.Lock()
	defer hkMu.Unlock()
	d.runHousekeeping(ctx)
}

// runHousekeeping applies every rule, and says what went (and what stayed) with the bytes freed per rule. The caller holds hkMu.
func (d *Daemon) runHousekeeping(ctx context.Context) ([]*v1.HousekeepingItem, map[string]int64) {
	var all []*v1.HousekeepingItem
	freed := map[string]int64{}
	for _, rule := range d.housekeepingRules() {
		if ctx.Err() != nil {
			break
		}
		items := rule.run(ctx, true)
		var n, bytes int64
		for _, it := range items {
			if it.Action == "remove" || it.Action == "convert" {
				n++
				bytes += it.Bytes
			}
		}
		if bytes > 0 {
			freed[rule.name] = bytes
		}
		if n > 0 {
			d.log.Info("housekeeping removed", "rule", rule.name, "items", n, "bytes", bytes)
		}
		all = append(all, items...)
	}
	return all, freed
}

// RunHousekeeping runs every rule once now.
func (d *Daemon) RunHousekeeping(ctx context.Context, _ *connect.Request[v1.RunHousekeepingRequest]) (*connect.Response[v1.RunHousekeepingResponse], error) {
	hkMu.Lock()
	defer hkMu.Unlock()
	items, freed := d.runHousekeeping(ctx)
	out := &v1.RunHousekeepingResponse{Items: items, Freed: freed}
	for _, n := range freed {
		out.FreedBytes += n
	}
	return connect.NewResponse(out), nil
}

func removeItem(rule, p string, bytes int64) *v1.HousekeepingItem {
	return &v1.HousekeepingItem{Rule: rule, Path: p, Bytes: bytes, Action: "remove"}
}

func keepItem(rule, p string, bytes int64, why string) *v1.HousekeepingItem {
	return &v1.HousekeepingItem{Rule: rule, Path: p, Bytes: bytes, Action: "keep", Reason: why}
}

// hkHome is the user's home, for the caches and folders outside the state dir: empty (the rules that need it do nothing) in a
// `go test` daemon, which never touches the machine's own.
func hkHome() string {
	if testing.Testing() {
		return ""
	}
	h, _ := os.UserHomeDir()
	return h
}

func (d *Daemon) settingBool(r store.Reader, key string) bool {
	v, err := d.Setting(r, key)
	b, _ := v.(bool)
	return err == nil && b
}

func pathExists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

// ── sizes ──

type sizeEntry struct {
	bytes int64
	at    time.Time
}

// sizeCache keeps a folder's size for sizeTTL, so `mesh disk` called twice does not walk 30 GB twice.
var sizeCache sync.Map

const sizeTTL = 10 * time.Minute

// dirSize is the bytes under a path (a file's own size when it is one): regular files and symlinks as they are, never
// followed, a hard-linked file once. An unreadable entry counts 0.
func dirSize(ctx context.Context, root string) int64 {
	var total int64
	seen := map[[2]uint64]bool{}
	n := 0
	_ = filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if n++; n%2000 == 0 && ctx.Err() != nil {
			return ctx.Err()
		}
		if e.IsDir() {
			return nil
		}
		fi, err := e.Info()
		if err != nil {
			return nil
		}
		if st, ok := fi.Sys().(*syscall.Stat_t); ok && st.Nlink > 1 {
			key := [2]uint64{uint64(st.Dev), st.Ino}
			if seen[key] {
				return nil
			}
			seen[key] = true
		}
		total += fi.Size()
		return nil
	})
	return total
}

func cachedSize(ctx context.Context, p string) int64 {
	if v, ok := sizeCache.Load(p); ok {
		if e := v.(sizeEntry); time.Since(e.at) < sizeTTL {
			return e.bytes
		}
	}
	n := dirSize(ctx, p)
	if ctx.Err() == nil {
		sizeCache.Store(p, sizeEntry{n, time.Now()})
	}
	return n
}

func globSize(ctx context.Context, pattern string) int64 {
	var n int64
	m, _ := filepath.Glob(pattern)
	for _, p := range m {
		n += cachedSize(ctx, p)
	}
	return n
}

// ── worktrees of retired agents (the archive pass, as items) ──

// hkWorktrees is `retired.archive_after_hours` and `housekeeping.closed_run_worktree_hours`: the due retired agents' worktrees
// go through the archive, which refuses uncommitted changes and unpushed commits.
func (d *Daemon) hkWorktrees(ctx context.Context, apply bool) []*v1.HousekeepingItem {
	var items []*v1.HousekeepingItem
	actx := auth.WithActor(ctx, &v1.Actor{Class: v1.ActorClass_ACTOR_CLASS_DEVICE, Id: "retire-ttl", Name: "mesh"})
	for _, du := range d.dueArchives(ctx, d.now()) {
		if ctx.Err() != nil {
			break
		}
		a := du.agent
		size := cachedSize(ctx, a.Worktree)
		if err := d.archivable(ctx, a); err != nil {
			items = append(items, keepItem("worktrees", a.Worktree, size, errMessage(err)))
			continue
		}
		if err := archiveRefusal(agentChanges(ctx, a), a.Name, false); err != nil {
			items = append(items, keepItem("worktrees", a.Worktree, size, errMessage(err)))
			continue
		}
		if apply && !d.tryArchive(actx, a) {
			items = append(items, keepItem("worktrees", a.Worktree, size, "the archive refused it"))
			continue
		}
		items = append(items, removeItem("worktrees", a.Worktree, size))
	}
	return items
}

// ── orphan worktrees: a deleted run's leftovers ──

// hkOrphanWorktrees looks at each run folder under the worktrees folder whose run the host does not have (a deleted run keeps
// a worktree that held work). A git worktree in it with no change and no commit missing from every remote is removed with
// `git worktree remove` (unforced); anything else stays and is listed. An empty folder of such a run goes.
func (d *Daemon) hkOrphanWorktrees(ctx context.Context, apply bool) []*v1.HousekeepingItem {
	if !d.settingBool(d.store.Read(ctx), "housekeeping.orphan_worktrees") {
		return nil
	}
	root := d.worktrees()
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	r := d.store.Read(ctx)
	runs, err := r.ListRuns(true)
	if err != nil {
		return nil
	}
	known := map[string]bool{}
	for _, run := range runs {
		known[run.Id] = true
	}
	agents, err := r.AllAgents()
	if err != nil {
		return nil
	}
	held := map[string]bool{}
	for _, a := range agents {
		if a.Worktree != "" {
			held[filepath.Clean(a.Worktree)] = true
		}
	}
	var items []*v1.HousekeepingItem
	for _, e := range entries {
		if ctx.Err() != nil {
			break
		}
		if !e.IsDir() || e.Name() == "peers" || known[e.Name()] || e.Name() != filepath.Base(e.Name()) {
			continue
		}
		runDir := filepath.Join(root, e.Name())
		kids, err := os.ReadDir(runDir)
		if err != nil {
			continue
		}
		left := 0
		for _, k := range kids {
			p := filepath.Join(runDir, k.Name())
			if held[p] {
				left++
				continue
			}
			it := d.orphanWorktree(ctx, p, apply)
			if it.Action != "remove" {
				left++
			}
			items = append(items, it)
		}
		if left == 0 {
			if fi, err := os.Stat(runDir); err == nil && time.Since(fi.ModTime()) > time.Hour {
				if apply {
					_ = os.Remove(runDir)
				}
				items = append(items, removeItem("orphan_worktrees", runDir, 0))
			}
		}
	}
	return items
}

// orphanWorktree removes one worktree no run owns when it holds nothing, and says what it did.
func (d *Daemon) orphanWorktree(ctx context.Context, p string, apply bool) *v1.HousekeepingItem {
	size := cachedSize(ctx, p)
	if !pathExists(filepath.Join(p, ".git")) {
		return keepItem("orphan_worktrees", p, size, "not a git worktree")
	}
	if why := checkoutWork(ctx, p); why != "" {
		return keepItem("orphan_worktrees", p, size, why)
	}
	repo := repoOfWorktree(ctx, p)
	if repo == "" {
		return keepItem("orphan_worktrees", p, size, "its repository can't be found")
	}
	if apply {
		mu := d.worktreeLock(p)
		mu.Lock()
		defer mu.Unlock()
		if _, err := git(ctx, repo, "worktree", "remove", p); err != nil {
			return keepItem("orphan_worktrees", p, size, "git would not remove it: "+firstLine(err.Error()))
		}
	}
	return removeItem("orphan_worktrees", p, size)
}

// checkoutWork says why a checkout holds work worth keeping ("" when it holds none): uncommitted changes, commits no remote
// has, or a git read that failed.
func checkoutWork(ctx context.Context, dir string) string {
	st, err := gitRO(ctx, dir, "status", "--porcelain")
	if err != nil {
		return "its state can't be read: " + firstLine(err.Error())
	}
	if st != "" {
		return strconv.Itoa(len(strings.Split(st, "\n"))) + " file(s) with uncommitted changes"
	}
	cnt, err := gitRO(ctx, dir, "rev-list", "--count", "HEAD", "--not", "--remotes")
	if err != nil {
		return "its commits can't be read: " + firstLine(err.Error())
	}
	if n, _ := strconv.Atoi(cnt); n > 0 {
		return strconv.Itoa(n) + " commit(s) no remote has"
	}
	return ""
}

// repoOfWorktree is the repository folder a linked worktree belongs to ("" when it is not one, or the repo is bare).
func repoOfWorktree(ctx context.Context, wt string) string {
	common, err := gitRO(ctx, wt, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil || filepath.Base(common) != ".git" {
		return ""
	}
	return filepath.Dir(common)
}

// ── dependency folders of idle worktrees ──

// hkDeps deletes the git-ignored dependency and build folders of a worktree nobody has used for `housekeeping.deps_idle_days`.
func (d *Daemon) hkDeps(ctx context.Context, apply bool) []*v1.HousekeepingItem {
	r := d.store.Read(ctx)
	days, err := d.settingInt(r, "housekeeping.deps_idle_days")
	if err != nil || days <= 0 {
		return nil
	}
	cutoff := d.now().Add(-time.Duration(days) * 24 * time.Hour)
	agents, err := r.AllAgents()
	if err != nil {
		return nil
	}
	type wt struct {
		alive bool
		last  time.Time
	}
	byPath := map[string]*wt{}
	for _, a := range agents {
		if a.Worktree == "" || !within(a.Worktree, d.worktrees()) {
			continue
		}
		w := byPath[a.Worktree]
		if w == nil {
			w = &wt{}
			byPath[a.Worktree] = w
		}
		if hasProcess(a) || a.Bridge {
			w.alive = true
		}
		if t := a.LastActivity.AsTime(); t.After(w.last) {
			w.last = t
		}
	}
	var items []*v1.HousekeepingItem
	for p, w := range byPath {
		if ctx.Err() != nil {
			break
		}
		if w.alive || w.last.After(cutoff) || !pathExists(filepath.Join(p, ".git")) {
			continue
		}
		out, err := gitRO(ctx, p, "ls-files", "--others", "--ignored", "--exclude-standard", "--directory")
		if err != nil {
			continue
		}
		for _, line := range strings.Split(out, "\n") {
			rel := strings.TrimSuffix(strings.TrimSpace(line), "/")
			if rel == "" || !strings.HasSuffix(line, "/") || !depFolder(p, rel) {
				continue
			}
			abs := filepath.Join(p, filepath.FromSlash(rel))
			fi, err := os.Lstat(abs)
			if err != nil || !fi.IsDir() || !within(abs, p) {
				continue
			}
			size := dirSize(ctx, abs)
			if apply {
				mu := d.worktreeLock(p)
				mu.Lock()
				// Looked at again under the lock: an agent that was brought back since has its dependencies.
				if cur, err := d.store.Read(ctx).AllAgents(); err == nil && worktreeAlive(cur, p) {
					mu.Unlock()
					break
				}
				err := removeAllWritable(abs)
				mu.Unlock()
				if err != nil {
					items = append(items, keepItem("deps", abs, size, firstLine(err.Error())))
					continue
				}
			}
			items = append(items, removeItem("deps", abs, size))
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Path < items[j].Path })
	return items
}

func worktreeAlive(agents []*v1.Agent, wt string) bool {
	for _, a := range agents {
		if a.Worktree == wt && (hasProcess(a) || a.Bridge) {
			return true
		}
	}
	return false
}

// depFolder says whether a git-ignored folder (a path relative to the worktree) is a dependency or build folder a install or
// build makes again: `node_modules` and `.gradle` anywhere, a Gradle module's `build` (a `build.gradle*` beside it), a
// Cargo crate's `target` (a `Cargo.toml` beside it).
func depFolder(wt, rel string) bool {
	parent := filepath.Join(wt, filepath.FromSlash(path.Dir(rel)))
	switch path.Base(rel) {
	case "node_modules", ".gradle":
		return true
	case "build":
		return pathExists(filepath.Join(parent, "build.gradle")) || pathExists(filepath.Join(parent, "build.gradle.kts"))
	case "target":
		return pathExists(filepath.Join(parent, "Cargo.toml"))
	}
	return false
}

// ── agents/ folders of retired agents ──

// hkAgentDirs trims `agents/<id>` of retired agents (`housekeeping.agent_dir_trim_hours` after they retired): the OpenCode
// config copy always (a resume makes it again), the whole folder once the worktree is archived or gone and no fence record
// is needed; and folders no agent of the host has any more, when two days old.
func (d *Daemon) hkAgentDirs(ctx context.Context, apply bool) []*v1.HousekeepingItem {
	r := d.store.Read(ctx)
	hours, err := d.settingInt(r, "housekeeping.agent_dir_trim_hours")
	if err != nil || hours <= 0 {
		return nil
	}
	agents, err := r.AllAgents()
	if err != nil {
		return nil
	}
	cutoff := d.now().Add(-time.Duration(hours) * time.Hour)
	times := retiredTimes{}
	known := map[string]bool{}
	var items []*v1.HousekeepingItem
	for _, a := range agents {
		known[a.Id] = true
		if ctx.Err() != nil {
			return items
		}
		dir := d.paths.Agent(a.Id)
		if !trimmable(a) || !pathExists(dir) || d.retiredAt(ctx, times, a).After(cutoff) {
			continue
		}
		xdg := filepath.Join(dir, "opencode-xdg")
		whole := wholeAgentDir(a, dir)
		switch {
		case whole:
			size := dirSize(ctx, dir)
			if apply && !d.trimAgentDir(ctx, a.Id, true) {
				continue
			}
			items = append(items, removeItem("agent_dirs", dir, size))
		case pathExists(xdg):
			size := dirSize(ctx, xdg)
			if apply && !d.trimAgentDir(ctx, a.Id, false) {
				continue
			}
			items = append(items, removeItem("agent_dirs", xdg, size))
		}
	}
	entries, _ := os.ReadDir(filepath.Dir(d.paths.Agent("x")))
	for _, e := range entries {
		if ctx.Err() != nil {
			break
		}
		fi, err := e.Info()
		if err != nil || !e.IsDir() || known[e.Name()] || time.Since(fi.ModTime()) < 48*time.Hour {
			continue
		}
		dir := d.paths.Agent(e.Name())
		size := dirSize(ctx, dir)
		if apply {
			d.removeDeletedAgentFiles([]string{e.Name()})
		}
		items = append(items, removeItem("agent_dirs", dir, size))
	}
	return items
}

// trimmable says whether an agent's folder may be trimmed: retired, nothing running or about to.
func trimmable(a *v1.Agent) bool {
	return a.State == v1.AgentState_AGENT_STATE_RETIRED && !hasProcess(a) && a.PendingReopen == nil && !a.Bridge
}

// wholeAgentDir says whether the whole folder may go: no worktree left to hold fenced files, and no record of them.
func wholeAgentDir(a *v1.Agent, dir string) bool {
	if pathExists(filepath.Join(dir, "ro-fences.json")) {
		return false
	}
	return a.Archived || a.Worktree == "" || !pathExists(a.Worktree)
}

// trimAgentDir removes an agent's folder (or only its OpenCode config copy) under the agent's lock, after reading the agent
// again: one brought back since is left alone. It reports whether it removed.
func (d *Daemon) trimAgentDir(ctx context.Context, id string, whole bool) bool {
	mu := d.agentLock(id)
	mu.Lock()
	defer mu.Unlock()
	cur, err := d.store.Read(ctx).GetAgent(id)
	if err != nil || !trimmable(cur) {
		return false
	}
	dir := d.paths.Agent(id)
	if whole {
		if !wholeAgentDir(cur, dir) {
			return false
		}
		d.removeDeletedAgentFiles([]string{id})
		return true
	}
	if err := removeAllWritable(filepath.Join(dir, "opencode-xdg")); err != nil {
		d.log.Warn("trimming a retired agent's folder", "agent", cur.Name, "err", err)
		return false
	}
	return true
}

// ── database backups ──

// hkDBBackups keeps the newest two `meshd.db.bak-v*` and any younger than `housekeeping.db_backup_keep_days`.
func (d *Daemon) hkDBBackups(ctx context.Context, apply bool) []*v1.HousekeepingItem {
	days, err := d.settingInt(d.store.Read(ctx), "housekeeping.db_backup_keep_days")
	if err != nil || days < 0 {
		return nil
	}
	files, _ := filepath.Glob(d.paths.DB() + ".bak-v*")
	type bak struct {
		path string
		at   time.Time
		size int64
	}
	var baks []bak
	for _, f := range files {
		fi, err := os.Lstat(f)
		if err != nil || !fi.Mode().IsRegular() {
			continue
		}
		at := fi.ModTime()
		// The name carries when it was made: `meshd.db.bak-v<version>-<UTC 20060102T150405>`.
		if i := strings.LastIndexByte(f, '-'); i >= 0 {
			if t, err := time.Parse("20060102T150405", f[i+1:]); err == nil {
				at = t
			}
		}
		baks = append(baks, bak{f, at, fi.Size()})
	}
	sort.Slice(baks, func(i, j int) bool { return baks[i].at.After(baks[j].at) })
	cutoff := d.now().Add(-time.Duration(days) * 24 * time.Hour)
	var items []*v1.HousekeepingItem
	for i, b := range baks {
		if i < 2 || b.at.After(cutoff) {
			continue
		}
		if apply {
			if err := os.Remove(b.path); err != nil {
				items = append(items, keepItem("db_backups", b.path, b.size, firstLine(err.Error())))
				continue
			}
		}
		items = append(items, removeItem("db_backups", b.path, b.size))
	}
	return items
}

// ── caches ──

// goCacheDir is the Go build cache of the daemon's user, "" when it is not one (a folder is trimmed only if Go made it).
func goCacheDir() string {
	dir := os.Getenv("GOCACHE")
	if dir == "" || dir == "off" {
		base := os.Getenv("XDG_CACHE_HOME")
		if base == "" {
			home := hkHome()
			if home == "" {
				return ""
			}
			base = filepath.Join(home, ".cache")
		}
		dir = filepath.Join(base, "go-build")
	}
	if b, err := os.ReadFile(filepath.Join(dir, "README")); err != nil || !strings.Contains(string(b), "cached build artifacts from the Go build system") {
		return ""
	}
	return dir
}

// hkGoCache deletes the Go build cache's least recently used entries until it is under `housekeeping.go_cache_max_gb`. An
// entry used in the last hour is never deleted (a running go command refreshes what it uses, and a missing entry is only a
// miss: Go's own trim does the same), so the pass can stop over the cap.
func (d *Daemon) hkGoCache(ctx context.Context, apply bool) []*v1.HousekeepingItem {
	gb, err := d.settingInt(d.store.Read(ctx), "housekeeping.go_cache_max_gb")
	dir := goCacheDir()
	if err != nil || gb <= 0 || dir == "" {
		return nil
	}
	type entry struct {
		path string
		size int64
		at   time.Time
	}
	var all []entry
	var total int64
	n := 0
	subs, _ := os.ReadDir(dir)
	for _, s := range subs {
		if len(s.Name()) != 2 || !s.IsDir() {
			continue
		}
		files, _ := os.ReadDir(filepath.Join(dir, s.Name()))
		for _, f := range files {
			if n++; n%5000 == 0 && ctx.Err() != nil {
				return nil
			}
			fi, err := f.Info()
			if err != nil || !fi.Mode().IsRegular() {
				continue
			}
			all = append(all, entry{filepath.Join(dir, s.Name(), f.Name()), fi.Size(), fi.ModTime()})
			total += fi.Size()
		}
	}
	limit := int64(gb) << 30
	if total <= limit {
		return nil
	}
	sort.Slice(all, func(i, j int) bool { return all[i].at.Before(all[j].at) })
	floor := d.now().Add(-time.Hour)
	var freed int64
	for _, e := range all {
		if total <= limit || e.at.After(floor) || ctx.Err() != nil {
			break
		}
		if apply {
			if err := os.Remove(e.path); err != nil {
				continue
			}
		}
		total -= e.size
		freed += e.size
	}
	if freed == 0 {
		return []*v1.HousekeepingItem{keepItem("go_cache", dir, total, "over the cap, but every entry was used in the last hour")}
	}
	return []*v1.HousekeepingItem{removeItem("go_cache", dir, freed)}
}

// newestChange is the newest modification time under a folder.
func newestChange(ctx context.Context, root string) time.Time {
	var newest time.Time
	n := 0
	_ = filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if n++; n%2000 == 0 && ctx.Err() != nil {
			return ctx.Err()
		}
		if fi, err := e.Info(); err == nil && fi.ModTime().After(newest) {
			newest = fi.ModTime()
		}
		return nil
	})
	return newest
}

// hkAuditCache deletes a server-audit tool cache nothing in has changed for `housekeeping.audit_cache_days`.
func (d *Daemon) hkAuditCache(ctx context.Context, apply bool) []*v1.HousekeepingItem {
	days, err := d.settingInt(d.store.Read(ctx), "housekeeping.audit_cache_days")
	home := hkHome()
	if err != nil || days <= 0 || home == "" {
		return nil
	}
	root := filepath.Join(home, ".cache", "agent-mesh", "server-audit")
	entries, _ := os.ReadDir(root)
	cutoff := d.now().Add(-time.Duration(days) * 24 * time.Hour)
	var items []*v1.HousekeepingItem
	for _, e := range entries {
		if ctx.Err() != nil {
			break
		}
		p := filepath.Join(root, e.Name())
		if fi, err := os.Lstat(p); err != nil || !fi.IsDir() {
			continue
		}
		if newestChange(ctx, p).After(cutoff) {
			continue
		}
		size := dirSize(ctx, p)
		if apply {
			if err := removeAllWritable(p); err != nil {
				items = append(items, keepItem("audit_cache", p, size, firstLine(err.Error())))
				continue
			}
		}
		items = append(items, removeItem("audit_cache", p, size))
	}
	return items
}

// ── the retired bin/mesh folders ──

// legacyRoots are the folders the old `bin/mesh` tool left, whose children (a run's) this sweeps.
func legacyRoots(home string) []string {
	return []string{
		filepath.Join(home, ".local", "share", "agent-mesh", "worktrees"),
		filepath.Join(home, ".local", "state", "agent-mesh", "archive"),
	}
}

// hkLegacy removes a child of a legacy folder when every git checkout in it is clean and fully pushed, and nothing the host
// uses now lives in it. A child with work stays and is listed.
func (d *Daemon) hkLegacy(ctx context.Context, apply bool) []*v1.HousekeepingItem {
	r := d.store.Read(ctx)
	home := hkHome()
	if home == "" || !d.settingBool(r, "housekeeping.legacy_sweep") {
		return nil
	}
	var inUse []string
	if agents, err := r.AllAgents(); err == nil {
		for _, a := range agents {
			inUse = append(inUse, a.Worktree, a.Repo)
		}
	} else {
		return nil
	}
	if peers, err := r.ListPeers(""); err == nil {
		for _, p := range peers {
			inUse = append(inUse, p.Repo, p.Worktree)
		}
	} else {
		return nil
	}
	var items []*v1.HousekeepingItem
	for _, root := range legacyRoots(home) {
		kids, _ := os.ReadDir(root)
		for _, k := range kids {
			if ctx.Err() != nil {
				return items
			}
			p := filepath.Join(root, k.Name())
			if fi, err := os.Lstat(p); err != nil || !fi.IsDir() {
				continue
			}
			size := cachedSize(ctx, p)
			if why := legacyInUse(p, inUse); why != "" {
				items = append(items, keepItem("legacy", p, size, why))
				continue
			}
			checkouts, deeper := findCheckouts(ctx, p)
			why := ""
			if deeper {
				why = "it holds folders too deep to be sure no checkout with work is in it"
			}
			for _, c := range checkouts {
				if why != "" {
					break
				}
				if w := checkoutWork(ctx, c); w != "" {
					why = filepath.Base(c) + ": " + w
					break
				}
			}
			if why != "" {
				items = append(items, keepItem("legacy", p, size, why))
				continue
			}
			if apply {
				if why := d.removeLegacy(ctx, p, checkouts); why != "" {
					items = append(items, keepItem("legacy", p, size, why))
					continue
				}
			}
			items = append(items, removeItem("legacy", p, size))
		}
	}
	return items
}

// legacyInUse says why a legacy child must stay: it is, or holds, a folder an agent or a peer of the host uses now.
func legacyInUse(p string, inUse []string) string {
	for _, u := range inUse {
		if u != "" && (within(u, p) || within(p, u)) {
			return "the host uses " + u
		}
	}
	return ""
}

// findCheckouts lists the git checkouts (a folder with `.git`) in a folder, to a depth of six, without looking inside them or into
// `node_modules`. deeper says a folder lies below that depth, so a checkout there was not looked for: the caller keeps the folder.
func findCheckouts(ctx context.Context, root string) (out []string, deeper bool) {
	rootDepth := strings.Count(filepath.Clean(root), string(filepath.Separator))
	_ = filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
		if err != nil || ctx.Err() != nil {
			deeper = true // unreadable: not known to be free of work
			return filepath.SkipDir
		}
		if !e.IsDir() || e.Type()&fs.ModeSymlink != 0 || e.Name() == "node_modules" {
			return nil
		}
		if pathExists(filepath.Join(p, ".git")) {
			out = append(out, p)
			return filepath.SkipDir
		}
		if strings.Count(p, string(filepath.Separator))-rootDepth >= 6 {
			deeper = true
			return filepath.SkipDir
		}
		return nil
	})
	return out, deeper
}

// removeLegacy removes a legacy child. A linked worktree goes through its repository (`git worktree remove`, unforced) so no
// stale record stays there; the folder is then removed. It returns why it stayed ("" when gone).
func (d *Daemon) removeLegacy(ctx context.Context, p string, checkouts []string) string {
	for _, c := range checkouts {
		fi, err := os.Lstat(filepath.Join(c, ".git"))
		if err != nil || fi.IsDir() {
			continue // a clone: the folder goes with it
		}
		if repo := repoOfWorktree(ctx, c); repo != "" {
			if _, err := git(ctx, repo, "worktree", "remove", c); err != nil {
				return "git would not remove " + filepath.Base(c) + ": " + firstLine(err.Error())
			}
		}
	}
	if err := removeAllWritable(p); err != nil {
		return firstLine(err.Error())
	}
	return ""
}

// ── mesh disk ──

// Disk says what agent-mesh keeps on the disk, by part, and with plan what each rule would remove.
func (d *Daemon) Disk(ctx context.Context, req *connect.Request[v1.DiskRequest]) (*connect.Response[v1.DiskResponse], error) {
	out := &v1.DiskResponse{}
	if used, ok := diskUsedPercent(d.paths.Dir); ok {
		out.DiskUsedPercent = used
	}
	home := hkHome()
	add := func(name, p, note string, shared bool, bytes int64) {
		out.Parts = append(out.Parts, &v1.DiskPart{Name: name, Path: p, Bytes: bytes, Note: note, Shared: shared})
		if !shared {
			out.OwnedBytes += bytes
		}
	}
	state := d.paths.Dir
	add("database", d.paths.DB(), "the daemon's records", false, globSize(ctx, d.paths.DB())+globSize(ctx, d.paths.DB()+"-*"))
	add("database backups", d.paths.DB()+".bak-v*", "one per schema migration; the newest two and the last `housekeeping.db_backup_keep_days` days are kept", false, globSize(ctx, d.paths.DB()+".bak-v*"))
	add("agents", filepath.Join(state, "agents"), "a folder per agent: an OpenCode config copy and a token; trimmed once the agent is retired (`housekeeping.agent_dir_trim_hours`)", false, cachedSize(ctx, filepath.Join(state, "agents")))
	add("runs", filepath.Join(state, "runs"), "each run's plans, reports, attachments; goes with the run when it is deleted (`housekeeping.prune_ended_runs_days`)", false, cachedSize(ctx, filepath.Join(state, "runs")))
	r := d.store.Read(ctx)
	if peers, err := r.ListPeers(""); err == nil {
		var n int64
		seen := map[string]bool{}
		for _, p := range peers {
			if p.Cloned && !seen[p.Repo] {
				seen[p.Repo] = true
				n += cachedSize(ctx, p.Repo)
			}
		}
		add("peer clones", "(the peers' clones)", "cloned without file contents (`--filter=blob:none`); the folders you added by path are yours and not counted", false, n)
	}
	if home != "" {
		if dir := goCacheDir(); dir != "" {
			add("go build cache", dir, "trimmed to `housekeeping.go_cache_max_gb`", false, cachedSize(ctx, dir))
		}
		add("server-audit cache", filepath.Join(home, ".cache", "agent-mesh", "server-audit"), "tool databases; dropped when idle (`housekeeping.audit_cache_days`)", false, cachedSize(ctx, filepath.Join(home, ".cache", "agent-mesh", "server-audit")))
		add("release builds", filepath.Join(home, "agent-mesh-dist"), "yours: `scripts/release.sh` keeps the newest two beside its `--out`", false, cachedSize(ctx, filepath.Join(home, "agent-mesh-dist")))
		for _, lr := range legacyRoots(home) {
			add("retired bin/mesh leftovers", lr, "swept when clean and pushed (`housekeeping.legacy_sweep`)", false, cachedSize(ctx, lr))
		}
		add("pnpm store", filepath.Join(home, ".local", "share", "pnpm"), "shared with your other projects, never deleted from: `pnpm store prune` removes what no project uses", true, cachedSize(ctx, filepath.Join(home, ".local", "share", "pnpm")))
		add("gradle cache", filepath.Join(home, ".gradle"), "shared with your other projects, never deleted from: `./gradlew --stop`, then remove `~/.gradle/caches` to start fresh", true, cachedSize(ctx, filepath.Join(home, ".gradle")))
		add("playwright browsers", filepath.Join(home, ".cache", "ms-playwright"), "shared with your other projects, never deleted from", true, cachedSize(ctx, filepath.Join(home, ".cache", "ms-playwright")))
	}
	// Each run's worktrees folder, by what the host knows of the run.
	runs := map[string]*v1.Run{}
	if all, err := r.ListRuns(true); err == nil {
		for _, run := range all {
			runs[run.Id] = run
		}
	}
	if entries, err := os.ReadDir(d.worktrees()); err == nil {
		for _, e := range entries {
			if !e.IsDir() || e.Name() == "peers" {
				continue
			}
			dr := &v1.DiskRun{RunId: e.Name(), Status: "none", Bytes: cachedSize(ctx, filepath.Join(d.worktrees(), e.Name()))}
			if run := runs[e.Name()]; run != nil {
				dr.Title = run.Title
				dr.Status = "open"
				if run.Status == v1.RunStatus_RUN_STATUS_CLOSED {
					dr.Status = "closed"
				}
			}
			out.Runs = append(out.Runs, dr)
		}
	}
	// The worktrees part adds up the runs (each sized once) and the peers' folder.
	worktrees := cachedSize(ctx, filepath.Join(d.worktrees(), "peers"))
	for _, dr := range out.Runs {
		worktrees += dr.Bytes
	}
	add("worktrees", d.worktrees(), "a worktree per agent; retired agents' go after `retired.archive_after_hours`, a closed run's after `housekeeping.closed_run_worktree_hours`, idle ones lose their dependency folders (`housekeeping.deps_idle_days`)", false, worktrees)
	sort.Slice(out.Runs, func(i, j int) bool { return out.Runs[i].Bytes > out.Runs[j].Bytes })
	sort.SliceStable(out.Parts, func(i, j int) bool { return out.Parts[i].Bytes > out.Parts[j].Bytes })
	if req.Msg.Plan {
		for _, rule := range d.housekeepingRules() {
			out.Items = append(out.Items, rule.run(ctx, false)...)
		}
	}
	return connect.NewResponse(out), nil
}
