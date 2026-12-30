package daemon

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/routing"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// Ratings (`mesh ratings`): whether a model the catalog rates is rated too high or too low for the jobs it gets, from
// what the mesh already records, never from a test call. Each cell is one model version of one CLI at one job and
// level:
//
//   - as an author, the review rounds of its PRs, credited to the model and version the worker ran when the round
//     started (`Ask.author`, `Ask.pr_lines`): serious (agreed blocking) findings against the pooled expected for
//     PRs of the same size band (up to 100, 300, 800, more lines);
//   - as a reviewer, the verdicts on its findings: serious findings against the pooled expected for reviews of
//     PRs of the same size band. The share agreed is not used: most verdicts are the PR author's own;
//   - incidents: a lead or the user moved the agent to a model rated higher for its job, the agent reported `failed`,
//     its PR was closed unmerged, or a lead or the user overruled the author's decline of a blocking finding;
//   - guidance, as a worker (ratings_guidance.go): the help it needed per task, and the lead's notes on it. Shown
//     beside the call, never part of it.
//
// A cell is named `too high` or `too low` only on strong evidence (at least 20 compared PRs or reviews from at
// least 5 workers, at least 1.5x (builder) or at most 1/1.5 (reviewer) the expected serious findings, and at
// least 1.2x / at most 1/1.2 in both halves of the window; a builder also needs at least 2 direct failures from
// different workers). A `too low` builder is named only on work picked above its rating and over 300 lines, and
// is a re-grading note only. Unknown-size work is shown but not judged. Routing only sends a model the jobs it
// is rated for, so a model rated too low rarely shows here. The calls are advice for the lead; nothing here
// changes a rating.
const (
	ratingsDefaultWindow = 30 * 24 * time.Hour
	ratingsAskGrace      = 24 * time.Hour // an ask counts in the window of its finish, fetched with this grace before `since`
	ratingsMinN          = 20             // compared PRs or reviews a cell needs before it can be named
	ratingsMinOthers     = 5              // other models' PRs or reviews a widened pool needs before a PR is comparable
	ratingsMinWorkers    = 5              // distinct workers a named cell needs
	ratingsRatioHigh     = 1.5            // builder serious findings, times the expected, to name it too high
	ratingsRatioHalf     = 1.2            // the same, required in both halves of the window
	ratingsDirectMin     = 2              // direct failures from different workers a too-high builder also needs
	// Guidance only (ratings_guidance.go): peers need this many tasks, and a cell's guided value is shrunk
	// toward their median by this weight.
	ratingsMinPeer = 5
	ratingsShrink  = 5
	// Guidance only: a cell stands out at this many times its peers' guided value, this far apart.
	ratingsBlockRatio  = 1.5
	ratingsBlockMargin = 0.5
	// How far before the window the event log is read to learn which model each agent ran when the window opened: an
	// up-switch whose earlier model is not known from it is not counted.
	ratingsModelLookback = 14 * 24 * time.Hour
)

const (
	ratingKeep    = "keep"
	ratingFew     = "too few"
	ratingTooHigh = "too high"
	ratingTooLow  = "too low"
)

// sizeBand is a PR's size band by changed lines: up to 100, 300, 800, more. -1 when the size was not measured.
func sizeBand(lines int32) int {
	switch {
	case lines <= 0:
		return -1
	case lines <= 100:
		return 0
	case lines <= 300:
		return 1
	case lines <= 800:
		return 2
	default:
		return 3
	}
}

func levelRank(s string) int {
	switch s {
	case "light":
		return 1
	case "mid":
		return 2
	case "strong":
		return 3
	default:
		return 0
	}
}

// askAuthorSnap is the author of the PR a review ask is about, as it runs now: the caller when it is a worker,
// else the worker of the caller's run that owns the PR. nil when none is known.
func (d *Daemon) askAuthorSnap(ctx context.Context, actor *v1.Actor, prURL string) *v1.AskAuthor {
	r := d.store.Read(ctx)
	var a *v1.Agent
	if c, err := r.GetAgent(actor.GetId()); err == nil && c.Role == v1.AgentRole_AGENT_ROLE_WORKER {
		a = c
	} else if prURL != "" {
		if runAgents, lerr := r.ListAgents(actor.GetRunId()); lerr == nil {
			a = prOwners(r, runAgents)[store.PRKey(prURL)]
		}
	}
	if a == nil {
		return nil
	}
	return &v1.AskAuthor{AgentId: a.Id, Kind: a.Kind, Model: agentModel(a), Effort: a.Effort,
		Job: string(agentCatKind(a)), Level: agentLevel(a), Version: a.ObservedModel}
}

