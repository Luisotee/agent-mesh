package daemon_test

import (
	"context"
	"strings"
	"testing"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/daemon"
)

// A reset types /clear and then the bootstrap line into a root that swallows the Enter of the first two lines it is
// typed (a CLI that takes the burst as a paste, or is still starting after a /clear): the Enter is pressed again
// once the box is read still holding the line, and the reset is done only after that.
func TestAResetSubmitsLinesWhoseEnterTheRootSwallowed(t *testing.T) {
	t.Parallel()
	w := startReset(t, daemon.ResetTimings{}, func(c *daemon.AgentConfig) {
		c.Env["FAKECLAUDE_BOX"], c.Env["FAKECLAUDE_STUCK_ANY"] = "1", "2"
	})
	ctx := context.Background()
	w.setSetting(t, "root_reset.relaunch", false)
	run := startRun(t, w.device.Mesh, "")
	lead, asLead := w.root(t, run.Id)
	before := w.agent(lead.Id)
	if _, err := asLead.ResetRoot(ctx, connect.NewRequest(&v1.ResetRootRequest{})); err != nil {
		t.Fatal(err)
	}
	after := w.waitReset(t, lead.Id, "done")
	if after.SessionId != before.SessionId+"-cleared" {
		t.Errorf("the /clear was not submitted: session %q", after.SessionId)
	}
	if !strings.Contains(w.typed(), "mesh reset` just gave you a fresh session") {
		t.Errorf("typed %q", w.typed())
	}
}

// A root that never submits what is typed: the reset fails with the reason (a root has no parent to alert, so the
// reset's outcome is what the apps and `mesh brief` show), and is never recorded done.
func TestAResetFailsWhenTheLineStaysInTheInputBox(t *testing.T) {
	t.Parallel()
	w := startReset(t, daemon.ResetTimings{}, func(c *daemon.AgentConfig) {
		c.Env["FAKECLAUDE_BOX"], c.Env["FAKECLAUDE_STUCK_ANY"], c.Env["FAKECLAUDE_STUCK_FOREVER"] = "1", "1", "1"
	})
	ctx := context.Background()
	w.setSetting(t, "root_reset.relaunch", false)
	run := startRun(t, w.device.Mesh, "")
	lead, asLead := w.root(t, run.Id)
	if _, err := asLead.ResetRoot(ctx, connect.NewRequest(&v1.ResetRootRequest{})); err != nil {
		t.Fatal(err)
	}
	after := w.waitReset(t, lead.Id, "failed")
	if r := after.LastReset.Reason; !strings.Contains(r, "/clear") || !strings.Contains(r, "still in the input box") || !strings.Contains(r, "Press Enter") {
		t.Errorf("reason %q", r)
	}
	if strings.Contains(w.typed(), "just gave you a fresh session") {
		t.Errorf("the bootstrap was typed after a /clear that never went: %q", w.typed())
	}
}

func TestSameLineToleratesALongLineThatWasCutWhereItIsDrawn(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("word ", 40)
	for _, tc := range []struct {
		box, want string
		same      bool
	}{
		{"/clear", "/clear", true},
		{"/clear", "/model x", false},
		{strings.TrimSpace(long)[:120], strings.TrimSpace(long), true},
		{"a draft someone is writing", strings.TrimSpace(long), false},
	} {
		if got := daemon.SameLine(tc.box, tc.want); got != tc.same {
			t.Errorf("SameLine(%q, %q) = %v", tc.box, tc.want, got)
		}
	}
}

// A prompt whose line stayed in the box is not a retryable failure: a client that tried again would find the line as a
// draft and queue a duplicate. It is a failed precondition that says what to do; any other typing failure stays
// unavailable.
func TestAPromptLeftInTheBoxIsAFailedPreconditionNotARetry(t *testing.T) {
	t.Parallel()
	a := &v1.Agent{Name: "lead"}
	err := daemon.TypingError(a, daemon.ErrNotSubmitted)
	if connect.CodeOf(err) != connect.CodeFailedPrecondition || !strings.Contains(err.Error(), "Press Enter in its terminal") {
		t.Errorf("a line left in the box = %v, want failed_precondition with the hint", err)
	}
	if got := connect.CodeOf(daemon.TypingError(a, context.DeadlineExceeded)); got != connect.CodeUnavailable {
		t.Errorf("another typing failure = %v, want unavailable", got)
	}
}
