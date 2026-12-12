package opencode

import (
	"database/sql"
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"time"
)

// OpenCode 2's database (`opencode.db`, same path as 1.x), read the same read-only way. The tables the V1 reader used
// (`session`, `message`, `part`) are replaced by an event-sourced record: `session_v2` (a session; its `time_busy`,
// `time_idle`, `idle_outcome`, `agent`, `model`, `cost` and token columns), `session_message` (one row per message, by
// `type`: `user`, `assistant`, `idle`, `model-switched`, …, its JSON in `data`) and `session_part` (an assistant
// message's parts, by `(message_id, ordinal)`; 2.4 and later, an older 2.x kept them in the message's `content`).
// A session's turn ends with an `idle` message whose `outcome` is `succeeded`, `interrupted` or `failed` (and its
// `error`, which names a usage limit as `provider.go-limit`). Which schema a file has is told by its tables, never by a
// version number, and a session by its own row (`sessionInV2`): a database can hold both.

// dbV2 reports whether the database is a 2.x one.
func dbV2(db *sql.DB) bool {
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'session_v2'`).Scan(&n); err != nil {
		return false
	}
	return n > 0
}

// sessionInV2 reports whether a session lives in the V2 tables. A database holds both lines' tables once OpenCode 2 has
// opened a 1.x one, so the file's schema can't say which line wrote a session: the session's own row does.
func sessionInV2(db *sql.DB, session string) bool {
	if session == "" || !dbV2(db) {
		return false
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM session_v2 WHERE id = ?`, session).Scan(&n); err != nil {
		return false
	}
	return n > 0
}

// v2Error is an error V2 stores on an assistant message and on the idle message that ends a failed turn.
type v2Error struct {
	Type     string `json:"type"`
	Message  string `json:"message"`
	Status   int    `json:"status"`
	Response struct {
		Body string `json:"body"`
	} `json:"response"`
}

// classify reads a V2 error as the V1 classifier does: a usage or availability limit, a 429, or a plain error.
func (e *v2Error) classify(msgID string) (LimitHit, bool) {
	return ClassifyReplyError(msgID, e.Type, e.Message, e.Response.Body, e.Status)
}

type v2Message struct {
	Time struct {
		Created   int64 `json:"created"`
		Completed int64 `json:"completed"`
	} `json:"time"`
	Text    string   `json:"text"`
	Outcome string   `json:"outcome"`
	Finish  string   `json:"finish"`
	Error   *v2Error `json:"error"`
	Model   struct {
		ID         string `json:"id"`
		ProviderID string `json:"providerID"`
	} `json:"model"`
	Cost   float64 `json:"cost"`
	Tokens *struct {
		Input     int64 `json:"input"`
		Output    int64 `json:"output"`
		Reasoning int64 `json:"reasoning"`
		Cache     struct {
			Read  int64 `json:"read"`
			Write int64 `json:"write"`
		} `json:"cache"`
	} `json:"tokens"`
}

func (m v2Message) model() string {
	if m.Model.ProviderID == "" || m.Model.ID == "" {
		return ""
	}
	return CanonicalModelRef(m.Model.ProviderID + "/" + m.Model.ID)
}

func lookupSessionV2(db *sql.DB, cwd string, notBefore time.Time) string {
	rows, err := db.Query(`SELECT id, directory, time_created FROM session_v2 WHERE parent_id IS NULL ORDER BY time_created DESC`)
	if err != nil {
		return ""
	}
	defer rows.Close()
	wantCwd := resolvePathIncludingMissing(cwd)
	minMs := int64(0)
	if !notBefore.IsZero() {
		minMs = notBefore.UnixMilli()
	}
	for rows.Next() {
		var id, dir string
		var created int64
		if err := rows.Scan(&id, &dir, &created); err != nil || id == "" {
			continue
		}
		if minMs > 0 && created < minMs {
			continue
		}
		if resolvePathIncludingMissing(dir) == wantCwd {
			return id
		}
	}
	return ""
}

