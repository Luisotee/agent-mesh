package daemon

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/hkclean"
	"github.com/Luisotee/agent-mesh/daemon/internal/notice"
	"github.com/Luisotee/agent-mesh/daemon/internal/statedir"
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

// homeRules are the rules that clean the user's home rather than this daemon's state dir.
var homeRules = []string{"go_cache", "audit_cache", "pnpm", "gradle", "build_caches", "journal", "legacy"}

// secondDaemon says another daemon is installed for this user: a dev or test instance beside it. The home is the installed one's to
// clean, which alone knows what its agents and peers use there.
func (d *Daemon) secondDaemon() bool {
	dir := statedir.Installed(os.Getenv)
	return dir != "" && !sameDir(dir, d.paths.Dir) && pathExists(statedir.Paths{Dir: dir}.DB())
}

func (d *Daemon) housekeepingRules() []hkRule {
	rules := []hkRule{
		{"worktrees", d.hkWorktrees},
		{"orphan_worktrees", d.hkOrphanWorktrees},
		{"branches", d.hkBranches},
		{"deps", d.hkDeps},
		{"agent_dirs", d.hkAgentDirs},
		{"snapshots", d.forgetSnapshots},
		{"run_files", d.hkRunFiles},
		{"db_backups", d.hkDBBackups},
		{"database", d.hkDatabase},
		{"go_cache", d.hkGoCache},
		{"audit_cache", d.hkAuditCache},
		{"pnpm", d.hkPnpm},
		{"gradle", d.hkGradle},
		{"build_caches", d.hkBuildCaches},
		{"journal", d.hkJournal},
		{"legacy", d.hkLegacy},
		// Last: a clone made again can take minutes, and the rules above should not wait for it. A clone past its TTL is removed
		// before the others are converted.
		{"peer_clones", d.hkPeerClones},
		{"peers", d.hkPeers},
	}
	if d.secondDaemon() {
		rules = slices.DeleteFunc(rules, func(r hkRule) bool { return slices.Contains(homeRules, r.name) })
	}
	return rules
}

// hkMu serializes the passes: the hourly one and a `mesh housekeeping` never run together.
var hkMu sync.Mutex

// housekeepingPass is the scheduled pass: every rule, applied.
func (d *Daemon) housekeepingPass(ctx context.Context) {
	d.housekeepingPassTrigger(ctx, "schedule")
}

func (d *Daemon) housekeepingPassTrigger(ctx context.Context, trigger string) {
	hkMu.Lock()
	defer hkMu.Unlock()
	d.runHousekeeping(ctx, trigger)
	d.hkPassed.Store(true)
}

