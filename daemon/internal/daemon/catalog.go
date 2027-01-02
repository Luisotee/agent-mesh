package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/agy"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/codex"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/cursor"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/routing"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// catalogKindJobs maps a catalog kind to the plan-job a CLI must allow for a default pick of it.
var catalogKindJobs = map[routing.Kind]string{
	routing.Lead:       "plan",
	routing.Plan:       "plan",
	routing.Build:      "build",
	routing.BuildUI:    "build",
	routing.Review:     "review",
	routing.Lookup:     "ask",
	routing.Understand: "research",
	routing.Research:   "research",
	// A judge is a read-only asker: a CLI that may take a lookup may classify, and one that may review may judge
	// the rest.
	routing.JudgeClassify: "ask",
	routing.JudgeRubric:   "review",
	routing.JudgeUI:       "review",
	routing.JudgeApp:      "review",
}

// catalog merges the applied feed catalog (the embedded one, else a followed live feed's) with the
// host's `models.pins`, cell by cell and route by route, so a feed update never wipes a pin and a pin
// may add a model the catalog lacks.
func (d *Daemon) catalog(r store.Reader) map[string]settings.CatalogModel {
	return d.mergedCatalog(r)
}

func (d *Daemon) mergedCatalog(r store.Reader) map[string]settings.CatalogModel {
	base := d.appliedModels()
	out := make(map[string]settings.CatalogModel, len(base))
	for k, m := range base {
		// Deep-copy the nested maps: the merge below writes into Fit, Routes and each route's
		// FitDelta, and base may be the process-global embedded catalog shared across requests.
		cp := m
		if m.Fit != nil {
			cp.Fit = make(map[string]settings.CatalogCell, len(m.Fit))
			for kind, cell := range m.Fit {
				if cell.Effort.BySize != nil {
					bySize := make(map[string]string, len(cell.Effort.BySize))
					for size, effort := range cell.Effort.BySize {
						bySize[size] = effort
					}
					cell.Effort.BySize = bySize
				}
				cp.Fit[kind] = cell
			}
		}
		if m.Routes != nil {
			cp.Routes = make(map[string]settings.CatalogRoute, len(m.Routes))
			for cli, rt := range m.Routes {
				if rt.FitDelta != nil {
					delta := make(map[string]int, len(rt.FitDelta))
					for kind, dv := range rt.FitDelta {
						delta[kind] = dv
					}
					rt.FitDelta = delta
				}
				if rt.Aliases != nil {
					rt.Aliases = slices.Clone(rt.Aliases)
				}
				cp.Routes[cli] = rt
			}
		}
		out[k] = cp
	}
	v, err := d.Setting(r, "models.pins")
	if err != nil || v == nil {
		return expandLocalRoutes(out)
	}
	b, err := json.Marshal(v)
	if err != nil {
		return expandLocalRoutes(out)
	}
	var pins map[string]settings.CatalogModel
	if err := json.Unmarshal(b, &pins); err != nil {
		return expandLocalRoutes(out)
	}
	for key, pin := range pins {
		m := out[key]
		if pin.Family != "" {
			m.Family = pin.Family
		}
		if pin.AsOf != "" {
			m.AsOf = pin.AsOf
		}
		if pin.Note != "" {
			m.Note = pin.Note
		}
		if pin.Price != nil {
			m.Price = pin.Price
		}
		if pin.Images != nil {
			m.Images = pin.Images
		}
		if m.Fit == nil && len(pin.Fit) > 0 {
			m.Fit = map[string]settings.CatalogCell{}
		}
		for kind, cell := range pin.Fit {
			m.Fit[kind] = mergeFitCell(m.Fit[kind], cell)
		}
		if m.Routes == nil && len(pin.Routes) > 0 {
			m.Routes = map[string]settings.CatalogRoute{}
		}
		for cli, rt := range pin.Routes {
			cur := m.Routes[cli]
			if rt.ID != "" {
				cur.ID = rt.ID
			}
			if len(rt.FitDelta) > 0 {
				if cur.FitDelta == nil {
					cur.FitDelta = map[string]int{}
				}
				for k, dv := range rt.FitDelta {
					cur.FitDelta[k] = dv
				}
			}
			if rt.NamedOnly {
				cur.NamedOnly = true
			}
			if rt.PayPerUse {
				cur.PayPerUse = true
			}
			if rt.Images != nil {
				cur.Images = rt.Images
			}
			if rt.Price != nil {
				cur.Price = rt.Price
			}
			if rt.Note != "" {
				cur.Note = rt.Note
			}
			if len(rt.Aliases) > 0 {
				cur.Aliases = slices.Clone(cur.Aliases)
				for _, al := range rt.Aliases {
					if !slices.Contains(cur.Aliases, al) {
						cur.Aliases = append(cur.Aliases, al)
					}
				}
			}
			m.Routes[cli] = cur
		}
		if len(pin.Webapps) > 0 {
			merged := make(map[string]settings.CatalogWebapp, len(m.Webapps))
			for site, w := range m.Webapps {
				merged[site] = w
			}
			for site, w := range pin.Webapps {
				cur := merged[site]
				if w.Label != "" {
					cur.Label = w.Label
				}
				if w.Note != "" {
					cur.Note = w.Note
				}
				if len(w.FitDelta) > 0 {
					// A fresh map: the base's is shared with the process-global embedded catalog.
					delta := make(map[string]int)
					for k, dv := range cur.FitDelta {
						delta[k] = dv
					}
					for k, dv := range w.FitDelta {
						delta[k] = dv
					}
					cur.FitDelta = delta
				}
				merged[site] = cur
			}
			m.Webapps = merged
		}
		out[key] = m
	}
	return expandLocalRoutes(out)
}

