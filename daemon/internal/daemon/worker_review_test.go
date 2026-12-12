package daemon_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/daemon"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
	"github.com/Luisotee/agent-mesh/daemon/internal/testutil/shortdir"
)

// authorWorld is a review world with a worker whose branch is the PR's head: the PR is the worker's own.
type authorWorld struct {
	*reviewWorld
	worker   *v1.Agent
	asWorker agentmeshv1connect.MeshServiceClient
}

func startAuthor(t *testing.T, reviews string, tweaks ...func(*daemon.AgentConfig)) *authorWorld {
	t.Helper()
	w := startReviews(t, tweaks...)
	risk := ""
	if reviews == "relay" {
		risk = "security" // a relay worker names the one risk it reviews for (checkReviewRisk)
	}
	worker := w.spawnUnder(t, w.asRoot, "fix", &v1.SpawnAgentRequest{About: "test worker", Repo: w.pr.repo, Reviews: reviews, Risk: risk})
	w.pr.headRef = worker.Branch
	return &authorWorld{reviewWorld: w, worker: worker, asWorker: w.as(w.token(t, worker.Id))}
}

// commit makes a commit on the worker's branch, as its work.
func (a *authorWorld) commit(t *testing.T) {
	t.Helper()
	cmd := exec.Command("git", "-C", a.worker.Worktree, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "work")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git commit: %v %s", err, out)
	}
}

func (a *authorWorld) ask(t *testing.T, req *v1.AskRequest) (*v1.AskResponse, error) {
	t.Helper()
	res, err := a.asWorker.Ask(context.Background(), connect.NewRequest(req))
	if err != nil {
		return nil, err
	}
	return res.Msg, nil
}

func (a *authorWorld) verdict(t *testing.T, c agentmeshv1connect.MeshServiceClient, reviewer string, agree, disagree int32) error {
	t.Helper()
	_, err := c.RecordVerdict(context.Background(), connect.NewRequest(&v1.RecordVerdictRequest{Meta: meta(""), Pr: "7", Reviewer: reviewer,
		Agree: agree, Disagree: disagree}))
	return err
}

// doneTo is the newest `done` the lead was sent by the worker.
func (a *authorWorld) doneBody(t *testing.T) string {
	t.Helper()
	msgs, err := a.d.Store().Read(context.Background()).Inbox(a.lead.Id, true)
	if err != nil {
		t.Fatal(err)
	}
	body := ""
	for _, m := range msgs {
		if m.Type == v1.MessageType_MESSAGE_TYPE_DONE && m.From.GetId() == a.worker.Id {
			body = m.Body
		}
	}
	return body
}

// tryDone sends the worker's `done` to its parent and returns the send's error instead of failing on it:
// a `done` naming its own PR with no round asked is now refused, and a test of that wants the error.
func (a *authorWorld) tryDone(t *testing.T, body string) error {
	t.Helper()
	readInbox(t, a.asWorker)
	_, err := a.asWorker.SendMessage(context.Background(), connect.NewRequest(&v1.SendMessageRequest{To: "parent", Type: v1.MessageType_MESSAGE_TYPE_DONE, Body: body}))
	return err
}

// infoTo is the newest `[mesh reviews]` info the daemon sent an agent.
func (a *authorWorld) infoTo(t *testing.T, id string) string {
	t.Helper()
	msgs, err := a.d.Store().Read(context.Background()).Inbox(id, true)
	if err != nil {
		t.Fatal(err)
	}
	body := ""
	for _, m := range msgs {
		if m.Type == v1.MessageType_MESSAGE_TYPE_INFO && strings.HasPrefix(m.Body, "[mesh reviews]") {
			body = m.Body
		}
	}
	return body
}

