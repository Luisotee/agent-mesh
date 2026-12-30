package daemon

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/reviewclass"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// A worker runs and settles its own PR's review round (docs/apps.md: a worker may start read-only agents). The
// round itself is the root's machinery unchanged (ask.go, collect.go); this file holds what is a worker's alone:
// who runs a PR's rounds (`review.by`, `mesh spawn --reviews`), the refusals that keep a worker to its own PR and
// to the round ceiling, its verdicts, and the footer that shows its parent what the rounds found.

const (
	reviewByWorker = "worker"
	reviewByRoot   = "root"
	// reviewByNone is a worker whose PR needs no review round at all: it asks none (the daemon refuses one) and its
	// `done` is not bounced for it, nor does the parent get an outcome line (`mesh spawn|approve --reviews none`).
	reviewByNone = "none"
	// reviewByRelay is a risky PR's: the worker runs its reviews itself, as a relay (`mesh ask --relay`), and no other round.
	reviewByRelay = "relay"

	judgeAuthor = "author" // a verdict the PR's author (the worker that asked the round) gave
	judgeRoot   = "root"
	judgeUser   = "user" // a device's
)

// checkReviewBy validates a `reviews` request field.
func checkReviewBy(s string) error {
	if s == "" || s == reviewByWorker || s == reviewByRoot || s == reviewByRelay || s == reviewByNone {
		return nil
	}
	return invalid("reviews %q: worker (it runs its PR's review rounds itself), relay (it runs them as a relay, for a risky PR), root (its parent does) or none (no round)", s)
}

// reviewRiskTypes are the risks a relay may review for, named in ORCHESTRATE.md ("Risky"): the one reason
// a PR gets a relay instead of a round. A relay is chosen by naming the risk (`--risk`), so choosing one
// without saying why is refused where the relay is chosen (spawn, approve, a schedule, a direct relay ask).
var reviewRiskTypes = []string{"money", "data-loss", "exposure", "deploy", "security"}

const reviewRiskList = "money, data-loss, exposure, deploy or security"

// checkReviewRiskValue validates a `risk` request field's value, when given.
func checkReviewRiskValue(s string) error {
	if s = strings.TrimSpace(s); s == "" || slices.Contains(reviewRiskTypes, s) {
		return nil
	}
	return invalid("risk %q: one of %s", s, reviewRiskList)
}

// checkReviewRisk validates a `reviews`/`risk` pair where a relay is chosen (spawn, a schedule): relay
// needs the one risk named.
func checkReviewRisk(reviews, risk string) error {
	if err := checkReviewRiskValue(risk); err != nil {
		return err
	}
	if reviews == reviewByRelay && strings.TrimSpace(risk) == "" {
		return invalid("--reviews relay needs --risk <type>: name the one risk this relay reviews for (%s)", reviewRiskList)
	}
	return nil
}

// checkRelayRisk validates a direct relay ask (`mesh ask --relay`) once the PR's class is known: the caller
// names the risk, unless the PR's class in force is risky with a recorded risk (SetPullRequestClass), or the
// caller is a worker whose own PR's reviews are a relay, whose relay steps pass on that stored choice.
func (d *Daemon) checkRelayRisk(r store.Reader, actor *v1.Actor, risk string, class reviewclass.Result) error {
	if strings.TrimSpace(risk) != "" || class.Risk != "" {
		return nil
	}
	if self := d.selfWorker(r, actor); self != nil && d.reviewByOf(r, self) == reviewByRelay {
		return nil
	}
	return invalid("--relay needs --risk <type>: name the one risk this relay reviews for (%s), or record the PR's class as risky with it (`mesh pr-class`)", reviewRiskList)
}

// reviewByOf is who runs a worker's PR's rounds: the worker's own choice, else the `review.by` setting.
func (d *Daemon) reviewByOf(r store.Reader, a *v1.Agent) string {
	if a.ReviewBy != "" {
		return a.ReviewBy
	}
	if s, err := d.settingString(r, "review.by"); err == nil && s != "" {
		return s
	}
	return reviewByWorker
}

// selfWorker is the calling agent when it is a worker, else nil.
func (d *Daemon) selfWorker(r store.Reader, actor *v1.Actor) *v1.Agent {
	if actor.Class != v1.ActorClass_ACTOR_CLASS_WORKER {
		return nil
	}
	a, err := r.GetAgent(actor.Id)
	if err != nil || a.Role != v1.AgentRole_AGENT_ROLE_WORKER {
		return nil
	}
	return a
}

// canonicalRepo resolves a linked worktree to its main checkout; any other path is returned as it is.
func canonicalRepo(ctx context.Context, dir string) string {
	if main := repoOfWorktree(ctx, dir); main != "" {
		return main
	}
	return dir
}

// reviewTop is the repo a review is of: a worker naming its own worktree, or nothing, means the
// repo that worktree was made from, so the reviewers are named after it and their worktrees come from it.
// A super-project worker naming the group's scratch repo (or nothing) gets the member repo the PR URL names.
func (d *Daemon) reviewTop(ctx context.Context, actor *v1.Actor, repo, review string) (string, error) {
	r := d.store.Read(ctx)
	self := d.selfWorker(r, actor)
	if strings.TrimSpace(repo) == "" {
		if self != nil && self.Repo != "" {
			if d.isGroupFolder(self.Repo) {
				return d.groupReviewTop(ctx, r, self.Repo, review)
			}
			return canonicalRepo(ctx, self.Repo), nil
		}
		return "", invalid("name the repo (--repo) the pull request is in")
	}
	top, err := d.repoTopR(ctx, r, repo)
	if err != nil {
		return "", err
	}
	if self != nil && self.Repo != "" {
		group := d.isGroupFolder(self.Repo)
		if self.Worktree != "" && sameDir(top, self.Worktree) {
			if group {
				return d.groupReviewTop(ctx, r, self.Repo, review)
			}
			return canonicalRepo(ctx, self.Repo), nil
		}
		// A linked worktree of a repo is the repo itself for a review: canonicalize it to its main checkout so
		// a group worker naming a member worktree (or any worker naming another worktree of its own repo) is
		// checked and fetched in that repo, not in the worktree path.
		top = canonicalRepo(ctx, top)
		if group && sameDir(top, self.Repo) {
			return d.groupReviewTop(ctx, r, self.Repo, review)
		}
	}
	return top, nil
}

// groupMemberForURL returns the member of the super project groupRepo whose GitHub remote matches the URL's
// owner/repo, else "".
func (d *Daemon) groupMemberForURL(ctx context.Context, r store.Reader, groupRepo, url string) string {
	want := githubRepoOf(url)
	if want == "" {
		return ""
	}
	members, err := d.groupMembers(r, filepath.Base(groupRepo))
	if err != nil {
		return ""
	}
	for _, m := range members {
		for _, slug := range githubRepos(ctx, m) {
			if strings.EqualFold(slug, want) {
				return m
			}
		}
	}
	return ""
}

// groupReviewTop resolves a super-project worker's review in one of the group's member repos when it named the
// group's scratch repo or nothing: the PR URL's owner/repo must be a remote of one member. Otherwise it asks for
// the member repo by path instead of fetching from a scratch repo that has no origin.
func (d *Daemon) groupReviewTop(ctx context.Context, r store.Reader, groupRepo, review string) (string, error) {
	if m := d.groupMemberForURL(ctx, r, groupRepo, review); m != "" {
		return m, nil
	}
	return "", invalid("name the member repo (--repo <member path>) of super project %q: its folder holds several repos and the PR URL named none of them", filepath.Base(groupRepo))
}

