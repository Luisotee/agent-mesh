package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os/exec"
	"time"

	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/codex"
	"github.com/Luisotee/agent-mesh/daemon/internal/proc"
)

// Codex quota (from docs, unverified live – no `codex` on the writing host): the app-server's
// `account/rateLimits/read` returns `rateLimits.primary`/`secondary` windows, each with `usedPercent` and
// `resetsAt` (unix seconds), plus `rateLimitResetCredits` (surfaced as a notice only – credits are never
// auto-consumed). It needs ChatGPT auth; an API-key host gets an error here and simply stays unmeasured,
// covered by hand-set holds. Every failure is a nil reading, never a guessed number.

type codexRateWindow struct {
	UsedPercent        float64 `json:"usedPercent"`
	WindowDurationMins int64   `json:"windowDurationMins"` // 0 (null) when the backend names no length
	ResetsAt           int64   `json:"resetsAt"`
}

// span is the window's length as CliUsageWindow.label names it, by its duration, else by its place in the reading.
func (w *codexRateWindow) span(byPlace string) string {
	switch days := float64(w.WindowDurationMins) / (24 * 60); {
	case days <= 0:
		return byPlace
	case days < 2:
		return usageWindowShort
	case days < 15:
		return usageWindowWeek
	default:
		return usageWindowMonth
	}
}

var codexWindowNames = map[string]string{usageWindowShort: "five-hour window", usageWindowWeek: "weekly window", usageWindowMonth: "monthly window"}

// codexSpendLimit is the monthly spend limit a workspace may set for a person; `limit` is "unlimited" for none.
type codexSpendLimit struct {
	Limit            string  `json:"limit"`
	RemainingPercent float64 `json:"remainingPercent"`
	ResetsAt         int64   `json:"resetsAt"`
}

type codexRateLimits struct {
	Primary         *codexRateWindow `json:"primary"`
	Secondary       *codexRateWindow `json:"secondary"`
	IndividualLimit *codexSpendLimit `json:"individualLimit"`
}

type codexRateReading struct {
	windows []struct {
		label  string
		span   string // usageWindowShort, usageWindowWeek or usageWindowMonth
		weekly bool
		used   float64
		resets time.Time
	}
	// spend is the person's monthly spend limit, shown only: it holds nothing back. nil when the account has none.
	spend   *codexSpendLimit
	credits int
	at      time.Time
	// seen counts the windows the response actually carried (primary and secondary): a partial response
	// missing one is unknown for that window, never an unspent one (reconcileCodexHolds).
	seen int
}

// fetchCodexRateLimits talks JSON-RPC to a short-lived `codex app-server` over stdio.
func (d *Daemon) fetchCodexRateLimits(ctx context.Context, env map[string]string) *codexRateReading {
	bin, ok := d.cliBinary(codex.Kind)
	if !ok {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "app-server", "--listen", "stdio://")
	if env == nil {
		env = d.cliBaseEnv()
	}
	cmd.Env = envSlice(env)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil
	}
	cmd.Stderr = io.Discard          // never shown as a reading, and unbounded buffering of a chatty child helps nobody
	group := proc.Isolate(cmd, true) // its own process group: a timeout kills helpers it spawned, not just the child
	cmd.Cancel = group.Kill
	cmd.WaitDelay = 500 * time.Millisecond
	if err := cmd.Start(); err != nil {
		return nil
	}
	group.Started()
	defer group.Close()
	defer func() {
		cancel() // before Wait: a child that ignores stdin EOF is killed by the context, not waited on to the deadline
		_ = stdin.Close()
		_ = cmd.Wait()
	}()
	send := func(v any) bool {
		b, err := json.Marshal(v)
		if err != nil {
			return false
		}
		_, err = stdin.Write(append(b, '\n'))
		return err == nil
	}
	if !send(map[string]any{"jsonrpc": "2.0", "method": "initialize", "id": 1, "params": map[string]any{
		"clientInfo": map[string]any{"name": "agent-mesh", "version": "1"},
	}}) {
		return nil
	}
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 0, 64<<10), 4<<20)
	var reading *codexRateReading
	sentRead := false
	for sc.Scan() {
		var msg struct {
			ID     *int            `json:"id"`
			Method string          `json:"method"`
			Result json.RawMessage `json:"result"`
			Error  json.RawMessage `json:"error"`
		}
		if json.Unmarshal(sc.Bytes(), &msg) != nil {
			continue
		}
		if msg.ID != nil && *msg.ID == 1 {
			if len(msg.Error) > 0 {
				return nil
			}
			_ = send(map[string]any{"jsonrpc": "2.0", "method": "initialized", "params": map[string]any{}})
			if !send(map[string]any{"jsonrpc": "2.0", "method": "account/rateLimits/read", "id": 2, "params": map[string]any{}}) {
				return nil
			}
			sentRead = true
			continue
		}
		if sentRead && msg.ID != nil && *msg.ID == 2 {
			if len(msg.Error) > 0 {
				return nil
			}
			var res struct {
				RateLimits            *codexRateLimits `json:"rateLimits"`
				RateLimitResetCredits *struct {
					AvailableCount int `json:"availableCount"`
				} `json:"rateLimitResetCredits"`
			}
			if json.Unmarshal(msg.Result, &res) != nil || res.RateLimits == nil {
				return nil
			}
			reading = &codexRateReading{at: d.now()}
			if res.RateLimitResetCredits != nil {
				reading.credits = res.RateLimitResetCredits.AvailableCount
			}
			if l := res.RateLimits.IndividualLimit; l != nil && l.Limit != "unlimited" {
				reading.spend = l
			}
			if w := res.RateLimits.Primary; w != nil {
				reading.seen++
				reading.windows = append(reading.windows, struct {
					label  string
					span   string
					weekly bool
					used   float64
					resets time.Time
				}{label: codexWindowNames[w.span(usageWindowShort)], span: w.span(usageWindowShort), weekly: w.span(usageWindowShort) != usageWindowShort, used: w.UsedPercent, resets: codexResetTime(w.ResetsAt)})
			}
			if w := res.RateLimits.Secondary; w != nil {
				reading.seen++
				reading.windows = append(reading.windows, struct {
					label  string
					span   string
					weekly bool
					used   float64
					resets time.Time
				}{label: codexWindowNames[w.span(usageWindowWeek)], span: w.span(usageWindowWeek), weekly: w.span(usageWindowWeek) != usageWindowShort, used: w.UsedPercent, resets: codexResetTime(w.ResetsAt)})
			}
			return reading
		}
	}
	return reading
}

