package daemon

import (
	"context"
	"strings"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/reviewclass"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// classifyWorkerPRs classes each of a worker's recorded PRs from its diff, by PR key: the `done`
// pre-read (mesh.go) computes it outside the store write, like commitsAfterReview, and the outcome
// lines print it. A PR GitHub cannot resolve is absent (no class: only an existing security
// review then makes one required).
func (d *Daemon) classifyWorkerPRs(ctx context.Context, r store.Reader, self *v1.Agent) map[string]reviewclass.Result {
	prs, err := r.AgentPRs(self.Id)
	if err != nil || len(prs) == 0 {
		return nil
	}
	out := map[string]reviewclass.Result{}
	for _, p := range prs {
		if pr, err := d.resolvePR(ctx, self.Repo, p.Url); err == nil && pr != nil {
			out[prKey(p.Url)] = d.classifyPR(ctx, r, self.Repo, pr)
		}
	}
	return out
}

// classifyPR decides a PR head's review class from its diff (reviewclass): the full changed-path
// list at the merge base, and the added/removed lines of the hand-written diff (the same range
// reviewMaterial hands a reviewer, generated/lock/golden excluded). The path list is deliberately
// unfiltered — a path trigger firing on a generated file classes the PR safe-side (an extra review,
// never a missed one), and a lockfile-only PR stays trivial by the feed's globs. An unknown merge
// base is standard: never trivial, never security on a guess.
func (d *Daemon) classifyPR(ctx context.Context, r store.Reader, repo string, pr *prInfo) reviewclass.Result {
	standard := reviewclass.Result{Class: reviewclass.Standard, Classes: []string{reviewclass.Standard}, Why: "no trivial, security or risky trigger matched"}
	if pr == nil || pr.Base == "" || pr.Base == pr.Head {
		return standard
	}
	rng := pr.Base + ".." + pr.Head
	namesOut, err := git(ctx, repo, "diff", "--name-only", rng, "--", ".")
	if err != nil {
		return standard
	}
	diffOut, err := git(ctx, repo, reviewDiffArgs(rng, "-U0")...)
	if err != nil {
		return standard
	}
	// Only hunk lines are content: a file header (`--- a/x`, `+++ b/x`) sits outside every hunk, and
	// a content line beginning `++` or `--` must not be mistaken for one.
	var added, removed []string
	inHunk := false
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
			}
		case strings.HasPrefix(l, "-"):
			if len(removed) < 20000 {
				removed = append(removed, l[1:])
			}
		}
	}
	return d.classifyDiff(r, reviewclass.Input{Paths: lines(namesOut), Added: added, Removed: removed})
}

// classifyDiff applies the repo's class settings to one diff.
func (d *Daemon) classifyDiff(r store.Reader, in reviewclass.Input) reviewclass.Result {
	sec := append(d.classRules(r, "review.class.security"), d.classRules(r, "review.security.paths")...)
	risky := append(d.classRules(r, "review.class.risky"), d.classRules(r, "review.risky.paths")...)
	return reviewclass.Classify(in, d.strings(r, "review.class.trivial"), sec, risky, d.classForces(r, "review.class.paths"))
}

// classRules reads a JSON rules leaf (`review.class.security` and friends) as rules; a value
// that is not that shape matches nothing rather than everything.
func (d *Daemon) classRules(r store.Reader, key string) []reviewclass.Rule {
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
		if glob != "" || rx != "" {
			out = append(out, reviewclass.Rule{Glob: strings.TrimSpace(glob), Regex: rx, RemovedOnly: removedOnly})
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
