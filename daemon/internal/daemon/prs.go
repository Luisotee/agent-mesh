package daemon

// Pull requests per agent (bin/mesh's pr_states, report_prs, waiting_rows and work_evidence; design §13). A change
// worker owns the PRs of its branch (`gh pr list --head`) and the ones its `done` names. Their last state is kept in
// SQLite (`agent_prs`), read again from GitHub at most every prTTL (prRetryTTL after a failed read) and only when a
// reader asks (`mesh prs`, the brief, an alert's evidence) or the feedback watch looks (prfeedback.go, every
// `prs.watch_every`, only at workers with an open PR). A change of state or checks is an event of the run's log,
// never a message.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/Luisotee/agent-mesh/daemon/internal/adapter"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/remote"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

const (
	prTTL       = 120 * time.Second // how long a read of GitHub is reused
	prRetryTTL  = 60 * time.Second  // before a failed read is tried again
	prFetchers  = 8                 // GitHub reads at once
	prJSON      = "number,url,state,isDraft,baseRefName,headRefOid,headRefName,headRepository,headRepositoryOwner,statusCheckRollup"
	prListLimit = "20"
)

// briefGitHubWait is how long a brief waits for GitHub before it shows the last state (a var: tests shorten it).
var briefGitHubWait = 8 * time.Second

// prURLs returns the pull request links in s, in the order they appear: only github.com/<owner>/<repo>/pull/<n>
// counts, and not one that sits inside a larger URL (a host, a path or a query string around it).
func prURLs(s string) []string {
	const prefix = "https://github.com/"
	const after = " \t\r\n\"'<>()[]`," // a collapsed markdown cell or a sentence ends a link here
	var out []string
	for {
		i := strings.Index(s, prefix)
		if i < 0 {
			return out
		}
		if i > 0 && urlInner(s[i-1]) {
			s = s[i+len(prefix):]
			continue
		}
		s = s[i:]
		end := strings.IndexAny(s, after)
		if end < 0 {
			end = len(s)
		}
		if u, ok := prURL(s[:end]); ok {
			out = append(out, u)
			s = s[len(u):]
			continue
		}
		s = s[end:]
	}
}

// urlInner reports whether c can sit inside a URL, so a github link right after it is part of a larger URL.
func urlInner(c byte) bool {
	switch {
	case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		return true
	}
	return strings.ContainsRune("-._~/?=&%@#!$*+", rune(c))
}

// prURL reports whether s is a GitHub pull request URL, returning it up to the PR number.
func prURL(s string) (string, bool) {
	const prefix = "https://github.com/"
	rest, ok := strings.CutPrefix(s, prefix)
	if !ok {
		return "", false
	}
	parts := strings.SplitN(rest, "/", 4)
	if len(parts) != 4 || !repoPart(parts[0]) || !repoPart(parts[1]) || parts[2] != "pull" {
		return "", false
	}
	num := parts[3]
	n := 0
	for n < len(num) && num[n] >= '0' && num[n] <= '9' {
		n++
	}
	if n == 0 {
		return "", false
	}
	return prefix + parts[0] + "/" + parts[1] + "/pull/" + num[:n], true
}

func isPRURL(s string) bool {
	_, ok := prURL(s)
	return ok
}

// repoPart reports whether s is what a GitHub owner or repository name is made of.
func repoPart(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '.', c == '_':
		default:
			return false
		}
	}
	return true
}

// prTracker remembers, per agent, when its PRs were last read, whether that worked and whether a read is under
// way. A read under way changes none of the first two: until one has completed and been recorded, what is told
// is the last finished read, or "not read" for an agent never read.
type prTracker struct {
	mu      sync.Mutex
	tried   map[string]prTry
	settled map[string]settledMark // retired workers found settled (settledPRs)
	ghMu    sync.Mutex             // serialises ghProblem's check
	ghAt    time.Time              // when the `gh` CLI was last checked (ghProblem), and what it said
	ghWhy   string
	mirAt   map[string]time.Time // when a guest run's PRs were last mirrored, by host id and local run id
	mirBusy map[string]bool      // the guest runs whose mirror pass is still running
	mirWhy  map[string]string    // what the last mirror pass said of a host's GitHub: "no_gh", "not_logged_in" or ""
	// stateMu guards states, PR state reads (resolvePR) by repo#number@head, reused for prTTL.
	stateMu sync.Mutex
	states  map[string]prStateCache
	// classMu guards classed, what the read paths last resolved of the PRs no row holds a class of (reviewclassify.go).
	classMu sync.Mutex
	classed map[string]prClassed
	// baseMu guards bases, when each base branch was last fetched, by repo, remote and branch (fetchBase).
	baseMu sync.Mutex
	bases  map[string]*baseFetch
	gate   ghGate // every `gh` call of the daemon passes it (ghgate.go)
}

type prTry struct {
	at       time.Time
	ok       bool
	inFlight bool
}

// begin claims a read of the agent's PRs; false when it is not due or another reader has it.
func (t *prTracker) begin(agentID string, now time.Time, force bool) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.tried == nil {
		t.tried = map[string]prTry{}
	}
	p, seen := t.tried[agentID]
	if p.inFlight {
		return false
	}
	if seen && !force {
		ttl := prTTL
		if !p.ok {
			ttl = prRetryTTL
		}
		if now.Sub(p.at) < ttl {
			return false
		}
	}
	p.inFlight = true
	t.tried[agentID] = p
	return true
}

// abort gives a claim back unread (no token for it, ghgate.go): the agent stays as due as it was.
func (t *prTracker) abort(agentID string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	p := t.tried[agentID]
	p.inFlight = false
	t.tried[agentID] = p
}

// seed teaches a restarted daemon when an agent's PRs were last read, from the rows it stored (their newest check
// time; ok when none is stale), so a restart does not make every agent due at once. It does nothing for an agent
// already tracked.
func (t *prTracker) seed(agentID string, rows []*v1.PullRequest) {
	var at time.Time
	ok := len(rows) > 0
	for _, p := range rows {
		if c := p.CheckedAt.AsTime(); p.CheckedAt != nil && c.After(at) {
			at = c
		}
		ok = ok && !p.Stale
	}
	if at.IsZero() {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.tried == nil {
		t.tried = map[string]prTry{}
	}
	if _, seen := t.tried[agentID]; !seen {
		t.tried[agentID] = prTry{at: at, ok: ok}
	}
}

// lastRead is when the agent's PRs were last read from GitHub in full (zero: not since this daemon started, or the
// last read failed, so that it is tried again).
func (t *prTracker) lastRead(agentID string) time.Time {
	t.mu.Lock()
	defer t.mu.Unlock()
	if p := t.tried[agentID]; p.ok {
		return p.at
	}
	return time.Time{}
}

// finish ends a read: ok when GitHub answered in full and what it said is recorded.
func (t *prTracker) finish(agentID string, now time.Time, ok bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.tried == nil {
		t.tried = map[string]prTry{}
	}
	t.tried[agentID] = prTry{at: now, ok: ok}
}

// mirrorStart claims a guest run's mirror pass: false while the last one started under every ago, or while one is
// still running (0 is off, and a link it never read is due).
func (t *prTracker) mirrorStart(key string, now time.Time, every time.Duration) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if every <= 0 || t.mirBusy[key] {
		return false
	}
	if at, seen := t.mirAt[key]; seen && now.Sub(at) < every {
		return false
	}
	if t.mirAt == nil {
		t.mirAt = map[string]time.Time{}
	}
	if t.mirBusy == nil {
		t.mirBusy = map[string]bool{}
	}
	t.mirAt[key], t.mirBusy[key] = now, true
	return true
}

