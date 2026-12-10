//go:build unix

package claude

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"github.com/Luisotee/agent-mesh/daemon/internal/proc"
)

// socketOfUser reports whether info is a socket this user owns.
func socketOfUser(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return info.Mode()&os.ModeSocket != 0 && ok && int(st.Uid) == os.Getuid()
}

// cmdlineOf is a process's argument vector: /proc/<pid>/cmdline under procDir (a test's), or, where there is no /proc
// (macOS), the process table's own reading of it.
func cmdlineOf(procDir string, pid int) ([]string, error) {
	if procDir == "/proc" && runtime.GOOS != "linux" {
		return proc.Cmdline(pid)
	}
	raw, err := os.ReadFile(filepath.Join(procDir, strconv.Itoa(pid), "cmdline"))
	if err != nil {
		return nil, err
	}
	return strings.Split(strings.TrimRight(string(raw), "\x00"), "\x00"), nil
}