// workerAskRepos maps PR key to the repo recorded on the worker's review asks of it, when that repo is a
// project's (not the super project's scratch folder).
func (d *Daemon) workerAskRepos(r store.Reader, self *v1.Agent) map[string]string {
	out := map[string]string{}
	if asks, err := r.RunAsks(self.RunId); err == nil {
		for _, a := range asks {
			if a.Kind != v1.AskKind_ASK_KIND_REVIEW || a.CallerId != self.Id || a.Pr == "" || a.Repo == "" || d.isGroupFolder(a.Repo) {
				continue
			}
			out[prKey(a.Pr)] = a.Repo
		}
	}
	return out
}

// reviewRepoOf is the repo a PR of the worker's review is in: the repo on its review ask of the PR (a
// super-project worker's ask names the member, not the group's scratch folder), else for a super-project worker
// the member whose GitHub remote matches the PR URL, else self.Repo.
func (d *Daemon) reviewRepoOf(ctx context.Context, r store.Reader, self *v1.Agent, askRepos map[string]string, url string) string {
	if repo := askRepos[prKey(url)]; repo != "" {
		return repo
	}
	if self == nil {
		return ""
	}
	if d.isGroupFolder(self.Repo) {
		if m := d.groupMemberForURL(ctx, r, self.Repo, url); m != "" {
			return m
		}
	}
	return self.Repo
}

// workerPRRepos maps by PR key every PR a worker's review outcome lines can speak of to the repo it is in
// (reviewRepoOf): the URLs in the done body, the worker's review asks' PRs and its recorded PRs.
func (d *Daemon) workerPRRepos(ctx context.Context, r store.Reader, self *v1.Agent, body string) map[string]string {
	askRepos := d.workerAskRepos(r, self)
	out := map[string]string{}
	add := func(u string) {
		if u == "" {
			return
		}
		k := prKey(u)
		if _, ok := out[k]; ok {
			return
		}
		out[k] = d.reviewRepoOf(ctx, r, self, askRepos, u)
	}
	for _, u := range prURLs(body) {
		add(u)
	}
	if asks, err := r.RunAsks(self.RunId); err == nil {
		for _, a := range asks {
			if a.Kind == v1.AskKind_ASK_KIND_REVIEW && a.Pr != "" && (a.CallerId == self.Id || a.Security || a.RelayStep > 0) {
				add(a.Pr)
			}
		}
	}
	if prs, err := r.AgentPRs(self.Id); err == nil {
		for _, p := range prs {
			add(p.Url)
		}
	}
	return out
}

// workerRepoGuard refuses a worker a review in a repo that is not its own, before anything is fetched from it:
// slugs are unique per repo, so two repos' workers can share a branch name, and the branch check alone would let
// one review the other's PR. top is the repo the review is of. Anyone else passes.
func (d *Daemon) workerRepoGuard(ctx context.Context, r store.Reader, actor *v1.Actor, top, review string) error {
	self := d.selfWorker(r, actor)
	if self == nil {
		return nil
	}
	if self.Repo != "" && !sameDir(top, self.Repo) {
		// A top is the worker's own repo, or a member of its super project, only when its git common dir is
		// that repo's: any git repo nested in a worktree or elsewhere is another repo the worker controls.
		// Resolve self.Repo too: a worker spawned from its lead's worktree has that worktree recorded as Repo.
		main := canonicalRepo(ctx, top)
		selfMain := canonicalRepo(ctx, self.Repo)
		mine := sameDir(top, self.Repo) || sameDir(main, selfMain)
		if !mine && d.isGroupFolder(self.Repo) {
			if members, err := d.groupMembers(r, filepath.Base(self.Repo)); err == nil {
				mine = slices.ContainsFunc(members, func(m string) bool {
					return sameDir(top, m) || sameDir(main, canonicalRepo(ctx, m))
				})
			}
		}
		if !mine {
			return denied("a worker reviews only its own PR, in its own repo (%s); %s is another: the root reviews the rest", self.Repo, top)
		}
	}
	// A PR given by its URL names its repo, which `gh` reads whatever folder it runs in: it must be one of the
	// repo's remotes (a fork's origin, with the PR on its upstream).
	if want := githubRepoOf(review); want != "" {
		out, err := git(ctx, top, "config", "--get-regexp", `^remote\..*\.url$`)
		if err != nil {
			return nil
		}
		var have []string
		for _, line := range strings.Split(out, "\n") {
			if f := strings.Fields(line); len(f) == 2 {
				if g := githubRepoOf(f[1]); g != "" {
					have = append(have, g)
				}
			}
		}
		if len(have) > 0 && !slices.Contains(have, want) {
			return denied("a worker reviews only its own PR, in its own repo (%s); %s is of %s: the root reviews the rest", strings.Join(have, ", "), review, want)
		}
	}
	return nil
}

var githubRepoRE = regexp.MustCompile(`(?i)github\.com[/:]([^/\s]+)/([^/\s]+?)(?:\.git)?(?:/|$|\?|#)`)

// githubRepoOf is the lowercase owner/repo of a GitHub URL or remote (https, ssh or scp form), else "".
func githubRepoOf(u string) string {
	m := githubRepoRE.FindStringSubmatch(u)
	if m == nil {
		return ""
	}
	return strings.ToLower(m[1] + "/" + m[2])
}

// workerGuard refuses what a worker may not do with a review of this PR: one that is not its own (its head is not
// the worker's branch, nor the branch checked out in its own worktree: a worker may open its PR from another
// branch than the one it was registered on), one whose rounds its parent runs (`review.by`, `--reviews root`), and,
// for a worker on `--reviews relay` (a risky PR), any ask but a relay step. Anyone else passes.
func (d *Daemon) workerGuard(ctx context.Context, r store.Reader, actor *v1.Actor, top string, pr *prInfo, relay bool) error {
	self := d.selfWorker(r, actor)
	if self == nil {
		return nil
	}
	if d.reviewByOf(r, self) == reviewByRoot {
		return connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf(
			"your parent runs the reviews of your PR (review.by or --reviews root): "+
				"don't ask a round or a security review; report `done` (say in it if the PR is security-sensitive) and your parent starts them"))
	}
	if d.reviewByOf(r, self) == reviewByNone {
		return connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf(
			"your parent started you with --reviews none: this PR needs no review round; report `done` as it is"))
	}
	if d.reviewByOf(r, self) == reviewByRelay && !relay {
		return connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf(
			"your PR's reviews are a relay (it is risky): no round and no single reviewer, only `mesh ask --repo <repo> --review <PR> --relay` (one step, then fix, then the next)"))
	}
	if pr.HeadRef == "" {
		return denied("a worker reviews only its own PR (head branch %s); PR #%d is of %q: the root reviews the rest (a PR from another branch of your run, `mesh/%s/…`, is yours when no other agent owns it and it is not the branch of the user's own checkout)", self.Branch, pr.Number, pr.HeadRef, self.RunId)
	}
	if !d.branchIsItsOwn(ctx, r, self, top, pr) {
		if pr.HeadRef == self.Branch {
			return denied("a worker reviews only its own PR (head branch %s); PR #%d is owned by another worker of %s: the root reviews the rest", self.Branch, pr.Number, top)
		}
		return denied("a worker reviews only its own PR (head branch %s); PR #%d is of %q: the root reviews the rest (a PR from another branch of your run, `mesh/%s/…`, is yours when no other agent owns it and it is not the branch of the user's own checkout)", self.Branch, pr.Number, pr.HeadRef, self.RunId)
	}
	return nil
}

