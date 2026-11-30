package daemon

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// goClaudeDaemon is a daemon with a Go key (unless key is false) and a Go meter that reads ok.
func goClaudeDaemon(t *testing.T, key bool) *Daemon {
	t.Helper()
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if key {
		if err := os.MkdirAll(filepath.Join(home, ".local", "share", "opencode"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home, ".local", "share", "opencode", "auth.json"),
			[]byte(`{"opencode-go":{"key":"`+canaryKey+`"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	st, err := store.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	rt, err := newRuntime(AgentConfig{
		Env:      map[string]string{"HOME": home},
		LookPath: func(string) (string, bool) { return "", false },
		Usage: &UsageOps{FetchGoUsage: func(context.Context) (goMeter, error) {
			return goMeter{Windows: []goWindow{{Key: "rolling", Status: "ok", Percent: 10}}}, nil
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return &Daemon{cfg: Config{StateDir: dir}, store: st, rt: rt, paths: Paths{Dir: dir}, schema: settings.Default(),
		now: func() time.Time { return now }, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

func settingString(t *testing.T, d *Daemon, key, value string) {
	t.Helper()
	if err := d.store.Write(context.Background(), nil, "", func(tx *store.Tx) error {
		return tx.PutSetting(key, value)
	}); err != nil {
		t.Fatal(err)
	}
}

// A Go model launched by Claude Code gets the Go key and base URL, no inherited Anthropic credentials, every tier
// variable on the bare id, and the model's window when it is under 1M.
func TestClaudeGoEnv(t *testing.T) {
	d := goClaudeDaemon(t, true)
	d.rt.openCode.windows = map[string]int{canaryModel: 200000}
	ctx := context.Background()
	env := map[string]string{
		"ANTHROPIC_API_KEY":               "sk-ant-should-go",
		"ANTHROPIC_AUTH_TOKEN":            "old-token",
		"ANTHROPIC_BASE_URL":              "https://api.anthropic.com",
		"CLAUDE_CODE_MAX_CONTEXT_TOKENS":  "999999",
		"CLAUDE_CODE_AUTO_COMPACT_WINDOW": "999999",
	}
	window, err := d.claudeGoEnv(ctx, d.store.Read(ctx), canaryModel, env)
	if err != nil {
		t.Fatal(err)
	}
	if window != 200000 {
		t.Errorf("window = %d, want 200000", window)
	}
	if _, ok := env["ANTHROPIC_API_KEY"]; ok {
		t.Error("an inherited ANTHROPIC_API_KEY survived: Claude Code would ask about a custom key")
	}
	if env["ANTHROPIC_AUTH_TOKEN"] != canaryKey {
		t.Errorf("ANTHROPIC_AUTH_TOKEN = %q, want the Go key", env["ANTHROPIC_AUTH_TOKEN"])
	}
	if env["ANTHROPIC_BASE_URL"] != claudeGoBaseURL {
		t.Errorf("ANTHROPIC_BASE_URL = %q, want %q", env["ANTHROPIC_BASE_URL"], claudeGoBaseURL)
	}
	for _, k := range claudeGoTierVars {
		if env[k] != "deepseek-v4.1-flash" {
			t.Errorf("%s = %q, want the bare id", k, env[k])
		}
	}
	if env["CLAUDE_CODE_MAX_CONTEXT_TOKENS"] != "200000" || env["CLAUDE_CODE_AUTO_COMPACT_WINDOW"] != "200000" {
		t.Errorf("window variables = %q/%q, want 200000 both", env["CLAUDE_CODE_MAX_CONTEXT_TOKENS"], env["CLAUDE_CODE_AUTO_COMPACT_WINDOW"])
	}
}

// DeepSeek's own 1M window needs no variables, and an inherited pair is dropped rather than shrinking it.
func TestClaudeGoEnvLeavesAOneMillionWindowAlone(t *testing.T) {
	d := goClaudeDaemon(t, true)
	d.rt.openCode.windows = map[string]int{canaryModel: 1_000_000}
	env := map[string]string{"CLAUDE_CODE_MAX_CONTEXT_TOKENS": "200000", "CLAUDE_CODE_AUTO_COMPACT_WINDOW": "200000"}
	window, err := d.claudeGoEnv(context.Background(), d.store.Read(context.Background()), canaryModel, env)
	if err != nil {
		t.Fatal(err)
	}
	if window != 1_000_000 {
		t.Errorf("window = %d, want 1M", window)
	}
	if _, ok := env["CLAUDE_CODE_MAX_CONTEXT_TOKENS"]; ok {
		t.Error("a 1M model kept an inherited window variable")
	}
	if _, ok := env["CLAUDE_CODE_AUTO_COMPACT_WINDOW"]; ok {
		t.Error("a 1M model kept an inherited auto-compact variable")
	}
}

// The fallback window comes from `claude.go.window`, and the address from `claude.go.base_url`.
func TestClaudeGoEnvFallbacks(t *testing.T) {
	d := goClaudeDaemon(t, true)
	settingString(t, d, "claude.go.window", "131072")
	settingString(t, d, "claude.go.base_url", `"https://go.example/anthropic"`)
	env := map[string]string{}
	if _, err := d.claudeGoEnv(context.Background(), d.store.Read(context.Background()), canaryModel, env); err != nil {
		t.Fatal(err)
	}
	if env["CLAUDE_CODE_MAX_CONTEXT_TOKENS"] != "131072" {
		t.Errorf("window variable = %q, want 131072", env["CLAUDE_CODE_MAX_CONTEXT_TOKENS"])
	}
	if env["ANTHROPIC_BASE_URL"] != "https://go.example/anthropic" {
		t.Errorf("base URL = %q", env["ANTHROPIC_BASE_URL"])
	}
}

// Only the Claude adapter gets the bare id: an OpenCode agent keeps the prefixed id it lists and prices by.
func TestClaudeGoModelStripsOnlyForClaude(t *testing.T) {
	if got := claudeGoModel(claude.Kind, canaryModel); got != "deepseek-v4.1-flash" {
		t.Errorf("claude %q, want the bare id", got)
	}
	if got := claudeGoModel(opencode.Kind, canaryModel); got != canaryModel {
		t.Errorf("opencode %q, want the prefixed id", got)
	}
	if got := claudeGoModel(claude.Kind, "sonnet"); got != "sonnet" {
		t.Errorf("a Claude model changed to %q", got)
	}
}

// A Go turn in a Claude worker's transcript is priced from the Go listing into provider_usd, not at Opus rates, and
// with the bare id as its by-model row.
func TestAGoTurnOnAClaudeWorkerIsProviderPriced(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	ct := newCostTally(true)
	ct.goPrice = func(model string) (goPrice, bool) {
		if model == canaryModel {
			return goPrice{in: 0.15, out: 0.6, cacheRead: 0.003}, true
		}
		return goPrice{}, false
	}
	ct.learnGo(map[string][]*costSegment{
		"s": {{kind: claude.Kind, models: []modelMark{{at: now, model: canaryModel}}}},
	})
	// 1M input and 100k output: $0.15 + $0.06.
	ct.add("s", costCall{t: now, model: "deepseek-v4.1-flash", cli: "", input: 1_000_000, output: 100_000},
		claude.Kind, agentKey{"r", "w"}, "", false, false, true, canaryModel, "", "", "")
	b := ct.models[modelPhaseKey{model: "deepseek-v4.1-flash", phase: "", effort: ""}]
	if b == nil {
		t.Fatalf("no bare by-model row: %v", ct.models)
	}
	if b.usd != 0 {
		t.Errorf("usd = %v, want 0 (the Claude plan paid nothing)", b.usd)
	}
	if b.providerUSD < 0.20 || b.providerUSD > 0.22 {
		t.Errorf("provider_usd = %v, want about 0.21", b.providerUSD)
	}
}

// A Go entry in a Claude chain is skipped under the Go lockout, a canary hold or a spent Go reserve, but not under a
// hold on the Claude plan; without a key it falls through too.
func TestGoEntriesInAClaudeChain(t *testing.T) {
	ctx := context.Background()
	d := goClaudeDaemon(t, true)
	r := d.store.Read(ctx)
	chain := []string{canaryModel, "sonnet"}
	if got := d.firstFree(r, claude.Kind, "high", chain, false); got != canaryModel {
		t.Fatalf("picked %q, want the Go model", got)
	}
	hold := func(kind, model string) {
		if err := d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
			return tx.PutModelLimit(kind, model, d.now().Add(time.Hour))
		}); err != nil {
			t.Fatal(err)
		}
	}
	clear := func(kind, model string) {
		if err := d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
			return tx.DeleteModelLimit(kind, model)
		}); err != nil {
			t.Fatal(err)
		}
	}
	hold(opencode.Kind, goGroup)
	if got := d.firstFree(r, claude.Kind, "high", chain, false); got != "sonnet" {
		t.Errorf("under the Go lockout picked %q, want sonnet", got)
	}
	clear(opencode.Kind, goGroup)
	hold(claude.Kind, canaryModel)
	if got := d.firstFree(r, claude.Kind, "high", chain, false); got != "sonnet" {
		t.Errorf("under a canary hold picked %q, want sonnet", got)
	}
	clear(claude.Kind, canaryModel)
	hold(claude.Kind, "*")
	if got := d.firstFree(r, claude.Kind, "high", []string{canaryModel}, false); got != canaryModel {
		t.Errorf("a Claude plan hold stopped a Go entry (picked %q)", got)
	}
	clear(claude.Kind, "*")

	// A spent Go rolling window is the plan's reserve: the Go entry falls through.
	settingString(t, d, "quota_stop.opencode-go", "90")
	settingString(t, d, "quota_stop_weekly.opencode-go", "90")
	meter := goMeter{FetchedAt: d.now(), Windows: []goWindow{{Key: "rolling", Status: "ok", Percent: 100,
		ResetsAt: d.now().Add(2 * time.Hour)}}}
	b, _ := json.Marshal(meter)
	if err := os.WriteFile(d.paths.GoUsage(), b, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := d.firstFree(r, claude.Kind, "high", chain, false); got != "sonnet" {
		t.Errorf("at the Go reserve picked %q, want sonnet", got)
	}

	// No key: the Go entry cannot run at all.
	noKey := goClaudeDaemon(t, false)
	if got := noKey.firstFree(noKey.store.Read(ctx), claude.Kind, "high", chain, false); got != "sonnet" {
		t.Errorf("without a Go key picked %q, want sonnet", got)
	}
}
