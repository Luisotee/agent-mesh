package daemon

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// More disk rules. Every one decides by age or state (a TTL, retired, closed, idle), never by how big a thing is: a small leftover
// goes on the same schedule as a big one. The rules that start another tool (`pnpm store prune`, a database vacuum, `journalctl`)
// run on a schedule of days kept in the store's meta table (hkDue), not every pass.

const hkMetaPrefix = "hk_last_"

// hkDue says whether a scheduled rule is due, and marks it done now when it is: the last run is kept in the meta table so a restart
// does not start the schedule again.
func (d *Daemon) hkDue(ctx context.Context, name string, every time.Duration) bool {
	r := d.store.Read(ctx)
	if v, err := r.Meta(hkMetaPrefix + name); err == nil {
		if t, err := time.Parse(time.RFC3339, v); err == nil && d.now().Sub(t) < every {
			return false
		}
	} else if err != store.ErrNotFound {
		return false
	}
	_ = d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error {
		return tx.PutMeta(hkMetaPrefix+name, d.now().UTC().Format(time.RFC3339))
	})
	return true
}

// housekeepingEvery is the pass's period.
const housekeepingEvery = 30 * time.Minute

// housekeepingDueKey is the meta key holding when the next pass is due, so a restart does not move it.
const housekeepingDueKey = "hk_pass_due"

// housekeepingStart says what the pass loop takes as its last pass: the first pass is 30 minutes after the daemon starts, so an
// install removes nothing before `mesh disk --plan` was read. A pass already due within the next 30 minutes (stored when the last one
// ran or the daemon last started) keeps its time, so a daemon restarted every few minutes still gets its passes.
func (d *Daemon) housekeepingStart(ctx context.Context) time.Time {
	now := d.now()
	due := now.Add(housekeepingEvery)
	if v, err := d.store.Read(ctx).Meta(housekeepingDueKey); err == nil {
		if t, err := time.Parse(time.RFC3339, v); err == nil && t.After(now) && t.Before(due) {
			due = t
		}
	}
	d.setHousekeepingDue(ctx, due)
	return due.Add(-housekeepingEvery)
}

func (d *Daemon) setHousekeepingDue(ctx context.Context, due time.Time) {
	_ = d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error {
		return tx.PutMeta(housekeepingDueKey, due.UTC().Format(time.RFC3339))
	})
}

// procRunning says whether a process of the host runs a command line that has one of the words in its arguments (the first one
// being its program, matched whole, the others by the start of their last path element): a rule that would clean what a build is using
// waits for the build.
func procRunning(words ...string) bool {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return false
	}
	for _, e := range entries {
		if _, err := strconv.Atoi(e.Name()); err != nil {
			continue
		}
		b, err := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
		if err != nil || len(b) == 0 {
			continue
		}
		args := strings.Split(string(bytes.TrimRight(b, "\x00")), "\x00")
		for _, w := range words {
			if filepath.Base(args[0]) == w {
				return true
			}
			for _, a := range args[1:] {
				if strings.HasPrefix(filepath.Base(a), w) {
					return true // `node …/pnpm.cjs`, `java … GradleWrapperMain`: also a file that only names it, which only delays a cleanup
				}
			}
		}
	}
	return false
}

// lastUsed is when a file was last read or written, as far as the file system says (the newer of its access and modification time). A
// folder's is its modification time only: listing it, as every size walk does, moves its access time.
func lastUsed(fi fs.FileInfo) time.Time {
	t := fi.ModTime()
	if fi.IsDir() {
		return t
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		if a := time.Unix(int64(st.Atim.Sec), int64(st.Atim.Nsec)); a.After(t) {
			t = a
		}
	}
	return t
}

func runItem(rule, what string, bytes int64, reason string) *v1.HousekeepingItem {
	return &v1.HousekeepingItem{Rule: rule, Path: what, Bytes: bytes, Action: "run", Reason: reason}
}

// ── ended runs' files ──

