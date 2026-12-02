package daemon_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
)

// handoverPlanner starts a Claude planner on strong, reports a plan, and returns it.
func (w *reviewWorld) planFile(a *v1.Agent) string {
	return filepath.Join(w.state, "runs", a.RunId, "plans", a.Name+".md")
}

func handoverPlanner(t *testing.T, w *reviewWorld) *v1.Agent {
	return handoverPlannerNamed(t, w, "plan")
}

func handoverPlannerNamed(t *testing.T, w *reviewWorld, slug string) *v1.Agent {
	t.Helper()
	p := w.spawnUnder(t, w.asRoot, slug, &v1.SpawnAgentRequest{About: "test planner", Role: v1.AgentRole_AGENT_ROLE_WORKER, Kind: "claude", Tier: "strong", Plan: true, Task: "plan it"})
	readInbox(t, w.as(w.token(t, p.Id)))
	w.report(t, p, v1.MessageType_MESSAGE_TYPE_PLAN)
	return p
}

// Approving a plan onto another CLI spawns an executor on its own worktree and branch from the planner's base, links
// the two, and leaves the planner read-only; sending between them works both ways, and retiring the executor retires
// the planner.
func TestApproveHandsAPlanToAnotherCLI(t *testing.T) {
	t.Parallel()
	w := startReviews(t, fastPass)
	ctx := context.Background()
	p := handoverPlanner(t, w)
	res, err := w.asRoot.ApproveAgent(ctx, connect.NewRequest(&v1.ApproveAgentRequest{Agent: p.Id, Kind: opencode.Kind, Tier: "mid"}))
	if err != nil {
		t.Fatal(err)
	}
	exec := res.Msg.Executor
	if exec == nil || exec.Kind != opencode.Kind || exec.Id == p.Id || exec.PlannerId != p.Id {
		t.Fatalf("executor = %v", exec)
	}
	if exec.ParentId != p.ParentId {
		t.Errorf("executor parent = %q, want the planner's %q", exec.ParentId, p.ParentId)
	}
	if exec.Model == "" || exec.Tier != "mid" {
		t.Errorf("executor runs %q on tier %q", exec.Model, exec.Tier)
	}
	plan := w.agent(p.Id)
	if plan.Phase != v1.AgentPhase_AGENT_PHASE_PLANNING || !plan.DenyEdits || plan.ExecutorId != exec.Id {
		t.Errorf("planner after the hand-over: phase %v, deny %v, executor %q", plan.Phase, plan.DenyEdits, plan.ExecutorId)
	}
	if task := w.task(t, exec.Id); !strings.Contains(task, "execute the approved plan") || !strings.Contains(task, "mesh send planner") {
		t.Errorf("executor task = %q", task)
	}
	if _, err := os.Stat(w.planFile(p)); err != nil {
		t.Errorf("plan file: %v", err)
	}

	// Both ways between the planner and the executor.
	ex := w.as(w.token(t, exec.Id))
	readInbox(t, ex)
	if _, err := ex.SendMessage(ctx, connect.NewRequest(&v1.SendMessageRequest{To: "planner", Type: v1.MessageType_MESSAGE_TYPE_QUESTION, Body: "which file?"})); err != nil {
		t.Fatalf("executor -> planner: %v", err)
	}
	pc := w.as(w.token(t, p.Id))
	if _, err := pc.SendMessage(ctx, connect.NewRequest(&v1.SendMessageRequest{To: "executor", Type: v1.MessageType_MESSAGE_TYPE_ANSWER, Body: "src/a.ts"})); err != nil {
		t.Fatalf("planner -> executor: %v", err)
	}
	other := w.spawnUnder(t, w.asRoot, "other", &v1.SpawnAgentRequest{About: "third", Role: v1.AgentRole_AGENT_ROLE_WORKER, Kind: "claude", Tier: "mid"})
	readInbox(t, w.as(w.token(t, other.Id)))
	if _, err := w.as(w.token(t, other.Id)).SendMessage(ctx, connect.NewRequest(&v1.SendMessageRequest{To: "planner", Type: v1.MessageType_MESSAGE_TYPE_QUESTION, Body: "x"})); err == nil {
		t.Errorf("a third agent must not reach the planner")
	}

	// Retiring the executor retires the planner.
	if _, err := w.asRoot.RetireAgent(ctx, connect.NewRequest(&v1.RetireAgentRequest{Agent: exec.Id})); err != nil {
		t.Fatal(err)
	}
	w.waitState(p.Id, v1.AgentState_AGENT_STATE_RETIRED)
	waitFor(t, "the planner's process stopped", func() bool { return w.agent(p.Id).TerminalId == "" })
}

