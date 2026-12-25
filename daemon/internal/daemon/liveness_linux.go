//go:build linux

package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// userHZ is what /proc/<pid>/stat counts its start time in, 100 on Linux whatever the kernel's own HZ.
const userHZ = 100

// snapshotLivePaths reads the command line, start time, working directory, executable, open and mapped files of every process
// of the daemon's user from /proc.
func snapshotLivePaths() livePaths {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return livePaths{}
	}
	uid := os.Getuid()
	now := time.Now()
	uptime := 0.0
	if b, err := os.ReadFile("/proc/uptime"); err == nil {
		if f := strings.Fields(string(b)); len(f) > 0 {
			uptime, _ = strconv.ParseFloat(f[0], 64)
		}
	}
	var paths, cwds, cmds []string
	var procs []liveProc
	for _, e := range entries {
		if _, err := strconv.Atoi(e.Name()); err != nil {
			continue
		}
		base := filepath.Join("/proc", e.Name())
		st, err := os.Stat(base)
		if err != nil {
			continue
		}
		if sys, ok := st.Sys().(*syscall.Stat_t); !ok || int(sys.Uid) != uid {
			continue
		}
		var pp []string
		cmd := ""
		if b, err := os.ReadFile(filepath.Join(base, "cmdline")); err == nil && len(b) > 0 {
			cmd = string(b)
			cmds = append(cmds, cmd)
		}
		if p, err := os.Readlink(filepath.Join(base, "cwd")); err == nil && filepath.IsAbs(p) {
			p = filepath.Clean(p)
			cwds = append(cwds, p)
			pp = append(pp, p)
		}
		// A binary running out of a folder (a `go run` or `go test` executable under go-build) keeps that folder in use.
		if p, err := os.Readlink(filepath.Join(base, "exe")); err == nil && filepath.IsAbs(p) {
			pp = append(pp, filepath.Clean(p))
		}
		if fds, err := os.ReadDir(filepath.Join(base, "fd")); err == nil {
			for _, fd := range fds {
				if p, err := os.Readlink(filepath.Join(base, "fd", fd.Name())); err == nil && filepath.IsAbs(p) {
					pp = append(pp, filepath.Clean(p))
				}
			}
		}
		// A loaded library is mapped, and its file closed.
		if b, err := os.ReadFile(filepath.Join(base, "maps")); err == nil {
			last := ""
			for line := range strings.Lines(string(b)) {
				if i := strings.IndexByte(line, '/'); i >= 0 && line[i:] != last {
					last = line[i:]
					pp = append(pp, strings.TrimSuffix(strings.TrimSpace(last), " (deleted)"))
				}
			}
		}
		paths = append(paths, pp...)
		if cmd != "" {
			start := now
			if st, err := os.ReadFile(filepath.Join(base, "stat")); err == nil {
				if i := strings.LastIndexByte(string(st), ')'); i >= 0 {
					if f := strings.Fields(string(st)[i+1:]); len(f) > 19 {
						if ticks, err := strconv.ParseUint(f[19], 10, 64); err == nil && uptime > 0 {
							start = now.Add(-time.Duration((uptime - float64(ticks)/userHZ) * float64(time.Second)))
						}
					}
				}
			}
			procs = append(procs, liveProc{cmd: cmd, start: start, paths: pp})
		}
	}
	return livePaths{known: true, paths: paths, cwds: cwds, cmds: cmds, procs: procs}
}

// procStatPPIDStart parses ppid and start_ticks from /proc/<pid>/stat. Returns ok=false if unreadable or malformed.
func procStatPPIDStart(procDir string) (ppid int, startTicks uint64, ok bool) {
	st, err := os.ReadFile(filepath.Join(procDir, "stat"))
	if err != nil {
		return 0, 0, false
	}
	i := strings.LastIndexByte(string(st), ')')
	if i < 0 {
		return 0, 0, false
	}
	f := strings.Fields(string(st)[i+1:])
	if len(f) <= 19 {
		return 0, 0, false
	}
	p, err1 := strconv.Atoi(f[1])
	ticks, err2 := strconv.ParseUint(f[19], 10, 64)
	if err1 != nil || err2 != nil {
		return 0, 0, false
	}
	return p, ticks, true
}

