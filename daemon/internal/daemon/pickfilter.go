package daemon

import (
	"fmt"
	"slices"
	"strings"

	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// Acceptance filters (plan design 5/5b): what the user will not accept from a model, and the CLIs a default pick
// skips. They hold whatever chain is in force (a pin, the maintainers' feed or built-in), are checked beside
// `repos.no_free_models`, and never name a CLI or model a host lacks as a failure: such entries are skipped at
// pick time. `pickAllowed` is the one helper every pick path asks; `checkAvoidExplicit` refuses a named model
// with the reason, where a default pick just skips it.

// rawSetting reads a filter setting without panicking on a zero reader or a daemon built without a store (the
// guidance callers have neither): the effective default then. The bool is false only when a real read failed:
// callers then fail safe for their key (the avoid rules fail closed, the training answer drops to unanswered,
// kinds_off lifts nothing) instead of silently using the empty default.
func (d *Daemon) rawSetting(r store.Reader, key string) (any, bool) {
	if d.store != nil && !r.Zero() {
		v, err := d.Setting(r, key)
		if err != nil {
			return nil, false
		}
		return v, true
	}
	if l, ok := d.schema.Lookup(key); ok {
		v, _ := d.effectiveDefault(r, l)
		return v, true
	}
	return nil, true
}

func (d *Daemon) trainingMode(r store.Reader) string {
	mode, _ := d.trainingModeRead(r)
	return mode
}

// trainingModeRead is trainingMode with whether the read succeeded: an unreadable `models.training` must
// neither accept (the guidance gates stay shut) nor drop the implicit trains rule of `avoid`.
func (d *Daemon) trainingModeRead(r store.Reader) (string, bool) {
	v, read := d.rawSetting(r, "models.training")
	if s, ok := v.(string); ok && s != "" {
		return s, read
	}
	return "unanswered", read
}

// trainingAccept reports whether the user accepted that a model may keep or train on prompts (`models.training`
// `accept` or `accept_all`): a free model may then read private project guidance and an agent may switch from a
// paid model to a free one. The knowledge store, secrets and ssh stay paid-only under `accept` (knowledgeHolder).
func (d *Daemon) trainingAccept(r store.Reader) bool {
	m := d.trainingMode(r)
	return m == "accept" || m == "accept_all"
}

// trainingAcceptAll reports whether the user went further (`models.training` `accept_all`, asked separately
// at setup): a free-model root or worker is then also told of the knowledge store and may use stored secrets
// through agent-mesh (whose values it never sees). Askers, reviewers and guests are still never told.
func (d *Daemon) trainingAcceptAll(r store.Reader) bool { return d.trainingMode(r) == "accept_all" }

// avoidRules is the effective rule list: `models.avoid` plus the implicit `trains` of `models.training` `avoid`.
func (d *Daemon) avoidRules(r store.Reader) []string {
	v, read := d.rawSetting(r, "models.avoid")
	if !read {
		return []string{"trains"} // unreadable rules fail closed, never open
	}
	var out []string
	if l, ok := v.([]any); ok {
		for _, x := range l {
			if s, ok := x.(string); ok && s != "" {
				out = append(out, s)
			}
		}
	}
	if mode, read := d.trainingModeRead(r); !read || mode == "avoid" {
		out = append(out, "trains") // an unreadable answer fails safe as `avoid`, never as `accept`
	}
	return out
}

type modelFacts struct {
	unreadable bool // `models.facts` could not be read: no rule can be cleared, for any kind
	known      bool
	trains     bool
	hasTrain   bool
	zdr        bool
	hasZDR     bool
	hosted     []string
	hasHost    bool
	vendor     string
	hasVend    bool
	levels     []string
	peakUTC    []string
	minOutput  float64
	hasMinOut  bool
}

// factsFor is what is known about `model`: its `models.facts` entry (the maintainers' feed, or a user pin),
// with the live OpenCode Go catalog's training/ZDR winning for an `opencode-go/*` model it lists.
func (d *Daemon) factsFor(r store.Reader, model string) modelFacts {
	var f modelFacts
	factsV, read := d.rawSetting(r, "models.facts")
	if !read {
		f.unreadable = true
	}
	if m, ok := factsV.(map[string]any); ok {
		if e, ok := m[model].(map[string]any); ok {
			f.known = true
			if b, ok := e["trains"].(bool); ok {
				f.trains, f.hasTrain = b, true
			}
			if b, ok := e["zdr"].(bool); ok {
				f.zdr, f.hasZDR = b, true
			}
			if l, ok := e["hosted_in"].([]any); ok {
				f.hasHost = true
				for _, x := range l {
					if s, ok := x.(string); ok {
						f.hosted = append(f.hosted, s)
					}
				}
			}
			if s, ok := e["vendor"].(string); ok {
				f.vendor, f.hasVend = s, true
			}
			if l, ok := e["levels"].([]any); ok {
				for _, x := range l {
					if s, ok := x.(string); ok {
						f.levels = append(f.levels, s)
					}
				}
			}
			if l, ok := e["peak_utc"].([]any); ok {
				for _, x := range l {
					if s, ok := x.(string); ok {
						f.peakUTC = append(f.peakUTC, s)
					}
				}
			}
			if n, ok := e["min_output"].(float64); ok {
				f.minOutput, f.hasMinOut = n, true
			}
		}
	}
	if d.rt != nil {
		if spec, _, ok := d.localSpec(model); ok {
			// A model the host serves itself keeps nothing and sends nothing out (its server is loopback or
			// private, settings.checkLocal): what the facts don't say is known from that.
			f.known = true
			if !f.hasTrain {
				f.trains, f.hasTrain = false, true
			}
			if !f.hasZDR {
				f.zdr, f.hasZDR = true, true
			}
			f.hasHost = true // on the host: in no vendor's country
			if !f.hasVend {
				f.vendor, f.hasVend = "local", true
			}
			if len(f.levels) == 0 {
				f.levels = append([]string(nil), spec.Efforts...)
			}
		}
	}
	if strings.HasPrefix(model, opencodeGoPrefix) && d.rt != nil {
		d.rt.openCode.mu.Lock()
		w, ok := d.rt.openCode.goCatalog[model]
		d.rt.openCode.mu.Unlock()
		if ok && (w.HasTraining || w.HasZDR) {
			f.known = true
			if w.HasTraining {
				f.hasTrain = true
				f.trains = w.Training
			}
			if w.HasZDR {
				f.hasZDR = true
				f.zdr = w.ZDR
			}
		}
	}
	return f
}

// openCodeModel reports whether a pick is on an OpenCode-served model (or Claude on an OpenCode Go model): the
// surface where training and hosting vary per model and where a rule with no facts fails closed, as
// `repos.no_free_models` does for an unlisted cost. A native CLI's model with no facts passes unless facts match.
func openCodeModel(kind, model string) bool {
	return kind == opencode.Kind || strings.HasPrefix(model, "opencode/") || strings.HasPrefix(model, opencodeGoPrefix) || goModel(kind, model)
}

// pickAllowed reports whether a default pick of `model` on `kind` holds the user's acceptance rules, and why not
// when it doesn't. The empty model (a CLI's own default) can't be told, so it passes here; the callers that must
// refuse it (checkKept for a repo against free models) already do.
func (d *Daemon) pickAllowed(r store.Reader, kind, model string) (bool, string) {
	if model == "" {
		return true, ""
	}
	rules := d.avoidRules(r)
	if len(rules) == 0 {
		return true, ""
	}
	oc := openCodeModel(kind, model)
	f := d.factsFor(r, model)
	if f.unreadable {
		return false, fmt.Sprintf("`models.facts` could not be read, so %s can't be cleared of the acceptance rules: the rule fails closed (`models.avoid`/`models.training`)", model)
	}
	for _, rule := range rules {
		switch {
		case rule == "trains":
			if f.hasTrain {
				if f.trains {
					return false, model + " may train on or keep prompts (`models.avoid`/`models.training` says no)"
				}
			} else if oc {
				return false, fmt.Sprintf("no facts say whether %s trains on prompts, so the rule fails closed (`models.avoid`/`models.training`)", model)
			}
		case strings.HasPrefix(rule, "hosted:"):
			cc := strings.TrimPrefix(rule, "hosted:")
			if f.hasHost {
				for _, h := range f.hosted {
					if strings.EqualFold(h, cc) {
						return false, fmt.Sprintf("%s is hosted in %s (`models.avoid` %s)", model, cc, rule)
					}
				}
			} else if oc {
				return false, fmt.Sprintf("no facts say where %s is hosted, so the rule fails closed (`models.avoid` %s)", model, rule)
			}
		case strings.HasPrefix(rule, "vendor:"):
			name := strings.TrimPrefix(rule, "vendor:")
			if f.hasVend {
				if strings.EqualFold(f.vendor, name) {
					return false, fmt.Sprintf("%s is from %s (`models.avoid` %s)", model, name, rule)
				}
			} else if oc {
				return false, fmt.Sprintf("no facts say who provides %s, so the rule fails closed (`models.avoid` %s)", model, rule)
			}
		}
	}
	return true, ""
}

// checkAvoidExplicit refuses a named model a rule matches (or, for an OpenCode model, can't be cleared of): an
// explicit `--model` is never silently swapped, it is refused with the reason.
func (d *Daemon) checkAvoidExplicit(r store.Reader, kind, model string) error {
	if ok, why := d.pickAllowed(r, kind, model); !ok {
		return invalid("%s: pick another model, or take the rule off `models.avoid`/`models.training`", why)
	}
	return nil
}

// filterChain drops the models `pickAllowed` refuses from a chain, returning the kept chain and one reason per
// dropped model. A chain it empties is reported by the caller, never hidden.
func (d *Daemon) filterChain(r store.Reader, kind string, chain []string) ([]string, []string) {
	var kept, skipped []string
	for _, m := range chain {
		if ok, why := d.pickAllowed(r, kind, m); ok {
			kept = append(kept, m)
		} else {
			skipped = append(skipped, why)
		}
	}
	return kept, skipped
}

// kindsOff is the `agents.kinds_off` list: CLIs a default pick skips.
func (d *Daemon) kindsOff(r store.Reader) []string {
	v, read := d.rawSetting(r, "agents.kinds_off")
	if !read {
		return nil // an unreadable kinds_off lifts nothing: a pick is never locked out by a read error
	}
	var out []string
	if l, ok := v.([]any); ok {
		for _, x := range l {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
	}
	return out
}

func (d *Daemon) kindOff(r store.Reader, kind string) bool {
	for _, k := range d.kindsOff(r) {
		if k == kind {
			return true
		}
	}
	return false
}

// kindOffFor is kindOff for a job (`plan`, `build`, `review`, `ask`, `research`): off in `agents.kinds_off`,
// or the job missing from the CLI's effective jobs (`agents.kind_jobs`, else the host's plan variant's
// `jobs`, else every job). An empty job asks only kinds_off, as before. Default picks only: every caller
// keeps a fallback to an installed CLI when this leaves none, so a host is never locked out.
func (d *Daemon) kindOffFor(r store.Reader, kind, job string) bool {
	off, _ := d.kindFiltered(r, kind, job)
	return off
}

// kindFiltered is kindOffFor with the reason, for the notes a pick keeps. "" when the CLI may be picked.
func (d *Daemon) kindFiltered(r store.Reader, kind, job string) (bool, string) {
	if d.kindOff(r, kind) {
		return true, kind + " is turned off for default picks (agents.kinds_off)"
	}
	if job == "" {
		return false, ""
	}
	if jobs, named := d.effectiveJobs(r, kind); named {
		for _, j := range jobs {
			if j == job {
				return false, ""
			}
		}
		src := "agents.kind_jobs"
		how := "this host allows"
		if v, id, ok := d.hostVariant(r, kind); ok {
			src = "plans." + kind + ".id=" + id
			if _, cond, matched := d.conditionalJobs(r, v); matched {
				src += ", with " + cond
			}
			how = kind + " on " + id + " is not used for " + job + " by default"
			// agents.kind_jobs present beats the variant: say which one refused when it is the override.
			if _, kj := d.kindJobsOverride(r, kind); kj {
				src = "agents.kind_jobs"
				how = "this host allows " + kind + " only for " + strings.Join(jobs, ", ")
			}
		}
		_ = how
		return true, fmt.Sprintf("%s is not used for %s by default (%s)", kind, job, src)
	}
	return false, ""
}

// kindJobsOverride is the host's `agents.kind_jobs` entry for kind, and whether it names one (an
// empty list names it: no job by default).
func (d *Daemon) kindJobsOverride(r store.Reader, kind string) ([]string, bool) {
	v, read := d.rawSetting(r, "agents.kind_jobs")
	if !read {
		return nil, false
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, false
	}
	x, named := m[kind]
	if !named {
		return nil, false
	}
	var out []string
	if l, ok := x.([]any); ok {
		for _, e := range l {
			if s, ok := e.(string); ok {
				out = append(out, s)
			}
		}
	}
	return out, true
}

// effectiveJobs is the jobs a default pick may use kind for: the `agents.kind_jobs` override when it
// names the CLI, else the jobs of the variant of the host's named plan for it (its `jobs_when` narrowing
// when the host's plan for another CLI matches), else unnamed (all jobs).
func (d *Daemon) effectiveJobs(r store.Reader, kind string) ([]string, bool) {
	if jobs, named := d.kindJobsOverride(r, kind); named {
		return jobs, true
	}
	v, _, ok := d.hostVariant(r, kind)
	if !ok {
		return nil, false
	}
	if jobs, _, matched := d.conditionalJobs(r, v); matched {
		return jobs, true
	}
	if v.Jobs == nil {
		return nil, false
	}
	return v.Jobs, true
}

// conditionalJobs is a variant's `jobs_when` narrowing against the plans this host named: the jobs that
// apply, a description of the matching combination for pick notes ("plans.opencode.id=go"), and whether
// any condition matched. Several matched conditions intersect, most restrictive first in PlanJobs order.
func (d *Daemon) conditionalJobs(r store.Reader, v settings.PlanVariant) ([]string, string, bool) {
	if len(v.JobsWhen) == 0 {
		return nil, "", false
	}
	kinds := make([]string, 0, len(v.JobsWhen))
	for otherKind := range v.JobsWhen {
		kinds = append(kinds, otherKind)
	}
	slices.Sort(kinds)
	var matched [][]string
	var conds []string
	for _, otherKind := range kinds {
		id := d.planIDFrom(r, otherKind)
		if id == "" && r.Zero() {
			id = d.planIDOf(otherKind)
		}
		if id == "" {
			continue
		}
		jobs, ok := v.JobsWhen[otherKind][id]
		if !ok {
			continue
		}
		matched = append(matched, jobs)
		conds = append(conds, "plans."+otherKind+".id="+id)
	}
	if len(matched) == 0 {
		return nil, "", false
	}
	if len(matched) == 1 {
		return matched[0], conds[0], true
	}
	var out []string
	for _, job := range settings.PlanJobs {
		all := true
		for _, jobs := range matched {
			if !slices.Contains(jobs, job) {
				all = false
			}
		}
		if all {
			out = append(out, job)
		}
	}
	return out, strings.Join(conds, " with "), true
}
