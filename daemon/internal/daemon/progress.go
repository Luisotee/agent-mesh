package daemon

import (
	"context"
	"strings"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/codex"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// GetAgentProgress says what an agent waits on (for every CLI) and where the daemon acts on its context (Claude's), and
// reads its plan (its newest TodoWrite list) and its conversation's size from its CLI's own record. The plan is Claude
// Code's alone; the size is another CLI's too where the host knows that conversation's window ([Daemon.recordedWindow]).
// Else, and for an agent with no conversation yet, plan and sizes are empty (and `supported` says whether the record
// could be read at all).
func (d *Daemon) GetAgentProgress(ctx context.Context, req *connect.Request[v1.GetAgentProgressRequest]) (*connect.Response[v1.GetAgentProgressResponse], error) {
	a, err := d.findAgentCrossRun(d.store.Read(ctx), auth.ActorFrom(ctx), req.Msg.Agent)
	if err != nil {
		return nil, err
	}
	out := &v1.GetAgentProgressResponse{Wait: d.agentWait(ctx, a)}
	// The marks are policy, known before the conversation has a record: the window comes from the model's name.
	if a.Kind == claude.Kind {
		r := d.store.Read(ctx)
		out.Marks = d.contextMarks(r, a, d.agentContextWindow(r, a))
	}
	if a.Kind != claude.Kind {
		if window := d.recordedWindow(a); window > 0 {
			if u := d.measureContext(ctx, a); u.Measured {
				out.Supported, out.ContextTokens, out.ContextWindow = true, u.Tokens, window
			}
		}
		return connect.NewResponse(out), nil
	}
	if a.SessionId == "" {
		return connect.NewResponse(out), nil
	}
	cwd := d.agentCwd(a)
	if cwd == "" {
		return connect.NewResponse(out), nil
	}
	path := claude.TranscriptPath(d.cliBaseEnv(), cwd, a.SessionId)
	if path == "" {
		return connect.NewResponse(out), nil
	}
	p, err := d.progress.Read(path)
	if err != nil {
		return connect.NewResponse(out), nil // no record yet: nothing to show
	}
	out.Supported = true
	out.ContextTokens, out.ContextWindow = p.ContextTokens, d.agentContextWindow(d.store.Read(ctx), a)
	for _, it := range p.Plan {
		out.Plan = append(out.Plan, &v1.PlanItem{Content: it.Content, Status: it.Status})
	}
	return connect.NewResponse(out), nil
}

// recordedWindow is the window of a CLI other than Claude Code, only where it is known and never guessed: Codex writes
// it in its session's record, and an OpenCode Go model's is in the Go catalog. 0 elsewhere (agy and Cursor record none).
func (d *Daemon) recordedWindow(a *v1.Agent) int64 {
	switch {
	case a.Kind == codex.Kind && a.SessionId != "":
		return codex.Window(d.cliBaseEnv(), a.SessionId)
	case a.Kind == opencode.Kind && goModel(a.Kind, a.Model):
		d.rt.openCode.mu.Lock()
		defer d.rt.openCode.mu.Unlock()
		return int64(d.rt.openCode.windows[bareGoModel(a.Model)])
	}
	return 0
}

// agentContextWindow is an agent's model window: a Go model's from the OpenCode listing, else the one Claude Code's
// own model catalog gives (a guess from the model's name when it can't).
func (d *Daemon) agentContextWindow(r store.Reader, a *v1.Agent) int64 {
	if goModel(a.Kind, a.Model) {
		return d.goContextWindow(r, a.Model)
	}
	w := claude.ModelWindow(d.cliBaseEnv(), a.Model)
	if w <= 0 {
		w = contextWindow(a.Model)
	}
	return w
}

// contextWindow is the window a Claude model has, guessed from its name when Claude Code's catalog can't say: 1,000,000 tokens for a `1m` variant, else 200,000.
func contextWindow(model string) int64 {
	m := strings.ToLower(model)
	if strings.Contains(m, "[1m]") || strings.Contains(m, "-1m") || strings.HasSuffix(m, "1m") {
		return 1_000_000
	}
	return 200_000
}
