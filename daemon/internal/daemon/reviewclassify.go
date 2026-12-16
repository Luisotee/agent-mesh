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
//
// useCache serves a recorded PR's class from the cache on its row (at its recorded head) instead
// of resolving it on GitHub: read paths only (reviewWord, for the brief and `prs`), so they do not
// call GitHub per worker. The `done` pre-read passes false: it is the authority that settles, so
// it re-resolves every head fresh and rewrites the cache — a class cached at a superseded head is
// never trusted to settle a `done`.
func (d *Daemon) classifyWorkerPRs(ctx context.Context, r store.Reader, self *v1.Agent, body string, useCache bool) map[string]reviewclass.Result {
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
	askRepos := d.workerAskRepos(r, self)
	out := map[string]reviewclass.Result{}
	for _, u := range urls {
		k := prKey(u)
		if p := recorded[k]; p != nil && (p.State == "merged" || p.State == "closed") {
			continue // over: its class is no news, and resolving it would only slow the `done`
		}
		if useCache {
			if p := recorded[k]; p != nil {
				if res, ok := cachedReviewClass(p); ok {
					out[k] = res // classed at this head by an earlier pass: no GitHub read needed
					continue
				}
			}
		}
		repo := d.reviewRepoOf(gctx, r, self, askRepos, u)
		pr, err := d.resolvePR(gctx, repo, u)
		if err != nil || pr == nil {
			why := "could not classify"
			if err != nil {
				why += ": " + firstLine(err.Error())
			}
			out[k] = reviewclass.Result{Failed: true, Why: why}
			continue
		}
		res := d.classifyPR(gctx, r, repo, pr)
		out[prKey(pr.URL)] = res
		out[k] = res
		if recorded[k] != nil {
			d.cacheReviewClass(ctx, self.Id, recorded[k].Url, pr.Head, res)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// cachedReviewClass is the classification cached on a PR row by an earlier classification pass,
// trusted only while the row's head is still the head it was computed at.
func cachedReviewClass(p *v1.PullRequest) (reviewclass.Result, bool) {
	if p == nil || p.ReviewClassHead == "" || p.Head == "" || p.Head != p.ReviewClassHead {
		return reviewclass.Result{}, false
	}
	return reviewclass.Result{Class: p.ReviewClass, Classes: p.ReviewClasses, Why: p.ReviewClassWhy, Lockfile: p.ReviewClassLockfile}, true
}

// cacheReviewClass stores a fresh classification on the PR's recorded row, at the head it was
// computed at, so a later read (the brief, `prs`) does not resolve the PR on GitHub again. It
// runs in its own write: every caller of classifyWorkerPRs is outside a store write (the `done`
// pre-read, a read handler). Best effort: a failed cache never fails the classification, and a
// Failed result is never cached (a transient unreadable diff must not pin NEEDS YOU at this head).
func (d *Daemon) cacheReviewClass(ctx context.Context, agentID, url, head string, res reviewclass.Result) {
	if d.store == nil || head == "" || res.Failed {
		return
	}
	_ = d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		prs, err := tx.AgentPRs(agentID)
		if err != nil {
			return err
		}
		for _, p := range prs {
			if prKey(p.Url) != prKey(url) {
				continue
			}
			p.ReviewClasses = res.Classes
			p.ReviewClass = res.Class
			p.ReviewClassWhy = res.Why
			p.ReviewClassHead = head
			p.ReviewClassFailed = false
			p.ReviewClassLockfile = res.Lockfile
			// p.Head is deliberately not written: HandFiles/Checks on the row are measures of
			// that head, and moving Head alone would keep this head's size for the new one.
			// The cache is keyed on ReviewClassHead; the next refreshPRs sets Head itself.
			return tx.PutAgentPR(p)
		}
		return nil
	})
}

// classifyPR decides a PR head's review class from its diff (reviewclass): the changed paths at the
// merge base (both sides of a rename, via --name-status -z, which also leaves non-ASCII paths
// unquoted), and the added/removed lines of the hand-written diff (the same range reviewMaterial
// hands a reviewer, generated/lock/golden excluded) plus the content of every changed file under a
// generated-code path the gates do not regenerate (scanGeneratedPath: hand-written shipped code
// under a generated name — never trivial, scanned).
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
	paths, scannedGen := nameStatusPaths(namesOut)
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
	if len(scannedGen) > 0 {
		// A changed file under a generated-code path the gates do not regenerate is hand-written
		// shipped code the hand-written diff above excludes: scan its content too, or a trigger
		// there would never fire.
		genOut, err := literalPathDiff(ctx, repo, rng, "-U0", scannedGen)
		if err != nil {
			return failed(firstLine(err.Error()))
		}
		scanDiff(genOut)
	}
	return d.classifyDiff(r, repo, reviewclass.Input{Paths: paths, Added: added, Removed: removed, Truncated: truncated, ScannedGenerated: len(scannedGen) > 0})
}

// nameStatusPaths reads `git diff --name-status -z` output: NUL-separated fields, a status field
// (a letter, plus a score for a rename/copy) then one path — two for a rename or copy, old and new,
// both kept so a rename into or out of a trigger path cannot dodge it. It also returns the
// destination paths the classifier and the reviewer material must scan (scanGeneratedPath): a
// change under a generated-code path the gates do not regenerate is hand-written shipped code
// until proven otherwise — never trivial, and its content is scanned and handed to the reviewer.
func nameStatusPaths(out string) (paths, scannedGen []string) {
	fields := strings.Split(out, "\x00")
	scan := func(st, p string) {
		if scanGeneratedPath(st, p) {
			scannedGen = append(scannedGen, p)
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
			if i+2 < len(fields) {
				scan(st, fields[i+2]) // the destination: where the content now lives
			}
			i += 2
			continue
		}
		if i+1 < len(fields) && fields[i+1] != "" {
			paths = append(paths, fields[i+1])
			scan(st, fields[i+1])
		}
		i++
	}
	return paths, scannedGen
}

// scanGeneratedPath reports whether a changed file's content must be scanned and reviewed even
// though it sits under a generated-code path: every **/*.gen.go outside the gen folders (no gate
// regenerates those, whatever the status — added, copied, renamed or merely modified), and a
// file added, copied or renamed under a gen folder (a plain modification there is a regeneration
// the gates check, so it stays out).
func scanGeneratedPath(status, p string) bool {
	if p == "" {
		return false
	}
	inFolder := matchAnyGlob(generatedFolderGlobs, p)
	switch {
	case strings.HasPrefix(status, "A"), strings.HasPrefix(status, "C"), strings.HasPrefix(status, "R"):
		return inFolder || matchAnyGlob(generatedCodeGlobs, p)
	default:
		return !inFolder && matchAnyGlob(generatedCodeGlobs, p)
	}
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
