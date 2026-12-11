package daemon_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/daemon"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// A review round counts as one agent against `caps.agents`: its first reviewer has to fit, the others then join
// it. Before, a host one place short started the first slot's reviewer and left the second as "not asked: at the
// limit", which the root saw only in the answers file.
func TestAReviewRoundIsNeverCutShortByTheCap(t *testing.T) {
	t.Parallel()
	w := startReviews(t)
	ctx := context.Background()
	w.pr.push(t, "the feature")
	w.set(t, "caps.agents", 2) // the root fills one place: room for one more agent, and the round has two reviewers

	res := w.ask(t, &v1.AskRequest{Repo: w.pr.repo, Review: "7", Size: "small", Tier: "mid", Reviewers: "claude,agy"})
	if len(res.Agents) != 2 {
		t.Fatalf("started %d reviewers, want both of the round's slots: notes %v", len(res.Agents), res.Notes)
	}
	for _, m := range res.Ask.Members {
		if m.Status != v1.AskMemberStatus_ASK_MEMBER_STATUS_PENDING {
			t.Errorf("member %s is %s (%s), want pending", m.Name, m.Status, m.Line)
		}
	}

	// The cap still holds for everything else: a spawn past it is refused.
	_, err := w.asRoot.SpawnAgent(ctx, connect.NewRequest(&v1.SpawnAgentRequest{About: "test worker", Meta: meta("spawn-extra"), Repo: w.pr.repo, Slug: "extra", Tier: "mid"}))
	if code(err) != connect.CodeResourceExhausted || !strings.Contains(err.Error(), "caps.agents 2") {
		t.Fatalf("a spawn over the cap after the round: %v, want ResourceExhausted naming caps.agents 2", err)
	}
}

