package settings

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

//go:embed defaults/chains.json
var embeddedChains []byte

// FeedDoc is the maintainers' signed chains file (daemon/internal/settings/defaults/chains.json). It is both the
// built-in layer (embedded) and the shape of the fetched live layer.
type FeedDoc struct {
	Format     int            `json:"format"`
	Serial     int64          `json:"serial"`
	MinVersion string         `json:"min_version"`
	Note       string         `json:"note"`
	Settings   map[string]any `json:"settings"`
	Facts      map[string]any `json:"facts"`
	// Plans is the per-plan variant catalog: kind -> plan id -> variant. A format-1 daemon that does not
	// know it ignores the field (plain json.Unmarshal), so `format` stays 1.
	Plans map[string]map[string]PlanVariant `json:"plans,omitempty"`
}

// PlanVariant is one subscription plan's difference from the maintainers' base: only keys of its own kind,
// plus the plan's note (the `plans.<kind>` text `mesh brief` prints), and the jobs a default pick may use
// the CLI for on this plan (nil: all jobs; an empty list: none by default).
type PlanVariant struct {
	Label    string         `json:"label"`
	Note     string         `json:"note,omitempty"`
	Settings map[string]any `json:"settings,omitempty"`
	Jobs     []string       `json:"jobs,omitzero"`
	// JobsWhen narrows Jobs when the host's plan for another CLI is a named one: other kind -> that
	// kind's plan id -> the jobs that then apply instead of Jobs. Several matches intersect. It exists
	// for a combination of plans, such as a small agy plan kept for the lead while OpenCode Go (which
	// has no good cheap strong model) takes reviews, asks and research.
	JobsWhen map[string]map[string][]string `json:"jobs_when,omitempty"`
}

// EmbeddedFeed parses the built-in chains file.
func EmbeddedFeed() (FeedDoc, error) {
	return ParseFeed(embeddedChains)
}

// ParseFeed parses a chains document without validating it against a schema.
func ParseFeed(b []byte) (FeedDoc, error) {
	var d FeedDoc
	if err := json.Unmarshal(b, &d); err != nil {
		return d, err
	}
	if d.Format != 1 {
		return d, fmt.Errorf("chains format %d: only format 1 is read", d.Format)
	}
	if d.Serial <= 0 {
		return d, fmt.Errorf("chains serial %d must be positive", d.Serial)
	}
	if d.Settings == nil {
		d.Settings = map[string]any{}
	}
	if d.Facts == nil {
		d.Facts = map[string]any{}
	}
	if d.Plans == nil {
		d.Plans = map[string]map[string]PlanVariant{}
	}
	return d, nil
}

var embedded = func() FeedDoc {
	d, err := EmbeddedFeed()
	if err != nil {
		panic("settings: embedded chains.json: " + err.Error())
	}
	return d
}()

// EmbeddedSerial is the built-in feed serial.
func EmbeddedSerial() int64 { return embedded.Serial }

// FeedDefault returns the embedded value for key, or fallback when the built-in file has none.
func FeedDefault(key string, fallback any) any {
	if v, ok := embedded.Settings[key]; ok {
		return v
	}
	return fallback
}

// FeedFacts returns the built-in model facts.
func FeedFacts() map[string]any { return embedded.Facts }

// EmbeddedPlans returns the built-in plan catalog (kind -> plan id -> variant).
func EmbeddedPlans() map[string]map[string]PlanVariant { return embedded.Plans }

// PlanJobs are the jobs a plan variant (or `agents.kind_jobs`) may allow a CLI for on a default pick.
var PlanJobs = []string{"plan", "build", "review", "ask", "research"}

// ValidJob reports whether job is one a variant or `agents.kind_jobs` may name.
func ValidJob(job string) bool {
	for _, j := range PlanJobs {
		if j == job {
			return true
		}
	}
	return false
}