// codexResetTime turns a window's resetsAt into a time; 0 (or a missing/null field) is no known reset, not the epoch.
func codexResetTime(sec int64) time.Time {
	if sec <= 0 {
		return time.Time{}
	}
	return time.Unix(sec, 0)
}

// codexWindowStale reports whether a window's reset is already past: its usedPercent is history, not a hold.
func codexWindowStale(resets time.Time, now time.Time) bool {
	return !resets.IsZero() && !resets.After(now)
}

// codexRateLimitsCached is the last reading for an account ("" is the default login), refetched when forced
// or older than ten minutes. Codex accounts are keyed like the other CLIs' added accounts.
func (d *Daemon) codexRateLimits(ctx context.Context, account string, force bool) *codexRateReading {
	d.rt.usage.mu.Lock()
	if d.rt.usage.codexRates == nil {
		d.rt.usage.codexRates = map[string]*codexRateReading{}
	}
	if d.rt.usage.codexFailed == nil {
		d.rt.usage.codexFailed = map[string]time.Time{}
	}
	cached := d.rt.usage.codexRates[account]
	if cached != nil && !force && d.now().Sub(cached.at) < 10*time.Minute {
		d.rt.usage.mu.Unlock()
		return cached
	}
	if !force {
		if at, failed := d.rt.usage.codexFailed[account]; failed && d.now().Sub(at) < usageFailureTTL {
			d.rt.usage.mu.Unlock()
			return cached // back off after a failed probe (an API-key host fails every time): no new subprocess yet
		}
	}
	d.rt.usage.mu.Unlock()
	env := d.cliBaseEnv()
	for k, v := range d.accountEnvFor(codex.Kind, account) {
		env[k] = v // an added account's own CODEX_HOME, as its launches use
	}
	if account == "" {
		if h := d.usageEnv("CODEX_HOME"); h != "" {
			env["CODEX_HOME"] = h // the default login's own home, as its launches use (cliBaseEnv omits it)
		}
	}
	r := d.fetchCodexRateLimits(ctx, env)
	d.rt.usage.mu.Lock()
	if r != nil {
		d.rt.usage.codexRates[account] = r
		delete(d.rt.usage.codexFailed, account)
		d.rt.usage.mu.Unlock()
		d.reconcileCodexHolds(ctx, account, r)
		return r
	}
	d.rt.usage.codexFailed[account] = d.now()
	d.rt.usage.mu.Unlock()
	return cached // a failed (forced) refresh keeps the last reading, as Claude's snapshot does; nil when there is none
}

// codexRateLimitsCached returns the last reading for an account without fetching: the reserve check's
// cache-only path, so it never shells out under the store's writer lock (warmUsage fetches outside it).
func (d *Daemon) codexRateLimitsCached(account string) *codexRateReading {
	d.rt.usage.mu.Lock()
	defer d.rt.usage.mu.Unlock()
	if d.rt.usage.codexRates == nil {
		return nil
	}
	return d.rt.usage.codexRates[account]
}

type codexReserveHit struct {
	label  string
	used   float64
	line   float64
	weekly bool
	resets string
}

// codexAtReserve reports a Codex window at or past its reserve line.
func (d *Daemon) codexAtReserve(ctx context.Context, account string, lim reserveLimits, reviewer bool, allowLive bool) *codexReserveHit {
	if lim.off() {
		return nil
	}
	var r *codexRateReading
	if allowLive {
		r = d.codexRateLimits(ctx, account, false)
	} else {
		r = d.codexRateLimitsCached(account)
	}
	if r == nil {
		return nil
	}
	var soft *codexReserveHit
	now := d.now()
	for _, w := range r.windows {
		if codexWindowStale(w.resets, now) {
			continue // the window reset: a cached past-reset reading must not hold new work (or name a past reset)
		}
		line, ro, held := lim.held(w.used, w.weekly, reviewer)
		if !held {
			continue
		}
		hit := &codexReserveHit{label: w.label, used: w.used, line: line, weekly: w.weekly}
		if !w.resets.IsZero() {
			hit.resets = w.resets.UTC().Format(time.RFC3339)
		}
		if !ro {
			return hit
		}
		if soft == nil {
			soft = hit
		}
	}
	return soft
}
