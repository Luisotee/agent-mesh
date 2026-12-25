package cursor

import (
	"bytes"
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
	"github.com/Luisotee/agent-mesh/daemon/internal/fsutil"
	"github.com/Luisotee/agent-mesh/daemon/internal/transcript"
)

// Context measurement: grok's agent transcripts carry no token-count field (checked live on 2.0.21: the
// lines are role/message objects only). Lines are scanned for a `usage` object (or bare input/prompt/total
// token fields) and the last one found is the size; if none is present the conversation is reported
// unmeasured, never estimated from text length.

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

type measured struct {
	tokens int64
	have   bool
}

var measuredFiles fsutil.Unchanged[measured]

// transcriptTokens is the last usage figure the lines of a transcript's tail carry.
func transcriptTokens(path string) (int64, bool) {
	m := measuredFiles.Get(path, func() (measured, bool) { return lastUsage(path) })
	return m.tokens, m.have
}

func lastUsage(path string) (m measured, ok bool) {
	f, err := os.Open(path)
	if err != nil {
		return measured{}, false
	}
	defer f.Close()
	const tailBytes = 8 << 20
	_, err = transcript.FindLast(f, tailBytes, func(line []byte) bool {
		if !bytes.Contains(line, []byte(`okens"`)) { // every key usageSize knows ends so; most transcripts have none
			return false
		}
		var obj map[string]any
		if json.Unmarshal(line, &obj) != nil {
			return false
		}
		msg, _ := obj["message"].(map[string]any)
		for _, v := range []any{obj, obj["usage"], msg["usage"]} {
			if n := usageSize(v); n > 0 {
				m = measured{n, true}
				return true
			}
		}
		return false
	})
	if err != nil {
		return measured{}, false
	}
	return m, true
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

// PlanCompact is a one-off headless turn (`-p -r <id>`) whose only job is `/compact`, grok's compaction
// command (verified live on 2.0.21: a headless `/compact` compacts the resumed session). It takes no focus
// argument, so a focus is not passed. A failed turn is safe: the daemon records it and the agent goes on as
// it was.
func (a *Adapter) PlanCompact(_ context.Context, req *connect.Request[adapterv1.PlanCompactRequest]) (*connect.Response[adapterv1.PlanCompactResponse], error) {
	m := req.Msg
	if m.SessionId == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("no conversation to compact"))
	}
	bin := m.Binary
	if bin == "" {
		bin = "grok"
	}
	// The compaction turn is the fixed `/compact` prompt (verified live headless, plan mode included: it
	// needs no tool, so no approval is granted). It runs in plan permission mode with the secret-path deny
	// rules, so a compaction turn's tool access is never wider than a read-only launch's — including for
	// reviewers and askers, whose fences the daemon applies first (fenceForCompaction). --trust loads the
	// folder as a launch would. (m.Focus has no grok equivalent: `/compact` takes no argument.)
	env := map[string]string{}
	for k, v := range m.Env {
		env[k] = v
	}
	for k := range env {
		if strings.HasPrefix(k, "AGENT_MESH_") && k != client.NoGuidanceEnv && k != client.NoDeviceEnv {
			delete(env, k) // keep the no-guidance guard: this turn must not take the user's guidance
		}
	}
	argv := []string{bin, "-p", "--permission-mode", "plan", "--trust", "-r", m.SessionId}
	for _, r := range secretDenyRules(env) {
		argv = append(argv, "--deny", r)
	}
	if m.Model != "" && m.Model != "auto" {
		argv = append(argv, "--model", m.Model)
	}
	argv = append(argv, "/compact")
	return connect.NewResponse(&adapterv1.PlanCompactResponse{Argv: argv, Env: env}), nil
}
