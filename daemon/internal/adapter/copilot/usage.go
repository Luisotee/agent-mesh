package copilot

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/Luisotee/agent-mesh/daemon/internal/transcript"
)

// Call is one model call Copilot recorded in a session's events.jsonl (a `session.usage_record` event).
type Call struct {
	// ID is the event's id, the same across reads.
	ID    string
	Time  time.Time
	Model string
	// Input is the prompt's fresh tokens: Copilot's `inputTokens` counts the cache reads and writes in it, so they
	// are taken out here and given in Read and Write.
	Input, Read, Write int64
	// Output is the tokens the model wrote (Copilot's `outputTokens`; its reasoning tokens are part of it).
	Output int64
	// Premium is the call's premium-request multiplier (Copilot's `cost`: 1 for a base model, more for a model billed
	// at a higher rate; 0 when the record has none, which a free model's may).
	Premium float64
}

type usageRecord struct {
	Model            string  `json:"model"`
	InputTokens      int64   `json:"inputTokens"`
	OutputTokens     int64   `json:"outputTokens"`
	CacheReadTokens  int64   `json:"cacheReadTokens"`
	CacheWriteTokens int64   `json:"cacheWriteTokens"`
	Cost             float64 `json:"cost"`
}

// sessionRead is what was read of one session's events.jsonl. Only genuine appends reuse the parsed calls; a
// replaced, shortened or rewritten file is detected by MarkAt and read from the start.
type sessionRead struct {
	mu    sync.Mutex
	stat  os.FileInfo
	at    int64 // read up to here, at a line's end
	mark  transcript.Mark
	calls []Call
}

var sessionReads sync.Map // path -> *sessionRead

// SessionCalls reads every model call of a session from its events.jsonl, oldest first (nil when there is no file).
func SessionCalls(env map[string]string, sessionID string) []Call {
	if sessionID == "" {
		return nil
	}
	path := EventsPath(env, sessionID)
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil {
		return nil
	}
	kept, _ := sessionReads.LoadOrStore(path, &sessionRead{})
	s := kept.(*sessionRead)
	s.mu.Lock()
	defer s.mu.Unlock()
	same := s.stat != nil && os.SameFile(s.stat, stat)
	if same && stat.Size() == s.stat.Size() && stat.ModTime().Equal(s.stat.ModTime()) {
		return slices.Clone(s.calls)
	}
	mark, ok := transcript.MarkAt(f, s.at)
	if !same || stat.Size() < s.at || !ok || mark != s.mark {
		s.at, s.calls, s.mark = 0, nil, transcript.Mark{}
	}
	r := bufio.NewReaderSize(io.NewSectionReader(f, s.at, math.MaxInt64-s.at), 64<<10)
	for {
		line, err := r.ReadBytes('\n')
		if err != nil { // only complete lines count: the last one may be half written
			break
		}
		s.at += int64(len(line))
		if bytes.Contains(line, []byte(`"session.usage_record"`)) {
			if c, ok := usageCall(line); ok {
				s.calls = append(s.calls, c)
			}
		}
	}
	if m, ok := transcript.MarkAt(f, s.at); ok {
		s.stat, s.mark = stat, m
	} else {
		s.stat = nil
	}
	return slices.Clone(s.calls)
}

func usageCall(line []byte) (Call, bool) {
	var ev Event
	if json.Unmarshal(line, &ev) != nil || ev.Type != "session.usage_record" {
		return Call{}, false
	}
	var d struct {
		Usage usageRecord `json:"usage"`
	}
	if json.Unmarshal(ev.Data, &d) != nil {
		return Call{}, false
	}
	u := d.Usage
	at := ev.Time()
	if at.IsZero() || u.InputTokens+u.OutputTokens == 0 {
		return Call{}, false
	}
	return Call{ID: ev.ID, Time: at, Model: u.Model, Input: max(0, u.InputTokens-u.CacheReadTokens-u.CacheWriteTokens),
		Read: u.CacheReadTokens, Write: u.CacheWriteTokens, Output: u.OutputTokens, Premium: u.Cost}, true
}

// SessionCwd is the directory a session started in, from its `session.start` event ("" when the file has none).
func SessionCwd(env map[string]string, sessionID string) string {
	if sessionID == "" {
		return ""
	}
	f, err := os.Open(EventsPath(env, sessionID))
	if err != nil {
		return ""
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 64<<10)
	for {
		line, err := r.ReadBytes('\n')
		// A half-written last line is not trusted, as in SessionCalls.
		if len(line) > 0 && line[len(line)-1] == '\n' && bytes.Contains(line, []byte(`"session.start"`)) {
			var ev Event
			if json.Unmarshal(line, &ev) == nil && ev.Type == "session.start" {
				var d struct {
					Context struct {
						Cwd string `json:"cwd"`
					} `json:"context"`
				}
				if json.Unmarshal(ev.Data, &d) == nil && d.Context.Cwd != "" {
					return d.Context.Cwd
				}
			}
		}
		if err != nil {
			break
		}
	}
	return ""
}

// RecentSessions lists the sessions whose events.jsonl was written at or after since (all when zero).
func RecentSessions(env map[string]string, since time.Time) []string {
	entries, err := os.ReadDir(filepath.Join(Home(env), "session-state"))
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		info, err := os.Stat(filepath.Join(Home(env), "session-state", e.Name(), "events.jsonl"))
		if err != nil || (!since.IsZero() && info.ModTime().Before(since)) {
			continue
		}
		out = append(out, e.Name())
	}
	sort.Strings(out)
	return out
}
