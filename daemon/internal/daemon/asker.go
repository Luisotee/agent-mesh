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
// `mesh ask --repo` and each asker of `mesh ask --peers` take it, so a question costs free models first and Claude
// only when they are out. Naming a tier or a model keeps the tier path (`pickIn`).

// askerChoice is the first CLI of `roles.<role>.kinds` (or the one named) that is installed, allowed for the repo
// and has a model of its list with quota left, at the role's effort (an effort the ask names wins). A CLI that can't
// take it is skipped and the reason kept, so the error says why none could.
func (d *Daemon) askerChoice(ctx context.Context, r store.Reader, role, runID, repo, only, effort, what string, skip map[string]string) (kind, model, eff string, err error) {
	kinds := []string{only}
	lean := ""
	if only == "" {
		if kinds, err = d.settingStrings(r, "roles."+role+".kinds"); err != nil {
			return "", "", "", err
		}
		// The mode (mode.go) shapes the role's default pick only: a named --kind is its own.
		if lean = leanOf(d.modeFor(r, runID, repo)); lean == modeBudget {
			kinds = budgetKinds(role, kinds)
		}
	}
	if effort != "" && !validEffort(effort) {
		return "", "", "", invalid("effort %q: one of %s", effort, strings.Join(settings.Efforts, ", "))
	}
	var why []string
	for _, k := range kinds {
		if _, aerr := d.rt.adapters.Get(k); aerr != nil || !d.installed(k) {
			why = append(why, k+": not installed")
			continue
		}
		if reason := skip[k]; reason != "" {
			why = append(why, k+": "+reason)
			continue
		}
		d.warmOpenCodeModels(ctx, k)
		freeOff := d.freeOffFor(r, k, repo)
		if ok, note := d.kindAvailable(r, k, "", repo, freeOff); !ok {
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
		if lean == modeBudget && role == "asker" && k == opencode.Kind {
			models = d.keepFree(models)
		}
		if freeOff != "" && k == opencode.Kind {
			if models, serr = d.dropFree(repo, freeOff, models); serr != nil {
				why = append(why, k+": "+lineOf(serr.Error()))
				continue
			}
		}
		e := effort
		if e == "" {
			if e, serr = d.settingString(r, "roles."+role+"."+k+".effort"); serr != nil {
				why = append(why, k+": "+serr.Error())
				continue
			}
		}
		cands := d.modelsWithQuota(r, k, e, models)
		if len(cands) == 0 {
			why = append(why, k+": every model of its "+role+" list is at its limit")
			continue
		}
		var rerr error
		for _, m := range cands {
			if rerr = d.reserveCheck(r, runID, k, m, e, what, false); rerr == nil {
				return k, m, e, nil
			}
		}
		why = append(why, k+": "+lineOf(rerr.Error()))
	}
	if only != "" {
		return "", "", "", invalid("no %s asker can start now (%s): `mesh settings --prefix roles.%s.%s.` has its models; --tier or --model names others", only, strings.Join(why, "; "), role, only)
	}
	budget := ""
	if lean == modeBudget {
		budget = " in budget mode (`mesh mode`)"
	}
	return "", "", "", invalid("no CLI of `roles.%s.kinds` can take an asker now%s (%s): name --tier or --model (or --kind) to choose another", role, budget, strings.Join(why, "; "))
}

// modelsWithQuota are the models of the chain, in order, with no hold on them and, for agy, under its quota reserve:
// unlike firstFree it never lists a model that is held or spent.
func (d *Daemon) modelsWithQuota(r store.Reader, kind, effort string, chain []string) []string {
	now := d.now()
	lim := d.reserveLimits(r, kind)
	var out []string
	for _, m := range chain {
		if m == "" || (kind == opencode.Kind && m == opencode.FreeFamily) || !d.goAllowed(r, m) {
			continue
		}
		if until, _, err := r.ModelHold(kind, m, now); err != nil || !until.IsZero() {
			continue
		}
		if kind == "agy" && !lim.off() && d.agyModelAtReserveCached(m, effort, lim, false) != nil {
			continue
		}
		if goModel(kind, m) && !lim.off() && d.goModelAtReserveCached(m, lim, false) != nil {
			continue
		}
		out = append(out, m)
	}
	return out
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
	k = orClaude(k)
	d.warmOpenCodeModels(ctx, k)
	m, e, err = d.pickIn(r, repo, d.freeOffFor(r, k, repo), k, tier, model, effort, what, false)
	return k, m, e, err
}