// KeyKind is the CLI a setting key belongs to: `tiers.<kind>.*`, `roles.<role>.<kind>.*` or
// `plans.<kind>` (not `plans.<kind>.id`, a host fact). "" for a cross-CLI or other key. A plan variant
// may only hold keys of its own kind, so variants of different CLIs never touch the same key.
func KeyKind(key string) string {
	parts := strings.Split(key, ".")
	switch {
	case len(parts) >= 2 && parts[0] == "tiers":
		return parts[1]
	case len(parts) >= 4 && parts[0] == "roles":
		return parts[2]
	case len(parts) == 2 && parts[0] == "plans":
		return parts[1]
	}
	return ""
}

// checkPlanCatalog validates a feed document's `plans` catalog against s, whole-or-nothing like the
// settings: every kind and variant named, every held key a key of that kind (or the kind's `plans.<kind>`
// note) that passes its leaf's Check and is not an emptied chain, and jobs only known ones. It returns
// the catalog with each value checked (normalized), so the daemon can apply it as-is.
func checkPlanCatalog(plans map[string]map[string]PlanVariant, s *Schema) (map[string]map[string]PlanVariant, error) {
	out := map[string]map[string]PlanVariant{}
	for kind, variants := range plans {
		known := false
		for _, k := range PlanKinds {
			if k == kind {
				known = true
			}
		}
		if !known {
			return nil, fmt.Errorf("chains: plans names unknown CLI %q", kind)
		}
		vo := map[string]PlanVariant{}
		for id, v := range variants {
			if strings.TrimSpace(id) == "" {
				return nil, fmt.Errorf("chains: plans.%s has an empty plan id", kind)
			}
			if strings.TrimSpace(v.Label) == "" {
				return nil, fmt.Errorf("chains: plans.%s.%s has no label", kind, id)
			}
			for _, j := range v.Jobs {
				if !ValidJob(j) {
					return nil, fmt.Errorf("chains: plans.%s.%s jobs names %q: one of %s", kind, id, j, strings.Join(PlanJobs, ", "))
				}
			}
			for otherKind, byID := range v.JobsWhen {
				if otherKind == kind {
					return nil, fmt.Errorf("chains: plans.%s.%s jobs_when names its own kind %q (Jobs already scopes this plan)", kind, id, otherKind)
				}
				known := false
				for _, k := range PlanKinds {
					if k == otherKind {
						known = true
					}
				}
				if !known {
					return nil, fmt.Errorf("chains: plans.%s.%s jobs_when names unknown CLI %q", kind, id, otherKind)
				}
				for otherID, jobs := range byID {
					if _, ok := plans[otherKind][otherID]; !ok {
						return nil, fmt.Errorf("chains: plans.%s.%s jobs_when names %s plan %q, which the catalog does not have", kind, id, otherKind, otherID)
					}
					for _, j := range jobs {
						if !ValidJob(j) {
							return nil, fmt.Errorf("chains: plans.%s.%s jobs_when[%s=%s] names %q: one of %s", kind, id, otherKind, otherID, j, strings.Join(PlanJobs, ", "))
						}
					}
				}
			}
			settings := map[string]any{}
			for key, val := range v.Settings {
				l, ok := s.Lookup(key)
				if !ok {
					return nil, fmt.Errorf("chains: plans.%s.%s names unknown setting %q", kind, id, key)
				}
				if key == "plans."+kind+".id" {
					return nil, fmt.Errorf("chains: plans.%s.%s may not set %q (a host fact, not the maintainers')", kind, id, key)
				}
				if KeyKind(key) != kind {
					return nil, fmt.Errorf("chains: plans.%s.%s holds %q, which is not a %s setting (a variant changes only its own CLI's keys, plus its note)", kind, id, key, kind)
				}
				if !l.Feed && key != "plans."+kind {
					return nil, fmt.Errorf("chains: plans.%s.%s holds %q, which is not a maintainers' setting", kind, id, key)
				}
				cv, err := Check(l, val)
				if err != nil {
					return nil, fmt.Errorf("chains: plans.%s.%s: %w", kind, id, err)
				}
				if isEmptyList(cv) {
					return nil, fmt.Errorf("chains: plans.%s.%s empties %s; a variant may not empty a chain", kind, id, key)
				}
				settings[key] = cv
			}
			v.Settings = settings
			vo[id] = v
		}
		out[kind] = vo
	}
	return out, nil
}