// A stopped planner is not handed over, and --keep-model goes with approving the planner itself.
func TestApproveKindRefusesAStoppedPlannerAndKeepModel(t *testing.T) {
	t.Parallel()
	w := startReviews(t, fastPass)
	ctx := context.Background()
	p := handoverPlanner(t, w)
	if _, err := w.asRoot.RetireAgent(ctx, connect.NewRequest(&v1.RetireAgentRequest{Agent: p.Id})); err != nil {
		t.Fatal(err)
	}
	w.waitState(p.Id, v1.AgentState_AGENT_STATE_RETIRED)
	if _, err := w.asRoot.ApproveAgent(ctx, connect.NewRequest(&v1.ApproveAgentRequest{Agent: p.Id, Kind: opencode.Kind, Tier: "mid"})); err == nil ||
		connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Errorf("approve --kind on a stopped planner: want FailedPrecondition, got %v", err)
	}
	p2 := handoverPlannerNamed(t, w, "plan2")
	if _, err := w.asRoot.ApproveAgent(ctx, connect.NewRequest(&v1.ApproveAgentRequest{Agent: p2.Id, Kind: opencode.Kind, KeepModel: true})); err == nil ||
		connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("approve --kind --keep-model: want InvalidArgument, got %v", err)
	}
}

// Approving a plan onto another CLI on an agent that is not planning is refused.
func TestApproveKindRefusedOnANonPlanner(t *testing.T) {
	t.Parallel()
	w := startReviews(t, fastPass)
	ctx := context.Background()
	a := w.spawnUnder(t, w.asRoot, "exec", &v1.SpawnAgentRequest{About: "test worker", Role: v1.AgentRole_AGENT_ROLE_WORKER, Kind: "claude", Tier: "mid"})
	_, err := w.asRoot.ApproveAgent(ctx, connect.NewRequest(&v1.ApproveAgentRequest{Agent: a.Id, Kind: opencode.Kind, Tier: "mid"}))
	if err == nil || connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Errorf("approve --kind on an agent with no plan phase: want FailedPrecondition, got %v", err)
	}
}

// The executor makes the PR, so it inherits the planner's security mark, and `--security` at the hand-over marks it.
func TestAHandOverCarriesTheSecurityMarkToTheExecutor(t *testing.T) {
	t.Parallel()
	w := startReviews(t, fastPass)
	ctx := context.Background()
	for name, c := range map[string]struct{ spawned, approved bool }{"spawned": {true, false}, "approved": {false, true}} {
		p := w.spawnUnder(t, w.asRoot, "plan-"+name, &v1.SpawnAgentRequest{About: "test planner", Role: v1.AgentRole_AGENT_ROLE_WORKER, Kind: "claude", Tier: "strong", Plan: true, Task: "plan it", Security: c.spawned})
		readInbox(t, w.as(w.token(t, p.Id)))
		w.report(t, p, v1.MessageType_MESSAGE_TYPE_PLAN)
		res, err := w.asRoot.ApproveAgent(ctx, connect.NewRequest(&v1.ApproveAgentRequest{Agent: p.Id, Kind: opencode.Kind, Tier: "mid", Security: c.approved}))
		if err != nil {
			t.Fatal(err)
		}
		if !res.Msg.Executor.Security {
			t.Errorf("%s: the executor is not marked security-sensitive: %v", name, res.Msg.Executor)
		}
	}
}
