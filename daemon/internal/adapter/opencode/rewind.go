package opencode

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/Luisotee/agent-mesh/daemon/internal/transcript"
)

// ErrNotAPrompt says a transcript entry is not one of a conversation's user prompts, so it can't be rewound to.
var ErrNotAPrompt = errors.New("that entry is not one of the conversation's prompts")

// ErrReverted says the conversation already has messages undone in OpenCode (a `/undo` staged and not yet committed by
// a new prompt). A second count from the database would include those messages and undo more than asked.
var ErrReverted = errors.New("the conversation has messages already undone in OpenCode")

// UndoPrompts maps a transcript entry to the user messages `/undo` takes back (the chosen prompt and every user message
// after it, oldest first) and that prompt's text. OpenCode's `/undo` reverts the latest user message and everything
// after it, so one call per returned message takes the conversation back to before the chosen prompt. 1.x undoes every
// user message, text or not (a compaction or an injected "continue" is a user message too); 2.x's picks the latest user
// message with text, so a blank one (an image alone) is reverted with the message before it and isn't listed. It reads
// the same database as the chat view; a conversation whose undo is already staged is refused (ErrReverted), and an
// entry that is not a visible user prompt is ErrNotAPrompt.
func UndoPrompts(dbPath, sessionID, entryID string) (undo []string, text string, err error) {
	db, err := openDB(dbPath)
	if err != nil {
		return nil, "", err
	}
	defer db.Close()
	if sessionID == "" {
		return nil, "", ErrNotAPrompt
	}
	t := tablesOf(db, sessionID)
	if reverted(db, t, sessionID) {
		return nil, "", ErrReverted
	}
	id, ordinal, ok := strings.Cut(entryID, ":")
	if !ok || id == "" || strings.Contains(id, ":") {
		// V2 part ids carry ":result" suffixes; a prompt's id is `<message or part id>:0`.
		return nil, "", ErrNotAPrompt
	}
	if ordinal != "0" {
		return nil, "", ErrNotAPrompt
	}
	if t.v2 {
		return undoPromptsV2(db, t, sessionID, id)
	}
	return undoPromptsV1(db, sessionID, id)
}

// RevertBoundary is the id of the message a staged undo hides, "" when the conversation has no staged undo. It is how
// the daemon sees that an `/undo` it typed took effect: OpenCode sets the boundary to the user message it just reverted.
func RevertBoundary(dbPath, sessionID string) string {
	if sessionID == "" {
		return ""
	}
	db, err := openDB(dbPath)
	if err != nil {
		return ""
	}
	defer db.Close()
	return revertMessage(db, tablesOf(db, sessionID), sessionID)
}

// reverted reports whether the session has a staged undo (`revert` on its row).
func reverted(db *sql.DB, t tables, session string) bool {
	return revertMessage(db, t, session) != ""
}

// revertMessage is the id of the first message a staged undo hides, or "" when there is no staged undo. 1.x keeps it
// as `{"messageID":"msg_…"}`; the TUI hides that message and every one after it until a new prompt commits the undo.
func revertMessage(db *sql.DB, t tables, session string) string {
	table := "session"
	if t.v2 {
		table = "session_v2"
	}
	var raw sql.NullString
	if err := db.QueryRow(`SELECT revert FROM `+table+` WHERE id = ?`, session).Scan(&raw); err != nil {
		return ""
	}
	v := strings.TrimSpace(raw.String)
	if !raw.Valid || v == "" || v == "null" {
		return ""
	}
	var r struct {
		MessageID string `json:"messageID"`
	}
	if json.Unmarshal([]byte(v), &r) == nil && r.MessageID != "" {
		return r.MessageID
	}
	return strings.Trim(v, `"`)
}

// undoPromptsV1 is UndoPrompts for a 1.x conversation: the entry's part names its message, and the messages to undo are
// the user messages from that message's rowid on.
func undoPromptsV1(db *sql.DB, session, partID string) (undo []string, text string, err error) {
	var messageID, partRaw string
	if err := db.QueryRow(`SELECT message_id, data FROM part WHERE id = ?`, partID).Scan(&messageID, &partRaw); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, "", ErrNotAPrompt
		}
		return nil, "", err
	}
	var p chatPart
	if json.Unmarshal([]byte(partRaw), &p) != nil || p.Type != "text" || p.Synthetic || p.Ignored || strings.TrimSpace(p.Text) == "" {
		return nil, "", ErrNotAPrompt
	}
	var row int64
	var msgRaw string
	if err := db.QueryRow(`SELECT rowid, data FROM message WHERE id = ? AND session_id = ?`, messageID, session).Scan(&row, &msgRaw); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, "", ErrNotAPrompt
		}
		return nil, "", err
	}
	var msg chatMessage
	if json.Unmarshal([]byte(msgRaw), &msg) != nil || msg.Role != "user" {
		return nil, "", ErrNotAPrompt
	}
	text = strings.TrimSpace(p.Text)
	if strings.HasPrefix(text, transcript.DoorbellMark) {
		return nil, "", ErrNotAPrompt
	}
	undo, err = v1UserMessages(db, session, row)
	if err != nil {
		return nil, "", err
	}
	return undo, text, nil
}

// v1UserMessages is the ids of the conversation's user messages at or after `row`, oldest first. `/undo` reverts the
// latest user message and everything after it, text or not (an attachment alone, a compaction or an injected continue
// is a message too), so each one is taken back by one call.
func v1UserMessages(db *sql.DB, session string, row int64) ([]string, error) {
	rows, err := db.Query(`SELECT id, data FROM message WHERE session_id = ? AND rowid >= ? ORDER BY rowid`, session, row)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id, msgRaw string
		if err := rows.Scan(&id, &msgRaw); err != nil {
			return nil, err
		}
		var msg chatMessage
		if json.Unmarshal([]byte(msgRaw), &msg) != nil || msg.Role != "user" {
			continue
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// undoPromptsV2 is UndoPrompts for a 2.x conversation: the entry id is the user message's id, and the messages to undo
// are the user messages with text from that message's rowid on. 2.x's `/undo` picks the last `user` message whose text
// isn't blank, so a user message without text (an image alone) is reverted together with the one before it, not on its
// own, and counting it would wait for an undo that never comes.
func undoPromptsV2(db *sql.DB, t tables, session, messageID string) (undo []string, text string, err error) {
	var row int64
	var raw string
	err = db.QueryRow(`SELECT rowid, data FROM `+t.msg+` WHERE id = ? AND session_id = ? AND type = 'user'`, messageID, session).Scan(&row, &raw)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, "", ErrNotAPrompt
		}
		return nil, "", err
	}
	var msg v2Message
	if json.Unmarshal([]byte(raw), &msg) != nil || strings.TrimSpace(msg.Text) == "" {
		return nil, "", ErrNotAPrompt
	}
	text = strings.TrimSpace(msg.Text)
	if strings.HasPrefix(text, transcript.DoorbellMark) {
		return nil, "", ErrNotAPrompt
	}
	rows, err := db.Query(`SELECT id, data FROM `+t.msg+` WHERE session_id = ? AND rowid >= ? AND type = 'user' ORDER BY rowid`, session, row) //nolint:gosec // G202: t.msg is one of two fixed table names (transcript.go), every value goes through ?
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	for rows.Next() {
		var id, v2Raw string
		if err := rows.Scan(&id, &v2Raw); err != nil {
			return nil, "", err
		}
		var m v2Message
		if json.Unmarshal([]byte(v2Raw), &m) != nil || strings.TrimSpace(m.Text) == "" {
			continue
		}
		undo = append(undo, id)
	}
	return undo, text, rows.Err()
}