// branchIsItsOwn reports whether the PR's head is the worker's own branch: its registered branch in its own
// repo, its registered branch outside it only when no other agent owns it (an exact name match is not enough
// outside its own repo: a super-project worker shares a run's slugs with each member's own workers), or
// another branch it owns (movedBranchIsItsOwn).
func (d *Daemon) branchIsItsOwn(ctx context.Context, r store.Reader, self *v1.Agent, top string, pr *prInfo) bool {
	if pr.HeadRef == "" {
		return false
	}
	if pr.HeadRef != self.Branch {
		return d.movedBranchIsItsOwn(ctx, r, self, top, pr)
	}
	return sameDir(canonicalRepo(ctx, top), canonicalRepo(ctx, self.Repo)) || !d.branchOwnedByOthers(ctx, r, self, top, pr)
}

// movedBranchIsItsOwn reports whether the PR is the worker's own though its head is not the branch it was
// registered on: the head is the branch checked out in the worker's own worktree, with commits of its own past its
// base, or the next branch of its own series (`mesh/<run>/<slug>` and `mesh/<run>/<slug>-N`, as a worker that
// stacks PRs names them: registered on `-2`, it opens `-3`), or another branch of its own run (`mesh/<run>/…`) that
// is not the user's checkout's (`runBranchIsItsOwn`); and nothing
// says it is anyone else's: it is not the repo's default branch, no other agent of the repo is registered on it or
// has it checked out, and no other worker owns or asked a round on the PR. `git switch` onto another worker's
// branch (or `main`) does not make that PR the worker's own.
func (d *Daemon) movedBranchIsItsOwn(ctx context.Context, r store.Reader, self *v1.Agent, top string, pr *prInfo) bool {
	head := pr.HeadRef
	if head == "" || head == "main" || head == "master" || head == strings.TrimPrefix(defaultBaseRO(ctx, top), "origin/") {
		return false
	}
	if !(worktreeBranch(ctx, self) == head && hasBranchWork(ctx, self)) && !inSeriesOf(self.Branch, head) &&
		!d.runBranchIsItsOwn(ctx, r, self, top, pr) {
		return false
	}
	return !d.branchOwnedByOthers(ctx, r, self, top, pr)
}

// branchOwnedByOthers reports whether another agent of the worker's repo or of the PR's repo is registered
// on the PR's head branch or has it checked out, holds the PR in its record, or asked a round on it. An agent
// that no longer runs owns nothing once its work passed to a successor (a successor reviews the PR it took
// over); a stopped agent whose work nobody took over still owns, and only the root reviews its PR. Errors
// count as owned (fail closed).
func (d *Daemon) branchOwnedByOthers(ctx context.Context, r store.Reader, self *v1.Agent, top string, pr *prInfo) bool {
	agents, err := r.ListAgents("")
	if err != nil {
		return true
	}
	for _, o := range agents {
		if o.Id == self.Id || o.Repo == "" || !(sameDir(o.Repo, self.Repo) || sameDir(o.Repo, top)) {
			continue
		}
		if stopped(o) && d.workHandedOver(r, o) {
			continue // its branch and its PR passed to its successor
		}
		if o.Branch == pr.HeadRef || worktreeBranch(ctx, o) == pr.HeadRef {
			return true
		}
		if o.Role != v1.AgentRole_AGENT_ROLE_WORKER {
			continue
		}
		if prs, err := r.AgentPRs(o.Id); err != nil {
			return true
		} else {
			for _, p := range prs {
				if prKey(p.Url) == prKey(pr.URL) {
					return true
				}
			}
		}
	}
	asks, err := r.PRAsks(pr.URL)
	if err != nil {
		return true
	}
	for _, a := range asks {
		if a.CallerId == self.Id {
			continue
		}
		if c, err := r.GetAgent(a.CallerId); err == nil && c.Role == v1.AgentRole_AGENT_ROLE_WORKER &&
			(!stopped(c) || !d.workHandedOver(r, c)) {
			return true // another worker asked a round on it: it is theirs, and it runs or stopped without handing over
		}
	}
	return false
}

// workHandedOver reports whether a stopped agent's work passed to a successor: the executor link a handover gives
// the agent it retires (ExecutorId), or the heir mark every handover sets — a planning agent's successor gets no
// ExecutorId link (worker_stuck.go's planning branch), only the mark. Unlike handedOver (a move's refusal), a
// successor since deleted still counts as a handover the work passed.
func (d *Daemon) workHandedOver(r store.Reader, a *v1.Agent) bool {
	if a.ExecutorId != "" {
		return true
	}
	next, _ := d.browseHeirOf(r, a.Id)
	return next != ""
}

// runBranchIsItsOwn reports whether a PR on another branch of the worker's own run is the worker's: a worker may
// open a second PR from a branch of its run (`mesh/<run>/<other>`: a worktree it made itself, a separate change, a
// fix for a reviewer) and ask rounds on it. Any branch of its run counts that is not the user's: the branch checked
// out in the repo's main checkout is the user's, and a worker's own worktree on a branch with no commit of its own is
// nobody's. The callers' checks that no other agent owns the PR (registered on the branch, has it checked out, holds
// the PR in its record or asked a round on it) still apply.
func (d *Daemon) runBranchIsItsOwn(ctx context.Context, r store.Reader, self *v1.Agent, top string, pr *prInfo) bool {
	if !strings.HasPrefix(pr.HeadRef, "mesh/"+self.RunId+"/") {
		return false
	}
	if prs, err := r.AgentPRs(self.Id); err == nil {
		for _, p := range prs {
			if prKey(p.Url) == prKey(pr.URL) {
				return true
			}
		}
	}
	if worktreeBranch(ctx, self) == pr.HeadRef && !hasBranchWork(ctx, self) {
		return false // its own worktree on a branch with no commit of its own: nobody's PR
	}
	user, ok := userCheckoutBranch(ctx, top)
	return ok && user != pr.HeadRef
}

// userCheckoutBranch is the branch checked out in the repo's main checkout (the first entry of `git worktree list`):
// the user's own, never a worker's. ok is false when git can't say.
func userCheckoutBranch(ctx context.Context, repo string) (branch string, ok bool) {
	out, err := gitRO(ctx, repo, "worktree", "list", "--porcelain")
	if err != nil {
		return "", false
	}
	first, _, _ := strings.Cut(out, "\n\n")
	for _, line := range strings.Split(first, "\n") {
		if b, found := strings.CutPrefix(strings.TrimSpace(line), "branch refs/heads/"); found {
			branch = b
		}
	}
	return branch, true
}

// ownRunBranch is a recorded PR's head branch being another branch of the worker's run that is not the user's
// (`runBranchIsItsOwn`, for a PR the worker has recorded: facts.userBranch was read before the write, keyed by
// the PR's repo).
func ownRunBranch(self *v1.Agent, head string, facts gitFacts, repo string) bool {
	return strings.HasPrefix(head, "mesh/"+self.RunId+"/") && facts.userKnown[repo] && facts.userBranch[repo] != head
}

// seriesRE is a branch name `mesh/<run>/<slug>` whose slug may end in `-N`.
var seriesRE = regexp.MustCompile(`^(mesh/[^/]+/.+?)(?:-[0-9]+)?$`)

// inSeriesOf reports whether head is registered's own series: the same `mesh/<run>/` and the same slug, with or
// without a `-N` suffix on either (`ui-overhaul`, `ui-overhaul-2`, `ui-overhaul-3`).
func inSeriesOf(registered, head string) bool {
	a, b := seriesRE.FindStringSubmatch(registered), seriesRE.FindStringSubmatch(head)
	return a != nil && b != nil && a[1] == b[1]
}

// worktreeBranch is the branch checked out in a worker's own worktree (read-only), or "" when it has none, the
// worktree is gone or HEAD is detached: then only the registered branch counts.
func worktreeBranch(_ context.Context, a *v1.Agent) string {
	return headBranch(a.Worktree) // the HEAD file: one reader for this, the agents list, check and the stack (branch.go)
}