// hkRunFiles deletes the plans, reports, tasks, attachments and recordings of a closed run `housekeeping.run_files_days` after its
// newest event; the run, its messages and notes stay until the run itself is deleted. A folder under `runs/` of no run the host has
// goes when its newest file is that old.
func (d *Daemon) hkRunFiles(ctx context.Context, apply bool) []*v1.HousekeepingItem {
	r := d.store.Read(ctx)
	days, err := d.settingInt(r, "housekeeping.run_files_days")
	if err != nil || days <= 0 {
		return nil
	}
	cutoff := d.now().Add(-time.Duration(days) * 24 * time.Hour)
	runs, err := r.ListRuns(true)
	if err != nil {
		return nil
	}
	byID := map[string]*v1.Run{}
	for _, run := range runs {
		byID[run.Id] = run
	}
	root := filepath.Dir(d.paths.RunDir("x"))
	entries, _ := os.ReadDir(root)
	var items []*v1.HousekeepingItem
	for _, e := range entries {
		if ctx.Err() != nil {
			break
		}
		if !e.IsDir() || e.Name() != filepath.Base(e.Name()) {
			continue
		}
		dir := filepath.Join(root, e.Name())
		run := byID[e.Name()]
		switch {
		case run == nil:
			if newestChange(ctx, dir).After(cutoff) {
				continue
			}
			size := dirSize(ctx, dir)
			if apply {
				if err := removeAllWritable(dir); err != nil {
					items = append(items, keepItem("run_files", dir, size, firstLine(err.Error())))
					continue
				}
			}
			items = append(items, removeItem("run_files", dir, size))
		case run.Status == v1.RunStatus_RUN_STATUS_CLOSED && !run.Setup:
			last, err := r.RunLastEventAt(run.Id)
			if err != nil || last.IsZero() || last.After(cutoff) {
				continue
			}
			for _, sub := range []string{"plans", "reports", "tasks", "attachments", "recordings"} {
				p := filepath.Join(dir, sub)
				if !pathExists(p) {
					continue
				}
				size := dirSize(ctx, p)
				if apply {
					if err := removeAllWritable(p); err != nil {
						items = append(items, keepItem("run_files", p, size, firstLine(err.Error())))
						continue
					}
				}
				items = append(items, removeItem("run_files", p, size))
			}
		}
	}
	return items
}

// ── the database ──

// hkDatabase truncates the write-ahead log every day and rewrites the database every `housekeeping.vacuum_days`.
func (d *Daemon) hkDatabase(ctx context.Context, apply bool) []*v1.HousekeepingItem {
	days, err := d.settingInt(d.store.Read(ctx), "housekeeping.vacuum_days")
	if err != nil || days <= 0 {
		return nil
	}
	before := globSize(ctx, d.paths.DB()) + globSize(ctx, d.paths.DB()+"-*")
	if !apply {
		return []*v1.HousekeepingItem{runItem("database", d.paths.DB(), before, "truncate the write-ahead log (daily) and rewrite the database (every "+strconv.Itoa(days)+" days)")}
	}
	vacuum := d.hkDue(ctx, "vacuum", time.Duration(days)*24*time.Hour)
	if !vacuum && !d.hkDue(ctx, "checkpoint", 24*time.Hour) {
		return nil
	}
	if err := d.store.Maintain(ctx, vacuum); err != nil {
		return []*v1.HousekeepingItem{keepItem("database", d.paths.DB(), before, "maintenance failed: "+firstLine(err.Error()))}
	}
	sizeCache.Delete(d.paths.DB())
	after := dirSize(ctx, d.paths.DB()) + dirSize(ctx, d.paths.DB()+"-wal")
	return []*v1.HousekeepingItem{{Rule: "database", Path: d.paths.DB(), Bytes: max64(before-after, 0), Action: "run"}}
}

func max64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

// ── pnpm ──

