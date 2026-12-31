package daemon

import (
	"context"
	"encoding/json"
	"os/exec"
	"strings"
	"time"

	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/cursor"
	"github.com/Luisotee/agent-mesh/daemon/internal/proc"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// Grok Build quota (verified live on 2.0.21, 2026-12-18): `grok usage --json` prints
// {"status":"ok","plan":"Free","period":null,"usedPercent":74.0,"resetsAt":"2027-01-29T23:37:02Z",...} — one pool
// shared across the Grok apps and Grok Build, sized by the X Subscription tier. The pool runs weekly or monthly
// by plan (grok's docs: `period` is "weekly" or "monthly", null when grok doesn't know it; the Free plan's resets
// land a month apart — 2026-12-29, then 2027-01-29 — so Free is monthly, and the docs' Pro example is weekly).
// Every failure (no binary, signed out, unparseable output) is a nil reading, never a guessed number: hand-set
// holds cover those hosts.

type grokRateReading struct {
	plan         string
	used         float64
	resets       time.Time
	at           time.Time
	period       string // the usage JSON's period as sent ("weekly"/"monthly", "" when null or absent)
	window       string // the pool's window: usageWindowWeek or usageWindowMonth, resolved by grokWindowOf
	payAsYouGo   string // the usage JSON's payAsYouGo.mode ("disabled" on the Free plan, checked live)
	prepaidKnown bool   // a reading was taken at all (payAsYouGo present in it, even when disabled)
}

// grokWindowOf resolves a reading's pool window (usageWindowWeek or usageWindowMonth). The meter's own `period`
// wins. Without it: a reset more than a week (and a day's slack for a skewed clock) ahead cannot be a weekly
// window (one resets within seven days of any reading in it), so the pool is monthly; a reading of the same
// reset that was itself taken more than that before it (or was already resolved monthly) is the same monthly
// window near its end, never a weekly one; the Free plan is monthly (live evidence above). What remains reads
// weekly, the docs' paid-plan shape.
func grokWindowOf(r, prev *grokRateReading) string {
	switch strings.ToLower(strings.TrimSpace(r.period)) {
	case usageWindowMonth, "monthly":
		return usageWindowMonth
	case usageWindowWeek, "weekly":
		return usageWindowWeek
	}
	farOff := func(from, resets time.Time) bool {
		return !resets.IsZero() && resets.Sub(from) > weeklyWindow+24*time.Hour
	}
	if farOff(r.at, r.resets) {
		return usageWindowMonth
	}
	if prev != nil && !prev.resets.IsZero() && prev.resets.Equal(r.resets) &&
		(prev.window == usageWindowMonth || farOff(prev.at, prev.resets)) {
		return usageWindowMonth
	}
	if strings.EqualFold(strings.TrimSpace(r.plan), "Free") {
		return usageWindowMonth
	}
	return usageWindowWeek
}

// monthlyPool reports whether the reading's pool is the monthly one.
func (r *grokRateReading) monthlyPool() bool { return r.window == usageWindowMonth }

// fetchGrokRateLimits runs `grok usage --json` once and parses it.
func (d *Daemon) fetchGrokRateLimits(ctx context.Context, env map[string]string) *grokRateReading {
	bin, ok := d.cliBinary(cursor.Kind)
	if !ok {
		return nil
	}
	if env == nil {
		env = d.cliBaseEnv()
	}
	// Nobody signed in to a home without grok's folder, and in such a home (a throwaway daemon's) this command would only
	// unpack grok's runtime, 387 MB (seen on 2.0.21). The folder and not its auth.json, which some logins don't write.
	if !pathExists(cursor.GrokHome(env)) {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "usage", "--json")
	cmd.Env = envSlice(env)
	group := proc.Isolate(cmd, true) // its own process group: a timeout kills helpers it spawned, not just the child
	cmd.Cancel = group.Kill
	cmd.WaitDelay = 500 * time.Millisecond
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	var res struct {
		Status      string  `json:"status"`
		Plan        string  `json:"plan"`
		Period      *string `json:"period"`
		UsedPercent float64 `json:"usedPercent"`
		ResetsAt    string  `json:"resetsAt"`
		PayAsYouGo  *struct {
			Mode string `json:"mode"`
		} `json:"payAsYouGo"`
	}
	if json.Unmarshal(out, &res) != nil || res.Status != "ok" {
		return nil
	}
	r := &grokRateReading{plan: res.Plan, used: res.UsedPercent, at: d.now()}
	if res.Period != nil {
		r.period = *res.Period
	}
	if res.PayAsYouGo != nil {
		r.payAsYouGo, r.prepaidKnown = res.PayAsYouGo.Mode, true
	}
	if res.ResetsAt != "" {
		if t, perr := time.Parse(time.RFC3339, res.ResetsAt); perr == nil {
			r.resets = t
		}
	}
	return r
}

// grokRateLimits is the last reading for an account ("" is the default login), refetched when forced or older
// than ten minutes, with a failure backoff like Codex's (usageFailureTTL).
func (d *Daemon) grokRateLimits(ctx context.Context, account string, force bool) *grokRateReading {
	d.rt.usage.mu.Lock()
	if d.rt.usage.grokRates == nil {
		d.rt.usage.grokRates = map[string]*grokRateReading{}
	}
	if d.rt.usage.grokFailed == nil {
		d.rt.usage.grokFailed = map[string]time.Time{}
	}
	cached := d.rt.usage.grokRates[account]
	if cached != nil && !force && d.now().Sub(cached.at) < 10*time.Minute {
		d.rt.usage.mu.Unlock()
		return cached
	}
	if !force {
		if at, failed := d.rt.usage.grokFailed[account]; failed && d.now().Sub(at) < usageFailureTTL {
			d.rt.usage.mu.Unlock()
			return cached // back off after a failed probe: no new subprocess yet
		}
	}
	d.rt.usage.mu.Unlock()
	env := d.cliBaseEnv()
	for k, v := range d.accountEnvFor(cursor.Kind, account) {
		env[k] = v // an added account's own GROK_HOME, as its launches use
	}
	r := d.fetchGrokRateLimits(ctx, env)
	if r != nil {
		r.window = grokWindowOf(r, cached)
	}
	d.rt.usage.mu.Lock()
	if r != nil {
		d.rt.usage.grokRates[account] = r
		delete(d.rt.usage.grokFailed, account)
		d.rt.usage.mu.Unlock()
		return r
	}
	d.rt.usage.grokFailed[account] = d.now()
	d.rt.usage.mu.Unlock()
	return cached // a failed (forced) refresh keeps the last reading, as Codex's does; nil when there is none
}

// grokRateLimitsCached returns the last reading for an account without fetching: the reserve check's
// cache-only path, so it never shells out under the store's writer lock (warmUsage fetches outside it).
func (d *Daemon) grokRateLimitsCached(account string) *grokRateReading {
	d.rt.usage.mu.Lock()
	defer d.rt.usage.mu.Unlock()
	if d.rt.usage.grokRates == nil {
		return nil
	}
	return d.rt.usage.grokRates[account]
}

// grokPrepaidOK reports whether the cached grok reading for one account ("" is the default login, an added
// account's warmed by warmUsage before a pick) shows prepaid pay-as-you-go credit configured for that
// account: a pay-per-use route (Grok Build's third-party models, catalog `pay_per_use`) may join a pick on
// an account only when that account has credit. It is cache-only, like the reserve check's other readings:
// candidates() must never shell out to learn it under a pick. No cached reading for the account reads as
// not configured, fail-closed; warmUsage fills the cache before picks, and `mesh usage` before a preview.
func (d *Daemon) grokPrepaidOK(account string) bool {
	d.rt.usage.mu.Lock()
	defer d.rt.usage.mu.Unlock()
	r := d.rt.usage.grokRates[account]
	return r != nil && r.prepaidEnabled()
}

// prepaidEnabled reports whether a reading's payAsYouGo mode is a known enabled value: an allowlist, fail
// closed. The Free plan reads "disabled" (checked live); no enabled spelling has been seen live, so only
// "enabled" opens the gate and an unknown or error mode never does.
func (r *grokRateReading) prepaidEnabled() bool {
	return r.prepaidKnown && strings.EqualFold(strings.TrimSpace(r.payAsYouGo), "enabled")
}

type grokReserveHit struct {
	used   float64
	line   float64
	plan   string
	resets string
	window string // usageWindowWeek or usageWindowMonth: the pool this reading resolved to
	key    string // the setting the line came from, for a message (quota_stop_weekly / quota_stop_monthly)
}

// grokAtReserve reports the pool at or past its reserve line: the weekly line for a weekly pool, the monthly
// one for a monthly pool.
func (d *Daemon) grokAtReserve(ctx context.Context, account string, lim reserveLimits, reviewer bool, allowLive bool) *grokReserveHit {
	if lim.off() {
		return nil
	}
	var r *grokRateReading
	if allowLive {
		r = d.grokRateLimits(ctx, account, false)
	} else {
		r = d.grokRateLimitsCached(account)
	}
	if r == nil || codexWindowStale(r.resets, d.now()) {
		return nil // no reading, or a past-reset one: its usedPercent is history, not a hold
	}
	window := r.window
	if window == "" {
		window = usageWindowWeek // a reading from before window resolution existed (same process): read weekly, as before
	}
	line, _, held := lim.heldLabel(r.used, window, reviewer)
	if !held {
		return nil
	}
	hit := &grokReserveHit{used: r.used, line: line, plan: r.plan, window: window, key: stopKeyLabel(window)}
	if !r.resets.IsZero() {
		hit.resets = r.resets.UTC().Format(time.RFC3339)
	}
	return hit
}

// holdGrokToPoolReset extends a Grok Build limit's hold to the pool's reset when a fresh reading shows the pool
// spent. Grok's limit error names no reset, and the Free plan also stops below a full pool (2.0.25 refused at 51.5%),
// so a pool with room left keeps the `limits.hold` hold noteLimit wrote. Runs in the background: it shells out.
func (d *Daemon) holdGrokToPoolReset(account, model string) {
	d.goBG(func() {
		ctx, cancel := d.stopCtx()
		defer cancel()
		r := d.grokRateLimits(ctx, account, true)
		now := d.now()
		if r == nil || r.used < 100 || !r.resets.After(now) {
			return
		}
		until := r.resets
		if most := now.Add(limitHoldMax); until.After(most) {
			until = most
		}
		if err := d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
			// Only a hold still in force is extended: one a device cleared (`mesh clear-hold`) or that ran out while the
			// reading was taken stays gone, never written back from this late reading.
			row, ok, err := tx.Reader.ModelHoldRow(cursor.Kind, account, model)
			if err != nil || !ok || !row.Until.After(tx.Now()) {
				return err
			}
			return tx.PutModelLimit(cursor.Kind, account, model, until) // only ever extends the hold
		}); err != nil && ctx.Err() == nil {
			d.log.Warn("holding Grok Build to its pool's reset", "account", account, "err", err)
		}
	})
}
