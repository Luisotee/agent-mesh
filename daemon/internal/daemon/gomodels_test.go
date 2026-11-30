package daemon_test

import (
	"context"
	"strings"
	"testing"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/daemon"
)

// goModelsListed makes the fake OpenCode list its Go models, as a host with Go does.
func goModelsListed(c *daemon.AgentConfig) { c.Env["FAKEOPENCODE_GO"] = "1" }

// The host allows only the OpenCode Go models it lists (`opencode.go_models`, DeepSeek V4.1 Flash by default): a
// spawn or switch that names another Go model is refused, and a tier chain skips it, so a pick falls to the next
// model. Free models and other CLIs are as before.
func TestGoModelsRefusedUnlessListed(t *testing.T) {
	w := startReopen(t, fastPass, goModelsListed)
	ctx := context.Background()
	run := startRun(t, w.device.Mesh, "")
	repo := gitRepo(t)
	spawn := func(slug, tier, model string) (*v1.Agent, error) {
		res, err := w.device.Mesh.SpawnAgent(ctx, connect.NewRequest(&v1.SpawnAgentRequest{About: "test worker",
			RunId: run.Id, Repo: repo, Slug: slug, Role: v1.AgentRole_AGENT_ROLE_WORKER, Kind: opencode.Kind, Tier: tier, Model: model,
		}))
		if err != nil {
			return nil, err
		}
		return res.Msg.Agent, nil
	}
	refused := func(err error, what string) {
		t.Helper()
		if err == nil || connect.CodeOf(err) != connect.CodeInvalidArgument || !strings.Contains(err.Error(), "opencode.go_models") {
			t.Errorf("%s: want InvalidArgument naming opencode.go_models, got %v", what, err)
		}
	}

	// A Go model the host doesn't allow, named, is refused; the one it does is taken.
	_, err := spawn("glm", "", "opencode-go/glm-5.3")
	refused(err, "a named GLM on Go")
	a, err := spawn("deepseek", "", "opencode-go/deepseek-v4.1-flash")
	if err != nil || a.Model != "opencode-go/deepseek-v4.1-flash" {
		t.Fatalf("the allowed DeepSeek on Go: %v (%v)", err, a)
	}
	a = w.opencodeTurn(t, a, "hello") // a conversation to reopen

	// A chain with a disallowed Go model first skips it for the allowed one.
	w.set(t, "tiers.opencode.mid.model", []any{"opencode-go/glm-5.3", "opencode-go/deepseek-v4.1-flash", "opencode/deepseek-v4.1-flash-free"})
	chained, err := spawn("chain", "mid", "")
	if err != nil || chained.Model != "opencode-go/deepseek-v4.1-flash" {
		t.Errorf("a tier chain skips a disallowed Go model: %v (%v)", err, chained)
	}

	// A switch onto it, by name, is refused too.
	switchTo := func(id, model string) error {
		_, err := w.device.Mesh.SwitchAgent(ctx, connect.NewRequest(&v1.SwitchAgentRequest{Agent: id, Model: model}))
		return err
	}
	refused(switchTo(a.Id, "opencode-go/glm-5.3"), "a switch to a named GLM on Go")

	// The quota move (`--next`) skips it: from the free DeepSeek, the next model is beam, not the GLM after it.
	w.set(t, "tiers.opencode.mid.model", []any{"opencode/deepseek-v4.1-flash-free", "opencode-go/glm-5.3", "opencode/beam-free"})
	moved, err := spawn("quota", "mid", "")
	if err != nil || moved.Model != "opencode/deepseek-v4.1-flash-free" {
		t.Fatalf("started on the free DeepSeek: %v (%v)", err, moved)
	}
	moved = w.opencodeTurn(t, moved, "hello")
	if _, err := w.device.Mesh.SwitchAgent(ctx, connect.NewRequest(&v1.SwitchAgentRequest{Agent: moved.Id, Next: true})); err != nil {
		t.Fatalf("--next: %v", err)
	}
	waitFor(t, "--next past the GLM", func() bool { return w.agent(moved.Id).Model == "opencode/beam-free" })

}