// pnpmBinary is the pnpm the user has: on the PATH, else where pnpm's own installer puts it.
func pnpmBinary() string {
	if p, err := exec.LookPath("pnpm"); err == nil {
		return p
	}
	if home := hkHome(); home != "" {
		p := filepath.Join(home, ".local", "share", "pnpm", "pnpm")
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

// hkPnpm runs `pnpm store prune` every `housekeeping.pnpm_prune_days` (it removes the packages no project links to). It waits while a
// pnpm command runs, and does nothing on a host without pnpm.
func (d *Daemon) hkPnpm(ctx context.Context, apply bool) []*v1.HousekeepingItem {
	days, err := d.settingInt(d.store.Read(ctx), "housekeeping.pnpm_prune_days")
	bin := pnpmBinary()
	home := hkHome()
	if err != nil || days <= 0 || bin == "" || home == "" {
		return nil
	}
	store := filepath.Join(home, ".local", "share", "pnpm", "store")
	if !apply {
		return []*v1.HousekeepingItem{runItem("pnpm", store, cachedSize(ctx, store), "pnpm store prune, every "+strconv.Itoa(days)+" days")}
	}
	if procRunning("pnpm") || !d.hkDue(ctx, "pnpm", time.Duration(days)*24*time.Hour) {
		return nil
	}
	before := dirSize(ctx, store)
	cctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	if out, err := exec.CommandContext(cctx, bin, "store", "prune").CombinedOutput(); err != nil {
		return []*v1.HousekeepingItem{keepItem("pnpm", store, before, "pnpm store prune failed: "+firstLine(string(out)))}
	}
	sizeCache.Delete(store)
	return []*v1.HousekeepingItem{{Rule: "pnpm", Path: store, Bytes: max64(before-dirSize(ctx, store), 0), Action: "run"}}
}

// ── gradle ──

var (
	gradleVersionDir = regexp.MustCompile(`^\d+(\.\d+)+(-(rc|milestone)-\d+)?$`)
	gradleDistURL    = regexp.MustCompile(`gradle-(\d+(?:\.\d+)+(?:-(?:rc|milestone)-\d+)?)-(?:bin|all)\.zip`)
)

// gradlePinned is the Gradle versions the repos on the host pin in `gradle/wrapper/gradle-wrapper.properties`: those of the agents'
// repos and worktrees and of every folder of `~/projects`, to a depth of four, without looking into `node_modules`, `.git` or a build folder.
func (d *Daemon) gradlePinned(ctx context.Context, home string, agents []*v1.Agent) map[string]bool {
	roots := map[string]bool{}
	for _, a := range agents {
		if a.Repo != "" {
			roots[a.Repo] = true
		}
		if a.Worktree != "" && pathExists(a.Worktree) {
			roots[a.Worktree] = true
		}
	}
	if kids, err := os.ReadDir(filepath.Join(home, "projects")); err == nil {
		for _, k := range kids {
			roots[filepath.Join(home, "projects", k.Name())] = true
		}
	}
	pinned := map[string]bool{}
	for root := range roots {
		base := strings.Count(root, string(filepath.Separator))
		_ = filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
			if err != nil || ctx.Err() != nil {
				return filepath.SkipDir
			}
			if e.IsDir() {
				if n := e.Name(); n == "node_modules" || n == ".git" || n == "build" || n == ".gradle" || strings.Count(p, string(filepath.Separator))-base > 4 {
					return filepath.SkipDir
				}
				return nil
			}
			if e.Name() == "gradle-wrapper.properties" {
				if b, err := os.ReadFile(p); err == nil {
					if m := gradleDistURL.FindSubmatch(b); m != nil {
						pinned[string(m[1])] = true
					}
				}
			}
			return nil
		})
	}
	return pinned
}

// hkGradle runs weekly: in `~/.gradle`, the caches, daemon folder and wrapper distribution of a Gradle version no repo pins, once idle
// `housekeeping.gradle_cache_days`; and in the versions still used, the transform results and build-cache entries not used for that
// long. `modules-2` (the downloaded dependencies) is Gradle's own to clean. It waits while a Gradle command runs.
func (d *Daemon) hkGradle(ctx context.Context, apply bool) []*v1.HousekeepingItem {
	r := d.store.Read(ctx)
	days, err := d.settingInt(r, "housekeeping.gradle_cache_days")
	home := hkHome()
	if err != nil || days <= 0 || home == "" {
		return nil
	}
	gradle := filepath.Join(home, ".gradle")
	if !pathExists(gradle) {
		return nil
	}
	if apply && (procRunning("GradleWrapperMain", "gradlew", "gradle") || !d.hkDue(ctx, "gradle", 7*24*time.Hour)) {
		return nil
	}
	agents, err := r.AllAgents()
	if err != nil {
		return nil
	}
	pinned := d.gradlePinned(ctx, home, agents)
	cutoff := d.now().Add(-time.Duration(days) * 24 * time.Hour)
	var items []*v1.HousekeepingItem
	rm := func(p string, size int64) {
		if apply {
			if err := removeAllWritable(p); err != nil {
				items = append(items, keepItem("gradle", p, size, firstLine(err.Error())))
				return
			}
		}
		items = append(items, removeItem("gradle", p, size))
	}
	idle := func(p string) bool {
		fi, err := os.Lstat(p)
		return err == nil && lastUsed(fi).Before(cutoff) && newestChange(ctx, p).Before(cutoff)
	}
	caches := filepath.Join(gradle, "caches")
	entries, _ := os.ReadDir(caches)
	for _, e := range entries {
		if ctx.Err() != nil {
			return items
		}
		p := filepath.Join(caches, e.Name())
		switch {
		case e.IsDir() && gradleVersionDir.MatchString(e.Name()) && !pinned[e.Name()]:
			if idle(p) {
				rm(p, dirSize(ctx, p))
				if dp := filepath.Join(gradle, "daemon", e.Name()); pathExists(dp) {
					rm(dp, dirSize(ctx, dp))
				}
			}
		case e.IsDir() && gradleVersionDir.MatchString(e.Name()):
			items = append(items, d.trimOldChildren("gradle", filepath.Join(p, "transforms"), cutoff, apply)...)
		case e.IsDir() && (strings.HasPrefix(e.Name(), "build-cache-") || strings.HasPrefix(e.Name(), "transforms-")):
			items = append(items, d.trimOldChildren("gradle", p, cutoff, apply)...)
		}
	}
	dists, _ := os.ReadDir(filepath.Join(gradle, "wrapper", "dists"))
	for _, e := range dists {
		m := gradleDistName.FindStringSubmatch(e.Name())
		if m == nil || pinned[m[1]] {
			continue
		}
		if p := filepath.Join(gradle, "wrapper", "dists", e.Name()); idle(p) {
			rm(p, dirSize(ctx, p))
		}
	}
	return items
}

