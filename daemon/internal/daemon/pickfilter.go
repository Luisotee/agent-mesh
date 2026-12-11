package daemon

import (
	"fmt"
	"strings"

	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// Acceptance filters (plan design 5/5b): what the user will not accept from a model, and the CLIs a default pick
// skips. They hold whatever chain is in force (a pin, the maintainers' feed or built-in), are checked beside
// `repos.no_free_models`, and never name a CLI or model a host lacks as a failure: such entries are skipped at
// pick time. `pickAllowed` is the one helper every pick path asks; `checkAvoidExplicit` refuses a named model
// with the reason, where a default pick just skips it.

// rawSetting reads a filter setting without panicking on a zero reader or a daemon built without a store (the
// guidance callers have neither): the effective default then.
func (d *Daemon) rawSetting(r store.Reader, key string) any {
	if d.store != nil && !r.Zero() {
		if v, err := d.Setting(r, key); err == nil {
			return v
		}
	}
	if l, ok := d.schema.Lookup(key); ok {
		v, _ := d.effectiveDefault(l)
		return v
	}
	return nil
}

func (d *Daemon) trainingMode(r store.Reader) string {
	if s, ok := d.rawSetting(r, "models.training").(string); ok && s != "" {
		return s
	}
	return "unanswered"
}

// trainingAccept reports whether the user accepted that a model may keep or train on prompts (`models.training`
// `accept`): a free model may then read private project guidance and an agent may switch from a paid model to a
// free one. The knowledge store, secrets and ssh stay paid-only (knowledgeHolder), whatever this says.
func (d *Daemon) trainingAccept(r store.Reader) bool { return d.trainingMode(r) == "accept" }

// avoidRules is the effective rule list: `models.avoid` plus the implicit `trains` of `models.training` `avoid`.
func (d *Daemon) avoidRules(r store.Reader) []string {
	var out []string
	if l, ok := d.rawSetting(r, "models.avoid").([]any); ok {
		for _, x := range l {
			if s, ok := x.(string); ok && s != "" {
				out = append(out, s)
			}
		}
	}
	if d.trainingMode(r) == "avoid" {
		out = append(out, "trains")
	}
	return out
}

type modelFacts struct {
	known    bool
	trains   bool
	hasTrain bool
	zdr      bool
	hasZDR   bool
	hosted   []string
	hasHost  bool
	vendor   string
	hasVend  bool
}

// factsFor is what is known about `model`: its `models.facts` entry (the maintainers' feed, or a user pin),
// with the live OpenCode Go catalog's training/ZDR winning for an `opencode-go/*` model it lists.
func (d *Daemon) factsFor(r store.Reader, model string) modelFacts {
	var f modelFacts
	if m, ok := d.rawSetting(r, "models.facts").(map[string]any); ok {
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
		}
	}
	if strings.HasPrefix(model, opencodeGoPrefix) && d.rt != nil {
		d.rt.openCode.mu.Lock()
		w, ok := d.rt.openCode.goCatalog[model]
		d.rt.openCode.mu.Unlock()
		if ok {
			f.known = true
			f.hasTrain = true
			f.trains = w.Training
			f.hasZDR = true
			f.zdr = w.ZDR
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
	var out []string
	if l, ok := d.rawSetting(r, "agents.kinds_off").([]any); ok {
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

// withoutKindsOff drops the turned-off CLIs from a default pick's kind list.
func withoutKindsOff(off, kinds []string) []string {
	var out []string
	for _, k := range kinds {
		skip := false
		for _, o := range off {
			if k == o {
				skip = true
				break
			}
		}
		if !skip {
			out = append(out, k)
		}
	}
	return out
}