// modelSequenceMax is how many single reviewers (one model after another) a worker may ask of one head of its PR:
// they are one round together (`workerRoundsUsed`), and a third is where a PR that needs more asks its parent.
const modelSequenceMax = 3

// workerRoundsUsed is how many reviews of the PR count against a worker's ceiling: the answered rounds (any
// caller's, any run: rounds are the PR's) and the single reviewers the worker asked, which have no round to
// count. The single reviewers the worker asked of one head are a sequence of models over the same code and count as
// one round together (a second model is not a second round: `workerCeiling` lets one join). The ask named except is
// left out (the one being described).
func workerRoundsUsed(r store.Reader, callerID, pr, except string) (int, error) {
	all, err := r.PRAsks(pr)
	if err != nil {
		return 0, err
	}
	n := 0
	sequences := map[string]bool{} // the heads a single reviewer of the worker's is counted at
	for _, a := range all {
		if a.Kind != v1.AskKind_ASK_KIND_REVIEW || a.Id == except || a.Security || a.RelayStep > 0 { // a security review and a relay step are no round
			continue
		}
		switch {
		case a.Collected:
			if a.Status == v1.AskStatus_ASK_STATUS_FINISHED && roundReviewed(r, a) {
				n++
			}
		case a.CallerId == callerID && !gaveNoReview(r, a):
			if !sequences[a.Head] {
				sequences[a.Head] = true
				n++
			}
		}
	}
	return n, nil
}

// singleSequenceAt is how many single reviewers the worker has asked of this head that count (one that gave no review
// and will not does not): the models of a sequence so far.
func singleSequenceAt(r store.Reader, callerID, pr, head string) (int, error) {
	all, err := r.PRAsks(pr)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, a := range all {
		if a.Kind == v1.AskKind_ASK_KIND_REVIEW && !a.Collected && !a.Security && a.RelayStep == 0 && a.CallerId == callerID &&
			a.Head == head && !gaveNoReview(r, a) {
			n++
		}
	}
	return n, nil
}

// gaveNoReview reports whether the single reviewer of a non-collected ask has given none and will not: it is stopped
// at a usage limit, or its process ended (exited, retired) without a `done`. It uses up none of the worker's rounds
// (the worker asks again, or the root moves it with `switch`); a reviewer still working, or idle, counts.
func gaveNoReview(r store.Reader, a *v1.Ask) bool {
	for _, m := range a.Members {
		if m.Status == v1.AskMemberStatus_ASK_MEMBER_STATUS_ANSWERED || strings.Contains(m.Line, replacedMark) {
			continue // a member another took the place of did not leave the ask without a review
		}
		ag, err := r.GetAgent(m.AgentId)
		if err != nil {
			continue
		}
		switch {
		case ag.State == v1.AgentState_AGENT_STATE_LIMITED:
			return true
		case stopped(ag):
			if rep, err := lastReport(r, ag); err == nil && (rep == nil || rep.Type != v1.MessageType_MESSAGE_TYPE_DONE) {
				return true
			}
		}
	}
	return false
}

// openRound is a collected review round of the PR still waiting for its reviewers, other than the ask `except`
// (this request's own, when a retry finds the round it left half started).
func openRound(r store.Reader, pr, except string) (*v1.Ask, error) {
	all, err := r.PRAsks(pr)
	if err != nil {
		return nil, err
	}
	for _, a := range all {
		if a.Kind == v1.AskKind_ASK_KIND_REVIEW && a.Collected && a.Status != v1.AskStatus_ASK_STATUS_FINISHED && a.Id != except {
			return a, nil
		}
	}
	return nil, nil
}

// workerCeiling refuses a worker's round past `review.rounds.<size>`: the daemon's cap, not the author's; the
// root may still run one. A round is also refused while another of the PR is open, or two asked together would
// both pass the count of the finished ones. A relay step skips the count (relay). A single reviewer (single) of a head
// that already has one of the worker's joins that sequence of models, one round, up to `modelSequenceMax`.
func (d *Daemon) workerCeiling(r store.Reader, actor *v1.Actor, meta *v1.RequestMeta, pr *prInfo, repo, size string, relay, single bool) error {
	if d.selfWorker(r, actor) == nil {
		return nil
	}
	except := ""
	if meta.GetMutationId() != "" {
		except = askIDFor(actor, meta)
	}
	if open, err := openRound(r, pr.URL, except); err != nil {
		return err
	} else if open != nil {
		if open.Status == v1.AskStatus_ASK_STATUS_QUEUED {
			return alreadyQueued(open)
		}
		return connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf(
			"a review round of PR #%d is still open (ask %s by %s, until %s at the latest): wait for its answers",
			pr.Number, open.Id, open.CallerName, open.Deadline.AsTime().UTC().Format("15:04:05Z")))
	}
	if relay {
		return nil // a relay step is no round: the mode's `risky_steps` bounds the relay (relayStep counts by RelayStep)
	}
	max := d.reviewCeiling(r, actor.RunId, repo, size)
	used, err := workerRoundsUsed(r, actor.Id, pr.URL, "")
	if err != nil {
		return err
	}
	if single && used >= max {
		// The reviewers of this head so far are one counted round: another model joins it, up to the sequence's end.
		seq, err := singleSequenceAt(r, actor.Id, pr.URL, pr.Head)
		if err != nil {
			return err
		}
		if seq > 0 && seq < modelSequenceMax {
			return nil
		}
		if seq >= modelSequenceMax {
			return connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf(
				"PR #%d has had %d single reviewers of this head, a sequence's most: judge what they said, fix what you agree with and "+
					"report `done`; your parent decides on more", pr.Number, seq))
		}
	}
	if used >= max {
		// The mode's fix-check: one extra round that reads only the fix commits, after a round that
		// found blocking issues and a head that moved fixing them. Not a fresh round of the whole PR:
		// reviewRoundOf sets `since` to that round's head, so the material is the fixes only.
		if used == max && d.modeFixCheck(r, actor.RunId, repo) && d.lastRoundHadBlocking(r, actor.Id, pr) {
			return nil
		}
		return connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf(
			"PR #%d has had %d of at most %d review rounds for a %s PR (the mode's `review_rounds`, at least `review.rounds.%s`): fix what you agree with from them and "+
				"report `done`; your parent decides on more", pr.Number, used, max, size, sizeKey(size)))
	}
	return nil
}

// lastRoundHadBlocking reports whether the worker's last answered round of the PR reported a blocking
// finding and the head has since moved (the fixes): the fix-check's two conditions.
func (d *Daemon) lastRoundHadBlocking(r store.Reader, callerID string, pr *prInfo) bool {
	rounds, err := roundsOf(r, pr.URL)
	if err != nil || len(rounds) == 0 {
		return false
	}
	last := rounds[len(rounds)-1]
	return last.CallerId == callerID && last.Head != pr.Head && roundHadBlocking(last)
}

// reviewTier is the tier a review without one runs its reviewers on: `review.tier.<size>`.
func (d *Daemon) reviewTier(r store.Reader, size string) (string, error) {
	return d.settingString(r, "review.tier."+sizeKey(size))
}

// callerIsWorker tells whether a round was asked by a worker (the PR's author), whose hint reads differently.
func callerIsWorker(r store.Reader, a *v1.Ask) bool {
	c, err := r.GetAgent(a.CallerId)
	return err == nil && c.Role == v1.AgentRole_AGENT_ROLE_WORKER
}

// judgeOf is the label of who gave a verdict.
func judgeOf(actor *v1.Actor) string {
	switch actor.Class {
	case v1.ActorClass_ACTOR_CLASS_WORKER:
		return judgeAuthor
	case v1.ActorClass_ACTOR_CLASS_ROOT:
		return judgeRoot
	}
	return judgeUser
}