// authorAsRan is the author agent with the CLI, model, effort and level its round's ask recorded, so a worker
// switched to another model after the round does not carry the round to the new model. The agent itself when the
// ask recorded none.
func authorAsRan(a *v1.Agent, snap *v1.AskAuthor) *v1.Agent {
	if a == nil || snap == nil || snap.AgentId != a.Id {
		return a
	}
	cp := &v1.Agent{Id: a.Id, RunId: a.RunId, Name: a.Name, Role: a.Role, Job: a.Job, Kind: snap.Kind,
		Model: snap.Model, Effort: snap.Effort, Tier: snap.Level, ExecTier: snap.Level, Profile: a.Profile, ExecProfile: a.ExecProfile}
	return cp
}

// agentModel is the model an agent runs: its own, else the one its CLI reports for "the CLI's default".
func agentModel(a *v1.Agent) string {
	if a.Model != "" {
		return a.Model
	}
	return a.ObservedModel
}

// agentLevel is the level an agent's work was picked at: its execution tier, else its tier.
func agentLevel(a *v1.Agent) string {
	if a.ExecTier != "" {
		return a.ExecTier
	}
	return a.Tier
}

// catalogKeyOf is the catalog's key for the model a CLI runs ("" when no route of the catalog is that model).
func catalogKeyOf(cat map[string]settings.CatalogModel, cli, model string) string {
	if model == "" {
		return ""
	}
	keys := make([]string, 0, len(cat))
	for k := range cat {
		keys = append(keys, k)
	}
	sort.Strings(keys) // one answer when two keys share a route id
	for _, k := range keys {
		if rt, ok := cat[k].Routes[cli]; ok && rt.ID == model {
			return k
		}
	}
	return ""
}

// ratingOf is a model's rating for a kind of work on a CLI, through the one catalog key catalogKeyOf picks, so a host
// pin or local model sharing a route id always gives the same answer (routing's ratingIn walks the map in any order).
func ratingOf(cat map[string]settings.CatalogModel, cli, model string, ck routing.Kind) (routing.Level, bool) {
	key := catalogKeyOf(cat, cli, model)
	if key == "" {
		return routing.Light, false
	}
	lvl, rated, _ := ratingIn(map[string]settings.CatalogModel{key: cat[key]}, cli, model, ck)
	return lvl, rated
}

// ratingsInfraFailRE matches a `failed` report caused by the setting, not the model: a usage or rate limit, a login,
// the CLI or a tool, the network. Such a report counts nowhere.
var ratingsInfraFailRE = regexp.MustCompile(`(?i)rate[-_ ]?limit|usage limit|too many requests|\bquota\b|\b429\b|resource[_ ]exhausted|` +
	`\blog(?:ged)?[- ]?(?:in|out)\b|login|unauthori[sz]ed|authenticat|credential|token (?:expired|invalid)|permission denied|` +
	`not installed|command not found|\bcli\b|tool (?:error|failed|unavailable)|sandbox|network|connection (?:refused|reset)|timed out|gh auth`)

type ratingKey struct{ cli, model, job, level, version string }

type prDetail struct {
	lines      int32
	blocking   int64
	at         time.Time
	authorID   string
	reviewer   string  // first verdict's kind:model, for reviewer-strictness pooling
	exp        float64 // expected serious findings from other models' work; comparable is false when too thin
	comparable bool
}

type reviewDetail struct {
	band       int
	blocking   int64
	at         time.Time
	reviewer   string
	exp        float64
	comparable bool
}

type ratingAcc struct {
	cell    *v1.RatingCell
	prs     map[string]bool
	detail  map[string]*prDetail
	workers map[string]bool
	direct  map[string]bool
	rev     []reviewDetail
}

type ratingWalk struct {
	cat   map[string]settings.CatalogModel
	cells map[ratingKey]*ratingAcc
}

func (w *ratingWalk) acc(k ratingKey) *ratingAcc {
	if a := w.cells[k]; a != nil {
		return a
	}
	c := &v1.RatingCell{Cli: k.cli, Model: k.model, Job: k.job, Level: k.level, Version: k.version, CatalogModel: catalogKeyOf(w.cat, k.cli, k.model)}
	if lvl, rated := ratingOf(w.cat, k.cli, k.model, routing.Kind(k.job)); rated {
		c.Rating = lvl.String()
	}
	a := &ratingAcc{cell: c, prs: map[string]bool{}, detail: map[string]*prDetail{}, workers: map[string]bool{}, direct: map[string]bool{}}
	w.cells[k] = a
	return a
}

