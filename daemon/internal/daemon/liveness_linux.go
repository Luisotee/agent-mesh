//go:build linux

package daemon

import (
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
