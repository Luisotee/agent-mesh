package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/fsutil"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// OpenCode Go's meter: GET https://opencode.ai/inference/go/v1/usage with the Go key from ~/.local/share/opencode/
// auth.json. It holds five-hour ("rolling"), weekly and monthly windows shared by every Go model. A lockout there is
// account-wide for Go, so a hold is put on the provider group (opencode-go/*), never on one model; the pane and the
// log detection still work when the endpoint (undocumented) changes and the meter fails soft.

const (
	goUsageURL   = "https://opencode.ai/inference/go/v1/usage"
	goUsageTTL   = 5 * time.Minute
	goUsageStale = 60 * time.Minute
	// goCheapIn/goCheapOut are the cheap paid Go model's listed prices per 1M tokens (DeepSeek V4.1 Flash in 2026-12), the "cheaper" line:
	// a Go model allowed by neither list is still allowed when its input and output are at or below these.
	goCheapIn  = 0.15
	goCheapOut = 0.6
)

// goGroup is the provider group a hold covers: every OpenCode Go model at once.
const goGroup = opencodeGoPrefix + "*"

// goPrice is a listed model's prices per 1M tokens.
type goPrice struct {
	in, out, cacheRead, cacheWrite float64
	hasCache                       bool
}

// goWindow is one of Go's meter windows.
type goWindow struct {
	Key      string    `json:"key"`
	Status   string    `json:"status"`
	Percent  float64   `json:"percent"`
	ResetsAt time.Time `json:"resets_at"`
}

// goMeter is a reading of Go's meter.
type goMeter struct {
	Windows   []goWindow `json:"windows"`
	FetchedAt time.Time  `json:"fetched_at"`
	// Source is how this reading was got: "live", "cache" or "none: <why>" (never stored on disk).
	Source string `json:"-"`
}

// goModel reports whether kind/model is an OpenCode Go model: a model with the Go prefix in an OpenCode agent or,
// through Claude Code's gateway, in a Claude agent. Both draw the same shared allowance, so the same allow-list,
// reserve, meter and holds apply.
func goModel(kind, model string) bool {
	return (kind == opencode.Kind || kind == claude.Kind) && strings.HasPrefix(model, opencodeGoPrefix)
}

// bareGoModel strips the Go provider prefix: the id OpenCode Go and Claude Code's transcript use.
func bareGoModel(model string) string {
	if id, ok := strings.CutPrefix(model, opencodeGoPrefix); ok {
		return id
	}
	return model
}

// goUsageWindow reports whether a limit message names a Go usage window (five-hour, weekly or monthly), as opposed
// to a plain 429 retry, which holds only the model.
func goUsageWindow(msg string) bool {
	m := strings.ToLower(msg)
	return strings.Contains(m, "usage limit") || strings.Contains(m, "5 hour") || strings.Contains(m, "5-hour") ||
		strings.Contains(m, "weekly") || strings.Contains(m, "monthly")
}

func readGoMeter(path string) (goMeter, bool) {
	var m goMeter
	b, err := os.ReadFile(path)
	if err != nil || len(b) == 0 || json.Unmarshal(b, &m) != nil || len(m.Windows) == 0 {
		return goMeter{}, false
	}
	if m.FetchedAt.IsZero() {
		if st, serr := os.Stat(path); serr == nil {
			m.FetchedAt = st.ModTime()
		}
	}
	return m, true
}

// goKeyPath is the OpenCode auth file ($XDG_DATA_HOME or $HOME/.local/share, then /opencode/auth.json).
func (d *Daemon) goKeyPath() string {
	base := d.usageEnv("XDG_DATA_HOME")
	if base == "" {
		home := d.usageEnv("HOME")
		if home == "" {
			return ""
		}
		base = filepath.Join(home, ".local", "share")
	}
	return filepath.Join(base, "opencode", "auth.json")
}