// expandLocalRoutes turns each model's `routes.local` (the id a local engine serves it by) into a route on every
// CLI that can reach a local engine, as `local/<id>` (a route the catalog or a pin set on that CLI wins), and drops
// the `local` key, so every reader of Routes sees only real CLIs. A host with no engine keeps the routes: a pick
// skips them with the reason (localUnavailableAs).
func expandLocalRoutes(cat map[string]settings.CatalogModel) map[string]settings.CatalogModel {
	for key, m := range cat {
		rt, ok := m.Routes[settings.LocalRoute]
		if !ok {
			continue
		}
		delete(m.Routes, settings.LocalRoute)
		// A blank id still makes its routes, with no id, so the pick reports "names no model id" rather than the
		// model vanishing without a word.
		id := strings.TrimPrefix(strings.TrimSpace(rt.ID), settings.LocalPrefix)
		if id != "" {
			id = settings.LocalPrefix + id
		}
		for _, cli := range localKinds {
			if _, set := m.Routes[cli]; !set {
				r := rt
				r.ID = id
				m.Routes[cli] = r
			}
		}
		cat[key] = m
	}
	return cat
}

// poolWindow is one quota window reading a pool state is worked out from, with when it was read.
type poolWindow struct {
	used   float64
	resets time.Time
	window time.Duration
	long   bool // the long window (a week, or a month where the meter has one), never the short one
	at     time.Time
}

// goPoolLength is a Go meter window's length: its own (the monthly one is 30 days), else the short or weekly default.
func goPoolLength(key string, weekly bool) time.Duration {
	if n := goWindowLength(key); n > 0 {
		return n
	}
	return windowOf(weekly)
}

// poolWindows reads the windows the reserve check already uses for kind/model on one account, as (used%, reset,
// length, read at), from the cached meters only (a pick never waits on the network).
func (d *Daemon) poolWindows(ctx context.Context, r store.Reader, kind, model, account string) []poolWindow {
	now := d.now()
	var out []poolWindow
	switch {
	case goModel(kind, model):
		meter, _ := d.goUsage(ctx, goHoldAccount(kind, account), false, false)
		for _, w := range meter.Windows {
			if w.Status != "" && w.Status != "ok" {
				continue
			}
			weekly := w.Key != "rolling"
			out = append(out, poolWindow{used: w.Percent, resets: w.ResetsAt, window: goPoolLength(w.Key, weekly), long: weekly, at: meter.FetchedAt})
		}
	case kind == "claude":
		snap := d.claudeUsage(ctx, account, false, false)
		if snap == nil {
			return nil
		}
		at := snapshotTime(snap)
		for key, w := range snap.Windows {
			if !claudeWindowApplies(key, model) || claudeWindowStale(w, now) {
				continue
			}
			rt, ok := parseClaudeReset(w.Resets)
			if !ok {
				continue
			}
			weekly := key != "five_hour"
			out = append(out, poolWindow{used: w.Used, resets: rt, window: windowOf(weekly), long: weekly, at: at})
		}
	case kind == codex.Kind:
		if rd := d.codexRateLimitsCached(account); rd != nil {
			for _, w := range rd.windows {
				if codexWindowStale(w.resets, now) {
					continue
				}
				out = append(out, poolWindow{used: w.used, resets: w.resets, window: windowOf(w.weekly), long: w.weekly, at: rd.at})
			}
		}
	case kind == cursor.Kind:
		// Grok Build's one pool for its own models, weekly or monthly by plan (its resolved window):
		// the length the discount reads is the pool's own, a month on a monthly pool.
		if rd := d.grokRateLimitsCached(account); rd != nil && !rd.resets.IsZero() && rd.resets.After(now) {
			length := weeklyWindow
			if rd.monthlyPool() {
				length = monthlyWindow
			}
			out = append(out, poolWindow{used: rd.used, resets: rd.resets, window: length, long: true, at: rd.at})
		}
	case kind == "agy":
		rows, at := d.cachedAgyUsageRows(account, now)
		if at.IsZero() {
			return nil
		}
		id, disp := d.resolveAgyModelDisplay(ctx, model, "", false)
		for _, row := range agy.ModelRows(id, disp, rows) {
			rt, ok := parseAgyReset(row.Resets, at)
			if !ok {
				continue
			}
			out = append(out, poolWindow{used: float64(100 - row.Left), resets: rt, window: windowOf(row.Weekly()), long: row.Weekly(), at: at})
		}
	}
	return out
}

