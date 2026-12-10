//go:build darwin

package daemon

import (
	"io/fs"
	"syscall"
	"time"
)

// accessTime is a file's access time, where the file system reports one.
func accessTime(fi fs.FileInfo) (time.Time, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return time.Time{}, false
	}
	return time.Unix(int64(st.Atimespec.Sec), int64(st.Atimespec.Nsec)), true
}
