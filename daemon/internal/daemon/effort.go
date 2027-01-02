package daemon

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/agy"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/routing"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// reviewEffort is the effort a fresh reviewer runs at when its caller names none: a relay step's own
// (`review.effort.relay`, the same for every CLI: a risky PR's reviewers go deep), else its CLI's and tier's
// (`tiers.<kind>.<tier>.review_effort`: Opus at medium, Sonnet at high, and so on). A tier the CLI doesn't have
// gives "", which the spawn then refuses with the tier error. An `@<profile>` key takes the profile's
// `review_effort`, else its base tier's.
func (d *Daemon) reviewEffort(r store.Reader, kind, tier string, relay bool) (string, error) {
	if relay {
		return d.settingString(r, "review.effort.relay")
	}
	if strings.HasPrefix(tier, "@") {
		rt, err := d.resolveRoute(r, kind, tier)
		if err != nil {
			return "", err
		}
		return rt.ReviewEffort, nil
	}
	key := "tiers." + kind + "." + tier + ".review_effort"
	if _, ok := d.schema.Lookup(key); !ok {
		return "", nil
	}
	return d.settingString(r, key)
}

// execEffort is the effort a planned task executes at when `mesh approve` picks the tier without one
// (`tiers.<kind>.<tier>.exec_effort`): "" when the tier has none, which leaves the tier's own effort. An
// `@<profile>` key takes the profile's `exec_effort`, else its base tier's.
func (d *Daemon) execEffort(r store.Reader, kind, tier string) (string, error) {
	if strings.HasPrefix(tier, "@") {
		rt, err := d.resolveRoute(r, kind, tier)
		if err != nil {
			return "", err
		}
		return rt.ExecEffort, nil
	}
	key := "tiers." + kind + "." + tier + ".exec_effort"
	if _, ok := d.schema.Lookup(key); !ok {
		return "", nil
	}
	return d.settingString(r, key)
}

// effortKey is the `models.efforts` key for a model on a CLI, by the name a chain uses it by: the family
// for Claude and agy (`opus`, `neon`), the full id for OpenCode (`opencode-go/<model>`, `opencode/<model>`).
func effortKey(kind, model string) string {
	m := strings.TrimSpace(model)
	if m == "" {
		return ""
	}
	if kind == opencode.Kind || strings.HasPrefix(m, "opencode/") || strings.HasPrefix(m, opencodeGoPrefix) {
		return m
	}
	if kind == agy.Kind {
		if fam, ok := agy.ModelFamily(m); ok {
			return fam
		}
	}
	low := strings.ToLower(m)
	for _, fam := range []string{"opus", "sonnet", "haiku", "fable"} {
		if strings.Contains(low, fam) {
			return fam
		}
	}
	if fam, ok := agy.ModelFamily(m); ok {
		return fam
	}
	return m
}

// effortsMap is the effective `models.efforts`: model → job → effort (or `skip`).
func (d *Daemon) effortsMap(r store.Reader) map[string]map[string]string {
	out := map[string]map[string]string{}
	v, ok := d.rawSetting(r, "models.efforts")
	if !ok {
		return out
	}
	m, ok := v.(map[string]any)
	if !ok {
		return out
	}
	for model, jv := range m {
		jobs, ok := jv.(map[string]any)
		if !ok {
			continue
		}
		inner := map[string]string{}
		for job, ev := range jobs {
			if s, ok := ev.(string); ok {
				inner[job] = s
			}
		}
		out[model] = inner
	}
	return out
}

// effortJobAliases are the `models.efforts` job names that read as job, after job itself: the old
// size names for a review, `trivial` for a build, and `research` for a lookup or understand (and the
// two new jobs for an old `research` record).
func effortJobAliases(job string) []string {
	switch job {
	case "review":
		return []string{"review_small", "review_large", "review_risky"}
	case "build":
		return []string{"trivial"}
	case "lookup", "understand":
		return []string{"research"}
	case "research":
		return []string{"lookup", "understand"}
	case "review_small", "review_large", "review_risky":
		return []string{"review"}
	case "trivial":
		return []string{"build"}
	}
	return nil
}

