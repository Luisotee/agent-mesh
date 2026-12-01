package daemon_test

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/statedir"
)

const goDeepseek = "opencode-go/deepseek-v4.1-flash"
const goFree = "opencode/deepseek-v4.1-flash-free"

// writeGoMeter puts a fresh Go meter cache in the daemon's state dir, as a live read would.
func writeGoMeter(t *testing.T, stateDir string, rolling float64) {
	t.Helper()
	now := time.Now().UTC()
	body := fmt.Sprintf(`{"windows":[{"key":"rolling","status":"ok","percent":%g,"resets_at":%q},{"key":"weekly","status":"ok","percent":10,"resets_at":%q},{"key":"monthly","status":"ok","percent":5,"resets_at":%q}],"fetched_at":%q}`,
		rolling, now.Add(3*time.Hour).Format(time.RFC3339), now.Add(72*time.Hour).Format(time.RFC3339), now.Add(20*24*time.Hour).Format(time.RFC3339), now.Format(time.RFC3339))
	path := statedir.Paths{Dir: stateDir}.GoUsage()
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	mt := now
	if err := os.Chtimes(path, mt, mt); err != nil {
		t.Fatal(err)
	}
}

// A Go usage-window lockout on one agent holds every Go model at once, moves the agent to the free model, and a
// second agent started while the hold stands starts on the free model too.
func TestOpenCodeGoLockoutHoldsEveryGoModel(t *testing.T) {
	t.Parallel()
	w := startReopen(t, fastPass)
	ctx := context.Background()
	run := startRun(t, w.device.Mesh, "")
	repo := gitRepo(t)
	w.set(t, "tiers.opencode.mid.model", []any{goDeepseek, goFree})
	spawn := func(slug string) *v1.Agent {
		res, err := w.device.Mesh.SpawnAgent(ctx, connect.NewRequest(&v1.SpawnAgentRequest{About: "test worker",
			RunId: run.Id, Repo: repo, Slug: slug, Role: v1.AgentRole_AGENT_ROLE_WORKER, Kind: opencode.Kind, Tier: "mid"}))
		if err != nil {
			t.Fatal(err)
		}
		return w.waitState(res.Msg.Agent.Id, v1.AgentState_AGENT_STATE_IDLE)
	}
	a := spawn("go-limit")
	if a.Model != goDeepseek {
		t.Fatalf("started on %q, want DeepSeek on Go", a.Model)
	}
	a = w.opencodeTurn(t, a, "hello")
	w.typeInto(a, "/limit-go\r")
	w.waitState(a.Id, v1.AgentState_AGENT_STATE_LIMITED)

	until, _, err := w.d.Store().Read(ctx).ModelHold(opencode.Kind, goDeepseek, time.Now())
	if err != nil || until.IsZero() {
		t.Fatalf("the Go lockout should hold the provider group: until=%v err=%v", until, err)
	}
	waitFor(t, "the limited Go agent moved to the free model", func() bool { return w.agent(a.Id).Model == goFree })

	b := spawn("go-second")
	if b.Model != goFree {
		t.Errorf("a second agent started on %q, want the free model while Go is held", b.Model)
	}
}

// A Go model at its plan's reserve is skipped for the next model (the free one); it is picked again under the line.
func TestGoReserveSkipsGoForAFreeModel(t *testing.T) {
	t.Parallel()
	w := startReopen(t, fastPass)
	ctx := context.Background()
	run := startRun(t, w.device.Mesh, "")
	repo := gitRepo(t)
	w.set(t, "tiers.opencode.mid.model", []any{goDeepseek, goFree})
	w.set(t, "quota_stop.opencode-go", 85)
	w.set(t, "quota_stop_weekly.opencode-go", 95)
	writeGoMeter(t, w.state, 86)
	res, err := w.device.Mesh.SpawnAgent(ctx, connect.NewRequest(&v1.SpawnAgentRequest{About: "test worker",
		RunId: run.Id, Repo: repo, Slug: "go-r1", Role: v1.AgentRole_AGENT_ROLE_WORKER, Kind: opencode.Kind, Tier: "mid"}))
	if err != nil || res.Msg.Agent.Model != goFree {
		t.Errorf("at 86%% of its 85%% reserve: want the free model, got %v (%v)", res.Msg.Agent.Model, err)
	}
	writeGoMeter(t, w.state, 61)
	res2, err := w.device.Mesh.SpawnAgent(ctx, connect.NewRequest(&v1.SpawnAgentRequest{About: "test worker",
		RunId: run.Id, Repo: repo, Slug: "go-r2", Role: v1.AgentRole_AGENT_ROLE_WORKER, Kind: opencode.Kind, Tier: "mid"}))
	if err != nil || res2.Msg.Agent.Model != goDeepseek {
		t.Errorf("at 61%%: want DeepSeek on Go, got %v (%v)", res2.Msg.Agent.Model, err)
	}
	// A named Go model at its reserve is refused (the pick, and reserveCheck).
	writeGoMeter(t, w.state, 86)
	_, err = w.device.Mesh.SpawnAgent(ctx, connect.NewRequest(&v1.SpawnAgentRequest{About: "test worker",
		RunId: run.Id, Repo: repo, Slug: "go-r3", Role: v1.AgentRole_AGENT_ROLE_WORKER, Kind: opencode.Kind, Model: goDeepseek}))
	if err == nil || !strings.Contains(err.Error(), "quota_stop") {
		t.Errorf("a named Go model at its reserve: want a reserve refusal, got %v", err)
	}
}

