package store

import (
	"cmp"
	"slices"
	"sync"
	"time"

	"google.golang.org/protobuf/proto"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

// messageLists keeps the decoded messages of the runs being read, one list a run for every caller. A run's list is judged
// once per agent by most of what reads it (the pull requests of each worker, the background passes, every client that
// shows the run), and a run of thousands of messages decoded per agent and per client at the same time took gigabytes.
//
// A list is never changed in place: a commit that writes a message puts a new list in its place (apply), so a caller
// goes on reading the one it got.
type messageLists struct {
	mu    sync.Mutex
	runs  map[string]*messageList
	bytes int64 // of the lists held
	swept time.Time
}

type messageList struct {
	load  sync.Mutex // held over the read, so callers that find no list wait for one read
	msgs  []*v1.Message
	held  bool
	bytes int64
	used  time.Time
	moved int64 // commits that changed the run's messages: a read that one passed is not kept
}

const (
	// messageListsMax bounds the encoded size of the lists kept. The newest used one is kept whatever its size.
	messageListsMax = 64 << 20
	// messageListIdle is how long a list nobody asks for stays: longer than the background passes are apart.
	messageListIdle = 3 * time.Minute
)

// messageChange is a write to the messages of a run: the row as it is now, or with no data a change that is not told
// (rows removed), after which the run is read again; with no run either, every run is.
type messageChange struct {
	run  string
	data []byte
}

func (l *messageLists) get(runID string, read func() ([]*v1.Message, error)) ([]*v1.Message, error) {
	l.mu.Lock()
	if l.runs == nil {
		l.runs = map[string]*messageList{}
	}
	e := l.runs[runID]
	if e == nil {
		e = &messageList{}
		l.runs[runID] = e
	}
	e.used = time.Now()
	l.sweep()
	if e.held {
		defer l.mu.Unlock()
		return e.msgs, nil
	}
	l.mu.Unlock()

	e.load.Lock()
	defer e.load.Unlock()
	l.mu.Lock()
	if e.held {
		defer l.mu.Unlock()
		return e.msgs, nil
	}
	moved := e.moved
	l.mu.Unlock()
	msgs, err := read()
	if err != nil {
		return nil, err
	}
	msgs = slices.Clip(msgs) // a caller that appends gets its own copy
	var bytes int64
	for _, m := range msgs {
		bytes += int64(proto.Size(m))
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if e.moved == moved && l.runs[runID] == e {
		e.msgs, e.held, e.bytes = msgs, true, bytes
		l.bytes += bytes
		l.trim()
	}
	return msgs, nil
}

// sweep lets go of the lists nobody asked for lately. Every use of the lists calls it, and the daemon's passes use them
// all day, so it needs no timer.
func (l *messageLists) sweep() {
	now := time.Now()
	if now.Sub(l.swept) < messageListIdle/6 {
		return
	}
	l.swept = now
	for id, e := range l.runs {
		if e.held && now.Sub(e.used) > messageListIdle {
			l.drop(id)
		}
	}
}

// trim lets go of the longest unused lists while they are over the bound, never of the newest used one.
func (l *messageLists) trim() {
	for l.bytes > messageListsMax {
		oldest, held := "", 0
		for id, e := range l.runs {
			if !e.held {
				continue
			}
			held++
			if oldest == "" || e.used.Before(l.runs[oldest].used) {
				oldest = id
			}
		}
		if held < 2 {
			return
		}
		l.drop(oldest)
	}
}

func (l *messageLists) drop(runID string) {
	if e := l.runs[runID]; e != nil {
		l.bytes -= e.bytes
		delete(l.runs, runID) // a read under way finds its entry gone and is not kept
	}
}

// apply brings the lists up to a transaction that ended, before its writer returns. One that failed may still be durable:
// its runs are read again.
func (l *messageLists) apply(changes []messageChange, committed bool) {
	if len(changes) == 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	copied := map[string]bool{} // the lists this call already made its own
	for _, c := range changes {
		if c.run == "" {
			for id := range l.runs {
				l.drop(id)
			}
			continue
		}
		e := l.runs[c.run]
		if e == nil {
			continue
		}
		e.moved++
		if !e.held {
			continue
		}
		m := &v1.Message{}
		if !committed || c.data == nil || proto.Unmarshal(c.data, m) != nil {
			l.drop(c.run)
			continue
		}
		if !copied[c.run] {
			copied[c.run] = true
			e.msgs = slices.Clone(e.msgs)
		}
		e.bytes += int64(len(c.data))
		l.bytes += int64(len(c.data))
		// Most changes are to the newest messages.
		at := -1
		for i := len(e.msgs) - 1; i >= 0; i-- {
			if e.msgs[i].Id == m.Id {
				at = i
				break
			}
		}
		if at >= 0 {
			was := int64(proto.Size(e.msgs[at]))
			e.bytes, l.bytes = e.bytes-was, l.bytes-was
			e.msgs[at] = m
		} else {
			i, _ := slices.BinarySearchFunc(e.msgs, m, messageOrder)
			e.msgs = slices.Insert(e.msgs, i, m)
		}
		e.msgs = slices.Clip(e.msgs)
	}
	l.sweep()
	l.trim()
}

// messageOrder is the order a run's messages are listed in: by time to the nanosecond, then id.
func messageOrder(a, b *v1.Message) int {
	return cmp.Or(a.CreatedAt.AsTime().Compare(b.CreatedAt.AsTime()), cmp.Compare(a.Id, b.Id))
}
