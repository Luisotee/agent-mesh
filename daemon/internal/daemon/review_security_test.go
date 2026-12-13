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
	"github.com/Luisotee/agent-mesh/daemon/internal/daemon"
)

// startSecAuthor is startAuthor with the worker marked security-sensitive (what the root's `--security` does) and
// the repo opted out of the security step (or not).
func startSecAuthor(t *testing.T, reviews string, marked, skipped bool, tweaks ...func(*daemon.AgentConfig)) *authorWorld {
	t.Helper()
	w := startReviews(t, tweaks...)
	risk := ""
	if reviews == "relay" {
		risk = "security" // a relay worker names the one risk it reviews for (checkReviewRisk)
	}
	worker := w.spawnUnder(t, w.asRoot, "fix", &v1.SpawnAgentRequest{About: "test worker", Repo: w.pr.repo, Reviews: reviews, Risk: risk, Security: marked})
	w.pr.headRef = worker.Branch
	a := &authorWorld{reviewWorld: w, worker: worker, asWorker: w.as(w.token(t, worker.Id))}
	if skipped {
		a.set(t, "review.security.skip", []any{w.pr.repo})
	}
	return a
}

// A security review is one fresh Claude reviewer on the security task: scanners, then /security-review.
func TestASecurityReviewIsOneStrongClaudeReviewerOnTheSecurityTask(t *testing.T) {
	t.Parallel()
	w := startReviews(t)
	w.pr.push(t, "the feature")
	// The root may ask one of any repo, opted out or not.
	res := w.ask(t, &v1.AskRequest{Repo: w.pr.repo, Review: "7", Security: true})
	if !res.Ask.Security || res.Ask.Collected || res.Ask.Round != 0 || res.Ask.RelayStep != 0 || res.Ask.Tier != "strong" ||
		len(res.Agents) != 1 || res.Agents[0].Kind != "claude" || res.Agents[0].Role != v1.AgentRole_AGENT_ROLE_REVIEWER {
		t.Fatalf("ask: %v agents %v", res.Ask, res.Agents)
	}
	task := w.task(t, res.Agents[0].Id)
	for _, want := range []string{"Review (read-only)", "security-sensitive", "gitleaks git", "--ignore-gitleaks-allow", "never let a config of the PR", "when the base has none pass a config of your own", "useDefault = true", "public vulnerability databases", "the diff of `go.mod` adds or raises", "osv-scanner", "`security-review`", "not a clean one"} {
		if !strings.Contains(task, want) {
			t.Errorf("the task lacks %q:\n%s", want, task)
		}
	}
	if strings.Contains(task, "/code-review") {
		t.Errorf("a security review runs /security-review, not /code-review:\n%s", task)
	}
	// An ordinary review is unchanged.
	plain := w.ask(t, &v1.AskRequest{Repo: w.pr.repo, Review: "7", Size: "small", Reviewers: "claude", Tier: "mid"})
	if ptask := w.task(t, plain.Agents[0].Id); strings.Contains(ptask, "security-sensitive") || plain.Ask.Security {
		t.Errorf("an ordinary round got the security task: %s", ptask)
	}
}