// inspectSessionV2 is InspectSession's V2 reading. The newest of a session's user, assistant and idle messages since
// `since` says where the turn is: a user or assistant message with no `idle` after it is a turn that is running; an
// `idle` ends it (`succeeded` and `interrupted` are an end, `failed` carries the error).
func inspectSessionV2(db *sql.DB, sessionID, model string, sinceMs int64, out SessionInfo) (SessionInfo, error) {
	rows, err := db.Query(`SELECT id, type, data, time_created FROM session_message
		WHERE session_id = ? AND time_created >= ? AND type IN ('user', 'assistant', 'idle') ORDER BY time_created ASC, rowid ASC`, sessionID, sinceMs)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	var (
		lastID, lastType string
		last             v2Message
		lastAt           int64
		hasLast          bool
		lastAssistantID  string
	)
	for rows.Next() {
		var id, typ, raw string
		var createdMs int64
		if err := rows.Scan(&id, &typ, &raw, &createdMs); err != nil {
			continue
		}
		var m v2Message
		if json.Unmarshal([]byte(raw), &m) != nil {
			continue
		}
		if typ == "user" {
			out.LastUserID = id
		}
		if typ == "assistant" {
			lastAssistantID = id
			if mm := m.model(); mm != "" {
				out.ServedModel = mm
			}
			if mm := m.model(); model == "" || mm == "" || mm == model {
				out.HasModelReply = true
			}
		}
		lastID, lastType, last, lastAt, hasLast = id, typ, m, createdMs, true
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	if !hasLast {
		return out, nil
	}
	out.MessageID = lastID
	out.LastRole = lastType
	if lastType == "idle" {
		out.LastRole = "assistant" // the turn's end follows its reply
	}
	created := last.Time.Created
	if created == 0 {
		created = lastAt
	}
	if created > 0 {
		out.CreatedAt = time.UnixMilli(created)
	}
	if last.Time.Completed > 0 {
		out.CompletedAt = time.UnixMilli(last.Time.Completed)
	}
	switch lastType {
	case "idle":
		switch last.Outcome {
		case "failed":
			if last.Error == nil {
				out.Status = "error"
				out.ErrorText = "error"
				return out, nil
			}
			if hit, ok := last.Error.classify(lastID); ok {
				out.Status = "limited"
				out.LimitMessage = hit.Message
				out.ResetIn = hit.ResetIn
				out.IsRate = hit.IsRate
				out.Evidence = hit.Evidence
				return out, nil
			}
			out.Status = "error"
			out.ErrorText = firstLine(last.Error.Message)
			if out.ErrorText == "" {
				out.ErrorText = firstLine(last.Error.Type)
			}
			if out.ErrorText == "" {
				out.ErrorText = "error"
			}
		default: // succeeded, interrupted: the agent is waiting for its next prompt
			out.Status = "idle"
		}
	default: // user or assistant with no idle after it: the turn is running
		out.Status = "working"
		id := lastID
		if lastAssistantID != "" {
			id = lastAssistantID
		}
		out.UpdatedAt, out.ToolRunning = replyActivityV2(db, id, lastID)
	}
	return out, nil
}

// replyActivityV2 is when the open reply last changed (its message row, or the newest of its parts) and whether a tool
// call of it is still running. msgID is the newest assistant message, rowID the newest message of any kind.
func replyActivityV2(db *sql.DB, msgID, rowID string) (time.Time, bool) {
	var latest int64
	var ms sql.NullInt64
	if err := db.QueryRow(`SELECT time_updated FROM session_message WHERE id = ?`, rowID).Scan(&ms); err == nil && ms.Valid {
		latest = ms.Int64
	}
	if err := db.QueryRow(`SELECT time_updated FROM session_message WHERE id = ?`, msgID).Scan(&ms); err == nil && ms.Valid && ms.Int64 > latest {
		latest = ms.Int64
	}
	var pms sql.NullInt64
	if err := db.QueryRow(`SELECT MAX(time_updated) FROM session_part WHERE message_id = ?`, msgID).Scan(&pms); err == nil && pms.Valid && pms.Int64 > latest {
		latest = pms.Int64
	}
	running := false
	if rows, err := db.Query(`SELECT data FROM session_part WHERE message_id = ? AND type = 'tool'`, msgID); err == nil {
		defer rows.Close()
		for rows.Next() {
			var raw string
			if rows.Scan(&raw) != nil {
				continue
			}
			var p struct {
				State struct {
					Status string `json:"status"`
				} `json:"state"`
			}
			if json.Unmarshal([]byte(raw), &p) == nil && (p.State.Status == "running" || p.State.Status == "pending") {
				running = true
				break
			}
		}
	}
	if latest <= 0 {
		return time.Time{}, running
	}
	return time.UnixMilli(latest), running
}

func recentSessionsV2(db *sql.DB, sinceMs int64) []string {
	rows, err := db.Query(`SELECT id FROM session_v2 WHERE time_updated >= ? ORDER BY time_updated, id`, sinceMs)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil && id != "" {
			out = append(out, id)
		}
	}
	return out
}

