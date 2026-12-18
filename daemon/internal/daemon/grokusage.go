package daemon

import (
	"context"
	"encoding/json"
	"os/exec"
	"strings"
	"time"

	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/cursor"
	"github.com/Luisotee/agent-mesh/daemon/internal/proc"
)

// Grok Build quota (verified live on 2.0.21, 2026-12-18): `grok usage --json` prints
// {"status":"ok","plan":"Free","usedPercent":0.0,"resetsAt":"2026-12-29T23:37:02Z",...} — one weekly pool
// shared across the Grok apps and Grok Build, sized by the X Subscription tier. Every failure (no binary, signed
// out, unparseable output) is a nil reading, never a guessed number: hand-set holds cover those hosts.

type grokRateReading struct {
	plan         string
	used         float64
	resets       time.Time
	at           time.Time
	payAsYouGo   string // the usage JSON's payAsYouGo.mode ("disabled" on the Free plan, checked live)
	prepaidKnown bool   // a reading was taken at all (payAsYouGo present in it, even when disabled)
}

// fetchGrokRateLimits runs `grok usage --json` once and parses it.
func (d *Daemon) fetchGrokRateLimits(ctx context.Context, env map[string]string) *grokRateReading {
	bin, ok := d.cliBinary(cursor.Kind)
	if !ok {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "usage", "--json")
	if env == nil {
		env = d.cliBaseEnv()
	}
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
	if account != "" {
		// An added key account's key, as its launches use it (accountKeyEnv); the inherited credentials are
		// dropped so the account's own key is the only one grok sees.
		for _, k := range accountCredentialEnv[cursor.Kind] {
			delete(env, k)
		}
		for k, v := range d.accountKeyEnv(cursor.Kind, account) {
			env[k] = v
		}
	}
	r := d.fetchGrokRateLimits(ctx, env)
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

// grokPrepaidOK reports whether any cached grok reading (the default login's, or an added account's warmed
// by warmUsage before a pick) shows prepaid pay-as-you-go credit configured: a pay-per-use route (Grok
// Build's third-party models, catalog `pay_per_use`) may join a default or top-tier pick only then. With no
// cached reading it takes one for the default login (cached ten minutes, as every grok reading is); a failed
// or disabled reading is not configured, fail-closed.
func (d *Daemon) grokPrepaidOK(ctx context.Context) bool {
	cachedPrepaid := func() bool {
		d.rt.usage.mu.Lock()
		defer d.rt.usage.mu.Unlock()
		for _, r := range d.rt.usage.grokRates {
			if r != nil && r.prepaidEnabled() {
				return true
			}
		}
		return false
	}
	if cachedPrepaid() {
		return true
	}
	r := d.grokRateLimits(ctx, "", false)
	return r != nil && r.prepaidEnabled()
}

// prepaidEnabled reports whether a reading's payAsYouGo mode is anything but off: the Free plan reads
// "disabled" (checked live); any other present mode is credit configured.
func (r *grokRateReading) prepaidEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(r.payAsYouGo)) {
	case "", "disabled", "none", "off":
		return false
	}
	return r.prepaidKnown
}

type grokReserveHit struct {
	used        float64
	line        float64
	plan        string
	resets      string
	reviewsOnly bool
}

// grokAtReserve reports the weekly pool at or past its reserve line.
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
	line, ro, held := lim.held(r.used, true, reviewer)
	if !held {
		return nil
	}
	hit := &grokReserveHit{used: r.used, line: line, plan: r.plan, reviewsOnly: ro}
	if !r.resets.IsZero() {
		hit.resets = r.resets.UTC().Format(time.RFC3339)
	}
	return hit
}
