package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/Luisotee/agent-mesh/daemon/internal/proc"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// The `branches` housekeeping rule: the `mesh/<run>/<slug>` branches (and their `-2`, `-3` stacks) the daemon made for its
// workers go, in local git and on GitHub, once nothing needs them. Archiving a worktree keeps its branch (a resume makes the
// worktree again from it), a stopped run deletes only a branch that never held work, and nothing ever deleted a branch on
// GitHub, so they piled up: this rule is what clears them (`daemon/README.md`, "Disk housekeeping").
//
// A branch goes when its tip is in a merged PR of it, in a PR of it closed unmerged for `housekeeping.branch_closed_pr_days`
// (GitHub keeps those commits on the PR page), or, with no PR, in the repo's default branch. It stays when a worktree has it
// checked out, an agent that is not retired records it (or the branch it is a stack of), a PR of it is open or held, or it
// holds commits that nothing else has: work that exists nowhere else is never deleted. A read that fails means keep.

// meshBranchRE is the only kind of branch this rule ever touches: never `main`, `archive/*` or a branch of the user's.
var meshBranchRE = regexp.MustCompile(`^mesh/[a-z0-9]+/[a-z0-9][a-z0-9-]*$`)

const (
	branchPassEvery = 6 * time.Hour
	// branchPRLimit is how many PRs of a repo one read asks for (newest first). A repo with more has PRs it can't see, so
	// a branch with none seen is not taken to have none: it goes only locally, and only when the default branch has it all.
	branchPRLimit = 2000
	// branchPushBatch is how many remote branches one `git push --delete` takes.
	branchPushBatch = 50
)

// ghBranchPR is what `gh pr list` says of one PR, for the branches rule.
type ghBranchPR struct {
	Number    int         `json:"number"`
	URL       string      `json:"url"`
	State     string      `json:"state"`
	HeadRef   string      `json:"headRefName"`
	HeadOid   string      `json:"headRefOid"`
	ClosedAt  time.Time   `json:"closedAt"`
	HeadRepo  ghHeadRepo  `json:"headRepository"`
	HeadOwner ghHeadOwner `json:"headRepositoryOwner"`
}

// branchGone is a remote branch to delete, with the tip it was judged at.
type branchGone struct{ branch, tip string }

// branchRepo is what the rule knows of one repo while it decides.
type branchRepo struct {
	path    string
	remotes map[string]string // GitHub remote name -> owner/repo
	// prs are the PRs of each remote whose head branch is in that remote itself, by branch; read says the remote's list was
	// read, complete that it was read in full (not cut by branchPRLimit).
	prs      map[string]map[string][]ghBranchPR
	read     map[string]bool
	complete map[string]bool
	// tips are the remote branches as `git ls-remote` showed them (remote -> branch -> tip), for the remotes it answered.
	tips map[string]map[string]string
}

// hkBranches is the `branches` rule.
func (d *Daemon) hkBranches(ctx context.Context, apply bool) []*v1.HousekeepingItem {
	r := d.store.Read(ctx)
	if !d.settingBool(r, "housekeeping.branches") {
		return nil
	}
	// Due every few hours, but only when applying: a plan shows it whatever the schedule and marks nothing.
	if apply && !d.hkDue(ctx, "branches", branchPassEvery) {
		return nil
	}
	remoteOn := d.settingBool(r, "housekeeping.remote_branches")
	days, _ := d.settingInt(r, "housekeeping.branch_closed_pr_days")
	agents, err := r.AllAgents()
	if err != nil {
		return nil
	}
	repos := d.branchRepos(ctx, agents)
	// One check of the `gh` CLI for the whole pass: without it no PR is read and no remote branch is touched.
	ghOK := d.ghProblem(ctx) == ""
	held := map[string]bool{}
	for _, a := range agents {
		if prs, err := r.AgentPRs(a.Id); err == nil {
			for _, p := range prs {
				if p.Held {
					held[store.PRKey(p.Url)] = true
				}
			}
		}
	}
	// A few repos at a time: most of the time goes to GitHub and the remotes answering. The items keep the repos' order.
	per := make([][]*v1.HousekeepingItem, len(repos))
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i, repo := range repos {
		sem <- struct{}{}
		wg.Add(1)
		go func() {
			defer func() { <-sem; wg.Done() }()
			if ctx.Err() == nil {
				per[i] = d.branchesOfRepo(ctx, repo, agents, held, ghOK, remoteOn, days, apply)
			}
		}()
	}
	wg.Wait()
	var items []*v1.HousekeepingItem
	for _, p := range per {
		items = append(items, p...)
	}
	return items
}