// An agent already on a Go model the host allowed then stops, and later no longer allows, is not resumed onto it: a
// resume that keeps its model is refused with the reason, and the agent stays stopped.
func TestGoModelsResumeRefusedWhenNoLongerListed(t *testing.T) {
	w := startReopen(t, fastPass, goModelsListed)
	ctx := context.Background()
	run := startRun(t, w.device.Mesh, "")
	res, err := w.device.Mesh.SpawnAgent(ctx, connect.NewRequest(&v1.SpawnAgentRequest{About: "test worker",
		RunId: run.Id, Repo: gitRepo(t), Slug: "go-resume", Role: v1.AgentRole_AGENT_ROLE_WORKER, Kind: opencode.Kind,
		Model: "opencode-go/deepseek-v4.1-flash"}))
	if err != nil {
		t.Fatal(err)
	}
	a := w.waitState(res.Msg.Agent.Id, v1.AgentState_AGENT_STATE_IDLE)
	a = w.opencodeTurn(t, a, "hello")
	if _, err := w.device.Mesh.RetireAgent(ctx, connect.NewRequest(&v1.RetireAgentRequest{Agent: a.Id})); err != nil {
		t.Fatal(err)
	}
	w.waitState(a.Id, v1.AgentState_AGENT_STATE_RETIRED)
	w.set(t, "opencode.go_models", []any{})
	_, err = w.device.Mesh.ResumeAgent(ctx, connect.NewRequest(&v1.ResumeAgentRequest{Agent: a.Id}))
	if err == nil || connect.CodeOf(err) != connect.CodeFailedPrecondition || !strings.Contains(err.Error(), "opencode.go_models") {
		t.Errorf("a resume onto a now-disallowed Go model: want FailedPrecondition naming opencode.go_models, got %v", err)
	}
	if got := w.agent(a.Id); got.State != v1.AgentState_AGENT_STATE_RETIRED {
		t.Errorf("the refused resume started it: %v", got.State)
	}
}

// An asker and a reviewer pick skip a disallowed Go model in their list, and an asker resumed onto one the host no
// longer allows is refused.
func TestGoModelsAskerAndReviewerSkipDisallowed(t *testing.T) {
	w := startReviews(t, fastPass, goModelsListed)
	ctx := context.Background()
	w.set(t, "roles.asker.kinds", []any{"opencode"})
	w.set(t, "roles.asker.opencode.model", []any{"opencode-go/glm-5.3", "opencode-go/deepseek-v4.1-flash", "opencode/deepseek-v4.1-flash-free"})

	res := w.ask(t, &v1.AskRequest{Repo: w.pr.repo, Body: "what is this repo?"})
	if len(res.Agents) != 1 || res.Agents[0].Model != "opencode-go/deepseek-v4.1-flash" {
		t.Fatalf("the asker should skip the GLM for DeepSeek on Go, got %v (notes %v)", res.Agents, res.Notes)
	}
	asker := res.Agents[0]
	w.waitState(asker.Id, v1.AgentState_AGENT_STATE_IDLE)

	// A reviewer round's OpenCode slot takes the allowed Go model too.
	w.set(t, "review.reviewers.small", []any{[]any{"opencode"}})
	w.set(t, "tiers.opencode.mid.model", []any{"opencode-go/glm-5.3", "opencode-go/deepseek-v4.1-flash", "opencode/deepseek-v4.1-flash-free"})
	w.pr.push(t, "the feature")
	round := w.ask(t, &v1.AskRequest{Repo: w.pr.repo, Review: "7", Size: "small", Tier: "mid", Reviewers: "auto"})
	if len(round.Agents) != 1 || round.Agents[0].Model != "opencode/deepseek-v4.1-flash-free" {
		t.Fatalf("a reviewer should skip the GLM and start on the free DeepSeek variant, got %v (notes %v)", round.Agents, round.Notes)
	}

	// The asker is stopped and the host no longer allows its model: a resume is refused.
	if _, err := w.asRoot.RetireAgent(ctx, connect.NewRequest(&v1.RetireAgentRequest{Agent: asker.Id})); err != nil {
		t.Fatal(err)
	}
	w.waitState(asker.Id, v1.AgentState_AGENT_STATE_RETIRED)
	w.set(t, "opencode.go_models", []any{})
	_, err := w.device.Mesh.ResumeAgent(ctx, connect.NewRequest(&v1.ResumeAgentRequest{Agent: asker.Id}))
	if err == nil || connect.CodeOf(err) != connect.CodeFailedPrecondition || !strings.Contains(err.Error(), "opencode.go_models") {
		t.Errorf("a resumed asker onto a now-disallowed Go model: want FailedPrecondition naming opencode.go_models, got %v", err)
	}
}

