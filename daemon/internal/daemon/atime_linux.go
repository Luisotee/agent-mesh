//go:build linux

package daemon

import (
	"io/fs"
	"syscall"
	"time"
)

// accessTime is when the file was last read, as far as the file system says.
func accessTime(fi fs.FileInfo) (time.Time, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return time.Time{}, false
	}
	return time.Unix(int64(st.Atim.Sec), int64(st.Atim.Nsec)), true
}