// branchRepos are the repos to look in: every repo an agent or standalone worktree of the host worked in (never a peer's
// clone), and each git repo directly under `repos.dir`, which is what finds the branches of runs deleted long ago.
func (d *Daemon) branchRepos(ctx context.Context, agents []*v1.Agent) []string {
	seen := map[string]bool{}
	var out []string
	add := func(p string) {
		p = normRepo(ctx, p)
		if p == "" || seen[p] || !pathExists(filepath.Join(p, ".git")) {
			return
		}
		seen[p] = true
		out = append(out, p)
	}
	r := d.store.Read(ctx)
	for _, a := range agents {
		if a.Repo != "" && !a.Peer {
			add(a.Repo)
		}
	}
	if runs, err := r.ListRuns(true); err == nil {
		for _, run := range runs {
			if wts, err := r.ListWorktrees(run.Id); err == nil {
				for _, wt := range wts {
					if wt.Repo != "" {
						add(wt.Repo)
					}
				}
			}
		}
	}
	if dirs, err := d.Setting(r, "repos.dir"); err == nil {
		if list, ok := dirs.([]any); ok {
			for _, e := range list {
				if s, ok := e.(string); ok {
					for _, p := range gitFolders(expandHome(s)) {
						add(p)
					}
				}
			}
		}
	}
	sort.Strings(out)
	return out
}

// normRepo is the folder of the repo a path is: a linked worktree (`.git` is a file) is its repo's, so the repo is looked in
// once and an agent recorded on a worktree still counts for it. "" when it can't be told.
func normRepo(ctx context.Context, p string) string {
	p = filepath.Clean(p)
	if p == "" || p == "." {
		return ""
	}
	if fi, err := os.Stat(filepath.Join(p, ".git")); err == nil && !fi.IsDir() {
		return repoOfWorktree(ctx, p)
	}
	return p
}

// stackBase is a branch with its trailing `-<n>` taken off, as many times as it has them (`fix-2-3` is of the stack `fix`).
func stackBase(b string) string {
	for {
		m := stackSuffixRE.FindStringSubmatch(b)
		if m == nil {
			return b
		}
		b = m[1]
	}
}

