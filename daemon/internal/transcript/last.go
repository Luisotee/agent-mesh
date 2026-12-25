package transcript

import (
	"bytes"
	"os"
)

const (
	lastChunk    = 64 << 10
	maxLastChunk = 4 << 20
)

// FindLast gives found the lines of f's last maxBytes (all of it when 0), the newest first, until it returns true: what a
// transcript said last is near its end, however long it is. It reports whether found did. Only a line whole within those
// bytes is given.
func FindLast(f *os.File, maxBytes int64, found func(line []byte) bool) (bool, error) {
	st, err := f.Stat()
	if err != nil {
		return false, err
	}
	end, first := st.Size(), int64(0)
	if maxBytes > 0 && end > maxBytes {
		first = end - maxBytes
	}
	var rest []byte // the start of the line that the bytes read so far begin in the middle of
	for chunk := int64(lastChunk); end > first; chunk = min(chunk*2, maxLastChunk) {
		n := min(chunk, end-first)
		buf := make([]byte, n, n+int64(len(rest)))
		if _, err := f.ReadAt(buf, end-n); err != nil {
			return false, err // cut shorter while it was read
		}
		end -= n
		buf = append(buf, rest...)
		for {
			i := bytes.LastIndexByte(buf, '\n')
			if i < 0 {
				break
			}
			if line := buf[i+1:]; len(line) > 0 && found(line) {
				return true, nil
			}
			buf = buf[:i]
		}
		rest = buf
	}
	return end == 0 && len(rest) > 0 && found(rest), nil
}
