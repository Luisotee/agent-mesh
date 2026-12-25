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
}

type savedCursor struct {
	claude.CallCursor
	Mark  transcript.Mark
	Calls map[string][]savedCallPoint
}

type savedCallPoint struct {
	End time.Time
	Dur time.Duration
}

// load takes up what the last daemon read, leaving out both the cursor and the calls of a transcript that is no longer
// the same file.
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
		mark, ok := markOf(p, c.Offset)
		if !ok || mark != c.Mark {
			continue
		}
		st.cursors[p], st.marks[p] = c.CallCursor, c.Mark
		if len(c.Calls) == 0 {
			continue
		}
		byModel := make(map[string][]callPoint, len(c.Calls))
		for k, pts := range c.Calls {
			out := make([]callPoint, len(pts))
			for i, pt := range pts {
				out[i] = callPoint{end: pt.End, dur: pt.Dur}
			}
			byModel[k] = out
		}
		st.fileCalls[p] = byModel
	}
}

// save keeps what this pass read; best effort, a daemon without it reads the day again.
func (st *speedState) save(path string) error {
	s := savedSpeedCalls{Cursors: make(map[string]savedCursor, len(st.cursors))}
	for p, c := range st.cursors {
		mark, ok := st.marks[p]
		if !ok {
			continue
		}
		sc := savedCursor{CallCursor: c, Mark: mark}
		if byModel := st.fileCalls[p]; len(byModel) > 0 {
			sc.Calls = make(map[string][]savedCallPoint, len(byModel))
			for k, pts := range byModel {
				out := make([]savedCallPoint, len(pts))
				for i, pt := range pts {
					out[i] = savedCallPoint{End: pt.end, Dur: pt.dur}
				}
				sc.Calls[k] = out
			}
		}
		s.Cursors[p] = sc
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