// mappedEffort is the `models.efforts` entry for a model and job: the effort, or "skip". The old job
// names read as the new ones (`review_small`, `review_large` and `review_risky` as `review`, and
// `trivial` as `build`), so a pin written before the catalog still applies.
func (d *Daemon) mappedEffort(r store.Reader, kind, model, job string) (string, bool) {
	if job == "" || model == "" {
		return "", false
	}
	m := d.effortsMap(r)
	jobs := append([]string{job}, effortJobAliases(job)...)
	for _, key := range effortKeyCandidates(kind, model) {
		if jm, ok := m[key]; ok {
			for _, j := range jobs {
				if e, ok := jm[j]; ok {
					return e, true
				}
			}
		}
	}
	return "", false
}

// effortKeyCandidates are the map keys to try for a model, in order: its own key, then the same model
// under the other OpenCode provider prefix (the feed lists Ember and Savant under both).
func effortKeyCandidates(kind, model string) []string {
	key := effortKey(kind, model)
	out := []string{key}
	if strings.HasPrefix(key, opencodeGoPrefix) {
		out = append(out, "opencode/"+strings.TrimPrefix(key, opencodeGoPrefix))
	} else if strings.HasPrefix(key, "opencode/") {
		out = append(out, opencodeGoPrefix+strings.TrimPrefix(key, "opencode/"))
	}
	return out
}

// skipForJob reports whether `models.efforts` passes over this model for this job in a chain walk.
func (d *Daemon) skipForJob(r store.Reader, kind, model, job string) bool {
	e, ok := d.mappedEffort(r, kind, model, job)
	return ok && e == "skip"
}

// levelsFor is the levels a model really offers: the listing's (`offeredEfforts`) intersected with its
// `levels` fact when it has one. Empty means nothing constrains it (Claude takes all five).
func (d *Daemon) levelsFor(ctx context.Context, r store.Reader, kind, model string) []string {
	var off map[string]map[string][]string
	if d != nil {
		off = d.offeredEfforts(ctx, false)
	}
	return d.levelsOffered(r, off, kind, model)
}

// levelsOffered is levelsFor on listings already read (`offeredEfforts`), for a caller asking about many models.
func (d *Daemon) levelsOffered(r store.Reader, off map[string]map[string][]string, kind, model string) []string {
	var offered []string
	if d != nil {
		switch kind {
		case agy.Kind:
			if byModel, ok := off[agy.Kind]; ok {
				offered = byModel[effortKey(kind, model)]
				if len(offered) == 0 {
					offered = byModel[model]
				}
			}
		case opencode.Kind:
			if byModel, ok := off[opencode.Kind]; ok {
				offered = byModel[model]
				if len(offered) == 0 {
					if i := strings.LastIndex(model, "/"); i >= 0 {
						offered = byModel[model[i+1:]]
					}
				}
			}
		}
	}
	var facts []string
	for _, key := range effortKeyCandidates(kind, model) {
		if f := d.factsFor(r, key); len(f.levels) > 0 {
			facts = f.levels
			break
		}
	}
	offered = orderedLevels(offered)
	facts = orderedLevels(facts)
	switch {
	case len(offered) == 0:
		return facts
	case len(facts) == 0:
		return offered
	default:
		var both []string
		for _, l := range offered {
			if slices.Contains(facts, l) {
				both = append(both, l)
			}
		}
		return both
	}
}

// orderedLevels puts levels in canonical order (low..max), dropping anything unknown or repeated.
func orderedLevels(levels []string) []string {
	var out []string
	for _, l := range settings.Efforts {
		if slices.Contains(levels, l) {
			out = append(out, l)
		}
	}
	return out
}

