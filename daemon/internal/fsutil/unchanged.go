package fsutil

import (
	"os"
	"sync"
	"time"
)

// Unchanged keeps what was read of files and gives it again while the file, and a database's write-ahead log beside it,
// stay as they were. The value is shared: a caller must not change it.
type Unchanged[T any] struct{ kept sync.Map } // path -> unchangedEntry[T]

type unchangedEntry[T any] struct {
	stamp [2]fileStamp
	val   T
}

type fileStamp struct {
	size int64
	mod  time.Time
}

// Get is what read last returned for path, read again when the file changed. Only a successful read (ok == true) is
// kept, so a transient open/read error is never cached; a missing file is always read.
func (u *Unchanged[T]) Get(path string, read func() (T, bool)) T {
	var now [2]fileStamp // taken before the read: a write during it is seen the next time
	for i, p := range []string{path, path + "-wal"} {
		if st, err := os.Stat(p); err == nil {
			now[i] = fileStamp{st.Size(), st.ModTime()}
		} else if i == 0 {
			u.kept.Delete(path)
			v, _ := read()
			return v
		}
	}
	if e, ok := u.kept.Load(path); ok {
		if e := e.(unchangedEntry[T]); e.stamp == now {
			return e.val
		}
	}
	v, ok := read()
	if ok {
		u.kept.Store(path, unchangedEntry[T]{now, v})
	}
	return v
}
