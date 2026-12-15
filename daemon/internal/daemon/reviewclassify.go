package daemon

import (
	"context"
	pathpkg "path"
	"path/filepath"
	"strings"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/reviewclass"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// classifyWorkerPRs classes the PRs a worker's `done` names (body), by PR key: the `done` pre-read
// (mesh.go) computes it outside the store write, like commitsAfterReview, and the outcome lines print
// it. It is bounded like commitsAfterReview: one briefGitHubWait budget for the whole pass, merged and
// closed recorded PRs are skipped, and a PR GitHub cannot resolve gets a Failed result (the outcome
// stays NEEDS YOU "could not classify" rather than settling unreviewed), never an absent class.
func (d *Daemon) classifyWorkerPRs(ctx context.Context, r store.Reader, self *v1.Agent, body string) map[string]reviewclass.Result {
	// A PR just opened may not be recorded yet: the named PRs are classed anyway (it is they, not the
	// recorded list, that bound the pass), so an empty recorded list is no reason to skip.
	prs, _ := r.AgentPRs(self.Id)
	recorded := map[string]*v1.PullRequest{}
	for _, p := range prs {
		recorded[prKey(p.Url)] = p
	}
	gctx, cancel := context.WithTimeout(ctx, briefGitHubWait)
	defer cancel()
	out := map[string]reviewclass.Result{}
	seen := map[string]bool{}
	for _, u := range prURLs(body) {
		k := prKey(u)
		if seen[k] {
			continue
		}
		seen[k] = true
		if p := recorded[k]; p != nil && (p.State == "merged" || p.State == "closed") {
			continue // over: its class is no news, and resolving it would only slow the `done`
		}
		pr, err := d.resolvePR(gctx, self.Repo, u)
		if err != nil || pr == nil {
			why := "could not classify"
			if err != nil {
				why += ": " + firstLine(err.Error())
			}
			out[k] = reviewclass.Result{Failed: true, Why: why}
			continue
		}
		out[prKey(pr.URL)] = d.classifyPR(gctx, r, self.Repo, pr)
		if out[prKey(pr.URL)].Failed {
			out[k] = out[prKey(pr.URL)]
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// classifyPR decides a PR head's review class from its diff (reviewclass): the changed paths at the
// merge base (both sides of a rename, via --name-status -z, which also leaves non-ASCII paths
// unquoted), and the added/removed lines of the hand-written diff (the same range reviewMaterial
// hands a reviewer, generated/lock/golden excluded). The path list is deliberately unfiltered — a
// path trigger firing on a generated file classes the PR safe-side (an extra review, never a missed
// one). A diff that cannot be read (no merge base, git failing) is Failed, never a guessed
// standard: callers fail closed on it (an outcome stays NEEDS YOU; a relay's step 1 is refused).
func (d *Daemon) classifyPR(ctx context.Context, r store.Reader, repo string, pr *prInfo) reviewclass.Result {
	failed := func(why string) reviewclass.Result {
		return reviewclass.Result{Failed: true, Why: "could not classify: " + why}
	}
	if pr == nil {
		return failed("no pull request")
	}
	if pr.Base == "" || pr.Base == pr.Head {
		return failed("no merge base is known for the PR's head")
	}
	rng := pr.Base + ".." + pr.Head
	namesOut, err := git(ctx, repo, "diff", "--name-status", "-z", "--find-renames", rng, "--", ".")
	if err != nil {
		return failed(firstLine(err.Error()))
	}
	diffOut, err := git(ctx, repo, reviewDiffArgs(rng, "-U0")...)
	if err != nil {
		return failed(firstLine(err.Error()))
	}
	// Only hunk lines are content: a file header (`--- a/x`, `+++ b/x`) sits outside every hunk, and
	// a content line beginning `++` or `--` must not be mistaken for one. Past the per-side cap the
	// rest is not scanned and the input says so (Classify adds risky): a content trigger may hide there.
	var added, removed []string
	inHunk := false
	truncated := false
	for _, l := range strings.Split(diffOut, "\n") {
		switch {
		case strings.HasPrefix(l, "@@"):
			inHunk = true
		case strings.HasPrefix(l, "diff --git"):
			inHunk = false
		case !inHunk:
		case strings.HasPrefix(l, "+"):
			if len(added) < 20000 {
				added = append(added, l[1:])
			} else {
				truncated = true
			}
		case strings.HasPrefix(l, "-"):
			if len(removed) < 20000 {
				removed = append(removed, l[1:])
			} else {
				truncated = true
			}
		}
	}
	return d.classifyDiff(r, repo, reviewclass.Input{Paths: nameStatusPaths(namesOut), Added: added, Removed: removed, Truncated: truncated})
}

// nameStatusPaths reads `git diff --name-status -z` output: NUL-separated fields, a status field
// (a letter, plus a score for a rename/copy) then one path — two for a rename or copy, old and new,
// both kept so a rename into or out of a trigger path cannot dodge it.
func nameStatusPaths(out string) []string {
	fields := strings.Split(out, "\x00")
	var paths []string
	for i := 0; i < len(fields); i++ {
		st := strings.TrimSpace(fields[i])
		if st == "" {
			continue
		}
		if strings.HasPrefix(st, "R") || strings.HasPrefix(st, "C") {
			for _, j := range []int{i + 1, i + 2} {
				if j < len(fields) && fields[j] != "" {
					paths = append(paths, fields[j])
				}
			}
			i += 2
			continue
		}
		if i+1 < len(fields) && fields[i+1] != "" {
			paths = append(paths, fields[i+1])
		}
		i++
	}
	return paths
}

// classifyDiff applies the repo's class settings to one diff. A rule scoped by `repo` (a repo's top
// path or folder name) applies only to that repo; an unscoped rule (the feed's) applies everywhere.
func (d *Daemon) classifyDiff(r store.Reader, repo string, in reviewclass.Input) reviewclass.Result {
	sec := append(d.classRules(r, "review.class.security", repo), d.classRules(r, "review.security.paths", repo)...)
	risky := append(d.classRules(r, "review.class.risky", repo), d.classRules(r, "review.risky.paths", repo)...)
	return reviewclass.Classify(in, d.strings(r, "review.class.trivial"), sec, risky, d.classForces(r, "review.class.paths"))
}

// repoRuleMatches reports whether a rule's `repo` scope covers repo: empty is every repo.
func repoRuleMatches(scope, repo string) bool {
	scope = strings.TrimSpace(scope)
	if scope == "" {
		return true
	}
	return scope == repo || scope == pathpkg.Base(repo) || scope == filepath.Base(repo)
}

// classRules reads a JSON rules leaf (`review.class.security` and friends) as the rules that apply
// to repo; a value that is not that shape matches nothing rather than everything.
func (d *Daemon) classRules(r store.Reader, key, repo string) []reviewclass.Rule {
	v, err := d.Setting(r, key)
	if err != nil {
		return nil
	}
	list, _ := v.([]any)
	var out []reviewclass.Rule
	for _, x := range list {
		m, _ := x.(map[string]any)
		glob, _ := m["glob"].(string)
		rx, _ := m["regex"].(string)
		removedOnly, _ := m["removed_only"].(bool)
		scope, _ := m["repo"].(string)
		if !repoRuleMatches(scope, repo) {
			continue
		}
		if glob != "" || rx != "" {
			out = append(out, reviewclass.Rule{Glob: strings.TrimSpace(glob), Regex: rx, RemovedOnly: removedOnly, Repo: strings.TrimSpace(scope)})
		}
	}
	return out
}

// classForces reads `review.class.paths` as class forces.
func (d *Daemon) classForces(r store.Reader, key string) []reviewclass.Force {
	v, err := d.Setting(r, key)
	if err != nil {
		return nil
	}
	list, _ := v.([]any)
	var out []reviewclass.Force
	for _, x := range list {
		m, _ := x.(map[string]any)
		glob, _ := m["glob"].(string)
		class, _ := m["class"].(string)
		if strings.TrimSpace(glob) != "" && class != "" {
			out = append(out, reviewclass.Force{Glob: strings.TrimSpace(glob), Class: strings.TrimSpace(class)})
		}
	}
	return out
}
