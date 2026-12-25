package daemon

import (
	"bytes"
	"encoding/gob"
	"os"
	"time"

	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/fsutil"
	"github.com/Luisotee/agent-mesh/daemon/internal/transcript"
)

// The call times of the last day and how far each transcript was read are kept on disk: without them every start reads the
// day's transcripts again from their first byte, some GB on a busy host.

type savedSpeedCalls struct {
	Cursors map[string]savedCursor
	Calls   map[string][]savedCallPoint
}

type savedCursor struct {
	claude.CallCursor
	Mark transcript.Mark
}

type savedCallPoint struct {
	End time.Time
	Dur time.Duration
}

// load takes up what the last daemon read, leaving out the cursor of a transcript that is no longer the same file.
func (st *speedState) load(path string) {
	b, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var s savedSpeedCalls
	if gob.NewDecoder(bytes.NewReader(b)).Decode(&s) != nil {
		return
	}
	for p, c := range s.Cursors {
		if mark, ok := markOf(p, c.Offset); ok && mark == c.Mark {
			st.cursors[p], st.marks[p] = c.CallCursor, c.Mark
		}
	}
	for k, pts := range s.Calls {
		for _, c := range pts {
			st.claude[k] = append(st.claude[k], callPoint{end: c.End, dur: c.Dur})
		}
	}
}

// save keeps what this pass read; best effort, a daemon without it reads the day again.
func (st *speedState) save(path string) error {
	s := savedSpeedCalls{Cursors: make(map[string]savedCursor, len(st.cursors)), Calls: make(map[string][]savedCallPoint, len(st.claude))}
	for p, c := range st.cursors {
		if mark, ok := st.marks[p]; ok {
			s.Cursors[p] = savedCursor{CallCursor: c, Mark: mark}
		}
	}
	for k, pts := range st.claude {
		out := make([]savedCallPoint, len(pts))
		for i, c := range pts {
			out[i] = savedCallPoint{End: c.end, Dur: c.dur}
		}
		s.Calls[k] = out
	}
	var b bytes.Buffer
	if err := gob.NewEncoder(&b).Encode(s); err != nil {
		return err
	}
	return fsutil.WriteAtomic(path, b.Bytes(), 0o600)
}

func markOf(path string, at int64) (transcript.Mark, bool) {
	f, err := os.Open(path)
	if err != nil {
		return transcript.Mark{}, false
	}
	defer f.Close()
	return transcript.MarkAt(f, at)
}