// mirrorEnd ends a guest run's mirror pass, so the next one may start.
func (t *prTracker) mirrorEnd(key string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.mirBusy, key)
}

// mirrorProblem is what the last mirror pass said of a host's GitHub: "no_gh", "not_logged_in" or "" (it works, or was
// never read).
func (t *prTracker) mirrorProblem(hostID string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.mirWhy[hostID]
}

// setMirrorProblem records what a host's last mirror pass said of its GitHub.
func (t *prTracker) setMirrorProblem(hostID, why string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.mirWhy == nil {
		t.mirWhy = map[string]string{}
	}
	t.mirWhy[hostID] = why
}

// ghProblemTTL is how long a check of the `gh` CLI is kept: it is asked on every list, and `gh auth status` is a process.
const ghProblemTTL = time.Minute

// ghProblemWait is how long the check may take.
const ghProblemWait = 2 * time.Second

// ghProblem says why GitHub can't be read on this host: "no_gh" (the CLI is missing) or "not_logged_in" (`gh auth status`
// fails), and "" when it works or can't be told (a timeout, a test with no gh). The answer is kept for a minute.
func (d *Daemon) ghProblem(ctx context.Context) string {
	// One check at a time: readers that arrive while it runs wait for it and use its answer.
	d.prs.ghMu.Lock()
	defer d.prs.ghMu.Unlock()
	now := d.now()
	d.prs.mu.Lock()
	if !d.prs.ghAt.IsZero() && now.Sub(d.prs.ghAt) < ghProblemTTL {
		p := d.prs.ghWhy
		d.prs.mu.Unlock()
		return p
	}
	d.prs.mu.Unlock()
	why := ""
	// A slow GitHub must not hold a list: `gh auth status` asks the network, so it is cut short and then says nothing.
	cctx, cancel := context.WithTimeout(ctx, ghProblemWait)
	defer cancel()
	if _, err := d.runGH(cctx, "", "auth", "status"); err != nil {
		var exit *exec.ExitError
		switch {
		case cctx.Err() != nil:
			return "" // too slow to tell (a killed process is an exit error too): no claim, and not kept
		case errors.Is(err, exec.ErrNotFound):
			why = "no_gh"
		case errors.As(err, &exit) && notLoggedIn(string(exit.Stderr)):
			why = "not_logged_in"
		}
	}
	d.prs.mu.Lock()
	d.prs.ghAt, d.prs.ghWhy = now, why
	d.prs.mu.Unlock()
	return why
}

// notLoggedIn reads what `gh auth status` said on a failure: only its own "not logged in" words count. A failure for any
// other reason (offline, a DNS error) says nothing, so an offline user is not told to log in.
func notLoggedIn(stderr string) bool {
	s := strings.ToLower(stderr)
	return strings.Contains(s, "not logged") || strings.Contains(s, "gh auth login")
}

// read reports whether the agent's PRs were read from GitHub and recorded (the last finished read worked).
func (t *prTracker) read(agentID string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	p, seen := t.tried[agentID]
	return seen && p.ok
}

// ownsPRs is a change worker: one that can have a branch of its own to open a PR from.
func ownsPRs(a *v1.Agent) bool {
	return a.Role != v1.AgentRole_AGENT_ROLE_ROOT && !adapter.ReadOnly(a.Role) && !a.Peer && a.Repo != "" && a.Branch != ""
}

// localPRs is a change worker whose PRs GitHub on this host can read: its own branch, not a mirror of one on a paired
// host (whose PRs come from that host's read, mirrorPRs).
func localPRs(a *v1.Agent) bool { return ownsPRs(a) && a.RemoteId == "" }

// ghPR is what `gh pr list` and `gh pr view` say of a PR.
type ghPRState struct {
	Base       string           // merge base (full id) when known: diffs from it, not from a possibly stale origin/<base>
	Number     int32            `json:"number"`
	URL        string           `json:"url"`
	State      string           `json:"state"`
	IsDraft    bool             `json:"isDraft"`
	HeadRefOid string           `json:"headRefOid"`
	HeadRef    string           `json:"headRefName"`
	BaseRef    string           `json:"baseRefName"`
	Rollup     []map[string]any `json:"statusCheckRollup"`
	HeadRepo   ghHeadRepo       `json:"headRepository"`
	HeadOwner  ghHeadOwner      `json:"headRepositoryOwner"`
}

// ghHeadRepo and ghHeadOwner are the repo a PR's head branch is in (`headRepository`, `headRepositoryOwner`).
type ghHeadRepo struct {
	Name string `json:"name"`
}

type ghHeadOwner struct {
	Login string `json:"login"`
}

// headInRemotes reports whether a PR's head branch is in one of a repo's GitHub remotes (its own repo or the user's
// fork). `gh pr list --head <branch>` also lists a PR from a branch of that name in anyone's fork, and a head commit
// that is not in the local repo passes prOnBranch, so the name alone never makes a PR the agent's.
func headInRemotes(owner ghHeadOwner, repo ghHeadRepo, remotes map[string]string) bool {
	if owner.Login == "" || repo.Name == "" {
		return false
	}
	head := owner.Login + "/" + repo.Name
	for _, r := range remotes {
		if strings.EqualFold(r, head) {
			return true
		}
	}
	return false
}

// failedOutcomes are the conclusions and states of a check that count as failing.
var failedOutcomes = map[string]bool{"FAILURE": true, "ERROR": true, "TIMED_OUT": true, "CANCELLED": true, "ACTION_REQUIRED": true, "STARTUP_FAILURE": true}

// neverRanWithin: a check run that finished this soon after it started is the shape of one GitHub never started
// (GitHub refusing to start Actions for billing, 2 s from start to finish). It is only a fallback when the run's
// steps can't be read: a real check can fail in under 5 s (a lint with nothing to set up), and it has steps.
const neverRanWithin = 5 * time.Second

