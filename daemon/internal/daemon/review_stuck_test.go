package daemon_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/daemon"
	"github.com/Luisotee/agent-mesh/daemon/internal/testutil/shortdir"
)

// A reviewer whose CLI never starts (a launch that hangs) is retired after `review.stuck_after`, and the next family
// takes its place in the same round: the answer comes from it, not at `ask.timeout`.
func TestAStuckReviewerIsReplacedByTheNextFamily(t *testing.T) {
	t.Parallel()
	dir, err := shortdir.Make("stuck-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	hang := filepath.Join(dir, "hang")
	w := startReviews(t, func(c *daemon.AgentConfig) { c.Env["FAKECLAUDE_HANG_FILE"] = hang })
	if err := os.WriteFile(hang, nil, 0o644); err != nil { // after the lead started: a launch from here on hangs
		t.Fatal(err)
	}
	w.set(t, "review.stuck_after", 2)
	w.pr.push(t, "the feature")
	res := w.ask(t, &v1.AskRequest{Repo: w.pr.repo, Review: "7", Size: "small", Tier: "mid", Reviewers: "claude"})
	if len(res.Agents) != 1 || res.Agents[0].Kind != "claude" {
		t.Fatalf("the round starts on claude: %v", res.Agents)
	}
	stuck := res.Agents[0]
	var cur *v1.Ask
	waitFor(t, "the stuck member replaced", func() bool {
		cur, _ = w.d.Store().Read(context.Background()).GetAsk(res.Ask.Id)
		return cur != nil && len(cur.Members) == 2
	})
	m0, m1 := cur.Members[0], cur.Members[1]
	if m0.Type != "stuck" || m0.Status != v1.AskMemberStatus_ASK_MEMBER_STATUS_SETTLED || !strings.Contains(m0.Line, "replaced by "+m1.Name) ||
		m1.Kind == "claude" || m1.Status != v1.AskMemberStatus_ASK_MEMBER_STATUS_PENDING {
		t.Fatalf("members: %v | %v", m0, m1)
	}
	waitFor(t, "the stuck reviewer retired", func() bool {
		a, err := w.d.Store().Read(context.Background()).GetAgent(stuck.Id)
		return err == nil && stopped(a)
	})
	w.quiet(t, m1.AgentId)
	w.say(t, m1.AgentId, v1.MessageType_MESSAGE_TYPE_DONE, "finding")
	waitFor(t, "the round's message", func() bool { return len(w.answers(t)) == 1 })
	if end, _ := w.d.Store().Read(context.Background()).GetAsk(res.Ask.Id); end.Status != v1.AskStatus_ASK_STATUS_FINISHED || end.Members[1].Status != v1.AskMemberStatus_ASK_MEMBER_STATUS_ANSWERED {
		t.Errorf("the round after the replacement answered: %v", end)
	}
}

// review.stuck_after 0 turns the pass off: the silent reviewer stays.
func TestAStuckReviewerStaysWhenTheReplacementIsOff(t *testing.T) {
	t.Parallel()
	dir, err := shortdir.Make("stuck-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	hang := filepath.Join(dir, "hang")
	w := startReviews(t, func(c *daemon.AgentConfig) { c.Env["FAKECLAUDE_HANG_FILE"] = hang })
	os.WriteFile(hang, nil, 0o644)
	w.set(t, "review.stuck_after", 0)
	w.pr.push(t, "the feature")
	res := w.ask(t, &v1.AskRequest{Repo: w.pr.repo, Review: "7", Size: "small", Tier: "mid", Reviewers: "claude"})
	time.Sleep(1500 * time.Millisecond) // a few passes (AccountEvery is 100 ms): nothing to wait for, the absence is the point
	cur, _ := w.d.Store().Read(context.Background()).GetAsk(res.Ask.Id)
	if len(cur.Members) != 1 || cur.Members[0].Status != v1.AskMemberStatus_ASK_MEMBER_STATUS_PENDING {
		t.Errorf("with the setting 0 the member is left: %v", cur.Members)
	}
}
