package daemon

// Quota usage monitoring, reserve enforcement, and periodic reserve alerts (bin/mesh's claude_usage,
// agy_usage, reserve_guard, reserve_alert, cmd_usage, cmd_reserve).

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/agy"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/codex"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/cursor"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/fsutil"
	"github.com/Luisotee/agent-mesh/daemon/internal/hook"
	"github.com/Luisotee/agent-mesh/daemon/internal/notice"
	"github.com/Luisotee/agent-mesh/daemon/internal/probe"
	"github.com/Luisotee/agent-mesh/daemon/internal/say"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

const (
	claudeUsageTTL       = 5 * time.Minute
	claudeUsageStale     = 15 * time.Minute
	agyUsageTTL          = 5 * time.Minute
	agyUsageMaxAge       = 3 * agyUsageTTL
	agyResolveTTL        = agyUsageTTL
	usageFailureTTL      = 2 * time.Minute
	claudeUsageURL       = "https://api.anthropic.com/api/oauth/usage"
	claudeUsageBeta      = "oauth-2025-04-20"
	reserveAlertEvery    = 15 * time.Minute
	reserveAlertCooldown = time.Hour
	// agyNoRowsNote is the default login's note when an agy probe answered with no quota row and no login is owed.
	agyNoRowsNote = "agy: `agy -p /usage` gave no quota rows"
)

// UsageOps overrides external usage, model listing, and GitHub CLI calls (for tests).
type UsageOps struct {
	// FetchClaudeUsage fetches Claude's live usage windows (for tests; nil calls Anthropic's OAuth endpoint).
	FetchClaudeUsage func(ctx context.Context) (*hook.ClaudeUsageSnapshot, error)
	// FetchGoUsage fetches OpenCode Go's meter (for tests; nil calls the Go usage endpoint with the key).
	FetchGoUsage func(ctx context.Context) (goMeter, error)
	// DisableClaudeNetwork skips Anthropic's OAuth usage endpoint even if credentials exist (for tests).
	DisableClaudeNetwork bool
	// ReadAgyUsage runs `agy -p /usage` (for tests; nil calls the configured agy binary).
	ReadAgyUsage func(ctx context.Context) (string, error)
	// ReadAgyModels runs `agy models` (for tests; nil calls the configured agy binary / adapter).
	ReadAgyModels func(ctx context.Context) (string, error)
	// RunGH runs `gh` in a directory (for tests; nil invokes `gh` on PATH).
	RunGH func(ctx context.Context, cwd string, args ...string) ([]byte, error)
}

type agyResolveKey struct {
	model  string
	effort string
}

type agyResolvedName struct {
	id         string
	display    string
	resolvedAt time.Time
}

type usageState struct {
	mu sync.Mutex
	// agyRows/agyFetched are the last probe's rows per account ("" is the default login).
	agyRows       map[string][]agy.UsageRow
	agyFetched    map[string]time.Time
	agyResolved   map[agyResolveKey]agyResolvedName
	alerted       map[string]map[string]time.Time // runID -> alertKey -> expiresAt
	codexRates    map[string]*codexRateReading    // account -> last app-server rate-limits reading
	codexFailed   map[string]time.Time            // account -> last failed app-server probe (backoff, as Claude's usage failures)
	grokRates     map[string]*grokRateReading     // account -> last `grok usage --json` reading (Grok Build's pool, weekly or monthly)
	grokFailed    map[string]time.Time            // account -> last failed grok usage probe (backoff, as Codex's)
	loginListings map[string]loginListing         // Codex and Grok Build: (kind, account) -> the models that login lists (login_models.go)
	agyListFailed map[string]time.Time            // account -> last failed `agy models` probe (a pick's warm-up backs off)
	refreshed     map[string]time.Time            // kind+account -> when the cost ranking last asked for a stale meter's refresh
}

type agyReserveHit struct {
	left      int
	resets    string
	fetchedAt time.Time
	model     string
	display   string
	label     string
	// reviewsOnly: the row is under its reserve but past the reviews-only line, so only a reviewer may start on it.
	reviewsOnly bool
	reviewsKey  string // the setting that holds the reviews-only line, when reviewsOnly
	weekly      bool
	// line is the percent used the row was held at (its reserve, or the reviews-only line).
	line float64
}

type claudeWindowMeta struct {
	key   string
	label string
}

var claudeWindowOrder = []claudeWindowMeta{
	{key: "five_hour", label: "five-hour window"},
	{key: "seven_day", label: "seven-day window"},
	{key: "seven_day_opus", label: "seven-day Opus"},
	{key: "seven_day_sonnet", label: "seven-day Sonnet"},
}

// percentSetting reads a Percent setting, or def when it is unreadable.
func (d *Daemon) percentSetting(r store.Reader, key string, def float64) float64 {
	v, err := d.Setting(r, key)
	if err != nil {
		return def
	}
	if f, ok := v.(float64); ok {
		return f
	}
	return def
}

// quotaStop returns the `quota_stop` percentage from settings (default 90): the short (five-hour) windows' reserve.
func (d *Daemon) quotaStop(r store.Reader) float64 { return d.percentSetting(r, "quota_stop", 90) }

// planOf is the quota plan a CLI's reserve is set under: OpenCode's Go allowance is its own plan, so `opencode` reads
// `quota_stop.opencode-go`; the others are named by their kind.
func planOf(kind string) string {
	if kind == opencode.Kind {
		return "opencode-go"
	}
	return kind
}

// planOfModel is planOf, with a Claude agent on a Go model counted under OpenCode Go's plan.
func planOfModel(kind, model string) string {
	if goModel(kind, model) {
		return "opencode-go"
	}
	return planOf(kind)
}

// percentSettingPlan is a plan's own reserve leaf, falling back to the bare `quota_stop`/`quota_stop_weekly` when the
// plan's row is unset (an older host's setting), else `def`.
func (d *Daemon) percentSettingPlan(r store.Reader, base, plan string, def float64) float64 {
	planKey := base + "." + plan
	leaf, ok := d.schema.Lookup(planKey)
	if !ok {
		return d.percentSetting(r, base, def) // no per-plan leaf (Copilot): the bare key
	}
	if _, err := r.Setting(planKey); err == nil {
		return d.percentSetting(r, planKey, def) // this plan's own setting, or one the host set
	}
	// A plan with a default of its own (agy and OpenCode Go ship 100: they may run out) is not moved by a bare
	// setting, which is how a host reaches the CLIs that share its default (Claude's 90). A bare `quota_stop` meant
	// for Claude must not reserve a plan that opted out.
	if bare, ok := d.schema.Lookup(base); ok {
		if pd, _ := leaf.Default.(float64); pd == 0 || pd == bareDefault(bare) {
			if _, err := r.Setting(base); err == nil {
				return d.percentSetting(r, base, def)
			}
		}
	}
	return d.percentSetting(r, planKey, def)
}

// bareDefault is a leaf's default as a percent.
func bareDefault(l settings.Leaf) float64 {
	v, _ := l.Default.(float64)
	return v
}

// reserveLimits are the lines of one CLI's quota: the percent used at which a short window and a weekly window take
// no new work (`quota_stop.<plan>`, `quota_stop_weekly.<plan>`, falling back to the bare keys), and the one at which
// the CLI takes only PR reviews (`quota_reviews_only.<kind>`; 100 is off). Shipped: Claude and Codex 90/90; Grok
// Build 90 on its one pool — weekly on the paid plans, monthly on Free, so no five-hour window and no
// `quota_stop.cursor` leaf (its short line falls back to the bare `quota_stop`), and its monthly pool reads
// `quota_stop_monthly.cursor`, falling back to its weekly line until a host sets a monthly one; agy and OpenCode
// Go 100 (they may run out).
func (d *Daemon) reserveLimits(r store.Reader, kind string) reserveLimits {
	plan := planOf(kind)
	l := reserveLimits{
		short:   d.percentSettingPlan(r, "quota_stop", plan, 90),
		weekly:  d.percentSettingPlan(r, "quota_stop_weekly", plan, 90),
		monthly: 100,
		reviews: 100,
	}
	if kind == cursor.Kind {
		l.monthly = d.grokMonthlyLine(r, l.weekly)
	}
	if kind == "claude" || kind == "agy" {
		l.reviews = d.percentSetting(r, "quota_reviews_only."+kind, 100)
		l.reviewsKey = "quota_reviews_only." + kind
		if entries, err := d.settingStrings(r, "quota_reviews_only.models"); err == nil {
			for _, e := range entries {
				if k, m, at, err := settings.ParseReviewsOnlyModel(e); err == nil && k == kind {
					l.models = append(l.models, modelLine{match: m, at: at})
				}
			}
		}
	}
	return l
}

// grokMonthlyLine is Grok Build's monthly-pool reserve: `quota_stop_monthly.cursor` (the bare
// `quota_stop_monthly` moves it, as they share a default) once a host sets either, and its weekly line until
// then, so a host that reserved the pool under `quota_stop_weekly` keeps its line when the pool resolves monthly.
func (d *Daemon) grokMonthlyLine(r store.Reader, weekly float64) float64 {
	set := func(key string) bool {
		_, err := r.Setting(key)
		return err == nil
	}
	if !set("quota_stop_monthly.cursor") && !set("quota_stop_monthly") {
		return weekly
	}
	return d.percentSettingPlan(r, "quota_stop_monthly", "cursor", 90)
}

type reserveLimits struct {
	short, weekly, monthly, reviews float64
	// reviewsKey names the setting `reviews` came from, for a message.
	reviewsKey string
	// models are the reviews-only lines of single models (`quota_reviews_only.models`), which forModel applies.
	models []modelLine
}

// modelLine is one model's reviews-only line: `match` (lower case) is a part of the model's id or display name.
type modelLine struct {
	match string
	at    float64
}

// forModel is the limits for one model: its own reviews-only line in place of the CLI's, when `quota_reviews_only.models`
// names it (a part of any of `names`, the longest part wins).
func (l reserveLimits) forModel(names ...string) reserveLimits {
	best := -1
	for i, m := range l.models {
		for _, n := range names {
			if strings.Contains(strings.ToLower(n), m.match) && (best < 0 || len(m.match) > len(l.models[best].match)) {
				best = i
			}
		}
	}
	if best >= 0 {
		l.reviews, l.reviewsKey = l.models[best].at, "quota_reviews_only.models"
	}
	l.models = nil
	return l
}

// off reports there is nothing to enforce: no reserve on any window and no reviews-only line (a model's included).
func (l reserveLimits) off() bool {
	for _, m := range l.models {
		if m.at < 100 {
			return false
		}
	}
	return l.short >= 100 && l.weekly >= 100 && l.monthly >= 100 && l.reviews >= 100
}

// stopLine is the percent used at which a window takes no new work of any sort: its reserve.
func (l reserveLimits) stopLine(weekly bool) float64 {
	if weekly {
		return l.weekly
	}
	return l.short
}

// stopLineLabel is stopLine by a window's label (usageWindowWeek, usageWindowMonth; anything else is the short one).
func (l reserveLimits) stopLineLabel(label string) float64 {
	switch label {
	case usageWindowWeek:
		return l.weekly
	case usageWindowMonth:
		return l.monthly
	}
	return l.short
}

// held says how a window at `used` percent is held for this sort of work: at its reserve (nothing starts), past the
// reviews-only line but under the reserve (a reviewer still starts; `reviewer` false), or not at all. `line` is the
// percent it was held at.
func (l reserveLimits) held(used float64, weekly, reviewer bool) (line float64, reviewsOnly, ok bool) {
	label := usageWindowShort
	if weekly {
		label = usageWindowWeek
	}
	return l.heldLabel(used, label, reviewer)
}

// heldLabel is held by a window's label (usageWindowWeek, usageWindowMonth; anything else is the short one).
func (l reserveLimits) heldLabel(used float64, label string, reviewer bool) (line float64, reviewsOnly, ok bool) {
	if stop := l.stopLineLabel(label); stop < 100 && used >= stop {
		return stop, false, true
	}
	if !reviewer && l.reviews < 100 && used >= l.reviews {
		return l.reviews, true, true
	}
	return 0, false, false
}