// accResolved is acc for events and guidance, which carry no version: when exactly one versioned cell for the
// same model, job and level already exists (from the asks), the event counts under it; else under the
// unversioned cell.
func (w *ratingWalk) accResolved(k ratingKey) *ratingAcc {
	if k.version != "" {
		return w.acc(k)
	}
	var found *ratingAcc
	for kk, a := range w.cells {
		if kk.version != "" && kk.cli == k.cli && kk.model == k.model && kk.job == k.job && kk.level == k.level {
			if found != nil {
				return w.acc(k)
			}
			found = a
		}
	}
	if found != nil {
		return found
	}
	return w.acc(k)
}

func (w *ratingWalk) markDirect(k ratingKey, agentID string) {
	if agentID != "" {
		w.accResolved(k).direct[agentID] = true
	}
}

func agentRatingKey(a *v1.Agent, model string) ratingKey {
	return ratingKey{cli: a.Kind, model: model, job: string(agentCatKind(a)), level: agentLevel(a)}
}

func agentRatingKeyV(a *v1.Agent, model, version string) ratingKey {
	k := agentRatingKey(a, model)
	k.version = version
	return k
}

// incident records one case behind a cell's counts, worth n of its kind (an overruled verdict counts each finding).
func (w *ratingWalk) incident(k ratingKey, inc *v1.RatingIncident, n int64) {
	c := w.accResolved(k).cell
	switch inc.What {
	case "up-switch":
		c.UpSwitches += n
	case "failed":
		c.Failed += n
	case "closed unmerged":
		c.ClosedUnmerged += n
	case "overruled":
		c.Overruled += n
	case "stuck":
		// incident only: no separate counter
	}
	c.Incidents = append(c.Incidents, inc)
}