// quickFailure reports whether a rollup entry is a completed FAILURE that finished within neverRanWithin: a run whose
// steps have to be looked at before it is dropped, since its duration alone can't tell a billing refusal from a real
// one.
func quickFailure(c map[string]any) bool {
	conclusion, _ := c["conclusion"].(string)
	if !strings.EqualFold(conclusion, "FAILURE") {
		return false // a STARTUP_FAILURE (an invalid workflow) or a timeout is news whatever it took
	}
	at := func(k string) (time.Time, bool) {
		s, _ := c[k].(string)
		t, err := time.Parse(time.RFC3339, s)
		return t, err == nil
	}
	start, ok1 := at("startedAt")
	end, ok2 := at("completedAt")
	return ok1 && ok2 && !end.Before(start) && end.Sub(start) < neverRanWithin
}

// neverRan tells whether a check run is a failure that ran no job. ran says, for a check run's name, whether GitHub's
// check-runs read found any job steps for it: that, not the duration, tells a billing refusal (no steps) from a real
// check that failed at once (set-up is a step too). Without that read (nil, or the name absent) its start and finish
// times decide, as before.
func neverRan(c map[string]any, ran map[string]bool) bool {
	if _, run := c["conclusion"]; !run && c["status"] == nil {
		return false // a commit status: no check run, no steps to read
	}
	if !quickFailure(c) {
		return false
	}
	if name, _ := c["name"].(string); ran != nil && name != "" {
		if hasSteps, ok := ran[name]; ok {
			return !hasSteps
		}
	}
	return true
}

// ranChecksAreNeeded reports whether a rollup holds a failure short enough that its duration alone would read as no
// check: the only case where reading the check runs' steps is worth a `gh api` call.
func ranChecksAreNeeded(rollup []map[string]any) bool {
	for _, c := range rollup {
		if quickFailure(c) {
			return true
		}
	}
	return false
}

// checkRunsMaxPages caps the pages of check runs read (100 each): a commit past it has more checks than any PR here.
const checkRunsMaxPages = 10

// checkRunsRan reads a commit's latest check run of each name (filter=latest, the one the rollup names) and says
// whether it took a GitHub Actions job step. A run of another app has no job steps and is kept as a real failure; one
// whose app can't be read is left out, so the duration decides. nil when there is nothing to tell (no failure short
// enough to be doubtful, or the read failed).
func (d *Daemon) checkRunsRan(ctx context.Context, dir, repo, head string, rollup []map[string]any) map[string]bool {
	if repo == "" || head == "" || !ranChecksAreNeeded(rollup) {
		return nil
	}
	type checkRun struct {
		Name  string            `json:"name"`
		Steps []json.RawMessage `json:"steps"`
		App   *struct {
			Slug string `json:"slug"`
		} `json:"app"`
	}
	// Every page: a commit with more than a page of check runs (a matrix) must not leave a doubtful failure past the
	// first page to the duration rule. A page read that fails stops the walk and the runs read so far stand.
	var runs []checkRun
	for page := 1; page <= checkRunsMaxPages; page++ {
		out, err := d.runGH(ctx, dir, "api", fmt.Sprintf("repos/%s/commits/%s/check-runs?per_page=100&filter=latest&page=%d", repo, head, page))
		if err != nil {
			if page == 1 {
				return nil
			}
			break
		}
		var res struct {
			CheckRuns []checkRun `json:"check_runs"`
		}
		if json.Unmarshal(out, &res) != nil {
			if page == 1 {
				return nil
			}
			break
		}
		runs = append(runs, res.CheckRuns...)
		if len(res.CheckRuns) < 100 {
			break
		}
	}
	res := struct{ CheckRuns []checkRun }{runs}
	ran := map[string]bool{}
	for _, c := range res.CheckRuns {
		if _, seen := ran[c.Name]; seen {
			continue
		}
		switch {
		case c.App == nil || c.App.Slug == "":
			// No app to tell a GitHub Actions run from another: left out, so the duration decides.
		case strings.EqualFold(c.App.Slug, "github-actions"):
			ran[c.Name] = len(c.Steps) > 0
		default:
			// Another app's check has no GitHub job steps even when it ran: its failure is real.
			ran[c.Name] = true
		}
	}
	return ran
}

// checksWord folds `gh`'s statusCheckRollup to one word: failing, pending or pass ("" with no checks). A check run
// has a status and a conclusion; a commit status only a state. A failed run that ran no job (neverRan) is no check.
func checksWord(rollup []map[string]any) string { return checksWordWith(rollup, nil) }

// checksWordWith is checksWord with the check runs' steps, when they were read (checkRunsRan).
func checksWordWith(rollup []map[string]any, ran map[string]bool) string {
	str := func(c map[string]any, k string) string { s, _ := c[k].(string); return strings.ToUpper(s) }
	seen := map[string]bool{}
	for _, c := range rollup {
		var outcome string
		var done bool
		if _, run := c["conclusion"]; run || c["status"] != nil {
			done, outcome = str(c, "status") == "COMPLETED", str(c, "conclusion")
		} else {
			outcome = str(c, "state")
			done = outcome != "PENDING" && outcome != "EXPECTED"
		}
		switch {
		case !done:
			seen["pending"] = true
		case failedOutcomes[outcome] && neverRan(c, ran):
			// no job ran: not a result (all of them: no checks)
		case failedOutcomes[outcome]:
			seen["failing"] = true
		default:
			seen["pass"] = true
		}
	}
	for _, w := range []string{"failing", "pending", "pass"} {
		if seen[w] {
			return w
		}
	}
	return ""
}

func (g ghPRState) record(agentID, source string, at time.Time, ran map[string]bool) *v1.PullRequest {
	return &v1.PullRequest{AgentId: agentID, Url: g.URL, Number: g.Number, State: strings.ToLower(g.State), Draft: g.IsDraft,
		Checks: checksWordWith(g.Rollup, ran), Source: source, CheckedAt: timestamppb.New(at), HeadRef: g.HeadRef, Head: g.HeadRefOid}
}

// prRepo is the "owner/repo" of a PR's URL, "" when it is none.
func prRepo(url string) string {
	if m := prRepoRE.FindStringSubmatch(url); m != nil {
		return m[1]
	}
	return ""
}

// ghDir is where gh runs for an agent: its worktree while that exists, else its repo.
func ghDir(a *v1.Agent) string {
	if a.Worktree != "" {
		if st, err := os.Stat(a.Worktree); err == nil && st.IsDir() {
			return a.Worktree
		}
	}
	return a.Repo
}

