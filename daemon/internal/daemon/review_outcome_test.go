package daemon_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/daemon"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// verdictFull records a verdict with every count.
func (a *authorWorld) verdictFull(t *testing.T, c agentmeshv1connect.MeshServiceClient, reviewer string, agree, other, disagree, blocking, declinedBlocking int32) error {
	t.Helper()
	_, err := c.RecordVerdict(context.Background(), connect.NewRequest(&v1.RecordVerdictRequest{Meta: meta(""), Pr: "7", Reviewer: reviewer,
		Agree: agree, Other: other, Disagree: disagree, Blocking: blocking, DeclinedBlocking: declinedBlocking}))
	return err
}

// a round of one reviewer that answered, as the worker's own PR #7 has after its first round.
func (a *authorWorld) answeredRound(t *testing.T) *v1.AskResponse {
	t.Helper()
	a.pr.push(t, "the feature")
	a.commit(t)
	a.set(t, "review.reviewers.small", []any{[]any{"claude"}})
	res, err := a.ask(t, &v1.AskRequest{Review: "7", Size: "small", Reviewers: "auto"})
	if err != nil {
		t.Fatal(err)
	}
	a.say(t, res.Agents[0].Id, v1.MessageType_MESSAGE_TYPE_DONE, "findings")
	waitFor(t, "the round to finish", func() bool {
		k, _ := a.d.Store().Read(context.Background()).GetAsk(res.Ask.Id)
		return k.Status == v1.AskStatus_ASK_STATUS_FINISHED
	})
	return res
}

func (a *authorWorld) doneNaming7(t *testing.T) string {
	t.Helper()
	a.say(t, a.worker.Id, v1.MessageType_MESSAGE_TYPE_DONE, "PR "+a.pr.url()+" done")
	return a.doneBody(t)
}

func (a *authorWorld) recordPR(t *testing.T, num int32, url, state, checks, head string) {
	t.Helper()
	err := a.d.Store().Write(context.Background(), nil, "", func(tx *store.Tx) error {
		return tx.PutAgentPR(&v1.PullRequest{AgentId: a.worker.Id, Url: url, Number: num, State: state, Checks: checks, Source: "report", HeadRef: head})
	})
	if err != nil {
		t.Fatal(err)
	}
}