// ratingCells walks the host's asks, events and PRs in [since, until) into cells.
func (d *Daemon) ratingCells(r store.Reader, since, until time.Time) ([]*v1.RatingCell, error) {
	agents, err := r.AllAgents()
	if err != nil {
		return nil, err
	}
	// Only the window's asks, and the events from a lookback before it (to know each agent's model when it opened).
	asks, err := r.AsksSince(since.Add(-ratingsAskGrace))
	if err != nil {
		return nil, err
	}
	from, err := r.SeqBefore(since.Add(-ratingsModelLookback))
	if err != nil {
		return nil, err
	}
	w := &ratingWalk{cat: d.catalog(r), cells: map[ratingKey]*ratingAcc{}}
	byID := make(map[string]*v1.Agent, len(agents))
	runAgents := map[string][]*v1.Agent{}
	for _, a := range agents {
		byID[a.Id] = a
		runAgents[a.RunId] = append(runAgents[a.RunId], a)
	}
	ownersByRun := map[string]map[string]*v1.Agent{}
	owners := func(runID string) func() map[string]*v1.Agent {
		return func() map[string]*v1.Agent {
			if o, ok := ownersByRun[runID]; ok {
				return o
			}
			o := prOwners(r, runAgents[runID])
			ownersByRun[runID] = o
			return o
		}
	}
	in := func(t time.Time) bool { return withinWindow(t, since, until) }
	// A PR's last review round in the window: a PR closed unmerged is placed there, on the model that round credited
	// (the close itself has no time of its own, and the worker may run another model by now).
	type lastRound struct {
		at     time.Time
		key    ratingKey
		run    string
		author string
	}
	lastRounds := map[string]lastRound{}

	for _, ask := range asks {
		if ask.Kind != v1.AskKind_ASK_KIND_REVIEW || ask.CreatedAt == nil {
			continue
		}
		// Count the ask in the window of its finish (verdicts land then), so a share never loses a round whose
		// verdicts arrived after the previous send; unfinished asks count at creation.
		at := ask.CreatedAt.AsTime()
		if ask.FinishedAt != nil {
			at = ask.FinishedAt.AsTime()
		}
		if !in(at) {
			continue
		}
		pk := reviewPRKey(ask.Repo, ask.Pr, ask.PrNumber)
		author := askAuthor(byID, owners(ask.RunId), ask)
		if author == nil && ask.Author != nil {
			author = byID[ask.Author.AgentId]
		}
		authorID := ""
		if ask.Author != nil && ask.Author.AgentId != "" {
			authorID = ask.Author.AgentId
		} else if author != nil {
			authorID = author.Id
		}
		// As a reviewer: every verdict, the security pass's too (it is review work). Workers are distinct
		// PR authors, not reviewer names (each fresh review has a new one).
		for _, v := range ask.Verdicts {
			if v.Kind == "" {
				continue
			}
			acc := w.acc(ratingKey{cli: v.Kind, model: v.Model, job: string(routing.Review), level: v.Tier, version: v.Version})
			c := acc.cell
			c.Reviews++
			c.ReviewFindings += int64(v.Agree + v.Other + v.Disagree)
			c.ReviewAgreed += int64(v.Agree + v.Other)
			if authorID != "" {
				acc.workers[authorID] = true
			}
			acc.rev = append(acc.rev, reviewDetail{band: sizeBand(ask.PrLines), blocking: int64(v.Blocking), at: at, reviewer: v.Reviewer})
		}
		if ask.Security || pk == "" {
			continue
		}
		if author == nil || author.Kind == "" {
			continue
		}
		key := agentRatingKey(author, agentModel(author))
		if s := ask.Author; s != nil && s.AgentId == author.Id && s.Kind != "" {
			key = ratingKey{cli: s.Kind, model: s.Model, job: s.Job, level: s.Level, version: s.Version}
		}
		acc := w.acc(key)
		c := acc.cell
		if ask.Pr != "" {
			lastRounds[store.PRKey(ask.Pr)] = lastRound{at: at, key: key, run: ask.RunId, author: author.Name}
		}
		acc.prs[pk] = true
		acc.workers[author.Id] = true
		var askBlocking int64
		firstReviewer := ""
		for _, v := range ask.Verdicts {
			askBlocking += int64(v.Blocking)
			if firstReviewer == "" && v.Kind != "" {
				firstReviewer = v.Kind + ":" + v.Model
			}
		}
		// Only judged PRs enter the expected-findings pool: an open or never-verdicted round has 0 serious
		// by default, not by merit.
		if len(ask.Verdicts) > 0 {
			if d, ok := acc.detail[pk]; ok {
				d.blocking += askBlocking
				if d.lines == 0 && ask.PrLines > 0 {
					d.lines = ask.PrLines
				}
				if d.reviewer == "" {
					d.reviewer = firstReviewer
				}
			} else {
				acc.detail[pk] = &prDetail{lines: ask.PrLines, blocking: askBlocking, at: at, authorID: author.Id, reviewer: firstReviewer}
			}
		}
		if ask.RelayStep == 0 {
			c.Rounds++
		}
		fixed := false
		for _, v := range ask.Verdicts {
			c.Findings += int64(v.Agree + v.Other + v.Disagree)
			c.Agreed += int64(v.Agree + v.Other)
			c.Blocking += int64(v.Blocking)
			if v.Agree+v.Other > 0 {
				fixed = true
			}
			if over := v.AuthorDeclinedBlocking - v.DeclinedBlocking; v.Judge != judgeAuthor && over > 0 {
				at := ask.CreatedAt.AsTime()
				if v.At != nil {
					at = v.At.AsTime()
				}
				w.incident(acc.key(), &v1.RatingIncident{At: timestamppb.New(at), What: "overruled", RunId: ask.RunId,
					Agent: author.Name, Pr: ask.Pr, Detail: fmt.Sprintf("%d declined blocking finding(s) overruled by the %s",
						over, v.Judge)}, int64(over))
			}
		}
		if ask.RelayStep == 0 && fixed {
			c.FixRounds++
		}
	}

	// Incidents and guidance from the event log, in order, following each agent's model through its switches.
	cur := map[string]string{}
	curVer := map[string]string{}
	g := newGuidanceWalk()
	err = eachEventAfter(r, from, "", func(ev *v1.Event) {
		g.read(w, ev, byID, cur, in)
		switch p := ev.Payload.(type) {
		case *v1.Event_AgentSpawned:
			if a := p.AgentSpawned.GetAgent(); a != nil {
				cur[a.Id] = agentModel(a)
				curVer[a.Id] = a.ObservedModel
			}
		case *v1.Event_AgentReopenRequested:
			ro := p.AgentReopenRequested.GetReopen()
			a := byID[ev.AgentId]
			if ro == nil || a == nil || ro.Model == "" {
				return
			}
			old, had := cur[a.Id]
			oldVer := curVer[a.Id]
			cur[a.Id] = ro.Model
			if ro.Why == "stuck" && had && old != "" && old != ro.Model && ev.Time != nil && in(ev.Time.AsTime()) && isWorker(a) {
				by := ro.GetRequestedBy().GetClass()
				if by == v1.ActorClass_ACTOR_CLASS_ROOT || by == v1.ActorClass_ACTOR_CLASS_DEVICE {
					w.incident(agentRatingKeyV(a, old, oldVer), &v1.RatingIncident{At: ev.Time, What: "stuck", RunId: a.RunId,
						Agent: a.Name, Detail: truncRunes(firstLine(strings.TrimSpace("to "+ro.Model+": "+ro.Reason)), 200)}, 1)
					w.markDirect(agentRatingKeyV(a, old, oldVer), a.Id)
				}
				return
			}
			if !had || ro.Why != "moved" || old == "" || old == ro.Model || ev.Time == nil || !in(ev.Time.AsTime()) || !isWorker(a) {
				return
			}
			by := ro.GetRequestedBy().GetClass()
			if by != v1.ActorClass_ACTOR_CLASS_ROOT && by != v1.ActorClass_ACTOR_CLASS_DEVICE {
				return
			}
			job := agentCatKind(a)
			oldLvl, oldRated := ratingOf(w.cat, a.Kind, old, job)
			newLvl, newRated := ratingOf(w.cat, a.Kind, ro.Model, job)
			if !oldRated || !newRated || newLvl <= oldLvl {
				return // a lateral move (a quota, a family) or one off an unrated model says nothing of a rating
			}
			w.incident(agentRatingKeyV(a, old, oldVer), &v1.RatingIncident{At: ev.Time, What: "up-switch", RunId: a.RunId,
				Agent: a.Name, Detail: truncRunes(firstLine(strings.TrimSpace("to "+ro.Model+": "+ro.Reason)), 200)}, 1)
			w.markDirect(agentRatingKeyV(a, old, oldVer), a.Id)
		case *v1.Event_MessageSent:
			m := p.MessageSent.GetMessage()
			if m.GetRedo() && ev.Time != nil && in(ev.Time.AsTime()) {
				// Work sent back with --redo: a direct failure of the model the worker ran.
				if a := byID[m.GetToId()]; a != nil && isWorker(a) {
					model, ok := cur[a.Id]
					if !ok {
						model = agentModel(a)
					}
					w.markDirect(agentRatingKeyV(a, model, curVer[a.Id]), a.Id)
				}
				return
			}
			if m.GetType() != v1.MessageType_MESSAGE_TYPE_FAILED || ev.Time == nil || !in(ev.Time.AsTime()) {
				return
			}
			a := byID[m.GetFrom().GetId()]
			if a == nil || !isWorker(a) || ratingsInfraFailRE.MatchString(m.Body) {
				return // a limit, login, CLI, tool or network failure says nothing of the model
			}
			model, ok := cur[a.Id]
			if !ok {
				model = agentModel(a)
			}
			w.incident(agentRatingKeyV(a, model, curVer[a.Id]), &v1.RatingIncident{At: ev.Time, What: "failed", RunId: a.RunId,
				Agent: a.Name, Detail: truncRunes(firstLine(strings.TrimSpace(m.Body)), 200)}, 1)
			w.markDirect(agentRatingKeyV(a, model, curVer[a.Id]), a.Id)
		}
	})
	if err != nil {
		return nil, err
	}

	closedSeen := map[string]bool{}
	for _, a := range agents {
		if !isWorker(a) {
			continue
		}
		prs, perr := r.AgentPRs(a.Id)
		if perr != nil {
			continue
		}
		for _, p := range prs {
			pk := store.PRKey(p.Url)
			lr, ok := lastRounds[pk]
			if p.State != "closed" || !ok || closedSeen[pk] {
				continue // open, merged, never reviewed in the window (nothing places the close), or counted under another owner
			}
			closedSeen[pk] = true
			w.incident(lr.key, &v1.RatingIncident{At: timestamppb.New(lr.at), What: "closed unmerged",
				RunId: lr.run, Agent: lr.author, Pr: p.Url, Detail: "placed at its last review round"}, 1)
		}
	}

	finalizeRatingCells(w, since, until)
	out := make([]*v1.RatingCell, 0, len(w.cells))
	for _, a := range w.cells {
		a.cell.Prs = int64(len(a.prs))
		out = append(out, a.cell)
	}
	rateCells(out)
	return out, nil
}

