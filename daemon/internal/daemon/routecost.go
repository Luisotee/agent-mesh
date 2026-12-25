package daemon

import (
	"context"
	"fmt"
	"math"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/codex"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/cursor"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/routing"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// The cost ranking (docs/model-routing.md, "Cost"): a route's cost is what one task takes out of the plan it draws
// from, in that plan's money: plan money × (1 + days of the plan the task eats ÷ routing.bite_days) × expiry discount.
// One rule for every CLI and plan; a plan with no figure is assumed to cover 30 times its fee, and says so.

// assumedCovers is the multiple of its fee a subscription's quota is taken to be worth at list price when neither the
// host nor the feed gives one: no vendor publishes it, and the figures found (20-45×) and this host's measurement
// (26-34× for Claude Max) are consistent with it.
const assumedCovers = 30.0

// refreshStaleEvery is how often the cost ranking asks for one stale meter's refresh at most.
const refreshStaleEvery = 10 * time.Minute

// costRules are the settings one ranking pass reads once.
type costRules struct {
	levelWorth float64       // routing.level_worth as a factor
	biteDays   float64       // routing.bite_days in days (0: no bite weight)
	freshFor   time.Duration // usage.fresh_for
	soon       soonRule
	goWatch    map[string]goWatched // the Go catalog's live prices and per-model monthly limits
}

func (d *Daemon) costRulesOf(r store.Reader) costRules {
	cr := costRules{levelWorth: d.levelWorth(r), biteDays: 1, freshFor: 6 * time.Hour, soon: d.soonRuleOf(r)}
	if v, ok := d.settingNumber(r, "routing.bite_days"); ok {
		cr.biteDays = v / 86400
	}
	if v, ok := d.settingNumber(r, "usage.fresh_for"); ok {
		cr.freshFor = time.Duration(v * float64(time.Second))
	}
	cr.goWatch = loadGoWatchSnapshot(d.paths.GoModels()).Models
	return cr
}

// levelWorth is `routing.level_worth` as a factor (150 → 1.5).
func (d *Daemon) levelWorth(r store.Reader) float64 {
	if v, ok := d.settingNumber(r, "routing.level_worth"); ok {
		return v / 100
	}
	return 1.5
}

// settingNumber reads a numeric leaf; false when it can't be read.
func (d *Daemon) settingNumber(r store.Reader, key string) (float64, bool) {
	v, err := d.Setting(r, key)
	if err != nil {
		return 0, false
	}
	f, ok := v.(float64)
	return f, ok
}

// soonRule is the final-hours rule (`usage.reset_soon*`): a long window within the later of a fixed time and a share
// of its length before its reset, with enough of it unused.
type soonRule struct {
	on     bool
	window time.Duration
	share  float64 // of the window's length, 0..1
	unused float64 // percent
}

func (d *Daemon) soonRuleOf(r store.Reader) soonRule {
	s := soonRule{on: d.settingBool(r, "usage.reset_soon")}
	if v, ok := d.settingNumber(r, "usage.reset_soon_window"); ok {
		s.window = time.Duration(v * float64(time.Second))
	}
	if v, ok := d.settingNumber(r, "usage.reset_soon_share"); ok {
		s.share = v / 100
	}
	if v, ok := d.settingNumber(r, "usage.reset_soon_unused"); ok {
		s.unused = v
	}
	return s
}

// soon reports whether a window of length resetting at resets, used percent, is in its final hours at now, and how
// long it has left.
func (s soonRule) soon(used float64, resets time.Time, length time.Duration, now time.Time) (time.Duration, bool) {
	if !s.on || resets.IsZero() || s.window <= 0 { // a window of 0 turns the signal off, as it always has
		return 0, false
	}
	span := max(s.window, time.Duration(s.share*float64(length)))
	left := resets.Sub(now)
	return left, left > 0 && left <= span && 100-used >= s.unused
}

// windowDiscount is one long window's expiry discount: min(1, share of time left ÷ share of quota left)², so quota
// that cannot be spent before the reset at the pace so far counts for less. 1 for a spent window (the holds stop it)
// or one without a reset.
func windowDiscount(w poolWindow, now time.Time) float64 {
	left := w.resets.Sub(now)
	quotaLeft := (100 - w.used) / 100
	if w.resets.IsZero() || w.window <= 0 || left <= 0 || quotaLeft <= 0 {
		return 1
	}
	f := math.Min(1, (float64(left)/float64(w.window))/quotaLeft)
	return f * f
}

// poolFacts is what the ranking reads off a route's pool: its state, its expiry discount (1: none), whether the CLI
// has meter readings at all, its tightest fresh remaining percent across all active windows (short and long), and a
// line for `mesh route`.
type poolFacts struct {
	state          routing.PoolState
	discount       float64
	readings       bool
	hasFreshWindow bool
	minLeft        float64
	account        string // the account the pick would start on (its meter is the one read)
	note           string
}

// poolOf reads a route's pool on the account a pick would use: the final-hours rule and the expiry discount, both
// from the long windows only and only from a fresh reading, plus the tightest remaining percent across all fresh
// active windows (short and long) for urgent pace's headroom check. A stale meter gets a background refresh.
func (d *Daemon) poolOf(ctx context.Context, r store.Reader, cr costRules, kind, model string) poolFacts {
	pf := poolFacts{state: routing.Normal, discount: 1}
	account := d.pickAccount(r, kind, model)
	pf.account = account
	windows := d.poolWindows(ctx, r, kind, model, account)
	pf.readings = len(windows) > 0 || d.meterHasReadings(kind, model, account)
	now := d.now()
	for _, w := range windows {
		if w.at.IsZero() || now.Sub(w.at) > cr.freshFor || (!w.resets.IsZero() && !w.resets.After(now)) {
			continue
		}
		left := math.Max(0, 100-w.used)
		if !pf.hasFreshWindow || left < pf.minLeft {
			pf.hasFreshWindow, pf.minLeft = true, left
		}
	}
	var long []poolWindow
	for _, w := range windows {
		if w.weekly {
			long = append(long, w)
		}
	}
	if len(long) == 0 {
		// No current long window: ask the meter (rate-limited), so a subscription never read yet (a fresh install, a
		// new account) is costed on its plan once its first reading lands, rather than as pay per use for good.
		d.refreshMeterBG(kind, model, account)
		return pf
	}
	var oldest time.Time
	for _, w := range long {
		if oldest.IsZero() || w.at.Before(oldest) {
			oldest = w.at
		}
	}
	if oldest.IsZero() || now.Sub(oldest) > cr.freshFor {
		d.refreshMeterBG(kind, model, account)
		if !oldest.IsZero() {
			pf.note = "meter " + ago(now.Sub(oldest)) + " old: no discount"
		} else {
			pf.note = "meter reading has no time: no discount"
		}
		return pf
	}
	// The largest discount: quota counts as expiring only when no other long window stops it from being spent.
	discounts := make([]float64, len(long))
	for i, w := range long {
		discounts[i] = windowDiscount(w, now)
	}
	pf.discount = slices.Max(discounts)
	for i, w := range long {
		left, ok := cr.soon.soon(w.used, w.resets, w.window, now)
		if !ok {
			continue
		}
		blocked := false
		for j := range long {
			if j != i && discounts[j] >= 1 {
				blocked = true // another long window at or ahead of its pace would stop the spend
			}
		}
		if !blocked {
			pf.state = routing.Surplus
			pf.note = fmt.Sprintf("resets in %s with %.0f%% unused: first", ago(left), 100-w.used)
			return pf
		}
	}
	if pf.discount < 1 {
		pf.note = fmt.Sprintf("expiry discount ×%.2f", pf.discount)
	}
	return pf
}

// meterHasReadings reports whether a CLI's meter has a stored reading at all on the account, of any age and whatever
// the model: a subscription is in use there even when no window names this model or the reading is stale (a stale
// reading only loses its discount, never the plan).
func (d *Daemon) meterHasReadings(kind, model, account string) bool {
	nonEmpty := func(path string) bool {
		st, err := os.Stat(path)
		return err == nil && st.Size() > 0
	}
	switch {
	case goModel(kind, model):
		return nonEmpty(d.paths.GoUsageFor(goHoldAccount(kind, account)))
	case kind == "agy":
		return nonEmpty(d.paths.AgyUsageFor(account))
	case kind == "claude":
		snap := readClaudeUsageFile(d.paths.ClaudeUsageFor(account))
		return snap != nil && len(snap.Windows) > 0
	case kind == codex.Kind:
		return d.codexRateLimitsCached(account) != nil
	case kind == cursor.Kind:
		return d.grokRateLimitsCached(account) != nil
	}
	return false
}

// pickAccount is the account a pick of kind/model would start on: the first of its try order that does not hold the
// model, else the first ("" when the CLI has only its default login).
func (d *Daemon) pickAccount(r store.Reader, kind, model string) string {
	accts := d.accountTryOrder(r, kind, model, "")
	if len(accts) == 0 {
		return ""
	}
	now := d.now()
	for _, a := range accts {
		var until time.Time
		var err error
		if goModel(kind, model) {
			until, _, err = d.goEntryHold(r, kind, a, model, now)
		} else {
			until, _, err = d.modelHoldFor(r, kind, a, model, now)
		}
		if err == nil && until.IsZero() {
			return a
		}
	}
	return accts[0]
}

// refreshMeterBG refreshes a stale meter in the background, at most every refreshStaleEvery per CLI and account: a
// pick never waits on the network for it.
func (d *Daemon) refreshMeterBG(kind, model, account string) {
	meter := kind
	if goModel(kind, model) {
		meter, account = "opencode-go", goHoldAccount(kind, account)
	}
	key := meter + "\x00" + account
	now := d.now()
	d.rt.usage.mu.Lock()
	if d.rt.usage.refreshed == nil {
		d.rt.usage.refreshed = map[string]time.Time{}
	}
	if at, ok := d.rt.usage.refreshed[key]; ok && now.Sub(at) < refreshStaleEvery {
		d.rt.usage.mu.Unlock()
		return
	}
	d.rt.usage.refreshed[key] = now
	d.rt.usage.mu.Unlock()
	d.goBG(func() {
		ctx, cancel := d.stopCtx()
		defer cancel()
		switch meter {
		case "opencode-go":
			d.goUsage(ctx, account, true, false)
		case "claude":
			d.claudeUsage(ctx, account, true, false)
		case codex.Kind:
			d.codexRateLimits(ctx, account, false)
		case "agy":
			d.agyUsageRows(ctx, account, true, false)
		case cursor.Kind:
			d.grokRateLimits(ctx, account, false)
		}
	})
}

// planKindOf is the `plans.<kind>` a route draws from: OpenCode Go's for a Go model on any CLI, else the CLI's own.
func planKindOf(kind, model string) string {
	if goModel(kind, model) {
		return "opencode"
	}
	return kind
}

// planVariantFor is the plan a route of planKind is costed on: the host's named one, else the feed's usual one
// (`fallback`) when the CLI's meter has readings (a subscription is in use), else none (pay per use). how says which.
func (d *Daemon) planVariantFor(r store.Reader, planKind, account string, readings bool) (settings.PlanVariant, string, bool) {
	if v, id, ok := d.hostVariant(r, planKind); ok {
		return v, id, true
	}
	if planKind == cursor.Kind {
		// Grok Build names its plan in its own meter ("Free", "Plus", ...): a host that names none is costed on the
		// plan its account is on, not on the feed's usual one.
		if rd := d.grokRateLimitsCached(account); rd != nil {
			if id := strings.ToLower(strings.TrimSpace(rd.plan)); id != "" {
				// A plan name the feed does not know is no plan here: pay per use, never the fallback (which is free).
				if v, ok := d.appliedPlans()[planKind][id]; ok {
					return v, id, true
				}
				return settings.PlanVariant{}, "", false
			}
		}
	}
	if !readings {
		return settings.PlanVariant{}, "", false
	}
	plans := d.appliedPlans()[planKind]
	ids := make([]string, 0, len(plans))
	for id := range plans {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		if plans[id].Fallback {
			return plans[id], id, true
		}
	}
	return settings.PlanVariant{}, "", false
}

// routeCost is one task's cost on a route, whether it is known (a paid route needs a list price), and how it was
// reached, for `mesh route`.
func (d *Daemon) routeCost(r store.Reader, cr costRules, key string, m settings.CatalogModel, rt settings.CatalogRoute, kind, id string, free, local bool, pf poolFacts) (float64, bool, string) {
	switch {
	case local:
		return 0, true, "local"
	case free:
		return 0, true, "free"
	}
	price := rt.Price
	if price == nil {
		price = m.Price
	}
	if w, ok := cr.goWatch[id]; ok && goModel(kind, id) && (w.In > 0 || w.Out > 0) {
		price = &settings.CatalogPrice{In: w.In, Out: w.Out, CacheRead: w.Cache}
	}
	if price == nil || (price.TaskCost() <= 0 && !price.Free) {
		return 0, false, "no list price: ranked after the priced routes"
	}
	list := price.TaskCost()
	if price.Free || list <= 0 {
		return 0, true, "free"
	}
	planKind := planKindOf(kind, id)
	v, vid, ok := d.planVariantFor(r, planKind, pf.account, pf.readings)
	// OpenCode's paid models outside Go are bought from Zen credit at list price: pay per use, whatever the plan.
	zen := kind == opencode.Kind && !goModel(kind, id)
	if rt.PayPerUse || zen || !ok || slices.Contains(v.PayPerUse, key) {
		return list, true, fmt.Sprintf("pay per use: $%s", money(list))
	}
	hostFee, _ := d.settingNumber(r, "plans."+planKind+".fee")
	hostCovers, _ := d.settingNumber(r, "plans."+planKind+".covers")
	fee := v.Fee
	if hostFee > 0 {
		fee = hostFee
	}
	var planMoney, days float64
	var how string
	limit := 0.0
	if w, ok := cr.goWatch[id]; ok && goModel(kind, id) {
		limit, _ = w.Monthly[vid].(float64)
	}
	switch {
	case limit > 0 && fee > 0:
		// OpenCode Go states a monthly limit per model: one task takes list ÷ limit of the plan's month.
		share := list / limit
		planMoney, days = fee*share, 30*share
		how = fmt.Sprintf("%.2g%% of the %s month, %.2g days of it", share*100, v.Label, days)
	default:
		covers, assumed := hostCovers, false
		if covers <= 0 {
			for _, p := range v.Pools {
				if slices.Contains(p.Models, key) && p.Covers > 0 {
					covers = p.Covers
				}
			}
		}
		if covers <= 0 {
			covers = v.Covers
		}
		if covers <= 0 {
			covers, assumed = assumedCovers, true
		}
		planMoney, days, how = coverShare(list, fee, covers, assumed, v.Label)
	}
	cost := biteCost(cr, planMoney, days, pf.discount)
	return cost, true, fmt.Sprintf("%s: $%s", how, money(cost))
}

// coverShare is what one task of list price takes of a plan whose quota is worth `covers` times its fee at list price
// (assumed: a figure nobody published): its money, the days of the plan's month it eats (0 with no fee) and the words.
func coverShare(list, fee, covers float64, assumed bool, label string) (planMoney, days float64, how string) {
	planMoney = list / covers
	if fee > 0 {
		days = 30 * planMoney / fee
	}
	how = fmt.Sprintf("list $%s ÷ %g", money(list), covers)
	if assumed {
		how += " (assumed)"
	}
	if fee > 0 {
		how += fmt.Sprintf(", %.2g days of %s", days, label)
	}
	return planMoney, days, how
}

// biteCost is a task's cost in plan money: the money weighted by the days of the plan it eats (routing.bite_days),
// times the pool's expiry discount.
func biteCost(cr costRules, planMoney, days, discount float64) float64 {
	weight := 1.0
	if cr.biteDays > 0 {
		weight += days / cr.biteDays
	}
	return planMoney * weight * discount
}

// money formats a dollar figure with two significant digits below a dollar.
func money(v float64) string {
	if v >= 1 {
		return fmt.Sprintf("%.2f", v)
	}
	return fmt.Sprintf("%.2g", v)
}
