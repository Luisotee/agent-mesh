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
	Label, Model, Effort, Rating, Note string
}

// webappJobLevel is the rating level a kind of work asks of the app's model: a second opinion on a plan or a review of
// a diff wants the strongest the app has, a lookup the lightest that fits.
func webappJobLevel(kind routing.Kind) routing.Level {
	switch kind {
	case routing.Lead, routing.Plan, routing.Review:
		return routing.Strong
	case routing.Lookup, routing.JudgeClassify:
		return routing.Light
	}
	return routing.Mid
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

// webappChoices ranks the catalog models a web app offers (their `webapps` entry for the site) for a kind of work, the
// way the catalog ranks CLIs' models, and returns them best first: the courier takes the first and falls to the next
// when the picker lacks one. A model whose own hold is running goes last; a `named` model (a catalog key or a picker
// label) goes first when the app offers it; `effort`, when given, replaces the catalog's effort for every entry. An
// empty list is no pick: the courier then keeps the app's own selection.
func (d *Daemon) webappChoices(r store.Reader, site, job, named, effort, band, pace string) ([]webappChoice, []string) {
	kind := routing.Kind(job)
	cat := d.catalog(r)
	keys := make([]string, 0, len(cat))
	for k, m := range cat {
		if _, ok := m.Webapps[site]; ok {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	level := webappJobLevel(kind)
	var cands []routing.Candidate
	byKey := map[string]settings.CatalogWebapp{}
	for i, key := range keys {
		m := cat[key]
		w := m.Webapps[site]
		if strings.TrimSpace(w.Label) == "" {
			continue
		}
		cell, hasCell := m.Fit[job]
		rating := routing.LevelOf(cell.Rating)
		if !hasCell {
			rating = routing.Light
		}
		eff := ""
		if hasCell {
			eff = cell.Effort.EffortFor(level.String())
		}
		if eff == "" {
			eff = "medium"
		}
		byKey[key] = w
		cands = append(cands, routing.Candidate{CLI: webappPickCLI, Model: key, ID: w.Label, Family: m.Family, Rating: rating, Effort: eff,
			Pool: routing.Normal, Order: i, Cost: 0, CostKnown: true, Discount: 1, CostNote: "the app's own quota"})
	}
	rjob := routing.Job{Kind: kind, Level: level, Strength: level == routing.Strong, Band: band, Pace: pace, LevelWorth: d.levelWorth(r)}
	ranked, notes := routing.Rank(rjob, cands)
	now := d.nowTime()
	var live, held []webappChoice
	for _, c := range ranked {
		eff := c.Effort
		if effort != "" {
			eff = strings.ToLower(strings.TrimSpace(effort))
		}
		ch := webappChoice{Label: c.ID, Model: c.Model, Effort: eff, Rating: c.Rating.String(), Note: byKey[c.Model].Note}
		if until, _, err := r.ModelHoldExact(webappKind, "", webappModelHold(site, c.ID), now); err == nil && until.After(now) {
			held = append(held, ch)
			continue
		}
		live = append(live, ch)
	}
	out := append(live, held...)
	if n := strings.ToLower(strings.TrimSpace(named)); n != "" {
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
	return out, notes
}

// webappPickText is the courier's instruction for a pick: what to choose in the picker, what to fall back to, and the
// rule that the user's own selection is put back afterwards.
func webappPickText(w *webappRecipe, picks []webappChoice) string {
	var b strings.Builder
	b.WriteString("\n\n## Model and effort\n\n")
	if len(picks) == 0 {
		b.WriteString("agent-mesh names no model for this job: leave the app's own selection as it is. ")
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
	}
	b.WriteString("Before changing anything note the current selection; after the answer is extracted put it back if the app does not keep the choice per chat. " +
		"Say in your `done` which model and effort ran (and what you fell back from).")
	return b.String()
}
