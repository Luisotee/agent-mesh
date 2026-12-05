package opencode

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
	agentmeshv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

// defaultCacheTTL is the prompt-cache lifetime assumed for OpenCode providers (5 minutes, matching Anthropic/DeepSeek
// API caches) when measuring whether a root conversation's cache has gone cold.
const defaultCacheTTL = 5 * time.Minute

type measureTokens struct {
	Input int64 `json:"input"`
	Cache struct {
		Read  int64 `json:"read"`
		Write int64 `json:"write"`
	} `json:"cache"`
}

type measureMessage struct {
	Role string `json:"role"`
	Time struct {
		Created   int64 `json:"created"`
		Completed int64 `json:"completed"`
	} `json:"time"`
	Tokens *measureTokens `json:"tokens"`
}

// MeasureContext reads an OpenCode conversation's latest prompt size (input + cache read + cache write) and last
// assistant write time from `opencode.db` (both V1 and V2 schemas).
func (a *Adapter) MeasureContext(_ context.Context, req *connect.Request[adapterv1.MeasureContextRequest]) (*connect.Response[adapterv1.MeasureContextResponse], error) {
	m := req.Msg
	dbPath := a.DBPath(m.Env)
	// Transcript is left empty: opencode.db is a shared binary SQLite database holding every host session, not a
	// per-session readable file to hand to `mesh brief`.
	out := &agentmeshv1.ContextUsage{TtlSeconds: int32(defaultCacheTTL / time.Second)}
	if m.SessionId == "" || dbPath == "" {
		return connect.NewResponse(&adapterv1.MeasureContextResponse{Usage: out}), nil
	}
	db, err := openDB(dbPath)
	if err != nil {
		return connect.NewResponse(&adapterv1.MeasureContextResponse{Usage: out}), nil
	}
	defer db.Close()
	if tokens, writtenAt, ok := measureSessionDB(db, m.SessionId); ok {
		out.Measured, out.Tokens = true, tokens
		if !writtenAt.IsZero() {
			out.WrittenAt = timestamppb.New(writtenAt)
			out.Cold = time.Since(writtenAt) > defaultCacheTTL
		}
	}
	return connect.NewResponse(&adapterv1.MeasureContextResponse{Usage: out}), nil
}

func measureSessionDB(db *sql.DB, sessionID string) (int64, time.Time, bool) {
	v2 := sessionInV2(db, sessionID)
	query := `SELECT data, time_created, time_updated FROM message WHERE session_id = ? ORDER BY time_created DESC, rowid DESC`
	if v2 {
		query = `SELECT data, time_created, time_updated FROM session_message WHERE session_id = ? AND type = 'assistant' ORDER BY time_created DESC, rowid DESC`
	}
	rows, err := db.Query(query, sessionID)
	if err != nil {
		return 0, time.Time{}, false
	}
	defer rows.Close()
	for rows.Next() {
		var raw string
		var rowCreated, rowUpdated int64
		if rows.Scan(&raw, &rowCreated, &rowUpdated) != nil {
			continue
		}
		var msg measureMessage
		if json.Unmarshal([]byte(raw), &msg) != nil || msg.Tokens == nil {
			continue
		}
		if !v2 && msg.Role != "assistant" {
			continue
		}
		n := msg.Tokens.Input + msg.Tokens.Cache.Read + msg.Tokens.Cache.Write
		if n <= 0 {
			continue
		}
		ms := max(msg.Time.Completed, msg.Time.Created, rowUpdated, rowCreated)
		var writtenAt time.Time
		if ms > 0 {
			writtenAt = time.UnixMilli(ms)
		}
		return n, writtenAt, true
	}
	return 0, time.Time{}, false
}
