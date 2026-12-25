package daemon

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/hkclean"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// The folders the daemon's own tests, checks and builds leave under the temp dirs when they are killed before their cleanup
// ran (a `go test` that was killed, an old check script). Each can hold tens of MB (the built fakes, 54 MB
// each), and /tmp is memory on some hosts. Once old, the daemon removes them (`housekeeping.tmp_sweep_hours`), and the
// transient folders a tool recreates (go-build, .pnpm-store, Claude Code's) sooner (`housekeeping.tmp_sweep_short_hours`),
// when no process of the user has anything open in one; a Claude Code session folder is kept while a running CLI's
// transcript names it. Each agent's own temp dir lives under the state dir instead (its short one: shorttemp.go), and goes when
// that agent's process does.
//
// What is removed is told by the name those tools give it, never by being old and in /tmp: a folder is only taken when it
// is a real directory (not a symlink) owned by the user the daemon runs as, its name is exactly a tool's prefix and random
// suffix (below; a bare prefix such as `ck.` is not enough) or it holds the `.shortdir` marker `shortdir.Make` writes, and
// nothing in its tree was touched within the age.
var tmpSweepNames = regexp.MustCompile(`^(` + strings.Join([]string{
	`Test[A-Za-z0-9_]*[0-9]{5,}`,                // t.TempDir of a Go test
	`go-build[0-9]+`,                            // the go tool's build folder
	`meshd-(e2e-)?bins-[0-9]+`,                  // the built fakes of the Go suites' TestMain
	`ck\.[A-Za-z0-9]{6}`,                        // an old check script's scratch folder
	`mesh-check-(daemon|short)\.[A-Za-z0-9]{6}`, // daemon/scripts/check.sh scratch dirs
	`amui\.[A-Za-z0-9]{6}`,                      // app/scripts/ui.sh throwaway daemon dirs
	`(oc-guard|mesh-audit)\.[A-Za-z0-9]{6}`,     // the live-check scripts and the server audit's collection folder
	`capture(-agy)?-[A-Za-z0-9]{6}`,             // the hook-capture scripts
}, "|") + `)$`)

// kotlinDaemonLog matches Kotlin compiler daemon log files Gradle writes directly into /tmp ignoring TMPDIR.
var kotlinDaemonLog = regexp.MustCompile(`^kotlin-daemon\.[0-9]{4}-[0-9]{2}-[0-9]{2}\..+\.log(\.lck)?$`)

// shortdirMarker is the file every folder `shortdir.Make` creates holds (internal/testutil/shortdir).
const shortdirMarker = ".shortdir"

// tmpTransientNames are the temp folders a running tool recreates and can leave behind when it is killed: Go's build
// folder and a pnpm store made under the temp dir. They are taken sooner than the folders above
// (`housekeeping.tmp_sweep_short_hours`), and only when no process of the user has an open file, its working directory
// or its executable in one (and no pnpm runs, for the store).
var tmpTransientNames = regexp.MustCompile(`^(go-build[0-9]+|\.pnpm-store)$`)

// tmpSweepName reports whether a folder's name is one of the daemon's own tools'.
func tmpSweepName(name string) bool { return tmpSweepNames.MatchString(name) }

// The names Claude Code gives its scratch folders under the temp dir: one folder for the user, then a session folder for
// each conversation under `s`, and one per working directory (its path with each `/` replaced by `-`). They grow with
// every session and are not removed when a session ends.
func claudeTempName(uid int) string { return "claude-" + strconv.Itoa(uid) }

// livePaths is a snapshot of what the user's processes have open and running, read once for a pass: a temp folder with
// an open file, its working directory or its executable in it, or a conversation of a running Claude Code session that
// names it, is in use and is never removed.
type livePaths struct {
	known bool
	paths []string // open and mapped files, working directories and executables
	cwds  []string
	cmds  []string   // command lines, NUL separated
	procs []liveProc // a command line and the paths its own process has open
}

// liveProc is one process of the user's: its NUL-separated command line, when it started, and the paths it has open
// (its working directory, executable and open files).
type liveProc struct {
	cmd   string
	start time.Time
	paths []string
}

// inUse reports whether dir or something under it is open or a working directory. The bool says whether that could be
// told at all; a sweep never removes a folder by age when it could not.
func (l livePaths) inUse(dir string) (bool, bool) {
	if !l.known {
		return false, false
	}
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved // the kernel's paths are canonical; a symlinked temp base must still match
	} else {
		dir = filepath.Clean(dir)
	}
	prefix := dir + string(os.PathSeparator)
	for _, p := range l.paths {
		if p == dir || strings.HasPrefix(p, prefix) {
			return true, true
		}
	}
	return false, true
}

