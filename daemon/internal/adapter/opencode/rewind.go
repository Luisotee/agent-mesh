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

// UndoPrompts maps a transcript entry to the number of `/undo` commands that take the conversation back to before the
// prompt it is, and that prompt's text. OpenCode's undo reverts the latest user message and everything after it, so the
// count is the user prompts from the chosen one to the end. It reads the same database as the chat view; a conversation
// whose undo is already staged is refused (ErrReverted), and an entry that is not a visible user prompt is
// ErrNotAPrompt.
func UndoPrompts(dbPath, sessionID, entryID string) (steps int, text string, err error) {
	db, err := openDB(dbPath)
	if err != nil {
		return 0, "", err
	}
	defer db.Close()
	if sessionID == "" {
		return 0, "", ErrNotAPrompt
	}
	t := tablesOf(db, sessionID)
	if reverted(db, t, sessionID) {
		return 0, "", ErrReverted
	}
	id, ordinal, ok := strings.Cut(entryID, ":")
	if !ok || id == "" || strings.Contains(id, ":") {
		// V2 part ids carry ":result" suffixes; a prompt's id is `<message or part id>:0`.
		return 0, "", ErrNotAPrompt
	}
	if ordinal != "0" {
		return 0, "", ErrNotAPrompt
	}
	if t.v2 {
		return undoPromptsV2(db, t, sessionID, id)
	}
	return undoPromptsV1(db, sessionID, id)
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

// undoPromptsV1 is UndoPrompts for a 1.x conversation: the entry's part names its message, and the prompts are the
// user messages with a visible text part from that message's rowid on.
func undoPromptsV1(db *sql.DB, session, partID string) (steps int, text string, err error) {
	var messageID, partRaw string
	if err := db.QueryRow(`SELECT message_id, data FROM part WHERE id = ?`, partID).Scan(&messageID, &partRaw); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, "", ErrNotAPrompt
		}
		return 0, "", err
	}
	var p chatPart
	if json.Unmarshal([]byte(partRaw), &p) != nil || p.Type != "text" || p.Synthetic || p.Ignored || strings.TrimSpace(p.Text) == "" {
		return 0, "", ErrNotAPrompt
	}
	var row int64
	var msgRaw string
	if err := db.QueryRow(`SELECT rowid, data FROM message WHERE id = ? AND session_id = ?`, messageID, session).Scan(&row, &msgRaw); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, "", ErrNotAPrompt
		}
		return 0, "", err
	}
	var msg chatMessage
	if json.Unmarshal([]byte(msgRaw), &msg) != nil || msg.Role != "user" {
		return 0, "", ErrNotAPrompt
	}
	text = strings.TrimSpace(p.Text)
	if strings.HasPrefix(text, transcript.DoorbellMark) {
		return 0, "", ErrNotAPrompt
	}
	steps, err = countV1Prompts(db, session, row)
	if err != nil {
		return 0, "", err
	}
	return steps, text, nil
}

// countV1Prompts counts the conversation's user prompts (a user message with a visible text part) at or after `row`.
func countV1Prompts(db *sql.DB, session string, row int64) (int, error) {
	rows, err := db.Query(`SELECT m.id, m.data, p.data FROM message m JOIN part p ON p.message_id = m.id
		WHERE m.session_id = ? AND m.rowid >= ? ORDER BY m.rowid, p.rowid`, session, row)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	seen := map[string]bool{}
	n := 0
	for rows.Next() {
		var id, msgRaw, partRaw string
		if err := rows.Scan(&id, &msgRaw, &partRaw); err != nil {
			return 0, err
		}
		if seen[id] {
			continue
		}
		var msg chatMessage
		var p chatPart
		if json.Unmarshal([]byte(msgRaw), &msg) != nil || msg.Role != "user" {
			continue
		}
		if json.Unmarshal([]byte(partRaw), &p) != nil || p.Type != "text" || p.Synthetic || p.Ignored || strings.TrimSpace(p.Text) == "" {
			continue
		}
		seen[id] = true
		n++
	}
	return n, rows.Err()
}

// undoPromptsV2 is UndoPrompts for a 2.x conversation: the entry id is the user message's id, and the prompts are the
// `user` messages with text from that message's rowid on.
func undoPromptsV2(db *sql.DB, t tables, session, messageID string) (steps int, text string, err error) {
	var row int64
	var raw string
	err = db.QueryRow(`SELECT rowid, data FROM `+t.msg+` WHERE id = ? AND session_id = ? AND type = 'user'`, messageID, session).Scan(&row, &raw)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, "", ErrNotAPrompt
		}
		return 0, "", err
	}
	var msg v2Message
	if json.Unmarshal([]byte(raw), &msg) != nil || strings.TrimSpace(msg.Text) == "" {
		return 0, "", ErrNotAPrompt
	}
	text = strings.TrimSpace(msg.Text)
	if strings.HasPrefix(text, transcript.DoorbellMark) {
		return 0, "", ErrNotAPrompt
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM `+t.msg+` WHERE session_id = ? AND rowid >= ? AND type = 'user'`, session, row).Scan(&n); err != nil {
		return 0, "", err
	}
	return n, text, nil
}
