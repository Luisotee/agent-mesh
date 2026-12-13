package daemon

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/agy"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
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

// mappedEffort is the `models.efforts` entry for a model and job: the effort, or "skip".
func (d *Daemon) mappedEffort(r store.Reader, kind, model, job string) (string, bool) {
	if job == "" || model == "" {
		return "", false
	}
	m := d.effortsMap(r)
	for _, key := range effortKeyCandidates(kind, model) {
		if jobs, ok := m[key]; ok {
			if e, ok := jobs[job]; ok {
				return e, true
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
	var offered []string
	if d != nil {
		off := d.offeredEfforts(ctx, false)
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

// stepDownEffort is effort one level lower within the model's own offered levels (its lowest offered level
// is the floor), fitted first as in fitEffort. With no levels known it steps down the canonical list. The
// budget shaping of a lead chain entry uses it: the same CLI and model, one level cheaper.
func (d *Daemon) stepDownEffort(ctx context.Context, r store.Reader, kind, model, effort string) string {
	if effort == "" || !validEffort(effort) {
		return effort
	}
	fitted, _ := d.fitEffort(ctx, r, kind, model, effort)
	levels := d.levelsFor(ctx, r, kind, model)
	if len(levels) == 0 {
		if i := slices.Index(settings.Efforts, fitted); i > 0 {
			return settings.Efforts[i-1]
		}
		return fitted
	}
	if i := slices.Index(levels, fitted); i > 0 {
		return levels[i-1]
	}
	if len(levels) > 0 && slices.Contains(levels, fitted) {
		return fitted // already at the lowest level the model offers
	}
	return fitted
}

// jobEffort is the effort a picked model runs at for a job: a named effort wins, else
// `models.efforts[model][job]`, else the fallback (its tier's effort, `exec_effort`, `review_effort` or
// its role's). The result is fitted to the levels the model offers. A `skip` entry does not stop a model
// that was picked (named outright, or left when a chain had nothing else): the fallback applies.
func (d *Daemon) jobEffort(ctx context.Context, r store.Reader, kind, model, job, named, fallback string) (effort, note string) {
	effort = named
	if effort == "" {
		if mapped, ok := d.mappedEffort(r, kind, model, job); ok && mapped != "skip" {
			effort = mapped
		} else {
			effort = fallback
		}
	}
	return d.fitEffort(ctx, r, kind, model, effort)
}

// effortForModel is jobEffort for the reserve checks: the effort a model would run at for a job given a
// fallback, with no named effort.
func (d *Daemon) effortForModel(ctx context.Context, r store.Reader, kind, model, job, fallback string) string {
	e, _ := d.jobEffort(ctx, r, kind, model, job, "", fallback)
	return e
}

// effortJobOf is the job (`models.efforts`) of an agent being spawned: a root or a planning spawn
// plans, an asker, understand or researcher researches, a reviewer reviews (the size and tier decide
// which review job; a direct spawn names no size, so a strong tier is risky and any other is large),
// execution builds (or builds UI work), and the light tier is trivial. `override` (an internal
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
	if tier == "light" {
		return "trivial"
	}
	if ui {
		return "build_ui"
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

// peakNow reports whether now (UTC) falls in any of the model's `peak_utc` windows. Unconfirmed
// telemetry for OpenCode Go's paid DeepSeek; the fact is pinnable in `models.facts`.
func (d *Daemon) peakNow(r store.Reader, kind, model string, now time.Time) bool {
	for _, key := range effortKeyCandidates(kind, model) {
		f := d.factsFor(r, key)
		for _, w := range f.peakUTC {
			if peakWindowHolds(w, now.UTC()) {
				return true
			}
		}
	}
	return false
}

var peakDayIdx = map[string]int{"Mon": 0, "Tue": 1, "Wed": 2, "Thu": 3, "Fri": 4, "Sat": 5, "Sun": 6}

// peakWindowHolds reports whether t is in a window like "Mon-Fri 01:00-04:00" (or one day).
func peakWindowHolds(w string, t time.Time) bool {
	day, rest, ok := strings.Cut(w, " ")
	if !ok {
		return false
	}
	loS, hiS, ok := strings.Cut(rest, "-")
	if !ok {
		return false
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
	if !ok1 || !ok2 {
		return false
	}
	today := (int(t.Weekday()) + 6) % 7 // Monday is 0
	if a, b, ok := strings.Cut(day, "-"); ok {
		ai, aok := peakDayIdx[a]
		bi, bok := peakDayIdx[b]
		if !aok || !bok {
			return false
		}
		if today < ai || today > bi {
			return false
		}
	} else if di, ok := peakDayIdx[day]; !ok || today != di {
		return false
	}
	mins := t.Hour()*60 + t.Minute()
	return mins >= lo && mins < hi
}

// movePeakLast moves every model whose peak window holds now (UTC) to the end of the chain, keeping
// the order of the rest and of the moved ones. A model is moved, never dropped, so nobody is locked out.
func (d *Daemon) movePeakLast(r store.Reader, kind string, chain []string) []string {
	now := d.nowTime()
	var kept, moved []string
	for _, m := range chain {
		if d.peakNow(r, kind, m, now) {
			moved = append(moved, m)
		} else {
			kept = append(kept, m)
		}
	}
	if len(moved) == 0 {
		return chain
	}
	return append(kept, moved...)
}