// runsFrom reports whether a process's command line names something in dir. A Python environment's interpreter is a link to
// one elsewhere, so a program that runs from it may have nothing in it open.
func (l livePaths) runsFrom(dir string) bool {
	return slices.ContainsFunc(l.cmds, func(cmd string) bool { return strings.Contains(cmd, dir+string(os.PathSeparator)) })
}

// conversationID is how a Claude Code conversation is named: a per-directory scratch folder's child, and its transcript.
var conversationID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// claudeScratchpads returns the session scratch folders (`s/<id>`) a running Claude Code is using, and whether that
// could be told. A CLI can switch conversations inside one process (`/clear`, `/resume`), so it is not enough to read
// the one its command line names: every transcript in the project folder the CLI works in that changed since the
// process started belongs to a conversation it runs, and each transcript names its scratchpad folder. So a folder is
// in use when one of those transcripts names it. A CLI whose project folder or transcript cannot be followed makes
// the answer unknown, and the caller then takes nothing: its session folder may not be removed. A transcript that
// names no folder (one that was never written) adds none.
func (l livePaths) claudeScratchpads(uid int) (map[string]bool, bool) {
	if !l.known {
		return nil, false
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, false
	}
	found := map[string]bool{}
	counts := map[string]int{} // transcript path -> the folders it named
	for _, proc := range l.procs {
		prog, rest, _ := strings.Cut(proc.cmd, "\x00")
		switch filepath.Base(prog) {
		case "claude", "claude.exe":
		default:
			continue
		}
		projects := map[string]bool{} // project folder names
		convs := map[string]bool{}    // conversations named on the command line or by the task link
		toks := strings.Split(rest, "\x00")
		for i, tok := range toks {
			switch {
			case tok == "--resume" || tok == "--session-id":
				if i+1 < len(toks) && conversationID.MatchString(toks[i+1]) {
					convs[toks[i+1]] = true
				}
			case strings.HasPrefix(tok, "--resume="):
				if v := strings.TrimPrefix(tok, "--resume="); conversationID.MatchString(v) {
					convs[v] = true
				}
			case strings.HasPrefix(tok, "--session-id="):
				if v := strings.TrimPrefix(tok, "--session-id="); conversationID.MatchString(v) {
					convs[v] = true
				}
			}
		}
		marker := string(os.PathSeparator) + claudeTempName(uid) + string(os.PathSeparator)
		for _, p := range proc.paths {
			i := strings.Index(p, marker)
			if i < 0 {
				continue
			}
			parts := strings.Split(p[i+len(marker):], string(os.PathSeparator))
			if len(parts) >= 3 && conversationID.MatchString(parts[1]) && (parts[2] == "tasks" || parts[2] == "started") {
				projects[parts[0]] = true
				convs[parts[1]] = true
			}
		}
		// A conversation's own transcript names the project folder it belongs to, even when no task link is open.
		for conv := range convs {
			paths, err := filepath.Glob(filepath.Join(home, ".claude", "projects", "*", conv+".jsonl"))
			if err != nil {
				return nil, false
			}
			for _, path := range paths {
				projects[filepath.Base(filepath.Dir(path))] = true
			}
		}
		if len(projects) == 0 {
			return nil, false // a running CLI whose project folder cannot be named: risk none of them
		}
		located := false
		for enc := range projects {
			entries, err := os.ReadDir(filepath.Join(home, ".claude", "projects", enc))
			if err != nil {
				if os.IsNotExist(err) {
					continue
				}
				return nil, false
			}
			for _, e := range entries {
				name := e.Name()
				if !strings.HasSuffix(name, ".jsonl") || !conversationID.MatchString(strings.TrimSuffix(name, ".jsonl")) {
					continue
				}
				info, err := e.Info()
				if err != nil {
					return nil, false
				}
				if info.ModTime().Before(proc.start.Add(-time.Minute)) {
					continue // from before this CLI started: not a conversation it runs
				}
				located = true
				path := filepath.Join(home, ".claude", "projects", enc, name)
				if _, ok := counts[path]; !ok {
					n, ok := scanClaudeScratchpads(path, uid, found)
					if !ok {
						return nil, false
					}
					counts[path] = n
				}
			}
		}
		for conv := range convs {
			paths, err := filepath.Glob(filepath.Join(home, ".claude", "projects", "*", conv+".jsonl"))
			if err != nil {
				return nil, false
			}
			if len(paths) > 0 {
				located = true
			}
			for _, path := range paths {
				if _, ok := counts[path]; !ok {
					n, ok := scanClaudeScratchpads(path, uid, found)
					if !ok {
						return nil, false
					}
					counts[path] = n
				}
			}
		}
		if !located {
			return nil, false // no transcript of this CLI: cannot tell what it runs, take none
		}
	}
	return found, true
}