// fitEffort is the nearest level the model offers to effort, ties going up (medium on Savant or
// DeepSeek becomes high, as their APIs alias it). An empty offered list leaves effort unchanged, as does
// an effort already offered. The note says what changed, "" when nothing did.
func (d *Daemon) fitEffort(ctx context.Context, r store.Reader, kind, model, effort string) (fitted, note string) {
	if effort == "" || !validEffort(effort) {
		return effort, ""
	}
	levels := d.levelsFor(ctx, r, kind, model)
	if len(levels) == 0 || slices.Contains(levels, effort) {
		return effort, ""
	}
	idx := slices.Index(settings.Efforts, effort)
	best, bestDist := "", len(settings.Efforts)+1
	for _, l := range levels {
		dist := idx - slices.Index(settings.Efforts, l)
		if dist < 0 {
			dist = -dist
		}
		// `<=` keeps the later (higher) level on a tie.
		if dist <= bestDist {
			best, bestDist = l, dist
		}
	}
	return best, fmt.Sprintf("effort %s → %s: %s offers %s", effort, best, model, strings.Join(levels, ", "))
}

// jobEffort is the effort a picked model runs at for a job: a named effort wins, else
// `models.efforts[model][job]` (the user's pin), else the catalog cell's effort, else the fallback
// (its tier's effort, `exec_effort`, `review_effort` or its role's). The result is fitted to the
// levels the model offers. A `skip` entry does not stop a model that was picked (named outright, or
// left when a chain had nothing else): the catalog or fallback applies.
func (d *Daemon) jobEffort(ctx context.Context, r store.Reader, kind, model, job, named, fallback, mode string) (effort, note string) {
	return d.jobEffortCat(ctx, r, kind, model, job, named, fallback, "", mode)
}

// jobEffortCat is jobEffort with the picked candidate's catalog effort already known (a computed
// chain's per-model effort at the pick's level): it sits between the pin and the fallback. The mode's
// `effort_step` shifts that catalog (or fallback) effort last, on good-enough jobs only: never a named
// effort, never a `models.efforts` pin, and never lead, plan or the security pass (the strength jobs).
// An empty mode reads as the host's. The pick's level is not known here: jobEffortAt takes it.
func (d *Daemon) jobEffortCat(ctx context.Context, r store.Reader, kind, model, job, named, fallback, catalogEffort, mode string) (effort, note string) {
	return d.jobEffortAt(ctx, r, kind, model, job, "", named, fallback, catalogEffort, mode)
}

// jobEffortAt is jobEffortCat at a known catalog level (`light`, `mid` or `strong`; "" when the pick has
// none, as a named model's): the catalog cell is read at that level first, and a strong pick takes no mode
// effort step (a mode shapes good-enough picks only, as its band does).
func (d *Daemon) jobEffortAt(ctx context.Context, r store.Reader, kind, model, job, level, named, fallback, catalogEffort, mode string) (effort, note string) {
	effort = named
	if effort == "" {
		if mapped, ok := d.mappedEffort(r, kind, model, job); ok && mapped != "skip" {
			effort = mapped
		} else {
			if catalogEffort != "" {
				effort = catalogEffort
			} else if ce := d.catalogEffortForModel(r, kind, model, job, level); ce != "" {
				effort = ce
			} else {
				effort = fallback
			}
			if goodEnoughJob(job) && level != routing.Strong.String() {
				effort = shiftEffort(effort, d.modeEffortStep(r, mode))
			}
		}
	}
	return d.fitEffort(ctx, r, kind, model, effort)
}

// levelOfRoute is the catalog level a route key (a tier, or `@<profile>`) picks at: "" for no route (a named
// model), the profile's base tier for a profile.
func (d *Daemon) levelOfRoute(r store.Reader, kind, key string) string {
	if key == "" {
		return ""
	}
	if strings.HasPrefix(key, "@") {
		rt, err := d.resolveRoute(r, kind, key)
		if err != nil || rt.Tier == "" {
			return ""
		}
		key = rt.Tier
	}
	return levelOfTier(key).String()
}