// The lead reads one line per PR: SETTLED, or NEEDS YOU with what is open, never the findings.
func TestAWorkersDoneCarriesOneOutcomeLinePerPR(t *testing.T) {
	t.Parallel()
	t.Run("settled", func(t *testing.T) {
		a := startAuthor(t, "")
		a.answeredRound(t)
		reviewer := filepath.Base(a.pr.repo) + "-review-7-claude"
		if err := a.verdictFull(t, a.asWorker, reviewer, 3, 1, 1, 2, 0); err != nil {
			t.Fatal(err)
		}
		got := a.doneNaming7(t)
		if !strings.Contains(got, "PR #7: SETTLED: 1 round(s) (claude); 5 finding(s): 3 agreed, 1 other, 1 disagreed (0 blocking declined); checks none") {
			t.Errorf("%s", got)
		}
		if strings.Contains(got, "NEEDS YOU") || strings.Contains(got, "Answers:") {
			t.Errorf("a settled PR points at its findings: %s", got)
		}
	})
	t.Run("a blocking finding the author declined needs the lead until the root judges it", func(t *testing.T) {
		a := startAuthor(t, "")
		res := a.answeredRound(t)
		reviewer := filepath.Base(a.pr.repo) + "-review-7-claude"
		if err := a.verdictFull(t, a.asWorker, reviewer, 1, 1, 0, 1, 1); err != nil {
			t.Fatal(err)
		}
		got := a.doneNaming7(t)
		for _, want := range []string{"PR #7: NEEDS YOU", reviewer + ": 1 blocking finding(s) declined by the author", "Answers: " + res.Ask.AnswersPath} {
			if !strings.Contains(got, want) {
				t.Errorf("lacks %q: %s", want, got)
			}
		}
		if strings.Contains(got, "SETTLED") {
			t.Errorf("settled over a declined blocking finding: %s", got)
		}
		// The root judged it: its verdict replaces the author's, and settles.
		if err := a.verdictFull(t, a.asRoot, reviewer, 1, 1, 0, 1, 0); err != nil {
			t.Fatal(err)
		}
		if got := a.doneNaming7(t); !strings.Contains(got, "PR #7: SETTLED") {
			t.Errorf("after the root's verdict: %s", got)
		}
	})
	t.Run("a reviewer that answered with no findings is judged by an all-zero verdict", func(t *testing.T) {
		a := startAuthor(t, "")
		a.answeredRound(t)
		reviewer := filepath.Base(a.pr.repo) + "-review-7-claude"
		if got := a.doneNaming7(t); !strings.Contains(got, "answered and has no verdict recorded") {
			t.Fatalf("before the verdict: %s", got)
		}
		if err := a.verdictFull(t, a.asWorker, reviewer, 0, 0, 0, 0, 0); err != nil {
			t.Fatalf("an all-zero verdict: %v", err)
		}
		if got := a.doneNaming7(t); strings.Contains(got, "no verdict recorded") || !strings.Contains(got, "0 finding(s)") {
			t.Errorf("after the verdict: %s", got)
		}
	})
	t.Run("declined blocking is at most disagree and other", func(t *testing.T) {
		a := startAuthor(t, "")
		a.answeredRound(t)
		reviewer := filepath.Base(a.pr.repo) + "-review-7-claude"
		if err := a.verdictFull(t, a.asWorker, reviewer, 2, 0, 0, 1, 1); code(err) != connect.CodeInvalidArgument {
			t.Errorf("a declined blocking finding with nothing declined: %v", err)
		}
	})
	t.Run("an answer nobody judged, a failing check and a pending one", func(t *testing.T) {
		a := startAuthor(t, "")
		a.answeredRound(t)
		reviewer := filepath.Base(a.pr.repo) + "-review-7-claude"
		if got := a.doneNaming7(t); !strings.Contains(got, "NEEDS YOU: "+reviewer+" answered and has no verdict recorded") {
			t.Errorf("no verdict: %s", got)
		}
		if err := a.verdictFull(t, a.asWorker, reviewer, 1, 0, 0, 0, 0); err != nil {
			t.Fatal(err)
		}
		for _, checks := range []string{"failing", "pending"} {
			a.recordPR(t, 7, a.pr.url(), "open", checks, a.worker.Branch)
			if got := a.doneNaming7(t); !strings.Contains(got, "PR #7: NEEDS YOU: checks "+checks) {
				t.Errorf("checks %s: %s", checks, got)
			}
		}
		a.recordPR(t, 7, a.pr.url(), "open", "pass", a.worker.Branch)
		if got := a.doneNaming7(t); !strings.Contains(got, "SETTLED") || !strings.Contains(got, "checks pass") {
			t.Errorf("checks pass: %s", got)
		}
	})
	t.Run("a reviewer that did not answer", func(t *testing.T) {
		a := startAuthor(t, "")
		a.pr.push(t, "the feature")
		a.commit(t)
		a.set(t, "review.reviewers.small", []any{[]any{"claude"}})
		res, err := a.ask(t, &v1.AskRequest{Review: "7", Size: "small", Reviewers: "auto"})
		if err != nil {
			t.Fatal(err)
		}
		a.say(t, res.Agents[0].Id, v1.MessageType_MESSAGE_TYPE_FAILED, "no")
		waitFor(t, "the round to finish", func() bool {
			k, _ := a.d.Store().Read(context.Background()).GetAsk(res.Ask.Id)
			return k.Status == v1.AskStatus_ASK_STATUS_FINISHED
		})
		if got := a.doneNaming7(t); !strings.Contains(got, "NEEDS YOU: ") || !strings.Contains(got, " did not answer") {
			t.Errorf("an unanswered round is a pass: %s", got)
		}
	})
	t.Run("a round still collecting", func(t *testing.T) {
		a := startAuthor(t, "")
		a.pr.push(t, "the feature")
		a.commit(t)
		a.set(t, "review.reviewers.small", []any{[]any{"claude"}})
		if _, err := a.ask(t, &v1.AskRequest{Review: "7", Size: "small", Reviewers: "auto"}); err != nil {
			t.Fatal(err)
		}
		if got := a.doneNaming7(t); !strings.Contains(got, "NEEDS YOU: a round is still collecting its answers") {
			t.Errorf("%s", got)
		}
	})
	t.Run("an open PR of its own with no round is not settled, named or not", func(t *testing.T) {
		a := startAuthor(t, "")
		a.answeredRound(t)
		reviewer := filepath.Base(a.pr.repo) + "-review-7-claude"
		if err := a.verdictFull(t, a.asWorker, reviewer, 1, 0, 0, 0, 0); err != nil {
			t.Fatal(err)
		}
		a.recordPR(t, 8, strings.TrimSuffix(a.pr.url(), "7")+"8", "open", "", a.worker.Branch)
		// The second open PR has no round at all, so the whole done bounces naming it (PR #7's settled line
		// is pinned by the subtests above; a bounced done reaches the parent with no line at all).
		if err := a.tryDone(t, "PR "+a.pr.url()+" done"); code(err) != connect.CodeFailedPrecondition ||
			!strings.Contains(err.Error(), "#8") || !strings.Contains(err.Error(), "no review round was asked") {
			t.Errorf("a second open PR with no round: %v", err)
		}
		// A done that names none of its PRs does not read as settled either: the open PR bounces it too.
		if err := a.tryDone(t, "finished"); code(err) != connect.CodeFailedPrecondition || !strings.Contains(err.Error(), "#8") {
			t.Errorf("a done with no PR link: %v", err)
		}
	})
}

