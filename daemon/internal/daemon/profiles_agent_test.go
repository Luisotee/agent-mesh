package daemon_test

import (
	"context"
	"strings"
	"testing"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

func setProfile(t *testing.T, w *reopenWorld, name, js string) {
	t.Helper()
	if _, err := w.device.Mesh.SetProfile(context.Background(), connect.NewRequest(&v1.SetProfileRequest{
		Meta: meta(""), Name: name, Body: js})); err != nil {
		t.Fatal(err)
	}
}

func TestASpawnByProfileRunsItsChainAndStoresIt(t *testing.T) {
	t.Parallel()
	w := startReopen(t)
	ctx := context.Background()
	run := startRun(t, w.device.Mesh, "")
	setProfile(t, w, "quick", `{"note":"quick work","kind":"claude","tier":"mid","model":["haiku","sonnet"],
		"effort":"low","exec_effort":"low","review_effort":"low","tools":["Artifact"]}`)
	res, err := w.device.Mesh.SpawnAgent(ctx, connect.NewRequest(&v1.SpawnAgentRequest{About: "quick work",
		Meta: meta(""), RunId: run.Id, Repo: gitRepo(t), Slug: "quick", Task: "do it", Profile: "quick"}))
	if err != nil {
		t.Fatal(err)
	}
	a := res.Msg.Agent
	if a.Model != "haiku" || a.Effort != "high" || a.Tier != "mid" || a.Profile != "quick" {
		t.Errorf("spawned on %+v", a)
	}
	if len(a.AddedTools) != 1 || a.AddedTools[0] != "Artifact" || !a.ToolsAdded {
		t.Errorf("tools: %v added=%v", a.AddedTools, a.ToolsAdded)
	}
	w.waitState(a.Id, v1.AgentState_AGENT_STATE_IDLE)

	// `--next` walks the profile's own chain, in the same conversation.
	sw, err := w.device.Mesh.SwitchAgent(ctx, connect.NewRequest(&v1.SwitchAgentRequest{Agent: a.Id, Next: true}))
	if err != nil {
		t.Fatal(err)
	}
	if sw.Msg.Agent.PendingReopen == nil || sw.Msg.Agent.PendingReopen.Model != "sonnet" || sw.Msg.Agent.Profile != "quick" {
		t.Errorf("next on the profile: %+v", sw.Msg.Agent)
	}
	// `--tier` clears the phase's profile.
	sw, err = w.device.Mesh.SwitchAgent(ctx, connect.NewRequest(&v1.SwitchAgentRequest{Agent: a.Id, Tier: "light"}))
	if err != nil {
		t.Fatal(err)
	}
	if sw.Msg.Agent.Profile != "" || sw.Msg.Agent.Tier != "light" {
		t.Errorf("switch to a tier: %+v", sw.Msg.Agent)
	}
}

func TestSpawnByProfileRefusesConflicts(t *testing.T) {
	t.Parallel()
	w := startReopen(t)
	ctx := context.Background()
	run := startRun(t, w.device.Mesh, "")
	setProfile(t, w, "quick", `{"note":"quick work","kind":"claude","tier":"mid"}`)
	setProfile(t, w, "gem", `{"note":"gem work","kind":"agy","tier":"mid"}`)
	repo := gitRepo(t)
	for name, c := range map[string]struct {
		req  *v1.SpawnAgentRequest
		want string
	}{
		"a tier with a profile": {&v1.SpawnAgentRequest{Profile: "quick", Tier: "mid"}, "tier or a profile"},
		"another kind":          {&v1.SpawnAgentRequest{Profile: "gem", Kind: "claude"}, "agy profile, not claude"},
		"exec_profile no plan":  {&v1.SpawnAgentRequest{Profile: "quick", ExecProfile: "quick"}, "plan phase"},
		"an unknown profile":    {&v1.SpawnAgentRequest{Profile: "nobody"}, "no profile"},
	} {
		c.req.About, c.req.RunId, c.req.Repo, c.req.Slug = "x", run.Id, repo, "p"+strings.ReplaceAll(strings.ReplaceAll(name, " ", "-"), "_", "-")
		if _, err := w.device.Mesh.SpawnAgent(ctx, connect.NewRequest(c.req)); err == nil ||
			!strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
	// A named model with a profile still overrides and pins, and keeps the profile's tools.
	setProfile(t, w, "withtools", `{"note":"x","kind":"claude","tier":"mid","model":["haiku"],"tools":["Artifact"]}`)
	res, err := w.device.Mesh.SpawnAgent(ctx, connect.NewRequest(&v1.SpawnAgentRequest{About: "x", Meta: meta(""),
		RunId: run.Id, Repo: repo, Slug: "pinned", Task: "do it", Profile: "withtools", Model: "opus"}))
	if err != nil {
		t.Fatal(err)
	}
	if a := res.Msg.Agent; a.Model != "opus" || !a.Pinned || a.Profile != "" ||
		len(a.AddedTools) != 1 || a.AddedTools[0] != "Artifact" {
		t.Errorf("a model over a profile: %+v", a)
	}
}

func TestApproveByProfile(t *testing.T) {
	t.Parallel()
	w := startReopen(t)
	ctx := context.Background()
	run := startRun(t, w.device.Mesh, "")
	setProfile(t, w, "plan", `{"note":"plan work","kind":"claude","tier":"strong"}`)
	setProfile(t, w, "exec", `{"note":"exec work","kind":"claude","tier":"mid","model":["haiku"],"exec_effort":"low"}`)
	setProfile(t, w, "gem", `{"note":"gem work","kind":"agy","tier":"mid"}`)
	_, asLead := w.root(t, run.Id)
	res, err := asLead.SpawnAgent(ctx, connect.NewRequest(&v1.SpawnAgentRequest{About: "plan work", Repo: gitRepo(t),
		Slug: "planner", Profile: "plan", Plan: true}))
	if err != nil {
		t.Fatal(err)
	}
	a := w.waitState(res.Msg.Agent.Id, v1.AgentState_AGENT_STATE_IDLE)
	if a.Profile != "plan" {
		t.Fatalf("planned on %+v", a)
	}
	if _, err := w.as(w.token(t, a.Id)).SendMessage(ctx, connect.NewRequest(&v1.SendMessageRequest{To: "parent",
		Type: v1.MessageType_MESSAGE_TYPE_PLAN, Body: "the plan"})); err != nil {
		t.Fatal(err)
	}
	if _, err := asLead.ApproveAgent(ctx, connect.NewRequest(&v1.ApproveAgentRequest{Agent: a.Id, Profile: "gem"})); err == nil ||
		!strings.Contains(err.Error(), "not claude") {
		t.Errorf("a profile of another kind: %v", err)
	}
	ap, err := asLead.ApproveAgent(ctx, connect.NewRequest(&v1.ApproveAgentRequest{Agent: a.Id, Profile: "exec"}))
	if err != nil {
		t.Fatal(err)
	}
	got := ap.Msg.Agent
	if got.ExecProfile != "exec" || got.ExecTier != "mid" || got.PendingReopen == nil ||
		got.PendingReopen.Model != "haiku" || got.PendingReopen.Effort != "high" {
		t.Errorf("approved onto %+v", got)
	}
}

func TestARoundRefusesAProfile(t *testing.T) {
	t.Parallel()
	w := startReopen(t)
	ctx := context.Background()
	run := startRun(t, w.device.Mesh, "")
	setProfile(t, w, "quick", `{"note":"x","kind":"claude","tier":"mid"}`)
	_, asLead := w.root(t, run.Id)
	_, err := asLead.Ask(ctx, connect.NewRequest(&v1.AskRequest{Meta: meta(""), Repo: gitRepo(t), Review: "1",
		Size: "small", Tier: "mid", Reviewers: "auto", Profile: "quick", Body: "review"}))
	if err == nil || !strings.Contains(err.Error(), "profile") {
		t.Errorf("a round with a profile: %v", err)
	}
}

func TestADeletedProfileLeavesARunningAgentOnIt(t *testing.T) {
	t.Parallel()
	w := startReopen(t)
	ctx := context.Background()
	run := startRun(t, w.device.Mesh, "")
	setProfile(t, w, "quick", `{"note":"x","kind":"claude","tier":"mid","model":["haiku","sonnet"]}`)
	res, err := w.device.Mesh.SpawnAgent(ctx, connect.NewRequest(&v1.SpawnAgentRequest{About: "x", Meta: meta(""),
		RunId: run.Id, Repo: gitRepo(t), Slug: "gone", Task: "do it", Profile: "quick"}))
	if err != nil {
		t.Fatal(err)
	}
	a := w.waitState(res.Msg.Agent.Id, v1.AgentState_AGENT_STATE_IDLE)
	if _, err := w.device.Mesh.DeleteProfile(ctx, connect.NewRequest(&v1.DeleteProfileRequest{Meta: meta(""), Name: "quick"})); err != nil {
		t.Fatal(err)
	}
	// Its chain is gone: `next` cannot walk it, but a tier still moves it.
	if _, err := w.device.Mesh.SwitchAgent(ctx, connect.NewRequest(&v1.SwitchAgentRequest{Agent: a.Id, Next: true})); err == nil {
		t.Error("next on a deleted profile was accepted")
	}
	sw, err := w.device.Mesh.SwitchAgent(ctx, connect.NewRequest(&v1.SwitchAgentRequest{Agent: a.Id, Tier: "light"}))
	if err != nil || sw.Msg.Agent.Profile != "" {
		t.Errorf("switching off a deleted profile: %+v %v", sw, err)
	}
}

func TestResolveModelByProfile(t *testing.T) {
	t.Parallel()
	w := startReopen(t)
	setProfile(t, w, "quick", `{"note":"x","kind":"claude","tier":"mid","model":["haiku","sonnet"],"effort":"low"}`)
	setProfile(t, w, "gem", `{"note":"x","kind":"agy","tier":"strong"}`)
	r, err := w.device.Mesh.ResolveModel(context.Background(), connect.NewRequest(&v1.ResolveModelRequest{Profile: "quick"}))
	if err != nil {
		t.Fatal(err)
	}
	if r.Msg.Kind != "claude" || r.Msg.Tier != "mid" || r.Msg.Profile != "quick" || r.Msg.Model != "haiku" || r.Msg.Effort != "high" {
		t.Errorf("resolved %+v", r.Msg)
	}
	if _, err := w.device.Mesh.ResolveModel(context.Background(), connect.NewRequest(&v1.ResolveModelRequest{
		Profile: "gem", Kind: "claude"})); err == nil || !strings.Contains(err.Error(), "not claude") {
		t.Errorf("a profile of another kind: %v", err)
	}
	if _, err := w.device.Mesh.ResolveModel(context.Background(), connect.NewRequest(&v1.ResolveModelRequest{
		Profile: "quick", Tier: "mid"})); err == nil || !strings.Contains(err.Error(), "tier or a profile") {
		t.Errorf("a tier with a profile: %v", err)
	}
}