// sweepDeletedTempTerms ends orphaned `mesh-term` processes owned by the daemon's user whose binary was deleted inside
// one of the swept temp bases, whose bin folder is confirmed gone, and whose parent daemon (`meshd`) is no longer alive.
// If any of those checks cannot be read, the process is left alone. Never touches binaries outside `bases` (such as the
// installed daemon under ~/.local/lib/agent-mesh).
func (d *Daemon) sweepDeletedTempTerms(ctx context.Context, bases []string) int {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return 0
	}
	var cleanBases []string
	seenBase := map[string]bool{}
	addBase := func(b string) {
		b = filepath.Clean(b)
		if b != "" && b != "." && b != "/" && !seenBase[b] {
			seenBase[b] = true
			cleanBases = append(cleanBases, b)
		}
	}
	for _, b := range bases {
		addBase(b)
		if resolved, err := filepath.EvalSymlinks(b); err == nil {
			addBase(resolved)
		}
	}
	if len(cleanBases) == 0 {
		return 0
	}
	uid := os.Getuid()
	// First pass: collect every bin folder that still has a live `meshd` of this user (deleted or not).
	liveMeshdBins := map[string]bool{}
	type cand struct {
		pid        int
		startTicks uint64
		binDir     string
		ppid       int
	}
	var cands []cand
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 0 {
			continue
		}
		base := filepath.Join("/proc", e.Name())
		st, err := os.Stat(base)
		if err != nil {
			continue
		}
		sys, ok := st.Sys().(*syscall.Stat_t)
		if !ok || int(sys.Uid) != uid {
			continue
		}
		exe, err := os.Readlink(filepath.Join(base, "exe"))
		if err != nil || !filepath.IsAbs(exe) {
			continue
		}
		stripped, deleted := strings.CutSuffix(exe, " (deleted)")
		stripped = filepath.Clean(stripped)
		if filepath.Base(stripped) == "meshd" {
			liveMeshdBins[filepath.Dir(stripped)] = true
			continue
		}
		if !deleted || filepath.Base(stripped) != "mesh-term" {
			continue
		}
		inTemp := false
		for _, tb := range cleanBases {
			if within(stripped, tb) {
				inTemp = true
				break
			}
		}
		if !inTemp {
			continue
		}
		binDir := filepath.Dir(stripped)
		// The bin folder must be confirmed gone (ErrNotExist); any other error leaves the process alone.
		if _, err := os.Stat(binDir); !errors.Is(err, os.ErrNotExist) {
			continue
		}
		ppid, ticks, ok := procStatPPIDStart(base)
		if !ok {
			continue
		}
		cands = append(cands, cand{pid: pid, startTicks: ticks, binDir: binDir, ppid: ppid})
	}
	if len(cands) == 0 {
		return 0
	}
	sys := d.rt.sys
	var victims []cand
	for _, c := range cands {
		if liveMeshdBins[c.binDir] {
			continue // its meshd is still alive
		}
		// Check whether its direct parent is still a live meshd; if the parent exists and cannot be read, leave it.
		if c.ppid > 1 {
			pdir := filepath.Join("/proc", strconv.Itoa(c.ppid))
			if _, err := os.Stat(pdir); err == nil {
				comm, cerr := os.ReadFile(filepath.Join(pdir, "comm"))
				if cerr != nil || strings.TrimSpace(string(comm)) == "meshd" {
					continue
				}
			} else if !errors.Is(err, os.ErrNotExist) {
				continue
			}
		}
		// If the throwaway daemon's state socket beside its bin folder still exists, leave it.
		if _, err := os.Stat(filepath.Join(filepath.Dir(c.binDir), "state", "meshd.sock")); !errors.Is(err, os.ErrNotExist) {
			continue
		}
		victims = append(victims, c)
		_ = sys.SignalProc(c.pid, c.startTicks, syscall.SIGTERM)
	}
	if len(victims) == 0 {
		return 0
	}
	for try := 0; try < sweepKillTries && ctx.Err() == nil; try++ {
		alive := false
		for _, v := range victims {
			alive = alive || sys.ProcAlive(v.pid, v.startTicks)
		}
		if !alive {
			break
		}
		sys.Sleep(sweepKillPoll)
	}
	for _, v := range victims {
		if sys.ProcAlive(v.pid, v.startTicks) {
			_ = sys.SignalProc(v.pid, v.startTicks, syscall.SIGKILL)
		}
	}
	return len(victims)
}

// deletedTempNote reports space held by unlinked ("(deleted)") files still open under dir by the daemon's user's
// processes, so a temp-dir disk alert explains fullness that visible directory listings don't show. Empty when none.
func deletedTempNote(dir string) string {
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	} else {
		dir = filepath.Clean(dir)
	}
	prefix := dir + string(os.PathSeparator)
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return ""
	}
	uid := os.Getuid()
	type fileKey struct{ dev, ino uint64 }
	seen := map[fileKey]bool{}
	var totalBytes int64
	var procCount int
	var samples []string
	recordFile := func(path string) bool {
		fi, err := os.Stat(path)
		if err != nil {
			return false
		}
		if st, ok := fi.Sys().(*syscall.Stat_t); ok {
			k := fileKey{dev: uint64(st.Dev), ino: st.Ino}
			if !seen[k] {
				seen[k] = true
				totalBytes += fi.Size()
			}
		}
		return true
	}
	for _, e := range entries {
		if _, err := strconv.Atoi(e.Name()); err != nil {
			continue
		}
		base := filepath.Join("/proc", e.Name())
		st, err := os.Stat(base)
		if err != nil {
			continue
		}
		if sys, ok := st.Sys().(*syscall.Stat_t); !ok || int(sys.Uid) != uid {
			continue
		}
		held := false
		if exe, err := os.Readlink(filepath.Join(base, "exe")); err == nil && strings.HasPrefix(exe, prefix) && strings.HasSuffix(exe, " (deleted)") {
			held = recordFile(filepath.Join(base, "exe")) || held
		}
		if fds, err := os.ReadDir(filepath.Join(base, "fd")); err == nil {
			for _, fd := range fds {
				fdPath := filepath.Join(base, "fd", fd.Name())
				if p, err := os.Readlink(fdPath); err == nil && strings.HasPrefix(p, prefix) && strings.HasSuffix(p, " (deleted)") {
					held = recordFile(fdPath) || held
				}
			}
		}
		if held {
			procCount++
			if len(samples) < 3 {
				name := "pid " + e.Name()
				if comm, err := os.ReadFile(filepath.Join(base, "comm")); err == nil {
					if c := strings.TrimSpace(string(comm)); c != "" {
						name = c + " (pid " + e.Name() + ")"
					}
				}
				samples = append(samples, name)
			}
		}
	}
	if procCount == 0 {
		return ""
	}
	if totalBytes > 0 {
		return fmt.Sprintf("Deleted files still held open under %s: %s across %d process(es) (%s).", dir, sizeText(totalBytes), procCount, strings.Join(samples, ", "))
	}
	return fmt.Sprintf("Deleted files are still held open under %s by %d process(es) (%s).", dir, procCount, strings.Join(samples, ", "))
}