func (a *ratingAcc) key() ratingKey {
	return ratingKey{cli: a.cell.Cli, model: a.cell.Model, job: a.cell.Job, level: a.cell.Level, version: a.cell.Version}
}

// finalizeRatingCells sets each cell's expected, serious, value (serious against expected, 1 is average) and call
// under the strong-evidence thresholds. Expected comes only from other models' work: a cell is compared with
// itself, never with its own numbers, and another version of the same model counts as its own work too. The pool
// widens, in order, from same job, level, size band and first reviewer (reviewer strictness and the work given),
// to same job, level and band, to same job and band, to any job and level of the band; a widening step counts
// only with at least ratingsMinOthers other models' PRs or reviews, and a PR with none is not comparable and
// counts toward no minimum.
func finalizeRatingCells(w *ratingWalk, since, until time.Time) {
	type poolAgg struct {
		serious int64
		n       int64
	}
	type modelKey struct{ cli, model string }
	poolKeys := func(job, level, reviewer string, band int) []string {
		return []string{
			job + "|" + level + "|" + reviewer + "|" + fmt.Sprint(band),
			job + "|" + level + "||" + fmt.Sprint(band),
			job + "||" + fmt.Sprint(band),
			"||" + fmt.Sprint(band),
		}
	}
	add := func(pools map[string]map[modelKey]*poolAgg, keys []string, mk modelKey, serious int64) {
		for _, k := range keys {
			byModel := pools[k]
			if byModel == nil {
				byModel = map[modelKey]*poolAgg{}
				pools[k] = byModel
			}
			p := byModel[mk]
			if p == nil {
				p = &poolAgg{}
				byModel[mk] = p
			}
			p.serious += serious
			p.n++
		}
	}
	authorPool := map[string]map[modelKey]*poolAgg{}
	reviewerPool := map[string]map[modelKey]*poolAgg{}
	for _, a := range w.cells {
		mk := modelKey{cli: a.cell.Cli, model: a.cell.Model}
		if a.cell.Job == string(routing.Review) {
			for _, rd := range a.rev {
				if rd.band >= 0 {
					add(reviewerPool, poolKeys(a.cell.Job, a.cell.Level, "", rd.band), mk, rd.blocking)
				}
			}
			continue
		}
		for _, d := range a.detail {
			if b := sizeBand(d.lines); b >= 0 {
				add(authorPool, poolKeys(a.cell.Job, a.cell.Level, d.reviewer, b), mk, d.blocking)
			}
		}
	}
	others := func(pools map[string]map[modelKey]*poolAgg, keys []string, own modelKey) (float64, bool) {
		for _, k := range keys {
			var n, ser int64
			for mk, p := range pools[k] {
				if mk != own {
					n += p.n
					ser += p.serious
				}
			}
			if n >= ratingsMinOthers {
				return float64(ser) / float64(n), true
			}
		}
		return 0, false
	}
	// Precompute each detail's expected from other models' work.
	for _, a := range w.cells {
		mk := modelKey{cli: a.cell.Cli, model: a.cell.Model}
		if a.cell.Job == string(routing.Review) {
			for i := range a.rev {
				if a.rev[i].band >= 0 {
					a.rev[i].exp, a.rev[i].comparable = others(reviewerPool, poolKeys(a.cell.Job, a.cell.Level, "", a.rev[i].band), mk)
				}
			}
			continue
		}
		for _, d := range a.detail {
			if b := sizeBand(d.lines); b >= 0 {
				d.exp, d.comparable = others(authorPool, poolKeys(a.cell.Job, a.cell.Level, d.reviewer, b), mk)
			}
		}
	}
	mid := since.Add(until.Sub(since) / 2)
	ratio := func(obs, exp float64) float64 {
		if exp <= 0 {
			return 0
		}
		return obs / exp
	}
	for _, a := range w.cells {
		c := a.cell
		c.Workers = int64(len(a.workers))
		// Size-band counts for the shared evidence (unknown sizes left out).
		if c.Job == string(routing.Review) {
			counts, serious := make([]int64, 4), make([]int64, 4)
			for _, rd := range a.rev {
				if rd.band >= 0 {
					counts[rd.band]++
					serious[rd.band] += rd.blocking
				}
			}
			c.ReviewerBands = &v1.RatingBands{Counts: counts, Serious: serious}
		} else {
			counts, serious := make([]int64, 4), make([]int64, 4)
			for _, d := range a.detail {
				if b := sizeBand(d.lines); b >= 0 {
					counts[b]++
					serious[b] += d.blocking
				}
			}
			c.AuthorBands = &v1.RatingBands{Counts: counts, Serious: serious}
		}
		if c.Job == string(routing.Review) {
			var obs, exp float64
			var obs0, exp0, obs1, exp1 float64
			known := 0
			for _, rd := range a.rev {
				if !rd.comparable {
					continue
				}
				known++
				obs += float64(rd.blocking)
				exp += rd.exp
				if rd.at.Before(mid) {
					obs0 += float64(rd.blocking)
					exp0 += rd.exp
				} else {
					obs1 += float64(rd.blocking)
					exp1 += rd.exp
				}
			}
			c.KnownSizePrs = int64(known)
			c.Serious = int64(obs)
			c.Expected = exp
			if exp > 0 {
				c.Value = ratio(obs, exp)
			}
			switch {
			case known < ratingsMinN || len(a.workers) < ratingsMinWorkers || exp <= 0:
				c.Call = ratingFew
			case c.Value <= 1/ratingsRatioHigh && ratio(obs0, exp0) <= 1/ratingsRatioHalf && ratio(obs1, exp1) <= 1/ratingsRatioHalf && exp0 > 0 && exp1 > 0:
				c.Call = ratingTooHigh
			default:
				c.Call = ratingKeep
			}
			continue
		}
		var obs, exp float64
		var obs0, exp0, obs1, exp1 float64
		known := 0
		for _, d := range a.detail {
			if !d.comparable {
				continue
			}
			known++
			obs += float64(d.blocking)
			exp += d.exp
			if d.at.Before(mid) {
				obs0 += float64(d.blocking)
				exp0 += d.exp
			} else {
				obs1 += float64(d.blocking)
				exp1 += d.exp
			}
		}
		c.KnownSizePrs = int64(known)
		c.Serious = int64(obs)
		c.Expected = exp
		if exp > 0 {
			c.Value = ratio(obs, exp)
		}
		aboveRating := levelRank(c.Level) > levelRank(c.Rating) && c.Rating != ""
		// Too-low counts only comparable work over 300 lines, picked above the rating.
		var loObs, loExp, loObs0, loExp0, loObs1, loExp1 float64
		loKnown := 0
		loWorkers := map[string]bool{}
		if aboveRating {
			for _, d := range a.detail {
				if !d.comparable || d.lines <= 300 {
					continue
				}
				loKnown++
				loWorkers[d.authorID] = true
				loObs += float64(d.blocking)
				loExp += d.exp
				if d.at.Before(mid) {
					loObs0 += float64(d.blocking)
					loExp0 += d.exp
				} else {
					loObs1 += float64(d.blocking)
					loExp1 += d.exp
				}
			}
		}
		switch {
		case known < ratingsMinN || len(a.workers) < ratingsMinWorkers || exp <= 0:
			c.Call = ratingFew
		case c.Value >= ratingsRatioHigh && ratio(obs0, exp0) >= ratingsRatioHalf && ratio(obs1, exp1) >= ratingsRatioHalf && exp0 > 0 && exp1 > 0 && len(a.direct) >= ratingsDirectMin:
			c.Call = ratingTooHigh
		case aboveRating && loKnown >= ratingsMinN && len(loWorkers) >= ratingsMinWorkers && loExp > 0 && loExp0 > 0 && loExp1 > 0 &&
			ratio(loObs, loExp) <= 1/ratingsRatioHigh && ratio(loObs0, loExp0) <= 1/ratingsRatioHalf && ratio(loObs1, loExp1) <= 1/ratingsRatioHalf:
			c.Call = ratingTooLow
		default:
			c.Call = ratingKeep
		}
	}
}