func (d *Daemon) usageEnv(key string) string {
	if d != nil && d.rt != nil {
		if v, ok := d.rt.cfg.Env[key]; ok {
			return v
		}
	}
	return os.Getenv(key)
}

func (d *Daemon) cliBaseEnv() map[string]string {
	env := map[string]string{}
	for _, k := range inheritedEnv {
		if v, ok := os.LookupEnv(k); ok {
			env[k] = v
		}
	}
	if d != nil && d.rt != nil {
		for k, v := range d.rt.cfg.Env {
			env[k] = v
		}
	}
	return env
}

func (d *Daemon) claudeUsagePaths(account string) (claudeDir, claudeJSON, creds string) {
	if account != "" {
		dir := d.accountHome(claude.Kind, account)
		return dir, filepath.Join(dir, ".claude.json"), filepath.Join(dir, ".credentials.json")
	}
	dir := d.usageEnv("CLAUDE_CONFIG_DIR")
	if dir != "" {
		return dir, filepath.Join(dir, ".claude.json"), filepath.Join(dir, ".credentials.json")
	}
	if testing.Testing() && (d == nil || d.rt == nil || (d.rt.cfg.Env["HOME"] == "" && d.rt.cfg.Env["CLAUDE_CONFIG_DIR"] == "")) {
		return "", "", ""
	}
	home := d.usageEnv("HOME")
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	if home == "" {
		return "", "", ""
	}
	dir = filepath.Join(home, ".claude")
	return dir, filepath.Join(home, ".claude.json"), filepath.Join(dir, ".credentials.json")
}

func readClaudeUsageFile(path string) *hook.ClaudeUsageSnapshot {
	b, err := os.ReadFile(path)
	if err != nil || len(b) == 0 {
		return nil
	}
	var snap hook.ClaudeUsageSnapshot
	if json.Unmarshal(b, &snap) != nil || len(snap.Windows) == 0 {
		return nil
	}
	if snap.Fetched <= 0 {
		if st, serr := os.Stat(path); serr == nil {
			snap.Fetched = float64(st.ModTime().UnixNano()) / 1e9
		}
	}
	return &snap
}

func snapshotTime(snap *hook.ClaudeUsageSnapshot) time.Time {
	if snap == nil || snap.Fetched <= 0 {
		return time.Time{}
	}
	sec := int64(snap.Fetched)
	nsec := int64((snap.Fetched - float64(sec)) * 1e9)
	return time.Unix(sec, nsec)
}

