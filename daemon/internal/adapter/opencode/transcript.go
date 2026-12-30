package opencode

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
	agentmeshv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/transcript"
)

// The chat view reads OpenCode's own record, the SQLite database the status code reads too, and not its HTTP API: it
// needs no `--port`, and it answers for a stopped agent. A position in the record is a message's rowid (the table
// only grows at its end), so a page's `start_offset` is the first message it shows and `end_offset` the rowid after the
// last. An assistant message's parts change in place while the model works (a tool call goes from pending to completed):
// the session's last assistant message, while it has no `time.completed`, is the one being written, and neither it nor what
// comes after it (a prompt sent into the turn) is passed by a read. They are given beside the page as what is pending,
// unless neither the message nor its parts were touched for `quiet` (an aborted reply never gets a `time.completed`).

const (
	capTranscript = transcript.Cap
	// maxMessages is how many messages one forward read, or one batch of a backward read, covers.
	maxMessages = 100
	// quiet is how long a reply must be untouched before it is taken as ended without a `time.completed`.
	quiet = 10 * time.Minute
	// maxBackMessages bounds a backward read that goes on looking for entries.
	maxBackMessages = 1000
)

type chatMessage struct {
	Role string `json:"role"`
	Time struct {
		Created   int64 `json:"created"`
		Completed int64 `json:"completed"`
	} `json:"time"`
}

type chatPart struct {
	Type      string        `json:"type"`
	Text      string        `json:"text"`
	Synthetic bool          `json:"synthetic"`
	Ignored   bool          `json:"ignored"`
	Tool      string        `json:"tool"`
	CallID    string        `json:"callID"`
	State     chatToolState `json:"state"`
}

type chatToolState struct {
	Status string          `json:"status"`
	Input  json.RawMessage `json:"input"`
	Output string          `json:"output"`
	Error  string          `json:"error"`
}

// ReadTranscript reads a page of the session's conversation for the chat view.
func (a *Adapter) ReadTranscript(_ context.Context, req *connect.Request[adapterv1.ReadTranscriptRequest]) (*connect.Response[adapterv1.ReadTranscriptResponse], error) {
	m := req.Msg
	db, err := openDB(a.DBPath(m.Env))
	if err != nil || m.SessionId == "" {
		// No database yet is a conversation that hasn't started.
		return connect.NewResponse(&adapterv1.ReadTranscriptResponse{AtStart: true}), nil
	}
	defer db.Close()
	res, err := readTranscript(db, m.SessionId, m.Offset, m.Backward, m.MaxBytes)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, err)
	}
	return connect.NewResponse(res), nil
}

type rowMessage struct {
	rowid int64
	id    string
	data  string
	typ   string // V2: the message's `type` column (`user`, `assistant`, `idle`, …)
}

// tables are the message and part tables of the database's schema (V1: `message`, `part`; V2: `session_message`,
// `session_part`).
type tables struct {
	msg, part string
	v2        bool
}

func tablesOf(db *sql.DB, session string) tables {
	if sessionInV2(db, session) {
		return tables{msg: "session_message", part: "session_part", v2: true}
	}
	return tables{msg: "message", part: "part"}
}