var gradleDistName = regexp.MustCompile(`^gradle-(\d+(?:\.\d+)+(?:-(?:rc|milestone)-\d+)?)-(?:bin|all)$`)

// trimOldChildren removes the entries directly in a folder that were not used since the cutoff (a cache's entries are folders or files
// named by a hash; the folder itself stays).
func (d *Daemon) trimOldChildren(rule, dir string, cutoff time.Time, apply bool) []*v1.HousekeepingItem {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var items []*v1.HousekeepingItem
	for _, e := range entries {
		fi, err := e.Info()
		if err != nil || !lastUsed(fi).Before(cutoff) {
			continue
		}
		p := filepath.Join(dir, e.Name())
		size := fi.Size()
		if fi.IsDir() {
			size = dirSize(context.Background(), p)
		}
		if apply {
			if err := removeAllWritable(p); err != nil {
				items = append(items, keepItem(rule, p, size, firstLine(err.Error())))
				continue
			}
		}
		items = append(items, removeItem(rule, p, size))
	}
	return items
}

// ── the user journal ──

// hkJournal runs `journalctl --user --vacuum-time` weekly: the user journal holds the daemon's own log.
func (d *Daemon) hkJournal(ctx context.Context, apply bool) []*v1.HousekeepingItem {
	days, err := d.settingInt(d.store.Read(ctx), "housekeeping.journal_days")
	if err != nil || days <= 0 || hkHome() == "" {
		return nil
	}
	bin, err := exec.LookPath("journalctl")
	if err != nil {
		return nil
	}
	if !apply {
		return []*v1.HousekeepingItem{runItem("journal", "journalctl --user", 0, "drop the user journal older than "+strconv.Itoa(days)+" days, weekly")}
	}
	if !d.hkDue(ctx, "journal", 7*24*time.Hour) {
		return nil
	}
	cctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if out, err := exec.CommandContext(cctx, bin, "--user", fmt.Sprintf("--vacuum-time=%dd", days)).CombinedOutput(); err != nil {
		return []*v1.HousekeepingItem{keepItem("journal", "journalctl --user", 0, firstLine(string(out)))}
	}
	return []*v1.HousekeepingItem{runItem("journal", "journalctl --user", 0, "")}
}

// ── peer clones ──

// hkPeerClones removes a clone the daemon made once no asker has used it for `housekeeping.peer_clone_ttl_days`, with its worktree.
// The peer stays registered, with the URL it came from, and the next ask clones it again without file contents. Not the user's own
// checkout, a folder added by path, a peer with an asker running, or one whose worktree has changes.
func (d *Daemon) hkPeerClones(ctx context.Context, apply bool) []*v1.HousekeepingItem {
	r := d.store.Read(ctx)
	days, err := d.settingInt(r, "housekeeping.peer_clone_ttl_days")
	if err != nil || days <= 0 {
		return nil
	}
	peers, err := r.ListPeers("")
	if err != nil {
		return nil
	}
	agents, err := r.AllAgents()
	if err != nil {
		return nil
	}
	cutoff := d.now().Add(-time.Duration(days) * 24 * time.Hour)
	dir := d.peersDir(r)
	var items []*v1.HousekeepingItem
	for _, p := range peers {
		if ctx.Err() != nil {
			break
		}
		if p.InClone || !pathExists(p.Repo) || peerUnusedSince(p).After(cutoff) {
			continue
		}
		size := dirSize(ctx, p.Repo) + dirSize(ctx, p.Worktree)
		why := d.peerRemakeable(ctx, dir, p)
		for _, a := range agents {
			if why == "" && peerOwns(a, p) && hasProcess(a) {
				why = "an asker is running (" + a.Name + ")"
				break
			}
		}
		if why == "" && p.RunningAgent != "" {
			why = "an ask is running"
		}
		if why == "" && pathExists(p.Worktree) {
			if st, err := gitRO(ctx, p.Worktree, "status", "--porcelain"); err != nil || st != "" {
				why = "its checkout has changes or can't be read"
			}
		}
		if why != "" {
			items = append(items, keepItem("peer_clones", p.Repo, size, why))
			continue
		}
		if apply {
			if why := d.removePeerClone(ctx, p); why != "" {
				items = append(items, keepItem("peer_clones", p.Repo, size, why))
				continue
			}
		}
		items = append(items, removeItem("peer_clones", p.Repo, size))
	}
	return items
}