// A PR on a branch of the worker's series (`<slug>-3`) is its own: the footer knows it (TODO: a worker's PR on a
// branch outside its registered one).
func TestTheFooterKnowsAWorkersPROnABranchOfItsSeries(t *testing.T) {
	t.Parallel()
	a := startAuthor(t, "")
	a.commit(t)
	series := a.worker.Branch + "-3"
	a.recordPR(t, 7, a.pr.url(), "merged", "", series) // not open: only the done's own-PR test can name it
	if err := a.tryDone(t, "PR "+a.pr.url()+" done"); code(err) != connect.CodeFailedPrecondition ||
		!strings.Contains(err.Error(), "#7") || !strings.Contains(err.Error(), "no review round was asked") {
		t.Errorf("its stacked PR is not its own: %v", err)
	}
	// Another run's branch is not: the done goes through and carries no line for the PR.
	a.recordPR(t, 7, a.pr.url(), "merged", "", "mesh/other-run/shop-3")
	if err := a.tryDone(t, "PR "+a.pr.url()+" done"); err != nil {
		t.Fatalf("a foreign branch taken for its series: %v", err)
	}
	if got := a.doneBody(t); strings.Contains(got, "PR #7") {
		t.Errorf("a foreign branch taken for its series: %s", got)
	}
}

// A PR the worker asked a round on is its own whatever its recorded head says (the guard let the round through).
func TestTheFooterKnowsAPRTheWorkerAskedARoundOn(t *testing.T) {
	t.Parallel()
	a := startAuthor(t, "")
	a.answeredRound(t)
	a.recordPR(t, 7, a.pr.url(), "open", "", "some-other-branch")
	if got := a.doneNaming7(t); !strings.Contains(got, "PR #7: NEEDS YOU: "+filepath.Base(a.pr.repo)+"-review-7-claude answered and has no verdict") {
		t.Errorf("%s", got)
	}
}

