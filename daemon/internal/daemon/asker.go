package daemon

import (
	"context"
	"slices"
	"strings"

	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/routing"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// The asker roles (`roles.asker.*` for a lookup, `roles.understand.*` for a question that needs the code understood,
// `mesh ask --question`): what a fresh asker runs on when its ask names no tier and no model. A plain
// `mesh ask --repo` and each asker of `mesh ask --peers` take it, so a question costs the free pool first and the
// big pool only when the cheaper pools are out. Naming a tier or a model keeps the tier path (`pickIn`).

// askerChoiceNote is askerChoice with the fit note, for a spawn response.
func (d *Daemon) askerChoiceNote(ctx context.Context, r store.Reader, role, runID, repo, only, effort, what string, skip map[string]string) (kind, model, eff, note, account string, err error) {
	return d.askerChoiceInNote(ctx, r, role, runID, repo, only, effort, what, skip, lean{}, "")
}

// askerChoiceInNote is the first catalog-ranked candidate for the role (or, with `roles.<role>.kinds` pinned or a
// CLI named, the first of those CLIs) that is installed, allowed for the repo and has a model with quota left, at
// the role's effort (an effort the ask names wins). A CLI that can't take it is skipped and the reason kept, so the
// error says why none could. ln shapes the default pick instead of the run's mode and pace (a `mesh route`
// preview), a zero lean to use them.
func (d *Daemon) askerChoiceInNote(ctx context.Context, r store.Reader, role, runID, repo, only, effort, what string, skip map[string]string, ln lean, authorFamily string) (kind, model, eff, note, account string, err error) {
	w, err := d.askerWalk(ctx, r, role, runID, repo, only, effort, what, skip, ln, authorFamily)
	return w.Kind, w.Model, w.Effort, w.Note, w.Account, err
}

// askerPick is an asker role's pick and the walk that reached it: every entry tried, in order (`cli/model`), and
// why each CLI was passed over. `mesh route` shows this walk, so the preview is the pick's own code.
type askerPick struct {
	Kind, Model, Effort, Note, Account string
	Walked                             []askerStep
	Why                                []string
	Ranked                             bool          // the pick came from the catalog ranking (no `roles.<role>.kinds` pin)
	Tool                               string        // a web app's pick: its tool (`deep-research`), empty for the chat
	Level                              routing.Level // the level the walk ranked at (a web app's courier picks its model at it)
	// Wait is the free or local entry a patient walk waits for instead of a paid one ranked below it (the walk then
	// returns patientRankRefusal and no pick).
	Wait rankWait
}

// askerStep is one entry an asker walk tried.
type askerStep struct{ Kind, Model string }

func (d *Daemon) askerWalk(ctx context.Context, r store.Reader, role, runID, repo, only, effort, what string, skip map[string]string, ln lean, authorFamily string) (out askerPick, err error) {
	walk := func(k, m string) {
		out.Walked = append(out.Walked, askerStep{k, m})
	}
	if effort != "" && !validEffort(effort) {
		return out, invalid("effort %q: one of %s", effort, strings.Join(settings.Efforts, ", "))
	}
	job := routing.Job{Kind: roleCatalogKind(role), Level: roleDefaultLevel(role), AuthorFamily: authorFamily}
	if ln.tier != "" {
		job.Level = levelOfTier(ln.tier) // a research ask's named tier
	}
	web, critique := ln.web, ln.critique // a web app may take this ask (kept past leanOr, which fills a zero lean)
	askJob := offJob(role)
	if role == "understand" || role == "researcher" {
		askJob = "research"
	}
	// Ranking uses the role's true catalog kind; effort/skip use the role's own effort job.
	effortJob := roleEffortJob(role)
	ln = d.leanNow(ctx, r, d.leanOr(r, ln, runID, repo))
	mode := ln.mode
	if !job.Strength {
		job.Band = ln.band
	}
	// A pinned `roles.<role>.kinds` narrows the ranked list; naming --kind narrows it to that CLI.
	var pinKinds []string
	if only == "" && !settings.IsJudgeKind(role) && role != courierRole {
		pinKinds, _ = d.settingStrings(r, "roles."+role+".kinds")
	}
	// Ranked catalog candidates across the CLIs in play, each already filtered (installed, plan jobs,
	// acceptance rules, the Go allowlist, the repo's free rule, quota has room right now).
	var webCands []routing.Candidate
	switch {
	case web && only == "" && job.Kind == routing.Research && role == "researcher":
		webCands = d.webappCandidates(r, job.Kind, "research", repo, ln, job.Level)
	case web && only == "" && critique && role == "understand":
		webCands = d.webappCandidates(r, job.Kind, "critique", repo, ln, job.Level)
	}
	ranked, notes := d.rankedCandidatesWith(ctx, r, job, only, repo, ln, webCands)
	var why []string
	why = append(why, notes...)
	// out.Why is the walk's own reasons (a CLI or model passed over), not the catalog's skip notes before it.
	walkWhy := func(l []string) []string { return l[len(notes):] }
	var peak peakChoice
	// An ask that is given the user's connected services takes no free model, unless the user accepts training on all.
	tooFree := func(k, m string) bool { return ctx.Value(paidOnlyCtxKey{}) != nil && d.freeModel(k, m) }
	try := func(k, m, cellEffort string) (string, string, string, bool) {
		if reason := skip[k]; reason != "" {
			why = append(why, k+": "+reason)
			return "", "", "", false
		}
		if tooFree(k, m) {
			why = append(why, k+": "+m+" is free: "+freeCause(repo, servicesListed))
			return "", "", "", false
		}
		if ok, note := d.kindAvailableModel(r, k, m, repo, d.freeOffFor(r, k, repo), effortJob); !ok {
			if note == "" {
				note = "not available"
			}
			why = append(why, k+": "+note)
			return "", "", "", false
		}
		e := effort
		if e == "" {
			e = cellEffort
		}
		if e == "" {
			if e, _ = d.settingString(r, "roles."+role+"."+k+".effort"); e == "" {
				e = "medium"
			}
		}
		if d.skipForJob(r, k, m, effortJob) {
			why = append(why, k+": `models.efforts` passes "+m+" over for "+effortJob)
			return "", "", "", false
		}
		pace := d.resolvePace(r, ln.pace)
		eff2, note2 := d.jobEffortCat(ctx, r, k, m, effortJob, effort, e, cellEffort, mode)
		for _, on := range d.modelsWithQuota(r, k, eff2, []string{m}, runID, pace) { // at the effort it launches at
			if rerr := d.reserveCheck(r, runID, k, on.Account, on.Model, eff2, what, false); rerr == nil {
				if pk := d.peakOf(r, k, on.Model); pk.ok() {
					peak = peak.sooner(pk)
					continue
				}
				return on.Model, eff2, on.Account, true
			} else {
				why = append(why, k+": "+lineOf(rerr.Error()))
			}
			_ = note2
		}
		return "", "", "", false
	}
	if only != "" || len(pinKinds) == 0 {
		out.Ranked = only == ""
		// Patient pace: a free or local entry that comes back by itself, ranked above the first paid one that could
		// start, is waited for (patientRankWait), never walked past.
		if w := d.patientRankWait(r, d.resolvePace(r, ln.pace), ranked, func(c routing.Candidate) bool {
			if c.CLI == webappPickCLI {
				return false
			}
			if skip[c.CLI] != "" || tooFree(c.CLI, c.Model) {
				return true
			}
			if off, _ := d.kindFiltered(r, c.CLI, askJob); off && only == "" {
				return true
			}
			// Only lasting reasons: kindAvailableJob also says no for a CLI at its limit, the very hold waited for.
			return !d.usableCLI(c.CLI)
		}); w.ok() {
			out.Wait, out.Why = w, walkWhy(why)
			return out, patientRankRefusal(w)
		}
		for _, c := range ranked {
			walk(c.CLI, c.ID)
			if c.Waiting != "" {
				why = append(why, c.ID+" on "+c.CLI+": "+c.Waiting) // never started on: its engine can't take it now
				continue
			}
			if c.CLI == webappPickCLI {
				// A web app that ranks first takes the ask: the caller starts its courier with the site in Kind's place.
				out.Kind, out.Model, out.Effort, out.Ranked, out.Why = webappPickCLI, c.Model, c.Effort, true, walkWhy(why)
				out.Note = c.CostNote
				out.Tool, out.Level = c.Tool, job.Level
				return out, nil
			}
			if off, reason := d.kindFiltered(r, c.CLI, askJob); off && only == "" {
				// A CLI turned off for this job is skipped for a default pick (never lock out:
				// if every candidate is off, the walk below still runs it).
				if !slices.Contains(why, reason) {
					why = append(why, reason)
				}
				continue
			}
			if m, e2, acct, ok := try(c.CLI, c.ID, c.Effort); ok {
				out.Kind, out.Model, out.Effort, out.Account, out.Why = c.CLI, m, e2, acct, walkWhy(why)
				return out, nil
			}
		}
	}
	// Pinned kinds (or every candidate turned off): walk the pinned CLIs' own chains in order.
	kinds := pinKinds
	if only != "" {
		kinds = []string{only}
	}
	if len(kinds) == 0 {
		kinds = setupKinds
	}
	var lastWhy []string
	lastWhy = append(lastWhy, why...)
	for _, k := range kinds {
		if _, aerr := d.rt.adapters.Get(k); aerr != nil || !d.installed(k) {
			lastWhy = append(lastWhy, k+": not installed")
			continue
		}
		// Waiting out a peak window beats a CLI the user turned off for this job.
		if peak.ok() && only == "" && len(pinKinds) == 0 && d.kindOffFor(r, k, askJob) {
			continue
		}
		if d.cliLoggedOut(k) {
			lastWhy = append(lastWhy, k+": installed but logged out")
			continue
		}
		if reason := skip[k]; reason != "" {
			lastWhy = append(lastWhy, k+": "+reason)
			continue
		}
		d.warmOpenCodeModels(ctx, k)
		freeOff := d.freeOffFor(r, k, repo)
		kindOK, kindNote := d.kindAvailableJob(r, k, "", repo, freeOff, effortJob, "")
		if !kindOK && kindNote == "" {
			kindNote = "not available"
		}
		models, roleEffort, efforts, serr := d.roleChain(ctx, r, role, k, repo, ln)
		if serr != nil {
			lastWhy = append(lastWhy, k+": "+serr.Error())
			continue
		}
		models = d.expandChain(k, models)
		if !kindOK {
			// Its account is at its limit: the models free on their plan, a local one included, are outside that hold
			// (kindAvailableModel) and stay in the walk.
			lastWhy = append(lastWhy, k+": "+kindNote)
			var free []string // a new list: the chain may be the settings' own
			for _, m := range models {
				if d.planFree(k, m) {
					free = append(free, m)
				}
			}
			models = free
		}
		models, skipped := d.filterChain(r, k, models)
		for _, sk := range skipped {
			lastWhy = append(lastWhy, k+": "+sk)
		}
		if freeOff != "" && k == opencode.Kind {
			if models, serr = d.dropFree(repo, freeOff, models); serr != nil {
				lastWhy = append(lastWhy, k+": "+lineOf(serr.Error()))
				continue
			}
		}
		if len(models) == 0 {
			continue
		}
		e := effort
		if e == "" {
			e = roleEffort
		}
		var kept []string
		for _, m := range models {
			if !d.skipForJob(r, k, m, effortJob) {
				kept = append(kept, m)
			}
		}
		if len(kept) > 0 {
			models = kept
		}
		for _, m := range models {
			walk(k, m)
		}
		cands := d.modelsWithQuota(r, k, e, models, runID, d.resolvePace(r, ln.pace))
		if len(cands) == 0 {
			lastWhy = append(lastWhy, k+": every model of its "+role+" list is at its limit")
			continue
		}
		var rerr error
		for _, on := range cands {
			eff2, note2 := d.jobEffortCat(ctx, r, k, on.Model, effortJob, effort, e, efforts[on.Model], mode)
			if rerr = d.reserveCheck(r, runID, k, on.Account, on.Model, eff2, what, false); rerr == nil {
				if pk := d.peakOf(r, k, on.Model); pk.ok() {
					peak = peak.sooner(pk)
					continue
				}
				out.Ranked = false
				out.Kind, out.Model, out.Effort, out.Note, out.Account, out.Why = k, on.Model, eff2, note2, on.Account, walkWhy(lastWhy)
				return out, nil
			}
		}
		if rerr != nil {
			lastWhy = append(lastWhy, k+": "+lineOf(rerr.Error()))
		}
	}
	out.Why = walkWhy(lastWhy)
	if peak.ok() {
		return out, d.peakError(peak)
	}
	if only != "" {
		return out, invalid("no %s %s can start now (%s): `mesh settings --prefix roles.%s.%s.` has its models; --tier or --model names others", only, roleNoun(role), strings.Join(lastWhy, "; "), role, only)
	}
	return out, invalid("no CLI can take %s now (%s): name --tier or --model (or --kind) to choose another", roleNoun(role), strings.Join(lastWhy, "; "))
}

// roleNoun is the role's name in an error: a researcher, else an asker.
func roleNoun(role string) string {
	if role == "researcher" {
		return "a researcher"
	}
	return "an asker"
}

// modelsWithQuota are the models of the chain, in order with the first account each has quota on, with no hold on
// that account and, for agy and Go, under its quota reserve there: unlike firstFree it never lists a model that is
// held or spent everywhere. A local model whose slot a patient run waits for is passed over by every pace but patient
// (`localHeldForPatient`).
func (d *Daemon) modelsWithQuota(r store.Reader, kind, effort string, chain []string, runID, pace string) []pickOn {
	now := d.now()
	lim := d.reserveLimits(r, kind)
	goLim := d.reserveLimits(r, opencode.Kind)
	var out []pickOn
	for _, m := range chain {
		if m == "" || (kind == opencode.Kind && m == opencode.FreeFamily) || !d.goAllowed(r, m) {
			continue
		}
		if d.isLocal(kind, m) && ((pace != routing.PacePatient && d.localHeldForPatient(r, m, runID)) || d.localKeptOff(r, runID, "") != "") {
			continue // a local slot a patient run waits for goes to it first, and a run before this one in `local.order` keeps the engines
		}
		accounts := d.accountTryOrder(r, kind, m, "")
		free, on := false, ""
		for _, account := range accounts {
			if until, _, err := d.modelHoldFor(r, kind, account, m, now); err != nil || !until.IsZero() {
				continue
			}
			// The reserve is the account's own: one account at it says nothing of the others.
			if kind == "agy" && !lim.off() && d.agyModelAtReserveCached(account, m, effort, lim, false) != nil {
				continue
			}
			if goModel(kind, m) && !goLim.off() && d.goModelAtReserveCached(goHoldAccount(kind, account), m, goLim, false) != nil {
				continue
			}
			free, on = true, account
			break
		}
		if !free {
			continue
		}
		out = append(out, pickOn{m, on})
	}
	return out
}

// roleCatalogKind is the catalog kind a role ranks for.
func roleCatalogKind(role string) routing.Kind {
	switch role {
	case "understand":
		return routing.Understand
	case "researcher":
		return routing.Research
	case courierRole:
		return routing.JudgeApp // a courier uses a site, the job `judge_app` is rated for, at the light level
	default:
		if settings.IsJudgeKind(role) {
			return routing.Kind(role) // a judge ranks on its own kind
		}
		return routing.Lookup
	}
}

// roleDefaultLevel is the default catalog level for a role when no tier is named.
func roleDefaultLevel(role string) routing.Level {
	switch role {
	case "asker", "judge_classify", courierRole:
		return routing.Light
	default:
		return routing.Mid
	}
}

// roleEffortJob is the models.efforts job used by asker/understand/researcher roles: a lookup's own job,
// understand's, and research for a researcher. `research` is an alias of the first two in effortJobAliases, so
// existing effort/skip pins still apply; a judge takes the effort job of its own kind (`models.efforts` names
// `judge_rubric` and the others like any job).
func roleEffortJob(role string) string {
	if role == courierRole {
		return string(routing.JudgeApp)
	}
	if settings.IsJudgeKind(role) {
		return role
	}
	switch role {
	case "understand":
		return "understand"
	case "asker":
		return "lookup"
	}
	return "research"
}

// roleDefaultJob is the default pick/CLI job name for an asker role.
func roleDefaultJob(role string) string {
	switch role {
	case "understand":
		return "understand"
	case "researcher":
		return "research"
	case courierRole:
		return string(routing.JudgeApp)
	default:
		if settings.IsJudgeKind(role) {
			return role
		}
		return "ask"
	}
}

// routingJobForTier maps a daemon job name to a catalog job, honoring tier when given.
func routingJobForTier(job, tier string) routing.Job {
	level := routing.Mid
	if tier != "" {
		level = levelOfTier(tier)
	}
	if settings.IsJudgeKind(job) {
		if tier == "" {
			level = roleDefaultLevel(job)
		}
		return routing.Job{Kind: routing.Kind(job), Level: level}
	}
	switch job {
	case "plan":
		if tier == "" {
			level = routing.Strong
		}
		return routing.Job{Kind: routing.Plan, Level: level, Strength: true}
	case "research":
		if tier == "" {
			level = routing.Mid
		}
		return routing.Job{Kind: routing.Research, Level: level}
	case "understand":
		if tier == "" {
			level = routing.Mid
		}
		return routing.Job{Kind: routing.Understand, Level: level}
	case "review":
		if tier == "" {
			level = routing.Mid
		}
		return routing.Job{Kind: routing.Review, Level: level}
	case "ask", "asker":
		if tier == "" {
			level = routing.Light
		}
		return routing.Job{Kind: routing.Lookup, Level: level}
	case "frontend", "build_ui":
		if tier == "" {
			level = routing.Mid
		}
		return routing.Job{Kind: routing.BuildUI, Level: level}
	case "backend", "build", "worker", "trivial":
		if tier == "" {
			level = routing.Mid
		}
		return routing.Job{Kind: routing.Build, Level: level}
	}
	return routing.Job{Kind: routing.Build, Level: level}
}

// defaultKindJob is the CLI a spawn or an ask runs on when the caller names none, for one job: the first
// catalog-ranked candidate the host can run now (rankedCandidates), its band the named mode's when one is given
// (a `mesh route` preview), else the run's. When no
// candidate is runnable it never refuses: a missing CLI fails later in the adapter, a logged-out turned-off
// one is the spawn's refusal to name. A CLI turned off for the job is skipped while any other is usable.
func (d *Daemon) defaultKindJob(r store.Reader, runID, repo string, ln lean, job string) string {
	return d.defaultKindJobTier(r, runID, repo, ln, job, "")
}

func offJob(job string) string {
	switch job {
	case "understand", "researcher":
		return "research"
	case "asker":
		return "ask"
	case "build_ui", "frontend", "backend", "worker", "trivial":
		return "build" // `agents.kind_jobs` names build work once, UI or not
	case courierRole:
		return catalogKindJobs[routing.JudgeApp]
	}
	if settings.IsJudgeKind(job) {
		return catalogKindJobs[routing.Kind(job)] // "ask" for a classifier, "review" for the others
	}
	return job
}

func (d *Daemon) defaultKindJobTier(r store.Reader, runID, repo string, ln lean, job, tier string) string {
	ln = d.leanOr(r, ln, runID, repo)
	rjob := routingJobForTier(job, tier)
	off := offJob(job)
	if !rjob.Strength {
		rjob.Band = ln.band
	}
	ranked, _ := d.rankedCandidates(context.Background(), r, rjob, "", repo, ln)
	// The first entry the pick could start now: a model held on every account is passed over, so the CLI chosen is
	// the one whose best model is free, never a CLI whose top model is held (its walk would then fall to its own
	// weaker fallback before another CLI's top model).
	// Patient pace: the CLI of a free or local entry that comes back by itself, ranked above the first paid one that
	// could start, is the pick: its own pick then waits (patientChain), never a paid CLI below it.
	if w := d.patientRankWait(r, d.resolvePace(r, ln.pace), ranked, func(c routing.Candidate) bool { return d.kindOffFor(r, c.CLI, off) }); w.ok() {
		return w.cand.CLI
	}
	now := d.now()
	firstOn := ""
	for _, c := range ranked {
		if d.kindOffFor(r, c.CLI, off) || c.Waiting != "" {
			continue
		}
		if !d.modelHeldOnAll(r, c.CLI, c.ID, now).IsZero() {
			if firstOn == "" {
				firstOn = c.CLI
			}
			continue
		}
		return c.CLI
	}
	if firstOn != "" {
		return firstOn // every usable entry is held: the first one's CLI waits for its reset
	}
	if len(ranked) > 0 {
		return ranked[0].CLI // every ranked CLI is turned off: never lock the host out
	}
	for _, k := range settings.AgentKinds {
		if d.usableCLI(k) && !d.kindOffFor(r, k, off) {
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
// model id resolves to the CLI whose catalog route or live list names it (never Claude by assumption);
// a tier the catalog default CLI cannot serve moves to a CLI that can. A bare id no installed CLI names,
// or two name, is refused with kindForModel's error (as askKindFor refuses it), never silently rerouted.
func (d *Daemon) defaultKindForJob(r store.Reader, runID, repo, model, job string, tiers ...string) (string, error) {
	return d.defaultKindForJobLean(r, runID, repo, model, job, lean{}, tiers...)
}

// defaultKindForJobLean is defaultKindForJob at a lean preset (a `mesh route` preview's named mode or pace); a zero
// lean is the run's.
func (d *Daemon) defaultKindForJobLean(r store.Reader, runID, repo, model, job string, ln lean, tiers ...string) (string, error) {
	if model != "" {
		if strings.HasPrefix(model, "opencode/") || strings.HasPrefix(model, opencodeGoPrefix) {
			return opencode.Kind, nil
		}
		k, err := d.kindForModel(context.Background(), r, model)
		if err != nil {
			return "", err
		}
		return k, nil
	}
	tier := ""
	for _, t := range tiers {
		if t != "" {
			tier = t
			break
		}
	}
	kind := d.defaultKindJobTier(r, runID, repo, ln, job, tier)
	hasTiers := func(k string) bool {
		for _, t := range tiers {
			if t == "" {
				continue
			}
			if _, _, _, err := d.tierChainFor(r, k, t, catKindOfJob(job, false)); err != nil {
				return false
			}
		}
		return true
	}
	if hasTiers(kind) {
		return kind, nil
	}
	off := offJob(job)
	for _, k := range settings.AgentKinds {
		if k == kind || !d.usableCLI(k) || d.kindOffFor(r, k, off) {
			continue
		}
		if hasTiers(k) {
			return k, nil
		}
	}
	for _, k := range settings.AgentKinds {
		if k == kind || !d.installed(k) {
			continue
		}
		if hasTiers(k) {
			return k, nil
		}
	}
	return kind, nil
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
	return askerRoleAt(question, "")
}

// askerRoleAt is the role a question type picks at a tier (a profile counts by its base tier): a judge or
// courier keeps its own kind, an explicit `lookup` stays a lookup at any tier, `understand` and `critique`
// rank as understand, and a tier above `light` on a plain ask means the ask is hard, not a lookup.
// No tier, or `light`, stays a lookup. A stored role (`asker`) is already decided, so it stays a lookup:
// deriving twice from a normalized role would upgrade a plain lookup at a tier above `light`.
func askerRoleAt(question, tier string) string {
	if question == "lookup" || question == "asker" {
		return "asker"
	}
	if question == "understand" || question == courierRole || settings.IsJudgeKind(question) {
		return question
	}
	if question == "critique" || (tier != "" && levelOfTier(tier) != routing.Light) {
		return "understand"
	}
	return "asker"
}

// askerFor is what a fresh asker of an ask runs on: the role of the question when the ask names no tier and no model (its
// kind, when named, narrows the role to that CLI), else the tier path of `pick` on the kind named (Claude by
// default). A model with no kind names its CLI by an `opencode/` or `opencode-go/` prefix, or is refused, as in
// `askKind`.
func (d *Daemon) askerFor(ctx context.Context, r store.Reader, role, runID, repo, kind, tier, model, effort, what string, skip map[string]string) (k, m, e, account string, err error) {
	if tier == "" && model == "" {
		k, m, e, _, account, err = d.askerChoiceInNote(ctx, r, role, runID, repo, kind, effort, what, skip, lean{}, "")
		return k, m, e, account, err
	}
	if k, err = d.askKindFor(ctx, r, kind, model); err != nil {
		return "", "", "", "", err
	}
	if k == "" {
		k = d.defaultKindJobTier(r, runID, repo, lean{}, roleDefaultJob(role), tier)
	}
	d.warmOpenCodeModels(ctx, k)
	ln := d.leanFor(r, runID, repo)
	m, e, account, _, err = d.pickInJobNoteFor(r, repo, d.freeOffFor(r, k, repo), k, tier, model, effort, "", what, false, roleEffortJob(role), "", ln, roleCatalogKind(role))
	if pk := d.peakOf(r, k, m); err == nil && model == "" && pk.ok() {
		err = d.peakError(pk)
	}
	return k, m, e, account, err
}