func parseClaudeReset(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func claudeWindowStale(w hook.ClaudeUsageWindow, now time.Time) bool {
	if t, ok := parseClaudeReset(w.Resets); ok && !now.Before(t) {
		return true
	}
	return false
}

func failedWithin(path string, ttl time.Duration, now time.Time) bool {
	st, err := os.Stat(path)
	if err != nil {
		return false
	}
	return now.Sub(st.ModTime()) < ttl
}

func noteUsageFailure(path string) {
	_ = os.MkdirAll(filepath.Dir(path), 0o700)
	_ = fsutil.WriteAtomic(path, []byte(time.Now().UTC().Format(time.RFC3339)), 0o600)
}

func (d *Daemon) readClaudeCachedFallback(claudeJSON string) *hook.ClaudeUsageSnapshot {
	if claudeJSON == "" {
		return nil
	}
	b, err := os.ReadFile(claudeJSON)
	if err != nil {
		return nil
	}
	var root map[string]json.RawMessage
	if json.Unmarshal(b, &root) != nil {
		return nil
	}
	raw, ok := root["cachedUsageUtilization"]
	if !ok {
		return nil
	}
	var fields map[string]any
	if json.Unmarshal(raw, &fields) != nil || len(fields) == 0 {
		return nil
	}
	windowFields := fields
	if nested, ok := fields["utilization"].(map[string]any); ok && len(nested) > 0 {
		windowFields = nested
	}
	windows := map[string]hook.ClaudeUsageWindow{}
	for _, meta := range claudeWindowOrder {
		v, ok := windowFields[meta.key]
		if !ok || v == nil {
			continue
		}
		switch x := v.(type) {
		case float64:
			windows[meta.key] = hook.ClaudeUsageWindow{Used: x}
		case map[string]any:
			u, ok := x["utilization"].(float64)
			if !ok {
				u, ok = x["used_percentage"].(float64)
			}
			if !ok {
				continue
			}
			res, _ := x["resets_at"].(string)
			windows[meta.key] = hook.ClaudeUsageWindow{Used: u, Resets: res}
		}
	}
	if len(windows) == 0 {
		return nil
	}
	var fetched float64
	if ms, ok := fields["fetchedAtMs"].(float64); ok && ms > 0 {
		fetched = ms / 1000
	}
	return &hook.ClaudeUsageSnapshot{
		Windows: windows,
		Fetched: fetched,
		Source:  "cache",
	}
}

// On macOS Claude Code keeps its OAuth token in the Keychain (`Claude Code-credentials`), not in
// .credentials.json, so this file read finds nothing there and the cached/statusline readings below are
// what quota comes from. The Keychain is deliberately never read: `security find-generic-password` can
// open an approval prompt on the user's screen for a reader Claude Code did not allow, and no silent
// read could be shown on a hosted Mac without a signed-in Claude Code.
func fetchClaudeOAuthUsage(ctx context.Context, credsPath string, now time.Time) (*hook.ClaudeUsageSnapshot, error) {
	if credsPath == "" {
		return nil, nil
	}
	cb, err := os.ReadFile(credsPath)
	if err != nil {
		return nil, nil
	}
	var creds struct {
		OAuth struct {
			AccessToken string `json:"accessToken"`
		} `json:"claudeAiOauth"`
	}
	if json.Unmarshal(cb, &creds) != nil || strings.TrimSpace(creds.OAuth.AccessToken) == "" {
		return nil, nil
	}
	reqCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, claudeUsageURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(creds.OAuth.AccessToken))
	req.Header.Set("anthropic-beta", claudeUsageBeta)
	req.Header.Set("User-Agent", "agent-mesh")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("claude oauth usage: HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	var payload map[string]json.RawMessage
	if json.Unmarshal(body, &payload) != nil {
		return nil, fmt.Errorf("claude oauth usage: malformed JSON")
	}
	windows := map[string]hook.ClaudeUsageWindow{}
	for _, meta := range claudeWindowOrder {
		raw, ok := payload[meta.key]
		if !ok || len(bytes.TrimSpace(raw)) == 0 || string(bytes.TrimSpace(raw)) == "null" {
			continue
		}
		var w struct {
			Utilization *float64 `json:"utilization"`
			ResetsAt    string   `json:"resets_at"`
		}
		if json.Unmarshal(raw, &w) != nil || w.Utilization == nil {
			continue
		}
		windows[meta.key] = hook.ClaudeUsageWindow{
			Used:   *w.Utilization,
			Resets: w.ResetsAt,
		}
	}
	if len(windows) == 0 {
		return nil, nil
	}
	return &hook.ClaudeUsageSnapshot{
		Windows: windows,
		Fetched: float64(now.UnixNano()) / 1e9,
		Source:  "live",
	}, nil
}

// claudeUsage returns Claude's newest usage reading for an account ("" is the default login), preferring a fresh
// <state>/claude-usage.json (recorded by `mesh statusline` or a previous live fetch), then the OAuth usage endpoint
// when `network` is true, then a stale file or ~/.claude.json `cachedUsageUtilization`.
func (d *Daemon) claudeUsage(ctx context.Context, account string, network, force bool) *hook.ClaudeUsageSnapshot {
	snap := d.claudeUsageReading(ctx, account, network, force)
	if network && snap != nil {
		d.reconcileClaudeHolds(ctx, account, snap)
	}
	return snap
}

func (d *Daemon) claudeUsageReading(ctx context.Context, account string, network, force bool) *hook.ClaudeUsageSnapshot {
	now := d.now()
	usageFile := d.paths.ClaudeUsageFor(account)
	failedFile := d.paths.ClaudeUsageFailedFor(account)
	disk := readClaudeUsageFile(usageFile)
	if !force && disk != nil {
		if ft := snapshotTime(disk); !ft.IsZero() && now.Sub(ft) <= claudeUsageTTL {
			return disk
		}
	}
	_, claudeJSON, credsPath := d.claudeUsagePaths(account)
	if network && (force || !failedWithin(failedFile, usageFailureTTL, now)) {
		var live *hook.ClaudeUsageSnapshot
		var err error
		if account == "" && d.rt.cfg.Usage != nil && d.rt.cfg.Usage.FetchClaudeUsage != nil {
			live, err = d.rt.cfg.Usage.FetchClaudeUsage(ctx)
		} else if d.rt.cfg.Usage == nil || !d.rt.cfg.Usage.DisableClaudeNetwork {
			live, err = fetchClaudeOAuthUsage(ctx, credsPath, now)
		}
		if err != nil {
			noteUsageFailure(failedFile)
		} else if live != nil && len(live.Windows) > 0 {
			if live.Fetched == 0 {
				live.Fetched = float64(now.UnixNano()) / 1e9
			}
			if live.Source == "" {
				live.Source = "live"
			}
			if b, err := json.Marshal(live); err == nil {
				_ = os.MkdirAll(filepath.Dir(usageFile), 0o700)
				_ = fsutil.WriteAtomic(usageFile, b, 0o600)
				_ = os.Remove(failedFile)
			}
			return live
		}
	}
	var best *hook.ClaudeUsageSnapshot
	var bestTime time.Time
	for _, cand := range []*hook.ClaudeUsageSnapshot{disk, d.readClaudeCachedFallback(claudeJSON)} {
		if cand == nil {
			continue
		}
		ft := snapshotTime(cand)
		if ft.IsZero() || now.Sub(ft) > claudeUsageStale {
			continue
		}
		if best == nil || ft.After(bestTime) {
			best, bestTime = cand, ft
		}
	}
	return best
}

func (d *Daemon) agyBinary() (string, bool) {
	if bin := d.rt.cfg.Binaries["agy"]; bin != "" {
		_, err := os.Stat(bin)
		return bin, err == nil
	}
	bin, err := lookAgy()
	return bin, err == nil
}

// lookAgy finds agy on PATH. A test never looks (it would find the real agy); one that wants an agy on PATH
// replaces it.
var lookAgy = func() (string, error) {
	if testing.Testing() {
		return "", exec.ErrNotFound
	}
	return exec.LookPath("agy")
}

// forgetAccountUsage drops one account's readings: its files and the rows kept in memory, so an account re-added
// under the same id starts with no meter of its own (RemoveAccount).
func (d *Daemon) forgetAccountUsage(id string) {
	if id == "" {
		return
	}
	p := d.paths
	for _, f := range []string{
		p.ClaudeUsageFor(id), p.ClaudeUsageFailedFor(id),
		p.AgyUsageFor(id), p.AgyUsageFailedFor(id),
		p.GoUsageFor(id), p.GoUsageFailedFor(id),
		p.AgyLoginNeededFor(id),
	} {
		_ = os.Remove(f)
	}
	d.rt.usage.mu.Lock()
	delete(d.rt.usage.agyRows, id)
	delete(d.rt.usage.agyFetched, id)
	delete(d.rt.usage.codexRates, id)
	delete(d.rt.usage.codexFailed, id)
	delete(d.rt.usage.grokRates, id)
	delete(d.rt.usage.grokFailed, id)
	d.rt.usage.mu.Unlock()
}

// noteAgyRows keeps the newest rows a reading gave for one account in memory, so a pick or a guard between two
// readings uses them without touching the disk again.
func (d *Daemon) noteAgyRows(account string, rows []agy.UsageRow, at time.Time) {
	d.rt.usage.mu.Lock()
	if d.rt.usage.agyRows == nil {
		d.rt.usage.agyRows = map[string][]agy.UsageRow{}
	}
	if d.rt.usage.agyFetched == nil {
		d.rt.usage.agyFetched = map[string]time.Time{}
	}
	d.rt.usage.agyRows[account] = rows
	d.rt.usage.agyFetched[account] = at
	d.rt.usage.mu.Unlock()
}

func (d *Daemon) cachedAgyUsageRows(account string, now time.Time) ([]agy.UsageRow, time.Time) {
	usageFile := d.paths.AgyUsageFor(account)
	if b, err := os.ReadFile(usageFile); err == nil && len(bytes.TrimSpace(b)) > 0 {
		if st, serr := os.Stat(usageFile); serr == nil && now.Sub(st.ModTime()) <= agyUsageMaxAge {
			if rows := agy.ParseUsage(string(b)); len(rows) > 0 {
				d.noteAgyRows(account, rows, st.ModTime())
				return rows, st.ModTime()
			}
		}
	}
	d.rt.usage.mu.Lock()
	var rows []agy.UsageRow
	var fetchedAt time.Time
	if at := d.rt.usage.agyFetched[account]; !at.IsZero() && now.Sub(at) <= agyUsageMaxAge {
		rows = append([]agy.UsageRow(nil), d.rt.usage.agyRows[account]...)
		fetchedAt = at
	}
	d.rt.usage.mu.Unlock()
	return rows, fetchedAt
}

// agyUsageRows returns parsed `agy -p /usage` rows for an account from its <state>/agy-usage.txt or (when allowExec is
// true and cached rows are absent/stale) by running `agy -p /usage`. Never spawns `agy` when allowExec is false, and
// ignores readings older than agyUsageMaxAge.
func (d *Daemon) agyUsageRows(ctx context.Context, account string, allowExec, force bool) ([]agy.UsageRow, time.Time) {
	rows, at := d.agyUsageReading(ctx, account, allowExec, force)
	if allowExec && len(rows) > 0 {
		d.reconcileAgyHolds(ctx, account, rows, at)
	}
	return rows, at
}

func (d *Daemon) agyUsageReading(ctx context.Context, account string, allowExec, force bool) ([]agy.UsageRow, time.Time) {
	now := d.now()
	usageFile := d.paths.AgyUsageFor(account)
	failedFile := d.paths.AgyUsageFailedFor(account)

	if !force {
		if b, err := os.ReadFile(usageFile); err == nil && len(bytes.TrimSpace(b)) > 0 {
			if st, serr := os.Stat(usageFile); serr == nil && now.Sub(st.ModTime()) <= agyUsageTTL {
				// A window whose reset passed since the reading (the weekly one, say) is full again: read afresh.
				if rows := agy.ParseUsage(string(b)); len(rows) > 0 && (!allowExec || !agyRowsExpired(rows, st.ModTime(), now)) {
					d.noteAgyRows(account, rows, st.ModTime())
					return rows, st.ModTime()
				}
			}
		}
	}

	// An agy that wanted a login is left alone for a while (until its token file changes): asking again would
	// only try to open the login again.
	_, loginHold := d.agyLoginState(account, now)
	if allowExec && !loginHold && (force || !failedWithin(failedFile, usageFailureTTL, now)) {
		var text string
		var err error
		if account == "" && d.rt.cfg.Usage != nil && d.rt.cfg.Usage.ReadAgyUsage != nil {
			text, err = d.rt.cfg.Usage.ReadAgyUsage(ctx)
		} else if d.agyProbeBlocked(account) {
			err = probe.ErrLoginNeeded // no token file: agy is not run (agylogin.go)
		} else if bin, ok := d.agyBinary(); ok {
			// A probe: it can't open a login (internal/probe), and says so if it tries. An added account's probe runs
			// in that account's shadow HOME (the account's own token file), never the daemon's.
			env := d.cliBaseEnv()
			for k, v := range d.accountEnvFor(agy.Kind, account) {
				env[k] = v
			}
			out, cerr := probe.Run(ctx, probe.Spec{Bin: bin, Args: []string{"-p", "/usage", "--dangerously-skip-permissions"},
				Env: envSlice(env), Dir: d.paths.Probe(), Timeout: 45 * time.Second})
			text, err = string(out), cerr
		}
		if errors.Is(err, probe.ErrLoginNeeded) {
			d.noteAgyLogin(account)
			d.agyLoginAlertPass(ctx, account) // the roots of runs that use agy are told now, not at the next pass
		}
		if err != nil {
			noteUsageFailure(failedFile)
		} else if rows := agy.ParseUsage(text); len(rows) > 0 {
			_ = os.MkdirAll(filepath.Dir(usageFile), 0o700)
			_ = fsutil.WriteAtomic(usageFile, []byte(text), 0o600)
			_ = os.Remove(failedFile)
			d.clearAgyLogin(account)
			d.noteAgyRows(account, rows, now)
			return rows, now
		}
	}

	return d.cachedAgyUsageRows(account, now)
}

func envSlice(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k, v := range m {
		out = append(out, k+"="+v)
	}
	sort.Strings(out)
	return out
}

func (d *Daemon) resolveAgyModelDisplay(ctx context.Context, model, effort string, allowExec bool) (string, string) {
	if model == "" {
		return "", ""
	}
	now := d.now()
	key := agyResolveKey{model: model, effort: effort}
	d.rt.usage.mu.Lock()
	cached, ok := d.rt.usage.agyResolved[key]
	d.rt.usage.mu.Unlock()
	if ok && now.Sub(cached.resolvedAt) <= agyResolveTTL {
		return cached.id, cached.display
	}
	if !allowExec {
		if ok {
			return cached.id, cached.display
		}
		// Another effort's resolution of the same model still names its quota rows (a display differs only
		// by the effort suffix, and rows match on the family prefix): the per-model effort map can ask at
		// an effort nobody resolved at, and returning ("model", "") there would read it as unspent.
		d.rt.usage.mu.Lock()
		var best agyResolvedName
		found := false
		for k, v := range d.rt.usage.agyResolved {
			if k.model == model && (!found || v.resolvedAt.After(best.resolvedAt)) {
				best, found = v, true
			}
		}
		d.rt.usage.mu.Unlock()
		if found {
			return best.id, best.display
		}
		return model, ""
	}
	var resolvedID, display string
	if d.rt.cfg.Usage != nil && d.rt.cfg.Usage.ReadAgyModels != nil {
		if listing, err := d.rt.cfg.Usage.ReadAgyModels(ctx); err == nil && listing != "" {
			if id, perr := agy.PickModel(listing, model, effort); perr == nil {
				resolvedID = id
				display = agy.ListingNames(listing)[id]
			}
		}
	} else if a, err := d.rt.adapters.Get("agy"); err == nil {
		if ag, ok := a.(*agy.Adapter); ok {
			if bin, have := d.agyBinary(); have || d.rt.cfg.Binaries["agy"] != "" {
				if id, disp, rerr := ag.ResolveForUsage(ctx, bin, model, effort, d.cliBaseEnv()); rerr == nil && id != "" {
					resolvedID, display = id, disp
				}
			}
		}
	}
	if resolvedID == "" {
		// Never cache a failed lookup, so a transient error doesn't leave the model unchecked.
		return model, ""
	}
	d.rt.usage.mu.Lock()
	if d.rt.usage.agyResolved == nil {
		d.rt.usage.agyResolved = map[agyResolveKey]agyResolvedName{}
	}
	d.rt.usage.agyResolved[key] = agyResolvedName{id: resolvedID, display: display, resolvedAt: now}
	d.rt.usage.mu.Unlock()
	return resolvedID, display
}

// warmUsage pre-fetches vendor usage and resolves model display names outside store.Write so pick()/reserveCheck()
// never shell out or hit the network under SQLite's writer lock. Skipped when no reserve is set.
func (d *Daemon) warmUsage(ctx context.Context, r store.Reader, kind, account string, extra ...agyResolveKey) {
	d.warmLoginListings(ctx, r, kind)
	// Go's meter backs the group hold and the stall check, not only the reserve, so it is warmed whatever the plan's
	// reserve is (its shipped 100 means "may run out" but a lockout still holds every Go model).
	if kind == opencode.Kind && d.installed(opencode.Kind) {
		d.goUsage(ctx, goHoldAccount(kind, account), true, false)
	}
	if d.reserveLimits(r, kind).off() {
		// No reserve to check, but a hold recorded at a limit (a 429 at a window the plan has since reset early) is
		// only lifted by a fresh reading: take one while one is held.
		if d.hasActiveHolds(r, kind) {
			switch kind {
			case "claude":
				d.claudeUsage(ctx, account, true, false)
			case "agy":
				d.agyUsageRows(ctx, account, true, false)
			case codex.Kind:
				d.codexRateLimits(ctx, account, true) // forced: a fresh reading is what lifts the hold (reconcileCodexHolds)
			case cursor.Kind:
				d.grokRateLimits(ctx, account, true) // forced: a fresh reading is what lifts the reserve hold
			}
		}
		return
	}
	switch kind {
	case codex.Kind:
		d.codexRateLimits(ctx, account, false)
	case cursor.Kind:
		d.grokRateLimits(ctx, account, false)
	case "claude":
		d.recordUsage(ctx, account, d.claudeUsage(ctx, account, true, false), nil, time.Time{})
	case "agy":
		rows, agyAt := d.agyUsageRows(ctx, account, true, false)
		d.recordUsage(ctx, account, nil, rows, agyAt)
		if len(rows) > 0 || (d.rt.cfg.Usage != nil && d.rt.cfg.Usage.ReadAgyModels != nil) {
			for _, tier := range d.agyTierNames() {
				chain, effort, err := d.tierChain(r, "agy", tier)
				if err != nil {
					continue
				}
				// The efforts a model of the tier really runs at: its plan, its execution and its review (a reviewer
				// asks the cache at that effort, and a miss there reads as "not at the reserve").
				efforts := []string{effort}
				if e, err := d.execEffort(r, "agy", tier); err == nil && e != "" {
					efforts = append(efforts, e)
				}
				if e, err := d.reviewEffort(r, "agy", tier, false); err == nil && e != "" {
					efforts = append(efforts, e)
				}
				if e, err := d.reviewEffort(r, "agy", tier, true); err == nil && e != "" {
					efforts = append(efforts, e)
				}
				for _, m := range chain {
					seen := map[string]bool{}
					for _, e := range efforts {
						if !seen[e] {
							seen[e] = true
							d.resolveAgyModelDisplay(ctx, m, e, true)
						}
					}
				}
			}
			for _, k := range extra {
				if k.model != "" {
					d.resolveAgyModelDisplay(ctx, k.model, k.effort, true)
				}
			}
		}
	}
}

// agyRowHit is the row of a model's that is held for this sort of work: a row at its reserve outranks one only
// at the reviews-only line, and then the one with the least left.
func agyRowHit(rows []agy.UsageRow, lim reserveLimits, reviewer bool) (row agy.UsageRow, line float64, reviewsOnly, ok bool) {
	for _, r := range rows {
		ln, ro, held := lim.held(100-float64(r.Left), r.Weekly(), reviewer)
		if !held {
			continue
		}
		if !ok || (reviewsOnly && !ro) || (ro == reviewsOnly && r.Left < row.Left) {
			row, line, reviewsOnly, ok = r, ln, ro, true
		}
	}
	return row, line, reviewsOnly, ok
}

func (d *Daemon) agyModelAtReserveCached(account, model, effort string, lim reserveLimits, reviewer bool) *agyReserveHit {
	if lim.off() || model == "" || d.planFree("agy", model) {
		return nil // a model free on its plan is outside agy's shared allowance, so its reserve never stops it
	}
	rows, fetchedAt := d.cachedAgyUsageRows(account, d.now())
	if len(rows) == 0 {
		return nil
	}
	id, disp := d.resolveAgyModelDisplay(context.Background(), model, effort, false)
	return agyHitOf(rows, fetchedAt, d.now(), id, disp, lim, reviewer)
}

func (d *Daemon) agyModelAtReserve(ctx context.Context, account, model, effort string, lim reserveLimits, reviewer, allowExec bool) *agyReserveHit {
	if lim.off() || model == "" || d.planFree("agy", model) {
		return nil // a model free on its plan is outside agy's shared allowance, so its reserve never stops it
	}
	rows, fetchedAt := d.agyUsageRows(ctx, account, allowExec, false)
	if len(rows) == 0 {
		return nil
	}
	id, disp := d.resolveAgyModelDisplay(ctx, model, effort, allowExec)
	return agyHitOf(rows, fetchedAt, d.now(), id, disp, lim, reviewer)
}

func agyHitOf(rows []agy.UsageRow, fetchedAt, now time.Time, id, disp string, lim reserveLimits, reviewer bool) *agyReserveHit {
	lim = lim.forModel(id, disp)
	q, line, ro, ok := agyRowHit(liveAgyRows(agy.ModelRows(id, disp, rows), fetchedAt, now), lim, reviewer)
	if !ok {
		return nil
	}
	return &agyReserveHit{
		left:        q.Left,
		resets:      q.Resets,
		fetchedAt:   fetchedAt,
		model:       id,
		display:     disp,
		label:       q.Label,
		reviewsOnly: ro,
		reviewsKey:  lim.reviewsKey,
		weekly:      q.Weekly(),
		line:        line,
	}
}

func claudeWindowApplies(key, model string) bool {
	if strings.HasPrefix(model, opencodeGoPrefix) {
		return false // a Go model counts against the Go plan, never Claude's pools
	}
	ml := strings.ToLower(model)
	switch key {
	case "five_hour", "seven_day":
		return true
	case "seven_day_opus":
		return strings.Contains(ml, "opus")
	case "seven_day_sonnet":
		return strings.Contains(ml, "sonnet")
	default:
		return false
	}
}

// claudeHit is a Claude window at its line for a sort of work.
type claudeHit struct {
	key, label  string
	used, line  float64
	resets      string
	reviewsOnly bool
	reviewsKey  string // the setting that holds the reviews-only line, when reviewsOnly
}

// claudeAtReserve is the window of a Claude model's at its line for this sort of work: one at its reserve outranks
// one only at the reviews-only line.
func (d *Daemon) claudeAtReserve(ctx context.Context, account, model string, lim reserveLimits, reviewer, network bool) (claudeHit, bool) {
	if lim.off() || d.planFree("claude", model) {
		return claudeHit{}, false // a model free on its plan is outside Claude's shared allowance, so its reserve never stops it
	}
	lim = lim.forModel(model)
	snap := d.claudeUsage(ctx, account, network, false)
	if snap == nil {
		return claudeHit{}, false
	}
	now := d.now()
	var soft claudeHit
	haveSoft := false
	for _, meta := range claudeWindowOrder {
		if !claudeWindowApplies(meta.key, model) {
			continue
		}
		w, ok := snap.Windows[meta.key]
		if !ok || claudeWindowStale(w, now) {
			continue
		}
		line, ro, held := lim.held(w.Used, meta.key != "five_hour", reviewer)
		if !held {
			continue
		}
		h := claudeHit{key: meta.key, label: meta.label, used: w.Used, line: line, resets: w.Resets, reviewsOnly: ro, reviewsKey: lim.reviewsKey}
		if !ro {
			return h, true
		}
		if !haveSoft {
			soft, haveSoft = h, true
		}
	}
	return soft, haveSoft
}

// ReserveGuard enforces the quota reserves: it returns ResourceExhausted if `kind`/`model` is at or past the
// reserve of its window (`quota_stop` short, `quota_stop_weekly` weekly), or, for work that is not a PR review
// (`reviewer` false), past `quota_reviews_only.<kind>`, and the run has not been placed `over_reserve` via
// `SetReserve` (`mesh reserve off`).
func (d *Daemon) ReserveGuard(ctx context.Context, r store.Reader, runID, kind, account, model, effort, what string, reviewer bool) error {
	if goModel(kind, model) {
		// A Go model draws the Go meter alone: warming the agent kind's plan would read the Claude pools for a
		// worker that never spends them.
		d.goUsage(ctx, goHoldAccount(kind, account), true, false)
	} else {
		d.warmUsage(ctx, r, kind, account)
	}
	return d.reserveCheck(r, runID, kind, account, model, effort, what, reviewer)
}

// stopKey names the setting that holds a window's reserve.
func stopKey(weekly bool) string {
	if weekly {
		return "quota_stop_weekly"
	}
	return "quota_stop"
}

// stopKeyLabel is stopKey by a window's label.
func stopKeyLabel(label string) string {
	switch label {
	case usageWindowWeek:
		return "quota_stop_weekly"
	case usageWindowMonth:
		return "quota_stop_monthly"
	}
	return "quota_stop"
}

func (d *Daemon) reserveCheck(r store.Reader, runID, kind, account, model, effort, what string, reviewer bool) error {
	ctx := context.Background()
	allowLive := false
	if runID != "" {
		run, err := r.GetRun(runID)
		if err != nil {
			return err
		}
		if run.OverReserve {
			return nil
		}
	}
	lim := d.reserveLimits(r, kind)
	if goModel(kind, model) {
		lim = d.reserveLimits(r, opencode.Kind) // a Go model draws OpenCode Go's plan, not the agent kind's
	}
	if lim.off() {
		return nil
	}
	if goModel(kind, model) {
		if hit := d.goModelAtReserveCached(goHoldAccount(kind, account), model, lim, reviewer); hit != nil {
			return exhausted("%s: OpenCode Go's %s window is at %.0f%% (%s.%s %.0f%%, resets %s); wait for reset, use a free model, or the run's lead runs `mesh reserve off`",
				what, hit.key, hit.used, stopKey(hit.key != "rolling"), planOfModel(kind, model), hit.line, hit.resets.UTC().Format(time.RFC3339))
		}
		return nil
	}
	switch kind {
	case "claude":
		if h, hit := d.claudeAtReserve(ctx, account, model, lim, reviewer, allowLive); hit {
			resetPart := ""
			if h.resets != "" {
				resetPart = ", resets " + h.resets
			}
			if h.reviewsOnly {
				return exhausted("%s: claude %s is at %.0f%% (%s %.0f%%%s): claude takes only PR reviews now; use another CLI, wait for reset or the run's lead runs `mesh reserve off`",
					what, h.label, h.used, h.reviewsKey, h.line, resetPart)
			}
			return exhausted("%s: claude %s is at %.0f%% (%s %.0f%%%s); wait for reset or the run's lead runs `mesh reserve off`",
				what, h.label, h.used, stopKey(h.key != "five_hour"), h.line, resetPart)
		}
	case "agy":
		if hit := d.agyModelAtReserve(ctx, account, model, effort, lim, reviewer, allowLive); hit != nil {
			name := hit.model
			if hit.display != "" {
				name = hit.display
			}
			resetPart := ""
			if hit.resets != "" {
				resetPart = ", resets " + hit.resets
			}
			if hit.reviewsOnly {
				return exhausted("%s: agy %s has %d%% left (%s, %s %.0f%%%s): agy takes only PR reviews now; use another CLI, wait for reset or the run's lead runs `mesh reserve off`",
					what, name, hit.left, hit.label, hit.reviewsKey, hit.line, resetPart)
			}
			return exhausted("%s: agy %s has %d%% left (%s, %s %.0f%%%s); wait for reset or the run's lead runs `mesh reserve off`",
				what, name, hit.left, hit.label, stopKey(hit.weekly), hit.line, resetPart)
		}
	case codex.Kind:
		if hit := d.codexAtReserve(ctx, account, lim, reviewer, allowLive); hit != nil {
			resetPart := ""
			if hit.resets != "" {
				resetPart = ", resets " + hit.resets
			}
			return exhausted("%s: codex %s is at %.0f%% (%s %.0f%%%s); wait for reset or the run's lead runs `mesh reserve off`",
				what, hit.label, hit.used, stopKey(hit.weekly), hit.line, resetPart)
		}
	case cursor.Kind:
		if hit := d.grokAtReserve(ctx, account, lim, reviewer, allowLive); hit != nil {
			resetPart := ""
			if hit.resets != "" {
				resetPart = ", resets " + hit.resets
			}
			return exhausted("%s: grok build %s %s pool is at %.0f%% (%s %.0f%%%s); wait for reset or the run's lead runs `mesh reserve off`",
				what, hit.plan, windowWord(hit.window), hit.used, hit.key, hit.line, resetPart)
		}
	}
	return nil
}

func (d *Daemon) agyTierNames() []string {
	prefix := "tiers.agy."
	order := []string{"light", "mid", "strong"}
	seen := map[string]bool{}
	var out []string
	for _, t := range order {
		if _, ok := d.schema.Lookup(prefix + t + ".model"); ok {
			out = append(out, t)
			seen[t] = true
		}
	}
	for _, k := range d.schema.Keys(prefix) {
		if t, ok := strings.CutSuffix(strings.TrimPrefix(k, prefix), ".model"); ok && !seen[t] {
			out = append(out, t)
			seen[t] = true
		}
	}
	return out
}

// claudeUsageProto is one account's Claude windows as `mesh usage` and a device show them.
func (d *Daemon) claudeUsageProto(r store.Reader, account string, snap *hook.ClaudeUsageSnapshot, limits reserveLimits) *v1.ClaudeUsage {
	cu := &v1.ClaudeUsage{Source: snap.Source}
	if ft := snapshotTime(snap); !ft.IsZero() {
		cu.FetchedAt = timestamppb.New(ft)
	}
	now := d.now()
	for _, meta := range claudeWindowOrder {
		w, ok := snap.Windows[meta.key]
		if !ok {
			continue
		}
		line := limits.stopLine(meta.key != "five_hour")
		cw := &v1.ClaudeUsageWindow{
			Key:     meta.key,
			Label:   meta.label,
			Used:    w.Used,
			Reserve: int32(math.Round(line)),
		}
		if rt, ok := parseClaudeReset(w.Resets); ok {
			cw.ResetsAt = timestamppb.New(rt)
			if !claudeWindowStale(w, now) {
				cw.Elapsed, cw.Pace = paceOf(w.Used, rt, windowOf(meta.key != "five_hour"), now)
			}
		}
		// A window whose reset has passed is full again: its old reading says nothing. Only a default-login pool is
		// sized (`estimateSizesWith`), so an added account's worth would be a permanent "not measured yet".
		if !claudeWindowStale(w, now) && account == "" {
			cw.Worth = d.worth(r, claudePool(account, meta.key), 100-w.Used)
		}
		cu.Windows = append(cu.Windows, cw)
		if stale := claudeWindowStale(w, now); !stale {
			if w.Used >= line && line < 100 {
				cu.AtReserve = append(cu.AtReserve, meta.label)
			} else if wl := limits.forModel(meta.key); wl.reviews < 100 && w.Used >= wl.reviews { // a pool window (`seven_day_opus`) takes its model's line; the shared ones the CLI-wide line
				cu.ReviewsOnly = append(cu.ReviewsOnly, meta.label)
			}
		}
	}
	return cu
}

// agyRowsProto is one account's agy rows as `mesh usage` and a device show them.
func (d *Daemon) agyRowsProto(r store.Reader, account string, rows []agy.UsageRow, at time.Time, limits reserveLimits) []*v1.AgyUsageRow {
	var out []*v1.AgyUsageRow
	for _, row := range rows {
		line := limits.stopLine(row.Weekly())
		stale := !at.IsZero() && agyRowStale(row, at, d.now()) // its window reset since the reading: full again
		atReserve := !stale && line < 100 && row.Left <= int(math.Round(100-line))
		rowLimits := limits // `mesh usage` shows the CLI-wide line; a model's own is in the guard, the alerts and `mesh reserve`
		ar := &v1.AgyUsageRow{
			Group:       row.Group,
			Label:       row.Label,
			Left:        int32Clamped(row.Left),
			Resets:      row.Resets,
			AtReserve:   atReserve,
			Reserve:     int32(math.Round(line)),
			ReviewsOnly: !stale && !atReserve && rowLimits.reviews < 100 && row.Left <= int(math.Round(100-rowLimits.reviews)),
		}
		if !stale && account == "" { // a window that reset since the reading is worth nothing more than it read
			ar.Worth = d.worth(r, agyPool(account, row), float64(row.Left))
		}
		if !at.IsZero() {
			if rt, ok := parseAgyReset(row.Resets, at); ok {
				ar.Elapsed, ar.Pace = paceOf(float64(100-row.Left), rt, windowOf(row.Weekly()), d.nowTime())
			}
		}
		out = append(out, ar)
	}
	return out
}

// goWindowsProto is a Go meter's windows as `mesh usage` shows them.
func (d *Daemon) goWindowsProto(m goMeter, lim reserveLimits) []*v1.GoUsageWindow {
	var out []*v1.GoUsageWindow
	now := d.now()
	for _, w := range m.Windows {
		gw := &v1.GoUsageWindow{Key: w.Key, Label: goWindowLabel(w.Key), Used: w.Percent, Status: w.Status, Reserve: lim.weekly}
		if w.Key == "rolling" {
			gw.Reserve = lim.short
		}
		if !w.ResetsAt.IsZero() {
			gw.ResetsAt = timestamppb.New(w.ResetsAt)
		}
		gw.Elapsed = goWindowElapsed(w, now)
		gw.Pace = paceLean(w.Percent, gw.Elapsed)
		out = append(out, gw)
	}
	return out
}

// GetUsage reports Claude quota windows, agy quota rows, and each agy tier's current pick, for the default login and
// for each added account that has a reading of its own.
func (d *Daemon) GetUsage(ctx context.Context, req *connect.Request[v1.GetUsageRequest]) (*connect.Response[v1.GetUsageResponse], error) {
	r := d.store.Read(ctx)
	refresh := req.Msg.Refresh
	climits, alimits := d.reserveLimits(r, "claude"), d.reserveLimits(r, "agy")

	oldSpend := map[string]bool{} // usageGaps
	out := &v1.GetUsageResponse{
		QuotaStop:         int32(math.Round(climits.short)),
		MinQuota:          int32(math.Round(100 - climits.short)),
		QuotaStopWeekly:   int32(math.Round(climits.weekly)),
		ReviewsOnlyClaude: int32(math.Round(climits.reviews)),
		ReviewsOnlyAgy:    int32(math.Round(alimits.reviews)),
		SplitReserves:     true,
		OneShot:           llmUsage(r, d.now()),
	}

	snap := d.claudeUsage(ctx, "", true, refresh)
	if snap != nil {
		out.Claude = d.claudeUsageProto(r, "", snap, climits)
	}

	rows, agyAt := d.agyUsageRows(ctx, "", true, refresh)
	loggedOut := false
	if since, _ := d.agyLoginState("", d.now()); !since.IsZero() {
		out.Notes = append(out.Notes, agyLoginNote)
		loggedOut = true
	}
	if len(rows) == 0 && !loggedOut {
		// The default login's own say, whatever an added account's rows or notes are: an account's login note says
		// nothing of the default's probe.
		out.Notes = append(out.Notes, agyNoRowsNote)
	}
	out.AgyRows = d.agyRowsProto(r, "", rows, agyAt, alimits)
	d.recordUsage(ctx, "", snap, rows, agyAt)
	// Codex and Grok Build quotas, named honestly: Codex's app-server reading (ChatGPT auth only; an API-key
	// host reads nothing and hand holds cover it), and Grok Build's pool from `grok usage --json`
	// (verified live; a host with no reading stays covered by hand-set holds).
	if d.installed(codex.Kind) {
		if cr := d.codexRateLimits(ctx, "", refresh); cr != nil {
			out.CliWindows = append(out.CliWindows, d.codexWindowProtos(r, "", cr)...)
			oldSpend[""] = d.codexSpendStale(cr)
			for _, w := range cr.windows {
				if codexWindowStale(w.resets, d.now()) {
					continue
				}
				line := fmt.Sprintf("codex %s: %.0f%% used", w.label, w.used)
				if !w.resets.IsZero() {
					line += ", resets " + w.resets.UTC().Format(time.RFC3339)
				}
				out.Notes = append(out.Notes, line)
			}
			if cr.credits > 0 {
				out.Notes = append(out.Notes, fmt.Sprintf("codex: %d rate-limit reset credit(s) available (never auto-consumed)", cr.credits))
			}
		} else {
			out.Notes = append(out.Notes, "codex: no rate-limit reading here (the app-server limits need ChatGPT auth; an API-key host is covered by hand-set holds only)")
		}
	}
	if d.installed(cursor.Kind) {
		if gr := d.grokRateLimits(ctx, "", refresh); gr != nil && !codexWindowStale(gr.resets, d.now()) {
			out.CliWindows = append(out.CliWindows, d.grokWindowProtos(r, "", gr)...)
			line := fmt.Sprintf("grok build %s %s pool: %.0f%% used", gr.plan, windowWord(gr.window), gr.used)
			if !gr.resets.IsZero() {
				line += ", resets " + gr.resets.UTC().Format(time.RFC3339)
			}
			out.Notes = append(out.Notes, line)
		} else {
			out.Notes = append(out.Notes, "grok build: no usage reading here (`grok usage --json` failed), so no quota reserve covers it; hand-set holds are the cover")
		}
	}
	out.Unit = refPoolName
	pools, _ := r.UsagePools()
	for _, pool := range pools {
		if sz, ok := d.sizeOf(r, pool); ok {
			out.Pools = append(out.Pools, &v1.PoolSize{Pool: pool, TokensPerPercent: math.Round(sz.TokensPerPercent), Points: sz.Points, Tokens: sz.Tokens, MeasuredAt: timestamppb.New(sz.At)})
		}
	}
	// The holds as objects, every kind's, which a device may lift with `mesh clear-hold`: read first, because the
	// Held lines below skip an added account's holds only when these were read — they ride the account's own usage
	// block. If this read fails, Held keeps its old account-qualified lines rather than dropping the holds entirely.
	holds, holdsErr := activeModelHolds(r, d.nowTime())
	if holdsErr == nil {
		out.Holds = holds
	}
	if limits, err := r.ModelLimits("opencode"); err == nil {
		for _, l := range limits {
			if l.Until.After(d.nowTime()) {
				if l.Account != "" && holdsErr == nil {
					// An added account's hold rides its own usage block and the Holds objects; Held is the
					// default login's lines, so naming it here too would print the same hold twice.
					continue
				}
				who := ""
				if l.Account != "" {
					who = " of account " + accountLabel(r, "opencode", l.Account)
				}
				if l.Model == goGroup {
					out.Held = append(out.Held, fmt.Sprintf("every OpenCode Go model%s until %s", who, l.Until.UTC().Format(time.RFC3339)))
					continue
				}
				model := l.Model
				switch model {
				case holdAll:
					model = "every model"
				case holdDenied:
					model = "every model (access denied)"
				}
				out.Held = append(out.Held, fmt.Sprintf("opencode %s%s until %s", model, who, l.Until.UTC().Format(time.RFC3339)))
			}
		}
	}
	// A Claude Code canary failure holds only that Go model on the Claude kind; it is not a Claude plan hold.
	if limits, err := r.ModelLimits(claude.Kind); err == nil {
		for _, l := range limits {
			if l.Until.After(d.nowTime()) && strings.HasPrefix(l.Model, opencodeGoPrefix) {
				if l.Account != "" && holdsErr == nil {
					continue // as above: an added account's canary hold rides its own block and Holds
				}
				who := ""
				if l.Account != "" {
					who = " on account " + accountLabel(r, claude.Kind, l.Account)
				}
				out.Held = append(out.Held, fmt.Sprintf("Claude Code on %s failed the canary%s until %s",
					bareGoModel(l.Model), who, l.Until.UTC().Format(time.RFC3339)))
			}
		}
	}

	// OpenCode Go's meter and the free models' recent hits (the default login's key).
	gm, goOK := d.goUsage(ctx, "", true, refresh)
	golim := d.reserveLimits(r, opencode.Kind)
	if goOK {
		if !gm.FetchedAt.IsZero() {
			out.GoFetchedAt = timestamppb.New(gm.FetchedAt)
		}
		out.GoSource = gm.Source
		if out.GoSource == "" {
			out.GoSource = "cache"
		}
		out.Go = d.goWindowsProto(gm, golim)
	} else {
		out.GoSource = "none: no OpenCode Go key or no reading"
	}
	hitsNow := d.now()
	if hits, err := r.ModelLimitHits(opencode.Kind, hitsNow.Add(-7*24*time.Hour)); err == nil && len(hits) > 0 {
		type agg struct {
			hits   int32
			last   time.Time
			tokens []int64
		}
		by := map[string]*agg{}
		var accounts []string
		for _, h := range hits {
			if h.Model != holdFreeAll {
				continue // old per-model rows with no pool are not shown
			}
			a := by[h.Account]
			if a == nil {
				a = &agg{}
				by[h.Account] = a
				accounts = append(accounts, h.Account)
			}
			a.hits++
			if h.HitAt.After(a.last) {
				a.last = h.HitAt
			}
			if h.TokensSinceReset > 0 { // 0: not counted (no database, or no replies in the window)
				a.tokens = append(a.tokens, h.TokensSinceReset)
			}
		}
		sort.Strings(accounts)
		for _, account := range accounts {
			a := by[account]
			name := holdFreeAll
			if account != "" {
				name = fmt.Sprintf("%s (account %s)", holdFreeAll, accountLabel(r, opencode.Kind, account))
			}
			fl := &v1.FreeModelLimit{Model: name, Hits: a.hits, LastHit: timestamppb.New(a.last)}
			if until, _, err := r.ModelHoldExact(opencode.Kind, account, holdFreeAll, hitsNow); err == nil && until.After(hitsNow) {
				fl.ResetsAt = timestamppb.New(until)
			}
			fl.EstDailyTokens = medianCap(a.tokens)
			out.FreeLimits = append(out.FreeLimits, fl)
		}
	}

	// Each added account's own reading: the top-level fields above are the default login's.
	for _, kind := range []string{claude.Kind, agy.Kind, opencode.Kind, codex.Kind, cursor.Kind} {
		added, err := r.ListAccounts(kind)
		if err != nil {
			continue
		}
		for _, ac := range added {
			entry := &v1.AccountUsage{Account: ac.ID, Cli: kind, Name: ac.Name}
			switch kind {
			case claude.Kind:
				if s := d.claudeUsage(ctx, ac.ID, true, refresh); s != nil {
					entry.Claude = d.claudeUsageProto(r, ac.ID, s, climits)
					d.recordUsage(ctx, ac.ID, s, nil, time.Time{})
				}
			case agy.Kind:
				arows, aat := d.agyUsageRows(ctx, ac.ID, true, refresh)
				if len(arows) > 0 {
					entry.AgyRows = d.agyRowsProto(r, ac.ID, arows, aat, alimits)
					d.recordUsage(ctx, ac.ID, nil, arows, aat)
				}
				if since, _ := d.agyLoginState(ac.ID, d.now()); !since.IsZero() {
					out.Notes = append(out.Notes, agyLoginNoteFor(ac.ID))
				}
			case opencode.Kind:
				if am, ok := d.goUsage(ctx, ac.ID, true, refresh); ok {
					entry.Go = d.goWindowsProto(am, golim)
				}
			case cursor.Kind:
				if gr := d.grokRateLimits(ctx, ac.ID, refresh); gr != nil && !codexWindowStale(gr.resets, d.now()) {
					entry.CliWindows = d.grokWindowProtos(r, ac.ID, gr)
					out.Notes = append(out.Notes, fmt.Sprintf("grok build account %s %s %s pool: %.0f%% used", accountLabel(r, cursor.Kind, ac.ID), gr.plan, windowWord(gr.window), gr.used))
				}
			case codex.Kind:
				// No Codex field on AccountUsage: its windows ride as notes (named, with the account), and its
				// holds ride the block below, so an added Codex account is never silently unmeasured.
				if cr := d.codexRateLimits(ctx, ac.ID, refresh); cr != nil {
					entry.CliWindows = d.codexWindowProtos(r, ac.ID, cr)
					oldSpend[ac.ID] = d.codexSpendStale(cr)
					named := false
					for _, w := range cr.windows {
						if codexWindowStale(w.resets, d.now()) {
							continue
						}
						line := fmt.Sprintf("codex account %s %s: %.0f%% used", accountLabel(r, codex.Kind, ac.ID), w.label, w.used)
						if !w.resets.IsZero() {
							line += ", resets " + w.resets.UTC().Format(time.RFC3339)
						}
						out.Notes = append(out.Notes, line)
						named = true
					}
					if !named {
						out.Notes = append(out.Notes, fmt.Sprintf("codex account %s: no live rate-limit reading (its windows have reset)", accountLabel(r, codex.Kind, ac.ID)))
					}
				} else {
					out.Notes = append(out.Notes, fmt.Sprintf("codex account %s: no rate-limit reading here (hand-set holds only)", accountLabel(r, codex.Kind, ac.ID)))
				}
			}
			// The account's own holds ride along even when it has no reading this time: an account at a limit
			// (its Go month spent, its meter backed off) is exactly the one `mesh usage` must still name, as its
			// own block rather than only in the top-level holds.
			for _, h := range out.Holds {
				if h.Account == ac.ID && h.Kind == kind {
					entry.Holds = append(entry.Holds, h)
				}
			}
			if entry.Claude == nil && len(entry.AgyRows) == 0 && len(entry.Go) == 0 && len(entry.CliWindows) == 0 && len(entry.Holds) == 0 {
				continue // nothing read and nothing held: no empty block
			}
			out.Accounts = append(out.Accounts, entry)
		}
	}
	out.Gaps = d.usageGaps(out, oldSpend)

	now := d.now()
	for _, tier := range d.agyTierNames() {
		chain, effort, err := d.tierChain(r, "agy", tier)
		if err != nil || len(chain) == 0 {
			continue
		}
		for _, m := range chain {
			d.resolveAgyModelDisplay(ctx, m, effort, true)
		}
		job := effortJobOf("worker", false, tier, false, "")
		picked := d.firstFreeJob(r, "agy", effort, chain, false, job, "")
		tp := &v1.AgyTierPick{Tier: tier, Model: picked.Model}
		pickedEffort := d.effortForModel(ctx, r, "agy", picked.Model, job, effort)
		id, disp := d.resolveAgyModelDisplay(ctx, picked.Model, pickedEffort, false)
		if q, ok := agy.ModelQuota(id, disp, rows); ok {
			tp.Left = int32Clamped(q.Left)
			tp.HasLeft = true
			tp.Group, tp.Label = q.Group, q.Label
		}
		for _, m := range chain {
			if until, err := d.anyAccountFree(r, "agy", m, now); err == nil && !until.IsZero() {
				tp.Notes = append(tp.Notes, fmt.Sprintf("%s held until %s", m, until.UTC().Format(time.RFC3339)))
			} else if hit := d.agyModelAtReserveCached("", m, d.effortForModel(ctx, r, "agy", m, job, effort), alimits, false); hit != nil {
				if hit.reviewsOnly {
					tp.Notes = append(tp.Notes, fmt.Sprintf("%s takes only PR reviews (%d%% left)", m, hit.left))
				} else {
					tp.Notes = append(tp.Notes, fmt.Sprintf("%s at reserve (%d%% left)", m, hit.left))
				}
			}
		}
		out.AgyTiers = append(out.AgyTiers, tp)
	}

	return connect.NewResponse(out), nil
}

// SetReserve toggles or inspects a run's `over_reserve` flag (`mesh reserve on|off`).
func (d *Daemon) SetReserve(ctx context.Context, req *connect.Request[v1.SetReserveRequest]) (*connect.Response[v1.SetReserveResponse], error) {
	m := req.Msg
	mode := strings.ToLower(strings.TrimSpace(m.Mode))
	if mode != "" && mode != "on" && mode != "off" {
		return nil, invalid("mode %q: must be \"on\", \"off\", or empty", m.Mode)
	}
	actor := auth.ActorFrom(ctx)
	runID := m.RunId
	if IsAgent(actor.Class) {
		if actor.RunId == "" {
			return nil, denied("caller has no run")
		}
		if runID != "" && runID != actor.RunId {
			return nil, denied("a root sets reserve only on its own run")
		}
		runID = actor.RunId
	} else if runID == "" {
		return nil, invalid("run_id is required")
	}

	formatSummary := func(over bool, r store.Reader) string {
		var plans []string
		for _, kind := range []string{"claude", "agy", opencode.Kind, codex.Kind} {
			lim := d.reserveLimits(r, kind)
			plans = append(plans, fmt.Sprintf("%s %.0f%%/%.0f%%", planOf(kind), lim.short, lim.weekly))
		}
		joined := strings.Join(plans, ", ")
		if over {
			return "reserve off: new tasks allowed past the plan reserves (" + joined + ", 5h/weekly), and past any reviews-only line"
		}
		s := "reserve on: new tasks stop at " + joined + " (5h/weekly, the plan's own keys)"
		for _, kind := range []string{"claude", "agy"} {
			kl := d.reserveLimits(r, kind)
			if kl.reviews < 100 {
				s += fmt.Sprintf("; %s takes only PR reviews from %.0f%% (quota_reviews_only.%s)", kind, kl.reviews, kind)
			}
			for _, m := range kl.models {
				s += fmt.Sprintf("; %s %s from %.0f%% (quota_reviews_only.models)", kind, m.match, m.at)
			}
		}
		return s
	}

	if mode == "" {
		r := d.store.Read(ctx)
		run, err := r.GetRun(runID)
		if errors.Is(err, store.ErrNotFound) {
			return nil, notFound("no run %q", runID)
		}
		if err != nil {
			return nil, err
		}
		stop := d.quotaStop(r)
		return connect.NewResponse(&v1.SetReserveResponse{
			Run:         run,
			OverReserve: run.OverReserve,
			QuotaStop:   int32(math.Round(stop)),
			Summary:     formatSummary(run.OverReserve, r),
		}), nil
	}

	out := &v1.SetReserveResponse{}
	wantOver := mode == "off"
	_, err := d.write(ctx, m.Meta, agentmeshv1connect.MeshServiceSetReserveProcedure, out, func(tx *store.Tx) error {
		run, err := tx.GetRun(runID)
		if errors.Is(err, store.ErrNotFound) {
			return notFound("no run %q", runID)
		}
		if err != nil {
			return err
		}
		stop := d.quotaStop(tx.Reader)
		if run.OverReserve != wantOver {
			run.OverReserve = wantOver
			if err := tx.UpdateRun(run); err != nil {
				return err
			}
			if _, err := tx.AppendEvent(&v1.Event{
				RunId: run.Id,
				Payload: &v1.Event_ReserveChanged{
					ReserveChanged: &v1.ReserveChanged{OverReserve: wantOver},
				},
			}); err != nil {
				return err
			}
		}
		out.Run = run
		out.OverReserve = run.OverReserve
		out.QuotaStop = int32(math.Round(stop))
		out.Summary = formatSummary(run.OverReserve, tx.Reader)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(out), nil
}

// reserveAlertPass notifies the lead of any open run (not over_reserve) when a vendor window or active agy
// model reaches its reserve (`quota_stop`, `quota_stop_weekly`) or its reviews-only line, deduped per run + alert
// key + reset window. Each account's agents are read on that account's own meter, and the alert names it. Codex
// (its app-server rate limits) and Grok Build (its pool) are read the same way. Copilot has no window meter
// to read (its usage is per-session tokens), so this pass tells nothing of a Copilot run's reserve.
func (d *Daemon) reserveAlertPass(ctx context.Context) {
	r := d.store.Read(ctx)
	climits, alimits, golimits := d.reserveLimits(r, "claude"), d.reserveLimits(r, "agy"), d.reserveLimits(r, opencode.Kind)
	xlimits, glimits := d.reserveLimits(r, codex.Kind), d.reserveLimits(r, cursor.Kind)
	if climits.off() && alimits.off() && golimits.off() && xlimits.off() && glimits.off() {
		return
	}
	runs, err := r.ListRuns(true)
	if err != nil || len(runs) == 0 {
		return
	}
	agents, err := r.ListAgents("")
	if err != nil {
		return
	}
	type alertItem struct {
		key       string
		expiresAt time.Time
		body      string
	}
	leadsByRun := map[string]*v1.Agent{}
	usedClaudeAccounts, usedAgyAccounts, usedGoAccounts := map[string]bool{}, map[string]bool{}, map[string]bool{}
	usedCodexAccounts, usedGrokAccounts := map[string]bool{}, map[string]bool{}
	// The models of a run's live agents, per account; true when an agent that is not a reviewer is on it (a model
	// only reviewers use is never held back from them by the reviews-only line, so it is not told of it).
	activeClaudeModels := map[string]map[string]map[string]bool{}     // run -> account -> model -> non-reviewer
	activeAgyModels := map[string]map[string]map[agyResolveKey]bool{} // run -> account -> model/effort -> non-reviewer
	activeGo := map[string]map[string]bool{}                          // run -> Go key account
	activeCodex := map[string]map[string]bool{}                       // run -> Codex account
	activeGrok := map[string]map[string]bool{}                        // run -> Grok Build account
	for _, a := range agents {
		if stopped(a) {
			continue
		}
		if goModel(a.Kind, a.Model) {
			// A Claude agent on a Go model counts against the Go plan only, never the Claude pools (a root included).
			goAccount := goHoldAccount(a.Kind, a.Account)
			if activeGo[a.RunId] == nil {
				activeGo[a.RunId] = map[string]bool{}
			}
			activeGo[a.RunId][goAccount] = true
			usedGoAccounts[goAccount] = true
		}
		if a.Role == v1.AgentRole_AGENT_ROLE_ROOT {
			leadsByRun[a.RunId] = a
			continue
		}
		if goModel(a.Kind, a.Model) {
			continue
		}
		switch a.Kind {
		case "claude":
			if activeClaudeModels[a.RunId] == nil {
				activeClaudeModels[a.RunId] = map[string]map[string]bool{}
			}
			if activeClaudeModels[a.RunId][a.Account] == nil {
				activeClaudeModels[a.RunId][a.Account] = map[string]bool{}
			}
			activeClaudeModels[a.RunId][a.Account][a.Model] = activeClaudeModels[a.RunId][a.Account][a.Model] || !isReviewer(a)
			usedClaudeAccounts[a.Account] = true
		case "agy":
			if a.Model != "" {
				if activeAgyModels[a.RunId] == nil {
					activeAgyModels[a.RunId] = map[string]map[agyResolveKey]bool{}
				}
				if activeAgyModels[a.RunId][a.Account] == nil {
					activeAgyModels[a.RunId][a.Account] = map[agyResolveKey]bool{}
				}
				k := agyResolveKey{model: a.Model, effort: a.Effort}
				activeAgyModels[a.RunId][a.Account][k] = activeAgyModels[a.RunId][a.Account][k] || !isReviewer(a)
				usedAgyAccounts[a.Account] = true
			}
		case codex.Kind:
			if activeCodex[a.RunId] == nil {
				activeCodex[a.RunId] = map[string]bool{}
			}
			activeCodex[a.RunId][a.Account] = true
			usedCodexAccounts[a.Account] = true
		case cursor.Kind:
			if activeGrok[a.RunId] == nil {
				activeGrok[a.RunId] = map[string]bool{}
			}
			activeGrok[a.RunId][a.Account] = true
			usedGrokAccounts[a.Account] = true
		}
	}

	claudeSnaps := map[string]*hook.ClaudeUsageSnapshot{}
	for account := range usedClaudeAccounts {
		claudeSnaps[account] = d.claudeUsage(ctx, account, true, false)
	}
	for account := range usedAgyAccounts {
		_, _ = d.agyUsageRows(ctx, account, true, false)
	}
	for account := range usedGoAccounts {
		d.goUsage(ctx, account, true, false)
	}
	for account := range usedCodexAccounts {
		d.codexRateLimits(ctx, account, false) // cached ten minutes, with a failure backoff: a live reading is what an alert needs
	}
	for account := range usedGrokAccounts {
		d.grokRateLimits(ctx, account, false)
	}

	now := d.now()
	for _, run := range runs {
		if run.OverReserve {
			continue
		}
		lead := leadsByRun[run.Id]
		if run.LeadId != "" {
			lead, _ = r.GetAgent(run.LeadId)
		}
		if lead == nil {
			continue
		}
		var alerts []alertItem
		if accounts := activeClaudeModels[run.Id]; len(accounts) > 0 && !climits.off() {
			for account, models := range accounts {
				claudeSnap := claudeSnaps[account]
				if claudeSnap == nil {
					continue
				}
				who := ""
				if account != "" {
					who = " (account " + accountLabel(r, "claude", account) + ")"
				}
				for _, meta := range claudeWindowOrder {
					w, ok := claudeSnap.Windows[meta.key]
					if !ok || claudeWindowStale(w, now) {
						continue
					}
					weekly := meta.key != "five_hour"
					stopLine := climits.stopLine(weekly)
					atStop := stopLine < 100 && w.Used >= stopLine
					applies, reviewsOnly := false, false
					reviewsAt, reviewsKey := climits.reviews, climits.reviewsKey
					for m, nonReviewer := range models {
						if !claudeWindowApplies(meta.key, m) {
							continue
						}
						if atStop {
							applies = true
							break
						}
						// Of several live models past their lines, the lowest line is the one told (a map's order is random).
						if ml := climits.forModel(m); nonReviewer && ml.reviews < 100 && w.Used >= ml.reviews && (!reviewsOnly || ml.reviews < reviewsAt) {
							applies, reviewsOnly, reviewsAt, reviewsKey = true, true, ml.reviews, ml.reviewsKey
						}
					}
					if !applies {
						continue
					}
					dedupeKey, expiresAt := claudeAlertKeyAndExpiry(meta.key, w.Resets, now)
					if account != "" {
						dedupeKey += ":acct:" + account
					}
					resetPart := ""
					if w.Resets != "" {
						resetPart = ", resets " + w.Resets
					}
					body := fmt.Sprintf("[mesh alert reserve claude-%s] claude %s%s is at %.0f%% (%s %.0f%%%s). "+
						"New tasks on claude%s are held until reset or the run's lead runs `mesh reserve off`.",
						meta.key, meta.label, who, w.Used, stopKey(weekly), stopLine, resetPart, who)
					if reviewsOnly {
						dedupeKey += ":reviews"
						body = fmt.Sprintf("[mesh alert reserve claude-%s] claude %s%s is at %.0f%% (%s %.0f%%%s). "+
							"Claude%s now starts only PR reviews: send tasks to another CLI, wait for reset or the run's lead runs `mesh reserve off`.",
							meta.key, meta.label, who, w.Used, reviewsKey, reviewsAt, resetPart, who)
					}
					alerts = append(alerts, alertItem{key: dedupeKey, expiresAt: expiresAt, body: body})
				}
			}
		}
		for account, models := range activeAgyModels[run.Id] {
			who := ""
			if account != "" {
				who = " (account " + accountLabel(r, "agy", account) + ")"
			}
			for k, nonReviewer := range models {
				if hit := d.agyModelAtReserve(ctx, account, k.model, k.effort, alimits, !nonReviewer, false); hit != nil {
					name := hit.model
					if hit.display != "" {
						name = hit.display
					}
					readingAt := hit.fetchedAt
					if readingAt.IsZero() {
						readingAt = now
					}
					_, expiresAt := agyAlertKeyAndExpiry(hit.label, hit.resets, readingAt, now)
					// Once per model and window: the reset is read as a span from each reading ("in 4h"), so the minute it
					// resolves to drifts from reading to reading and a key made of it was new at every pass. The alert is
					// held until the first estimate of the reset, and at least the cooldown.
					dedupeKey := "agy:" + hit.label + ":" + hit.model
					if account != "" {
						dedupeKey += ":acct:" + account
					}
					if min := now.Add(reserveAlertCooldown); expiresAt.Before(min) {
						expiresAt = min
					}
					resetPart := ""
					if hit.resets != "" {
						resetPart = ", resets " + hit.resets
					}
					body := fmt.Sprintf("[mesh alert reserve agy-%s] agy%s %s has %d%% left (%s, %s %.0f%%%s). "+
						"Consider switching models, or ask the run's lead to run `mesh reserve off`.",
						hit.model, who, name, hit.left, hit.label, stopKey(hit.weekly), hit.line, resetPart)
					if hit.reviewsOnly {
						dedupeKey += ":reviews"
						body = fmt.Sprintf("[mesh alert reserve agy-%s] agy%s %s has %d%% left (%s, %s %.0f%%%s). "+
							"This model now starts only PR reviews: send tasks to another model or CLI, wait for reset or the run's lead runs `mesh reserve off`.",
							hit.model, who, name, hit.left, hit.label, hit.reviewsKey, hit.line, resetPart)
					}
					alerts = append(alerts, alertItem{key: dedupeKey, expiresAt: expiresAt, body: body})
				}
			}
		}
		if accounts := activeGo[run.Id]; len(accounts) > 0 && !golimits.off() {
			for account := range accounts {
				who := ""
				if account != "" {
					who = " (account " + accountLabel(r, opencode.Kind, account) + ")"
				}
				if hit := d.goModelAtReserveCached(account, d.goCheapModel(r), golimits, false); hit != nil {
					expiresAt := hit.resets
					if min := now.Add(reserveAlertCooldown); expiresAt.Before(min) {
						expiresAt = min
					}
					body := fmt.Sprintf("[mesh alert reserve opencode-go-%s] OpenCode Go's %s window%s is at %.0f%% (%s.opencode-go %.0f%%, resets %s). "+
						"New tasks on OpenCode Go%s are held until reset or the run's lead runs `mesh reserve off`.",
						hit.key, hit.key, who, hit.used, stopKey(hit.key != "rolling"), hit.line, hit.resets.UTC().Format(time.RFC3339), who)
					key := "go:" + hit.key
					if account != "" {
						key += ":acct:" + account
					}
					alerts = append(alerts, alertItem{key: key, expiresAt: expiresAt, body: body})
				}
			}
		}
		if accounts := activeCodex[run.Id]; len(accounts) > 0 && !xlimits.off() {
			for account := range accounts {
				if hit := d.codexAtReserve(ctx, account, xlimits, false, false); hit != nil {
					who := ""
					if account != "" {
						who = " (account " + accountLabel(r, codex.Kind, account) + ")"
					}
					rt, hasReset := parseClaudeReset(hit.resets)
					dedupeKey, expiresAt := formatAlertResetKey("codex:"+hit.label, hit.resets, rt, hasReset, now)
					if account != "" {
						dedupeKey += ":acct:" + account
					}
					if min := now.Add(reserveAlertCooldown); expiresAt.Before(min) {
						expiresAt = min
					}
					resetPart := ""
					if hit.resets != "" {
						resetPart = ", resets " + hit.resets
					}
					body := fmt.Sprintf("[mesh alert reserve codex-%s] codex %s%s is at %.0f%% (%s %.0f%%%s). "+
						"New tasks on codex%s are held until reset or the run's lead runs `mesh reserve off`.",
						strings.TrimSuffix(hit.label, " window"), hit.label, who, hit.used, stopKey(hit.weekly), hit.line, resetPart, who)
					alerts = append(alerts, alertItem{key: dedupeKey, expiresAt: expiresAt, body: body})
				}
			}
		}
		if accounts := activeGrok[run.Id]; len(accounts) > 0 && !glimits.off() {
			for account := range accounts {
				if hit := d.grokAtReserve(ctx, account, glimits, false, false); hit != nil {
					who := ""
					if account != "" {
						who = " (account " + accountLabel(r, cursor.Kind, account) + ")"
					}
					plan := hit.plan
					if plan != "" {
						plan += " "
					}
					rt, hasReset := parseClaudeReset(hit.resets)
					dedupeKey, expiresAt := formatAlertResetKey("grok:"+hit.window, hit.resets, rt, hasReset, now)
					if account != "" {
						dedupeKey += ":acct:" + account
					}
					if min := now.Add(reserveAlertCooldown); expiresAt.Before(min) {
						expiresAt = min
					}
					resetPart := ""
					if hit.resets != "" {
						resetPart = ", resets " + hit.resets
					}
					body := fmt.Sprintf("[mesh alert reserve grok-%s] grok build %s%s pool%s is at %.0f%% (%s %.0f%%%s). "+
						"New tasks on grok build%s are held until reset or the run's lead runs `mesh reserve off`.",
						windowWord(hit.window), plan, windowWord(hit.window), who, hit.used, hit.key, hit.line, resetPart, who)
					alerts = append(alerts, alertItem{key: dedupeKey, expiresAt: expiresAt, body: body})
				}
			}
		}
		urgentRun := false
		if p, _ := d.paceFor(r, run.Id, ""); p == paceUrgent {
			urgentRun = true
		}
		for _, al := range alerts {
			if !d.shouldSendReserveAlert(run.Id, al.key, now) {
				continue
			}
			var delivered bool
			err := d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error {
				curLead, err := tx.GetAgent(lead.Id)
				if err != nil || stopped(curLead) {
					return nil
				}
				if _, err := d.tellQuietTx(tx, inRun(curLead, run.Id), nil, al.body); err != nil {
					return err
				}
				delivered = true
				return nil
			})
			if err == nil && delivered {
				d.markReserveAlertSent(run.Id, al.key, al.expiresAt)
				d.deliverSoon(lead.Id)
				if urgentRun && d.push != nil {
					d.push.announce(context.WithoutCancel(ctx), &v1.Event{RunId: run.Id, AgentId: lead.Id}, &notice.Notice{
						Kind:    notice.Notify,
						Title:   say.Say("A quota reserve was hit during an urgent run"),
						Body:    notice.Brief(al.body),
						AgentID: lead.Id,
						Tab:     notice.TabChat,
						ForUser: true,
						Tag:     "urgent-reserve:" + run.Id + ":" + al.key,
					})
				}
			}
		}
	}
}

var (
	wallClockResetRE = regexp.MustCompile(`(?i)^(?:(\d{1,2}):(\d{2})(?:\s*(am|pm))?|(\d{1,2})\s*(am|pm))(?:\s*\(([^)]+)\))?$`)
	dayDurPrefixRE   = regexp.MustCompile(`^(\d+)d(.*)$`)
)

func parseRelativeReset(s string) (time.Duration, bool) {
	s = strings.TrimSpace(s)
	if len(s) >= 3 && strings.EqualFold(s[:3], "in ") {
		s = s[3:]
	}
	s = strings.ReplaceAll(strings.TrimSpace(s), " ", "")
	if s == "" || strings.HasPrefix(s, "-") {
		return 0, false
	}
	var extra time.Duration
	if m := dayDurPrefixRE.FindStringSubmatch(strings.ToLower(s)); m != nil {
		days, err := strconv.Atoi(m[1])
		if err != nil {
			return 0, false
		}
		extra = time.Duration(days) * 24 * time.Hour
		s = m[2]
		if s == "" {
			return extra, extra > 0
		}
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 {
		return 0, false
	}
	total := extra + d
	return total, total > 0
}

func parseAgyReset(resets string, readingAt time.Time) (time.Time, bool) {
	s := strings.TrimSpace(resets)
	if s == "" {
		return time.Time{}, false
	}
	if t, ok := parseClaudeReset(s); ok {
		return t, true
	}
	if dur, ok := parseRelativeReset(s); ok {
		return readingAt.Add(dur), true
	}
	m := wallClockResetRE.FindStringSubmatch(s)
	if m == nil {
		return time.Time{}, false
	}
	hourStr, minStr, ampm, tzName := m[1], m[2], m[3], m[6]
	if hourStr == "" {
		hourStr, minStr, ampm = m[4], "0", m[5]
	}
	hour, herr := strconv.Atoi(hourStr)
	minute, merr := strconv.Atoi(minStr)
	if herr != nil || merr != nil || minute < 0 || minute > 59 {
		return time.Time{}, false
	}
	if ampm != "" {
		if hour < 1 || hour > 12 {
			return time.Time{}, false
		}
		hour %= 12
		if strings.EqualFold(ampm, "pm") {
			hour += 12
		}
	} else if hour < 0 || hour > 23 {
		return time.Time{}, false
	}
	loc := readingAt.Location()
	if tzName = strings.TrimSpace(tzName); tzName != "" {
		loaded, err := time.LoadLocation(tzName)
		if err != nil {
			return time.Time{}, false
		}
		loc = loaded
	}
	ref := readingAt.In(loc)
	at := time.Date(ref.Year(), ref.Month(), ref.Day(), hour, minute, 0, 0, loc)
	if !at.After(ref) {
		at = at.AddDate(0, 0, 1)
	}
	return at, true
}

func formatAlertResetKey(prefix, resets string, resetAt time.Time, hasReset bool, now time.Time) (string, time.Time) {
	if hasReset {
		return prefix + ":" + resetAt.UTC().Truncate(time.Minute).Format("2006-01-02T15:04Z"), resetAt
	}
	res := strings.TrimSpace(resets)
	if len(res) > 16 {
		res = res[:16]
	}
	return prefix + ":" + res, now.Add(reserveAlertCooldown)
}

func claudeAlertKeyAndExpiry(windowKey, resets string, now time.Time) (string, time.Time) {
	rt, ok := parseClaudeReset(resets)
	return formatAlertResetKey("claude:"+windowKey, resets, rt, ok, now)
}

func agyAlertKeyAndExpiry(label, resets string, readingAt, now time.Time) (string, time.Time) {
	rt, ok := parseAgyReset(resets, readingAt)
	return formatAlertResetKey("agy:"+label, resets, rt, ok, now)
}

func (d *Daemon) shouldSendReserveAlert(runID, key string, now time.Time) bool {
	d.rt.usage.mu.Lock()
	defer d.rt.usage.mu.Unlock()
	if m := d.rt.usage.alerted[runID]; m != nil {
		for k, exp := range m {
			if !now.Before(exp) {
				delete(m, k)
			}
		}
		if _, ok := m[key]; ok {
			return false
		}
	}
	return true
}

// claimReserveAlert is shouldSendReserveAlert and markReserveAlertSent in one lock section: it says whether the
// alert is to be sent, and marks it sent until expiresAt. A caller whose send fails gives the claim back
// (unclaimReserveAlert).
func (d *Daemon) claimReserveAlert(runID, key string, now, expiresAt time.Time) bool {
	d.rt.usage.mu.Lock()
	defer d.rt.usage.mu.Unlock()
	if m := d.rt.usage.alerted[runID]; m != nil {
		if exp, ok := m[key]; ok && now.Before(exp) {
			return false
		}
	}
	if d.rt.usage.alerted == nil {
		d.rt.usage.alerted = map[string]map[string]time.Time{}
	}
	if d.rt.usage.alerted[runID] == nil {
		d.rt.usage.alerted[runID] = map[string]time.Time{}
	}
	d.rt.usage.alerted[runID][key] = expiresAt
	return true
}

// forgetReserveAlert drops an alert's mark in every run, so the next time its condition starts it is sent again.
func (d *Daemon) forgetReserveAlert(key string) {
	d.rt.usage.mu.Lock()
	defer d.rt.usage.mu.Unlock()
	for _, m := range d.rt.usage.alerted {
		delete(m, key)
	}
}

func (d *Daemon) markReserveAlertSent(runID, key string, expiresAt time.Time) {
	d.rt.usage.mu.Lock()
	defer d.rt.usage.mu.Unlock()
	if d.rt.usage.alerted == nil {
		d.rt.usage.alerted = map[string]map[string]time.Time{}
	}
	if d.rt.usage.alerted[runID] == nil {
		d.rt.usage.alerted[runID] = map[string]time.Time{}
	}
	d.rt.usage.alerted[runID][key] = expiresAt
}

// agyAdapter is the daemon's agy adapter and its binary, when both are here.
func (d *Daemon) agyAdapter() (*agy.Adapter, string, bool) {
	a, err := d.rt.adapters.Get(agy.Kind)
	if err != nil {
		return nil, "", false
	}
	ag, ok := a.(*agy.Adapter)
	if !ok {
		return nil, "", false
	}
	bin, have := d.agyBinary()
	return ag, bin, have
}

// agyAccountEnv is the env agy runs under on an account: the base env with that account's HOME (accountEnvFor).
func (d *Daemon) agyAccountEnv(account string) map[string]string {
	env := d.cliBaseEnv()
	for k, v := range d.accountEnvFor(agy.Kind, account) {
		env[k] = v
	}
	return env
}

// agyListingOffers is agy's PickModel rule over a listing at `effort`, applied as resolveModel applies it: an exact
// id at its own effort is kept, at another effort its family is resolved there; an empty effort is the named default.
func agyListingOffers(listing, model, effort string) bool {
	if effort == "" {
		effort = namedEffort
	}
	if fam, eff, ok := agy.ParseID(model); ok && effort != eff {
		model = fam
	}
	_, err := agy.PickModel(listing, model, effort)
	return err == nil
}

// agyAccountOffers reports whether an account's cached `agy models` listing offers `model` at `effort`. Unknown counts
// as offered: no binary or no fresh cache never locks an account out, the launch then probes (resolveModel).
func (d *Daemon) agyAccountOffers(account, model, effort string) bool {
	ag, bin, have := d.agyAdapter()
	if model == "" || !have {
		return true
	}
	listing := ag.CachedListing(bin, d.agyAccountEnv(account))
	if listing == "" {
		return true
	}
	return agyListingOffers(listing, model, effort)
}

// agyNoneOffers is true when every agy account a pick may try has a known listing and none offers `model` at
// `effort` (`effort` "" for the default one): a named model no account here can launch is refused at pick.
func (d *Daemon) agyNoneOffers(r store.Reader, model, effort, pin string) bool {
	ag, bin, have := d.agyAdapter()
	if model == "" || !have {
		return false
	}
	accounts := d.accountIDs(r, agy.Kind, pin)
	if len(accounts) == 0 {
		return false
	}
	for _, id := range accounts {
		listing := ag.CachedListing(bin, d.agyAccountEnv(id))
		if listing == "" {
			return false
		}
		if agyListingOffers(listing, model, effort) {
			return false
		}
	}
	return true
}

// agyListsAnyEffort is true when the account's cached listing offers `model` at some effort (a family with any
// effort, or an exact id). Unknown is true, as agyAccountOffers.
func (d *Daemon) agyListsAnyEffort(account, model string) bool {
	ag, bin, have := d.agyAdapter()
	if model == "" || !have {
		return true
	}
	listing := ag.CachedListing(bin, d.agyAccountEnv(account))
	if listing == "" {
		return true
	}
	if _, _, ok := agy.ParseID(model); ok {
		return agyListingOffers(listing, model, "")
	}
	return len(agy.ListingEfforts(listing)[model]) > 0
}

// agyNoneListsAnyEffort is true when every agy account a pick may try has a known listing and none lists `model` at any
// effort: the pinned-reviewer check, which has no launch effort yet (the launch check, agyNoneOffers, runs on it).
func (d *Daemon) agyNoneListsAnyEffort(r store.Reader, model, pin string) bool {
	for _, id := range d.accountIDs(r, agy.Kind, pin) {
		if d.agyUnknownListing(id) || d.agyListsAnyEffort(id, model) {
			return false
		}
	}
	return len(d.accountIDs(r, agy.Kind, pin)) > 0
}

// agyUnknownListing is true when an account has no cached listing to judge by (or no binary).
func (d *Daemon) agyUnknownListing(account string) bool {
	ag, bin, have := d.agyAdapter()
	return !have || ag.CachedListing(bin, d.agyAccountEnv(account)) == ""
}

// warmAgyListings fetches the `agy models` listing of each agy account that has none fresh (a probe; a cached listing
// answers at once). It runs before a pick, outside the store lock, so the pick sees each account's own listing and not
// only the default's. A failed probe is not repeated for agyListBackoff (every warm-up would otherwise pay the probe's
// timeout on each pick).
func (d *Daemon) warmAgyListings(ctx context.Context, r store.Reader) {
	ag, bin, have := d.agyAdapter()
	if !have {
		return
	}
	for _, id := range d.accountIDs(r, agy.Kind, "") {
		if id != "" && d.accountSignedOut(r, agy.Kind, id) {
			continue // a signed-out account's agy would open a login: its listing is not probed
		}
		d.rt.usage.mu.Lock()
		failedAt, failed := d.rt.usage.agyListFailed[id]
		d.rt.usage.mu.Unlock()
		if failed && time.Since(failedAt) < agyListBackoff {
			continue
		}
		err := ag.FetchListing(ctx, bin, d.agyAccountEnv(id))
		d.rt.usage.mu.Lock()
		if err != nil {
			if d.rt.usage.agyListFailed == nil {
				d.rt.usage.agyListFailed = map[string]time.Time{}
			}
			d.rt.usage.agyListFailed[id] = time.Now()
		} else {
			delete(d.rt.usage.agyListFailed, id)
		}
		d.rt.usage.mu.Unlock()
	}
}

// agyListBackoff is how long a failed `agy models` probe of an account is not repeated by a pick's warm-up.
const agyListBackoff = 5 * time.Minute

// codexWindowProtos is a Codex reading's windows as CliUsageWindow (stale ones left out), with each window's reserve.
func (d *Daemon) codexWindowProtos(r store.Reader, account string, cr *codexRateReading) []*v1.CliUsageWindow {
	lim := d.reserveLimits(r, codex.Kind)
	var out []*v1.CliUsageWindow
	for _, w := range cr.windows {
		if codexWindowStale(w.resets, d.now()) {
			continue
		}
		out = append(out, cliWindowProto(codex.Kind, "", account, w.span, w.used, w.resets, w.span == usageWindowWeek, lim.stopLine(w.weekly)))
	}
	if l := cr.spend; l != nil && !d.codexSpendStale(cr) {
		out = append(out, cliWindowProto(codex.Kind, "", account, usageWindowMonth, 100-l.RemainingPercent, codexResetTime(l.ResetsAt), false, 100))
	}
	return out
}

// codexSpendStale says the account has a monthly spend limit whose figure is from before its last reset.
func (d *Daemon) codexSpendStale(cr *codexRateReading) bool {
	return cr.spend != nil && codexWindowStale(codexResetTime(cr.spend.ResetsAt), d.now())
}

// grokWindowProtos is a Grok Build reading's pool as CliUsageWindow, with its reserve: label and Weekly follow
// the window the reading resolved to, so a monthly pool draws in the month column (Weekly is set only for a
// weekly window, as Codex's monthly spend window goes out with it unset).
func (d *Daemon) grokWindowProtos(r store.Reader, account string, gr *grokRateReading) []*v1.CliUsageWindow {
	lim := d.reserveLimits(r, cursor.Kind)
	label := gr.window
	if label == "" {
		label = usageWindowWeek
	}
	return []*v1.CliUsageWindow{cliWindowProto(cursor.Kind, gr.plan, account, label, gr.used, gr.resets, label == usageWindowWeek, lim.stopLineLabel(label))}
}

func cliWindowProto(cli, plan, account, label string, used float64, resets time.Time, weekly bool, reserve float64) *v1.CliUsageWindow {
	w := &v1.CliUsageWindow{Cli: cli, Plan: plan, Account: account, Label: label, Used: used, Weekly: weekly, Reserve: reserve}
	if !resets.IsZero() {
		w.ResetsAt = timestamppb.New(resets)
	}
	return w
}
