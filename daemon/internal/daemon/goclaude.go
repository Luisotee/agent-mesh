package daemon

import (
	"context"
	"fmt"
	"strconv"

	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// claudeGoBaseURL is `claude.go.base_url`: where Claude Code sends a Go model on the Anthropic Messages API.
const claudeGoBaseURL = "https://opencode.ai/inference/go/anthropic"

// claudeGoWindow is `claude.go.window`: the window used for a Go model the OpenCode listing doesn't size.
const claudeGoWindow = 200000

// claudeGoTierVars are the variables a Claude Code launch reads for the model of a tier or an internal call: every
// one goes to the Go model, so no Anthropic name (a Haiku title call, a subagent) reaches Go.
var claudeGoTierVars = []string{
	"ANTHROPIC_DEFAULT_OPUS_MODEL",
	"ANTHROPIC_DEFAULT_SONNET_MODEL",
	"ANTHROPIC_DEFAULT_HAIKU_MODEL",
	"CLAUDE_CODE_SUBAGENT_MODEL",
	"ANTHROPIC_SMALL_FAST_MODEL",
}

// claudeGoProviderVars are the inherited variables that would route Claude Code through another provider (Bedrock,
// Vertex or the subscription's OAuth token) instead of the Go base URL and key.
var claudeGoProviderVars = []string{
	"CLAUDE_CODE_USE_BEDROCK",
	"CLAUDE_CODE_USE_VERTEX",
	"CLAUDE_CODE_OAUTH_TOKEN",
	"ANTHROPIC_BEDROCK_BASE_URL",
	"ANTHROPIC_VERTEX_BASE_URL",
	"ANTHROPIC_VERTEX_PROJECT_ID",
	"CLAUDE_CODE_SKIP_BEDROCK_AUTH",
	"CLAUDE_CODE_SKIP_VERTEX_AUTH",
}

// claudeGoEnv turns env into the launch environment of a Claude agent on a Go model and returns the model's context
// window: the user's Anthropic credentials and base URL are dropped (an inherited `ANTHROPIC_API_KEY` makes Claude
// Code ask about a custom key and fall back to the subscription), the Go key takes their place as
// `ANTHROPIC_AUTH_TOKEN`, every tier variable is pinned to the bare id, a window below 1M is declared, and the
// auto-compact window is the lower of the model's and capAt (the agent's `compact.claude_window`; 0: the model's
// own). The key goes only into the child's env.
func (d *Daemon) claudeGoEnv(ctx context.Context, r store.Reader, model string, env map[string]string, capAt int64) (int64, error) {
	key, err := d.goKey()
	if err != nil {
		return 0, fmt.Errorf("reading the OpenCode Go key: %w", err)
	}
	base := claudeGoBaseURL
	if v, err := d.Setting(r, "claude.go.base_url"); err == nil {
		if s, _ := v.(string); s != "" {
			base = s
		}
	}
	// The listing that sizes the model may not have been read yet: no OpenCode agent has had to warm it, and a Claude
	// agent otherwise never does. Read it here so the first launch gets the listed window, not the fallback.
	d.warmGoWindow(ctx, r, model)
	window := d.goContextWindow(r, model)
	claudeGatewayEnv(env, base, key, bareGoModel(model), window, capAt)
	return window, nil
}

// claudeGatewayEnv points a Claude Code launch at another Anthropic-API endpoint (OpenCode Go, a local engine): the
// user's Anthropic credentials, base URL and other providers are dropped (an inherited `ANTHROPIC_API_KEY` makes
// Claude Code ask about a custom key and fall back to the subscription), token takes their place as
// `ANTHROPIC_AUTH_TOKEN`, every tier variable is pinned to id, a window below 1M is declared, and the auto-compact
// window is the lower of the model's and capAt (the agent's `compact.claude_window`; 0: the model's own). window 0
// is unknown: Claude Code's own default stands.
func claudeGatewayEnv(env map[string]string, base, token, id string, window, capAt int64) {
	delete(env, "ANTHROPIC_API_KEY")
	delete(env, "ANTHROPIC_AUTH_TOKEN")
	delete(env, "ANTHROPIC_BASE_URL")
	for _, k := range claudeGoProviderVars {
		delete(env, k)
	}
	// An inherited pair would size a 1M model wrong: the window is declared here or not at all.
	delete(env, "CLAUDE_CODE_MAX_CONTEXT_TOKENS")
	delete(env, "CLAUDE_CODE_AUTO_COMPACT_WINDOW")
	env["ANTHROPIC_BASE_URL"] = base
	env["ANTHROPIC_AUTH_TOKEN"] = token
	for _, k := range claudeGoTierVars {
		env[k] = id
	}
	// Claude Code already assumes 1M for an unknown model (the cheap Go model's own size in 2026-12): the size is declared only for a
	// model with a smaller window. The auto-compact window is set for every model, a 1M one too (it would otherwise
	// compact near 1M): the model's window, or the agent's when that is lower.
	if window > 0 && window < 1_000_000 {
		env["CLAUDE_CODE_MAX_CONTEXT_TOKENS"] = strconv.FormatInt(window, 10)
	}
	compactAt := window
	if capAt > 0 && (compactAt <= 0 || capAt < compactAt) {
		compactAt = capAt
	}
	if compactAt > 0 && compactAt < 1_000_000 {
		env["CLAUDE_CODE_AUTO_COMPACT_WINDOW"] = strconv.FormatInt(compactAt, 10)
	}
}

// warmGoWindow reads the OpenCode listing for a model whose window is not cached, so a Claude launch on a fresh daemon
// sizes it from `limit.context` rather than the fallback.
func (d *Daemon) warmGoWindow(ctx context.Context, r store.Reader, model string) {
	d.rt.openCode.mu.Lock()
	_, ok := d.rt.openCode.windows[model]
	d.rt.openCode.mu.Unlock()
	if ok {
		return
	}
	d.warmOpenCodeModels(ctx, opencode.Kind)
}

// goContextWindow is a Go model's context window: the OpenCode listing's `limit.context`, else `claude.go.window`.
func (d *Daemon) goContextWindow(r store.Reader, model string) int64 {
	d.rt.openCode.mu.Lock()
	window := d.rt.openCode.windows[model]
	d.rt.openCode.mu.Unlock()
	if window > 0 {
		return int64(window)
	}
	if v, err := d.Setting(r, "claude.go.window"); err == nil {
		if f, ok := v.(float64); ok && f > 0 {
			return int64(f)
		}
	}
	return claudeGoWindow
}

// claudeGoModel is the model an adapter launches for a chain entry: the bare id for a Go model on Claude, the served
// id for a local model on Claude or Codex (their provider is in the launch's environment), the entry itself
// otherwise. An OpenCode agent keeps the prefixed id its adapter lists and prices by.
func claudeGoModel(kind, model string) string {
	if kind == claude.Kind && goModel(kind, model) {
		return bareGoModel(model)
	}
	return localBareModel(kind, model)
}