// checkKindJobs validates `agents.kind_jobs`: a JSON object from a CLI to a list of jobs.
func checkKindJobs(v any) error {
	m, ok := v.(map[string]any)
	if !ok {
		return fmt.Errorf("agents.kind_jobs must be a JSON object from a CLI to a list of jobs (%s)", strings.Join(PlanJobs, ", "))
	}
	for kind, x := range m {
		known := false
		for _, k := range AgentKinds {
			if k == kind {
				known = true
			}
		}
		if !known {
			return fmt.Errorf("agents.kind_jobs names %q: one of %s", kind, strings.Join(AgentKinds, ", "))
		}
		l, ok := x.([]any)
		if !ok {
			return fmt.Errorf("agents.kind_jobs[%q] must be a list of jobs (%s)", kind, strings.Join(PlanJobs, ", "))
		}
		for _, j := range l {
			s, _ := j.(string)
			if !ValidJob(s) {
				return fmt.Errorf("agents.kind_jobs[%q] names %q: one of %s", kind, s, strings.Join(PlanJobs, ", "))
			}
		}
	}
	return nil
}

// ValidateFeed checks a fetched document whole-or-nothing against s: every named key must exist, be feed-eligible
// and pass its leaf's Check, and a list the built-in has non-empty must stay non-empty. Unknown keys are skipped
// by the caller before validation if it prefers; here an unknown key is an error only when strict is set, so the
// daemon can validate an older daemon's view. Returns the checked values by key.
func ValidateFeed(d FeedDoc, s *Schema, strict bool) (map[string]any, error) {
	vals, _, err := ValidateFeedFull(d, s, strict)
	return vals, err
}

// ValidateFeedFull is ValidateFeed plus the checked plan catalog.
func ValidateFeedFull(d FeedDoc, s *Schema, strict bool) (map[string]any, map[string]map[string]PlanVariant, error) {
	out := map[string]any{}
	for k, v := range d.Settings {
		l, ok := s.Lookup(k)
		if !ok {
			if strict {
				return nil, nil, fmt.Errorf("chains: unknown setting %q", k)
			}
			continue
		}
		if !l.Feed {
			return nil, nil, fmt.Errorf("chains: %q is not a maintainers' setting", k)
		}
		cv, err := Check(l, v)
		if err != nil {
			return nil, nil, fmt.Errorf("chains: %w", err)
		}
		if isNonEmptyList(FeedDefault(k, nil)) && isEmptyList(cv) {
			return nil, nil, fmt.Errorf("chains: %s must not be emptied", k)
		}
		out[k] = cv
	}
	facts, err := checkModelFacts(d.Facts)
	if err != nil {
		return nil, nil, err
	}
	if l, ok := s.Lookup("models.facts"); ok && l.Feed {
		out["models.facts"] = facts
	}
	plans, err := checkPlanCatalog(d.Plans, s)
	if err != nil {
		return nil, nil, err
	}
	return out, plans, nil
}

// checkStrengths validates `models.strengths`: an object from a model name to its one line. The leaf is
// free-form JSON, so without this the feed gate cannot catch a shape mistake a brief would swallow silently.
func checkStrengths(v any) error {
	m, ok := v.(map[string]any)
	if !ok {
		return fmt.Errorf("models.strengths must be a JSON object from a model to one line about it")
	}
	for model, line := range m {
		if strings.TrimSpace(model) == "" {
			return fmt.Errorf("models.strengths has an empty model name")
		}
		if s, ok := line.(string); !ok || strings.TrimSpace(s) == "" {
			return fmt.Errorf("models.strengths[%q] must be a non-empty string", model)
		}
	}
	return nil
}

// EffortJobs are the jobs `models.efforts` may name. They are the daemon's effort jobs, kept apart from
// PlanJobs (the jobs a plan variant lets a CLI be picked for).
var EffortJobs = []string{"plan", "build", "build_ui", "trivial", "review_small", "review_large", "review_risky", "research"}