func readTranscript(db *sql.DB, session string, offset int64, backward bool, maxBytes int64) (*adapterv1.ReadTranscriptResponse, error) {
	t := tablesOf(db, session)
	var maxRow sql.NullInt64
	if err := db.QueryRow(`SELECT MAX(rowid) FROM `+t.msg+` WHERE session_id = ?`, session).Scan(&maxRow); err != nil {
		return nil, err
	}
	if !maxRow.Valid {
		return &adapterv1.ReadTranscriptResponse{AtStart: true}, nil
	}
	// last is where the conversation ends, and limit where a read stops: before the reply being written, if there is one.
	last := maxRow.Int64 + 1
	// A staged undo hides the boundary message and everything after it in the TUI though their rows still exist: the
	// conversation the user sees ends before it until a new prompt commits the undo.
	if id := revertMessage(db, t, session); id != "" {
		var row int64
		if err := db.QueryRow(`SELECT rowid FROM `+t.msg+` WHERE id = ? AND session_id = ?`, id, session).Scan(&row); err == nil && row < last {
			last = row
		}
	}
	limit := last
	if row := writtenRow(db, t, session); row >= 0 && row < limit {
		limit = row
	}
	res := &adapterv1.ReadTranscriptResponse{}
	switch {
	case backward:
		var err error
		if res.Entries, res.StartOffset, res.EndOffset, res.AtStart, err = readBack(db, t, session, offset, limit, maxBytes); err != nil {
			return nil, err
		}
	case offset < 0 || offset >= limit:
		res.StartOffset, res.EndOffset = limit, limit
	default:
		out, n, end, err := readRows(db, t, session, offset, limit)
		if err != nil {
			return nil, err
		}
		if n < maxMessages {
			// Everything up to the limit was read (the rowids of other sessions' messages count too).
			end = limit
		}
		res.Entries, res.StartOffset, res.EndOffset, res.AtStart = out, offset, end, offset <= firstRow(db, t, session)
	}
	if limit < last && res.EndOffset == limit {
		var err error
		if res.Pending, _, _, err = readRows(db, t, session, limit, last); err != nil {
			return nil, err
		}
	}
	return res, nil
}

// readRows is what the session's messages from row from up to before row to show (maxMessages of them at most), how many
// messages that was, and the row after the last.
func readRows(db *sql.DB, t tables, session string, from, to int64) (out []*agentmeshv1.TranscriptEntry, n int, end int64, err error) {
	msgs, err := messagesFrom(db, t, session, `rowid >= ? AND rowid < ? ORDER BY rowid ASC LIMIT ?`, from, to, maxMessages)
	if err != nil {
		return nil, 0, 0, err
	}
	end = from
	for _, m := range msgs {
		es, err := messageEntries(db, t, m)
		if err != nil {
			return nil, 0, 0, err
		}
		out = append(out, es...)
		end = m.rowid + 1
	}
	return out, len(msgs), end, nil
}

// writtenRow is the row of the reply being written: the session's last assistant message while it has no
// `time.completed` and was touched within `quiet`; -1 when there is none. A prompt sent meanwhile has a later row, so the
// last message of all doesn't tell. The message row is updated when it finishes; while it is written, its parts are.
// The row is picked first: the parts of every reply of a long session take a second to look through.
func writtenRow(db *sql.DB, t tables, session string) int64 {
	role := `json_extract(m.data, '$.role')`
	if t.v2 {
		role = `m.type`
	}
	var row, touched int64
	var data string
	if err := db.QueryRow(`SELECT m.rowid, m.data, MAX(m.time_updated, COALESCE((SELECT MAX(p.time_updated) FROM `+t.part+` p WHERE p.message_id = m.id), 0)) FROM `+t.msg+` m WHERE m.rowid = (SELECT MAX(m.rowid) FROM `+t.msg+` m WHERE m.session_id = ? AND `+role+` = 'assistant')`, session).Scan(&row, &data, &touched); err != nil { //nolint:gosec // G202: the table names and role are fixed fragments of this package; the session goes through args
		return -1
	}
	var msg chatMessage
	if json.Unmarshal([]byte(data), &msg) != nil || msg.Time.Completed != 0 || time.Since(time.UnixMilli(touched)) >= quiet {
		return -1
	}
	return row
}

func readBack(db *sql.DB, t tables, session string, offset, limit, maxBytes int64) ([]*agentmeshv1.TranscriptEntry, int64, int64, bool, error) {
	end := offset
	if end < 0 || end > limit {
		end = limit
	}
	var out []*agentmeshv1.TranscriptEntry
	first, scanned := end, 0
	oldest := firstRow(db, t, session)
	budget := transcript.NewBackBudget(maxBytes)
	for first > oldest && !budget.Full(len(out)) && scanned < maxBackMessages {
		msgs, err := messagesFrom(db, t, session, `rowid < ? ORDER BY rowid DESC LIMIT ?`, first, maxMessages)
		if err != nil {
			return nil, 0, 0, false, err
		}
		if len(msgs) == 0 {
			break
		}
		// msgs run newest first; the page keeps the record's order.
		for _, m := range msgs {
			es, err := messageEntries(db, t, m)
			if err != nil {
				return nil, 0, 0, false, err
			}
			out = append(es, out...)
			budget.Add(es)
			first = m.rowid
			scanned++
			if budget.Full(len(out)) {
				break
			}
		}
	}
	return out, first, end, first <= oldest, nil
}

