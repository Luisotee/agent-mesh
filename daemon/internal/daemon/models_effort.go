package daemon

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/agy"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// offeredEfforts is what each listed model of the CLIs that list their efforts offers: agy by family (a level it has
// an id for), OpenCode by model (its variants). Claude takes every level and Copilot has no listing, so neither is here.
func (d *Daemon) offeredEfforts(ctx context.Context, fresh bool) map[string]map[string][]string {
	out := map[string]map[string][]string{}
	if d == nil || d.rt == nil || d.rt.adapters == nil {
		return out
	}
	env := d.modelsEnv()
	hasCacheEnv := env["HOME"] != "" || env["XDG_CACHE_HOME"] != ""
	if ad, err := d.rt.adapters.Get(agy.Kind); err == nil {
		if ag, ok := ad.(*agy.Adapter); ok {
			switch {
			case fresh && d.rt.cfg.Usage != nil && d.rt.cfg.Usage.ReadAgyModels != nil:
				if listing, err := d.rt.cfg.Usage.ReadAgyModels(ctx); err == nil && listing != "" {
					if m := agy.ListingEfforts(listing); len(m) > 0 {
						out[agy.Kind] = m
					}
				}
			case !fresh && (!testing.Testing() || hasCacheEnv) || fresh && (ag.ListModels != nil || d.hasModelListingBinary(agy.Kind)):
				bin, _ := d.agyBinary()
				if m, err := ag.Efforts(ctx, bin, env, fresh); err == nil && len(m) > 0 {
					out[agy.Kind] = m
				}
			}
		}
	}
	if ad, err := d.rt.adapters.Get(opencode.Kind); err == nil {
		if oc, ok := ad.(*opencode.Adapter); ok {
			if !fresh && (!testing.Testing() || hasCacheEnv) || fresh && (oc.ListModels != nil || d.hasModelListingBinary(opencode.Kind)) {
				if m, err := oc.Variants(ctx, d.rt.cfg.Binaries[opencode.Kind], env, fresh); err == nil && len(m) > 0 {
					out[opencode.Kind] = m
				}
			}
		}
	}
	return out
}

// effortProblems lists, per CLI, each effort a tier names (its own, its execution one, its review one), each
// `roles.*.<kind>.effort`, and each `models.efforts` entry, that a model doesn't offer (the listing's levels
// intersected with its `levels` fact): agy has no id of that family at that level, so the launch fails; OpenCode
// has no variant of that name, so the model runs with its default instead of the effort asked. A model the
// listing doesn't name at all is the retired-model check's, not this one's; a model with no variants (OpenCode)
// takes no effort and is left alone.
func (d *Daemon) effortProblems(r store.Reader, offered map[string]map[string][]string) map[string][]string {
	out := map[string][]string{}
	for kind, byModel := range offered {
		var problems []string
		for _, key := range d.schema.Keys("tiers." + kind + ".") {
			base, ok := strings.CutSuffix(key, ".model")
			if !ok {
				continue
			}
			mv, err := d.Setting(r, key)
			if err != nil {
				continue
			}
			var models []string
			list, _ := mv.([]any)
			for _, m := range list {
				if name, ok := m.(string); ok {
					models = append(models, name)
				}
			}
			for _, leaf := range []string{"effort", "exec_effort", "review_effort"} {
				ev, err := d.Setting(r, base+"."+leaf)
				if err != nil {
					continue
				}
				effort, _ := ev.(string)
				var lacking []string
				for _, m := range models {
					id := m
					if kind == agy.Kind {
						if fam, ok := agy.ModelFamily(m); ok {
							id = fam
						}
					}
					have, listed := byModel[id]
					if !listed || len(have) == 0 || slices.Contains(have, effort) {
						continue
					}
					lacking = append(lacking, fmt.Sprintf("%s (has %s)", m, strings.Join(have, ", ")))
				}
				if len(lacking) > 0 {
					problems = append(problems, fmt.Sprintf("%s.%s = %s: %s", base, leaf, effort, strings.Join(lacking, ", ")))
				}
			}
		}
		// offeredFor is a model's listed levels (by its family for agy, its id or basename for OpenCode),
		// intersected with its `levels` fact when it has one: the levels it really takes.
		offeredFor := func(m string) ([]string, bool) {
			id := m
			if kind == agy.Kind {
				if fam, ok := agy.ModelFamily(m); ok {
					id = fam
				}
			}
			have, listed := byModel[id]
			if !listed && kind == opencode.Kind {
				if i := strings.LastIndex(m, "/"); i >= 0 {
					have, listed = byModel[m[i+1:]]
				}
			}
			if !listed {
				return nil, false
			}
			facts := orderedLevels(d.factsFor(r, m).levels)
			if len(facts) == 0 {
				for _, key := range effortKeyCandidates(kind, m) {
					if f := d.factsFor(r, key).levels; len(f) > 0 {
						facts = orderedLevels(f)
						break
					}
				}
			}
			if len(facts) == 0 {
				return have, true
			}
			var both []string
			for _, l := range have {
				if slices.Contains(facts, l) {
					both = append(both, l)
				}
			}
			return both, true
		}
		check := func(label, effort string, models []string) {
			if effort == "" || effort == "skip" {
				return
			}
			var lacking []string
			for _, m := range models {
				have, listed := offeredFor(m)
				if !listed || len(have) == 0 || slices.Contains(have, effort) {
					continue
				}
				lacking = append(lacking, fmt.Sprintf("%s (has %s)", m, strings.Join(have, ", ")))
			}
			if len(lacking) > 0 {
				problems = append(problems, fmt.Sprintf("%s = %s: %s", label, effort, strings.Join(lacking, ", ")))
			}
		}
		// The asker roles' efforts, against the models of each role's chain for this CLI.
		for _, key := range d.schema.Keys("roles.") {
			base, ok := strings.CutSuffix(key, ".model")
			if !ok || !strings.Contains(base, "."+kind+".") {
				continue
			}
			mv, err := d.Setting(r, key)
			if err != nil {
				continue
			}
			var models []string
			list, _ := mv.([]any)
			for _, m := range list {
				if name, ok := m.(string); ok && name != "" {
					models = append(models, name)
				}
			}
			ev, err := d.Setting(r, base+".effort")
			if err != nil {
				continue
			}
			effort, _ := ev.(string)
			check(base+".effort", effort, models)
		}
		// The map's own entries: `models.efforts.<model>.<job>` against that model's levels.
		for model, jobs := range d.effortsMap(r) {
			isOurs := (kind == opencode.Kind && (strings.HasPrefix(model, "opencode/") || strings.HasPrefix(model, opencodeGoPrefix))) ||
				(kind == agy.Kind && func() bool { _, ok := agy.ModelFamily(model); return ok }())
			if !isOurs {
				continue
			}
			for job, effort := range jobs {
				check("models.efforts."+model+"."+job, effort, []string{model})
			}
		}
		sort.Strings(problems)
		if len(problems) > 0 {
			out[kind] = slices.Compact(problems)
		}
	}
	return out
}