// A worker whose PR is risky (`--reviews relay`) runs a relay and no plain round; its outcome is settled only once
// the relay has run.
func TestAWorkerOnARelayRunsItAndIsSettledOnlyWhenItHas(t *testing.T) {
	t.Parallel()
	a := startAuthor(t, "relay")
	a.pr.push(t, "the feature")
	a.commit(t)
	for _, req := range []*v1.AskRequest{
		{Review: "7", Size: "small", Reviewers: "auto"},
		{Review: "7", Size: "small", Kind: "claude"},
	} {
		if _, err := a.ask(t, req); code(err) != connect.CodeFailedPrecondition || !strings.Contains(err.Error(), "relay") {
			t.Errorf("%v on a relay worker: %v", req, err)
		}
	}
	// Before any relay step the done bounces, with the relay command (not a plain round) as the remedy.
	if err := a.tryDone(t, "PR "+a.pr.url()+" done"); code(err) != connect.CodeFailedPrecondition ||
		!strings.Contains(err.Error(), "mesh ask --repo . --review 7 --relay") {
		t.Errorf("before the relay: %v", err)
	}
	res, err := a.ask(t, &v1.AskRequest{Repo: a.pr.repo, Review: "7", Relay: true, Risk: "security"})
	if err != nil {
		t.Fatalf("a relay step by its worker: %v", err)
	}
	a.say(t, res.Agents[0].Id, v1.MessageType_MESSAGE_TYPE_DONE, "findings")
	waitFor(t, "the step to finish", func() bool {
		k, _ := a.d.Store().Read(context.Background()).GetAsk(res.Ask.Id)
		return k.Status == v1.AskStatus_ASK_STATUS_FINISHED
	})
	reviewer := res.Agents[0].Name
	if err := a.verdictFull(t, a.asWorker, reviewer, 2, 0, 0, 1, 0); err != nil {
		t.Fatal(err)
	}
	if got := a.doneNaming7(t); !strings.Contains(got, "its relay is unfinished (step 1 of 3, with findings to fix)") {
		t.Errorf("a relay with findings left: %s", got)
	}
	// A step with nothing to fix ends it.
	if err := a.verdictFull(t, a.asWorker, reviewer, 0, 0, 2, 0, 0); err != nil {
		t.Fatal(err)
	}
	if got := a.doneNaming7(t); !strings.Contains(got, "PR #7: SETTLED: relay, 1 step(s)") {
		t.Errorf("a relay with nothing left: %s", got)
	}
}

// The root's brief shows one word of a worker's reviews, so it can run the board without opening a done.
func TestTheBriefShowsAWorkersReviewOutcomeInOneWord(t *testing.T) {
	t.Parallel()
	a := startAuthor(t, "")
	brief := func() string {
		t.Helper()
		res, err := a.asRoot.GetBrief(context.Background(), connect.NewRequest(&v1.GetBriefRequest{}))
		if err != nil {
			t.Fatal(err)
		}
		return res.Msg.Text
	}
	// `mesh prs` says the same word as the brief, on the worker's row.
	prsWord := func() string {
		t.Helper()
		res, err := a.asRoot.ListPullRequests(context.Background(), connect.NewRequest(&v1.ListPullRequestsRequest{RunId: a.run.Id, Agent: a.worker.Id}))
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Msg.Agents) != 1 {
			t.Fatalf("rows: %v", res.Msg.Agents)
		}
		return res.Msg.Agents[0].Reviews
	}
	if strings.Contains(brief(), "reviews:") || prsWord() != "" {
		t.Errorf("a review word for a worker with no PR: %s / %q", brief(), prsWord())
	}
	a.pr.push(t, "the feature")
	a.commit(t)
	// Working, not done: an open PR with no round yet is no news.
	a.recordPR(t, 7, a.pr.url(), "open", "", a.worker.Branch)
	if b := brief(); strings.Contains(b, "reviews:") || prsWord() != "" {
		t.Errorf("a review word before the worker's done: %s / %q", b, prsWord())
	}
	// The round is asked before the done that makes the brief show its word: a done naming the PR with no
	// round asked at all is refused now, so the collecting round is what the done carries.
	a.set(t, "review.reviewers.small", []any{[]any{"claude"}})
	res, err := a.ask(t, &v1.AskRequest{Review: "7", Size: "small", Reviewers: "auto"})
	if err != nil {
		t.Fatal(err)
	}
	a.say(t, a.worker.Id, v1.MessageType_MESSAGE_TYPE_DONE, "PR "+a.pr.url()+" opened")
	if b := brief(); !strings.Contains(b, "reviews: running") || prsWord() != "running" {
		t.Errorf("a round collecting: %s / %q", b, prsWord())
	}
	a.say(t, res.Agents[0].Id, v1.MessageType_MESSAGE_TYPE_DONE, "findings")
	waitFor(t, "the round to finish", func() bool {
		k, _ := a.d.Store().Read(context.Background()).GetAsk(res.Ask.Id)
		return k.Status == v1.AskStatus_ASK_STATUS_FINISHED
	})
	if b := brief(); !strings.Contains(b, "reviews: needs you") || prsWord() != "needs you" {
		t.Errorf("an answer nobody judged: %s / %q", b, prsWord())
	}
	if err := a.verdictFull(t, a.asWorker, filepath.Base(a.pr.repo)+"-review-7-claude", 1, 0, 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	if b := brief(); !strings.Contains(b, "reviews: settled") || prsWord() != "settled" {
		t.Errorf("a judged round: %s / %q", b, prsWord())
	}
}