// ValidEffortJob reports whether job is one `models.efforts` may name.
func ValidEffortJob(job string) bool {
	for _, j := range EffortJobs {
		if j == job {
			return true
		}
	}
	return false
}

// checkEfforts validates `models.efforts`: an object from a model to an object from a job to an effort
// (or `skip`). A level outside the model's `levels` fact (the built-in feed's) is rejected when it has one.
func checkEfforts(v any) error {
	m, ok := v.(map[string]any)
	if !ok {
		return fmt.Errorf("models.efforts must be a JSON object from a model to its effort per job")
	}
	for model, jv := range m {
		if strings.TrimSpace(model) == "" {
			return fmt.Errorf("models.efforts has an empty model name")
		}
		jobs, ok := jv.(map[string]any)
		if !ok {
			return fmt.Errorf("models.efforts[%q] must be an object from a job to an effort", model)
		}
		var levels []string
		if f, ok := FeedFacts()[model].(map[string]any); ok {
			if l, ok := f["levels"].([]any); ok {
				for _, c := range l {
					if s, ok := c.(string); ok {
						levels = append(levels, s)
					}
				}
			}
		}
		for job, ev := range jobs {
			if !ValidEffortJob(job) {
				return fmt.Errorf("models.efforts[%q] names job %q: one of %s", model, job, strings.Join(EffortJobs, ", "))
			}
			s, ok := ev.(string)
			if !ok || (s != "skip" && !slices.Contains(Efforts, s)) {
				return fmt.Errorf("models.efforts[%q][%q] names %v: one of %s, or skip", model, job, ev, strings.Join(Efforts, ", "))
			}
			if s != "skip" && len(levels) > 0 && !slices.Contains(levels, s) {
				return fmt.Errorf("models.efforts[%q][%q] = %s: the model offers only %s (`models.facts` levels)", model, job, s, strings.Join(levels, ", "))
			}
		}
	}
	return nil
}

var peakDays = map[string]int{"Mon": 0, "Tue": 1, "Wed": 2, "Thu": 3, "Fri": 4, "Sat": 5, "Sun": 6}

// validPeakWindow reports whether s is a window like "Mon-Fri 01:00-04:00" (or a single day, "Wed 01:00-04:00").
func validPeakWindow(s string) bool {
	day, rest, ok := strings.Cut(s, " ")
	if !ok || rest == "" {
		return false
	}
	lo, hi, ok := strings.Cut(rest, "-")
	if !ok {
		return false
	}
	parse := func(t string) (int, bool) {
		var hv, mv int
		p, err := fmt.Sscanf(t, "%d:%d", &hv, &mv)
		if err != nil || p != 2 || len(t) != 5 || t[2] != ':' || hv < 0 || hv > 23 || mv < 0 || mv > 59 {
			return 0, false
		}
		return hv*60 + mv, true
	}
	loM, ok1 := parse(lo)
	hiM, ok2 := parse(hi)
	if !ok1 || !ok2 || loM >= hiM { // no overnight or empty windows: a range that never holds
		return false
	}
	start, end, ok := strings.Cut(day, "-")
	if !ok {
		_, isDay := peakDays[day]
		return isDay
	}
	ai, a := peakDays[start]
	bi, b := peakDays[end]
	return a && b && ai <= bi // no wraparound day ranges ("Fri-Mon" would never hold)

}

// checkAvoid validates a `models.avoid` rule list: `trains`, `hosted:<CC>` or `vendor:<name>`.
func checkAvoid(v any) error {
	l, _ := v.([]any)
	for _, x := range l {
		s, _ := x.(string)
		switch {
		case s == "trains":
		case strings.HasPrefix(s, "hosted:") && strings.TrimSpace(strings.TrimPrefix(s, "hosted:")) != "" && !strings.ContainsAny(strings.TrimPrefix(s, "hosted:"), " \t"):
		case strings.HasPrefix(s, "vendor:") && strings.TrimSpace(strings.TrimPrefix(s, "vendor:")) != "":
		default:
			return fmt.Errorf("models.avoid names %q: one of trains, hosted:<country code>, vendor:<name>", s)
		}
	}
	return nil
}

