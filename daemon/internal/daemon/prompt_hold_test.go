package daemon_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/daemon"
)

// An OpenCode agent at a permission prompt the daemon holds is NEEDS_INPUT (it has no hook for it, as Claude has):
// its tool-call and activity hooks don't move it off, the prompt's answer sets it working again, and a prompt
// answered at the terminal (the plugin's `permission-ended`, by request id) ends only that prompt.
func TestAnOpenCodeAgentAtAHeldPromptNeedsInputUntilItIsAnswered(t *testing.T) {
	w := startReopen(t, fastPass)
	ctx := context.Background()
	run := startRun(t, w.device.Mesh, "")
	_, asLead := w.root(t, run.Id)
	res, err := asLead.SpawnAgent(ctx, connect.NewRequest(&v1.SpawnAgentRequest{About: "test prompt", Repo: gitRepo(t),
		Slug: "oc-prompt", Kind: "opencode", Tier: "light"}))
	if err != nil {
		t.Fatal(err)
	}
	worker := w.waitState(res.Msg.Agent.Id, v1.AgentState_AGENT_STATE_IDLE)
	asWorker := w.as(w.token(t, worker.Id))
	w.opencodeTurn(t, worker, "/hold")

	ask := func(requestID, summary string) chan *v1.RequestPermissionResponse {
		out := make(chan *v1.RequestPermissionResponse, 1)
		go func() {
			r, err := asWorker.RequestPermission(ctx, connect.NewRequest(&v1.RequestPermissionRequest{Tool: "bash", Summary: summary, ToolUseId: requestID}))
			if err != nil {
				t.Error(err)
				out <- nil
				return
			}
			out <- r.Msg
		}()
		return out
	}
	pending := func(summary string) *v1.PendingPermission {
		var p *v1.PendingPermission
		waitFor(t, "the prompt "+summary, func() bool {
			l, _ := asLead.ListPermissions(ctx, connect.NewRequest(&v1.ListPermissionsRequest{}))
			for _, q := range l.Msg.Permissions {
				if q.Summary == summary {
					p = q
				}
			}
			return p != nil
		})
		return p
	}
	// The plugin names the event as `mesh hook opencode <event>` does, and the payload says it too.
	hook := func(event, payload string) {
		t.Helper()
		if _, err := asWorker.ReportHook(ctx, connect.NewRequest(&v1.ReportHookRequest{Kind: "opencode", EventName: event, Payload: []byte(payload)})); err != nil {
			t.Fatal(err)
		}
	}
	stateIs := func(want v1.AgentState) {
		t.Helper()
		waitForWithinSaying(t, 15*time.Second, "state "+want.String(), func() bool { return w.agent(worker.Id).State == want },
			func() string { a := w.agent(worker.Id); return a.State.String() + " / " + a.StateDetail })
	}

	// Held: NEEDS_INPUT, and the prompt's own wording in the detail.
	first := ask("per_1", "make build")
	p := pending("make build")
	stateIs(v1.AgentState_AGENT_STATE_NEEDS_INPUT)
	if d := w.agent(worker.Id).StateDetail; !strings.HasPrefix(d, "waiting for an answer: ") {
		t.Errorf("the detail is %q", d)
	}
	// An activity hook for another request doesn't move it, and ends no prompt.
	hook("permission-ended", `{"event":"permission-ended","requestID":"per_other"}`)
	time.Sleep(200 * time.Millisecond)
	if st := w.agent(worker.Id).State; st != v1.AgentState_AGENT_STATE_NEEDS_INPUT {
		t.Fatalf("an unrelated activity hook moved the agent to %s", st)
	}
	select {
	case r := <-first:
		t.Fatalf("an unrelated request id ended the prompt: %v", r)
	default:
	}
	// Send now never types into a dialog: while the prompt waits it queues, held at_prompt, instead of refusing.
	queuedRes, qerr := promptNow(w.device.Mesh, worker.Id, "urgent", "now-held")
	if qerr != nil || queuedRes.Queued == nil || queuedRes.Queued.Held != "at_prompt" || queuedRes.Queued.Text != "urgent" {
		t.Fatalf("send-now to an agent at a prompt = %v, %v", queuedRes, qerr)
	}
	if _, err := w.device.Mesh.WithdrawPrompt(ctx, connect.NewRequest(&v1.WithdrawPromptRequest{Meta: meta("now-held-wd"), Agent: worker.Id, PromptId: queuedRes.Queued.Id})); err != nil {
		t.Fatal(err)
	}
	// The root's answer ends the wait and the agent works on.
	if _, err := asLead.DecidePermission(ctx, connect.NewRequest(&v1.DecidePermissionRequest{Meta: meta(""), Id: p.Id, Decision: "allow"})); err != nil {
		t.Fatal(err)
	}
	if r := <-first; r == nil || r.Decision != "allow" {
		t.Fatalf("the hook was answered %v", r)
	}
	stateIs(v1.AgentState_AGENT_STATE_WORKING)

	// Answered at the terminal: the plugin reports the request id, which ends that prompt and clears the state.
	second := ask("per_2", "make test")
	pending("make test")
	stateIs(v1.AgentState_AGENT_STATE_NEEDS_INPUT)
	hook("permission-ended", `{"event":"permission-ended","requestID":"per_2"}`)
	if r := <-second; r == nil || r.Decision != "" {
		t.Errorf("a prompt answered at the terminal got %v", r)
	}
	stateIs(v1.AgentState_AGENT_STATE_WORKING)
	if l, _ := asLead.ListPermissions(ctx, connect.NewRequest(&v1.ListPermissionsRequest{})); len(l.Msg.Permissions) != 0 {
		t.Errorf("prompts still listed: %v", l.Msg.Permissions)
	}

	// A turn that ends takes a held prompt with it.
	third := ask("per_3", "make lint")
	pending("make lint")
	stateIs(v1.AgentState_AGENT_STATE_NEEDS_INPUT)
	hook("idle", `{"event":"idle"}`)
	if r := <-third; r == nil || r.Decision != "" {
		t.Errorf("a prompt of an ended turn got %v", r)
	}
	stateIs(v1.AgentState_AGENT_STATE_IDLE)

	// The terminal's answer to that prompt reported after the turn ended (an abort) doesn't make the agent work again.
	hook("permission-ended", `{"event":"permission-ended","requestID":"per_3"}`)
	time.Sleep(300 * time.Millisecond)
	if st := w.agent(worker.Id).State; st != v1.AgentState_AGENT_STATE_IDLE {
		t.Fatalf("a late permission-ended moved the idle agent to %s", st)
	}
}

