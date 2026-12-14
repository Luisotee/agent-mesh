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
	"github.com/Luisotee/agent-mesh/daemon/internal/client"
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

// PlanCompact is a one-off headless `opencode run --session <id>` turn whose only job is `/compact <focus>`
// (the session's own compaction command; the server's POST /api/session/{id}/compact endpoint has no daemon
// server to post to here, so the run turn is the headless path that works for both lines). A failed turn is
// safe: the daemon records it and the agent goes on as it was.
func (a *Adapter) PlanCompact(_ context.Context, req *connect.Request[adapterv1.PlanCompactRequest]) (*connect.Response[adapterv1.PlanCompactResponse], error) {
	m := req.Msg
	if m.SessionId == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("no conversation to compact"))
	}
	bin := m.Binary
	if bin == "" {
		bin = "opencode"
	}
	prompt := "/compact"
	if strings.TrimSpace(m.Focus) != "" {
		prompt += " " + m.Focus
	}
	argv := []string{bin, "run", "--session", m.SessionId}
	if m.Model != "" {
		argv = append(argv, "--model", m.Model)
	}
	argv = append(argv, prompt)
	env := map[string]string{}
	for k, v := range m.Env {
		env[k] = v
	}
	for k := range env {
		if strings.HasPrefix(k, "AGENT_MESH_") && k != client.NoGuidanceEnv && k != "AGENT_MESH_PLUGIN_DIRS" {
			delete(env, k) // keep the no-guidance guard and the mesh plugin (the fence) for this turn
		}
	}
	if len(m.DenyTools) > 0 { // a read-only agent's compaction turn keeps its fence
		if perm, perr := PermissionJSON(m.Cwd, m.Cwd, "", false); perr == nil {
			env["OPENCODE_PERMISSION"] = perm
		}
	}
	return connect.NewResponse(&adapterv1.PlanCompactResponse{Argv: argv, Env: env}), nil
}