// rateCells sets each cell's peer median (other models of the same job and level, by value), its guidance
// (rateGuided), and sorts the cells.
func rateCells(cells []*v1.RatingCell) {
	rateGuided(cells)
	type group struct{ job, level string }
	peers := map[group][]*v1.RatingCell{}
	for _, c := range cells {
		peers[group{c.Job, c.Level}] = append(peers[group{c.Job, c.Level}], c)
	}
	for _, c := range cells {
		var others []float64
		for _, p := range peers[group{c.Job, c.Level}] {
			if p != c && p.Expected > 0 {
				others = append(others, p.Value)
			}
		}
		if len(others) > 0 {
			c.Peer, c.HasPeer = median(others), true
		}
		sort.Slice(c.Incidents, func(i, j int) bool { return c.Incidents[i].At.AsTime().Before(c.Incidents[j].At.AsTime()) })
	}
	sort.Slice(cells, func(i, j int) bool {
		a, b := cells[i], cells[j]
		if a.Job != b.Job {
			return a.Job < b.Job
		}
		if a.Level != b.Level {
			return a.Level < b.Level
		}
		an, bn := a.KnownSizePrs, b.KnownSizePrs
		if a.Job == string(routing.Review) {
			an, bn = a.Reviews, b.Reviews
		}
		if an != bn {
			return an > bn
		}
		if a.Cli != b.Cli {
			return a.Cli < b.Cli
		}
		if a.Model != b.Model {
			return a.Model < b.Model
		}
		return a.Version < b.Version
	})
}