// goKey reads the opencode-go key. It is never logged or kept: read at the moment of a fetch.
func (d *Daemon) goKey() (string, error) {
	p := d.goKeyPath()
	if p == "" {
		return "", os.ErrNotExist
	}
	b, err := os.ReadFile(p)
	if err == nil {
		var auth map[string]struct {
			Key string `json:"key"`
		}
		if err = json.Unmarshal(b, &auth); err == nil {
			if key := auth["opencode-go"].Key; key != "" {
				return key, nil
			}
			err = os.ErrNotExist
		}
	}
	// OpenCode 2 keeps its credentials in its database (the file is OpenCode 1's).
	if key, derr := opencode.GoKeyFromDB(filepath.Join(filepath.Dir(p), "opencode.db")); derr == nil {
		return key, nil
	}
	return "", err
}

// goKeyFor reads the key of the login a Go meter belongs to: the default account's own auth file, or an added
// account's stored key. It is never logged or kept: read at the moment of a fetch.
func (d *Daemon) goKeyFor(account string) (string, error) {
	if account != "" {
		return d.readAccountKey(opencode.Kind, account)
	}
	return d.goKey()
}

func (d *Daemon) goHTTPClient() *http.Client {
	return &http.Client{Timeout: 10 * time.Second}
}

// fetchGoUsage reads Go's meter. Errors name the URL and status only, never the key.
func (d *Daemon) fetchGoUsage(ctx context.Context, key string) (goMeter, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, goUsageURL, nil)
	if err != nil {
		return goMeter{}, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	res, err := d.goHTTPClient().Do(req)
	if err != nil {
		return goMeter{}, fmt.Errorf("GET %s: %w", goUsageURL, err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return goMeter{}, fmt.Errorf("GET %s: HTTP %d", goUsageURL, res.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return goMeter{}, fmt.Errorf("GET %s: %w", goUsageURL, err)
	}
	return parseGoMeter(body)
}

// parseGoMeter parses Go's usage shape: {"usage":{"rolling":{...},"weekly":{...},"monthly":{...}}}.
func parseGoMeter(body []byte) (goMeter, error) {
	var raw struct {
		Usage map[string]struct {
			Status   string  `json:"status"`
			Percent  float64 `json:"percent"`
			ResetsAt string  `json:"resetsAt"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return goMeter{}, err
	}
	var m goMeter
	for _, key := range []string{"rolling", "weekly", "monthly"} {
		w, ok := raw.Usage[key]
		if !ok {
			continue
		}
		gw := goWindow{Key: key, Status: w.Status, Percent: w.Percent}
		if t, err := time.Parse(time.RFC3339Nano, w.ResetsAt); err == nil {
			gw.ResetsAt = t
		}
		m.Windows = append(m.Windows, gw)
	}
	if len(m.Windows) == 0 {
		return goMeter{}, fmt.Errorf("no usage windows in the response")
	}
	return m, nil
}

// goUsage returns Go's newest meter for an account ("" is the daemon's own key): a fresh cache, a live read when
// network is set, else the cached one. It returns false when no key is configured, so nothing is fetched and nothing
// is logged.
func (d *Daemon) goUsage(ctx context.Context, account string, network, force bool) (goMeter, bool) {
	now := d.now()
	usageFile, failedFile := d.paths.GoUsageFor(account), d.paths.GoUsageFailedFor(account)
	disk, diskOK := readGoMeter(usageFile)
	if !force && diskOK && now.Sub(disk.FetchedAt) <= goUsageTTL {
		if network && goMeterLocked(disk, now) {
			d.applyGoMeterHolds(ctx, account, disk) // heal a cache written without its hold (a crash between the two)
		}
		disk.Source = "cache"
		return disk, true
	}
	key, kerr := d.goKeyFor(account)
	if kerr == nil && network && (force || !failedWithin(failedFile, usageFailureTTL, now)) {
		var m goMeter
		var err error
		if account == "" && d.rt.cfg.Usage != nil && d.rt.cfg.Usage.FetchGoUsage != nil {
			m, err = d.rt.cfg.Usage.FetchGoUsage(ctx)
		} else {
			m, err = d.fetchGoUsage(ctx, key)
		}
		if err != nil {
			noteUsageFailure(failedFile)
		} else if len(m.Windows) > 0 {
			m.FetchedAt = now
			m.Source = "live"
			if b, merr := json.Marshal(m); merr == nil {
				_ = os.MkdirAll(filepath.Dir(usageFile), 0o700)
				_ = fsutil.WriteAtomic(usageFile, b, 0o600)
				_ = os.Remove(failedFile)
			}
			d.applyGoMeterHolds(ctx, account, m)
			d.recordGoUsage(ctx, account, m)
			return m, true
		}
	}
	if diskOK {
		disk.Source = "cache"
		return disk, true
	}
	return goMeter{Source: "none: no reading or no key"}, false
}

// goWeeklyPool is the usage pool of Go's weekly window, whose readings give a run's Go tokens their share.
const goWeeklyPool = "opencode-go:weekly"

// recordGoUsage keeps a live reading of Go's weekly and five-hour windows (usage_samples), as the Claude and agy
// readings are, so the size of a window can be worked out and a run's Go tokens shown as a share of it.
func (d *Daemon) recordGoUsage(ctx context.Context, account string, m goMeter) {
	for _, w := range m.Windows {
		pool := goWeeklyPoolOf(account)
		switch {
		case w.ResetsAt.IsZero():
			continue
		case w.Key == "rolling": // the five-hour window
			pool = goRollingPoolOf(account)
		case w.Key != "weekly":
			continue
		}
		s := store.UsageSample{Pool: pool, At: m.FetchedAt, Used: w.Percent, Resets: w.ResetsAt}
		if err := d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
			return tx.PutUsageSample(s, usageSampleEvery, usageSampleKeep)
		}); err != nil && ctx.Err() == nil {
			d.log.Warn("recording the OpenCode Go reading", "err", err)
		}
	}
}

// applyGoMeterHolds holds every Go model of an account when the meter reads locked, until that window resets.
func (d *Daemon) applyGoMeterHolds(ctx context.Context, account string, m goMeter) {
	var until time.Time
	for _, w := range m.Windows {
		locked := w.Status != "" && w.Status != "ok"
		if w.Key == "rolling" && (locked || w.Percent >= 100) {
			until = later(until, w.ResetsAt)
		}
		if (w.Key == "weekly" || w.Key == "monthly") && w.Percent >= 100 {
			until = later(until, w.ResetsAt)
		}
	}
	if until.IsZero() {
		// No window is locked: clear a group hold the endpoint has recovered from early.
		if goMeterLocked(m, d.now()) {
			until = d.now().Add(d.holdTime(d.store.Read(ctx)))
		} else {
			err := d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
				return tx.DeleteModelLimit(opencode.Kind, account, goGroup)
			})
			if err != nil && ctx.Err() == nil {
				d.log.Warn("clearing the OpenCode Go lockout", "err", err)
			}
			return
		}
	}
	err := d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		return tx.PutModelLimit(opencode.Kind, account, goGroup, until)
	})
	if err != nil && ctx.Err() == nil {
		d.log.Warn("recording the OpenCode Go lockout", "err", err)
	}
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// goMeterLocked reports whether Go's rolling window is at its limit (the shared lockout), and, when the window
// names a reset, that it has not passed: a stale cache past its reset is not a lockout.
func goMeterLocked(m goMeter, now time.Time) bool {
	for _, w := range m.Windows {
		if w.Key != "rolling" {
			continue
		}
		if !w.ResetsAt.IsZero() && !now.Before(w.ResetsAt) {
			return false
		}
		return (w.Status != "" && w.Status != "ok") || w.Percent >= 100
	}
	return false
}

// goWindowOf returns the meter's window by key.
func goWindowOf(m goMeter, key string) (goWindow, bool) {
	for _, w := range m.Windows {
		if w.Key == key {
			return w, true
		}
	}
	return goWindow{}, false
}

// goMeterMessage is the RateLimited message for a locked meter.
func goMeterMessage(m goMeter) string {
	if w, ok := goWindowOf(m, "rolling"); ok {
		return fmt.Sprintf("OpenCode Go usage limit reached (meter: 5-hour window at %.0f%%)", w.Percent)
	}
	return "OpenCode Go usage limit reached (meter)"
}

// goWindowLabel is a meter window's short label.
func goWindowLabel(key string) string {
	switch key {
	case "rolling":
		return "5h"
	case "weekly":
		return "week"
	case "monthly":
		return "month"
	}
	return key
}

// goWindowLength is a meter window's length.
func goWindowLength(key string) time.Duration {
	switch key {
	case "rolling":
		return 5 * time.Hour
	case "weekly":
		return 7 * 24 * time.Hour
	case "monthly":
		return 30 * 24 * time.Hour
	}
	return 0
}

// goWindowElapsed is how far through a window time is, 0-100.
func goWindowElapsed(w goWindow, now time.Time) float64 {
	length := goWindowLength(w.Key)
	if length <= 0 || w.ResetsAt.IsZero() || !now.Before(w.ResetsAt) {
		return 0
	}
	left := w.ResetsAt.Sub(now)
	elapsed := 100 * (1 - left.Seconds()/length.Seconds())
	if elapsed < 0 {
		return 0
	}
	if elapsed > 100 {
		return 100
	}
	return elapsed
}

// goResetIn is the duration until Go's rolling window resets, for a RateLimited event.
func goResetIn(m goMeter, now time.Time) string {
	if w, ok := goWindowOf(m, "rolling"); ok && !w.ResetsAt.IsZero() {
		if d := w.ResetsAt.Sub(now); d > 0 {
			return d.Round(time.Second).String()
		}
	}
	return ""
}

// goReserveHit is a Go model at one of its plan's reserves.
type goReserveHit struct {
	key    string // rolling, weekly or monthly
	used   float64
	line   float64
	resets time.Time
}

// goModelAtReserveCached reads the cached meter (no network) and says whether a Go model is at its plan's reserve:
// the rolling window at the short line, or the weekly or monthly window at the weekly line.
func (d *Daemon) goModelAtReserveCached(account, model string, lim reserveLimits, reviewer bool) *goReserveHit {
	if !strings.HasPrefix(model, opencodeGoPrefix) || lim.off() || d.planFree(opencode.Kind, model) {
		return nil // a model free on its plan draws nothing from the Go allowance, so its reserve never stops it
	}
	m, ok := readGoMeter(d.paths.GoUsageFor(account))
	if !ok {
		return nil
	}
	now := d.now()
	for _, key := range []string{"rolling", "weekly", "monthly"} {
		w, has := goWindowOf(m, key)
		if !has || (w.Status != "" && w.Status != "ok") {
			continue
		}
		weekly := key != "rolling"
		line, _, held := lim.held(w.Percent, weekly, reviewer)
		if held && (w.ResetsAt.IsZero() || now.Before(w.ResetsAt)) {
			return &goReserveHit{key: key, used: w.Percent, line: line, resets: w.ResetsAt}
		}
	}
	return nil
}

// warmOpenCodePrices reads OpenCode's model listing when none has been read since the daemon started, so a cost report
// of a Claude worker on Go prices its calls from the listing even before any pick has asked for it.
func (d *Daemon) warmOpenCodePrices(ctx context.Context) {
	d.rt.openCode.mu.Lock()
	known := len(d.rt.openCode.prices) > 0
	d.rt.openCode.mu.Unlock()
	if !known {
		d.warmOpenCodeModels(ctx, opencode.Kind)
	}
}

// openCodePrice is a listed model's prices per 1M tokens.
func (d *Daemon) openCodePrice(model string) (goPrice, bool) {
	d.rt.openCode.mu.Lock()
	defer d.rt.openCode.mu.Unlock()
	p, ok := d.rt.openCode.prices[model]
	return p, ok
}

// goModelPriced reports whether the live listing prices a Go model at all (what "*" in `opencode.go_models` passes).
func (d *Daemon) goModelPriced(model string) bool {
	p, ok := d.openCodePrice(model)
	return ok && (p.in > 0 || p.out > 0)
}

// goModelPricedCheap reports whether a Go model's listed input and output prices are at or below the cheap paid model's. It is
// the "or cheaper" half of the user's rule; without a listing it is false (only a listed model runs then).
func (d *Daemon) goModelPricedCheap(model string) bool {
	d.rt.openCode.mu.Lock()
	prices := d.rt.openCode.prices
	d.rt.openCode.mu.Unlock()
	p, ok := prices[model]
	if !ok {
		return false
	}
	return p.in <= goCheapIn && p.out <= goCheapOut
}
