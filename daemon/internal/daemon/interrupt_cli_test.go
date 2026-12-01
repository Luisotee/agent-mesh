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

func (w *reopenWorld) interrupt(t *testing.T, a *v1.Agent, mid string) (*v1.InterruptAgentResponse, error) {
	t.Helper()
	res, err := w.device.Mesh.InterruptAgent(context.Background(), connect.NewRequest(&v1.InterruptAgentRequest{Meta: meta(mid), Agent: a.Id}))
	if err != nil {
		return nil, err
	}
	return res.Msg, nil
}

// TestInterruptStopsAnAgyTurn: agy 1.5.20 stops a turn on one Esc and fires no Stop hook, so the daemon records the
// turn's end itself from the empty box; at its prompt an agent gets no key (a second Esc there warns about rewind).
func TestInterruptStopsAnAgyTurn(t *testing.T) {
	w := startReopen(t, func(c *daemon.AgentConfig) { c.Env["FAKEAGY_ESC"] = "1" })
	run := startRun(t, w.device.Mesh, "")
	a, _ := w.agyRoot(t, run.Id)
	if res, err := w.interrupt(t, a, "agy-idle"); err != nil || !res.Stopped {
		t.Fatalf("interrupting an idle agy: %v, %v", res, err)
	}
	if strings.Contains(w.screen(t, a), "press esc again to rewind") {
		t.Fatal("an Esc was sent to an idle agy")
	}
	w.typeInto(a, "/hold\r")
	w.waitState(a.Id, v1.AgentState_AGENT_STATE_WORKING)
	time.Sleep(1600 * time.Millisecond) // the typing is quiet again
	if res, err := w.interrupt(t, a, "agy-work"); err != nil || !res.Stopped {
		t.Fatalf("interrupting an agy turn: %v, %v", res, err)
	}
	w.waitState(a.Id, v1.AgentState_AGENT_STATE_IDLE)
	if !strings.Contains(w.screen(t, a), "Interrupted") {
		t.Errorf("the Esc did not reach agy: %q", w.screen(t, a))
	}
	if again, err := w.interrupt(t, a, "agy-work"); err != nil || !again.Stopped {
		t.Errorf("a retried interrupt: %v, %v", again, err)
	}
}

// TestInterruptStopsAnOpenCodeTurnWithTwoEscs: OpenCode 1.19.6 arms its interrupt with the first Esc and stops the
// turn on the second.
func TestInterruptStopsAnOpenCodeTurnWithTwoEscs(t *testing.T) {
	w := startReopen(t, func(c *daemon.AgentConfig) { c.Env["FAKEOPENCODE_ESC"] = "1" })
	run := startRun(t, w.device.Mesh, "")
	a, _ := w.opencodeRoot(t, run.Id)
	if res, err := w.interrupt(t, a, "oc-idle"); err != nil || !res.Stopped {
		t.Fatalf("interrupting an idle OpenCode: %v, %v", res, err)
	}
	w.opencodeTurn(t, a, "/hold")
	time.Sleep(1600 * time.Millisecond)
	if res, err := w.interrupt(t, a, "oc-work"); err != nil || !res.Stopped {
		t.Fatalf("interrupting an OpenCode turn: %v, %v", res, err)
	}
	w.waitState(a.Id, v1.AgentState_AGENT_STATE_IDLE)
	if s := w.screen(t, a); !strings.Contains(s, "esc again to interrupt") || !strings.Contains(s, "aborted") {
		t.Errorf("two Escs did not abort the turn: %q", s)
	}
}

// TestInterruptRefusesACLIWithNoKnownKey: Copilot's interrupt is not verified live, so it has no capability.
func TestInterruptRefusesACLIWithNoKnownKey(t *testing.T) {
	w := startReopen(t)
	run := startRun(t, w.device.Mesh, "")
	res, err := w.device.Mesh.SpawnAgent(context.Background(), connect.NewRequest(&v1.SpawnAgentRequest{About: "test worker",
		RunId: run.Id, Repo: gitRepo(t), Slug: "cp", Role: v1.AgentRole_AGENT_ROLE_ROOT, Kind: "copilot", Tier: "light"}))
	if err != nil {
		t.Skipf("copilot not spawnable here: %v", err)
	}
	if _, err := w.interrupt(t, res.Msg.Agent, "cp-1"); connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Fatalf("interrupting copilot: %v", err)
	}
}

// TestOpenCodeBareTemplateCommandGetsItsSecondEnter: the `/` popup of OpenCode swallows the first Enter of a bare
// prompt-template command (`/init`) to complete it into the box, so the daemon presses a second; an action command
// that ran on the first Enter leaves nothing to confirm.
func TestOpenCodeBareTemplateCommandGetsItsSecondEnter(t *testing.T) {
	w := startReopen(t, func(c *daemon.AgentConfig) { c.Env["FAKEOPENCODE_POPUP"] = "1" })
	run := startRun(t, w.device.Mesh, "")
	a, _ := w.opencodeRoot(t, run.Id)
	prompt := func(text string) {
		t.Helper()
		waitFor(t, "the prompt "+text+" to be accepted", func() bool {
			_, err := w.device.Mesh.PromptAgent(context.Background(), connect.NewRequest(&v1.PromptAgentRequest{Meta: meta("p-" + text), Agent: a.Id, Text: text}))
			return err == nil
		})
	}
	prompt("/init")
	waitFor(t, "/init to run", func() bool { return strings.Contains(w.screen(t, a), "done: /init") })
	w.waitState(a.Id, v1.AgentState_AGENT_STATE_IDLE)
	prompt("/review the diff") // an argument: the first Enter submits it
	waitFor(t, "/review to run", func() bool { return strings.Contains(w.screen(t, a), "done: /review the diff") })
}

// TestOpenCodeSessionOnlyCommandsWaitForASession: before the first prompt OpenCode answers `No matching items` to
// them, so the composer's list leaves them out.
func TestOpenCodeSessionOnlyCommandsWaitForASession(t *testing.T) {
	w := startReopen(t)
	run := startRun(t, w.device.Mesh, "")
	a, _ := w.opencodeRoot(t, run.Id)
	names := func() map[string]bool {
		res, err := w.device.Mesh.ListAgentCommands(context.Background(), connect.NewRequest(&v1.ListAgentCommandsRequest{Agent: a.Id}))
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]bool{}
		for _, c := range res.Msg.Commands {
			out[c.Name] = true
		}
		return out
	}
	if got := names(); !got["help"] || got["timestamps"] || got["rename"] || got["compact"] {
		t.Errorf("before a session: help %v, timestamps %v, rename %v, compact %v", got["help"], got["timestamps"], got["rename"], got["compact"])
	}
	w.opencodeTurn(t, a, "hello")
	waitFor(t, "the session id", func() bool { return w.agent(a.Id).SessionId != "" })
	if got := names(); !got["timestamps"] || !got["rename"] {
		t.Errorf("with a session the commands are back: timestamps %v, rename %v", got["timestamps"], got["rename"])
	}
}