// removePeerClone removes a peer's clone and worktree under its lock and records where it came from. It returns why it stayed.
func (d *Daemon) removePeerClone(ctx context.Context, p *v1.Peer) string {
	mu := d.agentLock("peer:" + p.Name)
	mu.Lock()
	defer mu.Unlock()
	cur, err := d.store.Read(ctx).GetPeer(p.Name)
	if err != nil {
		return "the peer can't be read"
	}
	p = cur
	if agents, err := d.store.Read(ctx).AllAgents(); err == nil {
		for _, a := range agents {
			if peerOwns(a, p) && hasProcess(a) {
				return "an asker started meanwhile"
			}
		}
	}
	if why := d.peerRemakeable(ctx, d.peersDir(d.store.Read(ctx)), p); why != "" {
		return why
	}
	remote := p.GetUpstream().GetRemote()
	if remote == "" {
		remote = "origin"
	}
	url, err := gitRO(ctx, p.Repo, "remote", "get-url", remote)
	if err != nil || url == "" {
		return "where it was cloned from can't be read, so it could not be cloned again"
	}
	if p.CloneUrl != url || !p.Cloned {
		// Recorded before anything is removed: the next ask makes the clone again from the URL just checked, as the daemon's own.
		p.CloneUrl, p.Cloned = url, true
		if err := d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error { return tx.PutPeer(p) }); err != nil {
			return "recording its source failed"
		}
	}
	if pathExists(p.Worktree) {
		if st, err := gitRO(ctx, p.Worktree, "status", "--porcelain"); err != nil || st != "" {
			return "its checkout has changes or can't be read"
		}
		if _, err := git(ctx, p.Repo, "worktree", "remove", p.Worktree); err != nil {
			return "git would not remove its worktree: " + firstLine(err.Error())
		}
	}
	// Moved aside in one step, so a removal that fails half way leaves no broken clone where the next ask looks for one.
	trash := p.Repo + ".rm-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	if err := os.Rename(p.Repo, trash); err != nil {
		return firstLine(err.Error())
	}
	if err := removeAllWritable(trash); err != nil {
		return "removed from its place, but the leftover " + trash + " would not go: " + firstLine(err.Error())
	}
	return ""
}

// ensurePeerClone makes a peer's clone again without file contents when it was removed (`hkPeerClones`). It reports whether it cloned.
// Callers do not all hold the peer's lock (an open of an asker holds only the worktree's), so the clone goes into a folder of its own
// and is renamed into place; a call that finds the clone there by then (another one won) removes only its own folder.
func (d *Daemon) ensurePeerClone(ctx context.Context, p *v1.Peer) (bool, error) {
	if !p.Cloned || p.InClone || p.CloneUrl == "" || pathExists(p.Repo) {
		return false, nil
	}
	if err := os.MkdirAll(filepath.Dir(p.Repo), 0o755); err != nil {
		return false, err
	}
	tmp := p.Repo + ".new-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	cctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(cctx, "git", "clone", "--quiet", "--filter=blob:none", "--no-checkout", "--", p.CloneUrl, tmp)
	cmd.Env = peerCloneEnv()
	if out, err := cmd.CombinedOutput(); err != nil {
		_ = os.RemoveAll(tmp)
		// The error reaches an ask's member line (ListAsks): the URL's credentials stay out of it, git's output too.
		safe := redactedSource(p.CloneUrl)
		text := strings.ReplaceAll(strings.TrimSpace(string(out)), p.CloneUrl, safe)
		return false, fmt.Errorf("cloning %s again: %v: %s", safe, err, text)
	}
	if pathExists(p.Repo) {
		_ = os.RemoveAll(tmp) // another call made it first
		return false, nil
	}
	if err := os.Rename(tmp, p.Repo); err != nil {
		_ = os.RemoveAll(tmp)
		if pathExists(p.Repo) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}