func TestAWorkerAsksItsOwnPRsRoundFromItsWorktreeWithTheSizesTier(t *testing.T) {
	t.Parallel()
	a := startAuthor(t, "")
	a.pr.push(t, "the feature")
	a.set(t, "review.reviewers.small", []any{[]any{"claude"}})
	// `--repo .` in its worktree stands for its repo; no tier means the size's (`review.tier.small`).
	res, err := a.ask(t, &v1.AskRequest{Repo: a.worker.Worktree, Review: "7", Size: "small", Reviewers: "auto"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Agents) != 1 || res.Ask.Tier != "mid" || res.Ask.Repo != a.pr.repo || res.Ask.CallerId != a.worker.Id {
		t.Fatalf("round %v", res)
	}
	rev := res.Agents[0]
	if rev.ParentId != a.worker.Id || rev.Name != filepath.Base(a.pr.repo)+"-review-7-claude" || rev.Role != v1.AgentRole_AGENT_ROLE_REVIEWER {
		t.Errorf("reviewer %v", rev)
	}
	for _, want := range []string{"judge each finding", "mesh verdict --pr " + a.pr.url(), "its last", "report `done`"} {
		if !strings.Contains(res.Hint, want) {
			t.Errorf("a worker's hint lacks %q: %s", want, res.Hint)
		}
	}
}

func TestAWorkerReviewsOnlyItsOwnPRAndNotWhereItsParentRunsTheRounds(t *testing.T) {
	t.Parallel()
	a := startAuthor(t, "")
	a.pr.headRef = "somebody-elses"
	a.pr.push(t, "the feature")
	if _, err := a.ask(t, &v1.AskRequest{Review: "7", Size: "small", Reviewers: "auto"}); code(err) != connect.CodePermissionDenied ||
		!strings.Contains(err.Error(), "only its own PR") {
		t.Errorf("another PR: %v", err)
	}
	if _, err := a.ask(t, &v1.AskRequest{Review: "7", Size: "small", Kind: "claude"}); code(err) != connect.CodePermissionDenied {
		t.Errorf("another PR, one reviewer: %v", err)
	}
	a.pr.headRef = a.worker.Branch
	a.pr.push(t, "again")
	// The root's own round on it is not limited.
	if res := a.reviewWorld.ask(t, &v1.AskRequest{Repo: a.pr.repo, Review: "7", Size: "small", Tier: "mid", Reviewers: "claude"}); len(res.Agents) != 1 {
		t.Errorf("the root's round %v", res)
	}
	// `review.by root` (the host default) or `--reviews root` (this worker): the parent runs them.
	b := startAuthor(t, "root")
	b.pr.push(t, "the feature")
	_, err := b.ask(t, &v1.AskRequest{Review: "7", Size: "small", Reviewers: "auto"})
	if code(err) != connect.CodeFailedPrecondition || !strings.Contains(err.Error(), "your parent runs the reviews of your PR") {
		t.Errorf("--reviews root: %v", err)
	}
	if got := b.agent(b.worker.Id).ReviewBy; got != "root" {
		t.Errorf("review_by %q", got)
	}
	c := startAuthor(t, "")
	c.pr.push(t, "the feature")
	c.set(t, "review.by", "root")
	if _, err := c.ask(t, &v1.AskRequest{Review: "7", Size: "small", Reviewers: "auto"}); code(err) != connect.CodeFailedPrecondition {
		t.Errorf("review.by root: %v", err)
	}
	// And the worker can pick for itself against the host's default.
	d := startAuthor(t, "worker")
	d.set(t, "review.by", "root")
	d.pr.push(t, "the feature")
	if _, err := d.ask(t, &v1.AskRequest{Review: "7", Size: "small", Reviewers: "claude"}); err != nil {
		t.Errorf("--reviews worker under review.by root: %v", err)
	}
	// A value that is neither.
	if _, err := c.asRoot.SpawnAgent(context.Background(), connect.NewRequest(&v1.SpawnAgentRequest{About: "test worker", Repo: c.pr.repo, Slug: "bad", Tier: "mid", Reviews: "both"})); code(err) != connect.CodeInvalidArgument {
		t.Errorf("reviews both: %v", err)
	}
}

func TestAnApprovalCanMoveAWorkersReviewsToTheRoot(t *testing.T) {
	t.Parallel()
	w := startReviews(t)
	worker := w.spawnUnder(t, w.asRoot, "risky", &v1.SpawnAgentRequest{About: "test worker", Repo: w.pr.repo, Plan: true, ExecTier: "mid"})
	w.say(t, worker.Id, v1.MessageType_MESSAGE_TYPE_PLAN, "the plan")
	if _, err := w.asRoot.ApproveAgent(context.Background(), connect.NewRequest(&v1.ApproveAgentRequest{Meta: meta(""), Agent: worker.Name, Tier: "mid", Reviews: "root"})); err != nil {
		t.Fatal(err)
	}
	if got := w.agent(worker.Id).ReviewBy; got != "root" {
		t.Errorf("review_by after approve %q", got)
	}
	if _, err := w.asRoot.ApproveAgent(context.Background(), connect.NewRequest(&v1.ApproveAgentRequest{Meta: meta(""), Agent: worker.Name, Reviews: "both"})); code(err) != connect.CodeInvalidArgument {
		t.Errorf("approve reviews both: %v", err)
	}
}

func TestAWorkerIsHeldToTheRoundCeilingAndCannotAskAReviewerAgainByName(t *testing.T) {
	t.Parallel()
	a := startAuthor(t, "")
	a.pr.push(t, "the feature")
	a.set(t, "review.reviewers.small", []any{[]any{"claude"}})
	res, err := a.ask(t, &v1.AskRequest{Review: "7", Size: "small", Reviewers: "auto"})
	if err != nil {
		t.Fatal(err)
	}
	a.say(t, res.Agents[0].Id, v1.MessageType_MESSAGE_TYPE_DONE, "one finding")
	waitFor(t, "the round to finish", func() bool {
		k, _ := a.d.Store().Read(context.Background()).GetAsk(res.Ask.Id)
		return k.Status == v1.AskStatus_ASK_STATUS_FINISHED
	})
	a.pr.push(t, "the fix")
	_, err = a.ask(t, &v1.AskRequest{Review: "7", Size: "small", Reviewers: "auto"})
	if code(err) != connect.CodeFailedPrecondition || !strings.Contains(err.Error(), "1 of at most 1 review rounds") {
		t.Errorf("past the ceiling: %v", err)
	}
	if _, err := a.ask(t, &v1.AskRequest{Review: "7", Size: "small", Kind: "agy"}); code(err) != connect.CodeFailedPrecondition {
		t.Errorf("one reviewer past the ceiling: %v", err)
	}
	if _, err := a.ask(t, &v1.AskRequest{Agent: res.Agents[0].Name, Review: "7", Size: "small"}); code(err) != connect.CodeInvalidArgument {
		t.Errorf("asking a reviewer again by name with --review: %v", err)
	}
	// A larger ceiling lets the re-review through: it reads only the fix.
	a.set(t, "review.rounds.small", 2)
	again, err := a.ask(t, &v1.AskRequest{Review: "7", Size: "small", Reviewers: "auto"})
	if err != nil || again.Ask.Round != 2 || again.Ask.Since == "" {
		t.Fatalf("re-review %v, %v", again, err)
	}
}

func TestAWorkersDoneCarriesItsRoundsAndVerdictsAndTheRootsVerdictStands(t *testing.T) {
	t.Parallel()
	a := startAuthor(t, "")
	a.pr.push(t, "the feature")
	a.set(t, "review.reviewers.small", []any{[]any{"claude"}})
	// A done naming the PR before any round is refused instead of sent: the parent reads nothing, and the
	// refusal carries the command to ask the round (the worker's own to ask, review.by worker).
	a.commit(t)
	if err := a.tryDone(t, "PR "+a.pr.url()+" opened"); code(err) != connect.CodeFailedPrecondition ||
		!strings.Contains(err.Error(), "PR #7") || !strings.Contains(err.Error(), "no review round was asked") || !strings.Contains(err.Error(), "mesh ask --review") {
		t.Errorf("done without a round: %v", err)
	}
	if got := a.doneBody(t); got != "" {
		t.Errorf("a bounced done reached the parent: %q", got)
	}
	// A done with no PR link gets no footer.
	a.say(t, a.worker.Id, v1.MessageType_MESSAGE_TYPE_DONE, "nothing to show")
	if got := a.doneBody(t); strings.Contains(got, "[mesh reviews]") {
		t.Errorf("a footer on a done with no PR: %q", got)
	}

	res, err := a.ask(t, &v1.AskRequest{Review: "7", Size: "small", Reviewers: "auto"})
	if err != nil {
		t.Fatal(err)
	}
	reviewer := res.Agents[0]
	a.say(t, reviewer.Id, v1.MessageType_MESSAGE_TYPE_DONE, "a.go:3 blocking")
	waitFor(t, "the round to finish", func() bool {
		k, _ := a.d.Store().Read(context.Background()).GetAsk(res.Ask.Id)
		return k.Status == v1.AskStatus_ASK_STATUS_FINISHED
	})
	// The round's answers went to the worker, not the root.
	if len(a.answers(t)) != 0 {
		t.Errorf("the root was told of the worker's round")
	}
	a.say(t, a.worker.Id, v1.MessageType_MESSAGE_TYPE_DONE, "PR "+a.pr.url()+" fixed")
	got := a.doneBody(t)
	for _, want := range []string{"[mesh reviews] PR #7: NEEDS YOU", reviewer.Name + " answered and has no verdict recorded", "Answers: " + res.Ask.AnswersPath} {
		if !strings.Contains(got, want) {
			t.Errorf("footer lacks %q: %s", want, got)
		}
	}

	// The worker judges its own round; the root's verdict replaces it, and then stands.
	if err := a.verdict(t, a.asWorker, reviewer.Name, 2, 1); err != nil {
		t.Fatal(err)
	}
	a.say(t, a.worker.Id, v1.MessageType_MESSAGE_TYPE_DONE, "PR "+a.pr.url()+" settled")
	if got := a.doneBody(t); !strings.Contains(got, "PR #7: SETTLED: 1 round(s) (claude); 3 finding(s): 2 agreed, 0 other, 1 disagreed (0 blocking declined); checks none") {
		t.Errorf("footer after the author's verdict: %s", got)
	}
	byAuthor := func() (n int64) {
		cost, err := a.asRoot.GetCost(context.Background(), connect.NewRequest(&v1.GetCostRequest{}))
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range cost.Msg.Verdicts {
			n += v.ByAuthor
		}
		return n
	}
	if n := byAuthor(); n != 1 {
		t.Errorf("by_author %d while the author's verdict stands, want 1", n)
	}
	if err := a.verdict(t, a.asRoot, reviewer.Name, 1, 2); err != nil {
		t.Fatal(err)
	}
	if n := byAuthor(); n != 0 {
		t.Errorf("by_author %d with the root's verdict standing, want 0", n)
	}
	if err := a.verdict(t, a.asWorker, reviewer.Name, 3, 0); code(err) != connect.CodeFailedPrecondition {
		t.Errorf("the author over the root's verdict: %v", err)
	}
	k, _ := a.d.Store().Read(context.Background()).GetAsk(res.Ask.Id)
	if len(k.Verdicts) != 1 || k.Verdicts[0].Judge != "root" || k.Verdicts[0].Agree != 1 {
		t.Errorf("verdicts %v", k.Verdicts)
	}
	// A worker judges only the rounds it asked: a root's round is not its to judge.
	other := a.reviewWorld.ask(t, &v1.AskRequest{Repo: a.pr.repo, Review: "7", Size: "large", Tier: "mid", Reviewers: "agy"})
	a.say(t, other.Agents[0].Id, v1.MessageType_MESSAGE_TYPE_DONE, "x")
	if err := a.verdict(t, a.asWorker, other.Agents[0].Name, 1, 0); code(err) != connect.CodeNotFound {
		t.Errorf("a worker's verdict on the root's round: %v", err)
	}
}

func TestAWorkerWaitingOnItsOwnRoundIsNotNudgedUntilItEnds(t *testing.T) {
	t.Parallel()
	a := newAcct(t)
	a.setting("accountability.nudge_after", 1.0)
	a.state(v1.AgentState_AGENT_STATE_IDLE, time.Now())
	a.taskRead()
	put := func(status v1.AskStatus) {
		t.Helper()
		err := a.d.Store().Write(context.Background(), nil, "", func(tx *store.Tx) error {
			return tx.PutAsk(&v1.Ask{Id: "k1", RunId: a.run.Id, CallerId: "a-w1", CallerName: "repo-one", Kind: v1.AskKind_ASK_KIND_REVIEW,
				Status: status, Collected: true, CreatedAt: timestamppb.Now(), Deadline: timestamppb.New(time.Now().Add(time.Hour))})
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	put(v1.AskStatus_ASK_STATUS_OPEN)
	time.Sleep(1200 * time.Millisecond)
	a.pass()
	if n := a.mailOf("a-w1", "[mesh nudge]"); n != 0 {
		t.Fatalf("nudged while its round is open: %d", n)
	}
	put(v1.AskStatus_ASK_STATUS_FINISHED)
	a.state(v1.AgentState_AGENT_STATE_IDLE, time.Now().Add(-2*time.Second))
	a.pass()
	if n := a.mailOf("a-w1", "[mesh nudge]"); n != 1 {
		t.Fatalf("nudges after the round ended: %d", n)
	}
}

// A round that is still open counts against the ceiling: two asked together must not both pass.
func TestAWorkerCannotAskAnotherRoundWhileOneIsOpen(t *testing.T) {
	t.Parallel()
	a := startAuthor(t, "")
	a.pr.push(t, "the feature")
	a.set(t, "review.reviewers.small", []any{[]any{"claude"}})
	res, err := a.ask(t, &v1.AskRequest{Review: "7", Size: "small", Reviewers: "auto"})
	if err != nil {
		t.Fatal(err)
	}
	for _, req := range []*v1.AskRequest{
		{Review: "7", Size: "small", Reviewers: "auto"},
		{Review: "7", Size: "small", Reviewers: "claude"},
		{Review: "7", Size: "small", Kind: "claude"},
	} {
		if _, err := a.ask(t, req); code(err) != connect.CodeFailedPrecondition || !strings.Contains(err.Error(), "still open") {
			t.Errorf("%v while a round is open: %v", req, err)
		}
	}
	// A round that ended with no answer does not count: the worker may run it again.
	a.say(t, res.Agents[0].Id, v1.MessageType_MESSAGE_TYPE_FAILED, "no")
	waitFor(t, "the round to finish", func() bool {
		k, _ := a.d.Store().Read(context.Background()).GetAsk(res.Ask.Id)
		return k.Status == v1.AskStatus_ASK_STATUS_FINISHED
	})
	if _, err := a.ask(t, &v1.AskRequest{Review: "7", Size: "small", Reviewers: "auto"}); err != nil {
		t.Errorf("a round after one nobody answered: %v", err)
	}
}

// A single reviewer's `done` goes to the worker, so the ask can't know it answered: the footer says how it was
// asked, and still flags the missing verdict.
func TestTheFooterNamesASingleReviewerAskedAloneAndItsMissingVerdict(t *testing.T) {
	t.Parallel()
	a := startAuthor(t, "")
	a.pr.push(t, "the feature")
	res, err := a.ask(t, &v1.AskRequest{Review: "7", Size: "small", Kind: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	reviewer := res.Agents[0]
	a.say(t, reviewer.Id, v1.MessageType_MESSAGE_TYPE_DONE, "a.go:3")
	a.say(t, a.worker.Id, v1.MessageType_MESSAGE_TYPE_DONE, "PR "+a.pr.url()+" fixed")
	got := a.doneBody(t)
	for _, want := range []string{"PR #7: NEEDS YOU", reviewer.Name + " answered and has no verdict recorded"} {
		if !strings.Contains(got, want) {
			t.Errorf("footer lacks %q: %s", want, got)
		}
	}
	if strings.Contains(got, "did not answer") {
		t.Errorf("a single reviewer reported unanswered: %s", got)
	}
	if err := a.verdict(t, a.asWorker, reviewer.Name, 1, 0); err != nil {
		t.Fatal(err)
	}
	a.say(t, a.worker.Id, v1.MessageType_MESSAGE_TYPE_DONE, "PR "+a.pr.url()+" settled")
	if got := a.doneBody(t); strings.Contains(got, "no verdict recorded") || !strings.Contains(got, "PR #7: SETTLED: 1 round(s) (claude); 1 finding(s): 1 agreed, 0 other, 0 disagreed (0 blocking declined)") {
		t.Errorf("footer after the verdict: %s", got)
	}
}

// The round's own `[mesh answers]` is unread mail from the daemon: it is the worker's next work, so the tick that
// settles the round (an overdue one here) must not nudge it for a report it has had no time to write.
func TestAWorkerIsNotNudgedInTheTickItsRoundSettlesIn(t *testing.T) {
	t.Parallel()
	a := newAcct(t)
	a.setting("accountability.nudge_after", 1.0)
	a.state(v1.AgentState_AGENT_STATE_IDLE, time.Now())
	a.taskRead()
	err := a.d.Store().Write(context.Background(), nil, "", func(tx *store.Tx) error {
		return tx.PutAsk(&v1.Ask{Id: "k1", RunId: a.run.Id, CallerId: "a-w1", CallerName: "repo-one", Kind: v1.AskKind_ASK_KIND_REVIEW,
			Status: v1.AskStatus_ASK_STATUS_OPEN, Collected: true, CreatedAt: timestamppb.New(time.Now().Add(-time.Hour)),
			Deadline: timestamppb.New(time.Now().Add(-time.Minute)), AnswersPath: filepath.Join(t.TempDir(), "a.md"),
			Members: []*v1.AskMember{{AgentId: "a-gone", Name: "repo-review-7-claude", Status: v1.AskMemberStatus_ASK_MEMBER_STATUS_PENDING}}})
	})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(1200 * time.Millisecond)
	a.pass()
	if n := a.mailOf("a-w1", "[mesh answers"); n != 1 {
		t.Fatalf("answers to the worker %d, want 1", n)
	}
	if n := a.mailOf("a-w1", "[mesh nudge]"); n != 0 {
		t.Errorf("nudged with its round's answers unread: %d", n)
	}
}

// A worker that asked one reviewer and ended its turn waits on it: no nudge until that reviewer reports.
func TestAWorkerWaitingOnItsSingleReviewerIsNotNudged(t *testing.T) {
	t.Parallel()
	a := newAcct(t)
	a.setting("accountability.nudge_after", 1.0)
	a.state(v1.AgentState_AGENT_STATE_IDLE, time.Now())
	a.taskRead()
	revTok := a.seedAgent(a.run.Id, "a-r1", "repo-review-7-claude", "a-w1", v1.AgentRole_AGENT_ROLE_REVIEWER)
	err := a.d.Store().Write(context.Background(), nil, "", func(tx *store.Tx) error {
		return tx.PutAsk(&v1.Ask{Id: "k1", RunId: a.run.Id, CallerId: "a-w1", CallerName: "repo-one", Kind: v1.AskKind_ASK_KIND_REVIEW,
			Status: v1.AskStatus_ASK_STATUS_FINISHED, CreatedAt: timestamppb.Now(),
			Members: []*v1.AskMember{{AgentId: "a-r1", Name: "repo-review-7-claude", Status: v1.AskMemberStatus_ASK_MEMBER_STATUS_PENDING}}})
	})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(1200 * time.Millisecond)
	a.pass()
	if n := a.mailOf("a-w1", "[mesh nudge]"); n != 0 {
		t.Fatalf("nudged while its single reviewer runs: %d", n)
	}
	if err := a.send(revTok, "repo-one", v1.MessageType_MESSAGE_TYPE_DONE, "a.go:3"); err != nil {
		t.Fatal(err)
	}
	readInbox(t, a.as(a.workerTok))
	a.state(v1.AgentState_AGENT_STATE_IDLE, time.Now().Add(-2*time.Second))
	a.pass()
	if n := a.mailOf("a-w1", "[mesh nudge]"); n != 1 {
		t.Errorf("nudges once the reviewer has reported: %d", n)
	}
}

// Two repos' workers can share a branch name: the PR must be of the worker's own repo too.
func TestAWorkerReviewsNoPROfAnotherRepoEvenOnItsBranchName(t *testing.T) {
	t.Parallel()
	a := startAuthor(t, "")
	a.pr.push(t, "the feature") // the head is the worker's branch name, as another repo's worker of the same slug would have
	other := gitRepo(t)
	for _, req := range []*v1.AskRequest{
		{Repo: other, Review: "7", Size: "small", Reviewers: "auto"},
		{Repo: other, Review: "7", Size: "small", Kind: "claude"},
	} {
		if _, err := a.ask(t, req); code(err) != connect.CodePermissionDenied || !strings.Contains(err.Error(), "own repo") {
			t.Errorf("%v: %v", req, err)
		}
	}
}

// The repo default (its own) is a worker's: a root that leaves out --repo is told to name it.
func TestARootReviewWithoutARepoIsRefused(t *testing.T) {
	t.Parallel()
	a := startAuthor(t, "")
	a.pr.push(t, "the feature")
	_, err := a.asRoot.Ask(context.Background(), connect.NewRequest(&v1.AskRequest{Review: "7", Size: "small", Reviewers: "claude", Tier: "mid"}))
	if code(err) != connect.CodeInvalidArgument {
		t.Errorf("a root's review with no repo: %v", err)
	}
}

// A worker's hint says "last" when the ceiling would refuse another round, single reviewers it asked included.
func TestAWorkersHintCountsItsSingleReviewersTowardTheLastRound(t *testing.T) {
	t.Parallel()
	a := startAuthor(t, "")
	a.pr.push(t, "the feature")
	a.set(t, "review.reviewers.small", []any{[]any{"claude"}})
	a.set(t, "review.rounds.small", 2)
	res, err := a.ask(t, &v1.AskRequest{Review: "7", Size: "small", Reviewers: "auto"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(res.Hint, "its last") || !strings.Contains(res.Hint, "run this round again") {
		t.Errorf("round 1 of 2: %s", res.Hint)
	}
	a.say(t, res.Agents[0].Id, v1.MessageType_MESSAGE_TYPE_FAILED, "no")
	waitFor(t, "the round to finish", func() bool {
		k, _ := a.d.Store().Read(context.Background()).GetAsk(res.Ask.Id)
		return k.Status == v1.AskStatus_ASK_STATUS_FINISHED
	})
	// One single reviewer used up one of the two: the next round is the last, though it is round 1.
	if _, err := a.ask(t, &v1.AskRequest{Review: "7", Size: "small", Kind: "claude"}); err != nil {
		t.Fatal(err)
	}
	again, err := a.ask(t, &v1.AskRequest{Review: "7", Size: "small", Reviewers: "auto"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(again.Hint, "round 2 of at most 2") || !strings.Contains(again.Hint, "its last") || strings.Contains(again.Hint, "run this round again") {
		t.Errorf("a round the ceiling leaves no other after: %s", again.Hint)
	}
}

// The "asked no round" line reads every ask of the PR, and a reused worker's older recorded PRs don't hide it.
func TestTheFooterNamesWhoAskedTheRoundsOfAPRTheWorkerDidNot(t *testing.T) {
	t.Parallel()
	a := startAuthor(t, "")
	a.pr.push(t, "the feature")
	a.commit(t)
	// The root ran a round on the worker's PR.
	a.reviewWorld.ask(t, &v1.AskRequest{Repo: a.pr.repo, Review: "7", Size: "small", Tier: "mid", Reviewers: "claude"})
	a.say(t, a.worker.Id, v1.MessageType_MESSAGE_TYPE_DONE, "PR "+a.pr.url()+" opened")
	got := a.doneBody(t)
	if !strings.Contains(got, a.worker.Name+" asked no review round itself; rounds of it were asked by "+a.lead.Name) {
		t.Errorf("rounds the root asked: %s", got)
	}
	// A round the root asked is not the worker's to repeat, but its own round is still its to ask: the done
	// goes through with the footer and the worker is nudged with the command, not bounced.
	if got := a.infoTo(t, a.worker.Id); !strings.Contains(got, "you asked no review round on it") || !strings.Contains(got, "mesh ask --review") {
		t.Errorf("the worker's notice though the root asked the round: %q", got)
	}
	// An older PR of a reused worker is recorded; the done names a new one with no round on it at all.
	err := a.d.Store().Write(context.Background(), nil, "", func(tx *store.Tx) error {
		return tx.PutAgentPR(&v1.PullRequest{AgentId: a.worker.Id, Url: strings.TrimSuffix(a.pr.url(), "7") + "6", Number: 6})
	})
	if err != nil {
		t.Fatal(err)
	}
	// A new PR with no round at all bounces the done (the stale recorded one hides nothing).
	if err := a.tryDone(t, "PR "+strings.TrimSuffix(a.pr.url(), "7")+"8 opened"); code(err) != connect.CodeFailedPrecondition ||
		!strings.Contains(err.Error(), "PR #8") || !strings.Contains(err.Error(), "no review round was asked") {
		t.Errorf("a new PR beside a stale recorded one: %v", err)
	}
}

// The footer's own-PR test reads the recorded head branch: a done that names another branch's PR first still gets
// the line for the worker's own, and one that names only another's gets none.
func TestTheFooterTellsTheWorkersOwnPRByItsHeadBranch(t *testing.T) {
	t.Parallel()
	a := startAuthor(t, "")
	a.pr.push(t, "the feature")
	a.commit(t)
	base := strings.TrimSuffix(a.pr.url(), "7")
	record := func(num int32, url, head string) {
		t.Helper()
		err := a.d.Store().Write(context.Background(), nil, "", func(tx *store.Tx) error {
			return tx.PutAgentPR(&v1.PullRequest{AgentId: a.worker.Id, Url: url, Number: num, State: "open", Source: "report", HeadRef: head})
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	record(9, base+"9", "someone-elses-branch")
	record(7, a.pr.url(), a.worker.Branch)
	// The worker's own PR (by its recorded head branch) with no round bounces the done; the foreign PR named
	// first is no part of the refusal. (The footer line for it surfaces once a round exists.)
	if err := a.tryDone(t, "built on "+base+"9, PR "+a.pr.url()+" opened"); code(err) != connect.CodeFailedPrecondition ||
		!strings.Contains(err.Error(), "#7") || strings.Contains(err.Error(), "#9") {
		t.Errorf("a foreign PR named first: %v", err)
	}
	// A link a done once named, recorded before GitHub gave its head branch, is not taken for the worker's own.
	record(5, base+"5", "")
	if err := a.tryDone(t, "also "+base+"5 and "+a.pr.url()); code(err) != connect.CodeFailedPrecondition ||
		!strings.Contains(err.Error(), "#7") || strings.Contains(err.Error(), "#5") {
		t.Errorf("an old link with no head branch: %v", err)
	}
	// Only another branch's PR named: no refusal for it, though the branch has commits and the link is the
	// first; the worker's own open PR with no round still bounces it (an unknown is not a pass).
	if err := a.tryDone(t, "see "+base+"9"); code(err) != connect.CodeFailedPrecondition ||
		strings.Contains(err.Error(), "#9") || !strings.Contains(err.Error(), "#7") {
		t.Errorf("a foreign PR only: %v", err)
	}
}

// A PR the worker opened from another branch of its run, checked out in a linked worktree of the repo, is its own in the
// footer too: a done naming it, with no round asked, says so; the same PR on a branch of another run does not.
func TestTheFooterTellsAPRFromAnotherBranchOfTheRunByItsWorktree(t *testing.T) {
	t.Parallel()
	a := startAuthor(t, "")
	a.commit(t)
	base := strings.TrimSuffix(a.pr.url(), "7")
	extra := "mesh/" + a.worker.RunId + "/extra"
	gitIn(t, a.pr.repo, "worktree", "add", "-q", "-b", extra, filepath.Join(shortdir.New(t), "extra"), "main")
	gitIn(t, a.pr.repo, "branch", "mesh/other-run/extra", "main")
	record := func(num int32, head string) {
		t.Helper()
		if err := a.d.Store().Write(context.Background(), nil, "", func(tx *store.Tx) error {
			return tx.PutAgentPR(&v1.PullRequest{AgentId: a.worker.Id, Url: base + strconv.Itoa(int(num)), Number: num, State: "open", Source: "report", HeadRef: head})
		}); err != nil {
			t.Fatal(err)
		}
	}
	record(8, extra)
	if err := a.tryDone(t, "done: PR "+base+"8"); code(err) != connect.CodeFailedPrecondition ||
		!strings.Contains(err.Error(), "#8") || !strings.Contains(err.Error(), "no review round was asked") {
		t.Errorf("a PR from a branch of its run in a linked worktree: %v", err)
	}
	record(9, "mesh/other-run/extra")
	// The other run's PR is not its own: no refusal names it (the refusal still names its own PR #8, open
	// with no round, which the open-PR pass adds though this done does not name it).
	if err := a.tryDone(t, "also "+base+"9"); code(err) != connect.CodeFailedPrecondition || strings.Contains(err.Error(), "#9") {
		t.Errorf("a PR from a branch of another run: %v", err)
	}
}

func TestAVerdictsNotFoundErrorSaysByYouOnlyToAWorker(t *testing.T) {
	t.Parallel()
	a := startAuthor(t, "")
	a.pr.push(t, "the feature")
	if err := a.verdict(t, a.asRoot, "nobody", 1, 0); code(err) != connect.CodeNotFound || strings.Contains(err.Error(), "by you") {
		t.Errorf("root: %v", err)
	}
	if err := a.verdict(t, a.asWorker, "nobody", 1, 0); code(err) != connect.CodeNotFound || !strings.Contains(err.Error(), "by you") {
		t.Errorf("worker: %v", err)
	}
}

// A reviewer that hung without reporting does not hold its asker's nudge past `ask.timeout`.
func TestAWorkerIsNudgedOnceItsSingleReviewerHasHadAskTimeoutToAnswer(t *testing.T) {
	t.Parallel()
	a := newAcct(t)
	a.setting("accountability.nudge_after", 1.0)
	a.setting("ask.timeout", 60.0)
	a.state(v1.AgentState_AGENT_STATE_IDLE, time.Now())
	a.taskRead()
	a.seedAgent(a.run.Id, "a-r1", "repo-review-7-claude", "a-w1", v1.AgentRole_AGENT_ROLE_REVIEWER)
	// The reviewer was spawned with that ask, two minutes ago: backdate it too, or the daemon reads a fresh
	// helper still within its time and holds the nudge for it.
	if err := a.d.Store().Write(context.Background(), nil, "", func(tx *store.Tx) error {
		r, err := tx.GetAgent("a-r1")
		if err != nil {
			return err
		}
		r.CreatedAt = timestamppb.New(time.Now().Add(-2 * time.Minute))
		return tx.PutAgent(r)
	}); err != nil {
		t.Fatal(err)
	}
	err := a.d.Store().Write(context.Background(), nil, "", func(tx *store.Tx) error {
		return tx.PutAsk(&v1.Ask{Id: "k1", RunId: a.run.Id, CallerId: "a-w1", CallerName: "repo-one", Kind: v1.AskKind_ASK_KIND_REVIEW,
			Status: v1.AskStatus_ASK_STATUS_FINISHED, CreatedAt: timestamppb.New(time.Now().Add(-2 * time.Minute)),
			Members: []*v1.AskMember{{AgentId: "a-r1", Name: "repo-review-7-claude", Status: v1.AskMemberStatus_ASK_MEMBER_STATUS_PENDING}}})
	})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(1200 * time.Millisecond)
	a.pass()
	if n := a.mailOf("a-w1", "[mesh nudge]"); n != 1 {
		t.Errorf("nudges with its reviewer long overdue: %d", n)
	}
}

// Only an answers info of the daemon (newer than the task) is the agent's next work; its other infos hold nothing.
func TestOnlyARoundsAnswersHoldAWorkersNudge(t *testing.T) {
	t.Parallel()
	a := newAcct(t)
	a.setting("accountability.nudge_after", 1.0)
	a.state(v1.AgentState_AGENT_STATE_IDLE, time.Now())
	tell := func(body string, at time.Time) {
		t.Helper()
		err := a.d.Store().Write(context.Background(), nil, "", func(tx *store.Tx) error {
			return tx.PutMessage(&v1.Message{Id: "m-" + body[:12], RunId: a.run.Id, From: &v1.Actor{Id: "meshd", Name: "mesh"}, ToId: "a-w1", ToName: "repo-one",
				Type: v1.MessageType_MESSAGE_TYPE_INFO, Body: body, CreatedAt: timestamppb.New(at)})
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	tell("[mesh answers k0] an answer from before the task", time.Now().Add(-time.Hour))
	a.taskRead()
	// The task's reading marks the first one read too: write the unread ones after it.
	tell("[mesh alert exited x] a child ended", time.Now())
	time.Sleep(1200 * time.Millisecond)
	a.pass()
	if n := a.mailOf("a-w1", "[mesh nudge]"); n != 1 {
		t.Fatalf("nudges with only an alert unread: %d", n)
	}
}

// The round ceiling is checked where the ask is stored: two rounds asked at once can't both pass.
func TestTwoRoundsAskedAtOnceDoNotBothPassTheCeiling(t *testing.T) {
	t.Parallel()
	a := startAuthor(t, "")
	a.pr.push(t, "the feature")
	a.set(t, "review.reviewers.small", []any{[]any{"claude"}})
	var wg sync.WaitGroup
	errs := make([]error, 3)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = a.ask(t, &v1.AskRequest{Review: "7", Size: "small", Reviewers: "auto"})
		}()
	}
	wg.Wait()
	ok := 0
	for _, err := range errs {
		if err == nil {
			ok++
		}
	}
	if ok != 1 {
		t.Errorf("%d of 3 simultaneous rounds started, want 1: %v", ok, errs)
	}
}

// A done of a worker with no commits that names a PR names somebody else's: no "asked no round" refusal.
func TestTheFooterSaysNothingOfAPRAWorkerWithNoCommitsNamed(t *testing.T) {
	t.Parallel()
	a := startAuthor(t, "")
	a.say(t, a.worker.Id, v1.MessageType_MESSAGE_TYPE_DONE, "I read PR "+a.pr.url()+" and found nothing")
	if got := a.doneBody(t); strings.Contains(got, "[mesh reviews]") {
		t.Errorf("a footer on a worker with no work: %s", got)
	}
	a.commit(t)
	if err := a.tryDone(t, "PR "+a.pr.url()+" opened"); code(err) != connect.CodeFailedPrecondition || !strings.Contains(err.Error(), "no review round was asked") {
		t.Errorf("no refusal once it has commits: %v", err)
	}
}

// The footer finds a PR's rounds however the done spells its URL.
func TestTheFooterFindsRoundsByTheNormalizedPRURL(t *testing.T) {
	t.Parallel()
	a := startAuthor(t, "")
	a.pr.push(t, "the feature")
	a.commit(t)
	a.reviewWorld.ask(t, &v1.AskRequest{Repo: a.pr.repo, Review: "7", Size: "small", Tier: "mid", Reviewers: "claude"})
	typed := "https://github.com/O/Shop-API/pull/7"
	a.say(t, a.worker.Id, v1.MessageType_MESSAGE_TYPE_DONE, "PR "+typed+" opened")
	if got := a.doneBody(t); !strings.Contains(got, "asked no review round itself; rounds of it were asked by "+a.lead.Name) {
		t.Errorf("a differently typed URL: %s", got)
	}
}

func TestAReviewTierCannotBeTop(t *testing.T) {
	t.Parallel()
	w := startReviews(t)
	for _, k := range []string{"review.tier.small", "review.tier.large"} {
		_, err := w.device.Mesh.SetSetting(context.Background(), connect.NewRequest(&v1.SetSettingRequest{Meta: meta(""), Key: k, Value: val(t, "top")}))
		if code(err) != connect.CodeInvalidArgument {
			t.Errorf("%s = top: %v", k, err)
		}
	}
}

// A round with a model names a one-reviewer ask's option: the error says so, not that the tier is missing.
func TestARoundWithAModelIsToldThatModelIsForOneReviewer(t *testing.T) {
	t.Parallel()
	a := startAuthor(t, "")
	a.pr.push(t, "the feature")
	_, err := a.ask(t, &v1.AskRequest{Review: "7", Size: "small", Reviewers: "auto", Model: "opus"})
	if code(err) != connect.CodeInvalidArgument || !strings.Contains(err.Error(), "for one reviewer") {
		t.Errorf("round with a model: %v", err)
	}
}

// A PR given by URL names its repo: it must be the worker's own, though no --repo says otherwise.
func TestAWorkerReviewsNoPRByURLOfAnotherGitHubRepo(t *testing.T) {
	t.Parallel()
	a := startAuthor(t, "")
	a.pr.push(t, "the feature")
	a.set(t, "review.reviewers.small", []any{[]any{"claude"}})
	// The origin is a GitHub URL that git maps back to the local repo, so fetches still work.
	for _, args := range [][]string{
		{"config", "url." + a.pr.repo + ".insteadOf", "https://github.com/o/shop-api.git"},
		{"remote", "set-url", "origin", "https://github.com/o/shop-api.git"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", a.pr.repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	_, err := a.ask(t, &v1.AskRequest{Review: "https://github.com/o/other/pull/7", Size: "small", Reviewers: "auto"})
	if code(err) != connect.CodePermissionDenied || !strings.Contains(err.Error(), "own repo") {
		t.Errorf("another repo's PR URL: %v", err)
	}
	if _, err := a.ask(t, &v1.AskRequest{Review: "https://github.com/O/Shop-API/pull/7", Size: "small", Reviewers: "auto"}); err != nil {
		t.Errorf("its own repo's PR URL: %v", err)
	}
	// A fork's origin, the PR on its upstream remote: the PR is still its own.
	if out, err := exec.Command("git", "-C", a.pr.repo, "remote", "add", "upstream", "https://github.com/org/shop-api.git").CombinedOutput(); err != nil {
		t.Fatalf("git remote add: %v %s", err, out)
	}
	if _, err := a.ask(t, &v1.AskRequest{Review: "https://github.com/org/shop-api/pull/7", Size: "small", Reviewers: "auto"}); code(err) == connect.CodePermissionDenied {
		t.Errorf("a PR on its upstream remote: %v", err)
	}
}

// A worker registered on mesh/<run>/<slug> that moved its work to another branch (and opened its PR from it) still
// reviews its own PR: the branch checked out in its own worktree counts. Another PR's head still does not.
func TestAWorkerThatMovedToAnotherBranchStillReviewsItsPR(t *testing.T) {
	t.Parallel()
	a := startAuthor(t, "")
	a.set(t, "review.reviewers.small", []any{[]any{"claude"}})
	if out, err := exec.Command("git", "-C", a.worker.Worktree, "switch", "-q", "-c", "moved-on").CombinedOutput(); err != nil {
		t.Fatalf("git switch: %v %s", err, out)
	}
	a.commit(t) // work of its own on the branch it moved to
	a.pr.headRef = "moved-on"
	a.pr.push(t, "the feature")
	res, err := a.ask(t, &v1.AskRequest{Review: "7", Size: "small", Reviewers: "auto"})
	if err != nil {
		t.Fatalf("a PR from the branch its worktree is on: %v", err)
	}
	if len(res.Agents) != 1 {
		t.Errorf("round %v", res)
	}
	a.pr.headRef = "somebody-elses"
	a.pr.push(t, "again")
	if _, err := a.ask(t, &v1.AskRequest{Review: "7", Size: "small", Kind: "claude"}); code(err) != connect.CodePermissionDenied {
		t.Errorf("another PR: %v", err)
	}
	// Switching its worktree onto another worker's branch does not make that worker's PR its own.
	other := a.reviewWorld.spawnUnder(t, a.asRoot, "other", &v1.SpawnAgentRequest{About: "test worker", Repo: a.pr.repo})
	if out, err := exec.Command("git", "-C", a.worker.Worktree, "checkout", "-q", "--ignore-other-worktrees", other.Branch).CombinedOutput(); err != nil {
		t.Fatalf("git checkout: %v %s", err, out)
	}
	a.pr.headRef = other.Branch
	a.pr.push(t, "theirs")
	if _, err := a.ask(t, &v1.AskRequest{Review: "7", Size: "small", Kind: "claude"}); code(err) != connect.CodePermissionDenied {
		t.Errorf("another worker's branch checked out in its worktree: %v", err)
	}
}

// A worker that stacks PRs names its branches `mesh/<run>/<slug>`, `<slug>-2`, `<slug>-3`: registered on one, it opens
// the next from a worktree that has moved on. Its series is its own, and so is any other branch of its run that no other
// agent owns; another run's branch and a branch another worker is registered on are not.
func TestAWorkersOwnStackedPRsAreItsOwn(t *testing.T) {
	t.Parallel()
	a := startAuthor(t, "")
	a.set(t, "review.reviewers.small", []any{[]any{"claude"}})
	series := regexp.MustCompile(`-[0-9]+$`).ReplaceAllString(a.worker.Branch, "")
	for _, head := range []string{series + "-3", series, series + "-12"} {
		a.pr.headRef = head
		a.pr.push(t, "stacked "+head)
		// The guard is what is under test: the later rounds meet the ceiling of one round, which is not it.
		if _, err := a.ask(t, &v1.AskRequest{Review: "7", Size: "small", Kind: "claude"}); code(err) == connect.CodePermissionDenied {
			t.Errorf("its own series, %s: %v", head, err)
		}
	}
	parts := strings.Split(series, "/")
	a.movedAskRefused(t, "another run's series", "mesh/other-run/"+parts[2]+"-3")
	for _, head := range []string{series + "-ui", series + "x-3"} { // another slug of its run: its own second PR
		a.pr.headRef = head
		a.pr.push(t, "another branch of its run "+head)
		if _, err := a.ask(t, &v1.AskRequest{Review: "7", Size: "small", Kind: "claude"}); code(err) == connect.CodePermissionDenied {
			t.Errorf("another branch of its run, %s: %v", head, err)
		}
	}
	// Another worker registered on a branch of the series owns it: its PR is not this worker's.
	other := a.reviewWorld.spawnUnder(t, a.asRoot, parts[2]+"-5", &v1.SpawnAgentRequest{About: "test worker", Repo: a.pr.repo})
	if other.Branch != series+"-5" {
		t.Fatalf("the other worker is on %s, want %s", other.Branch, series+"-5")
	}
	a.movedAskRefused(t, "another worker registered on a branch of the series", other.Branch)
}

// movedAskRefused is a worker whose worktree is on `head` asking a review of the PR from it: refused as another's.
func (a *authorWorld) movedAskRefused(t *testing.T, why, head string) {
	t.Helper()
	a.pr.headRef = head
	a.pr.push(t, why)
	if _, err := a.ask(t, &v1.AskRequest{Review: "7", Size: "small", Kind: "claude"}); code(err) != connect.CodePermissionDenied {
		t.Errorf("%s: %v", why, err)
	}
}

// The branch checked out in a worker's own worktree is its own PR's only when nothing says it is someone else's:
// the repo's default branch, a branch with no commit of the worker's own, a branch another worker has checked out
// in its worktree, and a PR another worker owns are all refused.
func TestAMovedBranchIsTheWorkersOwnOnlyWhenNothingMakesItAnothers(t *testing.T) {
	t.Parallel()
	t.Run("the default branch", func(t *testing.T) {
		a := startAuthor(t, "")
		gitIn(t, a.worker.Worktree, "checkout", "-q", "--ignore-other-worktrees", "main")
		a.commit(t) // work on it, so that only its being the default branch refuses it
		a.movedAskRefused(t, "main is nobody's PR", "main")
	})
	t.Run("no commit of its own", func(t *testing.T) {
		a := startAuthor(t, "")
		gitIn(t, a.worker.Worktree, "switch", "-q", "-c", "empty-branch")
		a.movedAskRefused(t, "a branch with no work of its own", "empty-branch")
	})
	t.Run("checked out by another worker", func(t *testing.T) {
		a := startAuthor(t, "")
		other := a.reviewWorld.spawnUnder(t, a.asRoot, "other", &v1.SpawnAgentRequest{About: "test worker", Repo: a.pr.repo})
		gitIn(t, other.Worktree, "switch", "-q", "-c", "feat-b") // it moved, as this worker will claim to have
		gitIn(t, other.Worktree, "commit", "-q", "--allow-empty", "-m", "theirs")
		a.commit(t)
		gitIn(t, a.worker.Worktree, "checkout", "-q", "--ignore-other-worktrees", "feat-b")
		a.movedAskRefused(t, "a branch another worker has checked out", "feat-b")
	})
	t.Run("a PR another worker owns", func(t *testing.T) {
		a := startAuthor(t, "")
		other := a.reviewWorld.spawnUnder(t, a.asRoot, "other", &v1.SpawnAgentRequest{About: "test worker", Repo: a.pr.repo})
		gitIn(t, a.worker.Worktree, "switch", "-q", "-c", "moved-on")
		a.commit(t)
		a.pr.headRef = "moved-on"
		a.pr.push(t, "the feature")
		if err := a.d.Store().Write(context.Background(), nil, "", func(tx *store.Tx) error {
			return tx.PutAgentPR(&v1.PullRequest{AgentId: other.Id, Url: a.pr.url(), Number: 7, State: "open", Source: "report"})
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := a.ask(t, &v1.AskRequest{Review: "7", Size: "small", Kind: "claude"}); code(err) != connect.CodePermissionDenied {
			t.Errorf("a PR another worker's record holds: %v", err)
		}
	})
}

// A worker that opens a second PR on another branch of its run (`mesh/<run>/<other>`), from a worktree it made or
// from a branch it has moved off, reviews it when no other agent owns it. A branch of another run, the one the repo's
// main checkout is on, and one another agent owns are still the root's.
func TestAWorkerReviewsAPRFromAnotherBranchOfItsRunThatItMade(t *testing.T) {
	t.Parallel()
	newBranch := func(a *authorWorld, branch string, checkout bool) string {
		t.Helper()
		gitIn(t, a.pr.repo, "branch", branch, "main")
		if !checkout {
			return ""
		}
		dir := filepath.Join(shortdir.New(t), "extra")
		gitIn(t, a.pr.repo, "worktree", "add", "-q", dir, branch)
		gitIn(t, dir, "commit", "-q", "--allow-empty", "-m", "its work")
		return dir
	}
	refused := func(a *authorWorld, why, head string) {
		t.Helper()
		a.pr.headRef = head
		a.pr.push(t, why)
		if _, err := a.ask(t, &v1.AskRequest{Review: "7", Size: "small", Kind: "claude"}); code(err) != connect.CodePermissionDenied {
			t.Errorf("%s: %v", why, err)
		}
	}
	t.Run("a worktree it made", func(t *testing.T) {
		a := startAuthor(t, "")
		a.set(t, "review.reviewers.small", []any{[]any{"claude"}})
		head := "mesh/" + a.worker.RunId + "/extra"
		newBranch(a, head, true)
		a.pr.headRef = head
		a.pr.push(t, "its other change")
		if _, err := a.ask(t, &v1.AskRequest{Review: "7", Size: "small", Reviewers: "auto"}); err != nil {
			t.Fatalf("a PR from a branch of its run checked out in a worktree of the repo: %v", err)
		}
	})
	t.Run("not checked out anywhere", func(t *testing.T) {
		a := startAuthor(t, "")
		a.set(t, "review.reviewers.small", []any{[]any{"claude"}})
		head := "mesh/" + a.worker.RunId + "/extra"
		newBranch(a, head, false)
		a.pr.headRef = head
		a.pr.push(t, "a second PR from a branch it moved off")
		if _, err := a.ask(t, &v1.AskRequest{Review: "7", Size: "small", Reviewers: "auto"}); err != nil {
			t.Fatalf("a PR from another branch of its run that no agent owns: %v", err)
		}
	})
	t.Run("the main checkout", func(t *testing.T) {
		a := startAuthor(t, "")
		head := "mesh/" + a.worker.RunId + "/extra"
		newBranch(a, head, false)
		gitIn(t, a.pr.repo, "checkout", "-q", head)
		t.Cleanup(func() { gitIn(t, a.pr.repo, "checkout", "-q", "main") })
		refused(a, "the user's own checkout is not the worker's", head)
	})
	t.Run("another run", func(t *testing.T) {
		a := startAuthor(t, "")
		head := "mesh/other-run/extra"
		newBranch(a, head, true)
		refused(a, "a branch of another run", head)
	})
	t.Run("another worker owns it", func(t *testing.T) {
		a := startAuthor(t, "")
		head := "mesh/" + a.worker.RunId + "/extra"
		newBranch(a, head, true)
		other := a.reviewWorld.spawnUnder(t, a.asRoot, "other", &v1.SpawnAgentRequest{About: "test worker", Repo: a.pr.repo})
		if err := a.d.Store().Write(context.Background(), nil, "", func(tx *store.Tx) error {
			cur, err := tx.GetAgent(other.Id)
			if err != nil {
				return err
			}
			cur.Branch = head // it was registered on that branch
			return tx.PutAgent(cur)
		}); err != nil {
			t.Fatal(err)
		}
		refused(a, "a branch another worker is registered on", head)
	})
	t.Run("another worker has its PR recorded", func(t *testing.T) {
		a := startAuthor(t, "")
		head := "mesh/" + a.worker.RunId + "/extra"
		newBranch(a, head, true)
		other := a.reviewWorld.spawnUnder(t, a.asRoot, "other", &v1.SpawnAgentRequest{About: "test worker", Repo: a.pr.repo})
		a.pr.headRef = head
		a.pr.push(t, "theirs")
		if err := a.d.Store().Write(context.Background(), nil, "", func(tx *store.Tx) error {
			return tx.PutAgentPR(&v1.PullRequest{AgentId: other.Id, Url: a.pr.url(), Number: 7, State: "open", Source: "report"})
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := a.ask(t, &v1.AskRequest{Review: "7", Size: "small", Kind: "claude"}); code(err) != connect.CodePermissionDenied {
			t.Errorf("a PR another worker's record holds: %v", err)
		}
	})
	t.Run("its report names the PR", func(t *testing.T) {
		a := startAuthor(t, "")
		a.set(t, "review.reviewers.small", []any{[]any{"claude"}})
		head := "mesh/" + a.worker.RunId + "/extra"
		newBranch(a, head, false) // its worktree is gone by now
		a.pr.headRef = head
		a.pr.push(t, "its other change")
		if err := a.d.Store().Write(context.Background(), nil, "", func(tx *store.Tx) error {
			return tx.PutAgentPR(&v1.PullRequest{AgentId: a.worker.Id, Url: a.pr.url(), Number: 7, State: "open", Source: "report", HeadRef: head})
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := a.ask(t, &v1.AskRequest{Review: "7", Size: "small", Reviewers: "auto"}); err != nil {
			t.Fatalf("a PR its report named: %v", err)
		}
	})
	t.Run("the reviewer is of another CLI than its author's", func(t *testing.T) {
		a := startAuthor(t, "")
		a.set(t, "review.reviewers.small", []any{[]any{"claude", "agy"}})
		head := "mesh/" + a.worker.RunId + "/extra"
		newBranch(a, head, true)
		a.pr.headRef = head
		a.pr.push(t, "its other change")
		res, err := a.ask(t, &v1.AskRequest{Review: "7", Size: "small", Reviewers: "auto"})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Agents) != 1 || res.Agents[0].Kind != "agy" {
			t.Errorf("a claude worker's PR from a branch no agent is registered on was reviewed by %v, want agy: its author's own CLI goes last", res.Agents)
		}
	})
	t.Run("a worktree that was removed", func(t *testing.T) {
		a := startAuthor(t, "")
		a.set(t, "review.reviewers.small", []any{[]any{"claude"}})
		head := "mesh/" + a.worker.RunId + "/extra"
		dir := newBranch(a, head, true)
		if err := os.RemoveAll(dir); err != nil { // gone without `git worktree remove`: git still lists it, as prunable
			t.Fatal(err)
		}
		a.pr.headRef = head
		a.pr.push(t, "its branch outlives its worktree")
		if _, err := a.ask(t, &v1.AskRequest{Review: "7", Size: "small", Reviewers: "auto"}); err != nil {
			t.Fatalf("a branch of its run whose worktree is gone: %v", err)
		}
	})
	t.Run("its own worktree on a branch with no commit of its own", func(t *testing.T) {
		a := startAuthor(t, "")
		head := "mesh/" + a.worker.RunId + "/empty"
		gitIn(t, a.worker.Worktree, "switch", "-q", "-c", head)
		refused(a, "nobody's PR", head)
	})
}
