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

// classifyWorkerPRs classes every PR a `done`'s outcome lines will speak of, by PR key: the ones it
// names (body), the ones the worker asked rounds on (reviewOutcomes' prOrder), and its recorded open
// PRs — a security-classed PR must not slip its requirement by going unnamed. The `done` pre-read
// (mesh.go) computes it outside the store write, like commitsAfterReview, and the outcome lines print
// it. It is bounded like commitsAfterReview: one briefGitHubWait budget for the whole pass, merged and
// closed recorded PRs are skipped, and a PR GitHub cannot resolve (or the budget runs out on) gets a
// Failed result (the outcome stays NEEDS YOU "could not classify" rather than settling unreviewed),
// never an absent class. A PR just opened may not be recorded yet: the named ones are classed anyway.
func (d *Daemon) classifyWorkerPRs(ctx context.Context, r store.Reader, self *v1.Agent, body string) map[string]reviewclass.Result {
	prs, _ := r.AgentPRs(self.Id)
	recorded := map[string]*v1.PullRequest{}
	for _, p := range prs {
		recorded[prKey(p.Url)] = p
	}
	var urls []string
	seen := map[string]bool{}
	add := func(u string) {
		if u == "" || seen[prKey(u)] {
			return
		}
		seen[prKey(u)] = true
		urls = append(urls, u)
	}
	for _, u := range prURLs(body) { // named first: they are what the `done` is about
		add(u)
	}
	if asks, err := r.RunAsks(self.RunId); err == nil {
		for _, a := range asks {
			if a.Kind == v1.AskKind_ASK_KIND_REVIEW && a.CallerId == self.Id && a.Pr != "" {
				add(a.Pr)
			}
		}
	}
	for _, p := range prs {
		if p.State != "merged" && p.State != "closed" {
			add(p.Url)
		}
	}
	gctx, cancel := context.WithTimeout(ctx, briefGitHubWait)
	defer cancel()
	out := map[string]reviewclass.Result{}
	for _, u := range urls {
		k := prKey(u)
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
		res := d.classifyPR(gctx, r, self.Repo, pr)
		out[prKey(pr.URL)] = res
		out[k] = res
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// classifyPR decides a PR head's review class from its diff (reviewclass): the changed paths at the
// merge base (both sides of a rename, via --name-status -z, which also leaves non-ASCII paths
// unquoted), and the added/removed lines of the hand-written diff (the same range reviewMaterial
// hands a reviewer, generated/lock/golden excluded) plus the content of any file added under a
// generated-code path (hand-written shipped code under a generated name: never trivial, scanned).
// The path list is deliberately unfiltered — a path trigger firing on a generated file classes the
// PR safe-side (an extra review, never a missed one). A diff that cannot be read (no merge base,
// git failing) is Failed, never a guessed standard: callers fail closed on it (an outcome stays
// NEEDS YOU; a relay's step 1 is refused).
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
	paths, addedGen := nameStatusPaths(namesOut)
	diffOut, err := git(ctx, repo, reviewDiffArgs(rng, "-U0")...)
	if err != nil {
		return failed(firstLine(err.Error()))
	}
	// Only hunk lines are content: a file header (`--- a/x`, `+++ b/x`) sits outside every hunk, and
	// a content line beginning `++` or `--` must not be mistaken for one. Past the per-side cap the
	// rest is not scanned and the input says so (Classify adds risky): a content trigger may hide there.
	var added, removed []string
	truncated := false
	scanDiff := func(out string) {
		inHunk := false
		for _, l := range strings.Split(out, "\n") {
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
	}
	scanDiff(diffOut)
	if len(addedGen) > 0 {
		// A file added under a generated-code path is hand-written shipped code the hand-written
		// diff above excludes: scan its content too, or a trigger there would never fire.
		args := []string{"diff", "-U0", rng, "--"}
		for _, p := range addedGen {
			args = append(args, ":(literal)"+p)
		}
		genOut, err := git(ctx, repo, args...)
		if err != nil {
			return failed(firstLine(err.Error()))
		}
		scanDiff(genOut)
	}
	return d.classifyDiff(r, repo, reviewclass.Input{Paths: paths, Added: added, Removed: removed, Truncated: truncated, AddedGenerated: len(addedGen) > 0})
}

// nameStatusPaths reads `git diff --name-status -z` output: NUL-separated fields, a status field
// (a letter, plus a score for a rename/copy) then one path — two for a rename or copy, old and new,
// both kept so a rename into or out of a trigger path cannot dodge it. It also returns the paths of
// files added (status A, or a copy's destination) under a generated-code path: those are new
// hand-written code under a generated name, never trivial, and classifyPR scans their content.
func nameStatusPaths(out string) (paths, addedGen []string) {
	fields := strings.Split(out, "\x00")
	added := func(st, p string) {
		if p == "" {
			return
		}
		if (strings.HasPrefix(st, "A") || strings.HasPrefix(st, "C")) && matchAnyGlob(generatedCodeGlobs, p) {
			addedGen = append(addedGen, p)
		}
	}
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
			if strings.HasPrefix(st, "C") && i+2 < len(fields) {
				added(st, fields[i+2])
			}
			i += 2
			continue
		}
		if i+1 < len(fields) && fields[i+1] != "" {
			paths = append(paths, fields[i+1])
			added(st, fields[i+1])
		}
		i++
	}
	return paths, addedGen
}

// matchAnyGlob reports whether p matches any of globs (reviewclass.Match).
func matchAnyGlob(globs []string, p string) bool {
	for _, g := range globs {
		if reviewclass.Match(g, p) {
			return true
		}
	}
	return false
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