// recentSessionMetasV2 is RecentSessionMetas for the 2.x tables.
func recentSessionMetasV2(db *sql.DB, sinceMs int64) []SessionMeta {
	rows, err := db.Query(`SELECT id, directory, parent_id FROM session_v2 WHERE time_updated >= ? ORDER BY time_updated, id`, sinceMs)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []SessionMeta
	for rows.Next() {
		var m SessionMeta
		var dir, parent sql.NullString
		if rows.Scan(&m.ID, &dir, &parent) != nil || m.ID == "" {
			continue
		}
		m.Directory, m.ParentID = dir.String, parent.String
		out = append(out, m)
	}
	return out
}

func modelTokensSinceV2(db *sql.DB, model string, since time.Time) int64 {
	// A launch on an added account records its own provider under the same model id: both refs are the same model.
	ref, alias := tokenRefs(model)
	rows, err := db.Query(`SELECT data FROM session_message WHERE type = 'assistant' AND time_created >= ?
		AND json_extract(data, '$.model.providerID') || '/' || json_extract(data, '$.model.id') IN (?, ?)`,
		since.UnixMilli(), ref, alias)
	if err != nil {
		return 0
	}
	defer rows.Close()
	var total int64
	for rows.Next() {
		var raw string
		var m v2Message
		if rows.Scan(&raw) != nil || json.Unmarshal([]byte(raw), &m) != nil || m.Tokens == nil {
			continue
		}
		total += m.Tokens.Input + m.Tokens.Cache.Write + m.Tokens.Output + m.Tokens.Reasoning
	}
	return total
}

func sessionCallsV2(db *sql.DB, session string) []SessionCall {
	rows, err := db.Query(`SELECT id, data FROM session_message WHERE session_id = ? AND type = 'assistant' ORDER BY time_created ASC, rowid ASC`, session)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var calls []SessionCall
	for rows.Next() {
		var id, raw string
		var m v2Message
		if rows.Scan(&id, &raw) != nil || json.Unmarshal([]byte(raw), &m) != nil || m.Time.Created <= 0 || m.Tokens == nil {
			continue
		}
		calls = append(calls, SessionCall{
			ID:     id,
			Time:   time.UnixMilli(m.Time.Created),
			Model:  m.model(),
			Input:  m.Tokens.Input,
			Write:  m.Tokens.Cache.Write,
			Read:   m.Tokens.Cache.Read,
			Output: m.Tokens.Output + m.Tokens.Reasoning,
			USD:    m.Cost,
		})
	}
	return calls
}

// v2Part is an assistant message's part as `session_part.data` stores it.
type v2Part struct {
	Type  string `json:"type"`
	Text  string `json:"text"`
	Name  string `json:"name"`
	State struct {
		Status  string          `json:"status"`
		Input   json.RawMessage `json:"input"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	} `json:"state"`
}

func (p v2Part) output() string {
	var parts []string
	for _, c := range p.State.Content {
		if c.Type == "text" && c.Text != "" {
			parts = append(parts, c.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func (p v2Part) error() string {
	if p.State.Error != nil {
		return p.State.Error.Message
	}
	return ""
}

// ordinalID is a part's id in the chat view: the message and its ordinal.
func ordinalID(messageID string, ordinal int64) string {
	return messageID + ":" + strconv.FormatInt(ordinal, 10)
}

// GoKeyFromDB is the opencode-go key of an OpenCode 2 install: 2.x keeps credentials in the database's `credential`
// table (`integration_id`, the JSON `value` `{"type":"key","key":…}`, `active`) rather than in 1.x's `auth.json`
// (OpenCode 2 imports that file on its first start, and may stop writing it). "" with an error when the database has no
// such table, no active key for the provider, or can't be read. The caller never logs or keeps the key.
func GoKeyFromDB(dbPath string) (string, error) {
	db, err := openDB(dbPath)
	if err != nil {
		return "", err
	}
	defer db.Close()
	if !dbV2(db) {
		return "", os.ErrNotExist
	}
	var raw string
	err = db.QueryRow(`SELECT value FROM credential WHERE integration_id IN ('opencode-go', 'opencode_go') AND COALESCE(active, 1) = 1
		ORDER BY active DESC, time_updated DESC LIMIT 1`).Scan(&raw)
	if err != nil {
		return "", err
	}
	var v struct {
		Type string `json:"type"`
		Key  string `json:"key"`
	}
	if json.Unmarshal([]byte(raw), &v) != nil || v.Key == "" {
		return "", os.ErrNotExist
	}
	return v.Key, nil
}