// A peer asker (and a plain one) named onto a Go model the host doesn't allow is refused: a worker spawning an
// asker with --model opencode-go/kimi-… never starts it.
func TestGoModelsPeerAskerRefused(t *testing.T) {
	w := startPeers(t)
	up := newUpstream(t, "alpha")
	p := w.add(t, &v1.AddPeerRequest{Meta: meta(""), Source: up.url(), Group: "g"})
	ctx := context.Background()
	for name, req := range map[string]*v1.AskRequest{
		"a peer asker on Kimi on Go":  {Peers: p.Name, Body: "q", NoRefresh: true, Kind: "opencode", Model: "opencode-go/kimi-k3.1-pro"},
		"a plain asker on Kimi on Go": {Repo: w.pr.repo, Body: "q", Kind: "opencode", Model: "opencode-go/kimi-k3.1-pro"},
	} {
		_, err := w.asRoot.Ask(ctx, connect.NewRequest(req))
		if err == nil || !strings.Contains(err.Error(), "opencode.go_models") {
			t.Errorf("%s: want a refusal naming opencode.go_models, got %v", name, err)
		}
	}
}

// Retiring a worker retires the peer askers it spawned, and a retired parent's asker is never revived by hand.
func TestRetiringAWorkerRetiresItsPeerAskersAndTheyStayRetired(t *testing.T) {
	w := startPeers(t)
	ctx := context.Background()
	up := newUpstream(t, "alpha")
	p := w.add(t, &v1.AddPeerRequest{Meta: meta(""), Source: up.url(), Group: "g"})
	wk := w.worker(t, "parent")
	wc := w.as(w.token(t, wk.Id))
	res, err := wc.Ask(ctx, connect.NewRequest(&v1.AskRequest{Peers: p.Name, Body: "q", NoRefresh: true}))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Msg.Agents) != 1 || res.Msg.Agents[0].ParentId != wk.Id || !res.Msg.Agents[0].Peer {
		t.Fatalf("the worker's peer asker: %v", res.Msg.Agents)
	}
	asker := res.Msg.Agents[0]
	if _, err := w.asRoot.RetireAgent(ctx, connect.NewRequest(&v1.RetireAgentRequest{Agent: wk.Id})); err != nil {
		t.Fatal(err)
	}
	w.waitState(asker.Id, v1.AgentState_AGENT_STATE_RETIRED)
	_, err = w.device.Mesh.ResumeAgent(ctx, connect.NewRequest(&v1.ResumeAgentRequest{Agent: asker.Id}))
	if err == nil || !strings.Contains(err.Error(), "does not outlive its parent") {
		t.Errorf("a resume of a retired parent's asker: want a refusal, got %v", err)
	}
}