// A SETTLED line says how many commits the PR has past the head its last round reviewed: the worker pushes its
// fixes just before the `done`, which is what the lead has no other way to see.
func TestASettledLineCountsCommitsAfterTheLastReviewedHead(t *testing.T) {
	t.Parallel()
	var prJSON atomic.Value // the fake PR's gh answer: its file, gone when GitHub "can't be read"
	a := startAuthor(t, "", func(c *daemon.AgentConfig) {
		c.Usage = &daemon.UsageOps{DisableClaudeNetwork: true, RunGH: func(_ context.Context, _ string, _ ...string) ([]byte, error) {
			f, _ := prJSON.Load().(string)
			return os.ReadFile(f)
		}}
	})
	prJSON.Store(a.pr.json)
	a.answeredRound(t)
	reviewer := filepath.Base(a.pr.repo) + "-review-7-claude"
	if err := a.verdictFull(t, a.asWorker, reviewer, 1, 0, 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	const after = "commit(s) after the last reviewed head"
	if got := a.doneNaming7(t); !strings.Contains(got, "SETTLED") || strings.Contains(got, after) {
		t.Errorf("the head is the reviewed one: %s", got)
	}
	fixOne := a.pr.push(t, "fix one")
	fixTwo := a.pr.push(t, "fix two")
	got := a.doneNaming7(t)
	if !strings.Contains(got, "SETTLED") || !strings.Contains(got, "; 2 "+after) {
		t.Errorf("two fixes pushed after the round: %s", got)
	}
	// A read of GitHub records the PR's head in its row (what the next case falls back on).
	if _, err := a.asRoot.ListPullRequests(context.Background(), connect.NewRequest(&v1.ListPullRequestsRequest{RunId: a.run.Id, Agent: a.worker.Id, Refresh: true})); err != nil {
		t.Fatal(err)
	}
	if rows, _ := a.d.Store().Read(context.Background()).AgentPRs(a.worker.Id); len(rows) != 1 || rows[0].Head != fixTwo {
		t.Errorf("the row's head: %v, want %s", rows, fixTwo)
	}
	// GitHub can't be read: the head recorded in the PR's row is the one compared. A head that is not past the
	// reviewed one (a rewritten branch) is counted as unknown, never as none.
	if err := os.Remove(a.pr.json); err != nil {
		t.Fatal(err)
	}
	row := func(head string) {
		t.Helper()
		err := a.d.Store().Write(context.Background(), nil, "", func(tx *store.Tx) error {
			return tx.PutAgentPR(&v1.PullRequest{AgentId: a.worker.Id, Url: a.pr.url(), Number: 7, State: "open", Source: "report", HeadRef: a.worker.Branch, Head: head})
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	row(fixOne)
	if got := a.doneNaming7(t); !strings.Contains(got, "; 1 "+after) {
		t.Errorf("the row's head, one past the reviewed: %s", got)
	}
	row(strings.TrimSpace(gitOut(t, a.pr.repo, "rev-parse", "main")))
	if got := a.doneNaming7(t); !strings.Contains(got, "head is not the last reviewed head (commits after it, count unknown)") {
		t.Errorf("a head that is not past the reviewed one: %s", got)
	}
	// A rewritten branch: a head with a commit the reviewed one lacks, which is not past it, is not "1 commit after".
	rewritten := strings.TrimSpace(gitOut(t, a.pr.repo, "-c", "user.name=t", "-c", "user.email=t@t", "commit-tree", "main^{tree}", "-p", "main", "-m", "rewritten"))
	row(rewritten)
	if got := a.doneNaming7(t); !strings.Contains(got, "count unknown") || strings.Contains(got, "1 commit(s)") {
		t.Errorf("a head that diverges from the reviewed one: %s", got)
	}
	row("")
	if got := a.doneNaming7(t); strings.Contains(got, "after the last reviewed head") || !strings.Contains(got, "SETTLED") {
		t.Errorf("a row with no head says nothing: %s", got)
	}
}

// A PR whose GitHub state was never read (or is stale) is not settled: its checks are unknown.
func TestAnOutcomeIsNotSettledOnUnreadGitHubState(t *testing.T) {
	t.Parallel()
	a := startAuthor(t, "")
	a.answeredRound(t)
	reviewer := filepath.Base(a.pr.repo) + "-review-7-claude"
	if err := a.verdictFull(t, a.asWorker, reviewer, 1, 0, 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	a.recordPR(t, 7, a.pr.url(), "unknown", "", a.worker.Branch)
	if got := a.doneNaming7(t); !strings.Contains(got, "PR #7: NEEDS YOU: GitHub's state of the PR was not read") {
		t.Errorf("an unread PR: %s", got)
	}
}

// A relay step nobody answered is run again under the same number: only answered steps count, so a relay can't read
// as having run three steps because it was tried three times.
func TestARelayStepsCountOnlyAnsweredOnes(t *testing.T) {
	t.Parallel()
	a := startAuthor(t, "relay")
	a.pr.push(t, "the feature")
	a.commit(t)
	for i := 0; i < 2; i++ {
		res, err := a.ask(t, &v1.AskRequest{Repo: a.pr.repo, Review: "7", Relay: true, Risk: "security"})
		if err != nil {
			t.Fatalf("step try %d: %v", i, err)
		}
		a.say(t, res.Agents[0].Id, v1.MessageType_MESSAGE_TYPE_FAILED, "no")
		waitFor(t, "the step to finish", func() bool {
			k, _ := a.d.Store().Read(context.Background()).GetAsk(res.Ask.Id)
			return k.Status == v1.AskStatus_ASK_STATUS_FINISHED
		})
	}
	res, err := a.ask(t, &v1.AskRequest{Repo: a.pr.repo, Review: "7", Relay: true, Risk: "security"})
	if err != nil {
		t.Fatal(err)
	}
	a.say(t, res.Agents[0].Id, v1.MessageType_MESSAGE_TYPE_DONE, "findings")
	waitFor(t, "the step to finish", func() bool {
		k, _ := a.d.Store().Read(context.Background()).GetAsk(res.Ask.Id)
		return k.Status == v1.AskStatus_ASK_STATUS_FINISHED
	})
	if err := a.verdictFull(t, a.asWorker, res.Agents[0].Name, 2, 0, 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	if got := a.doneNaming7(t); strings.Contains(got, "SETTLED") || !strings.Contains(got, "its relay is unfinished (step 1 of 3") {
		t.Errorf("three tries, one answered step: %s", got)
	}
}

// A relay step whose findings were only "other" (found useful) still has something to fix.
func TestARelayStepWithOnlyUsefulOtherFindingsIsNotDone(t *testing.T) {
	t.Parallel()
	a := startAuthor(t, "relay")
	a.pr.push(t, "the feature")
	a.commit(t)
	res, err := a.ask(t, &v1.AskRequest{Repo: a.pr.repo, Review: "7", Relay: true, Risk: "security"})
	if err != nil {
		t.Fatal(err)
	}
	a.say(t, res.Agents[0].Id, v1.MessageType_MESSAGE_TYPE_DONE, "findings")
	waitFor(t, "the step to finish", func() bool {
		k, _ := a.d.Store().Read(context.Background()).GetAsk(res.Ask.Id)
		return k.Status == v1.AskStatus_ASK_STATUS_FINISHED
	})
	if err := a.verdictFull(t, a.asWorker, res.Agents[0].Name, 0, 2, 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	if got := a.doneNaming7(t); strings.Contains(got, "SETTLED") {
		t.Errorf("a relay with useful findings left: %s", got)
	}
}

// A PR that merged or closed is over: a worker's later `done` that does not name it carries no line for it (a
// round it asked on it once, and checks GitHub never ran, are no news); one that names it still does.
func TestADoneLeavesOutTheWorkersMergedPRsItDoesNotName(t *testing.T) {
	t.Parallel()
	a := startAuthor(t, "")
	a.answeredRound(t)
	reviewer := filepath.Base(a.pr.repo) + "-review-7-claude"
	if err := a.verdictFull(t, a.asWorker, reviewer, 1, 0, 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	for _, state := range []string{"merged", "closed"} {
		err := a.d.Store().Write(context.Background(), nil, "", func(tx *store.Tx) error {
			return tx.PutAgentPR(&v1.PullRequest{AgentId: a.worker.Id, Url: a.pr.url(), Number: 7, State: state, Checks: "failing", Source: "report", HeadRef: a.worker.Branch})
		})
		if err != nil {
			t.Fatal(err)
		}
		a.say(t, a.worker.Id, v1.MessageType_MESSAGE_TYPE_DONE, "the next task is done")
		if got := a.doneBody(t); strings.Contains(got, "[mesh reviews]") {
			t.Errorf("a %s PR the done does not name: %s", state, got)
		}
		if got := a.doneNaming7(t); !strings.Contains(got, "PR #7: NEEDS YOU: checks failing") {
			t.Errorf("a %s PR the done names: %s", state, got)
		}
	}
}

// A merged PR no row remembers (a clean read forgets what the worker's branch no longer lists) is left out too:
// GitHub says it is over.
func TestADoneLeavesOutAMergedPRNoRowRemembers(t *testing.T) {
	t.Parallel()
	var prJSON atomic.Value
	a := startAuthor(t, "", func(c *daemon.AgentConfig) {
		c.Usage = &daemon.UsageOps{DisableClaudeNetwork: true, RunGH: func(_ context.Context, _ string, _ ...string) ([]byte, error) {
			f, _ := prJSON.Load().(string)
			return os.ReadFile(f)
		}}
	})
	prJSON.Store(a.pr.json)
	a.answeredRound(t)
	if err := a.verdictFull(t, a.asWorker, filepath.Base(a.pr.repo)+"-review-7-claude", 1, 0, 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	if rows, _ := a.d.Store().Read(context.Background()).AgentPRs(a.worker.Id); len(rows) != 0 {
		t.Fatalf("a row is recorded: %v", rows)
	}
	setState := func(state string) {
		t.Helper()
		b, err := os.ReadFile(a.pr.json)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(a.pr.json, []byte(strings.Replace(string(b), `{`, `{"state":"`+state+`",`, 1)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	setState("OPEN")
	a.say(t, a.worker.Id, v1.MessageType_MESSAGE_TYPE_DONE, "the next task is done")
	if got := a.doneBody(t); !strings.Contains(got, "PR #7: SETTLED") {
		t.Errorf("an open PR its done does not name is still told: %s", got)
	}
	a.pr.push(t, "unused") // rewrites the file: no state
	setState("MERGED")
	a.say(t, a.worker.Id, v1.MessageType_MESSAGE_TYPE_DONE, "the next task is done")
	if got := a.doneBody(t); strings.Contains(got, "[mesh reviews]") {
		t.Errorf("a merged PR no row remembers: %s", got)
	}
}
