package transcript

import (
	"crypto/sha256"
	"io"
	"os"
)

// Mark tells whether a file read up to an offset before a restart is still the same file there: a transcript only grows,
// but one can be replaced or rewritten while the daemon is down. It covers the file's first bytes and those just before
// the offset, not all of them, so checking it costs nothing beside reading the file.
type Mark [sha256.Size]byte

const markBytes = 1024

// MarkAt is the mark of f at offset at; false when the file is shorter than that.
func MarkAt(f *os.File, at int64) (Mark, bool) {
	h := sha256.New()
	n := min(at, markBytes)
	for _, from := range []int64{0, at - n} {
		if got, err := io.Copy(h, io.NewSectionReader(f, from, n)); err != nil || got != n {
			return Mark{}, false
		}
	}
	return Mark(h.Sum(nil)), true
}