// runHousekeeping applies every rule, records what went in `<state>/housekeeping.jsonl`, and says what went (and what stayed)
// with the bytes freed per rule. The caller holds hkMu.
func (d *Daemon) runHousekeeping(ctx context.Context, trigger string) ([]*v1.HousekeepingItem, map[string]int64) {
	var all []*v1.HousekeepingItem
	var recs []hkclean.Record
	freed := map[string]int64{}
	now := d.now()
	for _, rule := range d.housekeepingRules() {
		if ctx.Err() != nil {
			break
		}
		items := rule.run(ctx, true)
		var n, bytes int64
		for _, it := range items {
			if it.Action == "remove" || it.Action == "convert" || (it.Action == "run" && it.Bytes > 0) {
				n++
				bytes += it.Bytes
				if it.Bytes > 0 || it.Action == "remove" {
					recs = append(recs, hkclean.Record{At: now, Host: "local", Rule: rule.name, Path: it.Path, Bytes: it.Bytes, Trigger: trigger})
				}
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
	if len(recs) > 0 && hkHome() != "" {
		_ = hkclean.Append(d.paths.HousekeepingLog(), now, recs...)
	}
	return all, freed
}

// diskPressured reports whether the state disk (or temp dir) is at or over `housekeeping.disk_alert_percent`.
func (d *Daemon) diskPressured(r store.Reader) bool {
	limit, err := d.settingInt(r, "housekeeping.disk_alert_percent")
	if err != nil || limit <= 0 {
		return false
	}
	if u, ok := diskUsedPercent(d.paths.Dir); ok && u >= float64(limit) {
		return true
	}
	if u, ok := diskUsedPercent(os.TempDir()); ok && u >= float64(limit) {
		return true
	}
	return false
}

// fullDiskCap is a cache's size limit (GB) on a full disk: half of it, at least 2, never more than it was.
func fullDiskCap(gb int) int { return min(gb, max(2, gb/2)) }

// RunHousekeeping runs every rule once now.
func (d *Daemon) RunHousekeeping(ctx context.Context, _ *connect.Request[v1.RunHousekeepingRequest]) (*connect.Response[v1.RunHousekeepingResponse], error) {
	hkMu.Lock()
	defer hkMu.Unlock()
	items, freed := d.runHousekeeping(ctx, "manual")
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
		if key, ok := hardlinkKey(fi); ok {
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
		if err := ignoredRefusal(ctx, a); err != nil {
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
// a worktree that held work). A git worktree in it with no change, no commit missing from every remote and no ignored data (ignoredData) is removed with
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
	if apply {
		mu := d.worktreeLock(p)
		mu.Lock()
		defer mu.Unlock()
	}
	if why := checkoutWork(ctx, p); why != "" {
		return keepItem("orphan_worktrees", p, size, why)
	}
	repo := repoOfWorktree(ctx, p)
	if repo == "" {
		return keepItem("orphan_worktrees", p, size, "its repository can't be found")
	}
	if why := ignoredData(ctx, repo, p); why != "" {
		return keepItem("orphan_worktrees", p, size, why)
	}
	if apply {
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
	common, err := gitPath(gitRO(ctx, wt, "rev-parse", "--path-format=absolute", "--git-common-dir"))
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
	runs, err := r.ListRuns(true)
	if err != nil {
		return nil
	}
	closed, known := map[string]bool{}, map[string]bool{}
	for _, run := range runs {
		known[run.Id] = true
		closed[run.Id] = run.Status == v1.RunStatus_RUN_STATUS_CLOSED
	}
	// A closed run's worktree still here when it should be gone holds work, not a build: its folders go then, not days later.
	closedCutoff := cutoff
	if hours, err := d.settingInt(r, "housekeeping.closed_run_worktree_hours"); err == nil && hours > 0 {
		if t := d.now().Add(-time.Duration(hours) * time.Hour); t.After(cutoff) {
			closedCutoff = t
		}
	}
	type wt struct {
		alive, open, orphan bool
		last                time.Time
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
		w.open = w.open || !closed[a.RunId]
	}
	for _, p := range d.orphanFolders(known) {
		if fi, err := os.Lstat(filepath.Join(p, ".git")); err == nil && byPath[p] == nil {
			byPath[p] = &wt{last: fi.ModTime(), orphan: true}
		}
	}
	var items []*v1.HousekeepingItem
	live := snapshotLivePaths()
	for p, w := range byPath {
		if ctx.Err() != nil {
			break
		}
		due := cutoff
		if !w.open {
			due = closedCutoff
		}
		if w.alive || w.last.After(due) || !pathExists(filepath.Join(p, ".git")) {
			continue
		}
		folders := depFolders(ctx, p)
		if w.orphan && len(folders) > 0 {
			// Its agent's row is gone, and with it when it was last used: the files say it.
			if readTree(ctx, p, due).fresh {
				continue
			}
		}
		busy, _ := live.inUse(p)
		for _, abs := range folders {
			size := dirSize(ctx, abs)
			// A job outlives the agent that started it: its worktree is idle, and the job still reads its environment.
			if busy || live.runsFrom(abs) {
				items = append(items, keepItem("deps", abs, size, "a process still uses it"))
				continue
			}
			if why := clonedWork(ctx, p, abs); why != "" {
				items = append(items, keepItem("deps", abs, size, why))
				continue
			}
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

// orphanFolders are the worktree folders of runs the host does not have.
func (d *Daemon) orphanFolders(known map[string]bool) []string {
	var out []string
	entries, _ := os.ReadDir(d.worktrees())
	for _, e := range entries {
		if !e.IsDir() || e.Name() == "peers" || known[e.Name()] {
			continue
		}
		kids, _ := os.ReadDir(filepath.Join(d.worktrees(), e.Name()))
		for _, k := range kids {
			if k.IsDir() {
				out = append(out, filepath.Join(d.worktrees(), e.Name(), k.Name()))
			}
		}
	}
	return out
}

// depFolders are the git-ignored dependency and build folders of a worktree and of the repositories cloned inside it, which git
// itself names only as one folder each.
func depFolders(ctx context.Context, wt string) []string {
	checkouts := []string{wt}
	entries, _ := os.ReadDir(wt)
	for _, e := range entries {
		if p := filepath.Join(wt, e.Name()); e.IsDir() && !depFolder(wt, e.Name()) {
			inner, _ := findCheckouts(ctx, p)
			checkouts = append(checkouts, inner...)
		}
	}
	var out []string
	for _, c := range checkouts {
		raw, _, _, err := gitRORaw(ctx, c, "ls-files", "-z", "--others", "--ignored", "--exclude-standard", "--directory")
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(raw), "\x00") {
			rel, isFolder := strings.CutSuffix(line, "/")
			if !isFolder || !depFolder(c, rel) {
				continue
			}
			abs := filepath.Join(c, filepath.FromSlash(rel))
			if fi, err := os.Lstat(abs); err == nil && fi.IsDir() && within(abs, wt) {
				out = append(out, abs)
			}
		}
	}
	return out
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
// Cargo crate's `target` (a `Cargo.toml` beside it), a Python environment (`pyvenv.cfg` in it) with the list it was installed
// from beside it, Next.js's `.next` and Dart's `.dart_tool`.
func depFolder(wt, rel string) bool {
	parent := filepath.Join(wt, filepath.FromSlash(path.Dir(rel)))
	switch path.Base(rel) {
	case "node_modules", ".gradle":
		return true
	case "build":
		return pathExists(filepath.Join(parent, "build.gradle")) || pathExists(filepath.Join(parent, "build.gradle.kts"))
	case "target":
		return pathExists(filepath.Join(parent, "Cargo.toml"))
	case ".next":
		return pathExists(filepath.Join(parent, "package.json"))
	case ".dart_tool":
		return pathExists(filepath.Join(parent, "pubspec.yaml"))
	case ".venv", "venv":
		if !pathExists(filepath.Join(wt, filepath.FromSlash(rel), "pyvenv.cfg")) {
			return false
		}
		if m, _ := filepath.Glob(filepath.Join(globEscape(parent), "requirements*.txt")); len(m) > 0 {
			return true
		}
		for _, f := range []string{"uv.lock", "poetry.lock", "pdm.lock", "Pipfile.lock", "pyproject.toml"} {
			if pathExists(filepath.Join(parent, f)) {
				return true
			}
		}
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
	known := map[string]bool{}
	var items []*v1.HousekeepingItem
	for _, a := range agents {
		known[a.Id] = true
		if ctx.Err() != nil {
			return items
		}
		dir := d.paths.Agent(a.Id)
		if !trimmable(a) || !pathExists(dir) || d.retiredAt(ctx, a).After(cutoff) {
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

// hkGoCache deletes the Go build cache's entries not used for `housekeeping.go_cache_days`, whatever its size (Go's own trim waits
// five days too, but only while a go command runs), then the least recently used ones until it is under `housekeeping.go_cache_max_gb`
// when it is still over (a cap beside the age, not what starts the pass). An entry used in the last hour is never deleted (a running
// go command refreshes what it uses, and a missing entry is only a miss), so the cap can stay unmet.
func (d *Daemon) hkGoCache(ctx context.Context, apply bool) []*v1.HousekeepingItem {
	r := d.store.Read(ctx)
	days, err := d.settingInt(r, "housekeeping.go_cache_days")
	if err != nil {
		return nil
	}
	gb, err := d.settingInt(r, "housekeeping.go_cache_max_gb")
	dir := goCacheDir()
	if err != nil || dir == "" || days <= 0 && gb <= 0 {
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
	sort.Slice(all, func(i, j int) bool { return all[i].at.Before(all[j].at) })
	now := d.now()
	grace := time.Hour
	capGB := gb
	if d.diskPressured(r) {
		grace = 10 * time.Minute
		if capGB > 0 {
			capGB = fullDiskCap(capGB)
		}
	}
	graceCutoff := now.Add(-grace)
	aged := now.Add(-time.Duration(days) * 24 * time.Hour)
	limit := int64(capGB) << 30
	var freed int64
	for _, e := range all {
		if ctx.Err() != nil || e.at.After(graceCutoff) {
			break
		}
		old := days > 0 && e.at.Before(aged)
		over := capGB > 0 && total > limit
		if !old && !over {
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
		return nil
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

// ── the retired bin/mesh leftovers ──

// legacyDirs are the retired `bin/mesh` tool's leftovers, as the folders whose children go and the folders that go whole.
func legacyDirs(home string) (children, whole []string) {
	children = []string{
		filepath.Join(home, ".local", "share", "agent-mesh", "worktrees"),
		filepath.Join(home, ".local", "state", "agent-mesh", "archive"),
		filepath.Join(home, ".config", "herdr", "session-snapshots"),
	}
	whole = []string{filepath.Join(home, ".local", "state", "herdr"), filepath.Join(home, ".config", "herdr", "herdr-client.log")}
	// bin/mesh's run folders (`m` and four or five hex digits) beside its state files.
	if kids, err := os.ReadDir(filepath.Join(home, ".local", "state", "agent-mesh")); err == nil {
		for _, k := range kids {
			if k.IsDir() && legacyRun.MatchString(k.Name()) {
				whole = append(whole, filepath.Join(home, ".local", "state", "agent-mesh", k.Name()))
			}
		}
	}
	return children, whole
}

var legacyRun = regexp.MustCompile(`^m[0-9a-f]{4,5}$`)

// hkLegacy deletes the retired `bin/mesh` tool's leftovers, whatever they hold: the tool is gone and the user has said they go. A git
// checkout in them with commits no remote has is told in the item (the dry run lists it) but goes all the same. Only what the host
// uses now stays (a path an agent or peer works in).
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
	children, whole := legacyDirs(home)
	var targets []string
	for _, root := range children {
		kids, _ := os.ReadDir(root)
		for _, k := range kids {
			targets = append(targets, filepath.Join(root, k.Name()))
		}
	}
	targets = append(targets, whole...)
	var items []*v1.HousekeepingItem
	for _, p := range targets {
		if ctx.Err() != nil {
			return items
		}
		if fi, err := os.Lstat(p); err != nil || fi.Mode()&os.ModeSymlink != 0 {
			continue
		}
		size := cachedSize(ctx, p)
		if why := legacyInUse(p, inUse); why != "" {
			items = append(items, keepItem("legacy", p, size, why))
			continue
		}
		checkouts, _ := findCheckouts(ctx, p)
		var told []string
		for _, c := range checkouts {
			if w := checkoutWork(ctx, c); w != "" {
				told = append(told, filepath.Base(c)+": "+w)
			}
		}
		if apply {
			if why := d.removeLegacy(ctx, p, checkouts); why != "" {
				items = append(items, keepItem("legacy", p, size, why))
				continue
			}
		}
		it := removeItem("legacy", p, size)
		if len(told) > 0 {
			it.Reason = "goes anyway, with work no remote has: " + strings.Join(told, "; ")
		}
		items = append(items, it)
	}
	return items
}

// legacyInUse says why a legacy path must stay: it is, or holds, a folder an agent or a peer of the host uses now.
func legacyInUse(p string, inUse []string) string {
	for _, u := range inUse {
		if u != "" && (within(u, p) || within(p, u)) {
			return "the host uses " + u
		}
	}
	return ""
}

// findCheckouts lists the git checkouts (a folder with `.git`) in a folder, to a depth of six, without looking inside them or into
// `node_modules`. deeper says a folder lies below that depth or could not be read, so a checkout there was not looked for.
func findCheckouts(ctx context.Context, root string) (out []string, deeper bool) {
	rootDepth := strings.Count(filepath.Clean(root), string(filepath.Separator))
	_ = filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
		if err != nil || ctx.Err() != nil {
			deeper = true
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

// removeLegacy deletes a legacy path. A linked worktree is first taken out of its repository's list (`git worktree remove --force`, so no
// stale record stays there), then the folder goes. It returns why it stayed ("" when gone).
func (d *Daemon) removeLegacy(ctx context.Context, p string, checkouts []string) string {
	for _, c := range checkouts {
		fi, err := os.Lstat(filepath.Join(c, ".git"))
		if err != nil || fi.IsDir() {
			continue // a clone: the folder goes with it
		}
		if repo := repoOfWorktree(ctx, c); repo != "" {
			_, _ = git(ctx, repo, "worktree", "remove", "--force", c)
		}
	}
	if err := removeAllWritable(p); err != nil {
		return firstLine(err.Error())
	}
	return ""
}

// ── mesh disk ──

// notAgentMesh are the places that grow on the host and are not agent-mesh's to prune: listed by `mesh disk` with why.
func notAgentMesh(home string) []*v1.DiskPart {
	m := func(name, rel, note string) *v1.DiskPart {
		return &v1.DiskPart{Name: name, Path: filepath.Join(home, rel), Note: note, Shared: true}
	}
	return []*v1.DiskPart{
		m("OpenCode history", ".local/share/opencode", "the user's own OpenCode conversations: never touched"),
		m("Claude Code data", ".claude", "Claude Code's own conversations and settings; it keeps them 30 days itself"),
		m("Claude Code downloads", ".local/share/claude", "Claude Code's own program versions"),
		m("npm cache", ".npm", "npm's own cache, shared with the user's other projects: `npm cache clean --force`"),
		m("Copilot cache", ".cache/copilot", "Copilot is off; its own cache"),
		m("herdr plugins", ".config/herdr/plugins", "herdr's own configuration, not its state: kept"),
		m("uv cache", ".cache/uv", "uv's own, shared with the user's projects: `uv cache prune`"),
		m("pip cache", ".cache/pip", "pip's own: `pip cache purge`"),
		m("Cargo registry", ".cargo/registry", "Cargo's downloaded crates, which it cleans itself"),
	}
}

// Disk says what agent-mesh keeps on the disk, by part, and with plan what each rule would remove.
func (d *Daemon) Disk(ctx context.Context, req *connect.Request[v1.DiskRequest]) (*connect.Response[v1.DiskResponse], error) {
	out := d.diskParts(ctx)
	out.KeptWorktrees = d.keptWorktrees(ctx)
	out.Parts = append(out.Parts, d.hostParts(ctx)...)
	now := d.now()
	if hkHome() != "" {
		out.Freed_7DByHost = hkclean.Freed7DByHost(d.paths.HousekeepingLog(), now)
		if req.Msg.Log {
			for _, rec := range hkclean.Read(d.paths.HousekeepingLog(), now) {
				out.Removed = append(out.Removed, &v1.HousekeepingRecord{
					At:      timestamppb.New(rec.At),
					Host:    rec.Host,
					Rule:    rec.Rule,
					Path:    rec.Path,
					Bytes:   rec.Bytes,
					Trigger: rec.Trigger,
				})
			}
		}
	}
	if req.Msg.Plan {
		for _, rule := range d.housekeepingRules() {
			out.Items = append(out.Items, rule.run(ctx, false)...)
		}
	}
	return connect.NewResponse(out), nil
}

// diskParts measures what agent-mesh keeps: its parts and their total, the runs' worktree folders, and the places that are not its own.
func (d *Daemon) diskParts(ctx context.Context) *v1.DiskResponse {
	out := &v1.DiskResponse{}
	if used, ok := diskUsedPercent(d.paths.Dir); ok {
		out.DiskUsedPercent = used
	}
	r := d.store.Read(ctx)
	if gb, err := d.settingInt(r, "housekeeping.disk_budget_gb"); err == nil && gb > 0 {
		out.BudgetBytes = int64(gb) << 30
	}
	home := hkHome()
	add := func(name, p, note string, bytes int64) {
		out.Parts = append(out.Parts, &v1.DiskPart{Name: name, Path: p, Bytes: bytes, Note: note})
		out.OwnedBytes += bytes
	}
	state := d.paths.Dir
	add("database", d.paths.DB(), "the daemon's records; compacted every `housekeeping.vacuum_days`", globSize(ctx, d.paths.DB())+globSize(ctx, d.paths.DB()+"-*"))
	add("database backups", d.paths.DB()+".bak-v*", "one per schema migration; the newest two and the last `housekeeping.db_backup_keep_days` days are kept", globSize(ctx, d.paths.DB()+".bak-v*"))
	add("OpenCode database", d.paths.OpenCodeDB(), "the mesh's own OpenCode 2 sessions, kept apart from your own OpenCode database so its shared service never drains them; not pruned yet", globSize(ctx, d.paths.OpenCodeDB())+globSize(ctx, d.paths.OpenCodeDB()+"-*"))
	add("agents", filepath.Join(state, "agents"), "a folder per agent: an OpenCode config copy and a token; trimmed once the agent is retired (`housekeeping.agent_dir_trim_hours`)", cachedSize(ctx, filepath.Join(state, "agents")))
	add("runs", filepath.Join(state, "runs"), "each run's plans, reports, attachments; an ended run's files go after `housekeeping.run_files_days`, the run itself after `housekeeping.prune_ended_runs_days`", cachedSize(ctx, filepath.Join(state, "runs")))
	if peers, err := r.ListPeers(""); err == nil {
		peersDir := d.peersDir(r)
		var n int64
		seen := map[string]bool{}
		for _, p := range peers {
			if (p.Cloned || !p.InClone && peersDir != "" && within(p.Repo, peersDir)) && !seen[p.Repo] {
				seen[p.Repo] = true
				n += cachedSize(ctx, p.Repo)
			}
		}
		add("peer clones", "(the peers' clones)", "cloned without file contents; the daemon's own and those in `peers.dir`: one nobody asked for `housekeeping.peer_clone_ttl_days` is removed and cloned again by the next ask; your own checkouts and folders added by path elsewhere are not counted", n)
	}
	if home != "" {
		if dir := goCacheDir(); dir != "" {
			add("go build cache", dir, "entries unused for `housekeeping.go_cache_days` go, and it is capped at `housekeeping.go_cache_max_gb`", cachedSize(ctx, dir))
		}
		var apps int64
		for _, p := range appCacheDirs(home) {
			apps += cachedSize(ctx, p)
		}
		add("app build folders", filepath.Join(home, ".cache", appCachePrefix+"*"), "what the desktop app's builds share; a part unused for `housekeeping.build_cache_days` goes", apps)
		audit := filepath.Join(home, ".cache", "agent-mesh", "server-audit")
		add("server-audit cache", audit, "tool databases; dropped when idle (`housekeeping.audit_cache_days`)", cachedSize(ctx, audit))
		dist := filepath.Join(home, "agent-mesh-dist")
		add("release builds", dist, "yours: `scripts/release.sh` keeps the newest two beside its `--out`", cachedSize(ctx, dist))
		children, whole := legacyDirs(home)
		var legacy int64
		for _, p := range append(children, whole...) {
			legacy += cachedSize(ctx, p)
		}
		add("retired bin/mesh leftovers", "~/.local/share/agent-mesh, ~/.local/state/agent-mesh, herdr's state", "deleted (`housekeeping.legacy_sweep`)", legacy)
		pnpm := filepath.Join(home, ".local", "share", "pnpm")
		add("pnpm store", pnpm, "`pnpm store prune` every `housekeeping.pnpm_prune_days` days", cachedSize(ctx, pnpm))
		var gradleBytes int64
		for _, g := range gradleHomes(home) {
			gradleBytes += cachedSize(ctx, g)
		}
		add("gradle cache", filepath.Join(home, ".gradle"), "versions no repo pins and idle caches go weekly in `~/.gradle` and `~/.local/opt/gradle-home` (`housekeeping.gradle_cache_days`); `modules-2` is Gradle's own", gradleBytes)
		pw := filepath.Join(home, ".cache", "ms-playwright")
		out.Parts = append(out.Parts, &v1.DiskPart{Name: "playwright browsers", Path: pw, Bytes: cachedSize(ctx, pw), Note: "found, not covered: the browsers the user's tests download, which they need", Shared: true})
		for _, np := range notAgentMesh(home) {
			if pathExists(np.Path) {
				np.Bytes = cachedSize(ctx, np.Path)
				out.Parts = append(out.Parts, np)
			}
		}
	}
	// Each run's worktrees folder, by what the host knows of the run.
	runs := map[string]*v1.Run{}
	if all, err := r.ListRuns(true); err == nil {
		for _, run := range all {
			runs[run.Id] = run
		}
	}
	var worktrees int64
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
			worktrees += dr.Bytes
			out.Runs = append(out.Runs, dr)
		}
	}
	worktrees += cachedSize(ctx, filepath.Join(d.worktrees(), "peers"))
	add("worktrees", d.worktrees(), "a worktree per agent; retired agents' go after `retired.archive_after_hours`, a closed run's after `housekeeping.closed_run_worktree_hours`, idle ones lose their dependency folders (`housekeeping.deps_idle_days`)", worktrees)
	sort.Slice(out.Runs, func(i, j int) bool { return out.Runs[i].Bytes > out.Runs[j].Bytes })
	sort.SliceStable(out.Parts, func(i, j int) bool {
		return !out.Parts[i].Shared && out.Parts[j].Shared || out.Parts[i].Shared == out.Parts[j].Shared && out.Parts[i].Bytes > out.Parts[j].Bytes
	})
	return out
}

// diskBudgetMeta holds when the user was last told that agent-mesh is over its soft target ("" while it is under).
const diskBudgetMeta = "disk_budget_alerted"

// diskBudgetEvery is how often the user is told while it stays over.
const diskBudgetEvery = 7 * 24 * time.Hour

// diskBudgetPass tells the user (an info) when what agent-mesh keeps is over `housekeeping.disk_budget_gb` after a daily pass, with the
// largest things and what releases each, and again every week while it stays over. It removes nothing: the rules trim by age, whatever the total.
func (d *Daemon) diskBudgetPass(ctx context.Context) {
	if !d.hkDue(ctx, "budget", 24*time.Hour) {
		return
	}
	disk := d.diskParts(ctx)
	if disk.BudgetBytes <= 0 {
		return
	}
	r := d.store.Read(ctx)
	v, _ := r.Meta(diskBudgetMeta)
	over := disk.OwnedBytes > disk.BudgetBytes
	if !over {
		if v != "" {
			_ = d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error { return tx.PutMeta(diskBudgetMeta, "") })
		}
		return
	}
	if t, err := time.Parse(time.RFC3339, v); err == nil && d.now().Sub(t) < diskBudgetEvery {
		return
	}
	_ = d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error {
		return tx.PutMeta(diskBudgetMeta, d.now().UTC().Format(time.RFC3339))
	})
	d.tellHostNotice(ctx, &notice.Notice{Kind: notice.Report, Title: fmt.Sprintf("agent-mesh keeps %s on the disk", humanGB(disk.OwnedBytes)),
		Body: fmt.Sprintf("That is over the %s target after the daily cleanup, which removes things by age, not by size. The largest: %s. `mesh disk` shows the rest.", humanGB(disk.BudgetBytes), strings.Join(largestOf(disk, 3), "; ")),
		Tag:  "disk-budget"})
}

// largestOf names the largest things agent-mesh keeps, each run's worktrees on their own, with what releases each.
func largestOf(disk *v1.DiskResponse, n int) []string {
	type thing struct {
		bytes int64
		text  string
	}
	var all []thing
	for _, p := range disk.Parts {
		if !p.Shared && p.Name != "worktrees" {
			all = append(all, thing{p.Bytes, p.Name + ", trimmed by age"})
		}
	}
	for _, r := range disk.Runs {
		switch r.Status {
		case "open":
			all = append(all, thing{r.Bytes, fmt.Sprintf("the worktrees of the open run %q, which go some hours after you close it", r.Title)})
		case "closed":
			all = append(all, thing{r.Bytes, fmt.Sprintf("the worktrees of the closed run %q, which go by themselves unless they hold work", r.Title)})
		default:
			all = append(all, thing{r.Bytes, "worktrees with work in them of the deleted run " + r.RunId})
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].bytes > all[j].bytes })
	var out []string
	for _, t := range all[:min(n, len(all))] {
		out = append(out, sizeText(t.bytes)+" "+t.text)
	}
	return out
}

func humanGB(n int64) string { return fmt.Sprintf("%.1f GB", float64(n)/(1<<30)) }