func TestASecurityReviewTakesNoneOfTheOtherAsksAndRefusesWhatItCannotCombineWith(t *testing.T) {
	t.Parallel()
	w := startReviews(t)
	w.pr.push(t, "the feature")
	for name, req := range map[string]*v1.AskRequest{
		"relay":     {Repo: w.pr.repo, Review: "7", Security: true, Relay: true, Risk: "security"},
		"reviewers": {Repo: w.pr.repo, Review: "7", Security: true, Reviewers: "all"},
		"kind":      {Repo: w.pr.repo, Review: "7", Security: true, Kind: "agy"},
		"model":     {Repo: w.pr.repo, Review: "7", Security: true, Model: "sonnet"},
		"size":      {Repo: w.pr.repo, Review: "7", Security: true, Size: "small"},
		"no review": {Repo: w.pr.repo, Security: true, Body: "a question"},
		"peers":     {Review: "7", Security: true, Peers: "orchestrators"},
	} {
		if _, err := w.asRoot.Ask(context.Background(), connect.NewRequest(req)); code(err) != connect.CodeInvalidArgument {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A repo in `review.security.skip` does not let its worker start the step; the root's is unconditional.
func TestAWorkerAsksASecurityReviewOnlyInARepoNotSkipped(t *testing.T) {
	t.Parallel()
	a := startSecAuthor(t, "", false, true)
	a.pr.push(t, "the feature")
	a.commit(t)
	if _, err := a.ask(t, &v1.AskRequest{Review: "7", Security: true}); code(err) != connect.CodePermissionDenied || !strings.Contains(err.Error(), "review.security.skip") {
		t.Fatalf("a repo that opted out: %v", err)
	}
	a.set(t, "review.security.skip", []any{})
	res, err := a.ask(t, &v1.AskRequest{Review: "7", Security: true})
	if err != nil {
		t.Fatalf("after taking it off the skip list: %v", err)
	}
	if !res.Ask.Security || res.Ask.CallerId != a.worker.Id {
		t.Errorf("ask %v", res.Ask)
	}
}

// It is no round: a worker whose ceiling is spent still asks it, and a round still follows. A worker asks at most
// two.
func TestASecurityReviewIsNoRoundAndAWorkerAsksAtMostTwo(t *testing.T) {
	t.Parallel()
	a := startSecAuthor(t, "", true, false)
	a.pr.push(t, "the feature")
	a.commit(t)
	a.set(t, "review.rounds.small", 1)
	a.set(t, "review.reviewers.small", []any{[]any{"claude"}})
	for i := 0; i < 2; i++ {
		if _, err := a.ask(t, &v1.AskRequest{Review: "7", Security: true}); err != nil {
			t.Fatalf("security review %d: %v", i+1, err)
		}
	}
	if _, err := a.ask(t, &v1.AskRequest{Review: "7", Security: true}); code(err) != connect.CodeFailedPrecondition || !strings.Contains(err.Error(), "at most 2 security reviews") {
		t.Errorf("a third: %v", err)
	}
	res, err := a.ask(t, &v1.AskRequest{Review: "7", Size: "small", Reviewers: "auto"})
	if err != nil || res.Ask.Round != 1 {
		t.Fatalf("a round after two security reviews: round %v, %v", res.GetAsk().GetRound(), err)
	}
}

// A relay worker may ask the security review though it may ask nothing else but a relay step, and the step comes
// after it, as step 1 of the relay (the security review is no step).
func TestARelayWorkerRunsItsSecurityReviewBeforeRelayStep1(t *testing.T) {
	t.Parallel()
	a := startSecAuthor(t, "relay", true, false)
	a.pr.push(t, "the feature")
	a.commit(t)
	relay := func() (*v1.AskResponse, error) {
		return a.ask(t, &v1.AskRequest{Repo: a.pr.repo, Review: "7", Relay: true, Risk: "security"})
	}
	if _, err := relay(); code(err) != connect.CodeFailedPrecondition || !strings.Contains(err.Error(), "run its security review first") {
		t.Fatalf("relay step 1 before the security review: %v", err)
	}
	if _, err := a.ask(t, &v1.AskRequest{Review: "7", Size: "small", Reviewers: "auto"}); code(err) != connect.CodeFailedPrecondition {
		t.Errorf("a plain round of a relay worker stays refused: %v", err)
	}
	sec, err := a.ask(t, &v1.AskRequest{Repo: a.pr.repo, Review: "7", Security: true})
	if err != nil {
		t.Fatalf("the security review of a relay worker: %v", err)
	}
	if sec.Ask.RelayStep != 0 {
		t.Errorf("the security review is relay step %d", sec.Ask.RelayStep)
	}
	// A review still running does not unlock step 1: its findings are to be fixed first.
	if _, err := relay(); code(err) != connect.CodeFailedPrecondition || !strings.Contains(err.Error(), "has not reported yet") {
		t.Fatalf("relay step 1 while the security review is running: %v", err)
	}
	a.say(t, sec.Agents[0].Id, v1.MessageType_MESSAGE_TYPE_DONE, "Security review: scanners ran; /security-review ran")
	s1, err := relay()
	if err != nil {
		t.Fatalf("relay step 1 after it: %v", err)
	}
	if s1.Ask.RelayStep != 1 || !strings.Contains(s1.Hint, "relay step 1 of 3") {
		t.Errorf("step 1: %v (hint %q)", s1.Ask, s1.Hint)
	}
}

// The outcome line: NEEDS YOU until a security-sensitive PR of a repo not in `review.security.skip` has its review and it is judged.
func TestASecuritySensitivePRIsNotSettledUntilItsSecurityReviewIsJudged(t *testing.T) {
	t.Parallel()
	a := startSecAuthor(t, "", true, false)
	a.answeredRound(t)
	round := filepath.Base(a.pr.repo) + "-review-7-claude"
	if err := a.verdictFull(t, a.asWorker, round, 1, 0, 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	got := a.doneNaming7(t)
	if !strings.Contains(got, "PR #7: NEEDS YOU") || !strings.Contains(got, "security-sensitive and has no security review") || strings.Contains(got, "SETTLED") {
		t.Fatalf("no security review: %s", got)
	}
	sec, err := a.ask(t, &v1.AskRequest{Repo: a.pr.repo, Review: "7", Security: true})
	if err != nil {
		t.Fatal(err)
	}
	name := sec.Agents[0].Name
	if got := a.doneNaming7(t); !strings.Contains(got, "the security review by "+name+" has no verdict recorded") || strings.Contains(got, "SETTLED") {
		t.Fatalf("an unjudged security review: %s", got)
	}
	if err := a.verdictFull(t, a.asWorker, name, 2, 1, 0, 1, 0); err != nil {
		t.Fatal(err)
	}
	got = a.doneNaming7(t)
	if !strings.Contains(got, "PR #7: SETTLED: 1 round(s) (claude); 1 finding(s): 1 agreed, 0 other, 0 disagreed (0 blocking declined)") ||
		!strings.Contains(got, "security by "+name+" at ") || !strings.Contains(got, " (3 finding(s): 2 agreed, 1 other, 0 disagreed)") {
		t.Errorf("after the verdict: %s", got)
	}
	// A blocking security finding the author declined needs the lead.
	if err := a.verdictFull(t, a.asWorker, name, 1, 0, 1, 1, 1); err != nil {
		t.Fatal(err)
	}
	if got := a.doneNaming7(t); !strings.Contains(got, "NEEDS YOU") || !strings.Contains(got, name+": 1 blocking finding(s) declined by the author") {
		t.Errorf("a declined blocking security finding: %s", got)
	}
}

// A PR that is not marked, or whose repo is in `review.security.skip`, is not held for a security review.
func TestAPRNotMarkedOrInTheSkipListIsNotHeldForASecurityReview(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ marked, skipped bool }{"not marked": {false, false}, "in the skip list": {true, true}} {
		t.Run(name, func(t *testing.T) {
			a := startSecAuthor(t, "", c.marked, c.skipped)
			a.answeredRound(t)
			round := filepath.Base(a.pr.repo) + "-review-7-claude"
			if err := a.verdictFull(t, a.asWorker, round, 1, 0, 0, 0, 0); err != nil {
				t.Fatal(err)
			}
			if got := a.doneNaming7(t); !strings.Contains(got, "PR #7: SETTLED") || strings.Contains(got, "security") {
				t.Errorf("%s", got)
			}
		})
	}
}

// `--security` at spawn marks a worker, and nothing else.
func TestSecurityMarksOnlyAWorker(t *testing.T) {
	t.Parallel()
	w := startReviews(t)
	if _, err := w.asRoot.SpawnAgent(context.Background(), connect.NewRequest(&v1.SpawnAgentRequest{Repo: w.pr.repo, Slug: "rev", Role: v1.AgentRole_AGENT_ROLE_REVIEWER, Security: true, Task: "Review (read-only) of x"})); code(err) != connect.CodeInvalidArgument {
		t.Errorf("a marked reviewer: %v", err)
	}
	a := w.spawnUnder(t, w.asRoot, "marked", &v1.SpawnAgentRequest{Repo: w.pr.repo, Security: true})
	if !a.Security {
		t.Errorf("the worker is not marked: %v", a)
	}
}

// A security review the root asked (the worker may not, or is past its two) counts for the worker's PR.
func TestASecurityReviewTheRootAskedCountsForTheWorkersPR(t *testing.T) {
	t.Parallel()
	a := startSecAuthor(t, "", true, false)
	a.answeredRound(t)
	round := filepath.Base(a.pr.repo) + "-review-7-claude"
	if err := a.verdictFull(t, a.asWorker, round, 1, 0, 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	sec := a.reviewWorld.ask(t, &v1.AskRequest{Repo: a.pr.repo, Review: "7", Security: true})
	name := sec.Agents[0].Name
	if got := a.doneNaming7(t); strings.Contains(got, "has no security review") || !strings.Contains(got, "the security review by "+name+" has no verdict recorded") {
		t.Fatalf("a root-asked review is not seen: %s", got)
	}
	// A `done` that names no PR finds the same review: the PR is the worker's by its round.
	a.say(t, a.worker.Id, v1.MessageType_MESSAGE_TYPE_DONE, "finished")
	if got := a.doneBody(t); strings.Contains(got, "has no security review") || !strings.Contains(got, "the security review by "+name+" has no verdict recorded") {
		t.Fatalf("a done without the link misses the root's review: %s", got)
	}
	// The worker records no verdict on a review it did not ask: the root judges it.
	if err := a.verdictFull(t, a.asRoot, name, 1, 0, 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	if got := a.doneNaming7(t); !strings.Contains(got, "PR #7: SETTLED") || !strings.Contains(got, "security by "+name) {
		t.Errorf("after the verdict: %s", got)
	}
}

// `--security` at approve marks a worker only too.
func TestApproveMarksOnlyAWorkerSecurity(t *testing.T) {
	t.Parallel()
	w := startReviews(t)
	rev := w.spawnUnder(t, w.asRoot, "rev", &v1.SpawnAgentRequest{Repo: w.pr.repo, Role: v1.AgentRole_AGENT_ROLE_REVIEWER, Task: "Review (read-only) of x"})
	if _, err := w.asRoot.ApproveAgent(context.Background(), connect.NewRequest(&v1.ApproveAgentRequest{Agent: rev.Id, Security: true})); code(err) != connect.CodeInvalidArgument {
		t.Errorf("approve --security on a reviewer: %v", err)
	}
}

// A security review is no ordinary round: with only that, the worker's `done` bounces for no round asked, not
// counted as settled by the security review.
func TestASecurityReviewAloneIsNotAnOrdinaryRound(t *testing.T) {
	t.Parallel()
	a := startSecAuthor(t, "", true, false)
	a.pr.push(t, "the feature")
	a.commit(t)
	if _, err := a.ask(t, &v1.AskRequest{Repo: a.pr.repo, Review: "7", Security: true}); err != nil {
		t.Fatal(err)
	}
	if err := a.tryDone(t, "PR "+a.pr.url()+" done"); code(err) != connect.CodeFailedPrecondition ||
		!strings.Contains(err.Error(), "#7") || !strings.Contains(err.Error(), "no review round was asked") {
		t.Fatalf("a security review counted as a round: %v", err)
	}
}

// A security review read the PR as it was: the commits pushed since are counted on the SETTLED line, as for a round.
func TestASettledLineCountsCommitsAfterTheSecurityReview(t *testing.T) {
	t.Parallel()
	var prJSON atomic.Value // the fake PR's gh answer: its file
	a := startSecAuthor(t, "", true, false, func(c *daemon.AgentConfig) {
		c.Usage = &daemon.UsageOps{DisableClaudeNetwork: true, RunGH: func(_ context.Context, _ string, _ ...string) ([]byte, error) {
			return os.ReadFile(prJSON.Load().(string))
		}}
	})
	prJSON.Store(a.pr.json)
	a.answeredRound(t)
	round := filepath.Base(a.pr.repo) + "-review-7-claude"
	if err := a.verdictFull(t, a.asWorker, round, 1, 0, 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	sec, err := a.ask(t, &v1.AskRequest{Repo: a.pr.repo, Review: "7", Security: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.verdictFull(t, a.asWorker, sec.Agents[0].Name, 1, 0, 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	const after = "commit(s) after the security review"
	if got := a.doneNaming7(t); !strings.Contains(got, "SETTLED") || strings.Contains(got, after) {
		t.Fatalf("the head is the one the security review read: %s", got)
	}
	a.pr.push(t, "the fix for a finding")
	if got := a.doneNaming7(t); !strings.Contains(got, "SETTLED") || !strings.Contains(got, "; 1 "+after) {
		t.Errorf("a commit after the security review: %s", got)
	}
}

// A worker's security review runs on the strong tier; the root may pick another.
func TestAWorkersSecurityReviewRefusesAWeakerTier(t *testing.T) {
	t.Parallel()
	a := startSecAuthor(t, "", true, false)
	a.pr.push(t, "the feature")
	a.commit(t)
	if _, err := a.ask(t, &v1.AskRequest{Repo: a.pr.repo, Review: "7", Security: true, Tier: "mid"}); code(err) != connect.CodeInvalidArgument {
		t.Errorf("a worker's security review on mid: %v", err)
	}
	if _, err := a.ask(t, &v1.AskRequest{Repo: a.pr.repo, Review: "7", Security: true, Tier: "strong"}); err != nil {
		t.Errorf("a worker's security review on strong: %v", err)
	}
	a.reviewWorld.ask(t, &v1.AskRequest{Repo: a.pr.repo, Review: "7", Security: true, Tier: "mid"}) // the root: fatal if refused
}