// A quota move whose chain ends in a disallowed Go model has nowhere to go: it is refused, never landing on it.
func TestGoModelNextRefusedAtTheEndOfTheChain(t *testing.T) {
	w := startReopen(t, fastPass, goModelsListed)
	ctx := context.Background()
	run := startRun(t, w.device.Mesh, "")
	repo := gitRepo(t)
	w.set(t, "tiers.opencode.mid.model", []any{"opencode/deepseek-v4.1-flash-free", "opencode-go/glm-5.3"})
	res, err := w.device.Mesh.SpawnAgent(ctx, connect.NewRequest(&v1.SpawnAgentRequest{About: "test worker",
		RunId: run.Id, Repo: repo, Slug: "go-last", Role: v1.AgentRole_AGENT_ROLE_WORKER, Kind: opencode.Kind, Tier: "mid"}))
	if err != nil {
		t.Fatal(err)
	}
	a := w.opencodeTurn(t, w.waitState(res.Msg.Agent.Id, v1.AgentState_AGENT_STATE_IDLE), "hello")
	if a.Model != "opencode/deepseek-v4.1-flash-free" {
		t.Fatalf("started on %q", a.Model)
	}
	_, err = w.device.Mesh.SwitchAgent(ctx, connect.NewRequest(&v1.SwitchAgentRequest{Agent: a.Id, Next: true}))
	if err == nil || !strings.Contains(err.Error(), "opencode.go_models") {
		t.Errorf("--next onto the last, disallowed Go model: want a refusal naming opencode.go_models, got %v", err)
	}
	if got := w.agent(a.Id); got.Model != "opencode/deepseek-v4.1-flash-free" {
		t.Errorf("the refused --next moved it to %q", got.Model)
	}
}

// A task sent to a stopped agent on a Go model the host no longer allows is stored (not lost to a failed write), and
// the send says why it stayed stopped.
func TestGoModelSendToAStoppedAgentStoresTheTaskAndTheReason(t *testing.T) {
	w := startReviews(t, fastPass, goModelsListed)
	ctx := context.Background()
	res, err := w.asRoot.SpawnAgent(ctx, connect.NewRequest(&v1.SpawnAgentRequest{About: "test worker",
		RunId: w.run.Id, Repo: w.pr.repo, Slug: "go-stopped", Role: v1.AgentRole_AGENT_ROLE_WORKER, Kind: opencode.Kind,
		Model: "opencode-go/deepseek-v4.1-flash"}))
	if err != nil {
		t.Fatal(err)
	}
	a := w.opencodeTurn(t, w.waitState(res.Msg.Agent.Id, v1.AgentState_AGENT_STATE_IDLE), "hello")
	if _, err := w.asRoot.RetireAgent(ctx, connect.NewRequest(&v1.RetireAgentRequest{Agent: a.Id})); err != nil {
		t.Fatal(err)
	}
	w.waitState(a.Id, v1.AgentState_AGENT_STATE_RETIRED)
	w.set(t, "opencode.go_models", []any{})
	sent, err := w.asRoot.SendMessage(ctx, connect.NewRequest(&v1.SendMessageRequest{To: a.Id, Type: v1.MessageType_MESSAGE_TYPE_TASK, Body: "one more thing"}))
	if err != nil {
		t.Fatalf("a send must store the task, not fail: %v", err)
	}
	if sent.Msg.Resumed != nil || !strings.Contains(sent.Msg.ResumeError, "opencode.go_models") {
		t.Errorf("a task to the stopped agent: resumed %v, reason %q", sent.Msg.Resumed, sent.Msg.ResumeError)
	}
	if got := w.agent(a.Id); got.State != v1.AgentState_AGENT_STATE_RETIRED {
		t.Errorf("the agent left %v", got.State)
	}
}

// An OpenCode root that names no tier or model runs on OpenCode's own default, which the daemon can't check: refused.
func TestGoModelOpenCodeRootWithNoModelRefused(t *testing.T) {
	w := startReopen(t, fastPass, goModelsListed)
	ctx := context.Background()
	run := startRun(t, w.device.Mesh, "")
	_, err := w.device.Mesh.SpawnAgent(ctx, connect.NewRequest(&v1.SpawnAgentRequest{About: "test root",
		RunId: run.Id, Repo: gitRepo(t), Slug: "oc-root", Role: v1.AgentRole_AGENT_ROLE_ROOT, Kind: opencode.Kind}))
	if err == nil || connect.CodeOf(err) != connect.CodeInvalidArgument || !strings.Contains(err.Error(), "opencode.go_models") {
		t.Errorf("an OpenCode root with no tier or model: want InvalidArgument naming opencode.go_models, got %v", err)
	}
}
