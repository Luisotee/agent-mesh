package daemon_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/daemon"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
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

// A round on the fix commits only (`--since`) stays one when its stuck member is replaced: the replacement is sent the
// narrow diff, not the whole PR.
func TestAReplacementKeepsTheRoundsSince(t *testing.T) {
	t.Parallel()
	dir, err := shortdir.Make("stuck-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	hang := filepath.Join(dir, "hang")
	w := startReviews(t, func(c *daemon.AgentConfig) { c.Env["FAKECLAUDE_HANG_FILE"] = hang })
	if err := os.WriteFile(hang, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	w.set(t, "review.stuck_after", 2)
	head1 := w.pr.push(t, "the feature")
	head2 := w.pr.push(t, "the fix")
	res := w.ask(t, &v1.AskRequest{Repo: w.pr.repo, Review: "7", Size: "small", Tier: "mid", Reviewers: "claude", Since: head1[:9]})
	var cur *v1.Ask
	waitFor(t, "the stuck member replaced", func() bool {
		cur, _ = w.d.Store().Read(context.Background()).GetAsk(res.Ask.Id)
		return cur != nil && len(cur.Members) == 2
	})
	task := w.task(t, cur.Members[1].AgentId)
	if !strings.Contains(task, "git diff "+head1[:9]+" "+head2[:9]) {
		t.Errorf("the replacement was not sent the diff since %s:\n%s", head1[:9], task)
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

// A reviewer at a usage limit that outlasts the round is replaced by the next CLI of its slot, in the same round.
func TestALimitedReviewerIsReplacedByTheNextCLI(t *testing.T) {
	t.Parallel()
	w := startReviews(t, fastPass)
	w.set(t, "review.reviewers.small", []any{[]any{"opencode", "agy"}})
	w.set(t, "tiers.opencode.mid.model", []any{"opencode/beam-free"}) // nothing to move to on its own CLI
	ctx := context.Background()
	if err := w.d.Store().Write(ctx, nil, "", func(tx *store.Tx) error {
		until := time.Now().Add(5 * time.Hour)
		for _, m := range []string{"opencode/big-pickle", "opencode/deepseek-v4.1-flash-free", "opencode/flint-40b-free", "opencode/tidepool-alpha-free"} {
			if err := tx.PutModelLimit(opencode.Kind, m, until); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	w.pr.push(t, "round 1")
	res := w.ask(t, &v1.AskRequest{Repo: w.pr.repo, Review: "7", Size: "small", Tier: "mid", Reviewers: "auto"})
	if len(res.Agents) != 1 || res.Agents[0].Kind != opencode.Kind {
		t.Fatalf("round picked %v, want one opencode reviewer", res.Agents)
	}
	w.quiet(t, res.Agents[0].Id)
	rev := w.agent(res.Agents[0].Id)
	w.typeInto(rev, "/limit-pane-free\r")
	w.waitState(rev.Id, v1.AgentState_AGENT_STATE_LIMITED)
	var cur *v1.Ask
	waitFor(t, "the limited member replaced", func() bool {
		cur, _ = w.d.Store().Read(ctx).GetAsk(res.Ask.Id)
		return cur != nil && len(cur.Members) == 2
	})
	m0, m1 := cur.Members[0], cur.Members[1]
	if m0.Type != "limited" || !strings.Contains(m0.Line, "replaced by "+m1.Name) || m1.Kind != "agy" || cur.Status != v1.AskStatus_ASK_STATUS_OPEN {
		t.Fatalf("members: %v | %v (ask %v)", m0, m1, cur.Status)
	}
	w.quiet(t, m1.AgentId)
	w.say(t, m1.AgentId, v1.MessageType_MESSAGE_TYPE_DONE, "finding")
	waitFor(t, "the round's message", func() bool { return len(w.answers(t)) == 1 })
}

// A reviewer that began and then went quiet (working, with no hook and nothing drawn) is replaced after
// `review.idle_after`, and the asker is told then, not in the round's message at the end.
func TestAReviewerThatWentQuietIsReplacedAndTheAskerToldAtOnce(t *testing.T) {
	t.Parallel()
	w := startReviews(t)
	w.set(t, "review.idle_after", 2)
	w.pr.push(t, "the feature")
	res := w.ask(t, &v1.AskRequest{Repo: w.pr.repo, Review: "7", Size: "small", Tier: "mid", Reviewers: "claude"})
	first := res.Agents[0]
	w.quiet(t, first.Id) // its task taken, its turn over
	w.setState(t, first.Id, v1.AgentState_AGENT_STATE_WORKING)
	var cur *v1.Ask
	waitFor(t, "the quiet member replaced", func() bool {
		cur, _ = w.d.Store().Read(context.Background()).GetAsk(res.Ask.Id)
		return cur != nil && len(cur.Members) == 2
	})
	if m0 := cur.Members[0]; m0.Type != "idle" || !strings.Contains(m0.Line, "review.idle_after") || !strings.Contains(m0.Line, "replaced by "+cur.Members[1].Name) {
		t.Errorf("the quiet member: %v", m0)
	}
	waitFor(t, "the asker told of the replacement", func() bool {
		msgs, _ := w.d.Store().Read(context.Background()).Inbox(w.lead.Id, true)
		for _, m := range msgs {
			if strings.HasPrefix(m.Body, "[mesh alert replaced "+first.Id+"]") && strings.Contains(m.Body, cur.Members[1].Name) {
				return true
			}
		}
		return false
	})
}