// isWorker is a change worker of the host's own (a peer's asker, a reviewer or a remote mirror is not one).
func isWorker(a *v1.Agent) bool {
	return a.Role == v1.AgentRole_AGENT_ROLE_WORKER && !a.Peer && a.HostId == "" && !a.Bridge
}

func median(v []float64) float64 {
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	if len(s)%2 == 1 {
		return s[len(s)/2]
	}
	return (s[len(s)/2-1] + s[len(s)/2]) / 2
}

// ratingsWindow parses a request's window: since defaults to 30 days back, until to now.
func (d *Daemon) ratingsWindow(sinceText, untilText string) (since, until time.Time, err error) {
	now := d.nowTime()
	since, until = now.Add(-ratingsDefaultWindow), now
	if strings.TrimSpace(sinceText) != "" {
		if since, err = ParseSince(sinceText, now); err != nil {
			return
		}
	}
	if strings.TrimSpace(untilText) != "" {
		if until, err = ParseSince(untilText, now); err != nil {
			return
		}
	}
	if !since.Before(until) {
		err = invalid("--since %s is not before --until %s", sinceText, untilText)
	}
	return
}

// ratingsCaller refuses a guest run's bridge root (and the agents of a barred guest run): the report reads every run
// of the host.
func (d *Daemon) ratingsCaller(ctx context.Context, r store.Reader) error {
	if a := auth.ActorFrom(ctx); a != nil && IsAgent(a.Class) {
		ag, err := r.GetAgent(a.Id)
		if err != nil || d.guestBarred(r, ag) {
			return denied("a guest run's agents may not read the host's ratings")
		}
	}
	return nil
}