// netGit runs a git command that talks to a remote: it never asks for a password, and is cut off after a while.
func netGit(ctx context.Context, dir string, limit time.Duration, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	cmd := proc.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=true")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}

// branchesOfRepo decides, and with apply deletes, the branches of one repo.
func (d *Daemon) branchesOfRepo(ctx context.Context, repo string, agents []*v1.Agent, held map[string]bool, ghOK, remoteOn bool, days int, apply bool) []*v1.HousekeepingItem {
	where := func(name string) string { return repo + ": " + name }
	var items []*v1.HousekeepingItem
	keep := func(name, why string) { items = append(items, keepItem("branches", where(name), 0, why)) }
	drop := func(name, why string) {
		it := removeItem("branches", where(name), 0)
		it.Reason = why
		items = append(items, it)
	}

	// The local branches and their tips.
	local := map[string]string{}
	var trackingRefs []string // refs/remotes/<remote>/mesh/...
	out, err := gitRO(ctx, repo, "for-each-ref", "--format=%(objectname) %(refname)", "refs/heads/mesh/", "refs/remotes/")
	if err != nil {
		return nil
	}
	for _, line := range strings.Split(out, "\n") {
		oid, ref, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok {
			continue
		}
		if b, ok := strings.CutPrefix(ref, "refs/heads/"); ok && meshBranchRE.MatchString(b) {
			local[b] = oid
		} else if rest, ok := strings.CutPrefix(ref, "refs/remotes/"); ok {
			if _, b, ok := strings.Cut(rest, "/"); ok && meshBranchRE.MatchString(b) {
				trackingRefs = append(trackingRefs, ref)
			}
		}
	}

	br := &branchRepo{path: repo, remotes: githubRepos(ctx, repo), prs: map[string]map[string][]ghBranchPR{},
		read: map[string]bool{}, complete: map[string]bool{}, tips: map[string]map[string]string{}}
	if !ghOK {
		br.remotes = nil
	}
	remoteNames := make([]string, 0, len(br.remotes))
	for n := range br.remotes {
		remoteNames = append(remoteNames, n)
	}
	sort.Strings(remoteNames)
	// What each GitHub remote has, in one call each.
	if remoteOn {
		for _, rn := range remoteNames {
			o, err := netGit(ctx, repo, 40*time.Second, "ls-remote", "--heads", rn, "refs/heads/mesh/*")
			if err != nil {
				continue
			}
			tips := map[string]string{}
			for _, line := range strings.Split(o, "\n") {
				oid, ref, ok := strings.Cut(strings.TrimSpace(line), "\t")
				if b, ok2 := strings.CutPrefix(ref, "refs/heads/"); ok && ok2 && meshBranchRE.MatchString(b) {
					tips[b] = oid
				}
			}
			br.tips[rn] = tips
		}
	}
	remoteBranches := 0
	for _, t := range br.tips {
		remoteBranches += len(t)
	}
	if len(local) == 0 && remoteBranches == 0 && len(trackingRefs) == 0 {
		return nil
	}

	// The PRs of each remote (one read each): a branch with a PR open or held stays, one with a merged or closed PR goes by it.
	for _, rn := range remoteNames {
		list, read, complete := d.readBranchPRs(ctx, repo, br.remotes[rn], br.remotes)
		br.read[rn], br.complete[rn] = read, complete
		// A PR is filed under the remote its head branch is in, which is not always the repo it was opened on (a fork
		// workflow: `origin` is the user's fork, `upstream` the project).
		for _, p := range list {
			for hn, hslug := range br.remotes {
				if strings.EqualFold(hslug, p.HeadOwner.Login+"/"+p.HeadRepo.Name) {
					if br.prs[hn] == nil {
						br.prs[hn] = map[string][]ghBranchPR{}
					}
					br.prs[hn][p.HeadRef] = append(br.prs[hn][p.HeadRef], p)
				}
			}
		}
	}
	allRead, allComplete := true, true
	for _, rn := range remoteNames {
		allRead = allRead && br.read[rn]
		allComplete = allComplete && br.complete[rn]
	}

	// Where each branch is checked out, and which agents are not done with theirs.
	checkedOut := map[string]string{}
	if wl, err := gitRO(ctx, repo, "worktree", "list", "--porcelain"); err == nil {
		wt := ""
		for _, line := range strings.Split(wl, "\n") {
			switch {
			case strings.HasPrefix(line, "worktree "):
				wt = nativePath(strings.TrimPrefix(line, "worktree "))
			case strings.HasPrefix(line, "branch refs/heads/"):
				checkedOut[strings.TrimPrefix(line, "branch refs/heads/")] = wt
			}
		}
	} else {
		return nil // can't tell what is checked out: keep everything
	}
	alive := map[string]string{} // stack base -> the agent that holds it
	for _, a := range agents {
		if a.Branch == "" || a.Repo == "" || normRepo(ctx, a.Repo) != repo {
			continue
		}
		if a.State != v1.AgentState_AGENT_STATE_RETIRED || a.PendingReopen != nil {
			alive[stackBase(a.Branch)] = a.Name
		}
	}

	names := map[string]bool{}
	for b := range local {
		names[b] = true
	}
	for _, tips := range br.tips {
		for b := range tips {
			names[b] = true
		}
	}
	sorted := make([]string, 0, len(names))
	for b := range names {
		sorted = append(sorted, b)
	}
	sort.Strings(sorted)

	// What to delete: remote -> branches (with the tip that was judged), and local branches.
	rmRemote := map[string][]branchGone{}
	var rmLocal []string
	allPRs := func(b string) []ghBranchPR {
		var all []ghBranchPR
		for _, rn := range remoteNames {
			all = append(all, br.prs[rn][b]...)
		}
		return all
	}
	for _, b := range sorted {
		if ctx.Err() != nil {
			break
		}
		ltip, hasLocal := local[b]
		// Whole-branch guards.
		why := ""
		if wt, ok := checkedOut[b]; ok {
			why = "checked out in " + wt
		} else if name, ok := alive[stackBase(b)]; ok {
			why = name + " is not retired and records it (or the branch it is a stack of)"
		} else {
			for _, p := range allPRs(b) {
				if strings.EqualFold(p.State, "OPEN") {
					why = fmt.Sprintf("PR #%d is open", p.Number)
					break
				}
				if held[store.PRKey(p.URL)] {
					why = fmt.Sprintf("PR #%d is held", p.Number)
					break
				}
			}
		}
		if why != "" {
			if hasLocal {
				keep(b, why)
			}
			for _, rn := range remoteNames {
				if _, ok := br.tips[rn][b]; ok {
					keep(rn+"/"+b, why)
				}
			}
			continue
		}
		if hasLocal {
			if del, why := d.judgeTip(ctx, repo, ltip, allPRs(b), days, true, true); del {
				drop(b, why)
				rmLocal = append(rmLocal, b)
			} else {
				keep(b, why)
			}
		}
		for _, rn := range remoteNames {
			tip, ok := br.tips[rn][b]
			if !ok {
				continue
			}
			name := rn + "/" + b
			switch {
			case !remoteOn:
				keep(name, "`housekeeping.remote_branches` is off")
			case !allRead:
				keep(name, "GitHub's PRs of one of the repo's remotes could not be read, so nothing is deleted on GitHub")
			default:
				if del, why := d.judgeTip(ctx, repo, tip, br.prs[rn][b], days, allComplete, false); del {
					drop(name, why)
					rmRemote[rn] = append(rmRemote[rn], branchGone{b, tip})
				} else {
					keep(name, why)
				}
			}
		}
	}

	// Remote-tracking refs of branches the remote no longer has (a merge on GitHub deleted them): what `git fetch --prune`
	// would drop, and what the old "pushed" test of a stopped run's branch reads as a push.
	staleFailed := map[string]string{}
	for _, ref := range trackingRefs {
		rest := strings.TrimPrefix(ref, "refs/remotes/")
		rn, b, _ := strings.Cut(rest, "/")
		tips, answered := br.tips[rn]
		if !answered {
			continue
		}
		if _, there := tips[b]; there {
			continue
		}
		name := rest + " (a remote-tracking ref of a branch the remote no longer has)"
		drop(name, "the remote answered and has no such branch")
		if apply {
			if _, err := git(ctx, repo, "update-ref", "-d", ref); err != nil {
				staleFailed[where(name)] = "couldn't drop it: " + firstLine(err.Error())
			}
		}
	}

	if !apply {
		return items
	}
	failed := staleFailed // item path -> why
	for _, rn := range remoteNames {
		list := rmRemote[rn]
		for i := 0; i < len(list); i += branchPushBatch {
			end := min(i+branchPushBatch, len(list))
			for b, why := range d.pushDelete(ctx, repo, rn, list[i:end]) {
				failed[where(rn+"/"+b)] = why
			}
		}
	}
	for _, b := range rmLocal {
		if _, err := git(ctx, repo, "branch", "-D", b); err != nil {
			failed[where(b)] = "couldn't delete it: " + firstLine(err.Error())
		}
	}
	for _, it := range items {
		if why, bad := failed[it.Path]; bad {
			it.Action, it.Reason = "keep", why
		}
	}
	return items
}

// pushDelete deletes remote branches in one push, each only while it still has the tip that was judged (a lease: a push to it
// in the meantime keeps it), and says which were not deleted and why. After a push that failed it asks the remote again, so
// the branches that did go are not reported as kept.
func (d *Daemon) pushDelete(ctx context.Context, repo, remote string, list []branchGone) map[string]string {
	args := []string{"push", "--no-verify", remote}
	for _, g := range list {
		args = append(args, "--force-with-lease=refs/heads/"+g.branch+":"+g.tip)
	}
	for _, g := range list {
		args = append(args, ":refs/heads/"+g.branch)
	}
	_, err := netGit(ctx, repo, 3*time.Minute, args...)
	if err == nil {
		return nil
	}
	failed := map[string]string{}
	still := map[string]bool{}
	if o, lerr := netGit(ctx, repo, 40*time.Second, "ls-remote", "--heads", remote, "refs/heads/mesh/*"); lerr == nil {
		for _, line := range strings.Split(o, "\n") {
			if _, ref, ok := strings.Cut(strings.TrimSpace(line), "\t"); ok {
				still[strings.TrimPrefix(ref, "refs/heads/")] = true
			}
		}
		for _, g := range list {
			if still[g.branch] {
				failed[g.branch] = "GitHub did not delete it: " + firstLine(err.Error())
			}
		}
		return failed
	}
	for _, g := range list {
		failed[g.branch] = "couldn't delete it on GitHub: " + firstLine(err.Error())
	}
	return failed
}

// readBranchPRs reads a remote repo's PRs (`gh pr list --state all`), the ones whose head is a mesh branch in one of the repo's
// remotes. read says the list came back; complete that it was not cut by branchPRLimit.
func (d *Daemon) readBranchPRs(ctx context.Context, repo, slug string, remotes map[string]string) ([]ghBranchPR, bool, bool) {
	args := []string{"pr", "list", "--repo", slug, "--state", "all", "--limit", fmt.Sprint(branchPRLimit),
		"--json", "number,url,state,headRefName,headRefOid,closedAt,headRepository,headRepositoryOwner"}
	out, err := d.ghPRJSONWithin(ctx, 90*time.Second, repo, args, func(ctx context.Context) ([]byte, error) {
		return d.restPRListJSON(ctx, repo, slug, "all", "", branchPRLimit, ghFields(args))
	})
	if err != nil || len(out) == 0 {
		return nil, false, false
	}
	var all []ghBranchPR
	if json.Unmarshal(out, &all) != nil {
		return nil, false, false
	}
	var by []ghBranchPR
	for _, p := range all {
		if meshBranchRE.MatchString(p.HeadRef) && headInRemotes(p.HeadOwner, p.HeadRepo, remotes) {
			by = append(by, p)
		}
	}
	return by, true, len(all) < branchPRLimit
}

// inDefaultBranch says whether every commit of the tip is in the remote's default branch as the repo last saw it
// (`origin/HEAD`, `origin/main` or `origin/master`). Only the plain test: a squash merge has a PR, and the PR test decides
// that; the costlier "merging it changes nothing" check of `branchMerged` is for a stopped run's own branch.
func inDefaultBranch(ctx context.Context, repo, tip string) bool {
	for _, ref := range []string{"refs/remotes/origin/HEAD", "refs/remotes/origin/main", "refs/remotes/origin/master"} {
		if _, err := gitRO(ctx, repo, "rev-parse", "--verify", "-q", ref); err == nil && gitIsAncestor(ctx, repo, tip, ref) {
			return true
		}
	}
	return false
}

// judgeTip says whether the commit a branch is at (locally or on a remote) may go, and why or why not. prs are the PRs of the
// branch. complete says that no PR of it is hidden from this read, which a branch with no PR needs before it goes on the
// remote; locally the default branch having all of it is enough.
func (d *Daemon) judgeTip(ctx context.Context, repo, tip string, prs []ghBranchPR, days int, complete, local bool) (bool, string) {
	inPR := func(p ghBranchPR) bool {
		if tip == p.HeadOid {
			return true
		}
		if _, err := gitRO(ctx, repo, "cat-file", "-e", p.HeadOid+"^{commit}"); err != nil {
			return false
		}
		return gitIsAncestor(ctx, repo, tip, p.HeadOid)
	}
	var closed *ghBranchPR
	for i, p := range prs {
		if !inPR(p) {
			continue
		}
		switch strings.ToUpper(p.State) {
		case "MERGED":
			return true, fmt.Sprintf("all of it is in PR #%d, which merged", p.Number)
		case "CLOSED":
			if closed == nil || p.ClosedAt.After(closed.ClosedAt) {
				closed = &prs[i]
			}
		}
	}
	if closed != nil {
		switch {
		case closed.ClosedAt.IsZero():
			return false, fmt.Sprintf("PR #%d was closed without merging, but GitHub gave no date for it: kept", closed.Number)
		case days <= 0:
			return false, fmt.Sprintf("PR #%d was closed without merging, and `housekeeping.branch_closed_pr_days` is 0: closed PRs' branches are kept for good", closed.Number)
		case d.now().Sub(closed.ClosedAt) < time.Duration(days)*24*time.Hour:
			return false, fmt.Sprintf("PR #%d was closed without merging on %s: kept until %d days after (`housekeeping.branch_closed_pr_days`)",
				closed.Number, closed.ClosedAt.Format("2006-01-02"), days)
		}
		return true, fmt.Sprintf("PR #%d was closed without merging more than %d days ago (GitHub keeps its commits on the PR page, and its Restore branch button works)", closed.Number, days)
	}
	if _, err := gitRO(ctx, repo, "cat-file", "-e", tip+"^{commit}"); err != nil {
		return false, "its commit is not in this repo (nothing to compare it with)"
	}
	if !complete && !local {
		return false, "GitHub's list of PRs was cut short, so a PR of it may be hidden: kept on GitHub"
	}
	if inDefaultBranch(ctx, repo, tip) {
		return true, "no PR of it is open, and the default branch has all of it"
	}
	return false, "it has commits that no merged PR and no default branch has: it may be the only copy"
}
