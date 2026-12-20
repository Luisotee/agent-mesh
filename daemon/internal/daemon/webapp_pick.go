package daemon

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/Luisotee/agent-mesh/daemon/internal/routing"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// webappPickCLI is the pseudo-CLI a web app's models rank under: a courier's pick has no CLI of its own.
const webappPickCLI = "webapp"

// webappChoice is one model of a web app the courier may choose in the app's picker: the label the picker shows, the
// catalog model it is, the effort wanted and how the catalog rates it for the job.
type webappChoice struct {
	Label, Model, Effort, Rating, Cost, Note string
	Family                                   string
	Level                                    routing.Level // the rating the ranking reads
	Amount                                   float64       // one task's cost in plan money, when CostKnown
	CostKnown, Held                          bool
	Prefer                                   bool // the family is in models.prefer for the kind
	Order, Breadth                           int  // the catalog's order and breadth, as the CLI candidates carry them
}

// checkWebappEffort refuses an effort that is not one of the known names: it is written into the courier's task, which
// drives the user's signed-in browser, so free text there would be an instruction.
func checkWebappEffort(effort string) error {
	e := strings.ToLower(strings.TrimSpace(effort))
	if e == "" || slices.Contains(settings.Efforts, e) {
		return nil
	}
	return invalid("effort %q: one of %s", effort, strings.Join(settings.Efforts, ", "))
}

// webappLabels are the picker labels the catalog lists for a site, in catalog-key order.
func (d *Daemon) webappLabels(r store.Reader, site string) []string {
	cat := d.catalog(r)
	keys := make([]string, 0, len(cat))
	for k, m := range cat {
		if w, ok := m.Webapps[site]; ok && strings.TrimSpace(w.Label) != "" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, cat[k].Webapps[site].Label)
	}
	return out
}

// webappModelHold is the key of one app model's hold in `model_limits` (kind webapp): the site and the picker label.
func webappModelHold(site, label string) string {
	return site + "/" + strings.ToLower(strings.TrimSpace(label))
}

// webappRank is what a web app pick is ranked for: the kind of work, the tier and review size that set its level, the
// mode's band and the pace, and what the caller named (a model, an effort).
type webappRank struct {
	Job, Tier, Size, Band, Pace, Mode, Model, Effort string // Mode: the run's mode, for its effort step
}