// agy's ask_question is a question for the user, held until a device answers it (the hook then prints the answers as a
// denial's reason); while it is held the agent needs input and its other calls' hooks change nothing, and the
// PostToolUse of that call (answered in agy's own dialog) ends it.
func TestAnAgyAskQuestionIsHeldForTheUserAndEndedByItsCall(t *testing.T) {
	w := startReopen(t, func(c *daemon.AgentConfig) { c.Env["FAKEAGY_ESC"] = "1" })
	ctx := context.Background()
	run := startRun(t, w.device.Mesh, "")
	a, asAgent := w.agyRoot(t, run.Id)
	w.typeInto(a, "/hold\r")
	w.waitState(a.Id, v1.AgentState_AGENT_STATE_WORKING)

	input := `{"questions":[{"question":"Which color?","is_multi_select":false,"options":["Red","Blue"]},` +
		`{"question":"Which toppings?","is_multi_select":true,"options":["Cheese","Ham"]}]}`
	ask := func(callID string) chan *v1.RequestPermissionResponse {
		out := make(chan *v1.RequestPermissionResponse, 1)
		go func() {
			r, err := asAgent.RequestPermission(ctx, connect.NewRequest(&v1.RequestPermissionRequest{Tool: "ask_question", ToolUseId: callID, Input: input}))
			if err != nil {
				t.Error(err)
				out <- nil
				return
			}
			out <- r.Msg
		}()
		return out
	}
	pending := func() *v1.PendingPermission {
		var p *v1.PendingPermission
		waitFor(t, "the question to be pending", func() bool {
			l, _ := w.device.Mesh.ListPermissions(ctx, connect.NewRequest(&v1.ListPermissionsRequest{}))
			for _, q := range l.Msg.Permissions {
				if q.AgentId == a.Id {
					p = q
				}
			}
			return p != nil
		})
		return p
	}
	post := func(callID string) {
		t.Helper()
		payload := `{"toolCall":{"id":"` + callID + `","name":"ask_question"}}`
		if _, err := asAgent.ReportHook(ctx, connect.NewRequest(&v1.ReportHookRequest{Kind: "agy", EventName: "PostToolUse", Payload: []byte(payload)})); err != nil {
			t.Fatal(err)
		}
	}
	stateIs := func(want v1.AgentState) {
		t.Helper()
		waitForWithinSaying(t, 15*time.Second, "state "+want.String(), func() bool { return w.agent(a.Id).State == want },
			func() string { x := w.agent(a.Id); return x.State.String() + " / " + x.StateDetail })
	}

	first := ask("call_q1")
	p := pending()
	if p.Kind != v1.PermissionKind_PERMISSION_KIND_QUESTION || !p.ForUser || len(p.Questions) != 2 || !p.Questions[1].MultiSelect {
		t.Fatalf("prompt = %v", p)
	}
	stateIs(v1.AgentState_AGENT_STATE_NEEDS_INPUT)
	post("call_other") // another call ran: nothing changes
	time.Sleep(200 * time.Millisecond)
	if st := w.agent(a.Id).State; st != v1.AgentState_AGENT_STATE_NEEDS_INPUT {
		t.Fatalf("another call's PostToolUse moved the agent to %s", st)
	}
	_, err := w.device.Mesh.DecidePermission(ctx, connect.NewRequest(&v1.DecidePermissionRequest{Meta: meta(""), Id: p.Id, Decision: "allow",
		Answers: []*v1.PromptAnswer{
			{Question: "Which color?", Labels: []string{"Blue"}},
			{Question: "Which toppings?", Labels: []string{"Cheese", "Ham"}, Other: "jam"}}}))
	if err != nil {
		t.Fatal(err)
	}
	r := <-first
	if r == nil || r.Decision != "allow" || r.Answers["Which color?"] != "Blue" || r.Answers["Which toppings?"] != "Cheese, Ham, jam" {
		t.Fatalf("the hook was answered %v", r)
	}
	stateIs(v1.AgentState_AGENT_STATE_WORKING)

	second := ask("call_q2")
	pending()
	stateIs(v1.AgentState_AGENT_STATE_NEEDS_INPUT)
	post("call_q2") // answered in agy's own dialog
	if r := <-second; r == nil || r.Decision != "" {
		t.Errorf("a question answered at the terminal got %v", r)
	}
	stateIs(v1.AgentState_AGENT_STATE_WORKING)
}
