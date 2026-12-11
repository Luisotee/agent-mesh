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

	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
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
	t.Parallel()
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
	window, err := d.claudeGoEnv(ctx, d.store.Read(ctx), canaryModel, env, 0)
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
	t.Parallel()
	d := goClaudeDaemon(t, true)
	d.rt.openCode.windows = map[string]int{canaryModel: 1_000_000}
	env := map[string]string{"CLAUDE_CODE_MAX_CONTEXT_TOKENS": "200000", "CLAUDE_CODE_AUTO_COMPACT_WINDOW": "200000"}
	window, err := d.claudeGoEnv(context.Background(), d.store.Read(context.Background()), canaryModel, env, 0)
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
	t.Parallel()
	d := goClaudeDaemon(t, true)
	settingString(t, d, "claude.go.window", "131072")
	settingString(t, d, "claude.go.base_url", `"https://go.example/anthropic"`)
	env := map[string]string{}
	if _, err := d.claudeGoEnv(context.Background(), d.store.Read(context.Background()), canaryModel, env, 0); err != nil {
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
	ctx := context.Background()
	d := goClaudeDaemon(t, true)
	r := d.store.Read(ctx)
	chain := []string{canaryModel, "sonnet"}
	if got := d.firstFreeJob(r, claude.Kind, "high", chain, false, ""); got != canaryModel {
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
	if got := d.firstFreeJob(r, claude.Kind, "high", chain, false, ""); got != "sonnet" {
		t.Errorf("under the Go lockout picked %q, want sonnet", got)
	}
	clear(opencode.Kind, goGroup)
	hold(claude.Kind, canaryModel)
	if got := d.firstFreeJob(r, claude.Kind, "high", chain, false, ""); got != "sonnet" {
		t.Errorf("under a canary hold picked %q, want sonnet", got)
	}
	clear(claude.Kind, canaryModel)
	hold(claude.Kind, "*")
	if got := d.firstFreeJob(r, claude.Kind, "high", []string{canaryModel}, false, ""); got != canaryModel {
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
	if got := d.firstFreeJob(r, claude.Kind, "high", chain, false, ""); got != "sonnet" {
		t.Errorf("at the Go reserve picked %q, want sonnet", got)
	}

	// No key: the Go entry cannot run at all.
	noKey := goClaudeDaemon(t, false)
	if got := noKey.firstFreeJob(noKey.store.Read(ctx), claude.Kind, "high", chain, false, ""); got != "sonnet" {
		t.Errorf("without a Go key picked %q, want sonnet", got)
	}
}

// A fresh daemon with no OpenCode agent has never read the listing, and a Claude launch on a Go model must read it
// itself: otherwise it sizes a 1M model at claude.go.window's 200000.
func TestClaudeGoEnvWarmsTheListingForItsWindow(t *testing.T) {
	t.Parallel()
	d := goClaudeDaemon(t, true)
	ad, err := d.rt.adapters.Get(opencode.Kind)
	if err != nil {
		t.Fatal(err)
	}
	oc := ad.(*opencode.Adapter)
	oc.ListModels = func(context.Context, string, map[string]string) (string, error) {
		return "opencode-go/deepseek-v4.1-flash\n" +
			`{"cost":{"input":0.15,"output":0.6,"cache":{"read":0.003}},"limit":{"context":1000000}}` + "\n", nil
	}
	env := map[string]string{}
	window, err := d.claudeGoEnv(context.Background(), d.store.Read(context.Background()), canaryModel, env, 0)
	if err != nil {
		t.Fatal(err)
	}
	if window != 1_000_000 {
		t.Errorf("window = %d, want the listed 1M", window)
	}
	if _, ok := env["CLAUDE_CODE_MAX_CONTEXT_TOKENS"]; ok {
		t.Error("a 1M model got a context-window variable")
	}
}

// Bedrock, Vertex and the subscription's OAuth token are other routes to Claude: a Go launch must drop them so the
// inherited environment cannot send the turn past the Go base URL and key.
func TestClaudeGoEnvDropsProviderRoutes(t *testing.T) {
	t.Parallel()
	d := goClaudeDaemon(t, true)
	d.rt.openCode.windows = map[string]int{canaryModel: 1_000_000}
	env := map[string]string{}
	for _, k := range claudeGoProviderVars {
		env[k] = "inherited"
	}
	if _, err := d.claudeGoEnv(context.Background(), d.store.Read(context.Background()), canaryModel, env, 0); err != nil {
		t.Fatal(err)
	}
	for _, k := range claudeGoProviderVars {
		if _, ok := env[k]; ok {
			t.Errorf("%s survived the Go launch", k)
		}
	}
}

// A Go agent at a limit keeps the hold on the Go keys: a Claude hold on the Go model would read as a canary failure
// and never stop the Go entry.
func TestAGoLimitIsNotWrittenAsAClaudeHold(t *testing.T) {
	t.Parallel()
	d := goClaudeDaemon(t, true)
	a := &v1.Agent{Id: "w", RunId: "r", Name: "w", Role: v1.AgentRole_AGENT_ROLE_WORKER, Kind: claude.Kind,
		Model: canaryModel, State: v1.AgentState_AGENT_STATE_LIMITED, SessionId: "s", Worktree: t.TempDir()}
	if err := d.store.Write(context.Background(), nil, "", func(tx *store.Tx) error {
		if err := tx.PutRun(&v1.Run{Id: "r", Title: "test", Status: v1.RunStatus_RUN_STATUS_OPEN, CreatedAt: timestamppb.New(d.now())}); err != nil {
			return err
		}
		return tx.PutAgent(a)
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.settleLimit(context.Background(), a.Id, "switch"); err != nil {
		t.Fatal(err)
	}
	r := d.store.Read(context.Background())
	now := time.Now()
	for _, model := range []string{canaryModel, holdAll} {
		if until, known, err := r.ModelHoldExact(claude.Kind, model, now); err != nil {
			t.Fatal(err)
		} else if known || !until.IsZero() {
			t.Errorf("settleLimit wrote a Claude hold on %q: until %v known %v", model, until, known)
		}
	}
	if until, known, err := r.ModelHoldExact(opencode.Kind, canaryModel, now); err != nil {
		t.Fatal(err)
	} else if !known || until.IsZero() {
		t.Errorf("no Go hold was written: until %v known %v", until, known)
	}
}

// Naming a held Go model is no way around the canary or the Go meter; a named Claude model keeps its old behaviour.
func TestNamedHeldGoModelIsRefusedOnClaude(t *testing.T) {
	t.Parallel()
	d := goClaudeDaemon(t, true)
	ctx := context.Background()
	if err := d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		return tx.PutModelLimit(claude.Kind, canaryModel, d.now().Add(time.Hour))
	}); err != nil {
		t.Fatal(err)
	}
	r := d.store.Read(ctx)
	if _, _, err := d.pickJob(r, claude.Kind, "", canaryModel, "", "", "worker", "", false); err == nil {
		t.Fatal("picked a held Go model by name")
	}
	if got, _, err := d.pickJob(r, claude.Kind, "", "sonnet", "", "", "worker", "", false); err != nil || got != "sonnet" {
		t.Fatalf("a named Claude model was refused: %q %v", got, err)
	}
}

// A profile's own Claude Go chain is canaried too, not only the tier chains.
func TestCanaryCoversAProfileGoChain(t *testing.T) {
	t.Parallel()
	d := goClaudeDaemon(t, true)
	settingString(t, d, "profiles", `{"go-prof":{"name":"go-prof","note":"test","kind":"claude","tier":"mid","model":["`+canaryModel+`"]}}`)
	models := d.claudeGoModels(d.store.Read(context.Background()))
	for _, m := range models {
		if m == canaryModel {
			return
		}
	}
	t.Fatalf("claudeGoModels = %v, want the profile's %s", models, canaryModel)
}