// branchPRs reads the PRs from an agent's branches: all states, those whose head is on one of its stack's branches
// (`stackBranches`: the recorded one and the `-2`, `-3` … it moved on to). The branches are asked about at once, so one
// slow `gh` does not hold up the rest inside the brief's wait (`briefGitHubWait`); the answers are read in branch order.
func (d *Daemon) branchPRs(ctx context.Context, a *v1.Agent) ([]ghPRState, error) {
	remotes := githubRepos(ctx, a.Repo)
	if len(remotes) == 0 {
		return nil, nil // not a GitHub repo: no PRs to find
	}
	dir := ghDir(a)
	atHead := a.Worktree != "" && dir == a.Worktree // else dir is the main checkout, whose HEAD is not the branch
	branches := stackBranches(ctx, d.store.Read(ctx), a, dir)
	type answer struct {
		prs []ghPRState
		err error
	}
	answers := make([]answer, len(branches))
	var wg sync.WaitGroup
	sem := make(chan struct{}, stackFetchers)
	for i, branch := range branches {
		wg.Add(1)
		sem <- struct{}{}
		go func() { // joined below, within this call
			defer wg.Done()
			defer func() { <-sem }()
			remote := prRemote(ctx, a.Repo, branch, remotes)
			slug := remotes[remote]
			args := []string{"pr", "list", "--repo", slug, "--head", branch, "--state", "all", "--json", prJSON, "--limit", prListLimit}
			limit, _ := strconv.Atoi(prListLimit)
			// A REST fallback lists the head's PRs per owner and enriches each with its checks, so it gets
			// more than the default 15 s (the caller's context still bounds it).
			out, err := d.ghPRJSONWithin(ctx, 90*time.Second, dir, args, func(ctx context.Context) ([]byte, error) {
				return d.restPRListJSON(ctx, dir, slug, "all", branch, limit, ghFields(args))
			})
			if err == nil {
				err = json.Unmarshal(out, &answers[i].prs)
			}
			answers[i].err = err
		}()
	}
	wg.Wait()
	var own []ghPRState
	seen := map[string]bool{} // by URL: two repos' PRs may share a number
	for i, branch := range branches {
		if answers[i].err != nil {
			return nil, answers[i].err
		}
		for _, p := range answers[i].prs {
			if key := prSeenKey(p); !seen[key] && headInRemotes(p.HeadOwner, p.HeadRepo, remotes) &&
				prOnBranch(ctx, dir, p.HeadRefOid, branch, a.BaseCommit, atHead) {
				seen[key] = true
				own = append(own, p)
			}
		}
	}
	return own, nil
}

// prSeenKey is what makes two rows one PR: its URL, else its number.
func prSeenKey(p ghPRState) string {
	if p.URL != "" {
		return p.URL
	}
	return strconv.Itoa(int(p.Number))
}

func (d *Daemon) viewPR(ctx context.Context, a *v1.Agent, url string) (ghPRState, error) {
	dir := ghDir(a)
	args := []string{"pr", "view", url, "--json", prJSON}
	out, err := d.ghPRJSON(ctx, dir, args, func(ctx context.Context) ([]byte, error) {
		return d.restPRJSONRef(ctx, dir, url, ghFields(args))
	})
	if err != nil {
		return ghPRState{}, err
	}
	var p ghPRState
	if err := json.Unmarshal(out, &p); err != nil || p.Number == 0 {
		return ghPRState{}, fmt.Errorf("gh pr view %s: unexpected answer", url)
	}
	if p.URL == "" {
		p.URL = url
	}
	return p, nil
}

// linkPRs turns a done's PR numbers (`mesh send --pr`) into links in its body, which is where the PR records and the
// review outcome lines read them: the sender's recorded row of that number, else what `gh` says from its worktree.
func (d *Daemon) linkPRs(ctx context.Context, actor *v1.Actor, m *v1.SendMessageRequest) (*v1.SendMessageRequest, error) {
	if m.Type != v1.MessageType_MESSAGE_TYPE_DONE || !IsAgent(actor.Class) {
		return nil, invalid("--pr names the PRs of your own `done`")
	}
	r := d.store.Read(ctx)
	self, err := r.GetAgent(actor.Id)
	if err != nil {
		return nil, err
	}
	recorded, err := r.AgentPRs(self.Id)
	if err != nil {
		return nil, err
	}
	body := m.Body
	for _, n := range m.Pr {
		url := ""
		for _, p := range recorded {
			if p.Number == n && p.Url != "" {
				url = p.Url
			}
		}
		if url == "" && n > 0 {
			if p, err := d.viewPR(ctx, self, strconv.Itoa(int(n))); err == nil && isPRURL(p.URL) {
				url = p.URL
			}
		}
		if url == "" {
			return nil, invalid("PR %d could not be read from GitHub: put its link in the body instead of --pr", n)
		}
		if !slices.Contains(prURLs(body), url) {
			body += "\n\nPR: " + url
		}
	}
	m = proto.Clone(m).(*v1.SendMessageRequest)
	m.Body, m.Pr = body, nil
	return m, nil
}

// reportPRs are the PRs of an agent's newest `done` that names any since its last task: a fix round's report may
// not repeat the link, but a new task starts over.
func reportPRs(msgs []*v1.Message, a *v1.Agent) []string {
	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		if m.Type == v1.MessageType_MESSAGE_TYPE_TASK && m.ToId == a.Id {
			return nil // a newer task: a report before it was about the work before
		}
		if m.From.GetId() != a.Id || m.Type != v1.MessageType_MESSAGE_TYPE_DONE {
			continue
		}
		seen := map[string]bool{}
		var urls []string
		for _, u := range prURLs(m.Body) {
			if k := prKey(u); !seen[k] {
				seen[k] = true
				urls = append(urls, u)
			}
		}
		if len(urls) > 0 {
			return urls
		}
	}
	return nil
}

// handSize measures an open PR's diff without what reviewers skip (reviewExcludes): files, and lines added plus
// removed. Zeros when the commits are not in the repo at hand.
func handSize(ctx context.Context, dir string, p ghPRState) (files, changed int32) {
	if p.BaseRef == "" || p.HeadRefOid == "" || !strings.EqualFold(p.State, "open") {
		return 0, 0
	}
	bases := []string{"origin/" + p.BaseRef, p.BaseRef}
	if p.Base != "" {
		bases = append([]string{p.Base}, bases...)
	}
	for _, base := range bases {
		out, err := git(ctx, dir, reviewDiffArgs(base+"..."+p.HeadRefOid, "--numstat")...)
		if err != nil {
			continue
		}
		for _, l := range lines(out) {
			f := strings.SplitN(l, "\t", 3)
			if len(f) != 3 {
				continue
			}
			add, _ := strconv.Atoi(f[0]) // "-" for a binary file: it counts as a file with no lines
			del, _ := strconv.Atoi(f[1])
			files, changed = files+1, changed+int32(add+del)
		}
		return files, changed
	}
	return 0, 0
}

// prSizeAtStart measures a PR's diff at review-round start, while the PR is still open, for `Ask.pr_files` and
// `Ask.pr_lines` (`mesh ratings` compares findings against PRs of a similar size). Zeros when it cannot be measured.
func prSizeAtStart(ctx context.Context, top string, pr *prInfo) (files, changed int32) {
	if pr == nil || pr.BaseRef == "" || pr.Head == "" {
		return 0, 0
	}
	return handSize(ctx, top, ghPRState{Base: pr.Base, BaseRef: pr.BaseRef, HeadRefOid: pr.Head, State: "open"})
}

