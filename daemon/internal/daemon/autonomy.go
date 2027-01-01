package daemon

import (
	"fmt"
	"path/filepath"
	"strings"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// The user's autonomy settings (docs/apps.md, "Autonomy per project"), as lines of the root's brief. A repo in no list is
// handled as before. The brief always says where the user stands: with no brake set, that nothing is held for them.

func (d *Daemon) strings(r store.Reader, key string) []string {
	v, err := d.Setting(r, key)
	if err != nil {
		return nil
	}
	list, _ := v.([]any)
	var out []string
	for _, e := range list {
		if s, ok := e.(string); ok && strings.TrimSpace(s) != "" {
			out = append(out, strings.TrimSpace(s))
		}
	}
	return out
}

// runAutonomyBrief says what the user set for this run alone (`StartRun`'s autonomy): it replaces the settings' repo
// lists for every repo of the run, and its ask-before list is added to the settings'.
func runAutonomyBrief(a *v1.RunAutonomy, ask []string) []string {
	var out []string
	switch {
	case a.UserApprovesPlans:
		out = append(out, "this run: the user approves its plans and merges its PRs: don't `mesh approve` a plan (the user sees each worker's plan in their app and approves it there: leave it waiting, don't relay it; go on with the rest of the run meanwhile), and never merge a PR")
	case a.UserMerges:
		out = append(out, "this run: the user merges its PRs: never merge one; tell the user when it is ready")
	default:
		out = append(out, "this run: the user set no brake on plans or merges here; the repos' settings do not apply to it")
	}
	if len(ask) > 0 {
		out = append(out, "ask the user before: "+strings.Join(ask, "; "))
	}
	return append([]string{"the user's autonomy for this run (set when it started; it replaces `repos.user_approves_plans` and `repos.user_merges` here, and `autonomy.ask_before` still applies):"}, out...)
}

// noBrakes is the brief's line for a run on which the user set no brake.
const noBrakes = "the user set no brakes: their request is the go, and every decision that is not one of the user's five (`mesh protocol what-waits-for-the-user`) is yours. " +
	"A line in a note of this run that says you wait for them is out of date"

// proposeFirst reports whether the lead proposes the work and waits for the user's go before it starts any
// (`autonomy.propose_first`).
func (d *Daemon) proposeFirst(r store.Reader) bool {
	v, err := d.Setting(r, "autonomy.propose_first")
	on, _ := v.(bool)
	return err == nil && on
}

// autonomyBrief is autonomyLines, with what holds for the start of work, or the line that nothing is held.
func (d *Daemon) autonomyBrief(r store.Reader, run *v1.Run) []string {
	out := d.autonomyLines(r, run)
	if d.proposeFirst(r) {
		return append(out, "`autonomy.propose_first` is on: propose the work in your chat reply, then ask for the user's go (`mesh send user --type question --only brake`), and wait for it before you start any")
	}
	if len(out) == 0 {
		out = append(out, noBrakes)
	}
	return out
}

// autonomyLines says, for each repo the user listed, what the root may not do, and what to ask before. A run started
// with its own autonomy (run.Autonomy) gets that for all its repos instead of the repo lists.
func (d *Daemon) autonomyLines(r store.Reader, run *v1.Run) []string {
	approves := d.strings(r, "repos.user_approves_plans")
	merges := d.strings(r, "repos.user_merges")
	ask := d.strings(r, "autonomy.ask_before")
	if run != nil && run.Autonomy != nil {
		seen := map[string]bool{}
		var all []string
		for _, e := range append(ask, run.Autonomy.AskBefore...) {
			if e = strings.TrimSpace(e); e != "" && !seen[e] {
				seen[e] = true
				all = append(all, e)
			}
		}
		if !run.Autonomy.KeepRepoLists {
			return runAutonomyBrief(run.Autonomy, all)
		}
		ask = all // the repo lists below, with this run's lines added
	}
	var out []string
	listed := map[string]bool{}
	for _, repo := range approves {
		listed[filepath.Clean(repo)] = true
		out = append(out, fmt.Sprintf("repo %s: the user approves its plans and merges its PRs: don't `mesh approve` a plan there (the user sees each worker's plan in their app and approves it there: leave it waiting, don't relay it; go on with the rest of the run meanwhile), and never merge its PRs", repo))
	}
	for _, repo := range merges {
		if !listed[filepath.Clean(repo)] {
			out = append(out, fmt.Sprintf("repo %s: the user merges its PRs: never merge one; tell the user when it is ready", repo))
		}
	}
	if len(ask) > 0 {
		out = append(out, "ask the user before: "+strings.Join(ask, "; "))
	}
	if len(out) > 0 {
		out = append([]string{"the user's autonomy settings (`mesh settings`, keys `repos.user_approves_plans`, `repos.user_merges`, `autonomy.ask_before`); a repo not listed is yours as before:"}, out...)
	}
	return out
}

// inRepoList reports whether repo is in list: an entry is a path (a leading ~ is the daemon's home), or a bare name
// of a repo's folder.
func inRepoList(list []string, repo string) bool {
	if repo == "" {
		return false
	}
	for _, e := range list {
		e = strings.TrimSpace(e)
		if e == "" {
			continue
		}
		if sameDir(expandHome(e), repo) || filepath.Clean(e) == filepath.Base(repo) {
			return true
		}
	}
	return false
}

// userApprovesPlans reports whether the user, not the root, approves the plans for repo in this run: the run's own
// autonomy when it has one (and doesn't keep the repo lists), else `repos.user_approves_plans`. The rule the root's
// brief states (autonomyBrief prints the same lists, line by line).
func (d *Daemon) userApprovesPlans(r store.Reader, run *v1.Run, repo string) bool {
	if run != nil && run.Autonomy != nil && !run.Autonomy.KeepRepoLists {
		return run.Autonomy.UserApprovesPlans
	}
	return inRepoList(d.strings(r, "repos.user_approves_plans"), repo)
}

// userMerges reports whether the user merges the PRs for repo in this run (approving plans implies it).
func (d *Daemon) userMerges(r store.Reader, run *v1.Run, repo string) bool {
	if run != nil && run.Autonomy != nil && !run.Autonomy.KeepRepoLists {
		return run.Autonomy.UserMerges || run.Autonomy.UserApprovesPlans
	}
	return inRepoList(d.strings(r, "repos.user_merges"), repo) || inRepoList(d.strings(r, "repos.user_approves_plans"), repo)
}
