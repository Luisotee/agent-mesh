package opencode

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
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
	Type         string `json:"type"`
	Message      string `json:"message"`
	Status       int    `json:"status"`
	RetryAfterMs int64  `json:"retryAfterMs"`
	Response     struct {
		Body string `json:"body"`
	} `json:"response"`
}

// classify reads a V2 error as the V1 classifier does: a usage or availability limit, a 429, or a plain error. For a
// reply on an added account's provider (`onAccount`), a 400 with no body is a refusal of the account too.
func (e *v2Error) classify(msgID string, onAccount bool) (LimitHit, bool) {
	msg := e.Message
	if onAccount && e.Status == 400 && e.Response.Body == "" {
		msg = refusedPhrase
	}
	return ClassifyReplyErrorAfter(msgID, e.Type, msg, e.Response.Body, e.Status, time.Duration(e.RetryAfterMs)*time.Millisecond)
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
		onAccount        bool // the latest reply ran on an added account's alias provider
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
			onAccount = m.Model.ProviderID == accountProviderAlias || m.Model.ProviderID == ZenAccountProviderAlias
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
			if hit, ok := last.Error.classify(lastID, onAccount); ok {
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

// freeTokensSinceV2 is FreeTokensSince's V2 scan: one pass over the provider's assistant replies since `since`,
// summing only the models in `ids` (the zero-cost free ones).
func freeTokensSinceV2(db *sql.DB, provider string, ids map[string]bool, since time.Time) int64 {
	rows, err := db.Query(`SELECT data FROM session_message WHERE type = 'assistant' AND time_created >= ?
		AND json_extract(data, '$.model.providerID') = ?`, since.UnixMilli(), provider)
	if err != nil {
		return 0
	}
	defer rows.Close()
	var total int64
	for rows.Next() {
		var raw string
		var m v2Message
		if rows.Scan(&raw) != nil || json.Unmarshal([]byte(raw), &m) != nil || m.Tokens == nil || !ids[m.Model.ID] {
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

// ErrNoSchema is a source database with nothing to seed a mesh database from: no session table, or no migration
// journal. OpenCode then bootstraps the mesh file itself on its first launch (schema, the 1.x `auth.json` import, the
// journal), and the credentials are copied at the next launch.
var ErrNoSchema = errors.New("the OpenCode database has no session schema to seed from")

// SeedV2DB writes `dst` as a schema-only copy of `src`: every table, index, trigger and view in creation order, then
// the migration journal. OpenCode's `apply()` accepts such a database as its own (the session tables select
// `applyOnly()`, whose journal skips every migration already listed), so it needs no whole-database copy and starts in
// milliseconds whatever the user's own database holds. Credentials are copied last (CopyMissingCredentials), and a
// session, message or part is never read.
func SeedV2DB(src, dst string) error {
	if src == "" || dst == "" {
		return ErrNoSchema
	}
	srcDB, err := openDB(src)
	if err != nil {
		return err
	}
	defer srcDB.Close()
	tx, err := srcDB.Begin()
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	var n int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name IN ('session', 'session_v2')`).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return ErrNoSchema
	}
	var schema []string
	rows, err := tx.Query(`SELECT sql FROM sqlite_master WHERE sql IS NOT NULL AND name NOT LIKE 'sqlite_%' ORDER BY rowid`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var stmt string
		if err := rows.Scan(&stmt); err != nil {
			rows.Close()
			return err
		}
		if strings.TrimSpace(stmt) != "" {
			schema = append(schema, stmt)
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	if len(schema) == 0 {
		return ErrNoSchema
	}
	if err := tx.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'migration'`).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return ErrNoSchema
	}
	type journalRow struct{ id, at any }
	var journal []journalRow
	jrows, err := tx.Query(`SELECT id, time_completed FROM migration`)
	if err != nil {
		return err
	}
	for jrows.Next() {
		var m journalRow
		if err := jrows.Scan(&m.id, &m.at); err != nil {
			jrows.Close()
			return err
		}
		journal = append(journal, m)
	}
	err = jrows.Err()
	jrows.Close()
	if err != nil {
		return err
	}
	if len(journal) == 0 {
		return ErrNoSchema
	}

	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	// A seed killed before its rename leaves a temp file behind: a minute is longer than any seed takes.
	if stale, _ := filepath.Glob(dst + ".tmp-*"); len(stale) > 0 {
		for _, p := range stale {
			if st, serr := os.Stat(p); serr == nil && time.Since(st.ModTime()) > time.Minute {
				_ = os.Remove(p)
			}
		}
	}
	tmp := dst + ".tmp-" + strconv.Itoa(os.Getpid())
	_ = os.Remove(tmp)
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	tdb, err := sql.Open("sqlite", "file:"+sqliteFileURI(tmp)+"?_pragma=busy_timeout(5000)")
	if err != nil {
		return err
	}
	discard := func() {
		_ = tdb.Close()
		_ = os.Remove(tmp)
	}
	for _, stmt := range schema {
		if _, err := tdb.Exec(stmt); err != nil {
			// A virtual table (FTS5 and the like) creates its shadow tables itself, and their own CREATE statements are
			// in `sqlite_master` too: replaying one is already done, never a failure.
			if strings.Contains(err.Error(), "already exists") {
				continue
			}
			discard()
			return fmt.Errorf("replaying the schema: %w", err)
		}
	}
	for _, m := range journal {
		if _, err := tdb.Exec(`INSERT OR IGNORE INTO migration (id, time_completed) VALUES (?, ?)`, m.id, m.at); err != nil {
			discard()
			return fmt.Errorf("copying the migration journal: %w", err)
		}
	}
	if err := tdb.Close(); err != nil {
		discard()
		return err
	}
	if _, err := CopyMissingCredentials(src, tmp); err != nil {
		discard()
		return err
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		discard()
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		discard()
		return err
	}
	return nil
}

// CopyMissingCredentials copies the `credential` rows `dst` lacks from `src`, and touches nothing else: an id already
// there is left as it is, so a login made in the mesh database is never overwritten by the user's older row (and a
// per-account credential of the multi-account work stays). Both files stay the SQLite databases they are; the source is
// opened read-only and only the intersection of the two tables' columns is copied.
func CopyMissingCredentials(src, dst string) (int, error) {
	if src == "" || dst == "" {
		return 0, nil
	}
	for _, p := range []string{src, dst} {
		if _, err := os.Stat(p); err != nil {
			return 0, err
		}
	}
	db, err := sql.Open("sqlite", "file:"+sqliteFileURI(dst)+"?_pragma=busy_timeout(5000)")
	if err != nil {
		return 0, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1) // ATTACH lives on one connection: every statement below must take that one
	if _, err := db.Exec(`ATTACH DATABASE ? AS user`, "file:"+sqliteFileURI(src)+"?mode=ro"); err != nil {
		return 0, err
	}
	defer func() { _, _ = db.Exec(`DETACH DATABASE user`) }() // the connection closes below anyway
	dstCols, err := tableColumns(db, "main")
	if err != nil {
		return 0, err
	}
	srcCols, err := tableColumns(db, "user")
	if err != nil {
		return 0, err
	}
	cols := commonColumns(dstCols, srcCols)
	if len(cols) == 0 {
		return 0, nil // no `credential` table on one side: nothing to copy
	}
	quoted := make([]string, len(cols))
	for i, c := range cols {
		quoted[i] = `"` + strings.ReplaceAll(c, `"`, `""`) + `"`
	}
	list := strings.Join(quoted, ", ")
	//nolint:gosec // G202: `list` is the `credential` columns both tables have, each quoted (and any `"` doubled), never text from a caller.
	res, err := db.Exec(`INSERT OR IGNORE INTO main.credential (` + list + `) SELECT ` + list + ` FROM user.credential`)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// tableColumns is the columns of the `credential` table in `schema`, in order; none when the table is absent.
func tableColumns(db *sql.DB, schema string) ([]string, error) {
	//nolint:gosec // G202: `schema` is "main" or "user", this file's own literal from the one caller, never a caller's text.
	rows, err := db.Query(`SELECT name FROM pragma_table_info('credential', '` + schema + `') ORDER BY cid`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

// commonColumns is the names in both lists, in `a`'s order.
func commonColumns(a, b []string) []string {
	inB := make(map[string]bool, len(b))
	for _, c := range b {
		inB[c] = true
	}
	var out []string
	for _, c := range a {
		if inB[c] {
			out = append(out, c)
		}
	}
	return out
}

// sqliteFileURI escapes a path for a `file:` URI, as openDB does.
func sqliteFileURI(path string) string {
	return strings.NewReplacer("%", "%25", "?", "%3f", "#", "%23").Replace(filepath.Clean(path))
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
