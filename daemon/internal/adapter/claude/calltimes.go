package claude

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"time"
)

// CallTime is one model call as a transcript records it: when the request went out (the record before it, a prompt
// or a tool result) and when the last streamed record of its reply came back.
type CallTime struct {
	Model      string
	Start, End time.Time
}

// CallCursor is where CallTimes goes on in a transcript: the byte offset of the first line it has not finished
// with (a reply still streaming at the end of the file stays unread), and the time of the record before that line.
type CallCursor struct {
	Offset int64
	Prev   time.Time
}

// CallTimes reads the calls of the Claude transcript at path from cur, and returns them with the cursor to go on
// from. A call is the streamed records of one message id; its start is the record before the first of them. Records
// of a subagent written into the same file are left out, so they cannot cut a call in two. A file shorter than
// the cursor was replaced: it is read from its start.
func CallTimes(path string, cur CallCursor) ([]CallTime, CallCursor, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, cur, err
	}
	defer f.Close()
	if st, err := f.Stat(); err == nil && st.Size() < cur.Offset {
		cur = CallCursor{}
	}
	if _, err := f.Seek(cur.Offset, io.SeekStart); err != nil {
		return nil, cur, err
	}
	rd := bufio.NewReaderSize(f, 64*1024)
	off, prev := cur.Offset, cur.Prev
	var calls []CallTime
	var open struct {
		on         bool
		id, model  string
		start, end time.Time
		off        int64
		prev       time.Time
	}
	flush := func() {
		if !open.on {
			return
		}
		open.on = false
		prev = open.end
		if open.model != "" && open.model != "<synthetic>" && !open.start.IsZero() && open.end.After(open.start) {
			calls = append(calls, CallTime{Model: open.model, Start: open.start, End: open.end})
		}
	}
	for {
		line, err := rd.ReadBytes('\n')
		if err != nil {
			break // the end, or a line still being written: not consumed
		}
		lineOff := off
		off += int64(len(line))
		if !bytes.Contains(line, []byte(`"timestamp"`)) {
			continue
		}
		var rec struct {
			Type        string `json:"type"`
			Timestamp   string `json:"timestamp"`
			IsSidechain bool   `json:"isSidechain"`
			Message     *struct {
				ID    string `json:"id"`
				Model string `json:"model"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &rec) != nil || rec.IsSidechain {
			continue
		}
		ts, err := time.Parse(time.RFC3339Nano, rec.Timestamp)
		if err != nil {
			continue
		}
		switch rec.Type {
		case "user":
			flush()
			prev = ts
		case "assistant":
			if rec.Message == nil || rec.Message.ID == "" {
				continue
			}
			if open.on && open.id == rec.Message.ID {
				if ts.After(open.end) {
					open.end = ts
				}
				continue
			}
			flush()
			open.on, open.id, open.model = true, rec.Message.ID, rec.Message.Model
			open.start, open.end, open.off, open.prev = prev, ts, lineOff, prev
		}
	}
	if open.on {
		return calls, CallCursor{Offset: open.off, Prev: open.prev}, nil
	}
	return calls, CallCursor{Offset: off, Prev: prev}, nil
}