// settledRecheck is how long a judgment that a retired worker is settled stands before the run's messages are read again.
const settledRecheck = 10 * time.Minute

// settledMark is a judgment that a retired worker is settled: made at `at`, with its PRs last read at `read`.
type settledMark struct{ at, read time.Time }

// settledPRs says a worker's PRs need no read of GitHub: it is retired, it was read in full at least once, every PR it
// has is over (merged or closed), every PR its `done` names has a row, and no `done` of it is newer than its last read
// (that one may name a PR not read yet, or the branch may have one opened after a merge). Only a read nobody forces is
// skipped for it (`mesh check`, a user's refresh and a resumed worker still read). The judgment reads the run's
// messages, so it stands for settledRecheck.
func (d *Daemon) settledPRs(ctx context.Context, a *v1.Agent, rows []*v1.PullRequest) bool {
	if a.State != v1.AgentState_AGENT_STATE_RETIRED {
		d.prs.setSettled(a.Id, false, time.Time{}, time.Time{})
		return false
	}
	have := map[string]bool{}
	for _, p := range rows {
		if p.Stale || (p.State != "merged" && p.State != "closed") {
			return false
		}
		have[prKey(p.Url)] = true
	}
	read, now := d.prs.lastRead(a.Id), d.nowTime()
	if read.IsZero() {
		return false // never read in full (a seeded daemon knows it from the rows; an agent with none is read once)
	}
	if d.prs.wasSettled(a.Id, read, now) {
		return true
	}
	msgs, err := d.store.Read(ctx).RunMessages(a.RunId, "", -1)
	if err != nil {
		return false
	}
	for _, u := range reportPRs(msgs, a) {
		if !have[prKey(u)] {
			return false // a link of its report that no read recorded (a read cut short can leave one out)
		}
	}
	rep := lastReportOf(msgs, a)
	settled := rep == nil || rep.Type != v1.MessageType_MESSAGE_TYPE_DONE || !rep.CreatedAt.AsTime().After(read)
	d.prs.setSettled(a.Id, settled, read, now)
	return settled
}

// wasSettled reports whether the agent was judged settled for this read less than settledRecheck ago.
func (t *prTracker) wasSettled(agentID string, read, now time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	m, ok := t.settled[agentID]
	return ok && m.read.Equal(read) && now.Sub(m.at) < settledRecheck
}

// setSettled remembers (or forgets) a settled judgment.
func (t *prTracker) setSettled(agentID string, settled bool, read, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !settled {
		delete(t.settled, agentID)
		return
	}
	if t.settled == nil {
		t.settled = map[string]settledMark{}
	}
	t.settled[agentID] = settledMark{at: now, read: read}
}