// A host with no room for even the first reviewer refuses the round when it is asked, with the cap named, and
// starts nobody.
func TestAReviewRoundOnAFullHostIsRefusedUpFront(t *testing.T) {
	t.Parallel()
	w := startReviews(t)
	w.pr.push(t, "the feature")
	w.set(t, "caps.agents", 1) // the root alone fills it
	w.set(t, "review.wait_room", 0)

	_, err := w.asRoot.Ask(context.Background(), connect.NewRequest(&v1.AskRequest{Repo: w.pr.repo, Review: "7", Size: "small", Tier: "mid", Reviewers: "claude,agy"}))
	if err == nil || !strings.Contains(err.Error(), "caps.agents 1") {
		t.Fatalf("a round on a full host: %v, want a refusal naming caps.agents 1", err)
	}
	list, err := w.asRoot.ListAgents(context.Background(), connect.NewRequest(&v1.ListAgentsRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range list.Msg.Agents {
		if a.Role == v1.AgentRole_AGENT_ROLE_REVIEWER {
			t.Errorf("reviewer %s was started on a full host", a.Name)
		}
	}
}

// With review.wait_room a round on a full host is stored QUEUED and its call returns at once; the daemon starts
// it, as its caller, when a place frees (the cap raised here: a retire does the same), and tells the caller.
func TestAReviewRoundOnAFullHostWaitsForRoom(t *testing.T) {
	old := daemon.SetRoomPoll(100 * time.Millisecond)
	t.Cleanup(func() { daemon.SetRoomPoll(old) })
	w := startReviews(t)
	w.pr.push(t, "the feature")
	w.set(t, "caps.agents", 1)
	w.set(t, "review.wait_room", 30)

	res, err := w.asRoot.Ask(context.Background(), connect.NewRequest(&v1.AskRequest{Repo: w.pr.repo, Review: "7", Size: "small", Tier: "mid", Reviewers: "claude,agy"}))
	if err != nil {
		t.Fatal(err)
	}
	if res.Msg.Ask.Status != v1.AskStatus_ASK_STATUS_QUEUED {
		t.Fatalf("a round on a full host: status %s, want queued (notes %v)", res.Msg.Ask.Status, res.Msg.Notes)
	}
	if !strings.Contains(strings.Join(res.Msg.Notes, "\n"), "queued: no room for a reviewer") {
		t.Errorf("no queued note: %v", res.Msg.Notes)
	}
	if asks, _ := w.asRoot.ListAsks(context.Background(), connect.NewRequest(&v1.ListAsksRequest{})); asks == nil || len(asks.Msg.Asks) != 1 {
		t.Errorf("the queued round is not stored: %v", asks)
	}
	if n := reviewers(t, w); n != 0 {
		t.Errorf("%d reviewers started while queued", n)
	}
	w.set(t, "caps.agents", 3) // a place frees
	// The reviewers exist before their members are appended, and the caller is told last: wait on all three.
	waitFor(t, "the queued round's reviewers started", func() bool { return reviewers(t, w) == 2 })
	waitFor(t, "the round's two members stored", func() bool {
		a, err := w.d.Store().Read(context.Background()).GetAsk(res.Msg.Ask.Id)
		return err == nil && a.Status == v1.AskStatus_ASK_STATUS_OPEN && len(a.Members) == 2
	})
	waitFor(t, "the caller told its round started", func() bool {
		in, err := w.d.Store().Read(context.Background()).Inbox(w.lead.Id, true)
		if err != nil {
			return false
		}
		for _, m := range in {
			if strings.Contains(m.Body, "your queued review round of PR #7 started") {
				return true
			}
		}
		return false
	})
	ask, err := w.d.Store().Read(context.Background()).GetAsk(res.Msg.Ask.Id)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range ask.Members {
		if m.Status != v1.AskMemberStatus_ASK_MEMBER_STATUS_PENDING {
			t.Errorf("member %s is %s, want pending", m.Name, m.Status)
		}
	}
}

// A retry of a round that was cut off while it started (its ask stored, `Starting`) is not held for room: it
// finds the ask and goes on with the members it left, whatever room there is, and is not told it waited.
func TestARetryOfAHalfStartedRoundDoesNotWaitForRoom(t *testing.T) {
	t.Parallel()
	w := startReviews(t)
	w.pr.push(t, "the feature")
	req := func() *v1.AskRequest {
		return &v1.AskRequest{Meta: meta("ask-retry"), Repo: w.pr.repo, Review: "7", Size: "small", Tier: "mid", Reviewers: "claude,agy"}
	}
	first, err := w.asRoot.Ask(context.Background(), connect.NewRequest(req()))
	if err != nil {
		t.Fatal(err)
	}
	// As if the first call had been cut off: its ask is still starting.
	if err := w.d.Store().Write(context.Background(), nil, "", func(tx *store.Tx) error {
		a, err := tx.GetAsk(first.Msg.Ask.Id)
		if err != nil {
			return err
		}
		a.Starting = true
		if err := tx.PutAsk(a); err != nil {
			return err
		}
		// ... and its final write, which records the mutation, never happened.
		_, err = tx.PruneMutations(time.Now().Add(time.Hour), time.Now().Add(time.Hour))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	w.set(t, "caps.agents", 1) // the round's own reviewers now fill the host
	w.set(t, "review.wait_room", 60)
	began := time.Now()
	res, err := w.asRoot.Ask(context.Background(), connect.NewRequest(req()))
	if waited := time.Since(began); waited > 20*time.Second {
		t.Errorf("the retry took %s: it waited for room (%v)", waited, err)
	}
	if err == nil {
		for _, n := range res.Msg.Notes {
			if strings.Contains(n, "for room") {
				t.Errorf("a retry told it waited: %v", res.Msg.Notes)
			}
		}
	}
}

// The wait ends: past review.wait_room the queued round is given up, its caller told with the cap named, and
// nobody started.
func TestAReviewRoundThatNeverGetsRoomIsRefusedAfterWaitRoom(t *testing.T) {
	old := daemon.SetRoomPoll(100 * time.Millisecond)
	t.Cleanup(func() { daemon.SetRoomPoll(old) })
	w := startReviews(t)
	w.pr.push(t, "the feature")
	w.set(t, "caps.agents", 1)
	w.set(t, "review.wait_room", 1)

	began := time.Now()
	res, err := w.asRoot.Ask(context.Background(), connect.NewRequest(&v1.AskRequest{Repo: w.pr.repo, Review: "7", Size: "small", Tier: "mid", Reviewers: "claude,agy"}))
	if err != nil {
		t.Fatal(err)
	}
	if res.Msg.Ask.Status != v1.AskStatus_ASK_STATUS_QUEUED {
		t.Fatalf("a round that never got room: status %s, want queued", res.Msg.Ask.Status)
	}
	waitFor(t, "the queued round given up", func() bool {
		a, err := w.d.Store().Read(context.Background()).GetAsk(res.Msg.Ask.Id)
		return err == nil && a.Status == v1.AskStatus_ASK_STATUS_FINISHED
	})
	if waited := time.Since(began); waited < time.Second {
		t.Errorf("given up after %s, before review.wait_room", waited)
	}
	if n := reviewers(t, w); n != 0 {
		t.Errorf("%d reviewers started past review.wait_room", n)
	}
	told := ""
	if in, err := w.d.Store().Read(context.Background()).Inbox(w.lead.Id, true); err == nil {
		for _, m := range in {
			if strings.Contains(m.Body, "did not start") {
				told = m.Body
			}
		}
	}
	if !strings.Contains(told, "caps.agents 1") {
		t.Errorf("the caller was not told why (caps.agents 1): %q", told)
	}
}

// A round whose every slot has a reviewer running to reuse starts no process, so a host short of memory is no reason
// to hold it (the wait is for the first reviewer a round has to launch).
func TestAReReviewOfRunningReviewersDoesNotWaitForRoom(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	mem := writeProc(t, dir, "meminfo", meminfoText(12000, 0, 16000, 0))
	w := startReviews(t, func(c *daemon.AgentConfig) { c.MeminfoPath = mem })
	w.pr.push(t, "round 1")
	r1 := w.ask(t, &v1.AskRequest{Repo: w.pr.repo, Review: "7", Size: "small", Tier: "mid", Reviewers: "claude,agy"})
	if len(r1.Agents) != 2 {
		t.Fatalf("round 1 started %d reviewers: %v", len(r1.Agents), r1.Notes)
	}
	for _, a := range r1.Agents {
		w.quiet(t, a.Id)
		w.say(t, a.Id, v1.MessageType_MESSAGE_TYPE_DONE, a.Kind+": fine")
	}
	waitFor(t, "round 1 finished", func() bool { return len(w.answers(t)) == 1 })
	writeProc(t, dir, "meminfo", meminfoText(100, 0, 16000, 0)) // no memory left: nothing new may start
	w.set(t, "review.wait_room", 60)
	w.pr.push(t, "round 2")
	began := time.Now()
	r2 := w.ask(t, &v1.AskRequest{Repo: w.pr.repo, Review: "7", Size: "small", Tier: "mid", Reviewers: "auto"})
	if waited := time.Since(began); waited > 20*time.Second || len(r2.Agents) != 2 {
		t.Errorf("the re-review of running reviewers took %s and started %d (notes %v)", waited, len(r2.Agents), r2.Notes)
	}
}

// A re-review resumes the earlier round's retired reviewers through SendMessage, which checks the cap inside its
// own write: the second resume must pass it as the first did.
func TestAReReviewResumesTheWholeRoundUnderTheCap(t *testing.T) {
	t.Parallel()
	w := startReviews(t)
	ctx := context.Background()
	w.pr.push(t, "round 1")
	r1 := w.ask(t, &v1.AskRequest{Repo: w.pr.repo, Review: "7", Size: "small", Tier: "mid", Reviewers: "claude,agy"})
	if len(r1.Agents) != 2 {
		t.Fatalf("round 1 started %d reviewers, want 2: %v", len(r1.Agents), r1.Notes)
	}
	for _, a := range r1.Agents {
		w.quiet(t, a.Id)
		w.say(t, a.Id, v1.MessageType_MESSAGE_TYPE_DONE, a.Kind+": fine")
	}
	waitFor(t, "round 1 finished", func() bool { return len(w.answers(t)) == 1 })
	for _, a := range r1.Agents {
		if _, err := w.asRoot.RetireAgent(ctx, connect.NewRequest(&v1.RetireAgentRequest{Meta: meta(""), Agent: a.Id})); err != nil {
			t.Fatal(err)
		}
		w.waitState(a.Id, v1.AgentState_AGENT_STATE_RETIRED)
	}

	w.set(t, "caps.agents", 2) // the root and one reviewer
	w.pr.push(t, "round 2")
	r2 := w.ask(t, &v1.AskRequest{Repo: w.pr.repo, Review: "7", Size: "small", Tier: "mid", Reviewers: "auto"})
	if len(r2.Agents) != 2 {
		t.Fatalf("the re-review started %d reviewers, want both resumed: notes %v", len(r2.Agents), r2.Notes)
	}
	for _, m := range r2.Ask.Members {
		if m.Status != v1.AskMemberStatus_ASK_MEMBER_STATUS_PENDING || m.How != "resumed" {
			t.Errorf("member %s: %s %q (%s), want pending and resumed", m.Name, m.Status, m.How, m.Line)
		}
	}
}

// Which reviewers the cap refuses must not depend on the order of the round's slots: a re-review whose first
// slot has to be resumed while a later slot's reviewer is still running used to count that running one against
// the cap and refuse the first.
func TestAReReviewAdmitsItsRunningReviewerWhicheverSlotComesFirst(t *testing.T) {
	t.Parallel()
	w := startReviews(t)
	ctx := context.Background()
	w.pr.push(t, "round 1")
	r1 := w.ask(t, &v1.AskRequest{Repo: w.pr.repo, Review: "7", Size: "small", Tier: "mid", Reviewers: "claude,agy"})
	if len(r1.Agents) != 2 {
		t.Fatalf("round 1 started %d reviewers, want 2: %v", len(r1.Agents), r1.Notes)
	}
	for _, a := range r1.Agents {
		w.quiet(t, a.Id)
		w.say(t, a.Id, v1.MessageType_MESSAGE_TYPE_DONE, a.Kind+": fine")
	}
	waitFor(t, "round 1 finished", func() bool { return len(w.answers(t)) == 1 })
	// The first slot's reviewer is retired; the second slot's is still running (idle).
	if r1.Agents[0].Kind != "claude" {
		t.Fatalf("the first slot is %s, want claude", r1.Agents[0].Kind)
	}
	if _, err := w.asRoot.RetireAgent(ctx, connect.NewRequest(&v1.RetireAgentRequest{Meta: meta(""), Agent: r1.Agents[0].Id})); err != nil {
		t.Fatal(err)
	}
	w.waitState(r1.Agents[0].Id, v1.AgentState_AGENT_STATE_RETIRED)

	w.set(t, "caps.agents", 2) // the root and one more
	w.pr.push(t, "round 2")
	r2 := w.ask(t, &v1.AskRequest{Repo: w.pr.repo, Review: "7", Size: "small", Tier: "mid", Reviewers: "auto"})
	if len(r2.Agents) != 2 {
		t.Fatalf("the re-review started %d reviewers, want both: notes %v", len(r2.Agents), r2.Notes)
	}
	for _, m := range r2.Ask.Members {
		if m.Status != v1.AskMemberStatus_ASK_MEMBER_STATUS_PENDING {
			t.Errorf("member %s is %s (%s), want pending", m.Name, m.Status, m.Line)
		}
	}
}

// A reviewer whose reuse was refused is a member that was not asked: no agent is recorded on it (a retry of the
// ask would count it as started and let the round share the cap with an agent that isn't in it), and the task
// stored with the refusal is marked read, not left for the next resume.
func TestAReReviewsRefusedReuseIsNotAStartedMember(t *testing.T) {
	t.Parallel()
	w := startReviews(t)
	ctx := context.Background()
	w.pr.push(t, "round 1")
	r1 := w.ask(t, &v1.AskRequest{Repo: w.pr.repo, Review: "7", Size: "small", Tier: "mid", Reviewers: "claude,agy"})
	for _, a := range r1.Agents {
		w.quiet(t, a.Id)
		w.say(t, a.Id, v1.MessageType_MESSAGE_TYPE_DONE, a.Kind+": fine")
	}
	waitFor(t, "round 1 finished", func() bool { return len(w.answers(t)) == 1 })
	claude := r1.Agents[0]
	if _, err := w.asRoot.RetireAgent(ctx, connect.NewRequest(&v1.RetireAgentRequest{Meta: meta(""), Agent: claude.Id})); err != nil {
		t.Fatal(err)
	}
	w.waitState(claude.Id, v1.AgentState_AGENT_STATE_RETIRED)

	w.seedAgent(w.run.Id, "extra", "repo-two", w.lead.Id, v1.AgentRole_AGENT_ROLE_WORKER)
	w.set(t, "caps.agents", 2) // the root and the extra worker fill it: claude cannot come back, agy still runs
	w.pr.push(t, "round 2")
	r2 := w.ask(t, &v1.AskRequest{Repo: w.pr.repo, Review: "7", Size: "small", Tier: "mid", Reviewers: "auto"})
	ask, err := w.d.Store().Read(ctx).GetAsk(r2.Ask.Id)
	if err != nil {
		t.Fatal(err)
	}
	var refused int
	for _, m := range ask.Members {
		if m.Status == v1.AskMemberStatus_ASK_MEMBER_STATUS_NOT_ASKED {
			refused++
			if m.AgentId != "" {
				t.Errorf("the refused member %s records agent %s", m.Name, m.AgentId)
			}
		}
	}
	if refused != 1 {
		t.Fatalf("%d members not asked, want the one refused resume: notes %v", refused, r2.Notes)
	}
	in, err := w.d.Store().Read(ctx).Inbox(claude.Id, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range in {
		if m.Type == v1.MessageType_MESSAGE_TYPE_TASK && m.CreatedAt.AsTime().After(r1.Ask.CreatedAt.AsTime()) {
			t.Errorf("the refused reviewer keeps an unread task of the new round: %q", m.Body)
		}
	}
}

// A running reviewer the round meant to ask again but couldn't (its reserve refused it) is not part of the
// round: it counts against `caps.agents` again, so the next slot's spawn can't take the host past the cap.
func TestAReviewerThatCouldNotBeAskedAgainLeavesTheRoundsCapPlace(t *testing.T) {
	t.Parallel()
	w := startReviews(t, func(c *daemon.AgentConfig) { c.Usage = &daemon.UsageOps{DisableClaudeNetwork: true} })
	ctx := context.Background()
	w.pr.push(t, "round 1")
	r1 := w.ask(t, &v1.AskRequest{Repo: w.pr.repo, Review: "7", Size: "small", Tier: "mid", Reviewers: "claude"})
	w.quiet(t, r1.Agents[0].Id)
	w.say(t, r1.Agents[0].Id, v1.MessageType_MESSAGE_TYPE_DONE, "fine")
	waitFor(t, "round 1 finished", func() bool { return len(w.answers(t)) == 1 })

	reset := time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339)
	w.typeInto(w.spawnClaude(t, w.run, "usage", v1.AgentRole_AGENT_ROLE_WORKER), `/ratelimits {"five_hour":{"used_percentage":95,"resets_at":"`+reset+`"}}`+"\r")
	waitFor(t, "the reserve to fill", func() bool {
		return w.d.ReserveGuard(ctx, w.d.Store().Read(ctx), w.run.Id, "claude", "sonnet", "high", "test", false) != nil
	})
	w.set(t, "caps.agents", 3) // the root, the running reviewer and the worker fill it

	w.pr.push(t, "round 2")
	// claude's reviewer can't be asked (the reserve is full); agy's slot needs a place the host doesn't have.
	_, err := w.asRoot.Ask(ctx, connect.NewRequest(&v1.AskRequest{Repo: w.pr.repo, Review: "7", Size: "small", Tier: "mid", Reviewers: "claude,agy"}))
	if err == nil {
		t.Fatal("the round started an agent past caps.agents 3")
	}
	if n := reviewers(t, w); n != 1 {
		t.Errorf("%d reviewers after the refused round, want the running one only", n)
	}
}
