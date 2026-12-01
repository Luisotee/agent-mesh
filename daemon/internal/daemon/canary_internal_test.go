package daemon

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

const canaryModel = "opencode-go/deepseek-v4.1-flash"
const canaryKey = "test-go-key"

type canaryRig struct {
	d       *Daemon
	version string
	fail    map[string]bool
	window  int64
	model   int // turns run on a model
	envs    []map[string]string
}

func newCanaryRig(t *testing.T, locked bool) *canaryRig {
	t.Helper()
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	if err := os.MkdirAll(filepath.Join(home, ".local", "share", "opencode"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".local", "share", "opencode", "auth.json"),
		[]byte(`{"opencode-go":{"key":"`+canaryKey+`"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if err := st.Write(context.Background(), nil, "", func(tx *store.Tx) error {
		return tx.PutSetting("tiers.claude.mid.model", `["`+canaryModel+`"]`)
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	rig := &canaryRig{version: "2.1.332 (test)", fail: map[string]bool{}, window: 200000}
	meter := goMeter{Windows: []goWindow{{Key: "rolling", Status: "ok", Percent: 10}}}
	rt, err := newRuntime(AgentConfig{
		Env:      map[string]string{"HOME": home},
		Binaries: map[string]string{claude.Kind: "/fake/claude"},
		LookPath: func(string) (string, bool) { return "", false },
		Usage: &UsageOps{FetchGoUsage: func(context.Context) (goMeter, error) {
			if locked {
				return goMeter{Windows: []goWindow{{Key: "rolling", Status: "rate-limited", Percent: 100}}}, nil
			}
			return meter, nil
		}},
		RunCLI: func(_ context.Context, argv []string, env map[string]string, _ string) (string, error) {
			last := argv[len(argv)-1]
			if last == "--version" {
				return rig.version + "\n", nil
			}
			rig.envs = append(rig.envs, env)
			model := ""
			for i, a := range argv {
				if a == "--model" && i+1 < len(argv) {
					model = argv[i+1]
				}
			}
			rig.model++
			if rig.fail[model] {
				return "fakeclaude: model failed\n", errors.New("exit status 1")
			}
			return `{"type":"result","is_error":false,"result":"canary-ok","modelUsage":{"` + model +
				`":{"contextWindow":` + strconv.FormatInt(rig.window, 10) + `}}}`, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	rig.d = &Daemon{cfg: Config{StateDir: dir}, store: st, rt: rt, paths: Paths{Dir: dir}, schema: settings.Default(),
		now: func() time.Time { return now }, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	return rig
}

func (r *canaryRig) state(t *testing.T) canaryState {
	t.Helper()
	return r.d.readCanaryState(context.Background())
}

// A new Claude Code version runs one turn per allowed Go model a Claude chain names, with the Go key and the bare
// id, and the same version is not tried again once it passed.
func TestTheCanaryRunsOncePerClaudeVersion(t *testing.T) {
	t.Parallel()
	rig := newCanaryRig(t, false)
	ctx := context.Background()
	rig.d.claudeCanaryPass(ctx)
	if rig.model != 1 {
		t.Fatalf("ran %d model turns, want 1", rig.model)
	}
	if len(rig.envs) != 1 {
		t.Fatalf("recorded %d envs", len(rig.envs))
	}
	env := rig.envs[0]
	if env["ANTHROPIC_AUTH_TOKEN"] != canaryKey || env["ANTHROPIC_BASE_URL"] != claudeGoBaseURL {
		t.Errorf("the turn did not get the Go key and base URL: auth=%q base=%q", env["ANTHROPIC_AUTH_TOKEN"], env["ANTHROPIC_BASE_URL"])
	}
	if !strings.HasPrefix(env["CLAUDE_CONFIG_DIR"], rig.d.cfg.StateDir) {
		t.Errorf("the turn used the user's own config dir: %q", env["CLAUDE_CONFIG_DIR"])
	}
	if got := env["ANTHROPIC_DEFAULT_SONNET_MODEL"]; got != "deepseek-v4.1-flash" {
		t.Errorf("a tier variable is %q, want the bare id", got)
	}
	if st := rig.state(t); st.Version != rig.version || !st.Results[canaryModel].OK {
		t.Errorf("state after a pass: %+v", st)
	}
	rig.d.claudeCanaryPass(ctx)
	if rig.model != 1 {
		t.Errorf("the same version was tried again: %d turns", rig.model)
	}
	if until, _, err := rig.d.store.Read(ctx).ModelHoldExact(claude.Kind, canaryModel, rig.d.now()); err != nil || !until.IsZero() {
		t.Errorf("a passing model was held: %v %v", until, err)
	}
}

// A failed model is held on the Claude kind and tried again on the next pass; the lead is told once per version.
func TestAFailedCanaryHoldsTheModelAndTellsTheLeadOnce(t *testing.T) {
	t.Parallel()
	rig := newCanaryRig(t, false)
	ctx := context.Background()
	rig.fail["deepseek-v4.1-flash"] = true
	now := rig.d.now()
	lead := &v1.Agent{Id: "lead", RunId: "r1", Name: "lead", Role: v1.AgentRole_AGENT_ROLE_ROOT, Kind: claude.Kind,
		State: v1.AgentState_AGENT_STATE_IDLE, CreatedAt: timestamppb.New(now)}
	if err := rig.d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		if err := tx.PutRun(&v1.Run{Id: "r1", Status: v1.RunStatus_RUN_STATUS_OPEN, CreatedAt: timestamppb.New(now)}); err != nil {
			return err
		}
		if err := tx.PutAgent(lead); err != nil {
			return err
		}
		return tx.PutAgent(&v1.Agent{Id: "w", RunId: "r1", Name: "w", Role: v1.AgentRole_AGENT_ROLE_WORKER,
			Kind: claude.Kind, ParentId: "lead", State: v1.AgentState_AGENT_STATE_IDLE, CreatedAt: timestamppb.New(now)})
	}); err != nil {
		t.Fatal(err)
	}
	rig.d.claudeCanaryPass(ctx)
	until, _, err := rig.d.store.Read(ctx).ModelHoldExact(claude.Kind, canaryModel, now)
	if err != nil || until.IsZero() {
		t.Fatalf("a failed model was not held: until=%v err=%v", until, err)
	}
	if want := now.Add(time.Hour); !until.Equal(want) {
		t.Errorf("held until %v, want %v", until, want)
	}
	if n := canaryAlerts(t, rig.d, lead); n != 1 {
		t.Fatalf("the lead was told %d times, want 1", n)
	}
	rig.d.claudeCanaryPass(ctx) // before the retry: the hold stands and no turn is spent
	if rig.model != 1 {
		t.Errorf("a held model was tried before its retry: %d turns", rig.model)
	}
	rig.d.now = func() time.Time { return now.Add(time.Hour) } // the retry: same version, the failed model again
	rig.d.claudeCanaryPass(ctx)
	if rig.model != 2 {
		t.Errorf("the failed model was not retried: %d turns", rig.model)
	}
	if n := canaryAlerts(t, rig.d, lead); n != 1 {
		t.Errorf("the lead was told %d times after the retry, want 1", n)
	}
	rig.fail = map[string]bool{} // it passes now
	rig.d.now = func() time.Time { return now.Add(2 * time.Hour) }
	rig.d.claudeCanaryPass(ctx)
	if until, _, _ := rig.d.store.Read(ctx).ModelHoldExact(claude.Kind, canaryModel, now); !until.IsZero() {
		t.Errorf("a later pass left the hold on until %v", until)
	}
}

// A new version runs the models again even when the previous one passed them.
func TestANewVersionRunsTheCanaryAgain(t *testing.T) {
	t.Parallel()
	rig := newCanaryRig(t, false)
	ctx := context.Background()
	rig.d.claudeCanaryPass(ctx)
	if rig.model != 1 {
		t.Fatalf("first version: %d turns", rig.model)
	}
	rig.version = "2.1.400 (test)"
	rig.d.claudeCanaryPass(ctx)
	if rig.model != 2 {
		t.Errorf("a new version did not rerun the canary: %d turns", rig.model)
	}
	if st := rig.state(t); st.Version != rig.version {
		t.Errorf("state names %q, want %q", st.Version, rig.version)
	}
}

// A locked Go meter or the setting turned off means no turn at all.
func TestTheCanaryWaitsForAnUnlockedMeterAndItsSetting(t *testing.T) {
	t.Parallel()
	rig := newCanaryRig(t, true)
	rig.d.claudeCanaryPass(context.Background())
	if rig.model != 0 {
		t.Errorf("a locked meter ran %d turns", rig.model)
	}
	rig2 := newCanaryRig(t, false)
	if err := rig2.d.store.Write(context.Background(), nil, "", func(tx *store.Tx) error {
		return tx.PutSetting("canary.claude.enabled", "false")
	}); err != nil {
		t.Fatal(err)
	}
	rig2.d.claudeCanaryPass(context.Background())
	if rig2.model != 0 {
		t.Errorf("a disabled canary ran %d turns", rig2.model)
	}
}

func canaryAlerts(t *testing.T, d *Daemon, lead *v1.Agent) int {
	t.Helper()
	msgs, err := d.store.Read(context.Background()).Inbox(lead.Id, true)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, m := range msgs {
		if strings.Contains(m.Body, "[mesh alert canary claude ") {
			n++
		}
	}
	return n
}
