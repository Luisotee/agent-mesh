package cursor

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

// Context measurement (from docs, unverified live – no `cursor-agent` on the writing host): Cursor's agent
// transcripts carry no documented token-count field. Lines are scanned for a `usage` object (or bare
// input/prompt/total token fields) and the last one found is the size; if none is present the conversation is
// reported unmeasured, never estimated from text length.

func usageSize(v any) int64 {
	m, ok := v.(map[string]any)
	if !ok {
		return 0
	}
	// Prefer the prompt size (input/prompt keys); total is input+output (or cumulative in some shapes), so it
	// is only a fallback when no prompt key is present.
	for _, k := range []string{"input_tokens", "inputTokens", "prompt_tokens", "promptTokens", "total_tokens", "totalTokens"} {
		if n, ok := m[k].(float64); ok && n > 0 {
			return int64(n)
		}
	}
	return 0
}

// transcriptTokens scans a transcript's tail for the last usage figure its lines carry.
func transcriptTokens(path string) (int64, bool) {
	f, err := os.Open(path)
	if err != nil {
		return 0, false
	}
	defer f.Close()
	const tailBytes = 8 << 20
	if st, err := f.Stat(); err == nil && st.Size() > tailBytes {
		if _, err := f.Seek(st.Size()-tailBytes, 0); err != nil {
			return 0, false
		}
	}
	var tokens int64
	var have bool
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 256<<10), 8<<20)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var obj map[string]any
		if json.Unmarshal(line, &obj) != nil {
			continue
		}
		if n := usageSize(obj); n > 0 {
			tokens, have = n, true
			continue
		}
		if n := usageSize(obj["usage"]); n > 0 {
			tokens, have = n, true
			continue
		}
		if msg, ok := obj["message"].(map[string]any); ok {
			if n := usageSize(msg["usage"]); n > 0 {
				tokens, have = n, true
			}
		}
	}
	if sc.Err() != nil {
		return 0, false // an oversized line ended the scan: unmeasured, never a stale guess
	}
	return tokens, have
}

// MeasureContext reads a conversation's size from usage figures in its transcript, when it carries any.
func (a *Adapter) MeasureContext(_ context.Context, req *connect.Request[adapterv1.MeasureContextRequest]) (*connect.Response[adapterv1.MeasureContextResponse], error) {
	m := req.Msg
	path := SessionFile(m.Env, m.SessionId)
	out := &agentmeshv1.ContextUsage{Transcript: path}
	if path != "" {
		if tokens, ok := transcriptTokens(path); ok {
			out.Measured, out.Tokens = true, tokens
			if st, err := os.Stat(path); err == nil {
				out.WrittenAt = timestamppb.New(st.ModTime())
			}
		}
	}
	return connect.NewResponse(&adapterv1.MeasureContextResponse{Usage: out}), nil
}

// PlanCompact is a one-off headless print-mode turn (`-p --resume <id>`) whose only job is `/summarize
// <focus>` (Cursor's documented compaction command; from docs, unverified live). A failed turn is safe: the
// daemon records it and the agent goes on as it was.
func (a *Adapter) PlanCompact(_ context.Context, req *connect.Request[adapterv1.PlanCompactRequest]) (*connect.Response[adapterv1.PlanCompactResponse], error) {
	m := req.Msg
	if m.SessionId == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("no conversation to compact"))
	}
	bin := m.Binary
	if bin == "" {
		bin = "cursor-agent"
	}
	prompt := "/summarize"
	if strings.TrimSpace(m.Focus) != "" {
		prompt += " " + m.Focus
	}
	// Every compaction turn runs in Ask mode, the tightest mode the CLI offers (`--mode` takes `plan` or `ask`;
	// Ask is read-only search, where Plan can still write plan files): `/summarize` needs no tool, so the turn
	// never runs with the session's ordinary tool access (from docs, unverified live).
	argv := []string{bin, "-p", "--mode", "ask", "--resume", m.SessionId}
	if m.Model != "" && m.Model != "auto" {
		argv = append(argv, "--model", m.Model)
	}
	argv = append(argv, prompt)
	env := map[string]string{}
	for k, v := range m.Env {
		env[k] = v
	}
	for k := range env {
		if strings.HasPrefix(k, "AGENT_MESH_") && k != client.NoGuidanceEnv && k != client.NoDeviceEnv {
			delete(env, k) // keep the no-guidance guard: this turn must not take the user's guidance
		}
	}
	return connect.NewResponse(&adapterv1.PlanCompactResponse{Argv: argv, Env: env}), nil
}
