package daemon_test

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/daemon"
)

// A reviewer that is still silent at `ask.timeout` is not dropped with nothing: what it last said is kept in the
// answers file, marked partial, and the round's message says so.
func TestASilentReviewersLastWordsAreKeptAsAPartialAnswerAtTheDeadline(t *testing.T) {
	t.Parallel()
	w := startReviews(t, func(c *daemon.AgentConfig) { c.Env["FAKECLAUDE_TRANSCRIPT"] = "1" })
	w.set(t, "ask.timeout", 3)
	// Nothing replaces or nudges it first: the deadline is what is under test.
	w.set(t, "review.stuck_after", 0)
	w.set(t, "review.idle_after", 0)
	w.set(t, "review.soft_after.small", 0)
	w.pr.push(t, "the feature")
	res := w.ask(t, &v1.AskRequest{Repo: w.pr.repo, Review: "7", Size: "small", Tier: "mid", Reviewers: "claude"})
	w.quiet(t, res.Agents[0].Id) // it took its task and finished the turn, and reported nothing
	waitFor(t, "the round's message", func() bool { return len(w.answers(t)) == 1 })
	msg := w.answers(t)[0].Body
	if !strings.Contains(msg, "PARTIAL") {
		t.Errorf("the round's message does not say a member's answer is partial:\n%s", msg)
	}
	cur, _ := w.d.Store().Read(context.Background()).GetAsk(res.Ask.Id)
	if m := cur.Members[0]; m.Type != "partial" || !strings.Contains(m.Text, "Done:") {
		t.Fatalf("the member: type=%q text=%q", m.Type, m.Text)
	}
	file, err := os.ReadFile(cur.AnswersPath)
	if err != nil || !strings.Contains(string(file), "**partial:**") {
		t.Errorf("the answers file lacks the partial answer: %v\n%s", err, file)
	}
}

// A reviewer still working past the soft deadline is asked once to write its findings, and its asker is told.
func TestASlowReviewerIsAskedOnceForItsFindingsAndTheAskerToldAtOnce(t *testing.T) {
	t.Parallel()
	w := startReviews(t)
	w.set(t, "review.soft_after.small", 2)
	w.set(t, "review.stuck_after", 0)
	w.set(t, "review.idle_after", 0)
	w.pr.push(t, "the feature")
	res := w.ask(t, &v1.AskRequest{Repo: w.pr.repo, Review: "7", Size: "small", Tier: "mid", Reviewers: "claude"})
	rev := res.Agents[0]
	w.quiet(t, rev.Id)
	w.setState(t, rev.Id, v1.AgentState_AGENT_STATE_WORKING)
	waitFor(t, "the nudge and the asker's note", func() bool {
		msgs, _ := w.d.Store().Read(context.Background()).RunMessages(w.run.Id, "", -1)
		var nudge, note int
		for _, m := range msgs {
			switch {
			case m.ToId == rev.Id && strings.Contains(m.Body, "Write your findings now"):
				nudge++
			case m.ToId == w.lead.Id && strings.HasPrefix(m.Body, "[mesh alert nudged "+rev.Id+"]"):
				note++
			}
		}
		return nudge == 1 && note == 1
	})
	// Once: more passes (AccountEvery is 100 ms) ask nothing more; the absence is the point.
	time.Sleep(1500 * time.Millisecond)
	msgs, _ := w.d.Store().Read(context.Background()).RunMessages(w.run.Id, "", -1)
	n := 0
	for _, m := range msgs {
		if m.ToId == rev.Id && strings.Contains(m.Body, "Write your findings now") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("the reviewer was asked %d times", n)
	}
}