func firstRow(db *sql.DB, t tables, session string) int64 {
	var r sql.NullInt64
	_ = db.QueryRow(`SELECT MIN(rowid) FROM `+t.msg+` WHERE session_id = ?`, session).Scan(&r)
	return r.Int64
}

func messagesFrom(db *sql.DB, t tables, session, where string, args ...any) ([]rowMessage, error) {
	// The bounds are the caller's; the session comes first.
	typeCol := `''`
	if t.v2 {
		typeCol = `type`
	}
	rows, err := db.Query(`SELECT rowid, id, data, `+typeCol+` FROM `+t.msg+` WHERE session_id = ? AND `+where, append([]any{session}, args...)...) //nolint:gosec // G202: where and the table name are fixed fragments of this package; every value goes through args
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []rowMessage
	for rows.Next() {
		var m rowMessage
		if err := rows.Scan(&m.rowid, &m.id, &m.data, &m.typ); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// refusedCall is whether OpenCode turned a call down for the shape of its arguments, as it does a weak model's. A
// question refused so was never asked: it shows as any failed tool, its error behind it.
func refusedCall(failure string) bool {
	return strings.HasPrefix(failure, "Invalid arguments for tool") || strings.Contains(failure, "tool was called with invalid arguments")
}

// messageEntries is what one message shows: its text parts, and for an assistant its tool calls with their results.
func messageEntries(db *sql.DB, t tables, m rowMessage) ([]*agentmeshv1.TranscriptEntry, error) {
	if t.v2 {
		return messageEntriesV2(db, m)
	}
	var msg chatMessage
	if json.Unmarshal([]byte(m.data), &msg) != nil || (msg.Role != "user" && msg.Role != "assistant") {
		return nil, nil
	}
	rows, err := db.Query(`SELECT id, time_created, data FROM part WHERE message_id = ? ORDER BY rowid ASC`, m.id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*agentmeshv1.TranscriptEntry
	for rows.Next() {
		var id, raw string
		var created int64
		if err := rows.Scan(&id, &created, &raw); err != nil {
			return nil, err
		}
		var p chatPart
		if json.Unmarshal([]byte(raw), &p) != nil {
			continue
		}
		at := timestamppb.New(time.UnixMilli(created))
		add := func(i int, e *agentmeshv1.TranscriptEntry) {
			e.Id, e.Time, e.Offset = fmt.Sprintf("%s:%d", id, i), at, m.rowid
			transcript.CutEntry(e)
			out = append(out, e)
		}
		switch {
		case p.Type == "compaction": // the CLI's own compaction marker (on a user message)
			add(0, &agentmeshv1.TranscriptEntry{Kind: agentmeshv1.TranscriptKind_TRANSCRIPT_KIND_EVENT, Text: transcript.CompactedText})
		case p.Type == "text" && !p.Synthetic && !p.Ignored && strings.TrimSpace(p.Text) != "":
			switch {
			case msg.Role == "assistant":
				add(0, &agentmeshv1.TranscriptEntry{Kind: agentmeshv1.TranscriptKind_TRANSCRIPT_KIND_ASSISTANT, Text: p.Text})
			case strings.HasPrefix(strings.TrimSpace(p.Text), transcript.DoorbellMark):
				line, _, _ := strings.Cut(strings.TrimSpace(p.Text), "\n")
				add(0, &agentmeshv1.TranscriptEntry{Kind: agentmeshv1.TranscriptKind_TRANSCRIPT_KIND_MESH, Text: line})
			default:
				add(0, &agentmeshv1.TranscriptEntry{Kind: agentmeshv1.TranscriptKind_TRANSCRIPT_KIND_USER, Text: strings.TrimSpace(p.Text)})
			}
		case p.Type == "tool" && msg.Role == "assistant":
			e := &agentmeshv1.TranscriptEntry{Kind: agentmeshv1.TranscriptKind_TRANSCRIPT_KIND_TOOL_CALL, Tool: p.Tool, ToolInput: transcript.Summarize(p.State.Input), ToolUseId: p.CallID}
			if p.Tool == ToolQuestion && !refusedCall(p.State.Error) {
				e.Questions = ParseQuestions(p.State.Input)
			}
			add(0, e)
			switch p.State.Status {
			case "completed":
				add(1, &agentmeshv1.TranscriptEntry{Kind: agentmeshv1.TranscriptKind_TRANSCRIPT_KIND_TOOL_RESULT, Text: p.State.Output, ToolUseId: p.CallID})
			case "error":
				add(1, &agentmeshv1.TranscriptEntry{Kind: agentmeshv1.TranscriptKind_TRANSCRIPT_KIND_TOOL_RESULT, Text: p.State.Error, ToolUseId: p.CallID, IsError: true})
			}
		}
	}
	return out, rows.Err()
}

// messageEntriesV2 is messageEntries for a V2 message: a user message holds its text in the message itself (it has no
// parts); an assistant message's parts are `session_part` rows, a tool's name in `name` and its result in
// `state.content`.
func messageEntriesV2(db *sql.DB, m rowMessage) ([]*agentmeshv1.TranscriptEntry, error) {
	switch m.typ {
	case "user":
		var msg v2Message
		if json.Unmarshal([]byte(m.data), &msg) != nil || strings.TrimSpace(msg.Text) == "" {
			return nil, nil
		}
		at := timestamppb.New(time.UnixMilli(msg.Time.Created))
		e := &agentmeshv1.TranscriptEntry{Id: ordinalID(m.id, 0), Time: at, Offset: m.rowid}
		if text := strings.TrimSpace(msg.Text); strings.HasPrefix(text, transcript.DoorbellMark) {
			line, _, _ := strings.Cut(text, "\n")
			e.Kind, e.Text = agentmeshv1.TranscriptKind_TRANSCRIPT_KIND_MESH, line
		} else {
			e.Kind, e.Text = agentmeshv1.TranscriptKind_TRANSCRIPT_KIND_USER, text
		}
		transcript.CutEntry(e)
		return []*agentmeshv1.TranscriptEntry{e}, nil
	case "assistant":
	default:
		return nil, nil
	}
	rows, err := db.Query(`SELECT ordinal, time_created, data FROM session_part WHERE message_id = ? ORDER BY ordinal ASC`, m.id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*agentmeshv1.TranscriptEntry
	for rows.Next() {
		var ordinal, created int64
		var raw string
		if err := rows.Scan(&ordinal, &created, &raw); err != nil {
			return nil, err
		}
		var p v2Part
		if json.Unmarshal([]byte(raw), &p) != nil {
			continue
		}
		at := timestamppb.New(time.UnixMilli(created))
		id := ordinalID(m.id, ordinal)
		add := func(suffix string, e *agentmeshv1.TranscriptEntry) {
			e.Id, e.Time, e.Offset = id+suffix, at, m.rowid
			transcript.CutEntry(e)
			out = append(out, e)
		}
		switch {
		case p.Type == "text" && strings.TrimSpace(p.Text) != "":
			add("", &agentmeshv1.TranscriptEntry{Kind: agentmeshv1.TranscriptKind_TRANSCRIPT_KIND_ASSISTANT, Text: p.Text})
		case p.Type == "tool":
			callID := id
			e := &agentmeshv1.TranscriptEntry{Kind: agentmeshv1.TranscriptKind_TRANSCRIPT_KIND_TOOL_CALL, Tool: p.Name, ToolInput: transcript.Summarize(p.State.Input), ToolUseId: callID}
			if p.Name == ToolQuestion && !refusedCall(p.error()) {
				e.Questions = ParseQuestions(p.State.Input)
			}
			add(":call", e)
			switch p.State.Status {
			case "completed":
				add(":result", &agentmeshv1.TranscriptEntry{Kind: agentmeshv1.TranscriptKind_TRANSCRIPT_KIND_TOOL_RESULT, Text: p.output(), ToolUseId: callID})
			case "error":
				add(":result", &agentmeshv1.TranscriptEntry{Kind: agentmeshv1.TranscriptKind_TRANSCRIPT_KIND_TOOL_RESULT, Text: p.error(), ToolUseId: callID, IsError: true})
			}
		}
	}
	return out, rows.Err()
}
