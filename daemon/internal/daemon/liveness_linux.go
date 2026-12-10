//go:build linux

package daemon

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// livePaths is a snapshot of what the user's processes have open, read once for a sweep: a temp folder with an open
// file or a process's working directory under it is in use and is never removed.
type livePaths struct {
	known bool
	paths []string
}

// snapshotLivePaths reads the working directory and open files of every process of the daemon's user from /proc.
func snapshotLivePaths() livePaths {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return livePaths{}
	}
	uid := os.Getuid()
	var paths []string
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
		if p, err := os.Readlink(filepath.Join(base, "cwd")); err == nil && filepath.IsAbs(p) {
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
	return livePaths{known: true, paths: paths}
}

// inUse reports whether dir or something under it is open or a working directory. The bool says whether that could be
// told at all; a sweep never removes a folder when it could not.
func (l livePaths) inUse(dir string) (bool, bool) {
	if !l.known {
		return false, false
	}
	dir = filepath.Clean(dir)
	prefix := dir + string(os.PathSeparator)
	for _, p := range l.paths {
		if p == dir || strings.HasPrefix(p, prefix) {
			return true, true
		}
	}
	return false, true
}
