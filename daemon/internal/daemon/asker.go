package daemon

import (
	"context"
	"strings"

	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// The asker roles (`roles.asker.*` for a lookup, `roles.understand.*` for a question that needs the code understood,
// `mesh ask --question`): what a fresh asker runs on when its ask names no tier and no model. A plain
// `mesh ask --repo` and each asker of `mesh ask --peers` take it, so a question costs the free pool first and the
// big pool only when the cheaper pools are out. Naming a tier or a model keeps the tier path (`pickIn`).

// askerChoice is askerChoiceIn under the run's or repo's mode.
func (d *Daemon) askerChoice(ctx context.Context, r store.Reader, role, runID, repo, only, effort, what string, skip map[string]string) (kind, model, eff string, err error) {
	return d.askerChoiceIn(ctx, r, role, runID, repo, only, effort, what, skip, "")
}

// askerChoiceIn is the first CLI of `roles.<role>.kinds` (or the one named) that is installed, allowed for the repo
// and has a model of its list with quota left, at the role's effort (an effort the ask names wins). A CLI that can't
// take it is skipped and the reason kept, so the error says why none could. modeOverride shapes the default pick
// instead of the run's mode (a `mesh route` preview), "" to use it.
// askerChoiceIn is askerChoiceInNote without the fit note (most callers).
func (d *Daemon) askerChoiceIn(ctx context.Context, r store.Reader, role, runID, repo, only, effort, what string, skip map[string]string, modeOverride string) (kind, model, eff string, err error) {
	k, m, e, _, _, err := d.askerChoiceInNote(ctx, r, role, runID, repo, only, effort, what, skip, modeOverride)
	return k, m, e, err
}

// askerChoiceNote is askerChoice with the fit note, for a spawn response.
func (d *Daemon) askerChoiceNote(ctx context.Context, r store.Reader, role, runID, repo, only, effort, what string, skip map[string]string) (kind, model, eff, note, account string, err error) {
	return d.askerChoiceInNote(ctx, r, role, runID, repo, only, effort, what, skip, "")
}

func (d *Daemon) askerChoiceInNote(ctx context.Context, r store.Reader, role, runID, repo, only, effort, what string, skip map[string]string, modeOverride string) (kind, model, eff, note, account string, err error) {
	kinds := []string{only}
	lean := modeOverride
	if lean == "" {
		lean = leanOf(d.modeFor(r, runID, repo))
	}
	// The job this default pick is for, for `agents.kind_jobs`/plan-variant jobs: a lookup asks, a question
	// that needs the code understood researches.
	askJob := "ask"
	if role == "understand" || role == "researcher" {
		askJob = "research"
	}
	if only == "" {
		if kinds, err = d.settingStrings(r, "roles."+role+".kinds"); err != nil {
			return "", "", "", "", "", err
		}
		// The mode (mode.go) shapes the role's default pick only: a named --kind is its own.
		if lean == modeBudget {
			kinds = budgetKinds(role, kinds)
		}
		// Everyone-safe base: when none of the role's listed kinds is installed and not known logged out (the
		// maintainers' chains may name only OpenCode), fall back to the other usable kinds in setupKinds order
		// rather than fail every default ask. A listed kind that is installed but at quota keeps today's
		// behaviour. The reason is kept for the failure text below.
		noneUsable := true
		for _, k := range kinds {
			if d.usableCLI(k) {
				noneUsable = false
				break
			}
		}
		if noneUsable {
			have := map[string]bool{}
			for _, k := range kinds {
				have[k] = true
			}
			for _, k := range setupKinds {
				if !have[k] {
					kinds = append(kinds, k)
				}
			}
		}
		// `agents.kinds_off` and plan jobs (`agents.kind_jobs`/variant) turn CLIs off for a default pick;
		// naming one with --kind still runs it, and turning every CLI off falls back to the role's list
		// rather than locking the host out. The fallback also holds when the kept list names only CLIs
		// this host lacks and the turned-off one is the only installed CLI: the loop below then skips the
		// missing ones and runs it.
		var kept []string
		for _, k := range kinds {
			if !d.kindOffFor(r, k, askJob) {
				kept = append(kept, k)
			}
		}
		if len(kept) > 0 {
			anyUsable := false
			for _, k := range kept {
				if d.usableCLI(k) {
					anyUsable = true
					break
				}
			}
			if anyUsable {
				kinds = kept
			}
		}
	}
	if effort != "" && !validEffort(effort) {
		return "", "", "", "", "", invalid("effort %q: one of %s", effort, strings.Join(settings.Efforts, ", "))
	}
	var why []string
	for _, k := range kinds {
		if _, aerr := d.rt.adapters.Get(k); aerr != nil || !d.installed(k) {
			why = append(why, k+": not installed")
			continue
		}
		if d.cliLoggedOut(k) {
			why = append(why, k+": installed but logged out")
			continue
		}
		if reason := skip[k]; reason != "" {
			why = append(why, k+": "+reason)
			continue
		}
		d.warmOpenCodeModels(ctx, k)
		freeOff := d.freeOffFor(r, k, repo)
		if ok, note := d.kindAvailableJob(r, k, "", repo, freeOff, "research"); !ok {
			if note == "" {
				note = "not available"
			}
			why = append(why, k+": "+note)
			continue
		}
		models, serr := d.settingStrings(r, "roles."+role+"."+k+".model")
		if serr != nil {
			why = append(why, k+": "+serr.Error())
			continue
		}
		models = d.expandChain(k, models)
		models, skipped := d.filterChain(r, k, models)
		for _, s := range skipped {
			why = append(why, k+": "+s)
		}
		if freeOff != "" && k == opencode.Kind {
			if models, serr = d.dropFree(repo, freeOff, models); serr != nil {
				why = append(why, k+": "+lineOf(serr.Error()))
				continue
			}
		}
		if len(models) == 0 {
			if len(skipped) == 0 {
				why = append(why, k+": no model of its "+role+" list is left")
			}
			continue
		}
		e := effort
		if e == "" {
			if e, serr = d.settingString(r, "roles."+role+"."+k+".effort"); serr != nil {
				why = append(why, k+": "+serr.Error())
				continue
			}
		}
		// A model the effort map passes over for research is skipped while another of the list is not.
		var kept []string
		for _, m := range models {
			if !d.skipForJob(r, k, m, "research") {
				kept = append(kept, m)
			}
		}
		if len(kept) > 0 {
			models = kept
		}
		cands := d.modelsWithQuota(r, k, e, models)
		if len(cands) == 0 {
			why = append(why, k+": every model of its "+role+" list is at its limit")
			continue
		}
		var rerr error
		for _, on := range cands {
			// The effort is the picked model's for research (a named effort wins, else the map's, else the role's).
			eff, note := d.jobEffort(ctx, r, k, on.Model, "research", effort, e)
			if rerr = d.reserveCheck(r, runID, k, on.Model, eff, what, false); rerr == nil {
				return k, on.Model, eff, note, on.Account, nil
			}
		}
		why = append(why, k+": "+lineOf(rerr.Error()))
	}
	if only != "" {
		return "", "", "", "", "", invalid("no %s %s can start now (%s): `mesh settings --prefix roles.%s.%s.` has its models; --tier or --model names others", only, roleNoun(role), strings.Join(why, "; "), role, only)
	}
	budget := ""
	if lean == modeBudget {
		budget = " in budget mode (`mesh mode`)"
	}
	return "", "", "", "", "", invalid("no CLI of `roles.%s.kinds` can take %s now%s (%s): name --tier or --model (or --kind) to choose another", role, roleNoun(role), budget, strings.Join(why, "; "))
}

// roleNoun is the role's name in an error: a researcher, else an asker.
func roleNoun(role string) string {
	if role == "researcher" {
		return "a researcher"
	}
	return "an asker"
}

// modelsWithQuota are the models of the chain, in order with the first account each has quota on, with no hold on
// that account and, for agy, under its quota reserve: unlike firstFree it never lists a model that is held or spent
// everywhere.
func (d *Daemon) modelsWithQuota(r store.Reader, kind, effort string, chain []string) []pickOn {
	now := d.now()
	lim := d.reserveLimits(r, kind)
	var out []pickOn
	for _, m := range chain {
		if m == "" || (kind == opencode.Kind && m == opencode.FreeFamily) || !d.goAllowed(r, m) {
			continue
		}
		free, on := false, ""
		for _, account := range d.accountTryOrder(r, kind, m, "") {
			if until, _, err := d.modelHoldFor(r, kind, account, m, now); err == nil && until.IsZero() {
				free, on = true, account
				break
			}
		}
		if !free {
			continue
		}
		if kind == "agy" && !lim.off() && d.agyModelAtReserveCached(m, effort, lim, false) != nil {
			continue
		}
		if goModel(kind, m) && !lim.off() && d.goModelAtReserveCached(m, lim, false) != nil {
			continue
		}
		out = append(out, pickOn{m, on})
	}
	return out
}

// defaultKindJob is the CLI a spawn or an ask runs on when the caller names none, for one job (`plan`,
// `build`, `review`, `ask`, `research`): the cheap paid pool in budget mode, else the big pool when
// usable, with the mode already resolved for a `mesh route --mode` preview ("" uses the run's or repo's).
// A CLI that is not installed, or is known logged out, falls to the first CLI that is (a missing CLI never
// starts; a logged-out one is only the last resort, where the spawn's refusal names its login). It never
// refuses: a host with no CLI fails later, in the adapter, saying what is missing. A CLI whose plan variant (or
// `agents.kind_jobs`) does not allow the job is skipped, with the same never-lock-out fallback. A
// plan-phase spawn asks for `plan`, so a plan-only CLI (agy with OpenCode Go) can be picked to lead even
// though it may not build.
func (d *Daemon) defaultKindJob(r store.Reader, runID, repo, mode, job string) string {
	lean := leanOf(mode, "")
	if mode == "" {
		runMode, _ := d.modeFor(r, runID, repo)
		lean = leanOf(runMode, "")
	}
	pref := []string{"claude"}
	if lean == modeBudget {
		pref = []string{opencode.Kind, "claude"}
	}
	// `agents.kinds_off` and plan jobs for this job are skipped here; when every usable CLI is turned
	// off the fallback below still returns one, rather than locking the host out.
	for _, k := range pref {
		if d.usableCLI(k) && !d.kindOffFor(r, k, job) {
			return k
		}
	}
	for _, k := range settings.AgentKinds {
		if d.usableCLI(k) && !d.kindOffFor(r, k, job) {
			return k
		}
	}
	for _, k := range pref {
		if d.installed(k) {
			return k
		}
	}
	for _, k := range settings.AgentKinds {
		if d.installed(k) {
			return k
		}
	}
	return "claude"
}

// defaultKindForJob is defaultKindJob for a spawn that may name a model or a tier, for one job: a bare
// model id (or a tier the default kind does not have, Claude's `top`) keeps the CLI it names instead of
// failing on the mode's default, and the tier fallback walk skips a CLI not allowed for the job.
func (d *Daemon) defaultKindForJob(r store.Reader, runID, repo, model, job string, tiers ...string) string {
	kind := d.defaultKindJob(r, runID, repo, "", job)
	if model != "" && !strings.HasPrefix(model, opencodeGoPrefix) {
		if strings.HasPrefix(model, "opencode/") {
			return opencode.Kind
		}
		return "claude"
	}
	hasTiers := func(k string) bool {
		for _, tier := range tiers {
			if tier == "" {
				continue
			}
			if _, _, err := d.tierChain(r, k, tier); err != nil {
				return false
			}
		}
		return true
	}
	if hasTiers(kind) {
		return kind
	}
	for _, k := range settings.AgentKinds {
		if k == kind || !d.usableCLI(k) || d.kindOffFor(r, k, job) {
			continue
		}
		if hasTiers(k) {
			return k
		}
	}
	// Every usable CLI with the tier is turned off (or logged out): run one rather than the default kind,
	// which lacks the tier (never lock the host out; the rules still filter its models at the pick).
	for _, k := range settings.AgentKinds {
		if k == kind || !d.installed(k) {
			continue
		}
		if hasTiers(k) {
			return k
		}
	}
	return kind
}

// spawnJobOf is the job a spawn's default pick is for, by the spawn's role name (`roleEnvName`): a root
// (`root`) or a plan-phase spawn plans (`plan`), a researcher researches (`research`), any other builds.
func spawnJobOf(role string, plan bool) string {
	switch {
	case role == "researcher":
		return "research"
	case role == "root" || plan:
		return "plan"
	}
	return "build"
}

// askerRole is the role a question type picks: `asker` for a lookup (the default), `understand`.
func askerRole(question string) string {
	if question == "understand" {
		return "understand"
	}
	return "asker"
}

// askerFor is what a fresh asker of an ask runs on: the role of the question when the ask names no tier and no model (its
// kind, when named, narrows the role to that CLI), else the tier path of `pick` on the kind named (Claude by
// default). A model with no kind names its CLI by an `opencode/` or `opencode-go/` prefix, or is refused, as in
// `askKind`.
func (d *Daemon) askerFor(ctx context.Context, r store.Reader, role, runID, repo, kind, tier, model, effort, what string, skip map[string]string) (k, m, e string, err error) {
	if tier == "" && model == "" {
		return d.askerChoice(ctx, r, role, runID, repo, kind, effort, what, skip)
	}
	if k, err = askKind(kind, model); err != nil {
		return "", "", "", err
	}
	if k == "" {
		job := "ask"
		if role == "understand" || role == "researcher" {
			job = "research"
		}
		k = d.defaultKindJob(r, runID, repo, "", job)
	}
	d.warmOpenCodeModels(ctx, k)
	m, e, err = d.pickInJob(r, repo, d.freeOffFor(r, k, repo), k, tier, model, effort, "", what, false, "research")
	return k, m, e, err
}
