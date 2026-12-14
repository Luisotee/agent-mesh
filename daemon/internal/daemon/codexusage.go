package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"os/exec"
	"time"

	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/codex"
)

// Codex quota (from docs, unverified live – no `codex` on the writing host): the app-server's
// `account/rateLimits/read` returns `rateLimits.primary`/`secondary` windows, each with `usedPercent` and
// `resetsAt` (unix seconds), plus `rateLimitResetCredits` (surfaced as a notice only – credits are never
// auto-consumed). It needs ChatGPT auth; an API-key host gets an error here and simply stays unmeasured,
// covered by hand-set holds. Every failure is a nil reading, never a guessed number.

type codexRateWindow struct {
	UsedPercent float64 `json:"usedPercent"`
	ResetsAt    int64   `json:"resetsAt"`
}

type codexRateLimits struct {
	Primary   *codexRateWindow `json:"primary"`
	Secondary *codexRateWindow `json:"secondary"`
}

type codexRateReading struct {
	windows []struct {
		label  string
		weekly bool
		used   float64
		resets time.Time
	}
	credits int
	at      time.Time
}

// fetchCodexRateLimits talks JSON-RPC to a short-lived `codex app-server` over stdio.
func (d *Daemon) fetchCodexRateLimits(ctx context.Context) *codexRateReading {
	bin, ok := d.cliBinary(codex.Kind)
	if !ok {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "app-server", "--listen", "stdio://")
	cmd.Env = envSlice(d.cliBaseEnv())
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil
	}
	cmd.Stderr = nil
	if err := cmd.Start(); err != nil {
		return nil
	}
	defer func() {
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
	if !send(map[string]any{"method": "initialize", "id": 1, "params": map[string]any{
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
			_ = send(map[string]any{"method": "initialized", "params": map[string]any{}})
			if !send(map[string]any{"method": "account/rateLimits/read", "id": 2, "params": map[string]any{}}) {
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
			if w := res.RateLimits.Primary; w != nil {
				reading.windows = append(reading.windows, struct {
					label  string
					weekly bool
					used   float64
					resets time.Time
				}{label: "primary window", used: w.UsedPercent, resets: time.Unix(w.ResetsAt, 0)})
			}
			if w := res.RateLimits.Secondary; w != nil {
				reading.windows = append(reading.windows, struct {
					label  string
					weekly bool
					used   float64
					resets time.Time
				}{label: "secondary (weekly) window", weekly: true, used: w.UsedPercent, resets: time.Unix(w.ResetsAt, 0)})
			}
			return reading
		}
	}
	return reading
}

// codexRateLimitsCached is the last reading for an account ("" is the default login), refetched when forced
// or older than ten minutes. Codex accounts are keyed like the other CLIs' added accounts.
func (d *Daemon) codexRateLimits(ctx context.Context, account string, force bool) *codexRateReading {
	d.rt.usage.mu.Lock()
	if d.rt.usage.codexRates == nil {
		d.rt.usage.codexRates = map[string]*codexRateReading{}
	}
	if r := d.rt.usage.codexRates[account]; r != nil && !force && d.now().Sub(r.at) < 10*time.Minute {
		d.rt.usage.mu.Unlock()
		return r
	}
	d.rt.usage.mu.Unlock()
	if account != "" {
		return nil // an added Codex account's app-server home is not wired here; its reading stays unmeasured, named in usage
	}
	r := d.fetchCodexRateLimits(ctx)
	if r != nil {
		d.rt.usage.mu.Lock()
		d.rt.usage.codexRates[account] = r
		d.rt.usage.mu.Unlock()
	}
	return r
}

type codexReserveHit struct {
	label  string
	used   float64
	line   float64
	weekly bool
	resets string
}

// codexAtReserve reports a Codex window at or past its reserve line.
func (d *Daemon) codexAtReserve(ctx context.Context, account string, lim reserveLimits, reviewer bool) *codexReserveHit {
	if lim.off() {
		return nil
	}
	r := d.codexRateLimits(ctx, account, false)
	if r == nil {
		return nil
	}
	var soft *codexReserveHit
	for _, w := range r.windows {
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
