package daemon

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/routing"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// catalogJobs are the job names `mesh route` previews from the model catalog (the eight kinds of work).
var catalogJobs = func() map[string]bool {
	m := map[string]bool{}
	for _, k := range settings.CatalogKinds {
		m[k] = true
	}
	return m
}()

// routeJobs are the jobs `mesh route` previews: the choices a caller would otherwise ask the daemon for. The asker
// and understand roles, a reviewer slot, and a builder by tier, with the frontend and backend shorthands the mode
// guidance uses.
var routeJobs = map[string]bool{"asker": true, "understand": true, "researcher": true, "reviewer": true, "worker": true, "frontend": true, "backend": true, "plan": true}

// RouteModel (`mesh route`) reports the model a job would run on now, without spawning: it calls the same
// resolvers the spawn would (`askerWalk`, `pickReviewers`, `pickInJobNoteFor`, `tierChainForBand`), so preview and spawn cannot
// drift. A caller that names a kind or a model sees that pick, with basis "named"; otherwise the job's own default.
func (d *Daemon) RouteModel(ctx context.Context, req *connect.Request[v1.RouteModelRequest]) (*connect.Response[v1.RouteModelResponse], error) {
	m := req.Msg
	m.Kind = settings.CanonicalKind(m.Kind) // "grok" is the cursor kind's CLI name, accepted as its alias
	job := strings.ToLower(strings.TrimSpace(m.Job))
	if job == "" {
		job = "worker"
		if m.Webapp != "" {
			job = "plan"
		}
	}
	if !routeJobs[job] && !catalogJobs[job] {
		return nil, invalid("job %q: asker, understand, researcher, reviewer, worker, frontend, backend, plan, or a kind of work (%s)", m.Job, strings.Join(settings.CatalogKinds, ", "))
	}
	if m.Images && (!catalogJobs[job] || strings.TrimSpace(m.Webapp) != "") {
		// Images are picked on the catalog's CLI routes only: a web app and a non-catalog job have no image filter.
		return nil, invalid("--images: a call with images takes a catalog job (lookup, understand, research, plan, build, review, …) on a CLI, not %s", job)
	}
	if strings.TrimSpace(m.Size) != "" && job != "reviewer" && job != "review" {
		// A PR's size (trivial, small, large) picks a review's depth only: on any other job it would be ignored,
		// and a caller reading `--size mid` as a level would see another level's pick.
		return nil, invalid("--size is a review's PR size (with --job reviewer or review); for the level of %s work give --tier light, mid or strong", job)
	}
	if m.Mode != "" && !validMode(m.Mode) {
		return nil, invalid("mode %q: one of %s", m.Mode, strings.Join(settings.Modes, ", "))
	}
	if m.Pace != "" && !validPace(m.Pace) {
		return nil, invalid("pace %q: one of %s", m.Pace, strings.Join(settings.Paces, ", "))
	}
	if q := strings.TrimSpace(m.Question); q != "" && q != "lookup" && q != "understand" && q != "critique" {
		return nil, invalid("question %q: lookup, understand or critique", m.Question)
	}
	runID, repo := "", strings.TrimSpace(m.Repo)
	if actor := auth.ActorFrom(ctx); actor != nil {
		runID = actor.RunId
		if repo == "" {
			if self := d.selfWorker(d.store.Read(ctx), actor); self != nil {
				repo = self.Repo
			}
		}
	}
	if repo == "" && runID != "" {
		if root, err := ownRoot(d.store.Read(ctx), runID); err == nil && root != nil {
			repo = root.Repo
		}
	}
	m.Repo = repo
	out := &v1.RouteModelResponse{}
	err := d.store.Snapshot(ctx, func(r store.Reader) error {
		mode, source := m.Mode, "named"
		if mode == "" {
			mode, source = d.modeFor(r, runID, repo)
		} else {
			mode = d.resolveMode(r, mode)
		}
		pace, paceSource := m.Pace, "named"
		if pace == "" {
			pace, paceSource = d.paceFor(r, runID, repo)
		} else {
			pace = d.resolvePace(r, pace)
		}
		ln := lean{mode: mode, band: d.modeBand(r, mode), pace: pace, run: runID}
		if site := strings.ToLower(strings.TrimSpace(m.Webapp)); site != "" {
			if !catalogJobs[job] {
				return invalid("a web app's model is picked for a kind of work (%s), not %q", strings.Join(settings.CatalogKinds, ", "), m.Job)
			}
			if err := checkWebappEffort(m.Effort); err != nil {
				return err
			}
			rec := d.webappRecipes()[site]
			if rec == nil {
				return invalid("webapp %q: no such recipe here", site)
			}
			if rec.Picker == "none" {
				return invalid("the %s has no model choice (its recipe says `picker: none`)", rec.Label)
			}
			choices, notes, cerr := d.webappChoices(r, rec, webappRank{Job: job, Tier: m.Tier, Size: m.Size, Band: ln.band, Pace: ln.pace, Mode: ln.mode, Model: m.Model, Effort: m.Effort})
			if cerr != nil {
				return cerr
			}
			if len(choices) == 0 {
				return invalid("no catalog model is listed for the %s web app (%s)", site, strings.Join(notes, "; "))
			}
			out.Basis = "catalog"
			out.Effort = choices[0].Effort
			out.Pick = site + "/" + choices[0].Label
			out.Reason = fmt.Sprintf("catalog pick in the %s app for %s: %s (%s, %s)", site, job, choices[0].Label, choices[0].Rating, choices[0].Effort)
			for _, c := range choices {
				out.Chain = append(out.Chain, &v1.ChainModel{Model: site + "/" + c.Label, Standing: c.Rating + ", " + c.Effort + ", " + c.Cost})
			}
			return nil
		}
		if catalogJobs[job] {
			var cerr error
			out.Pick, out.Basis, out.Reason, out.Chain, out.Effort, cerr = d.catalogRoute(ctx, r, m, job, runID, repo, ln)
			return cerr
		}
		p, err := d.routePick(ctx, r, m, job, runID, repo, ln)
		if err != nil {
			return err
		}
		out.Pick, out.Basis, out.Effort = routePickName(p.Kind, p.Model), p.Basis, p.Effort
		out.Reason = p.Reason
		note := fmt.Sprintf("%s mode from %s, %s pace from %s", mode, source, pace, paceSource)
		if p.Tier != "" {
			note += "; tier " + p.Tier
		}
		out.Reason = strings.TrimSpace(out.Reason + " (" + note + ")")
		out.Chain = p.Walk
		if len(p.Walk) == 0 && len(p.Chain) > 0 {
			lim := d.reserveLimits(r, p.Kind)
			now := d.now()
			for _, c := range d.allowGoChain(r, d.expandChain(p.Kind, p.Chain)) {
				if c == "" {
					continue
				}
				out.Chain = append(out.Chain, &v1.ChainModel{Model: c, Standing: d.standing(r, p.Kind, c, p.Effort, lim, now)})
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(out), nil
}

// routePick is one job's resolved pick, and the settings it rests on.
type routePick struct {
	Kind, Model, Effort, Tier, Basis, Reason string
	Chain                                    []string
	Walk                                     []*v1.ChainModel // a cross-CLI walk shown as is (an asker role's), instead of Chain
}

func (d *Daemon) routePick(ctx context.Context, r store.Reader, m *v1.RouteModelRequest, job, runID, repo string, ln lean) (routePick, error) {
	switch job {
	case "asker", "understand", "researcher", "judge_classify", "judge_rubric", "judge_ui", "judge_app": // a judge is an asker role
		tier := strings.TrimSpace(m.Tier)
		role := job
		if m.Question != "" || job == "asker" {
			// A plain `asker` preview follows the same rule as an ask: a tier above `light` is understand,
			// an explicit `lookup` stays a lookup. An explicitly named role job keeps its role.
			role = askerRoleAt(m.Question, tier)
		}
		catKind := roleCatalogKind(role)
		effJob := roleEffortJob(role)
		if m.Model == "" {
			if tier != "" {
				kind := m.Kind
				var err error
				if kind, err = d.askKindFor(context.Background(), r, kind, ""); err != nil {
					return routePick{}, err
				}
				if kind == "" {
					kind = d.defaultKindJobTier(r, runID, repo, ln, roleDefaultJob(role), tier)
				}
				model, effort, _, _, err := d.pickInJobNoteFor(r, repo, d.freeOffFor(r, kind, repo), kind, tier, "", m.Effort, "", "a `mesh route` preview", false, effJob, "", ln, catKind)
				if err != nil {
					return routePick{}, err
				}
				chain, _, _, _ := d.tierChainForBand(r, kind, tier, catKind, ln)
				return routePick{Kind: kind, Model: model, Effort: effort, Tier: tier, Basis: "catalog", Reason: "catalog pick for " + string(catKind) + " at " + tier, Chain: chain}, nil
			}
			// The pick's own walk (askerWalk is what `mesh ask` and a researcher spawn call): its pick, the entries
			// it tried in order with their standing, and why each CLI was passed over.
			if m.Question == "critique" && !m.Images && strings.TrimSpace(m.Kind) == "" && !noWebApp(ctx) && routeWebOK(ctx) {
				ln.web, ln.critique = true, true // a critique may go to a web app, as an ask takes it (ask.go askFresh)
			}
			w, err := d.askerWalk(ctx, r, role, runID, repo, m.Kind, m.Effort, "a `mesh route` preview", nil, ln, "")
			if err != nil {
				return routePick{}, err
			}
			now := d.now()
			var walk []*v1.ChainModel
			for _, st := range w.Walked {
				walk = append(walk, &v1.ChainModel{Model: routePickName(st.Kind, st.Model), Standing: d.standing(r, st.Kind, st.Model, w.Effort, d.reserveLimits(r, st.Kind), now)})
			}
			pick := routePickName(w.Kind, w.Model)
			var reason string
			switch {
			case w.Ranked:
				reason = "catalog pick for " + string(catKind) + " at " + roleDefaultLevel(role).String() + ": " + pick + ", the first usable entry of the ranking"
			case m.Kind != "":
				reason = "first of the " + string(catKind) + " ranking on " + m.Kind + " with quota"
			default:
				listed, _ := d.settingStrings(r, "roles."+role+".kinds")
				reason = "first of roles." + role + ".kinds (" + strings.Join(listed, ", ") + ") with quota: " + pick
				if !slices.Contains(listed, w.Kind) {
					reason = "no CLI of roles." + role + ".kinds (" + strings.Join(listed, ", ") + ") can take it; fell back to " + pick
				}
			}
			if len(w.Why) > 0 {
				reason += "; passed: " + strings.Join(w.Why, "; ")
			}
			return routePick{Kind: w.Kind, Model: w.Model, Effort: w.Effort, Basis: "role", Reason: reason, Walk: walk}, nil
		}
		kind := m.Kind
		if kind == "" {
			kind = d.defaultKindJobTier(r, runID, repo, ln, roleDefaultJob(role), tier)
		}
		var err error
		if kind, err = d.askKindFor(context.Background(), r, kind, m.Model); err != nil {
			return routePick{}, err
		}
		model, effort, _, _, err := d.pickInJobNoteFor(r, repo, d.freeOffFor(r, kind, repo), kind, tier, m.Model, m.Effort, "", "a `mesh route` preview", false, effJob, "", ln, catKind)
		if err != nil {
			return routePick{}, err
		}
		chain, _, _ := d.tierChainOfRole(r, role, kind, ln)
		if tier != "" {
			chain, _, _, _ = d.tierChainForBand(r, kind, tier, catKind, ln)
		}
		if len(chain) == 0 {
			chain = []string{m.Model}
		}
		return routePick{Kind: kind, Model: model, Effort: effort, Tier: tier, Basis: "named", Reason: "named by the caller", Chain: chain}, nil
	case "reviewer":
		size := m.Size
		if size == "" {
			size = "small"
		}
		if _, ok := sizes[size]; !ok {
			return routePick{}, invalid("size %q: trivial, small or large", size)
		}
		tier := m.Tier
		if tier == "" {
			var err error
			if tier, err = d.reviewTier(r, size); err != nil {
				return routePick{}, err
			}
		}
		if m.Kind != "" || m.Model != "" {
			return d.routeNamedJob(r, m, tier, runID, ln, "review", reviewJobOf(size, tier, false, false))
		}
		ak, am := splitSlot(strings.TrimSpace(m.Author))
		picks, notes, err := d.pickReviewers(r, "auto", size, tier, reviewerAuthor{Kind: ak, Model: am}, nil, repo, ln)
		if err != nil {
			return routePick{}, err
		}
		reason := "first slot of review.reviewers." + sizeKey(size)
		if len(notes) > 0 {
			reason += "; " + notes[0]
		}
		if len(picks) == 0 {
			return routePick{}, invalid("no reviewer of a %s PR can start now (%s)", size, reason)
		}
		p := picks[0]
		// The chain reviewerModel walked: ranked for review in the mode's band, not the build ranking.
		chain, effort, _, _ := d.tierChainForBand(r, p.Kind, tier, routing.Review, ln)
		fb := effort
		if e2, err := d.reviewEffort(r, p.Kind, tier, false); err == nil && e2 != "" {
			fb = e2
		}
		if p.Effort != "" {
			fb = p.Effort
		}
		effort, _ = d.jobEffort(ctx, r, p.Kind, p.Model, reviewJobOf(size, tier, false, false), "", fb, ln.mode)
		return routePick{Kind: p.Kind, Model: p.Model, Effort: effort, Tier: tier, Basis: "review", Reason: reason, Chain: chain}, nil
	default: // worker, frontend, backend, plan
		tier := m.Tier
		if tier == "" {
			tier = "mid"
		}
		kindJob := "build"
		effJob := "build"
		switch job {
		case "plan":
			kindJob, effJob = "plan", "plan"
		case "frontend":
			kindJob, effJob = "build_ui", "build_ui"
		case "backend", "worker":
			kindJob, effJob = "build", "build"
		}
		if tier == "light" && (job == "worker" || job == "backend") {
			effJob = "trivial"
		}
		p, err := d.routeNamedJob(r, m, tier, runID, ln, kindJob, effJob)
		if err != nil {
			return routePick{}, err
		}
		p.Tier = tier
		p.Reason = "first of tiers." + p.Kind + "." + tier + " with quota"
		if m.Kind != "" || m.Model != "" {
			p.Basis, p.Reason = "named", "named by the caller"
		}
		// The chain the pick walked: ranked for the same job and mode band, so preview and spawn agree.
		p.Chain, _, _, _ = d.tierChainForBand(r, p.Kind, tier, catKindOfJob(effJob, false), ln)
		return p, nil
	}
}

// routeNamedJob resolves a caller-named kind or model at a tier, for one job's default kind when none is named.
func (d *Daemon) routeNamedJob(r store.Reader, m *v1.RouteModelRequest, tier, runID string, ln lean, job, effJob string) (routePick, error) {
	kind := m.Kind
	var err error
	if kind == "" && m.Model == "" && (job == "plan" || job == "build" || job == "build_ui") {
		// A spawn's own CLI choice (SpawnAgent → defaultKindForJob): its job's ranking, moved to a CLI that has the tier.
		if kind, err = d.defaultKindForJobLean(r, runID, m.Repo, "", job, ln, tier); err != nil {
			return routePick{}, err
		}
	} else if kind == "" {
		kind = d.defaultKindJobTier(r, runID, m.Repo, ln, job, tier)
	}
	if kind, err = d.askKindFor(context.Background(), r, kind, m.Model); err != nil {
		return routePick{}, err
	}
	model, effort, _, _, err := d.pickInJobNoteFor(r, m.Repo, d.freeOffFor(r, kind, m.Repo), kind, tier, m.Model, m.Effort, "", "a `mesh route` preview", false, effJob, "", ln, catKindOfJob(effJob, false))
	if err != nil {
		return routePick{}, err
	}
	return routePick{Kind: kind, Model: model, Effort: effort, Basis: "named", Reason: "named by the caller"}, nil
}

// tierChainOfRole is a role's chain for a kind: the pin when set, else the catalog-ranked ids for the role.
func (d *Daemon) tierChainOfRole(r store.Reader, role, kind string, ln lean) (chain []string, effort string, err error) {
	chain, effort, _, err = d.roleChain(context.Background(), r, role, kind, "", ln)
	return chain, effort, err
}

// routePickName names a pick as `<kind>/<model>`, or the model alone when it already says its CLI.
func routePickName(kind, model string) string {
	if model == "" {
		return kind
	}
	if strings.Contains(model, "/") {
		return model
	}
	return kind + "/" + model
}

// defaultFor is the pick the daemon would make for a job if the caller named nothing, and why: what a spawn or an
// ask puts in its response's "default:" line when the caller picks another model.
func (d *Daemon) defaultFor(ctx context.Context, r store.Reader, job, question, tier, size, runID, repo string) (kind, model, effort, reason string) {
	m := &v1.RouteModelRequest{Job: job, Question: question, Tier: tier, Size: size, Repo: repo}
	ln := d.leanFor(r, runID, repo)
	p, err := d.routePick(ctx, r, m, job, runID, repo, ln)
	if err != nil {
		return "", "", "", ""
	}
	return p.Kind, p.Model, p.Effort, p.Reason
}

// jobLevelOf is the rating level a kind of work asks of a model: the tier named (`light`, `mid`, `strong`, or `top`,
// which is strong and allows named-only routes), else the kind's own (the lead and planning strong, a lookup light, a
// review mid and a large one strong, the rest mid), and whether the job is a strength job (no mode band touches it).
func jobLevelOf(kind routing.Kind, tier, reviewSize string) (level routing.Level, strength, namedOnly bool, err error) {
	switch tier {
	case "light":
		level = routing.Light
	case "mid", "":
		level = routing.Mid
	case "strong":
		level = routing.Strong
	case "top":
		level = routing.Strong
		namedOnly = true
	default:
		return 0, false, false, invalid("tier %q: light, mid, strong or top", tier)
	}
	if tier == "" {
		switch kind {
		case routing.Lead, routing.Plan:
			level = routing.Strong
		case routing.Lookup, routing.JudgeClassify:
			level = routing.Light
		}
		if kind == routing.Review && reviewSize == "large" {
			level = routing.Strong
		}
	}
	switch kind {
	case routing.Lead, routing.Plan:
		strength = true
	case routing.Review:
		strength = level == routing.Strong
	}
	return level, strength, namedOnly, nil
}

// catalogRoute is the catalog preview `mesh route --job <kind>` prints beside today's pick: the ranked
// catalog candidates for the kind at the caller's tier (defaulting per kind), today's pick unchanged, and
// the reason each route was skipped. It changes no pick: PR 2 makes defaults come from this ranking.
func (d *Daemon) catalogRoute(ctx context.Context, r store.Reader, m *v1.RouteModelRequest, job, runID, repo string, ln lean) (pick, basis, reason string, chain []*v1.ChainModel, effort string, err error) {
	kind := routing.Kind(job)
	size := strings.ToLower(strings.TrimSpace(m.Tier))
	level, strength, namedOnly, err := jobLevelOf(kind, size, m.Size)
	if err != nil {
		return "", "", "", nil, "", err
	}
	sizeName := level.String()
	pace := d.resolvePace(r, ln.pace)
	if kind == routing.Lead {
		pace = routing.PaceNormal // the lead chain ranks at normal pace in every run (leadChain): the preview does too
	}
	freeFirst := d.kindListed(r, "routing.free_first", kind)
	if routing.CostFirst(pace) && kind != routing.Lead {
		freeFirst = true
	}
	band := ln.band
	if band == "" {
		band = d.modeBand(r, d.repoMode(r, repo))
	}
	if level == routing.Strong {
		band = "" // a strong pick asks for the strongest fit: no mode band (rankedCandidatesWith's rule)
	}
	ak, am := splitSlot(strings.TrimSpace(m.Author))
	authorFamily := d.catalogFamilyOf(r, ak, am)
	rjob := routing.Job{Kind: kind, Level: level, Strength: strength, Band: band, AuthorFamily: authorFamily, NamedOnly: namedOnly,
		Pace: pace, FreeFirst: freeFirst, NarrowFirst: d.kindListed(r, "routing.narrow_first", kind), OrderFirst: d.kindListed(r, "routing.order_first", kind), LevelWorth: d.levelWorth(r)}
	if m.Images {
		if _, ok := catalogKindJobs[kind]; !ok {
			return "", "", "", nil, "", invalid("--images: a one-shot call with images takes a catalog job (lookup, understand, research, plan, build, review, …), not %s", job)
		}
	}
	cands, notes := d.candidates(ctx, r, rjob, strings.TrimSpace(m.Kind), runID, repo, sizeName)
	// A research ask ranks the web apps beside the CLIs (asker.go askerWalk): the preview lists them the same way, unless
	// the caller pins a CLI, asks with images (an app takes none), or web apps are off for it.
	if kind == routing.Research && !m.Images && strings.TrimSpace(m.Kind) == "" && !noWebApp(ctx) && routeWebOK(ctx) {
		cands = append(cands, d.webappCandidates(r, kind, "research", repo, ln, level)...)
	}
	if m.Images {
		// A call with images: only the picks that take image input stay, the rest say why (as `mesh llm --images` does).
		var kept []routing.Candidate
		for _, c := range cands {
			if why := d.imageSkip(ctx, c.CLI, c.ID, d.routeImages(c.CLI, c.ID, c.Images)); why != "" {
				notes = append(notes, routePickName(c.CLI, c.Model)+": "+why)
				continue
			}
			kept = append(kept, c)
		}
		cands = kept
	}
	ranked, rankNotes := routing.Rank(rjob, cands)
	notes = append(notes, rankNotes...)
	if len(ranked) == 0 {
		return "", "", "", nil, "", invalid("no catalog candidate for %s at %s (%s)", kind, sizeName, strings.Join(notes, "; "))
	}
	// A held model, one at its reserve, or one `models.efforts` skips for the job is passed over by every real pick (modelsWithQuota, firstFreeJob, skipForJob): the
	// preview's pick is the first entry with none of that, as theirs is, and the chain says why the others wait.
	now := d.now()
	effortJob := catalogEffortJob(kind, level) // the job a spawn, ask or review of this work runs as
	// The effort a pick of c runs at: the `models.efforts` pin, else the level's cell, with the mode's step on
	// good-enough work below strong (jobEffortAt, as every real pick); the lead runs at its entry's own.
	runEffort := func(c routing.Candidate) string {
		if kind == routing.Lead {
			return c.Effort
		}
		e, _ := d.jobEffortAt(ctx, r, c.CLI, c.ID, effortJob, sizeName, m.Effort, "", c.Effort, ln.mode)
		return e
	}
	held := func(c routing.Candidate) string {
		if d.skipForJob(r, c.CLI, c.ID, effortJob) {
			return "passed over for " + effortJob + " (models.efforts)"
		}
		if c.Waiting != "" {
			return "waits: " + c.Waiting // a patient pick waits for its engine; it never starts on it now
		}
		if pace == routing.PaceNormal && d.isLocal(c.CLI, c.ID) && d.localHeldForPatient(r, c.ID, runID) {
			return "left to a patient run waiting for this engine's slot"
		}
		if d.isLocal(c.CLI, c.ID) {
			if why := d.localKeptOff(r, runID, ""); why != "" {
				return why
			}
		}
		return d.standing(r, c.CLI, c.ID, c.Effort, d.reserveLimits(r, c.CLI), now)
	}
	top := ranked[0]
	for _, c := range ranked {
		if held(c) == "" {
			top = c
			break
		}
	}
	// Patient pace waits for a free or local entry ranked above the first paid one that could start (patientRankWait).
	waitNote := ""
	if w := d.patientRankWait(r, pace, ranked, func(c routing.Candidate) bool { return d.skipForJob(r, c.CLI, c.ID, effortJob) }); w.ok() {
		top = w.cand
		waitNote = "patient pace: waits for " + w.label() + " rather than a paid model ranked below it"
	}
	pick = routePickName(top.CLI, top.Model)
	basis = "catalog"
	standing := func(c routing.Candidate) string {
		s := fmt.Sprintf("%s, %s", c.Rating, c.Effort)
		if c.CLI == webappPickCLI { // a web app's two candidates (Deep Research and the chat) share one site name: say which
			label := "chat"
			if c.Tool == toolDeepResearch {
				label = "Deep Research"
			}
			s = label + ", " + s
		}
		if e := runEffort(c); e != "" && e != c.Effort {
			s = fmt.Sprintf("%s, %s (catalog %s)", c.Rating, e, c.Effort)
		}
		if rjob.NarrowFirst {
			s += fmt.Sprintf(", breadth %d", c.Breadth)
		}
		if h := held(c); h != "" {
			s += ", " + h
		}
		if c.CostNote != "" && kind != routing.Lead {
			s += ", " + c.CostNote
		} else if c.Free {
			s += ", free"
		}
		if c.NamedOnly {
			s += ", named only"
		}
		return s
	}
	for _, c := range ranked {
		cm := &v1.ChainModel{Model: routePickName(c.CLI, c.Model), Standing: standing(c)}
		if pace == routing.PaceUrgent {
			cm.Speed = d.speedEstimate(c.CLI, c.ID, kind, sizeName).text(kind, c.Fast)
		}
		chain = append(chain, cm)
	}
	reason = fmt.Sprintf("catalog pick for %s at %s: %s (%s)", kind, sizeName, pick, standing(top))
	if waitNote != "" {
		reason += "; " + waitNote
	}
	if pace == routing.PaceUrgent {
		reason += "; urgent: " + d.speedEstimate(top.CLI, top.ID, kind, sizeName).text(kind, top.Fast)
	}
	// Agent work (plan, build, build_ui) is spawned, not called: the pick a spawn at this tier makes comes from the
	// spawn's own calls (its CLI, then that CLI's chain walk), so the preview names exactly what `mesh spawn` gets.
	effort = runEffort(top)
	if (kind == routing.Plan || kind == routing.Build || kind == routing.BuildUI) && strings.TrimSpace(m.Model) == "" {
		if sp, eff, err := d.spawnPreview(r, m, kind, level, namedOnly, runID, repo, ln); err != nil {
			reason = "a spawn would be refused: " + err.Error() + "; " + reason
		} else {
			pick, effort = sp, eff
			reason = "spawn pick: " + sp + " at " + eff + "; " + reason
		}
	}
	if len(notes) > 0 {
		reason += "; skipped: " + strings.Join(notes, "; ")
	}
	return pick, basis, reason, chain, effort, nil
}

// spawnPreview is the model and effort a worker spawn for kind at level would start on (no model named): the CLI
// `defaultKindForJob` gives it (or the one named), then `pickInJobNoteFor` on that CLI's chain for the job the
// agent runs as, as SpawnAgent calls them: the pick as `<kind>/<model>`, and its effort.
func (d *Daemon) spawnPreview(r store.Reader, m *v1.RouteModelRequest, kind routing.Kind, level routing.Level, namedOnly bool, runID, repo string, ln lean) (pick, effort string, err error) {
	tier := level.String()
	if namedOnly {
		tier = "top"
	}
	cliJob := "build"
	switch kind {
	case routing.Plan:
		cliJob = "plan"
	case routing.BuildUI:
		cliJob = "build_ui"
	}
	cli := strings.TrimSpace(m.Kind)
	if cli == "" {
		if cli, err = d.defaultKindForJobLean(r, runID, repo, "", cliJob, ln, tier); err != nil {
			return "", "", err
		}
	}
	model, effort, _, _, err := d.pickInJobNoteFor(r, repo, d.freeOffFor(r, cli, repo), cli, tier, "", m.Effort, "",
		"a `mesh route` preview", false, catalogEffortJob(kind, level), "", ln, kind)
	if err != nil {
		return "", "", err
	}
	return routePickName(cli, model), effort, nil
}

// catalogFamilyOf resolves an author slot (`agy/neon`, a bare id or a catalog key) to its model family.
func (d *Daemon) catalogFamilyOf(r store.Reader, kind, model string) string {
	if model == "" {
		return ""
	}
	cat := d.catalog(r)
	if cm, ok := cat[model]; ok {
		return cm.Family
	}
	for _, cm := range cat {
		for cli, rt := range cm.Routes {
			if rt.ID == model && (kind == "" || cli == kind) {
				return cm.Family
			}
		}
	}
	return ""
}

// daemonPickCtxKey marks a context whose spawn/ask/approve/switch pick the daemon itself made (a role pick, a
// chain walk, a review slot), already checked at the entry point that took the caller's request: the hand-pick
// check must not refuse the daemon's own picks when they reach SpawnAgent.
type daemonPickCtxKey struct{}

// pinCarry is a hand pick an entry point already checked (spawn, ask, approve, switch): the agent it lands on
// records it (`Agent.pin_why`/`pin_by`), so the pick stays visible until a routing pick moves it.
type pinCarry struct{ why, by string }

type pinCarryCtxKey struct{}

func withDaemonPick(ctx context.Context) context.Context {
	return context.WithValue(ctx, daemonPickCtxKey{}, true)
}

func withPinCarry(ctx context.Context, why, by string) context.Context {
	return context.WithValue(ctx, pinCarryCtxKey{}, pinCarry{why: why, by: by})
}

func pinCarryOf(ctx context.Context) (pinCarry, bool) {
	p, ok := ctx.Value(pinCarryCtxKey{}).(pinCarry)
	return p, ok
}

// userActorName is the pin_by a device's naming records: the user's own, never an agent's.
const userActorName = "the user"

// actorName is who a hand pick is recorded as coming from: the agent's name, or the user for a device.
func actorName(actor *v1.Actor) string {
	if actor == nil || !IsAgent(actor.Class) {
		return userActorName
	}
	return orDefault(actor.Name, actor.Id)
}

// handPickWhy refuses an agent (never a device: the user's own naming needs no reason) that names a CLI or a
// model routing would otherwise pick, unless it says why. `what` names the flags ("spawn --kind/--model").
// There is no refusal for naming one with a reason, and a tier needs none.
func handPickWhy(ctx context.Context, actor *v1.Actor, what, why string, picked bool) error {
	if !picked || strings.TrimSpace(why) != "" || ctx.Value(daemonPickCtxKey{}) != nil {
		return nil
	}
	if actor == nil || !IsAgent(actor.Class) {
		return nil
	}
	return invalid("%s names a CLI or model routing would pick: say why (--why \"the user named it\", or \"routing's pick failed: …\" after a `mesh route --job …` look), or drop --kind/--model and name a --tier instead", what)
}

// namedModel reports whether an agent runs on a model or CLI its caller named rather than routing picked: a
// recorded hand pick (`pin_by`), or (an older agent) a named model with no tier or profile behind it. A
// role-picked asker or researcher (`asker_role` set, its model picked by its role) is routing's pick, never a
// hand pick, and a tier switch leaves a tier behind it, so neither counts. A root is its own launch — the
// user's pick, a chain entry, or the CLI's default — and counts only when an agent named it (`pin_by` is an
// agent's name, never "the user" and never the older-agent fallback).
func namedModel(a *v1.Agent) bool {
	if a == nil {
		return false
	}
	if a.Role == v1.AgentRole_AGENT_ROLE_ROOT {
		return a.PinBy != "" && a.PinBy != userActorName
	}
	if a.PinBy != "" {
		return true
	}
	if a.AskerRole != "" {
		return false
	}
	return a.Model != "" && a.Tier == "" && a.Profile == "" && a.ExecTier == "" && a.ExecProfile == ""
}

// pinLabel is the brief's and an approval's plain words for a named-model agent: who named it, and why.
func pinLabel(r store.Reader, a *v1.Agent) string {
	by := a.PinBy
	if by == "" && a.ParentId != "" {
		if p, err := r.GetAgent(a.ParentId); err == nil && p != nil {
			by = p.Name
		}
	}
	label := a.Kind + "/" + orDash(a.Model)
	switch {
	case by != "" && a.PinWhy != "":
		return label + ", named by " + by + " — " + a.PinWhy
	case by != "":
		return label + ", named by " + by
	case a.PinWhy != "":
		return label + ", named — " + a.PinWhy
	default:
		return label + ", named"
	}
}

// recordModelWhy keeps the one-line reason a caller gave for a model pick as a decision the user may revisit.
// Best effort: a spawn that went through is not failed because its note could not be kept.
func (d *Daemon) recordModelWhy(ctx context.Context, actor *v1.Actor, ag *v1.Agent, why string) {
	if actor == nil || actor.RunId == "" || strings.TrimSpace(why) == "" {
		return
	}
	text := cutLines(fmt.Sprintf("model choice: %s on %s/%s — %s", ag.Name, ag.Kind, orDefault(ag.Model, "its tier"), why), 1, maxDecision)
	err := d.store.Write(ctx, actor, "", func(tx *store.Tx) error {
		_, err := tx.PutDecision(actor.RunId, &v1.RunDecision{By: tx.Actor, Text: text})
		return err
	})
	if err != nil {
		d.log.Warn("recording a model choice", "agent", ag.Name, "err", err)
	}
}

// routeWebOK is whether the caller of a `mesh route` preview may be given a web app: a root or a worker, as an ask takes
// one (ask.go askFresh). A caller of another class (a user, a host) gets no app on its preview either.
func routeWebOK(ctx context.Context) bool {
	actor := auth.ActorFrom(ctx)
	return actor != nil && (actor.Class == v1.ActorClass_ACTOR_CLASS_ROOT || actor.Class == v1.ActorClass_ACTOR_CLASS_WORKER)
}