// openOwnAsk tells whether the agent has an ask it waits on: a collected one (a round, or the peers) still waiting
// for its members, or a single reviewer it asked that has not reported yet. It waits on purpose, so its parent is
// not owed a report yet (accountability).
func (d *Daemon) openOwnAsk(r store.Reader, a *v1.Agent, now time.Time) bool {
	asks, err := r.OpenAsks()
	if err != nil {
		return false
	}
	if queued, err := r.QueuedAsks(); err == nil {
		for _, k := range queued {
			if k.CallerId == a.Id {
				return true
			}
		}
	}
	for _, k := range asks {
		if k.Collected && k.CallerId == a.Id && (k.Deadline == nil || now.Before(k.Deadline.AsTime())) {
			return true
		}
	}
	all, err := r.RunAsks(a.RunId)
	if err != nil {
		return false
	}
	// A single reviewer is waited on for as long as a round's members are (`ask.timeout`): one that hung without
	// reporting must not keep its asker from being nudged for good.
	limit := time.Duration(0)
	if v, err := d.Setting(r, "ask.timeout"); err == nil {
		limit = time.Duration(v.(float64) * float64(time.Second))
	}
	for _, k := range all {
		if k.Collected || k.CallerId != a.Id || k.Kind != v1.AskKind_ASK_KIND_REVIEW || !now.Before(k.CreatedAt.AsTime().Add(limit)) {
			continue
		}
		for _, m := range k.Members {
			rev, err := r.GetAgent(m.AgentId)
			if err != nil || stopped(rev) {
				continue
			}
			if rep, err := lastReport(r, rev); err == nil && rep == nil {
				return true
			}
		}
	}
	return false
}

// hasBranchWork tells whether the worker's branch has commits past where it started. It runs git, so it is asked
// before a write, not in one; where it can't tell (no worktree) the answer is yes.
func hasBranchWork(ctx context.Context, a *v1.Agent) bool {
	if a.Worktree == "" || a.BaseCommit == "" {
		return true
	}
	n, err := git(ctx, a.Worktree, "rev-list", "--count", a.BaseCommit+"..HEAD")
	return err != nil || n != "0"
}

// reviewFooter is what a worker's `done` to its parent carries about its PRs' reviews: one outcome line per PR, from
// the store alone. SETTLED, or NEEDS YOU with what is open (the parent then reads only what the line names), never the
// findings and never the declines. An unknown is not a pass: a PR with no round, a round still collecting, a
// reviewer that did not answer, an answer with no verdict, a blocking finding the author declined, a relay not done,
// failing or pending checks, or a PR the worker opened and asked nothing on, all make it NEEDS YOU. A worker whose
// parent runs its reviews gets none.
//
// The second result bounces the `done` back to the worker: a PR of its own that no round was asked for at all makes
// the send fail with the command to ask it (`review.by` worker, the default), and nothing reaches the parent. The
// third is what the worker itself is told when it asked no round of a PR that another caller asked one of: the round
// is still its to ask, but it is not bounced over a round that exists. Empty when every PR has a round.
func (d *Daemon) reviewFooter(r store.Reader, self *v1.Agent, body string, facts gitFacts) (footer, bounce, nudge string) {
	outs := d.reviewOutcomes(r, self, body, facts)
	if len(outs) == 0 {
		return "", "", ""
	}
	var lines, missed, bounced []string
	for _, o := range outs {
		lines = append(lines, o.line)
		if !strings.Contains(o.line, noRoundWord) {
			continue
		}
		// the worker's own round, whoever else asked one: the round is its to ask
		n := strings.SplitN(strings.TrimPrefix(o.line, "[mesh reviews] PR "), ":", 2)[0]
		if o.othersAsked {
			missed = append(missed, n)
		} else {
			bounced = append(bounced, n)
		}
	}
	relay := d.reviewByOf(r, self) == reviewByRelay
	how := func(n string) string {
		n = strings.TrimPrefix(n, "#") // `--review #123` would be a shell comment: the command must be run verbatim
		if relay {
			return "`mesh ask --repo . --review " + n + " --relay` (`ORCHESTRATE.md`, \"A relay for a risky PR\")"
		}
		return "`mesh ask --review " + n + " --size <small|large> --tier <mid|strong> --reviewers auto` (`PROTOCOL.md`, \"Your PR's review round\"; your parent does not run it for you)"
	}
	if len(bounced) > 0 {
		var cmds []string
		for _, n := range bounced {
			cmds = append(cmds, how(n))
		}
		bounce = "your `done` names PR " + strings.Join(bounced, ", ") + " and no review round was asked for it, so it was not sent to your parent: " +
			strings.Join(cmds, ", then ") + "; judge the findings, fix what holds, record `mesh verdict` per reviewer, then send `done` again"
	}
	if len(missed) > 0 {
		var cmds []string
		for _, n := range missed {
			cmds = append(cmds, how(n))
		}
		nudge = "[mesh reviews] Your `done` named PR " + strings.Join(missed, ", ") + " and you asked no review round on it, so your parent was told NEEDS YOU: ask it now: " +
			strings.Join(cmds, ", then ") + "; judge the findings, fix what holds, record `mesh verdict` per reviewer, then send a fresh `done`."
	}
	return "\n\n" + strings.Join(lines, "\n"), bounce, nudge
}

// noRoundWord is what a PR's outcome line says when its worker asked no round on it.
const noRoundWord = "asked no review round"

// gitFacts is what a `done`'s outcome lines need that only git or GitHub can say, read before the store write (a
// write runs no git): whether the worker's branch has commits, and by PR key how many commits the PR's head has past
// the head its newest review round covered (-1: the head differs and the count can't be told). secNoUsable is the
// same kind of pre-read: whether `review.security.chain` has no usable reviewer, whose pick warms usage readings
// (store writes), so only the pre-write caller computes it; a read path (reviewWord) leaves it false, which names
// the same NEEDS YOU either way.
type gitFacts struct {
	hasWork     bool
	repoByKey   map[string]string // by PR key, the repo top the PR is in (reviewRepoOf); "" means self.Repo
	userBranch  map[string]string // by repo top, the branch checked out in its main checkout (userCheckoutBranch)
	userKnown   map[string]bool   // by repo top, git could say
	after       map[string]int
	over        map[string]bool               // by PR key, the PRs of its rounds that are merged or closed
	secNoUsable map[string]bool               // by PR key: no usable security reviewer on this host for the PR's repo, computed outside the write
	classByKey  map[string]reviewclass.Result // each PR an outcome line speaks of: its classification by PR key (a Failed result when the diff could not be read)
}

// secAfterKey is the key of a PR's commits after its security review in the map commitsAfterReview returns.
func secAfterKey(k string) string { return "security " + k }

