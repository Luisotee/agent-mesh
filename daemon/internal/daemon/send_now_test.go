package daemon_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/daemon"
)

func promptNow(c agentmeshv1connect.MeshServiceClient, agent, text, mid string) (*v1.PromptAgentResponse, error) {
	res, err := c.PromptAgent(context.Background(), connect.NewRequest(&v1.PromptAgentRequest{Meta: meta(mid), Agent: agent, Text: text, SendNow: true}))
	if err != nil {
		return nil, err
	}
	return res.Msg, nil
}

// TestSendNowPushesAClaudeTurnAside: a prompt sent now goes in with Claude's chat:sendNow chord (Ctrl+X, Ctrl+S) while
// a turn runs, ahead of what is queued, and is never queued itself; over a draft (or while someone types) it queues instead, typed over neither.
func TestSendNowPushesAClaudeTurnAside(t *testing.T) {
	log := filepath.Join(t.TempDir(), "in.log")
	h, a := chatDaemon(t, map[string]string{"FAKECLAUDE_ESC": "1", "FAKECLAUDE_INPUT_LOG": log})

	h.typeInto(a, "/hold\r")
	h.waitState(a.Id, v1.AgentState_AGENT_STATE_WORKING)
	if err := h.prompt(a.Id, "later"); err != nil { // queued behind the turn
		t.Fatal(err)
	}
	time.Sleep(1600 * time.Millisecond) // the typing above is quiet again
	res, err := promptNow(h.device.Mesh, a.Id, "urgent", "now-1")
	if err != nil {
		t.Fatal(err)
	}
	if res.Queued != nil {
		t.Fatalf("a prompt sent now was queued: %v", res.Queued)
	}
	h.waitTranscript(a.Id, "urgent")
	h.waitTranscript(a.Id, "later") // the queue goes on after it, at the agent's next idle
	lines := typedLines(t, log)
	var urgent, later = -1, -1
	for i, l := range lines {
		switch l {
		case "urgent":
			urgent = i
		case "later":
			later = i
		}
	}
	if urgent < 0 || later < 0 || urgent > later {
		t.Errorf("send-now went in %d, the queued prompt %d: %v", urgent, later, lines)
	}
	h.waitState(a.Id, v1.AgentState_AGENT_STATE_IDLE)

	// A retry of the same request is answered from the record: typed once.
	if _, err := promptNow(h.device.Mesh, a.Id, "urgent", "now-1"); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, l := range typedLines(t, log) {
		if l == "urgent" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("urgent was typed %d times", n)
	}

	// At its prompt send-now types as usual. Over a draft it is neither typed nor refused: it queues, held
	// for the running turn, and the draft is left alone.
	if _, err := promptNow(h.device.Mesh, a.Id, "idle-now", "now-2"); err != nil {
		t.Fatal(err)
	}
	h.waitTranscript(a.Id, "idle-now")
	h.waitState(a.Id, v1.AgentState_AGENT_STATE_IDLE)
	h.typeInto(a, "/hold\r")
	h.waitState(a.Id, v1.AgentState_AGENT_STATE_WORKING)
	time.Sleep(1600 * time.Millisecond)
	h.typeInto(a, "half a thought") // a draft, not submitted
	time.Sleep(1600 * time.Millisecond)
	res, err = promptNow(h.device.Mesh, a.Id, "over-it", "now-3")
	if err != nil {
		t.Fatal(err)
	}
	if res.Queued == nil || res.Queued.Text != "over-it" || res.Queued.Held != "working" {
		t.Fatalf("send-now over a draft = %v, want it queued held working", res.Queued)
	}
	time.Sleep(300 * time.Millisecond) // a delivery pass gets its chance to mistype it over the draft
	if hasLine(typedLines(t, log), "over-it") {
		t.Errorf("a send-now over a draft was typed: %v", typedLines(t, log))
	}
	if got := h.prompts(a.Id); len(got) != 1 || got[0].Text != "over-it" {
		t.Errorf("queued prompts = %v, want only over-it", got)
	}
}

// TestSendNowInterruptsAnAgyTurnThenTypes: agy joins a send-now prompt to its running turn with Alt+M (Esc m in
// one write): the prompt is answered as part of the turn and nothing is interrupted.
func TestSendNowInterruptsAnAgyTurnThenTypes(t *testing.T) {
	w := startReopen(t, func(c *daemon.AgentConfig) { c.Env["FAKEAGY_ESC"] = "1" })
	run := startRun(t, w.device.Mesh, "")
	a, _ := w.agyRoot(t, run.Id)
	w.typeInto(a, "/hold\r")
	w.waitState(a.Id, v1.AgentState_AGENT_STATE_WORKING)
	time.Sleep(1600 * time.Millisecond)
	res, err := promptNow(w.device.Mesh, a.Id, "urgent", "agy-now")
	if err != nil || res.Queued != nil {
		t.Fatalf("send-now to agy: %v, %v", res, err)
	}
	waitFor(t, "the prompt to run", func() bool { return strings.Contains(w.screen(t, a), "done: urgent") })
	if strings.Contains(w.screen(t, a), "Interrupted") {
		t.Errorf("the turn was interrupted instead of joined: %q", w.screen(t, a))
	}
	w.waitState(a.Id, v1.AgentState_AGENT_STATE_IDLE)
}

// TestSendNowInterruptsAnOpenCodeTurnThenTypes: OpenCode takes two Escs, then the prompt.
func TestSendNowInterruptsAnOpenCodeTurnThenTypes(t *testing.T) {
	w := startReopen(t, func(c *daemon.AgentConfig) { c.Env["FAKEOPENCODE_ESC"] = "1" })
	run := startRun(t, w.device.Mesh, "")
	a, _ := w.opencodeRoot(t, run.Id)
	w.opencodeTurn(t, a, "/hold")
	time.Sleep(1600 * time.Millisecond)
	res, err := promptNow(w.device.Mesh, a.Id, "urgent", "oc-now")
	if err != nil || res.Queued != nil {
		t.Fatalf("send-now to OpenCode: %v, %v", res, err)
	}
	waitFor(t, "the prompt to run", func() bool { return strings.Contains(w.screen(t, a), "done: urgent") })
	w.waitState(a.Id, v1.AgentState_AGENT_STATE_IDLE)
}
