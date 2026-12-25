package daemon

import (
	"bytes"
	"crypto/sha256"
	"encoding/gob"
	"encoding/hex"
	"os"
	"path/filepath"
	"time"

	"github.com/Luisotee/agent-mesh/daemon/internal/fsutil"
	"github.com/Luisotee/agent-mesh/daemon/internal/transcript"
)

// What was parsed of a long Claude transcript is also kept on disk, so the first `mesh cost` after a restart does not read
// the run's hundreds of MB again. Only counts, times, models and the folder are in it, no text of the conversation.

const (
	costReadVersion = 1                   // bump whenever Claude transcript parsing changes, so saved counts are rebuilt
	costReadStep    = 2 << 20             // a transcript is saved again once it grew by this much; a shorter one is just read
	costReadKeep    = 14 * 24 * time.Hour // a file not written for this long is dropped: its transcript is over
)

type savedCostRead struct {
	Version                int
	Path                   string
	At                     int64
	Mark                   transcript.Mark
	Entrypoint, Cwd        string
	Doorbell, RootCommands bool
	Prompted               bool
	Calls                  []savedCostCall
}

type savedCostCall struct {
	ID                          string
	Unix                        int64 // nanoseconds
	Model                       string
	Input, W5, W1, Read, Output int64
}

func costReadFile(dir, path string) string {
	sum := sha256.Sum256([]byte(path))
	return filepath.Join(dir, hex.EncodeToString(sum[:16]))
}

// load takes up what an earlier daemon parsed of the open transcript f, if f is still that file.
func (r *claudeRead) load(dir, path string, f *os.File) {
	b, err := os.ReadFile(costReadFile(dir, path))
	if err != nil {
		return
	}
	var s savedCostRead
	if gob.NewDecoder(bytes.NewReader(b)).Decode(&s) != nil || s.Version != costReadVersion || s.Path != path {
		return
	}
	if mark, ok := transcript.MarkAt(f, s.At); !ok || mark != s.Mark {
		return
	}
	r.at, r.saved, r.prompted = s.At, s.At, s.Prompted
	r.info = claudeSessionInfo{entrypoint: s.Entrypoint, cwd: s.Cwd, doorbell: s.Doorbell, rootCommands: s.RootCommands}
	r.calls = make([]costCall, len(s.Calls))
	for i, c := range s.Calls {
		r.calls[i] = costCall{id: c.ID, t: time.Unix(0, c.Unix).UTC(), model: c.Model, input: c.Input, w5: c.W5, w1: c.W1, read: c.Read, output: c.Output}
		if c.ID != "" {
			r.seen[c.ID] = true
		}
	}
}

// save keeps what was parsed for the next daemon. Best effort: without it that one reads the transcript again.
func (r *claudeRead) save(dir, path string, f *os.File) {
	if r.at-r.saved < costReadStep {
		return
	}
	r.saved = r.at // also when it fails: tried again a step later
	mark, ok := transcript.MarkAt(f, r.at)
	if !ok {
		return
	}
	s := savedCostRead{Version: costReadVersion, Path: path, At: r.at, Mark: mark, Entrypoint: r.info.entrypoint, Cwd: r.info.cwd,
		Doorbell: r.info.doorbell, RootCommands: r.info.rootCommands, Prompted: r.prompted, Calls: make([]savedCostCall, len(r.calls))}
	for i, c := range r.calls {
		s.Calls[i] = savedCostCall{ID: c.id, Unix: c.t.UnixNano(), Model: c.model, Input: c.input, W5: c.w5, W1: c.w1, Read: c.read, Output: c.output}
	}
	var b bytes.Buffer
	if gob.NewEncoder(&b).Encode(s) != nil || os.MkdirAll(dir, 0o700) != nil {
		return
	}
	_ = fsutil.WriteAtomic(costReadFile(dir, path), b.Bytes(), 0o600)
}

// pruneCostReads drops the saved readings of transcripts nobody writes any more.
func (d *Daemon) pruneCostReads(now time.Time) {
	dir := d.paths.CostReads()
	es, _ := os.ReadDir(dir)
	for _, e := range es {
		if info, err := e.Info(); err == nil && now.Sub(info.ModTime()) > costReadKeep {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}