// commitsAfterReview reads, for each PR of the worker's that it asked a round on, the commits the PR's head has past
// the head that round reviewed, and which of those PRs are over (merged or closed). The head is the one GitHub says now (the recorded row's is the last read's: a fix pushed
// just before the `done` is what this is for), the row's when GitHub can't be read.
func (d *Daemon) commitsAfterReview(ctx context.Context, self *v1.Agent) (after map[string]int, over map[string]bool) {
	r := d.store.Read(ctx)
	asks, err := r.RunAsks(self.RunId)
	if err != nil {
		return nil, nil
	}
	reviewed := map[string]*v1.Ask{} // the worker's newest round on each PR, and under secAfterKey the newest security review of it, whoever asked
	for _, a := range asks {
		if a.Kind != v1.AskKind_ASK_KIND_REVIEW || a.Pr == "" || a.Head == "" {
			continue
		}
		k := prKey(a.Pr)
		switch {
		case a.Security:
			k = secAfterKey(k) // a security review is no round: it counts its own commits after
		case a.CallerId != self.Id:
			continue
		}
		if reviewed[k] == nil || a.CreatedAt.AsTime().After(reviewed[k].CreatedAt.AsTime()) {
			reviewed[k] = a
		}
	}
	if len(reviewed) == 0 {
		return nil, nil
	}
	recorded := map[string]*v1.PullRequest{}
	if prs, err := r.AgentPRs(self.Id); err == nil {
		for _, p := range prs {
			recorded[prKey(p.Url)] = p
		}
	}
	gctx, cancel := context.WithTimeout(ctx, briefGitHubWait)
	defer cancel()
	askRepos := d.workerAskRepos(r, self)
	after, over = map[string]int{}, map[string]bool{}
	for k, a := range reviewed {
		repo := d.reviewRepoOf(ctx, r, self, askRepos, a.Pr)
		who := self
		if repo != "" && !sameDir(repo, self.Repo) {
			cp := proto.Clone(self).(*v1.Agent) // a super-project worker's PR is in its member repo, not the group's scratch folder
			cp.Repo, cp.Worktree = repo, ""
			who = cp
		}
		p := recorded[prKey(a.Pr)] // none for a PR no reader recorded, or one a clean read forgot
		state, head := "", ""
		if p != nil {
			state, head = p.State, p.Head
		}
		if state != "merged" && state != "closed" { // GitHub's word, fresher than the row's
			if v, err := d.viewPR(gctx, who, a.Pr); err == nil {
				state = strings.ToLower(v.State)
				if v.HeadRefOid != "" {
					head = v.HeadRefOid
				}
			}
		}
		if state == "merged" || state == "closed" {
			if !a.Security {
				over[k] = true
			}
			continue
		}
		if head == "" || head == a.Head {
			continue
		}
		// Only a head past the reviewed one is counted: `A..X` also counts a rewritten branch's commits (a rebase).
		n := -1
		if _, err := git(ctx, ghDir(who), "merge-base", "--is-ancestor", a.Head, head); err == nil {
			if c, err := git(ctx, ghDir(who), "rev-list", "--count", a.Head+".."+head); err == nil {
				if v, err := strconv.Atoi(c); err == nil && v > 0 {
					n = v
				}
			}
		}
		after[k] = n
	}
	return after, over
}

// outcome is one PR's review outcome: its line, its state (settled, running: only a round still collecting, or needs
// you), and whether a round of it was asked by someone other than the worker (its own asked nothing).
type outcome struct {
	line, state string
	othersAsked bool
	noClass     bool // no classification was read for this PR (a read path that did not classify)
}

// reviewOutcomes is the outcome of each PR a worker's `done` (body) concerns, in order; none for a worker whose
// parent runs its reviews.
func (d *Daemon) reviewOutcomes(r store.Reader, self *v1.Agent, body string, facts gitFacts) []outcome {
	hasWork := facts.hasWork
	if self.Role != v1.AgentRole_AGENT_ROLE_WORKER || d.reviewByOf(r, self) == reviewByRoot || d.reviewByOf(r, self) == reviewByNone {
		return nil
	}
	var urls []string
	seen := map[string]bool{}
	for _, u := range prURLs(body) {
		if k := prKey(u); !seen[k] {
			seen[k] = true
			urls = append(urls, u)
		}
	}
	asks, err := r.RunAsks(self.RunId)
	if err != nil {
		return nil
	}
	byPR := map[string][]*v1.Ask{} // the review asks of the worker, by PR
	var prOrder []string
	prURL := map[string]string{}
	for _, a := range asks {
		if a.Kind != v1.AskKind_ASK_KIND_REVIEW || a.CallerId != self.Id || a.Pr == "" {
			continue
		}
		k := prKey(a.Pr)
		if byPR[k] == nil {
			prOrder = append(prOrder, k)
			prURL[k] = a.Pr
		}
		byPR[k] = append(byPR[k], a)
	}
	// A relay step of a PR counts whoever asked it: the root asks steps 2 and 3 (`mesh ask --relay`) after the worker's
	// own, and a status that saw only the worker's would say "unfinished (step 1 of 3)" over a finished relay. Only a
	// PR the worker asked a round on: one it asked nothing on keeps its "asked no review round" line.
	for _, a := range asks {
		if a.Kind != v1.AskKind_ASK_KIND_REVIEW || a.Security || a.RelayStep == 0 || a.CallerId == self.Id || a.Pr == "" {
			continue
		}
		if k := prKey(a.Pr); byPR[k] != nil {
			byPR[k] = append(byPR[k], a)
		}
	}
	// A security review of a PR counts whoever asked it: the root asks it when the worker may not. They join each
	// PR's line below, so the brief (no `done` to name the PR) and a `done` without the link see them too.
	secOf := map[string][]*v1.Ask{}
	for _, a := range asks {
		if a.Kind == v1.AskKind_ASK_KIND_REVIEW && a.Security && a.CallerId != self.Id && a.Pr != "" {
			secOf[prKey(a.Pr)] = append(secOf[prKey(a.Pr)], a)
		}
	}
	sort.Strings(prOrder)
	recorded := map[string]*v1.PullRequest{}
	if prs, err := r.AgentPRs(self.Id); err == nil {
		for _, p := range prs {
			recorded[prKey(p.Url)] = p
		}
	}
	repoOf := func(k string) string {
		if repo := facts.repoByKey[k]; repo != "" {
			return repo
		}
		return self.Repo
	}
	// The PRs the done names that are the worker's own. A recorded PR whose head branch GitHub gave is decided by it
	// (the worker's branch or one of its series; a PR the worker asked a round on is listed below whatever its head); one the branch lookup found is the worker's; a link a
	// `done` once named, recorded with no head branch, proves nothing; and when none is its own and the branch has
	// commits (a new PR, a reused worker's older ones), the first link not already known to be another branch's.
	own := map[string]bool{}
	decided := map[string]bool{}
	for _, u := range urls {
		k := prKey(u)
		p := recorded[k]
		switch {
		case p == nil:
		case p.HeadRef != "":
			decided[k] = true
			own[k] = p.HeadRef == self.Branch || inSeriesOf(self.Branch, p.HeadRef) || ownRunBranch(self, p.HeadRef, facts, repoOf(k))
		case p.Source == "branch":
			own[k] = true // found by `gh pr list --head <its branch>`
		}
	}
	// hasWork: the worker's branch has commits. A worker with none (research, a question) that names a PR names
	// somebody else's, and "asked no review round" would be wrong of it.
	if !slices.ContainsFunc(urls, func(u string) bool { return own[prKey(u)] }) && hasWork {
		for _, u := range urls {
			if !decided[prKey(u)] {
				own[prKey(u)] = true
				break
			}
		}
	}
	var outs []outcome
	done := map[string]bool{}
	line := func(k, u string) {
		if done[k] {
			return
		}
		done[k] = true
		cl, hasCl := facts.classByKey[k]
		l, st, others := d.reviewOutcome(r, self, repoOf(k), prNumberOf(u), u, append(append([]*v1.Ask{}, byPR[k]...), secOf[k]...), recorded[k], facts.after[k], facts.after[secAfterKey(k)], facts.secNoUsable[k], cl, hasCl)
		outs = append(outs, outcome{line: l, state: st, othersAsked: others, noClass: !hasCl})
	}
	for _, u := range urls {
		if own[prKey(u)] {
			line(prKey(u), u)
		}
	}
	for _, k := range prOrder { // a PR it asked rounds on that its done doesn't name
		if p := recorded[k]; !seen[k] && (facts.over[k] || p != nil && (p.State == "merged" || p.State == "closed")) {
			continue // over and done: its checks are no news
		}
		line(k, prURL[k])
	}
	// A PR of its own the worker opened that is still open with no round of its own: not named in the done, but not
	// settled either.
	var open []string
	for k := range recorded {
		open = append(open, k)
	}
	sort.Strings(open)
	for _, k := range open {
		p := recorded[k]
		if p.State == "open" && len(byPR[k]) == 0 && (p.Source == "branch" || p.HeadRef == self.Branch || p.HeadRef != "" && (inSeriesOf(self.Branch, p.HeadRef) || ownRunBranch(self, p.HeadRef, facts, repoOf(k)))) {
			line(k, p.Url)
		}
	}
	return outs
}