// webappChoices ranks the catalog models a web app offers (their `webapps` entry for the site) for a kind of work by the
// same rules as a CLI pick of those models (`routing.Rank`: the job's level, the mode's band, the pace, free-first,
// narrow-first, `routing.order` and `models.prefer`), and returns them best first: the courier takes the first and falls
// to the next when the picker lacks one. The app is a pool of its own: a model costs one task's share of the plan the
// app's subscription is (the recipe's `plan`: the CLI whose plan it shares, else no fee) at an assumed worth, never the
// CLI's pool, holds or meter; only the app's own per-model holds apply, and a held model goes last. A named model (a
// catalog key or a picker label) goes first when the app offers it and it is not held; `Effort`, when given, replaces
// the catalog's for every entry. An empty list is no pick: the courier then keeps the app's own selection.
func (d *Daemon) webappChoices(r store.Reader, w *webappRecipe, rk webappRank) ([]webappChoice, []string, error) {
	site, job := w.Name, rk.Job
	kind := routing.Kind(job)
	level, strength, namedOnly, err := jobLevelOf(kind, strings.ToLower(strings.TrimSpace(rk.Tier)), rk.Size)
	if err != nil {
		return nil, nil, err
	}
	cat := d.catalog(r)
	keys := make([]string, 0, len(cat))
	for k, m := range cat {
		if _, ok := m.Webapps[site]; ok {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	prefer := d.preferSet(r, kind)
	orderIndex, orderList := d.orderIndexOf(r, kind, level.String())
	cr := d.costRulesOf(r)
	var fee float64
	var label string
	if w.Plan != "" {
		if v, _, ok := d.planVariantFor(r, w.Plan, "", true); ok { // the site is on: a subscription is in use
			fee, label = v.Fee, v.Label
		}
		if label == "" {
			label = "the " + w.Plan + " plan"
		}
		if hostFee, _ := d.settingNumber(r, "plans."+w.Plan+".fee"); hostFee > 0 {
			fee = hostFee
		}
	}
	var cands []routing.Candidate
	byKey := map[string]settings.CatalogWebapp{}
	for i, key := range keys {
		m := cat[key]
		wa := m.Webapps[site]
		if strings.TrimSpace(wa.Label) == "" {
			continue
		}
		cell, hasCell := m.Fit[job]
		rating := routing.LevelOf(cell.Rating)
		if !hasCell {
			rating = routing.Light
		}
		// The app's own rating: the shared cell plus its feed fit_delta for this kind, clamped as a route's is.
		if dv, ok := wa.FitDelta[string(kind)]; ok {
			rating = clampLevel(rating + routing.Level(dv))
		}
		eff := ""
		if hasCell {
			eff = cell.Effort.EffortFor(level.String())
		}
		if eff == "" {
			eff = "medium"
		}
		if goodEnoughJob(catalogEffortJob(kind, level)) && level != routing.Strong {
			eff = shiftEffort(eff, d.modeEffortStep(r, rk.Mode)) // the mode's step, as a CLI pick of the same work takes
		}
		cost, known, note := webappCost(cr, m.Price, fee, label)
		order := len(orderList) + i
		// The app's own entry in routing.order (`<site>/<key>`) ranks it apart from the CLI copy of the same model, which
		// shares the catalog key; a key listed plain ranks it as the CLI copy is ranked.
		if o, ok := orderIndex[site+"/"+key]; ok {
			order = o
		} else if o, ok := orderIndex[key]; ok {
			order = o
		}
		byKey[key] = wa
		cands = append(cands, routing.Candidate{CLI: webappPickCLI, Model: key, ID: wa.Label, Family: m.Family, Rating: rating, Effort: eff,
			Free: known && cost == 0, Pool: routing.Normal, Cost: cost, CostKnown: known, Discount: 1, CostNote: note,
			Prefer: prefer[m.Family], Order: order, Breadth: catalogBreadth(m)})
	}
	pace := d.resolvePace(r, rk.Pace)
	band := rk.Band
	if level == routing.Strong {
		band = "" // a strong pick asks for the strongest fit: no mode band, as a CLI pick (rankedCandidatesWith)
	}
	rjob := routing.Job{Kind: kind, Level: level, Strength: strength, Band: band, NamedOnly: namedOnly, Pace: pace,
		FreeFirst: routing.CostFirst(pace) || d.kindListed(r, "routing.free_first", kind), NarrowFirst: d.kindListed(r, "routing.narrow_first", kind),
		OrderFirst: d.kindListed(r, "routing.order_first", kind),
		LevelWorth: d.levelWorth(r)}
	ranked, notes := routing.Rank(rjob, cands)
	now := d.nowTime()
	var live, held []webappChoice
	for _, c := range ranked {
		eff := c.Effort
		if rk.Effort != "" {
			eff = strings.ToLower(strings.TrimSpace(rk.Effort))
		}
		ch := webappChoice{Label: c.ID, Model: c.Model, Effort: eff, Rating: c.Rating.String(), Cost: c.CostNote, Note: byKey[c.Model].Note,
			Family: c.Family, Level: c.Rating, Amount: c.Cost, CostKnown: c.CostKnown, Prefer: c.Prefer, Order: c.Order, Breadth: c.Breadth}
		if until, _, err := r.ModelHoldExact(webappKind, "", webappModelHold(site, c.ID), now); err == nil && until.After(now) {
			ch.Held = true
			held = append(held, ch)
			continue
		}
		live = append(live, ch)
	}
	out := append(live, held...)
	if n := strings.ToLower(strings.TrimSpace(rk.Model)); n != "" {
		for i, c := range out {
			if i >= len(live) {
				break // a held model stays behind the live ones, named or not
			}
			if strings.ToLower(c.Model) == n || strings.ToLower(c.Label) == n {
				out = append([]webappChoice{c}, append(out[:i:i], out[i+1:]...)...)
				break
			}
		}
	}
	return out, notes, nil
}

// webappCost is one task's cost on a web app's model, in the plan money the CLI ranking uses: the model's list price
// as a share of the app's subscription (its quota has no published worth: `assumedCovers`, said so), weighted by the
// days of the month it eats when the plan's fee is known. A model with no list price has no known cost and ranks
// after the priced ones, as for a CLI.
func webappCost(cr costRules, price *settings.CatalogPrice, fee float64, label string) (float64, bool, string) {
	if price == nil || (price.TaskCost() <= 0 && !price.Free) {
		return 0, false, "no list price: ranked after the priced models"
	}
	if price.Free {
		return 0, true, "free"
	}
	planMoney, days, how := coverShare(price.TaskCost(), fee, assumedCovers, true, label)
	cost := biteCost(cr, planMoney, days, 1)
	return cost, true, fmt.Sprintf("the app's own quota: %s: $%s", how, money(cost))
}

// webappPickText is the courier's instruction for a pick: what to choose in the picker, what to fall back to, and the
// rule that the pick is checked again at submit time.
func webappPickText(w *webappRecipe, picks []webappChoice) string {
	var b strings.Builder
	b.WriteString("\n\n## Model and effort\n\n")
	if len(picks) == 0 {
		b.WriteString("agent-mesh names no model for this job: leave the app's own selection as it is, and say in your `done` what the picker showed when you submitted. ")
	} else {
		first := picks[0]
		fmt.Fprintf(&b, "Choose **%s** in the app's model picker with effort/thinking **%s** (the closest level the picker offers; none offered: leave it). ", first.Label, first.Effort)
		if first.Note != "" {
			b.WriteString(first.Note + " ")
		}
		if len(picks) > 1 {
			labels := make([]string, 0, len(picks)-1)
			for _, p := range picks[1:] {
				labels = append(labels, "**"+p.Label+"**")
			}
			b.WriteString("When the picker does not offer it, or the page says that model's limit is reached (`mesh webapp-hold --site " + w.Name +
				" --model <label>`, then the next), take in this order: " + strings.Join(labels, ", ") + ". ")
		} else {
			b.WriteString("When the picker does not offer it, keep the app's own selection. ")
		}
		b.WriteString("Set it before you submit the prompt, and read the picker again at submit time: it must show that model and level, and one that does not is a fallback (the next in the order) or a failure, said in your `done`. " +
			"Say in your `done` what the picker showed when you submitted (and what you fell back from).")
	}
	return b.String()
}

// clampLevel keeps a fit rating within the scale, as a route's fit_delta is clamped (catalog.go).
func clampLevel(l routing.Level) routing.Level {
	if l < routing.Unsuitable {
		return routing.Unsuitable
	}
	if l > routing.Strong {
		return routing.Strong
	}
	return l
}