func isNonEmptyList(v any) bool {
	l, ok := v.([]any)
	return ok && len(l) > 0
}
func isEmptyList(v any) bool {
	l, ok := v.([]any)
	return ok && len(l) == 0
}

// CheckEmbedded validates the built-in document against a schema built from DefaultLeaves (used by
// meshd --check-defaults and the check script). Strict means complete too: every feed leaf must be
// present in the document, because a leaf's fallback default would otherwise hide a maintainer's
// deletion (an empty chain, a one-entry empty-string chain) behind a passing check. `models.facts`
// (when a leaf for it exists) is satisfied by the document's facts block instead of its settings.
func CheckEmbedded(s *Schema) error {
	if _, err := ValidateFeed(embedded, s, true); err != nil {
		return err
	}
	var missing []string
	for _, k := range s.keys {
		l := s.leaves[k]
		if !l.Feed {
			continue
		}
		if k == "models.facts" {
			if embedded.Facts == nil {
				missing = append(missing, k)
			}
			continue
		}
		if _, ok := embedded.Settings[k]; !ok {
			missing = append(missing, k)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("chains: the embedded file omits feed setting(s) %s; a missing key silently falls back to a leaf default", strings.Join(missing, ", "))
	}
	return nil
}

// checkModelFacts validates models.facts / feed facts: an object from model to an object with trains/zdr bools,
// hosted_in a list of country codes, vendor a string.
func checkModelFacts(v any) (any, error) {
	if v == nil {
		return map[string]any{}, nil
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("models.facts must be a JSON object from a model to its facts")
	}
	for model, fv := range m {
		if strings.TrimSpace(model) == "" {
			return nil, fmt.Errorf("models.facts has an empty model")
		}
		f, ok := fv.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("models.facts[%q] must be an object", model)
		}
		for k, x := range f {
			switch k {
			case "trains", "zdr":
				if _, ok := x.(bool); !ok {
					return nil, fmt.Errorf("models.facts[%q][%q] must be true or false", model, k)
				}
			case "hosted_in":
				l, ok := x.([]any)
				if !ok {
					return nil, fmt.Errorf("models.facts[%q][\"hosted_in\"] must be a list of country codes", model)
				}
				for _, c := range l {
					if s, ok := c.(string); !ok || s == "" {
						return nil, fmt.Errorf("models.facts[%q][\"hosted_in\"] must be a list of country codes", model)
					}
				}
			case "vendor":
				if s, ok := x.(string); !ok || s == "" {
					return nil, fmt.Errorf("models.facts[%q][\"vendor\"] must be a non-empty string", model)
				}
			case "levels":
				l, ok := x.([]any)
				if !ok || len(l) == 0 {
					return nil, fmt.Errorf("models.facts[%q][\"levels\"] must be a non-empty list of efforts", model)
				}
				for _, c := range l {
					s, ok := c.(string)
					if !ok || !slices.Contains(Efforts, s) {
						return nil, fmt.Errorf("models.facts[%q][\"levels\"] names %v: one of %s", model, c, strings.Join(Efforts, ", "))
					}
				}
			case "peak_utc":
				l, ok := x.([]any)
				if !ok {
					return nil, fmt.Errorf("models.facts[%q][\"peak_utc\"] must be a list of \"Mon-Fri 01:00-04:00\" windows", model)
				}
				for _, c := range l {
					s, ok := c.(string)
					if !ok || !validPeakWindow(s) {
						return nil, fmt.Errorf("models.facts[%q][\"peak_utc\"] names %v: a window like \"Mon-Fri 01:00-04:00\"", model, c)
					}
				}
			case "min_output":
				switch n := x.(type) {
				case float64:
					if n <= 0 {
						return nil, fmt.Errorf("models.facts[%q][\"min_output\"] must be positive", model)
					}
				default:
					return nil, fmt.Errorf("models.facts[%q][\"min_output\"] must be a number", model)
				}
			default:
				return nil, fmt.Errorf("models.facts[%q] names %q: one of trains, zdr, hosted_in, vendor, levels, peak_utc, min_output", model, k)
			}
		}
	}
	return v, nil
}