// reviewWord is the one word the brief shows of a finished worker's PR reviews: "needs you" when any PR's outcome is
// NEEDS YOU for a reason of its own, "running" when only a round is still collecting, else "settled"; "" for a worker
// with no PR or round to speak of. The caller asks only after the worker's `done`: before it, an open PR with no
// round yet is no news.
func (d *Daemon) reviewWord(ctx context.Context, r store.Reader, a *v1.Agent) string {
	wctx, cancel := context.WithTimeout(ctx, briefGitHubWait)
	defer cancel()
	facts := gitFacts{repoByKey: d.workerPRRepos(wctx, r, a, "")}
	outs := d.reviewOutcomes(r, a, "", facts)
	if len(outs) == 0 {
		return ""
	}
	// Never "settled" without a class: an outcome computed with no classification read (or one
	// settled on a round alone) could be a security-classed PR whose requirement went unchecked,
	// so class the PRs first (the same bounded pass a `done` runs, usually served from the class
	// cached on the PR row at its head, with no GitHub read per worker) and judge again.
	needClass := false
	for _, o := range outs {
		if o.noClass {
			needClass = true
			break
		}
	}
	if needClass {
		facts.classByKey = d.classifyWorkerPRs(wctx, r, a, "", true)
		outs = d.reviewOutcomes(r, a, "", facts)
	}
	word := "settled"
	for _, o := range outs {
		switch {
		case o.state == "needs you":
			return "needs you"
		case o.state == "settled" && o.noClass:
			word = "needs you" // settled on a PR no class was read for (merged/closed only): not "settled" unqualified
		case o.state == "running" && word == "settled":
			word = "running"
		}
	}
	return word
}