// refreshPRs reads an agent's PRs from GitHub (calls on ghCtx, which may be cut short; the database on ctx) when they
// are due (or `force`) and records what changed. It never fails the caller: a read that fails keeps the last state, marks it stale and is tried again after prRetryTTL.
func (d *Daemon) refreshPRs(ctx, ghCtx context.Context, a *v1.Agent, force bool) {
	if !localPRs(a) || ctx.Err() != nil {
		return
	}
	now := d.nowTime()
	if !force {
		// After a restart the tracker knows nothing: what was stored says when this agent was last read, and a worker
		// whose PRs are all over is not read again (settledPRs).
		rows, err := d.store.Read(ctx).AgentPRs(a.Id)
		if err != nil {
			return
		}
		d.prs.seed(a.Id, rows) // a no-op for an agent already tracked
		if d.settledPRs(ctx, a, rows) {
			return
		}
	}
	// A claim first, so two readers at once make one round of calls (the tracker is the throttle). It stays open
	// until what GitHub said is recorded: a reader meanwhile hears the last finished read, never "no PR" for one
	// that has not answered.
	if !d.prs.begin(a.Id, now, force) {
		return
	}
	// A read nobody forced is paced (ghgate.go): with no token it is left for the next poll, its last state shown.
	if !force && !d.prs.gate.readToken(ctx) {
		d.prs.abort(a.Id)
		return
	}
	complete := false
	defer func() { d.prs.finish(a.Id, now, complete) }()
	r := d.store.Read(ctx)
	msgs, err := r.RunMessages(a.RunId, "", -1)
	if err != nil {
		return
	}
	var found []*v1.PullRequest
	read := map[string]ghPRState{} // by PR key, what GitHub said
	seen := map[string]bool{}
	var ferr error
	branch, err := d.branchPRs(ghCtx, a)
	if err != nil {
		ferr = err
	}
	for _, p := range branch {
		seen[prKey(p.URL)] = true
		ran := d.checkRunsRan(ghCtx, ghDir(a), prRepo(p.URL), p.HeadRefOid, p.Rollup)
		found = append(found, p.record(a.Id, "branch", now, ran))
		read[prKey(p.URL)] = p
	}
	for _, u := range reportPRs(msgs, a) {
		if seen[prKey(u)] {
			continue
		}
		p, err := d.viewPR(ghCtx, a, u)
		if err != nil {
			ferr = err
			continue
		}
		seen[prKey(p.URL)] = true
		ran := d.checkRunsRan(ghCtx, ghDir(a), prRepo(p.URL), p.HeadRefOid, p.Rollup)
		found = append(found, p.record(a.Id, "report", now, ran))
		read[prKey(p.URL)] = p
	}
	measured := map[string]*v1.PullRequest{}
	if old, err := r.AgentPRs(a.Id); err == nil {
		for _, o := range old {
			measured[prKey(o.Url)] = o
		}
	}
	for _, p := range found {
		o := measured[prKey(p.Url)]
		if o != nil && o.Head == p.Head && o.HandFiles > 0 {
			p.HandFiles, p.HandLines = o.HandFiles, o.HandLines
			continue
		}
		p.HandFiles, p.HandLines = handSize(ghCtx, ghDir(a), read[prKey(p.Url)])
		if p.HandFiles == 0 && o != nil { // over, or unmeasurable now: the last measure
			p.HandFiles, p.HandLines = o.HandFiles, o.HandLines
		}
	}
	if ctx.Err() != nil {
		return
	}
	// GitHub cut short (the brief's wait) while the caller is alive: the rows already recorded are marked stale,
	// and no row is invented for a link that was not read.
	timedOut := ghCtx.Err() != nil
	if timedOut && ferr == nil {
		ferr = ghCtx.Err()
	}
	endedNow := map[string]bool{}
	err = d.store.Write(ctx, meshActor, "", func(tx *store.Tx) error {
		old, err := tx.AgentPRs(a.Id)
		if err != nil {
			return err
		}
		prev := map[string]*v1.PullRequest{}
		for _, p := range old {
			prev[prKey(p.Url)] = p
		}
		for _, p := range found {
			o := prev[prKey(p.Url)]
			if (p.State == "merged" || p.State == "closed") && (o == nil || o.State != p.State) {
				endedNow[prKey(p.Url)] = true // its reviewers end now, once (a resumed one is not retired again at each read)
			}
			delete(prev, prKey(p.Url))
			if o != nil { // the watch's cursors are not GitHub's to say (prfeedback.go)
				p.FeedbackCursor, p.FailingHead, p.FeedbackResumes = o.FeedbackCursor, o.FailingHead, o.FeedbackResumes
			}
			if o != nil && o.ReviewClassHead != "" && o.ReviewClassHead == p.Head {
				// The class cached on the old row is still at this head: carry it over, or every
				// refresh would wipe it and the brief would re-resolve the PR on GitHub.
				p.ReviewClasses, p.ReviewClass, p.ReviewClassWhy = o.ReviewClasses, o.ReviewClass, o.ReviewClassWhy
				p.ReviewClassHead, p.ReviewClassFailed, p.ReviewClassLockfile = o.ReviewClassHead, o.ReviewClassFailed, o.ReviewClassLockfile
			}
			if err := tx.PutAgentPR(p); err != nil { // also moves its read time on; the user's hold is set on it there
				return err
			}
			if o == nil || o.State != p.State || o.Checks != p.Checks {
				ev := &v1.PullRequestChanged{PullRequest: p}
				if o != nil {
					ev.FromState, ev.FromChecks = o.State, o.Checks
				}
				if _, err := tx.AppendEvent(&v1.Event{RunId: a.RunId, AgentId: a.Id,
					Payload: &v1.Event_PullRequestChanged{PullRequestChanged: ev}}); err != nil {
					return err
				}
			}
		}
		// Rows the read didn't return: after a clean read they are no longer this agent's (a branch rewritten, a
		// report that names others now), so they go; after a failed read they keep their last state, marked stale.
		for _, o := range prev {
			if ferr == nil {
				if err := tx.DeleteAgentPR(a.Id, o.Url); err != nil {
					return err
				}
			} else if !o.Stale {
				o.Stale = true
				if err := tx.PutAgentPR(o); err != nil {
					return err
				}
			}
		}
		if ferr != nil && !timedOut { // a link in a report whose read failed: shown as unknown until it can be read
			for _, u := range reportPRs(msgs, a) {
				if _, known := prev[prKey(u)]; known || seen[prKey(u)] {
					continue
				}
				num, _ := strconv.Atoi(u[strings.LastIndex(u, "/")+1:])
				if err := tx.PutAgentPR(&v1.PullRequest{AgentId: a.Id, Url: u, Number: int32Clamped(num), State: "unknown",
					Source: "report", CheckedAt: timestamppb.New(now), Stale: true}); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		if ctx.Err() == nil {
			d.log.Warn("pull requests", "agent", a.Name, "err", err)
		}
		return
	}
	complete = ferr == nil
	for _, p := range found {
		if (p.State == "merged" || p.State == "closed") && endedNow[prKey(p.Url)] {
			// Off the reader's path: stopping a process waits for it, and a brief is waiting on this read.
			d.goBG(func() {
				bg, cancel := d.stopCtx()
				defer cancel()
				d.retireReviewersOfPR(bg, a.RunId, p.Url, p.State)
			})
		}
	}
}

// refreshAll refreshes every change worker's PRs, prFetchers at a time.
func (d *Daemon) refreshAll(ctx, ghCtx context.Context, agents []*v1.Agent, force bool) {
	sem := make(chan struct{}, prFetchers)
	var wg sync.WaitGroup
	for _, a := range agents {
		if !localPRs(a) {
			continue
		}
		if ctx.Err() != nil {
			break // the caller is gone, or the daemon stops: hundreds of workers may be left
		}
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			d.refreshPRs(ctx, ghCtx, a, force)
		}()
	}
	wg.Wait()
}

// workEvidence is what an agent's branch and worktree show of its work: commits past its base, whether the tip is
// on its upstream, whether the worktree has uncommitted changes. Each part is unset where it can't be told.
func workEvidence(ctx context.Context, a *v1.Agent) *v1.WorkEvidence {
	a = onItsBranch(ctx, a)
	ev := &v1.WorkEvidence{}
	if a.Repo != "" && a.Branch != "" {
		if tip, err := gitRO(ctx, a.Repo, "rev-parse", "--verify", "refs/heads/"+a.Branch); err == nil {
			if a.BaseCommit != "" {
				ev.Commits, ev.HasCommits = commitsPast(ctx, a.Repo, a.BaseCommit, tip)
			}
			up, err := gitRO(ctx, a.Repo, "rev-parse", "--verify", a.Branch+"@{upstream}")
			ev.Pushed, ev.HasPushed = err == nil && up == tip, true // no upstream: not pushed
		}
	}
	if a.Worktree != "" {
		ev.Dirty, ev.HasDirty = worktreeDirty(ctx, a.Worktree)
	}
	return ev
}

// commitsPast counts the commits of tip that base has not; false when it can't be told.
func commitsPast(ctx context.Context, repo, base, tip string) (int32, bool) {
	n, err := gitRO(ctx, repo, "rev-list", "--count", base+".."+tip)
	if err != nil {
		return 0, false
	}
	c, err := strconv.Atoi(n)
	return int32Clamped(c), err == nil
}

// worktreeDirty says whether a worktree has uncommitted changes; known is false when it is gone or can't be read.
func worktreeDirty(ctx context.Context, dir string) (dirty, known bool) {
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return false, false
	}
	out, err := gitRO(ctx, dir, "status", "--porcelain")
	return out != "", err == nil
}

// evidenceText is the evidence as `its work: …` parts: "3 commit(s) past its base", "not pushed", "worktree dirty".
func evidenceText(ev *v1.WorkEvidence, prs []*v1.PullRequest, prsRead bool) string {
	var parts []string
	if ev.HasCommits {
		if ev.Commits == 0 {
			parts = append(parts, "no commits past its base")
		} else {
			parts = append(parts, fmt.Sprintf("%d commit(s) past its base", ev.Commits))
		}
	}
	if ev.HasCommits && ev.Commits > 0 && ev.HasPushed {
		if ev.Pushed {
			parts = append(parts, "pushed")
		} else {
			parts = append(parts, "not pushed")
		}
	}
	if ev.HasCommits && ev.Commits > 0 {
		prs = append([]*v1.PullRequest(nil), prs...)
		sort.SliceStable(prs, func(i, j int) bool { return prs[i].Number < prs[j].Number })
		var open []string
		known := 0 // PRs whose state was ever read: an "unknown" row names a link, no state
		for _, p := range prs {
			if p.State != "unknown" {
				known++
			}
			if p.State == "open" {
				t := "PR #" + strconv.Itoa(int(p.Number)) + " open"
				if p.Stale || !prsRead {
					t += " (as last read)"
				}
				open = append(open, t)
			}
		}
		switch {
		case len(open) > 0:
			parts = append(parts, strings.Join(open, ", "))
		case known == 0 && len(prs) == 0 && prsRead:
			parts = append(parts, "no PR")
		case known == 0:
			parts = append(parts, "PRs not read")
		}
	}
	if ev.HasDirty {
		if ev.Dirty {
			parts = append(parts, "worktree dirty")
		} else {
			parts = append(parts, "worktree clean")
		}
	}
	return strings.Join(parts, ", ")
}

// workText is `its work: …` for an alert about a change worker (a refresh first, so an open PR is told), or "".
func (d *Daemon) workText(ctx context.Context, a *v1.Agent) string {
	if !localPRs(a) {
		return ""
	}
	d.refreshPRs(ctx, ctx, a, false)
	prs, _ := d.store.Read(ctx).AgentPRs(a.Id)
	if t := evidenceText(workEvidence(ctx, a), prs, d.prs.read(a.Id)); t != "" {
		return "Its work: " + t + "."
	}
	return ""
}

// reviewingPRs maps a PR's key to the reviewers of this run that still owe their answer on it.
func reviewingPRs(r store.Reader, runID string) map[string][]string {
	out := map[string][]string{}
	asks, err := r.RunAsks(runID)
	if err != nil {
		return out
	}
	for _, ask := range asks {
		if ask.Kind != v1.AskKind_ASK_KIND_REVIEW || ask.Status != v1.AskStatus_ASK_STATUS_OPEN || ask.Pr == "" {
			continue
		}
		for _, m := range ask.Members {
			if m.Status == v1.AskMemberStatus_ASK_MEMBER_STATUS_PENDING {
				k := prKey(ask.Pr)
				out[k] = append(out[k], m.Name)
			}
		}
	}
	return out
}

// pullRequests builds the answer of ListPullRequests for some agents: their recorded PRs (refreshed first), the
// reviewers still on each, and the work evidence (local git, on ctx: ghCtx bounds only the calls to GitHub) of a worker whose newest report is a done with no PR.
func (d *Daemon) pullRequests(ctx, ghCtx context.Context, r store.Reader, runID string, agents []*v1.Agent, force bool) ([]*v1.AgentPullRequests, error) {
	d.refreshAll(ctx, ghCtx, agents, force)
	r = r.WithMessageCache() // every worker the run ever had is judged by its last report, and the apps ask every minute
	reviewing := reviewingPRs(r, runID)
	evidence := d.newEvidenceReader(force)
	var out []*v1.AgentPullRequests
	for _, a := range agents {
		if !ownsPRs(a) {
			continue
		}
		prs, err := r.AgentPRs(a.Id)
		if err != nil {
			return nil, err
		}
		sort.SliceStable(prs, func(i, j int) bool { return prs[i].Number < prs[j].Number })
		row := &v1.AgentPullRequests{AgentId: a.Id, AgentName: a.Name, PullRequests: prs, ReadFailed: !d.prs.read(a.Id)}
		seen := map[string]bool{}
		for _, p := range prs {
			for _, name := range reviewing[prKey(p.Url)] {
				if name != a.Name && !seen[name] {
					seen[name] = true
					row.Reviewing = append(row.Reviewing, name)
				}
			}
		}
		rep, err := lastReport(r, a)
		if err != nil {
			return nil, err
		}
		done := rep != nil && rep.Type == v1.MessageType_MESSAGE_TYPE_DONE
		if localPRs(a) && (done || len(prs) == 0) {
			row.Evidence = evidence.of(ctx, a) // a mirror's worktree is on its host: nothing to measure here
		}
		if done { // before it, an open PR with no round yet is no news (reviewWord)
			row.Reviews = d.reviewWord(ctx, r, a)
		}
		out = append(out, row)
	}
	return out, nil
}

// ListPullRequests lists each change worker's pull requests with their state and checks.
func (d *Daemon) ListPullRequests(ctx context.Context, req *connect.Request[v1.ListPullRequestsRequest]) (*connect.Response[v1.ListPullRequestsResponse], error) {
	actor := auth.ActorFrom(ctx)
	runID, err := scopedRun(actor, req.Msg.RunId)
	if err != nil {
		return nil, err
	}
	if runID == "" {
		return nil, invalid("name the run (run_id)")
	}
	r := d.store.Read(ctx)
	if _, err := r.GetRun(runID); err != nil {
		return nil, notFound("no run %q", runID)
	}
	agents, err := r.ListAgents(runID)
	if err != nil {
		return nil, err
	}
	if ref := req.Msg.Agent; ref != "" {
		// Among this run's own agents: a name may be in several open runs, and an id of another run is not found.
		var one *v1.Agent
		for _, a := range agents {
			if a.Id == ref || a.Name == ref {
				one = a
				break
			}
		}
		if one == nil {
			return nil, notFound("no agent %q in run %s", ref, runID)
		}
		agents = []*v1.Agent{one}
	}
	leadFirst(agents)
	// A paired host's mirror pass asks for a refresh every minute (mirrorPRs): its own cadence, not a reason to read
	// every worker of this host from GitHub that often, so only a user's or an agent's refresh is forced.
	force := req.Msg.Refresh && actor.GetClass() != v1.ActorClass_ACTOR_CLASS_HOST
	rows, err := d.pullRequests(ctx, ctx, r, runID, agents, force)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&v1.ListPullRequestsResponse{Agents: rows, GithubProblem: d.githubProblemFor(ctx, agents)}), nil
}