// effortForAgent is the effort an agent runs a model at after a move (a switch, a limit move, `--next`): its own
// job at the level of the route it is on now, in its run's mode.
func (d *Daemon) effortForAgent(ctx context.Context, r store.Reader, a *v1.Agent, kind, model, fallback, mode string) string {
	e, _ := d.jobEffortAt(ctx, r, kind, model, a.Job, d.levelOfRoute(r, kind, phaseRoute(a)), "", fallback, "", mode)
	return e
}

// goodEnoughJob reports whether job takes a mode's effort step: the good-enough jobs (builds, lookups
// and research, standard reviews), never plan or the risky review that carries the security pass.
func goodEnoughJob(job string) bool {
	switch job {
	case "build", "build_ui", "trivial", "lookup", "understand", "research", "review", "review_small", "review_large":
		return true
	}
	return settings.IsJudgeKind(job)
}

// shiftEffort moves effort by step levels in `settings.Efforts`, clamped to the ladder's ends. An
// effort that is not a level ("" included) is left alone.
func shiftEffort(effort string, step int) string {
	if step == 0 {
		return effort
	}
	i := slices.Index(settings.Efforts, effort)
	if i < 0 {
		return effort
	}
	i += step
	if i < 0 {
		i = 0
	}
	if i >= len(settings.Efforts) {
		i = len(settings.Efforts) - 1
	}
	return settings.Efforts[i]
}

// effortForModel is jobEffort for the reserve checks: the effort a model would run at for a job given a
// fallback, with no named effort.
func (d *Daemon) effortForModel(ctx context.Context, r store.Reader, kind, model, job, fallback string) string {
	e, _ := d.jobEffort(ctx, r, kind, model, job, "", fallback, "") // "" mode: the host's
	return e
}

// effortJobOf is the job (`models.efforts`) of an agent being spawned: a root or a planning spawn
// plans, an asker, understand or researcher researches, a reviewer reviews (the size and tier decide
// which review job; a direct spawn names no size, so a strong tier is risky and any other is large),
// execution builds UI work at any tier, else the light tier is trivial and the rest builds. `override` (an internal
// reviewer's own) wins.
func effortJobOf(role string, plan bool, tier string, ui bool, override string) string {
	if override != "" {
		return override
	}
	switch role {
	case "researcher", "asker":
		return "research"
	case "reviewer":
		if tier == "strong" {
			return "review_risky"
		}
		return "review_large"
	case "root":
		return "plan"
	}
	if plan {
		return "plan"
	}
	if ui {
		return "build_ui" // UI work at any tier: the catalog rates build_ui per level, light included
	}
	if tier == "light" {
		return "trivial"
	}
	return "build"
}

// reviewJobOf is the effort job of a review: a relay step, a security review or a strong-tier review is
// risky, a large PR is large, and anything else (trivial, small) is small.
func reviewJobOf(size, tier string, relay, security bool) string {
	if relay || security || tier == "strong" {
		return "review_risky"
	}
	if size == "large" {
		return "review_large"
	}
	return "review_small"
}

// spawnFallbackKey carries an internal spawn's fallback effort (a reviewer's, e.g. a relay step's) through
// the context: `SpawnAgentRequest` has no fallback field, and a named effort would bypass the map.
type spawnFallbackKey struct{}

// withSpawnFallback marks ctx so SpawnAgent uses effort as its reviewer fallback instead of deriving one.
func withSpawnFallback(ctx context.Context, effort string) context.Context {
	if effort == "" {
		return ctx
	}
	return context.WithValue(ctx, spawnFallbackKey{}, effort)
}

func spawnFallback(ctx context.Context) string {
	s, _ := ctx.Value(spawnFallbackKey{}).(string)
	return s
}