// scanClaudeScratchpads reads one transcript (up to 4 MB, where the scratchpad attachment sits), adds every
// `claude-<uid>/s/<id>` folder it names to found, and returns how many it named and whether the file could be read.
func scanClaudeScratchpads(path string, uid int, found map[string]bool) (int, bool) {
	f, err := os.Open(path)
	if err != nil {
		return 0, false
	}
	buf, err := io.ReadAll(io.LimitReader(f, 4<<20))
	f.Close()
	if err != nil {
		return 0, false
	}
	named := 0
	s := string(buf)
	marker := claudeTempName(uid) + "/s/"
	for off := 0; ; {
		i := strings.Index(s[off:], marker)
		if i < 0 {
			break
		}
		j := off + i + len(marker)
		k := j
		for k < len(s) && s[k] >= '0' && s[k] <= '9' {
			k++
		}
		if k > j && (k == len(s) || s[k] == '/' || s[k] == '"') {
			found[s[j:k]] = true
			named++
		}
		off = k
	}
	return named, true
}

// scratchLive reports whether a Claude Code per-directory scratch folder belongs to a running process's working
// directory. Claude Code names the folder after the working directory with each `/` replaced by `-`.
func (l livePaths) scratchLive(name string) bool {
	if !l.known {
		return true
	}
	for _, cwd := range l.cwds {
		if strings.ReplaceAll(cwd, "/", "-") == name {
			return true
		}
	}
	return false
}

// toolRunning reports whether a process is running whose program, or a script it runs, is named tool (`pnpm`, or
// `node …/pnpm.cjs`).
func (l livePaths) toolRunning(tool string) bool {
	if !l.known {
		return false
	}
	for _, cmd := range l.cmds {
		for _, arg := range strings.Split(cmd, "\x00") {
			base := filepath.Base(arg)
			if base == tool || strings.HasPrefix(base, tool+".") {
				return true
			}
		}
	}
	return false
}

// tmpSweepPass removes the leftover temp folders older than `housekeeping.tmp_sweep_hours` from $TMPDIR, /tmp and /var/tmp,
// the transient ones older than `housekeeping.tmp_sweep_short_hours`, and the temp dirs of agents that are gone or stopped.
func (d *Daemon) tmpSweepPass(ctx context.Context, trigger string) {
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
	live := snapshotLivePaths()
	var freedBytes int64
	if hours > 0 && bases != nil {
		if n := d.sweepDeletedTempTerms(ctx, bases); n > 0 {
			d.log.Info("ended orphaned terminal hosts from deleted temp folders", "count", n)
		}
		if n, b := sweepTmp(ctx, bases, now.Add(-time.Duration(hours)*time.Hour), os.Getuid(), live); n > 0 {
			freedBytes += b
			d.log.Info("removed leftover temp folders", "count", n, "older_than_hours", hours)
		}
		logCutoff := now.Add(-time.Duration(hours) * time.Hour)
		if short > 0 && d.diskPressured(r) {
			logCutoff = now.Add(-time.Duration(short) * time.Hour)
		}
		if n, b := sweepKotlinLogs(ctx, bases, logCutoff, os.Getuid(), live); n > 0 {
			freedBytes += b
			d.log.Info("removed stale kotlin daemon logs", "count", n)
		}
	}
	if short > 0 && bases != nil && live.known {
		if n, b := sweepTransient(ctx, bases, now.Add(-time.Duration(short)*time.Hour), os.Getuid(), live); n > 0 {
			freedBytes += b
			d.log.Info("removed stale transient temp folders", "count", n, "older_than_hours", short)
		}
	}
	// A fresh snapshot: the transient sweep above can take seconds, and an agent's folder must be judged as it is now.
	if n, b := d.sweepAgentTemps(ctx, now, time.Duration(short)*time.Hour, snapshotLivePaths()); n > 0 {
		freedBytes += b
		d.log.Info("removed agents' temp folders", "count", n)
	}
	if hours > 0 {
		cutoff := now.Add(-time.Duration(hours) * time.Hour)
		shortCutoff := cutoff
		if short > 0 {
			shortCutoff = now.Add(-time.Duration(short) * time.Hour)
		}
		freedBytes += d.sweepShortTemps(ctx, cutoff, shortCutoff)
		d.sweepStateFiles(cutoff)
	}
	if freedBytes > 0 && hkHome() != "" {
		_ = hkclean.Append(d.paths.HousekeepingLog(), now, hkclean.Record{
			At: now, Host: "local", Rule: "tmp", Path: os.TempDir(), Bytes: freedBytes, Trigger: trigger,
		})
	}
}