// githubProblemFor says why no PR can be read for the change workers listed: this host's `gh` when one of them runs
// here, else what the mirror passes said of the hosts the others run on (a run whose workers all run elsewhere is read
// there, and its GitHub is that host's to report).
func (d *Daemon) githubProblemFor(ctx context.Context, agents []*v1.Agent) string {
	local, mirror := false, false
	for _, a := range agents {
		if !ownsPRs(a) {
			continue
		}
		if a.RemoteId != "" {
			mirror = true
		} else {
			local = true
		}
	}
	if local {
		return d.ghProblem(ctx)
	}
	if mirror {
		for _, a := range agents {
			if !ownsPRs(a) || a.RemoteId == "" {
				continue
			}
			if why := d.prs.mirrorProblem(a.HostId); why != "" {
				return why
			}
		}
	}
	return ""
}

// mirrorRefreshEvery is the seconds between a guest run's mirror PR passes (`prs.mirror_refresh`; 0 is off).
func (d *Daemon) mirrorRefreshEvery(ctx context.Context) time.Duration {
	v, err := d.Setting(d.store.Read(ctx), "prs.mirror_refresh")
	f, _ := v.(float64)
	if err != nil || f <= 0 {
		return 0
	}
	return time.Duration(f * float64(time.Second))
}

