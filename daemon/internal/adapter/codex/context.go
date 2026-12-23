package codex

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
	agentmeshv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/client"
)

// Context measurement (from docs, unverified live – no `codex` on the writing host): Codex's rollout file
// carries `event_msg` lines of type `token_count` whose payload holds the last call's usage
// (`info.last_token_usage`, falling back to `info.total_token_usage`). The last such line is the prompt size
// of the latest call. If no token_count line is found the conversation is reported unmeasured, never guessed.

type tokenUsage struct {
	InputTokens       int64 `json:"input_tokens"`
	CachedInputTokens int64 `json:"cached_input_tokens"`
	TotalTokens       int64 `json:"total_tokens"`
}

func (u tokenUsage) promptSize() int64 {
	if u.InputTokens > 0 {
		return u.InputTokens
	}
	return u.TotalTokens
}

type tokenCountPayload struct {
	Type string `json:"type"`
	Info *struct {
		LastTokenUsage     tokenUsage `json:"last_token_usage"`
		TotalTokenUsage    tokenUsage `json:"total_token_usage"`
		ModelContextWindow int64      `json:"model_context_window"`
	} `json:"info"`
	// Some shapes carry the usage directly on the payload.
	LastTokenUsage  tokenUsage `json:"last_token_usage"`
	TotalTokenUsage tokenUsage `json:"total_token_usage"`
	InputTokens     int64      `json:"input_tokens"`
	TotalTokens     int64      `json:"total_tokens"`
}

func (p tokenCountPayload) size() int64 {
	var u tokenUsage
	switch {
	case p.Info != nil && p.Info.LastTokenUsage.promptSize() > 0:
		u = p.Info.LastTokenUsage
	case p.Info != nil && p.Info.TotalTokenUsage.promptSize() > 0:
		u = p.Info.TotalTokenUsage
	case p.LastTokenUsage.promptSize() > 0:
		u = p.LastTokenUsage
	case p.TotalTokenUsage.promptSize() > 0:
		u = p.TotalTokenUsage
	case p.InputTokens > 0:
		return p.InputTokens
	default:
		return p.TotalTokens
	}
	return u.promptSize()
}

// Window is the context window a session's record names, 0 when it names none.
func Window(env map[string]string, sessionID string) int64 {
	_, window, _ := rolloutTokens(SessionFile(env, sessionID))
	return window
}

// rolloutTokens reads the tail of a rollout file for its last token_count: the size, and the window if it names one.
func rolloutTokens(path string) (tokens, window int64, ok bool) {
	f, err := os.Open(path)
	if err != nil {
		return 0, 0, false
	}
	defer f.Close()
	// Keep only the last few MB: token_count lines are frequent, so the newest is near the end.
	const tailBytes = 8 << 20
	var start int64
	if st, err := f.Stat(); err == nil && st.Size() > tailBytes {
		start = st.Size() - tailBytes
		if _, err := f.Seek(start, 0); err != nil {
			return 0, 0, false
		}
	}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 256<<10), 8<<20)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var rl rolloutLine
		if json.Unmarshal(line, &rl) != nil || rl.Type != "event_msg" {
			continue
		}
		var p tokenCountPayload
		if json.Unmarshal(rl.Payload, &p) != nil || p.Type != "token_count" {
			continue
		}
		if p.Info != nil && p.Info.ModelContextWindow > 0 {
			window = p.Info.ModelContextWindow
		}
		if n := p.size(); n > 0 {
			tokens, ok = n, true
		}
	}
	if sc.Err() != nil {
		return 0, 0, false // an oversized line ended the scan: unmeasured, never a stale guess
	}
	return tokens, window, ok
}

// MeasureContext reads a session's size from its rollout's last token_count line.
func (a *Adapter) MeasureContext(_ context.Context, req *connect.Request[adapterv1.MeasureContextRequest]) (*connect.Response[adapterv1.MeasureContextResponse], error) {
	m := req.Msg
	path := SessionFile(m.Env, m.SessionId)
	out := &agentmeshv1.ContextUsage{Transcript: path}
	if path != "" {
		if tokens, _, ok := rolloutTokens(path); ok {
			out.Measured, out.Tokens = true, tokens
			if st, err := os.Stat(path); err == nil {
				out.WrittenAt = timestamppb.New(st.ModTime())
			}
		}
	}
	return connect.NewResponse(&adapterv1.MeasureContextResponse{Usage: out}), nil
}

// PlanCompact is a one-off headless `codex exec resume <id>` turn whose only job is `/compact <focus>`
// (from docs, unverified live). A failed turn is safe: the daemon records it and the agent goes on as it was.
func (a *Adapter) PlanCompact(_ context.Context, req *connect.Request[adapterv1.PlanCompactRequest]) (*connect.Response[adapterv1.PlanCompactResponse], error) {
	m := req.Msg
	if m.SessionId == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("no conversation to compact"))
	}
	bin := m.Binary
	if bin == "" {
		bin = "codex"
	}
	prompt := "/compact"
	if strings.TrimSpace(m.Focus) != "" {
		prompt += " " + m.Focus
	}
	// Every compaction turn is pinned to the read-only sandbox, whatever the agent's role: `/compact` needs no
	// tool, so the turn never runs with the session's ordinary write access (from docs, unverified live).
	env := map[string]string{}
	for k, v := range m.Env {
		env[k] = v
	}
	local, model := localArgs(env, m.Model)
	argv := append(append(append([]string{bin, "exec"}, local...), modelArgs(model, m.Effort)...), "--sandbox", "read-only")
	argv = append(argv, "resume", m.SessionId, prompt)
	for k := range env {
		if strings.HasPrefix(k, "AGENT_MESH_") && k != client.NoGuidanceEnv && k != client.NoDeviceEnv {
			delete(env, k) // keep the no-guidance guard: this turn must not take the user's guidance
		}
	}
	return connect.NewResponse(&adapterv1.PlanCompactResponse{Argv: argv, Env: env}), nil
}