// sweepAgentTemps removes the temp dirs of agents that have no process any more, and of agents whose row is gone once
// they are `short` old. A live agent's dir stays.
func (d *Daemon) sweepAgentTemps(ctx context.Context, now time.Time, short time.Duration, live livePaths) (int, int64) {
	entries, err := os.ReadDir(d.paths.AgentTemps())
	if err != nil {
		return 0, 0
	}
	cutoff := now.Add(-short)
	removed := 0
	var freed int64
	for _, e := range entries {
		if ctx.Err() != nil {
			return removed, freed
		}
		if !e.IsDir() {
			continue
		}
		id := e.Name()
		dir := filepath.Join(d.paths.AgentTemps(), id)
		// Under the agent's lock, re-read as it is now: a resume queued or launched meanwhile is seen, and the launch
		// of one (which holds the same lock and makes the dir again) cannot come between this check and the removal.
		mu := d.agentLock(id)
		mu.Lock()
		known, idle := d.agentTempIdle(ctx, id)
		if !idle {
			mu.Unlock()
			continue
		}
		if !known && (short <= 0 || !oursAndOld(dir, cutoff, os.Getuid())) {
			mu.Unlock()
			continue
		}
		if inUse, _ := live.inUse(dir); inUse {
			mu.Unlock()
			continue
		}
		sz := dirSize(ctx, dir)
		if removeAllWritable(dir) == nil {
			removed++
			freed += sz
		}
		mu.Unlock()
	}
	return removed, freed
}

// removeAgentTemp removes an agent's temp dir once the store says it has no process (and no stop or resume still in
// flight), under the agent's lock so a resume cannot land between the check and the removal.
func (d *Daemon) removeAgentTemp(ctx context.Context, id string) {
	if id == "" {
		return
	}
	mu := d.agentLock(id)
	mu.Lock()
	defer mu.Unlock()
	d.removeAgentTempLocked(ctx, id)
}

// removeAgentTempLocked is removeAgentTemp for a caller that already holds the agent's lock.
func (d *Daemon) removeAgentTempLocked(ctx context.Context, id string) {
	if id == "" {
		return
	}
	if _, idle := d.agentTempIdle(ctx, id); !idle {
		return
	}
	d.removeShortTemp(ctx, id)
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

// agentTempIdle says whether nobody uses an agent's temp folders: it has no process and no stop or resume in flight, or this
// daemon does not know it. The caller holds the agent's lock.
func (d *Daemon) agentTempIdle(ctx context.Context, id string) (known, idle bool) {
	a, err := d.store.Read(ctx).GetAgent(id)
	if err != nil {
		return false, errors.Is(err, store.ErrNotFound)
	}
	return true, !isAdopted(a) && a.PendingReopen == nil && !(a.State == v1.AgentState_AGENT_STATE_RETIRED && a.TerminalId != "") && !hasProcess(a)
}

// sweepTmp removes the matching folders of the user uid under each base that were not touched since cutoff and that no process
// has open (where that can be told), and says how many and how many bytes went.
func sweepTmp(ctx context.Context, bases []string, cutoff time.Time, uid int, live livePaths) (int, int64) {
	removed := 0
	var freed int64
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
				return removed, freed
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
			if inUse, _ := live.inUse(dir); inUse {
				continue
			}
			sz := dirSize(ctx, dir)
			if err := removeAllWritable(dir); err == nil {
				removed++
				freed += sz
			}
		}
	}
	return removed, freed
}

// sweepKotlinLogs removes old Kotlin compiler daemon logs Gradle wrote directly to /tmp (ignoring TMPDIR), owned by uid and not open.
func sweepKotlinLogs(ctx context.Context, bases []string, cutoff time.Time, uid int, live livePaths) (int, int64) {
	removed := 0
	var freed int64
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
				return removed, freed
			}
			if !e.Type().IsRegular() || !kotlinDaemonLog.MatchString(e.Name()) {
				continue
			}
			p := filepath.Join(base, e.Name())
			fi, err := os.Lstat(p)
			if err != nil || !fi.Mode().IsRegular() || !ownedBy(fi, uid) || fi.ModTime().After(cutoff) {
				continue
			}
			if inUse, _ := live.inUse(p); inUse {
				continue
			}
			if os.Remove(p) == nil {
				removed++
				freed += fi.Size()
			}
		}
	}
	return removed, freed
}

