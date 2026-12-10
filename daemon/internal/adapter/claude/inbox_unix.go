//go:build unix

package claude

import (
	"os"
	"syscall"
)

// socketOfUser reports whether info is a socket this user owns.
func socketOfUser(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return info.Mode()&os.ModeSocket != 0 && ok && int(st.Uid) == os.Getuid()
}
