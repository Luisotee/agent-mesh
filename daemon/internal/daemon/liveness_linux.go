//go:build linux

package daemon

import (
	"os"
	"path/filepath"
	"strconv"
	"syscall"
)

// snapshotLivePaths reads the command line, working directory, executable and open files of every process of the
// daemon's user from /proc.
func snapshotLivePaths() livePaths {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return livePaths{}
	}
	uid := os.Getuid()
	var paths, cwds, cmds []string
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
		if b, err := os.ReadFile(filepath.Join(base, "cmdline")); err == nil && len(b) > 0 {
			cmds = append(cmds, string(b))
		}
		if p, err := os.Readlink(filepath.Join(base, "cwd")); err == nil && filepath.IsAbs(p) {
			p = filepath.Clean(p)
			cwds = append(cwds, p)
			paths = append(paths, p)
		}
		// A binary running out of a folder (a `go run` or `go test` executable under go-build) keeps that folder in use.
		if p, err := os.Readlink(filepath.Join(base, "exe")); err == nil && filepath.IsAbs(p) {
			paths = append(paths, filepath.Clean(p))
		}
		fds, err := os.ReadDir(filepath.Join(base, "fd"))
		if err != nil {
			continue
		}
		for _, fd := range fds {
			if p, err := os.Readlink(filepath.Join(base, "fd", fd.Name())); err == nil && filepath.IsAbs(p) {
				paths = append(paths, filepath.Clean(p))
			}
		}
	}
	return livePaths{known: true, paths: paths, cwds: cwds, cmds: cmds}
}
