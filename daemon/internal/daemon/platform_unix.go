//go:build unix

package daemon

import (
	"io/fs"
	"os"
	"os/exec"
	"strings"
	"syscall"
)

// isWindows is true in the Windows build.
const isWindows = false

// diskSpace is the filesystem holding path in bytes: its size, what is free, and what of that the user may use.
func diskSpace(path string) (total, free, avail float64, ok bool) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0, 0, false
	}
	bs := float64(st.Bsize)
	return float64(st.Blocks) * bs, float64(st.Bfree) * bs, float64(st.Bavail) * bs, true
}

// hardlinkKey identifies a file with more than one link, so a size walk counts it once.
func hardlinkKey(fi fs.FileInfo) ([2]uint64, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || st.Nlink <= 1 {
		return [2]uint64{}, false
	}
	return [2]uint64{uint64(st.Dev), st.Ino}, true
}

// ownedBy reports whether uid owns the file.
func ownedBy(fi fs.FileInfo, uid int) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == uid
}

// hostMemInfo is nil on Unix: memInfo reads /proc/meminfo.
func hostMemInfo() map[string]int64 { return nil }

// platformEnv is what an agent and a shell inherit besides inheritedEnv: nothing more on Unix.
var platformEnv []string

// shellArgv is the user's login shell: $SHELL -l, else /bin/bash -l.
func shellArgv() []string {
	sh := os.Getenv("SHELL")
	if sh == "" || !strings.HasPrefix(sh, "/") {
		sh = "/bin/bash"
	}
	if _, err := exec.LookPath(sh); err != nil {
		sh = "/bin/bash"
	}
	return []string{sh, "-l"}
}