// sweepTransient removes the transient tool folders and Claude Code's scratch folders under each base that were not
// touched since cutoff, when no process has an open file or its working directory in them. It runs only where that can
// be told (Linux); elsewhere a folder may still be in use, so it is left.
func sweepTransient(ctx context.Context, bases []string, cutoff time.Time, uid int, live livePaths) (int, int64) {
	if !live.known {
		return 0, 0
	}
	removed := 0
	var freed int64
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
				return removed, freed
			}
			dir := filepath.Join(base, e.Name())
			switch {
			case tmpTransientNames.MatchString(e.Name()):
				// A pnpm install holds no file in its store between operations and a cache hit writes no mtime: while
				// one runs, its store is left alone.
				if e.Name() == ".pnpm-store" && live.toolRunning("pnpm") {
					continue
				}
				if e.IsDir() && oursAndOld(dir, cutoff, uid) {
					if inUse, _ := live.inUse(dir); !inUse {
						sz := dirSize(ctx, dir)
						if removeAllWritable(dir) == nil {
							removed++
							freed += sz
						}
					}
				}
			case uid >= 0 && e.Name() == claudeTempName(uid):
				if e.IsDir() {
					n, b := sweepClaudeTmp(ctx, dir, cutoff, uid, live)
					removed += n
					freed += b
				}
			}
		}
	}
	return removed, freed
}

// sweepClaudeTmp removes Claude Code's stale session folders (`s/<id>`) and scratch folders (named after the working
// directory, a leading `-`) inside its per-user temp folder, keeping the folder itself and any a live CLI is using. A
// session folder is kept while the CLI's transcript names it (see claudeScratchpads); a scratch folder is kept while a
// process has the session's task link or its working directory in it.
func sweepClaudeTmp(ctx context.Context, dir string, cutoff time.Time, uid int, live livePaths) (int, int64) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, 0
	}
	removed := 0
	var freed int64
	for _, e := range entries {
		if ctx.Err() != nil {
			return removed, freed
		}
		if !e.IsDir() {
			continue
		}
		p := filepath.Join(dir, e.Name())
		if e.Name() == "s" {
			liveSessions, known := live.claudeScratchpads(uid)
			if !known {
				continue // a running CLI could not be followed: none of them is risked
			}
			sessions, err := os.ReadDir(p)
			if err != nil {
				continue
			}
			for _, s := range sessions {
				if ctx.Err() != nil {
					return removed, freed
				}
				if s.IsDir() && !liveSessions[s.Name()] {
					if ok, sz := sweepTmpDir(ctx, filepath.Join(p, s.Name()), cutoff, uid, live); ok {
						removed++
						freed += sz
					}
				}
			}
			continue
		}
		if strings.HasPrefix(e.Name(), "-") && !live.scratchLive(e.Name()) {
			if ok, sz := sweepTmpDir(ctx, p, cutoff, uid, live); ok {
				removed++
				freed += sz
			}
		}
	}
	return removed, freed
}

// sweepTmpDir removes one old folder nothing uses, and says whether it went and its size.
func sweepTmpDir(ctx context.Context, dir string, cutoff time.Time, uid int, live livePaths) (bool, int64) {
	if !oursAndOld(dir, cutoff, uid) {
		return false, 0
	}
	if inUse, _ := live.inUse(dir); inUse {
		return false, 0
	}
	sz := dirSize(ctx, dir)
	if removeAllWritable(dir) == nil {
		return true, sz
	}
	return false, 0
}

// oursAndOld reports whether dir is owned by uid and nothing in its tree changed since cutoff. It walks descendants,
// because tools write deep inside their folders (a pnpm store, Claude Code's task output) without touching the folder
// above, and stops at the first fresh entry. A tree it cannot read is left alone.
func oursAndOld(dir string, cutoff time.Time, uid int) bool {
	st, err := os.Lstat(dir)
	if err != nil || !st.IsDir() || st.ModTime().After(cutoff) {
		return false
	}
	if !ownedBy(st, uid) {
		return false
	}
	fresh := false
	err = filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == dir {
			return nil
		}
		if info, ierr := e.Info(); ierr != nil {
			return ierr
		} else if info.ModTime().After(cutoff) {
			fresh = true
			return fs.SkipAll
		}
		return nil // a symlink is never followed, and never makes the tree fresh
	})
	return err == nil && !fresh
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