// A Go agent whose reply looks stalled while Go's meter reads locked goes LIMITED instead of getting a stall alert.
func TestGoStallWithALockedMeterGoesLimited(t *testing.T) {
	t.Parallel()
	w := startReviews(t, fastPass)
	ctx := context.Background()
	w.set(t, "opencode.stall_after", 1)
	writeGoMeter(t, w.state, 0)
	// A locked meter in the cache: the rolling window is rate-limited.
	path := statedir.Paths{Dir: w.state}.GoUsage()
	now := time.Now().UTC()
	body := fmt.Sprintf(`{"windows":[{"key":"rolling","status":"rate-limited","percent":100,"resets_at":%q}],"fetched_at":%q}`,
		now.Add(2*time.Hour).Format(time.RFC3339), now.Format(time.RFC3339))
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := w.asRoot.SpawnAgent(ctx, connect.NewRequest(&v1.SpawnAgentRequest{About: "test worker",
		RunId: w.run.Id, Repo: w.pr.repo, Slug: "go-stall", Role: v1.AgentRole_AGENT_ROLE_WORKER, Kind: opencode.Kind, Model: goDeepseek}))
	if err != nil {
		t.Fatal(err)
	}
	a := w.waitState(res.Msg.Agent.Id, v1.AgentState_AGENT_STATE_IDLE)
	a = w.opencodeTurn(t, a, "hello")
	w.typeInto(a, "/hold\r")
	w.waitState(a.Id, v1.AgentState_AGENT_STATE_WORKING)
	w.waitState(a.Id, v1.AgentState_AGENT_STATE_LIMITED)
	msgs, err := w.d.Store().Read(ctx).RunMessages(w.run.Id, "", -1)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range msgs {
		if m.ToId == w.lead.Id && strings.Contains(m.Body, "stalled") {
			t.Errorf("a stall alert was sent: %s", m.Body)
		}
	}
}

// A bare `quota_stop` (a host's line for Claude) does not reserve OpenCode Go: Go's own default is 100. Its own key
// still does.
func TestGoReserveIgnoresABareQuotaStop(t *testing.T) {
	t.Parallel()
	w := startReopen(t, fastPass)
	ctx := context.Background()
	run := startRun(t, w.device.Mesh, "")
	repo := gitRepo(t)
	w.set(t, "quota_stop", 85)
	writeGoMeter(t, w.state, 86) // over the bare line, under Go's default
	if _, err := w.device.Mesh.SpawnAgent(ctx, connect.NewRequest(&v1.SpawnAgentRequest{About: "test worker",
		RunId: run.Id, Repo: repo, Slug: "go-bare", Role: v1.AgentRole_AGENT_ROLE_WORKER, Kind: opencode.Kind, Model: goDeepseek})); err != nil {
		t.Errorf("a bare quota_stop must not reserve Go (its own default is 100): %v", err)
	}
	w.set(t, "quota_stop.opencode-go", 85)
	_, err := w.device.Mesh.SpawnAgent(ctx, connect.NewRequest(&v1.SpawnAgentRequest{About: "test worker",
		RunId: run.Id, Repo: repo, Slug: "go-own", Role: v1.AgentRole_AGENT_ROLE_WORKER, Kind: opencode.Kind, Model: goDeepseek}))
	if err == nil || !strings.Contains(err.Error(), "quota_stop.opencode-go") {
		t.Errorf("Go's own reserve at 85 must refuse a named Go model, got %v", err)
	}
}