// spawnChainTierKey carries a reviewer's tier through an internal spawn when its named model came from that tier's
// chain: the agent keeps the tier so `nextOnChain` and `mesh switch --next` can walk the chain. A user's
// `mesh spawn --model` never sets it, so a named model keeps its "no chain" rule.
type spawnChainTierKey struct{}

func withSpawnChainTier(ctx context.Context, tier string) context.Context {
	if tier == "" {
		return ctx
	}
	return context.WithValue(ctx, spawnChainTierKey{}, tier)
}

func spawnChainTier(ctx context.Context) string {
	s, _ := ctx.Value(spawnChainTierKey{}).(string)
	return s
}

// spawnUsableKey marks an internal reviewer spawn whose model the daemon picked (a review slot, a security pass): such
// a spawn is refused rather than started on a model that is held or spent on the account it would run on, unlike a
// model a caller named, which runs with a note that it may fail again.
type spawnUsableKey struct{}

func withSpawnUsable(ctx context.Context) context.Context {
	return context.WithValue(ctx, spawnUsableKey{}, true)
}

func spawnUsable(ctx context.Context) bool {
	b, _ := ctx.Value(spawnUsableKey{}).(bool)
	return b
}

// peakNow reports whether now (UTC) falls in any of the model's `peak_utc` windows. Unconfirmed
// telemetry for OpenCode Go's paid DeepSeek; the fact is pinnable in `models.facts`.
func (d *Daemon) peakNow(r store.Reader, kind, model string, now time.Time) bool {
	active, _, _ := d.peakState(r, kind, model, now)
	return active
}

// peakState reports whether now (UTC) falls in any of the model's `peak_utc` windows, and when the
// active ones began and end (the earliest start, the latest end, both UTC).
func (d *Daemon) peakState(r store.Reader, kind, model string, now time.Time) (active bool, start, end time.Time) {
	now = now.UTC()
	for _, key := range effortKeyCandidates(kind, model) {
		for _, w := range d.factsFor(r, key).peakUTC {
			pw, ok := parsePeakWindow(w)
			if !ok || !pw.activeAt(now) {
				continue
			}
			active = true
			if at := peakDayTime(now, pw.lo); start.IsZero() || at.Before(start) {
				start = at
			}
			if at := peakDayTime(now, pw.hi); at.After(end) {
				end = at
			}
		}
	}
	return active, start, end
}

// peakChoice is a default pick's model being inside its peak window: the model and when the window ends (UTC).
type peakChoice struct {
	kind, model string
	releaseAt   time.Time
	// patient is why a patient round waits for this reviewer's free or local model instead (patientPickWait): its
	// engine's reason or the hold; releaseAt is then when the round looks again. "" for a peak window.
	patient string
	// limit: every model that could review is at a limit, on any pace; patient names this one, the first back.
	limit bool
	// locals are the patient local models waited for (patientPickWait): each keeps its slot reserved while a round is queued.
	locals []string
}

func (p peakChoice) ok() bool { return p.model != "" }

// sooner is the one of two peak choices whose window ends first; a zero one never wins.
func (p peakChoice) sooner(q peakChoice) peakChoice {
	out := p
	if !p.ok() || q.ok() && q.releaseAt.Before(p.releaseAt) {
		out = q
	}
	out.locals = append(append([]string(nil), p.locals...), q.locals...)
	return out
}

// peakOf is model's open peak window, zero (not ok) outside one.
func (d *Daemon) peakOf(r store.Reader, kind, model string) peakChoice {
	if model == "" {
		return peakChoice{}
	}
	active, _, end := d.peakState(r, kind, model, d.nowTime())
	if !active {
		return peakChoice{}
	}
	return peakChoice{kind: kind, model: model, releaseAt: end}
}