// GetRatings reports how each rated model did on this host, per job and level, beside its peers.
func (d *Daemon) GetRatings(ctx context.Context, req *connect.Request[v1.GetRatingsRequest]) (*connect.Response[v1.GetRatingsResponse], error) {
	r := d.store.Read(ctx)
	if err := d.ratingsCaller(ctx, r); err != nil {
		return nil, err
	}
	since, until, err := d.ratingsWindow(req.Msg.Since, req.Msg.Until)
	if err != nil {
		return nil, err
	}
	cells, err := d.ratingCells(r, since, until)
	if err != nil {
		return nil, err
	}
	resp := &v1.GetRatingsResponse{Scope: fmt.Sprintf("this host, %s to %s", since.Local().Format("2006-01-02 15:04"), until.Local().Format("2006-01-02 15:04"))}
	hidden := 0
	for _, c := range cells {
		if req.Msg.All || (c.Call != ratingKeep && c.Call != ratingFew) || len(c.Incidents) > 0 ||
			len(c.Notes) > 0 || guidedStandsOut(c) {
			resp.Cells = append(resp.Cells, c)
		} else {
			hidden++
		}
	}
	if hidden > 0 {
		resp.Notes = append(resp.Notes, fmt.Sprintf("%d cells with nothing to act on are hidden (--all shows them)", hidden))
	}
	resp.Notes = append(resp.Notes,
		fmt.Sprintf("value is serious findings against the pooled expected for the same size band (1 is average); a cell is named only with %d compared PRs or reviews (expected from other models' work alone, widened from same job, level, band and first reviewer down to any job and level of the band; too thin, not comparable) from %d workers, at least %.1fx (or at most 1/%.1f) the expected, and at least 1.2x (or at most 1/1.2) in both halves, and a builder also at least %d direct failures from different workers; `too low` for a builder counts only work over 300 lines picked above its rating", ratingsMinN, ratingsMinWorkers, ratingsRatioHigh, ratingsRatioHigh, ratingsDirectMin),
		"cells are split by model version when the CLI reports one; unknown-size work is shown but not judged; review cells count serious findings, not the share agreed (most verdicts are the PR author's own)",
		"a model rated too low gets no work and never shows here: settle that with a paired calibration (ORCHESTRATE.md, \"Ratings\")",
		"reviewer recall (bugs a review missed) is not measured",
		"guided: the lead's or user's answers, infos and queued prompts plus work sent back (a plan replaced before approval, a task sent with --redo), per task; a task after a done without --redo is a follow-up (advice beside the call, never part of it; a hard task needs more help whatever the model); notes are the lead's (`mesh ratings-note`)")
	return connect.NewResponse(resp), nil
}