// mirrorPRs copies what the host says of its own change workers' PRs onto their mirrors here, on its own pass and
// after the agents are synced (`prs.mirror_refresh`). The rows are the host's: a failed read deletes nothing and marks
// them stale, and a clean one drops the rows it no longer returns. The watch's cursors here (the feedback cursor, a
// failing head) and the user's hold are this host's to keep.
func (d *Daemon) mirrorPRs(ctx context.Context, c *remote.Client, h *v1.Host, runID, localRunID string, byRemote map[string]*v1.Agent) {
	if len(byRemote) == 0 {
		return
	}
	// B's own read may take a while (its `gh` calls): bound it, so a pass that hangs cannot outlive its own cadence.
	mctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	res, err := c.Mesh.ListPullRequests(mctx, connect.NewRequest(&v1.ListPullRequestsRequest{RunId: runID, Refresh: true}))
	if err != nil {
		d.log.Debug("mirror pull requests", "host", h.Name, "err", err)
		now := d.now()
		for _, m := range byRemote {
			d.prs.finish(m.Id, now, false) // not read: its rows read as stale, never as "no PR"
		}
		return
	}
	d.prs.setMirrorProblem(h.Id, res.Msg.GithubProblem)
	now := d.now()
	read := map[string]bool{}
	ended := map[string]string{} // a merge or close seen now: this run's reviewers of it end after the write
	err = d.store.Write(ctx, d.hostActor(h), "", func(tx *store.Tx) error {
		for _, row := range res.Msg.Agents {
			mirror := byRemote[row.AgentId]
			if mirror == nil {
				continue
			}
			read[mirror.Id] = !row.ReadFailed
			old, err := tx.AgentPRs(mirror.Id)
			if err != nil {
				return err
			}
			prev := map[string]*v1.PullRequest{}
			for _, p := range old {
				prev[store.PRKey(p.Url)] = p
			}
			for _, p := range row.PullRequests {
				n := proto.Clone(p).(*v1.PullRequest)
				n.AgentId = mirror.Id
				n.Stale = p.Stale || row.ReadFailed
				o := prev[store.PRKey(p.Url)]
				if o != nil {
					n.FeedbackCursor, n.FailingHead, n.FeedbackResumes = o.FeedbackCursor, o.FailingHead, o.FeedbackResumes
					delete(prev, store.PRKey(p.Url))
				}
				if err := tx.PutAgentPR(n); err != nil { // it keeps the user's hold
					return err
				}
				if (o == nil || o.State != n.State) && (n.State == "merged" || n.State == "closed") {
					ended[store.PRKey(n.Url)] = n.State
				}
				if o == nil || o.State != n.State || o.Checks != n.Checks {
					ev := &v1.PullRequestChanged{PullRequest: n}
					if o != nil {
						ev.FromState, ev.FromChecks = o.State, o.Checks
					}
					if _, err := tx.AppendEvent(&v1.Event{RunId: mirror.RunId, AgentId: mirror.Id,
						Payload: &v1.Event_PullRequestChanged{PullRequestChanged: ev}}); err != nil {
						return err
					}
				}
			}
			if row.ReadFailed {
				for _, o := range prev { // the host could not read it: the rows keep their last state, marked stale
					if o.Stale {
						continue
					}
					o.Stale = true
					if err := tx.PutAgentPR(o); err != nil {
						return err
					}
				}
				continue
			}
			for _, o := range prev { // rows the host's clean read no longer returns
				if err := tx.DeleteAgentPR(mirror.Id, o.Url); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		d.log.Debug("mirror pull requests", "host", h.Name, "err", err)
		return
	}
	for id, ok := range read {
		d.prs.finish(id, now, ok)
	}
	for url, state := range ended {
		// Off this pass's path, as in refreshPRs: stopping a process waits for it.
		d.goBG(func() {
			bg, cancel := d.stopCtx()
			defer cancel()
			d.retireReviewersOfPR(bg, localRunID, url, state) // the asks are this host's: the local run's id
		})
	}
}

// briefPRs reads the PRs of the change workers the brief lists (the first briefRows), by agent id.
func (d *Daemon) briefPRs(ctx context.Context, r store.Reader, runID string, agents []*v1.Agent) map[string]*v1.AgentPullRequests {
	var listed []*v1.Agent
	for _, a := range agents {
		if a.Role != v1.AgentRole_AGENT_ROLE_ROOT && len(listed) < briefRows {
			listed = append(listed, a)
		}
	}
	// GitHub is asked for at most a few seconds: a slow `gh` shows the last state recorded, not a stalled brief.
	rctx, cancel := context.WithTimeout(ctx, briefGitHubWait)
	defer cancel()
	rows, err := d.pullRequests(ctx, rctx, r, runID, listed, false)
	if err != nil {
		d.log.Warn("brief pull requests", "run", runID, "err", err)
		return nil
	}
	out := map[string]*v1.AgentPullRequests{}
	for _, row := range rows {
		out[row.AgentId] = row
	}
	return out
}

// prText is how a worker's PRs read in the brief: `PR #12 merged, checks failing`, and for a worker that reported
// done with no PR its commits and whether they are pushed, then `no PR`; `worktree dirty` after a done; `in review
// (a, b)` while reviewers still owe their answers.
func prText(row *v1.AgentPullRequests, done bool) string {
	var parts []string
	for _, p := range row.PullRequests {
		t := fmt.Sprintf("PR #%d %s", p.Number, p.State)
		if p.Draft {
			t += ", draft"
		}
		if p.Held {
			t += ", HELD by the user: do not merge"
		}
		if p.Checks != "" {
			t += ", checks " + p.Checks
		}
		switch {
		case p.State == "unknown":
			t += " (GitHub not read)"
		case p.Stale || row.ReadFailed:
			t += " (GitHub not read: last state seen)"
		}
		parts = append(parts, t)
	}
	if done {
		if ev := row.Evidence; len(row.PullRequests) == 0 {
			switch {
			case ev == nil || !ev.HasCommits:
			case ev.Commits == 0:
				parts = append(parts, "no commits")
			default:
				parts = append(parts, fmt.Sprintf("%d commit(s)", ev.Commits))
				if ev.HasPushed && !ev.Pushed {
					parts = append(parts, "not pushed")
				}
			}
			if row.ReadFailed {
				parts = append(parts, "PR unknown (GitHub not read)")
			} else {
				parts = append(parts, "no PR")
			}
		}
		if row.Evidence != nil && row.Evidence.Dirty {
			parts = append(parts, "worktree dirty")
		}
	}
	if len(row.Reviewing) > 0 {
		parts = append(parts, "in review ("+strings.Join(row.Reviewing, ", ")+")")
	}
	return strings.Join(parts, ", ")
}