// offPeakFirst is the list with the entries on a model in a peak window moved behind the others, each part in its
// order, so a default pick takes one only when nothing else can run.
func offPeakFirst[T any](d *Daemon, r store.Reader, list []T, route func(T) (kind, model string)) []T {
	var off, on []T
	for _, x := range list {
		if kind, model := route(x); d.peakOf(r, kind, model).ok() {
			on = append(on, x)
		} else {
			off = append(off, x)
		}
	}
	return append(off, on...)
}

// peakWhy says a model is in a peak window, when it ends and how to run it anyway.
func (d *Daemon) peakWhy(p peakChoice) string {
	if p.limit {
		return fmt.Sprintf("%s %s, and no other model can review now, so the round waits (looked at again at %s)",
			routePickName(p.kind, p.model), p.patient, holdWhen(p.releaseAt, d.nowTime()))
	}
	if p.patient != "" {
		return fmt.Sprintf("patient pace: %s %s, so the round waits (looked at again at %s) rather than take a paid reviewer; name a reviewer model or set the run's pace to normal to run it now",
			routePickName(p.kind, p.model), p.patient, holdWhen(p.releaseAt, d.nowTime()))
	}
	return fmt.Sprintf("%s is in a peak window until %s (pass --model %s to run it now)", p.model, holdWhen(p.releaseAt, d.nowTime()), p.model)
}

// peakError is the FailedPrecondition for a default pick whose only usable model is in a peak window.
func (d *Daemon) peakError(p peakChoice) error {
	return failedPrecondition("%s and nothing else can run this: ask again then", d.peakWhy(p))
}

var peakDayIdx = map[string]int{"Mon": 0, "Tue": 1, "Wed": 2, "Thu": 3, "Fri": 4, "Sat": 5, "Sun": 6}

// peakWindow is a parsed `peak_utc` window: days from..to inclusive (Monday=0) and minutes
// [lo, hi) of the UTC day (no cross-midnight, hi <= lo is never active).
type peakWindow struct {
	from, to int
	lo, hi   int
}

// parsePeakWindow parses a window like "Mon-Fri 01:00-04:00" (or one day).
func parsePeakWindow(w string) (peakWindow, bool) {
	day, rest, ok := strings.Cut(w, " ")
	if !ok {
		return peakWindow{}, false
	}
	loS, hiS, ok := strings.Cut(rest, "-")
	if !ok {
		return peakWindow{}, false
	}
	parse := func(s string) (int, bool) {
		h, m, ok := strings.Cut(s, ":")
		if !ok || len(h) != 2 || len(m) != 2 {
			return 0, false
		}
		var hv, mv int
		if _, err := fmt.Sscanf(s, "%d:%d", &hv, &mv); err != nil || hv < 0 || hv > 23 || mv < 0 || mv > 59 {
			return 0, false
		}
		return hv*60 + mv, true
	}
	lo, ok1 := parse(loS)
	hi, ok2 := parse(hiS)
	if !ok1 || !ok2 || hi <= lo {
		return peakWindow{}, false
	}
	pw := peakWindow{lo: lo, hi: hi}
	if a, b, ok := strings.Cut(day, "-"); ok {
		ai, aok := peakDayIdx[a]
		bi, bok := peakDayIdx[b]
		if !aok || !bok || ai > bi {
			return peakWindow{}, false
		}
		pw.from, pw.to = ai, bi
	} else if di, ok := peakDayIdx[day]; ok {
		pw.from, pw.to = di, di
	} else {
		return peakWindow{}, false
	}
	return pw, true
}

func (p peakWindow) activeAt(t time.Time) bool {
	day := (int(t.Weekday()) + 6) % 7 // Monday is 0
	if day < p.from || day > p.to {
		return false
	}
	mins := t.Hour()*60 + t.Minute()
	return mins >= p.lo && mins < p.hi
}

func peakDayTime(day time.Time, mins int) time.Time {
	y, m, d := day.Date()
	return time.Date(y, m, d, mins/60, mins%60, 0, 0, time.UTC)
}