// anyAccountPrepaid reports whether any account a pick of this model would try (accountTryOrder) has prepaid
// pay-as-you-go credit configured in its cached grok reading.
func (d *Daemon) anyAccountPrepaid(r store.Reader, kind, model string) bool {
	for _, acct := range d.accountTryOrder(r, kind, model, "") {
		if d.grokPrepaidOK(acct) {
			return true
		}
	}
	return false
}

// catalogReserveCheck is reserveCheck for the catalog preview over every account the pick would try: nil when any
// one of them passes, else the first account's reason, noting when it holds every account of the CLI. A run whose lead
// lifted its reserves (`mesh reserve off`) passes; runID is "" for a pick of no run.
func (d *Daemon) catalogReserveCheck(r store.Reader, runID, kind, model, effort string) error {
	accts := d.accountTryOrder(r, kind, model, "")
	var first error
	for _, acct := range accts {
		err := d.reserveCheck(r, runID, kind, acct, model, effort, "the catalog preview", false)
		if err == nil {
			return nil
		}
		if first == nil {
			first = err
		}
	}
	if first != nil && len(accts) > 1 {
		return fmt.Errorf("%s (on every %s account)", first.Error(), kind)
	}
	return first
}

// candidates builds the runnable catalog candidates for job with the filters every default pick already
// applies (installed and logged-in CLI, plan jobs and kinds_off, models.avoid/training facts, the Go
// allowlist, a repo's no-free-models list, quota reserves, and the own live model listing where the
// daemon read one), each with its skip reason in the notes. kindNarrow, when set, keeps only that CLI.
// size names the job's level (`light`, `mid`, `strong`) for a cell's per-size effort.
func (d *Daemon) candidates(ctx context.Context, r store.Reader, job routing.Job, kindNarrow, runID, repo, size string) ([]routing.Candidate, []string) {
	cat := d.catalog(r)
	planJob := catalogKindJobs[job.Kind]

	prefer := d.preferSet(r, job.Kind)
	orderIndex, orderList := d.orderIndexOf(r, job.Kind, size)

	keys := make([]string, 0, len(cat))
	for k := range cat {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	// The live listings the daemon has read: agy families and the OpenCode cost list. A route the
	// listing names no longer (a delisted free model) is skipped with its reason; a listing never read
	// skips nothing, so no host is locked out by a stale cache.
	listed := d.listedFamilies(ctx, false)
	hasOC := false
	for _, m := range cat {
		for cli := range m.Routes {
			if cli == opencode.Kind || strings.HasPrefix(cli, "opencode-") {
				hasOC = true
				break
			}
		}
		if hasOC {
			break
		}
	}
	if hasOC {
		d.warmOpenCodeModels(ctx, opencode.Kind)
	}
	ocCosts, ocKnown := d.openCodeCosts()
	fastFams := map[string]bool{}
	minHeadroom := 15.0
	if job.Pace == routing.PaceUrgent {
		if fams, err := d.settingStrings(r, "pace.urgent.families"); err == nil {
			for _, f := range fams {
				fastFams[f] = true
			}
		}
		if v, ok := d.settingNumber(r, "pace.urgent.min_headroom"); ok {
			minHeadroom = max(0, v)
		}
	}

	cr := d.costRulesOf(r)
	preferLocal := d.localPreferModel(r)
	var cands []routing.Candidate
	var notes []string
	seenNote := map[string]bool{}
	note := func(s string) {
		if !seenNote[s] {
			seenNote[s] = true
			notes = append(notes, s)
		}
	}
	catIdx := 0
	for _, key := range keys {
		m := cat[key]
		order := 0
		if i, ok := orderIndex[key]; ok {
			order = i
		} else {
			order = len(orderList) + catIdx
		}
		catIdx++
		clis := make([]string, 0, len(m.Routes))
		for cli := range m.Routes {
			clis = append(clis, cli)
		}
		sort.Strings(clis)
		// A local model runs best on OpenCode (its own provider, nothing to translate): its route goes first, so it
		// wins a tie with the same model on Claude Code or Codex.
		sort.SliceStable(clis, func(i, j int) bool {
			return clis[i] == opencode.Kind && isLocalModel(m.Routes[clis[i]].ID) && clis[j] != opencode.Kind
		})
		for _, cli := range clis {
			rt := m.Routes[cli]
			id := rt.ID
			name := routePickName(cli, id)
			if isLocalModel(id) {
				name = id + " on " + cli // a local id names no CLI: say which route was skipped
			}
			if kindNarrow != "" && cli != kindNarrow {
				continue
			}
			if strings.TrimSpace(id) == "" {
				// A pin may add a route without naming an id; an id-less route names nothing to
				// check, so it never becomes a candidate (acceptance filters need a real model).
				note(fmt.Sprintf("%s (%s) skipped: the catalog route names no model id", key, cli))
				continue
			}
			if reason := d.cliSkipReason(cli); reason != "" && (reason != cliLoggedOutReason || !d.isLocal(cli, id)) {
				// A local model needs no login: the engine takes no key.
				note(fmt.Sprintf("%s skipped: %s is %s", name, cli, reason))
				continue
			}
			if off, why := d.kindFiltered(r, cli, planJob); off {
				note(fmt.Sprintf("%s skipped: %s", name, why))
				continue
			}
			if ok, why := d.pickAllowed(r, cli, id); !ok {
				note(fmt.Sprintf("%s skipped: %s", name, why))
				continue
			}
			if !d.goAllowed(r, id) {
				note(fmt.Sprintf("%s skipped: an OpenCode Go model this host doesn't allow (opencode.go_models)", name))
				continue
			}
			if rt.PayPerUse && !d.anyAccountPrepaid(r, cli, id) {
				// A pay-per-use route (Grok Build's third-party models bill at list price from prepaid
				// credit): no default or top-tier pick may land on it unless an account the pick would
				// try has that credit configured (per-account cached grok readings). A caller who names
				// the model does not come through candidates and is unaffected.
				note(fmt.Sprintf("%s skipped: %s", name, d.payPerUseWhy(r, cli, id)))
				continue
			}
			// A model on this machine keeps the code on it; one a LAN engine serves is free on any CLI.
			freeOff := d.freeOffFor(r, cli, repo) != "" || (d.lanLocal(id) && d.freeModelsOff(r, repo) != "")
			if freeOff && !d.localPrivate(cli, id) {
				switch {
				case d.planFree(cli, id):
					note(fmt.Sprintf("%s skipped: a free model, and this repo keeps its code from free models", name))
					continue
				case !ocKnown || ocCosts[id] != opencode.CostPaid:
					// Fail closed like checkNotFree: a model the listing can't tell is paid is
					// not a candidate for a repo set against free models.
					note(fmt.Sprintf("%s skipped: this repo keeps its code from free models, and `opencode models` gives no paid price for %s, so the daemon can't tell it is paid", name, id))
					continue
				}
			}
			local := d.isLocal(cli, id)
			waiting := ""
			if local {
				// Not in OpenCode's listing (the launch adds its provider); its own limits are its server and slots.
				// A patient pick waits for an engine that comes back by itself (busy, loading, GPU-held): it stays
				// ranked, marked waiting, so the pick waits for it rather than take a paid route below it.
				// On normal pace an agent's pick does not lose the engine to a one-shot call in its slot.
				calls := oneShotPick(ctx) || job.Pace == routing.PacePatient || job.Pace == routing.PaceUrgent
				if why := d.localUnavailableFor(r, runID, id, "", job.Pace == routing.PacePatient, calls, false); why != "" {
					if job.Pace != routing.PacePatient || !d.localWaitable(id) {
						note(fmt.Sprintf("%s skipped: %s", name, why))
						continue
					}
					waiting = why
				}
			} else if (cli == opencode.Kind || strings.HasPrefix(cli, "opencode-") || strings.HasPrefix(id, "opencode/") || strings.HasPrefix(id, opencodeGoPrefix)) && ocKnown {
				if _, in := ocCosts[id]; !in {
					note(fmt.Sprintf("%s skipped: not in OpenCode's live model list", name))
					continue
				}
			}
			if cli == "agy" {
				if fams, ok := listed["agy"]; ok && len(fams) > 0 && !listContains(fams, id) && !strings.Contains(id, "/") {
					note(fmt.Sprintf("%s skipped: not in agy's live model list", name))
					continue
				}
			}
			cell, hasCell := m.Fit[string(job.Kind)]
			rating := routing.LevelOf(cell.Rating)
			if !hasCell {
				rating = routing.Light
			}
			if dv, ok := rt.FitDelta[string(job.Kind)]; ok {
				rating += routing.Level(dv)
				if rating < routing.Unsuitable {
					rating = routing.Unsuitable
				}
				if rating > routing.Strong {
					rating = routing.Strong
				}
			}
			effort := ""
			if hasCell {
				sz := size
				if sz == "" {
					sz = job.Level.String()
				}
				effort = cell.Effort.EffortFor(sz)
			}
			if effort == "" {
				effort = "medium"
			}
			if err := d.catalogReserveCheck(r, runID, cli, id, effort); err != nil && !d.planFree(cli, id) {
				msg := fmt.Sprintf("%s skipped: %s", name, strings.TrimSpace(err.Error()))
				if job.Pace == routing.PaceUrgent && runID != "" {
					msg += " (`mesh reserve off` lifts reserves for this run)"
				}
				note(msg)
				continue
			}
			free := d.planFree(cli, id)
			pf := poolFacts{state: routing.Normal, discount: 1}
			poolFreeLabel, poolFree := "", false
			if !local && !free {
				// A free route skips the paid pool meter (as it skips reserveCheck): a Go-free model does not
				// spend the Go allowance, so the Go meter never discounts it or puts it first. A route free on a
				// metered fee-less plan (planPoolFree) still reads its pool, and still stops at its reserve.
				// A pay-per-use route is never free on a plan, even one with no card on it: it bills list price.
				if !rt.PayPerUse {
					poolFreeLabel, poolFree = d.planPoolFree(r, cli, key, id)
				}
				pf = d.poolOf(ctx, r, cr, cli, id)
			}
			cost, costKnown, costNote := d.routeCost(r, cr, key, m, rt, cli, id, free || poolFree, local, pf)
			if poolFree {
				costNote = "free on " + poolFreeLabel
			}
			if pf.note != "" {
				costNote += "; " + pf.note
			}
			// Under urgent pace, demote only pools likely to stall mid-task (unmetered free pools or metered pools
			// below pace.urgent.min_headroom); local models (planFree returns true for them too) have no vendor cap
			// and compete directly on speed whenever a slot is free right now.
			riskyPool := false
			if job.Pace == routing.PaceUrgent && !local {
				switch {
				case (free || (!poolFree && costKnown && cost == 0)) && !pf.readings:
					// cost 0: free by the catalog's price too, while OpenCode's listing was not read (planFree needs it)
					riskyPool = true
					costNote += "; unmetered free pool: behind reliable pools on urgent"
				case pf.hasFreshWindow && minHeadroom > 0 && pf.minLeft < minHeadroom:
					riskyPool = true
					costNote += fmt.Sprintf("; only %.0f%% left (<%.0f%% urgent floor): behind reliable pools", pf.minLeft, minHeadroom)
				}
			}
			var speedKnown bool
			var speedBucket int
			if job.Pace == routing.PaceUrgent {
				if est := d.speedEstimate(cli, id, job.Kind, job.Level.String()); est.haveB {
					speedKnown, speedBucket = true, est.bucket()
				}
			}
			cands = append(cands, routing.Candidate{
				CLI: cli, Model: id, ID: id, Family: m.Family, Images: catalogImages(m, rt),
				Rating: rating, Effort: effort, Raise: cell.Raise,
				Free: free || poolFree, Local: local, Hot: local && d.isModelHot(id),
				LocalPrefer: local && d.matchesLocalPrefer(preferLocal, key, id),
				Waiting:     waiting, Pool: pf.state,
				Cost: cost, CostKnown: costKnown, Discount: pf.discount, CostNote: costNote,
				Prefer: prefer[m.Family], Order: order, NamedOnly: rt.NamedOnly,
				Breadth:    catalogBreadth(m),
				Fast:       job.Pace == routing.PaceUrgent && m.Family != "" && fastFams[m.Family] && !local && !riskyPool,
				RiskyPool:  riskyPool,
				SpeedKnown: speedKnown, SpeedBucket: speedBucket,
			})
		}
	}
	return cands, notes
}

// preferSet is the model families `models.prefer` lists for a kind of work: a tie-break only.
func (d *Daemon) preferSet(r store.Reader, kind routing.Kind) map[string]bool {
	prefer := map[string]bool{}
	if v, err := d.Setting(r, "models.prefer"); err == nil {
		if m, ok := v.(map[string]any); ok {
			if l, ok := m[string(kind)].([]any); ok {
				for _, x := range l {
					if s, ok := x.(string); ok {
						prefer[s] = true
					}
				}
			}
		}
	}
	return prefer
}

// orderIndexOf is `routing.order` for a kind of work and size (the most specific list present): each catalog key's
// place in it, and the list itself.
func (d *Daemon) orderIndexOf(r store.Reader, kind routing.Kind, size string) (map[string]int, []string) {
	orderIndex := map[string]int{}
	var orderList []string
	if v, err := d.Setting(r, "routing.order"); err == nil {
		if m, ok := v.(map[string]any); ok {
			for _, key := range []string{string(kind) + "." + size, string(kind)} {
				if l, ok := m[key].([]any); ok {
					for _, x := range l {
						if s, ok := x.(string); ok {
							orderList = append(orderList, s)
						}
					}
					if len(orderList) > 0 {
						break
					}
				}
			}
		}
	}
	for i, k := range orderList {
		orderIndex[k] = i
	}
	return orderIndex, orderList
}

// catalogBreadth is how broad a model's catalog fit is: the sum of its rating level over the kinds of work
// (unsuitable 0, light 1, mid 2, strong 3), a missing cell counting as light as candidates does. The judge
// kinds are left out, so rating a model as a judge never reorders a build or review pick. It belongs
// to the model, so a route fit_delta is not applied.
func catalogBreadth(m settings.CatalogModel) int {
	b := 0
	for _, kind := range settings.WorkKinds {
		cell, ok := m.Fit[kind]
		if !ok {
			b += int(routing.Light)
			continue
		}
		b += int(routing.LevelOf(cell.Rating))
	}
	return b
}

// kindListed reports whether the kind-list setting key (routing.free_first, routing.narrow_first) names kind.
func (d *Daemon) kindListed(r store.Reader, key string, kind routing.Kind) bool {
	l, err := d.settingStrings(r, key)
	if err != nil {
		return false
	}
	for _, k := range l {
		if routing.Kind(k) == kind {
			return true
		}
	}
	return false
}

// rankedCandidates builds the catalog candidates for job and ranks them (the engine's order), a model in its peak
// window behind the others.
func (d *Daemon) rankedCandidates(ctx context.Context, r store.Reader, job routing.Job, kindNarrow, repo string, ln lean) ([]routing.Candidate, []string) {
	return d.rankedCandidatesWith(ctx, r, job, kindNarrow, repo, ln, nil)
}

// rankedCandidatesWith is rankedCandidates with extra candidates (a web app's, `webappCandidates`) ranked beside the
// catalog's CLI routes by the same rules.
func (d *Daemon) rankedCandidatesWith(ctx context.Context, r store.Reader, job routing.Job, kindNarrow, repo string, ln lean, extra []routing.Candidate) ([]routing.Candidate, []string) {
	if job.Pace == "" {
		job.Pace = ln.pace
	}
	if job.Pace == "" {
		job.Pace, _ = d.paceFor(r, "", repo)
	}
	job.Pace = d.resolvePace(r, job.Pace)
	if routing.CostFirst(job.Pace) && job.Kind != routing.Lead {
		job.FreeFirst = true
	}
	if !job.FreeFirst {
		job.FreeFirst = d.kindListed(r, "routing.free_first", job.Kind)
	}
	if !job.NarrowFirst {
		job.NarrowFirst = d.kindListed(r, "routing.narrow_first", job.Kind)
	}
	job.OrderFirst = d.kindListed(r, "routing.order_first", job.Kind)
	if job.LevelWorth == 0 {
		job.LevelWorth = d.levelWorth(r)
	}
	// The mode's band shapes good-enough picks (never a strength job: no mode touches the lead, planning
	// or the security pass), and never a strong one: a strong tier asks for the strongest fit. A caller that
	// knows the run passes its lean (`leanFor`); here the repo's mode, else the host's, is what a repo-less
	// rank can see.
	if job.Level == routing.Strong {
		job.Band = ""
	} else if job.Band == "" && !job.Strength {
		if ln.band != "" {
			job.Band = ln.band
		} else {
			job.Band = d.modeBand(r, d.repoMode(r, repo))
		}
	}
	// Urgent pace floors good-enough picks at `fit` (balanced) so an inherited or set economy mode does not
	// downgrade models to `low` when the user only wants fast delivery; quality (`high`) stays `high`.
	if job.Pace == routing.PaceUrgent && job.Band == "low" {
		job.Band = "fit"
	}
	cands, notes := d.candidates(ctx, r, job, kindNarrow, ln.run, repo, job.Level.String())
	cands = append(cands, extra...)
	ranked, rnotes := routing.Rank(job, cands)
	ranked = offPeakFirst(d, r, ranked, func(c routing.Candidate) (string, string) { return c.CLI, c.ID })
	return ranked, append(notes, rnotes...)
}

// catalogEffortJob is the `models.efforts` job a pick for a catalog kind of work at a level runs as, the same
// job a spawn or review of that work gets: build UI work is `build_ui`, light build is `trivial`, a strong review
// is the risky one (no mode step), a lookup researches as an asker does, and a judge is its own kind.
func catalogEffortJob(kind routing.Kind, level routing.Level) string {
	switch kind {
	case routing.Lead, routing.Plan:
		return "plan"
	case routing.BuildUI:
		return "build_ui"
	case routing.Build:
		if level == routing.Light {
			return "trivial"
		}
		return "build"
	case routing.Review:
		switch level {
		case routing.Strong:
			return "review_risky"
		case routing.Light:
			return "review_small"
		}
		return "review"
	case routing.Lookup:
		return roleEffortJob("asker")
	case routing.Understand:
		return "understand"
	case routing.Research:
		return "research"
	}
	if settings.IsJudgeKind(string(kind)) {
		return string(kind)
	}
	return "build"
}

// catalogEffortForModel is the catalog cell's effort for model on kind for an effort job
// (`models.efforts` job names), at the pick's own level first when it has one (`light`, `mid`, `strong`),
// else by the job's preferred size first. "" when the catalog names none.
func (d *Daemon) catalogEffortForModel(r store.Reader, kind, model, effortJob, level string) string {
	catKind, sizes := effortJobCatalog(effortJob)
	if level != "" {
		sizes = append([]string{level}, sizes...)
	}
	cat := d.catalog(r)
	for _, m := range cat {
		rt, ok := m.Routes[kind]
		if !ok || rt.ID != model {
			continue
		}
		cell, ok := m.Fit[catKind]
		if !ok {
			return ""
		}
		for _, sz := range sizes {
			if e := cell.Effort.EffortFor(sz); e != "" {
				return e
			}
		}
		return ""
	}
	return ""
}

// effortJobCatalog maps an effort job to its catalog kind and preferred sizes, strongest signal first.
func effortJobCatalog(job string) (string, []string) {
	switch job {
	case "plan":
		return "plan", []string{"strong", "mid", "light"}
	case "build_ui":
		return "build_ui", []string{"mid", "strong", "light"}
	case "trivial":
		return "build", []string{"light", "mid", "strong"}
	case "review_risky":
		return "review", []string{"strong", "mid", "light"}
	case "review_large":
		return "review", []string{"mid", "strong", "light"}
	case "review_small", "review":
		return "review", []string{"light", "mid", "strong"}
	case "lookup":
		return "lookup", []string{"light", "mid", "strong"}
	case "understand":
		return "understand", []string{"mid", "strong", "light"}
	case "research":
		return "research", []string{"mid", "strong", "light"}
	case "build":
		return "build", []string{"mid", "strong", "light"}
	case "judge_classify":
		return job, []string{"light", "mid", "strong"}
	}
	if settings.IsJudgeKind(job) {
		return job, []string{"mid", "strong", "light"}
	}
	return "build", []string{"mid", "strong", "light"}
}

// levelOfTier maps a tier name to its catalog level: light/mid/strong as themselves, top as strong.
func levelOfTier(tier string) routing.Level {
	switch tier {
	case "light":
		return routing.Light
	case "mid":
		return routing.Mid
	default:
		return routing.Strong
	}
}

// catalogReviewChainBand is the computed reviewer entries (`kind:model`) for a review level with a lean preset
// on the ranked job (a zero lean leaves the rank to the run's/host's, as in rankedCandidates; a strength job
// takes no band). repo is the PR's repo top ("" when none): a repo in `repos.no_free_models` keeps its code
// from the free models in a computed chain exactly as in a pinned one.
func (d *Daemon) catalogReviewChainBand(r store.Reader, level routing.Level, strength bool, authorFamily, repo string, ln lean) []string {
	job := routing.Job{Kind: routing.Review, Level: level, Strength: strength, AuthorFamily: authorFamily}
	if ln.band != "" && !strength {
		job.Band = ln.band
	}
	ranked, _ := d.rankedCandidates(context.Background(), r, job, "", repo, ln)
	var out []string
	for _, c := range ranked {
		// Slot entries split on the first ":" (splitSlot), so name the pair cli:id here — never
		// routePickName's cli/model form, which no consumer of a review chain can parse.
		out = append(out, c.CLI+":"+c.ID)
	}
	return out
}

// kindForModel resolves a bare model id to the CLI whose catalog route (or live list) names it.
// More than one CLI listing it, or none, is an error naming the CLIs (the caller adds --kind).
func (d *Daemon) kindForModel(ctx context.Context, r store.Reader, model string) (string, error) {
	seen := map[string]bool{}
	var clis []string
	add := func(k string) {
		if !seen[k] && d.installed(k) {
			seen[k] = true
			clis = append(clis, k)
		}
	}
	for _, m := range d.catalog(r) {
		for cli, rt := range m.Routes {
			if rt.ID == model {
				add(cli)
			}
		}
	}
	if costs, known := d.openCodeCosts(); known {
		if _, ok := costs[model]; ok {
			add(opencode.Kind)
		}
	}
	// agy's live listing names families the catalog may lag; an uninstalled agy names nothing.
	if d.installed("agy") {
		for _, fam := range d.listedFamilies(ctx, false)["agy"] {
			if fam == model {
				add("agy")
			}
		}
	}
	if len(clis) == 1 {
		return clis[0], nil
	}
	if isLocalModel(model) { // every CLI that reaches an engine lists it: OpenCode first, as a pick prefers
		for _, k := range localKinds {
			if seen[k] {
				return k, nil
			}
		}
	}
	sort.Strings(clis)
	if len(clis) > 1 {
		return "", invalid("--model %q is listed by %s: add --kind <cli> to say which may run it", model, strings.Join(clis, ", "))
	}
	return "", invalid("--model %q names no CLI: no installed CLI's catalog route or live model list names it; add --kind <cli> if one runs it under another id", model)
}

func listContains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// mergeFitCell lays a pinned fit cell over the catalog's: each field the pin sets wins.
func mergeFitCell(cur, pin settings.CatalogCell) settings.CatalogCell {
	if pin.Rating != "" {
		cur.Rating = pin.Rating
	}
	if pin.Effort.Has() {
		cur.Effort = pin.Effort
	}
	if pin.Raise != "" {
		cur.Raise = pin.Raise
	}
	if pin.Evidence != "" {
		cur.Evidence = pin.Evidence
	}
	return cur
}

// payPerUseWhy is the skip reason for a pay-per-use route no account has prepaid credit for. A Grok Build account
// whose reading says pay-as-you-go is off gets that as the reason (its plan named), the generic one otherwise.
func (d *Daemon) payPerUseWhy(r store.Reader, kind, model string) string {
	const generic = "a pay-per-use model and no prepaid credit is configured for it"
	if kind != cursor.Kind {
		return generic
	}
	for _, a := range d.accountTryOrder(r, kind, model, "") {
		if rd := d.grokRateLimitsCached(a); rd != nil && rd.prepaidKnown && !rd.prepaidEnabled() {
			plan := rd.plan
			if plan == "" {
				plan = "plan"
			}
			return "a pay-per-use model, and pay-as-you-go is off on Grok Build " + plan
		}
	}
	return generic
}