// reviewOutcome is the line for one PR of a worker: SETTLED with what the reviews came to, or NEEDS YOU with what is
// open. rounds are the asks the worker made of it (none: the rounds others asked are named), p its recorded row.
func (d *Daemon) reviewOutcome(r store.Reader, self *v1.Agent, repo, number, url string, rounds []*v1.Ask, p *v1.PullRequest, after, secAfter int, secNoUsable bool, class reviewclass.Result, hasClass bool) (line, state string, othersAsked bool) {
	head := "[mesh reviews] PR #" + number + ": "
	checks := "checks none"
	if p != nil && p.Checks != "" {
		checks = "checks " + p.Checks
	}
	if !hasClass && (p == nil || p.State == "open" || p.State == "unknown" || p.State == "") {
		// No classification was read for an open PR (a read path that did not classify, or the
		// `done` pass ran out of budget before it): fail closed exactly like an unreadable diff.
		// A missing class must never settle a PR whose security requirement was never checked.
		class = reviewclass.Result{Failed: true, Why: "could not classify: no classification was read for this PR"}
		hasClass = true
	}
	if hasClass {
		checks += "; class " + class.String()
	}
	// A PR whose author has a lead is settled only once the lead (or the user) decided its class: until then
	// the class in force is the worker's proposal, and the line asks the lead for the decision.
	undecided := ""
	switch {
	case hasClass && class.Unproposed:
		undecided = "no class proposed or decided: decide it with " + fmt.Sprintf(prClassCmd, url)
	case hasClass && class.Undecided:
		undecided = "class proposed, not decided: confirm or change it with " + fmt.Sprintf(prClassCmd, url)
	}
	rounds, sec := securitySplit(rounds)
	sort.SliceStable(sec, func(i, j int) bool { return sec[i].CreatedAt.AsTime().Before(sec[j].CreatedAt.AsTime()) })
	required := d.securityRequired(r, self, repo, sec, class, hasClass)
	// A reviewer may escalate: `escalate: security` adds the security pass (required, unless the repo
	// opted out in `review.security.skip`), `escalate: risky` adds the relay below. Nothing downgrades.
	escSec, escRisky := escalationsOf(append(append([]*v1.Ask{}, rounds...), sec...))
	if escSec && d.securityEnabled(r, repo) {
		required = true
	}
	// secNoUsable is computed by the caller outside any store write (the pick warms usage readings, which write):
	// the `done` path pre-reads it into gitFacts; computing it here deadlocked on the write lock the `done` holds.
	secWhy, secSettled := securityOutcome(repo, url, sec, required, secNoUsable)
	if escSec && len(sec) == 0 && d.securityEnabled(r, repo) {
		secWhy = append(secWhy, "a reviewer escalated it to security (`escalate: security`)")
	}
	secNote := ""
	if len(secWhy) > 0 {
		secNote = "; " + strings.Join(secWhy, "; ")
	}
	if len(rounds) == 0 {
		if hasClass && class.Failed {
			// Fail closed: an unreadable diff never settles unreviewed. No noRoundWord, so the
			// `done` is not bounced back with a command to ask a round — the parent sees NEEDS YOU.
			return head + "NEEDS YOU: could not classify PR #" + number + " (" + class.String() + "): ask the worker to retry its `done` once git/GitHub can read the diff" + secNote, "needs you", false
		}
		if hasClass && class.Class == reviewclass.Trivial && len(secWhy) == 0 {
			// A trivial PR is self-reviewed only: an outside round is refused, so "no round" here
			// is settled, not missing (without this case the worker loops: bounced to ask a round
			// it is forbidden to ask). A security review that is required but missing still holds
			// it, through secWhy/secNote below; an undecided class holds it for the lead.
			settled := "trivial: self-reviewed"
			if secSettled != "" {
				settled += "; " + secSettled
			}
			if undecided != "" {
				return head + "NEEDS YOU: " + settled + "; " + undecided + " (" + checks + ")", "needs you", false
			}
			return head + "SETTLED: " + settled + " (" + checks + ")", "settled", false
		}
		others, err := prAsksByKey(r, url)
		// A round none of whose members actually reviewed (a web courier that never submitted, or one whose
		// prompt had to leave the code out) is not a full review and uses up no round: say so, and do not
		// bounce the worker with a command to ask a round it already asked.
		if err == nil {
			for _, a := range others {
				if a.Kind != v1.AskKind_ASK_KIND_REVIEW || a.Security || a.Status != v1.AskStatus_ASK_STATUS_FINISHED || roundReviewed(r, a) {
					continue
				}
				why := "its round brought no review back"
				for _, m := range a.Members {
					if m.Type == "cut" {
						why = "its courier could not see all the code it reviewed (the prompt was cut, or the repository was kept from the app)"
					}
				}
				return head + "NEEDS YOU: " + why + ", so it does not count as a review: ask again, or take what it wrote (" + checks + ")", "needs you", false
			}
		}
		var by []string
		if err == nil {
			for _, a := range others {
				if a.Kind == v1.AskKind_ASK_KIND_REVIEW && !a.Security && !slices.Contains(by, a.CallerName) {
					by = append(by, a.CallerName)
				}
			}
		}
		if len(by) == 0 {
			return head + "NEEDS YOU: " + self.Name + " " + noRoundWord + ": ask it why (the round is its own to ask, and it was told so); start one yourself only if it cannot." + secNote, "needs you", false
		}
		return head + "NEEDS YOU: " + self.Name + " " + noRoundWord + " itself; rounds of it were asked by " + strings.Join(by, ", ") + " (`mesh asks`)." + secNote, "needs you", true
	}
	sort.SliceStable(rounds, func(i, j int) bool { return rounds[i].CreatedAt.AsTime().Before(rounds[j].CreatedAt.AsTime()) })
	last := rounds[len(rounds)-1]
	var why []string
	collecting := false
	queued := 0 // like a round still collecting, a queued one waits on the daemon, not on the user
	var findings, agreed, other, disagreed, declinedBlocking int32
	steps := 0
	if hasClass && class.Failed {
		why = append(why, "could not classify ("+class.String()+"): the diff could not be read, so no class is settled")
	}
	why = append(why, secWhy...)
	if undecided != "" {
		why = append(why, undecided)
	}
	for _, a := range append(append([]*v1.Ask{}, rounds...), sec...) {
		if a.Status == v1.AskStatus_ASK_STATUS_QUEUED {
			if until, ok := d.peakWait(a.Id); ok {
				why = append(why, "a round is queued, looked at again at "+holdWhen(until, d.nowTime())+" (a peak window or a patient wait)")
			} else {
				why = append(why, "a round is queued, waiting for room")
			}
			queued++
		}
		if a.Status == v1.AskStatus_ASK_STATUS_OPEN && !collecting {
			why = append(why, "a round is still collecting its answers")
			collecting = true
		}
		// A step that nobody answered is run again under the same number: only answered steps count.
		if a.RelayStep > 0 && answered(a) > 0 && int(a.RelayStep) > steps {
			steps = int(a.RelayStep)
		}
		for _, v := range a.Verdicts {
			if !a.Security { // a security review's findings are counted in its own fragment
				findings += v.Agree + v.Other + v.Disagree
				agreed += v.Agree
				other += v.Other
				disagreed += v.Disagree
			}
			// The author's own count stands until the root judges the reviewer's findings (its verdict replaces it).
			if v.Judge == judgeAuthor && v.DeclinedBlocking > 0 {
				declinedBlocking += v.DeclinedBlocking
				why = append(why, fmt.Sprintf("%s: %d blocking finding(s) declined by the author", v.Reviewer, v.DeclinedBlocking))
			}
		}
	}
	verdictOf := func(a *v1.Ask, name string) *v1.Verdict {
		for _, v := range a.Verdicts {
			if v.Reviewer == name {
				return v
			}
		}
		return nil
	}
	asked := 0
	var kinds []string
	for _, m := range last.Members {
		if m.Status == v1.AskMemberStatus_ASK_MEMBER_STATUS_NOT_ASKED {
			continue
		}
		asked++
		kinds = append(kinds, m.Kind)
		v := verdictOf(last, m.Name)
		switch {
		case last.Status == v1.AskStatus_ASK_STATUS_OPEN: // still collecting: said above, once
		case last.Collected && m.Status != v1.AskMemberStatus_ASK_MEMBER_STATUS_ANSWERED:
			why = append(why, m.Name+" did not answer"+bracket(m.Line))
		case v == nil && last.CallerId != self.Id:
			// A relay step the root asked: the author cannot record a verdict on it (RecordVerdict), only the root can, so
			// its missing verdict is no news of the worker's.
		case v == nil: // answered (or asked alone, its done went to the asker) and not judged
			why = append(why, m.Name+" answered and has no verdict recorded")
		}
	}
	if asked == 0 && last.Status != v1.AskStatus_ASK_STATUS_QUEUED {
		why = append(why, "no reviewer could be asked")
	}
	// A risky class an agent recorded (with its risk) owes the relay, as a reviewer's escalation does; the diff's
	// own risky hint does not.
	riskyClass := hasClass && class.Risk != "" && class.Has(reviewclass.Risky)
	if d.reviewByOf(r, self) == reviewByRelay || steps > 0 || escRisky || riskyClass {
		switch {
		case steps == 0 && riskyClass && d.reviewByOf(r, self) != reviewByRelay:
			why = append(why, fmt.Sprintf("its class is risky (%s): run the relay `mesh ask --repo %s --review %s --relay`", class.Risk, self.Repo, url))
		case steps == 0 && escRisky && d.reviewByOf(r, self) != reviewByRelay:
			why = append(why, fmt.Sprintf("a reviewer escalated it to risky (`escalate: risky`): run the relay `mesh ask --repo %s --review %s --relay`", repo, url))
		case steps == 0:
			why = append(why, "its relay has not started")
		case steps < d.modeRiskySteps(r, self.RunId, repo) && relayHasFindings(last):
			why = append(why, fmt.Sprintf("its relay is unfinished (step %d of %d, with findings to fix)", steps, d.modeRiskySteps(r, self.RunId, repo)))
		}
	}
	if p != nil && (p.Checks == "failing" || p.Checks == "pending") {
		why = append(why, "checks "+p.Checks)
	}
	if p != nil && (p.State == "unknown" || p.Stale) {
		why = append(why, "GitHub's state of the PR was not read (checks unknown)")
	}
	if len(why) > 0 {
		out := head + "NEEDS YOU: " + strings.Join(why, "; ") + "."
		if last.AnswersPath != "" {
			out += " Answers: " + filepath.Clean(last.AnswersPath)
		}
		waiting := queued
		if collecting {
			waiting++
		}
		if waiting > 0 && len(why) == waiting {
			return out, "running", true
		}
		return out, "needs you", true
	}
	what := fmt.Sprintf("%d round(s)", len(rounds))
	if steps > 0 {
		what = fmt.Sprintf("relay, %d step(s)", steps)
	}
	late := "" // a note on SETTLED only: a NEEDS YOU line sends the lead to the findings, which name the head
	switch {
	case after > 0:
		late = fmt.Sprintf("; %d commit(s) after the last reviewed head", after)
	case after < 0:
		late = "; the PR's head is not the last reviewed head (commits after it, count unknown)"
	}
	if secSettled != "" {
		checks += "; " + secSettled
		switch { // the review read the PR as it was then: the commits since are no news only because nobody read them
		case secAfter > 0:
			checks += fmt.Sprintf("; %d commit(s) after the security review", secAfter)
		case secAfter < 0:
			checks += "; the PR's head is not the one the security review read (commits after it, count unknown)"
		}
	}
	urgentNote := ""
	web := slices.ContainsFunc(rounds, func(a *v1.Ask) bool {
		return slices.ContainsFunc(a.Members, func(m *v1.AskMember) bool { return d.webappRecipes()[m.Kind] != nil })
	})
	if skipped := d.urgentReviewSkipped(r, self.RunId, repo, last.Size, steps > 0, relayHasFindings(last), roundHadBlocking(last), web); len(skipped) > 0 {
		urgentNote = "; urgent skipped: " + strings.Join(skipped, ", ")
	}
	return head + fmt.Sprintf("SETTLED: %s (%s); %d finding(s): %d agreed, %d other, %d disagreed (%d blocking declined); %s%s%s",
		what, strings.Join(kinds, ", "), findings, agreed, other, disagreed, declinedBlocking, checks, late, urgentNote), "settled", true
}

// relayHasFindings tells whether the relay's latest step left findings the author used (agreed with, or found
// otherwise useful: a step whose verdicts take nothing leaves nothing to fix: "stop at any step that leaves
// nothing worth fixing").
func relayHasFindings(last *v1.Ask) bool {
	for _, v := range last.Verdicts {
		if v.Agree+v.Other > 0 {
			return true
		}
	}
	return false
}

// bracket is " (s)" for a note, "" for none.
func bracket(s string) string {
	if s == "" {
		return ""
	}
	return " (" + s + ")"
}

func prNumberOf(url string) string {
	return url[strings.LastIndex(url, "/")+1:]
}

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}
