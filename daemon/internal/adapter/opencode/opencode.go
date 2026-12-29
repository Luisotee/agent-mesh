// Package opencode is the built-in adapter for OpenCode (`opencode`): launched in a PTY with per-launch
// `OPENCODE_CONFIG_CONTENT` (one deterministic agent name per model+effort so `-s` resume honours `-m`),
// `OPENCODE_PERMISSION` deny rules for read-only and planning agents, `opencode models --verbose` listing and
// `free` chain expansion, read-only SQLite inspection of `opencode.db`, and limit/unavailability detection.
package opencode

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	_ "modernc.org/sqlite"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1/adapterv1connect"
	agentmeshv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter"
	"github.com/Luisotee/agent-mesh/daemon/internal/fsutil"
	"github.com/Luisotee/agent-mesh/daemon/internal/inputbox"
	"github.com/Luisotee/agent-mesh/daemon/internal/probe"
)

// Kind is the adapter's kind.
const Kind = "opencode"

// FreeFamily is OpenCode's built-in family of zero-cost tool-calling `opencode/*` models, newest first.
const FreeFamily = "free"

// VerifiedVersions are the OpenCode versions this adapter was verified against: the last 1.x (V1) and the 2.x (V2)
// the port was checked on live (isolated prefix, 2026-12-04).
var VerifiedVersions = []string{"1.19.6", "2.4.4"}

// capInboxSocket is the capability the daemon's doorbell lane asks for (`claude.CapInboxSocket`, the same string:
// this package can't import claude's). OpenCode has it on the V2 line: the mesh plugin takes the doorbell as a
// session prompt (`share/opencode/v2`), and `DeliverNative` says no for a V1 agent, so it is typed as before.
const capInboxSocket = "inbox-socket"

const (
	modelsCacheTTL = 6 * time.Hour
	namedEffort    = "high"
	limitLines     = 20

	// DefaultLimitHold is how long an OpenCode model is held when a usage/availability limit names no reset.
	DefaultLimitHold = 5 * time.Hour
	// DefaultFreeTierHold is how long a workspace-wide free-tier limit holds the pool when neither the server's
	// retryAfterMs nor the message names a reset: the pool's observed window is about an hour.
	DefaultFreeTierHold = time.Hour
	// DefaultRateHold is how long an OpenCode model is held after a 429 rate limit.
	DefaultRateHold = 10 * time.Minute
	// DefaultDeniedHold is how long an account OpenCode refuses outright is held (AccountDenied): a refusal does not
	// end by itself like a usage window, so it is retried once a day.
	DefaultDeniedHold = 24 * time.Hour
)

// publishCommands matches the Claude adapter's publish deny list (`git push` and `gh` write subcommands).
var publishCommands = []string{
	"git push", "gh pr review", "gh pr comment", "gh pr merge", "gh pr edit", "gh pr close",
	"gh pr create", "gh pr ready", "gh pr reopen", "gh issue comment", "gh issue create", "gh issue close",
	"gh issue edit", "gh release create", "gh repo delete",
}

// Adapter is the OpenCode CLI (`opencode`) adapter.
type Adapter struct {
	adapterv1connect.UnimplementedCliAdapterServiceHandler
	// ProbeDir is where the probe's stub openers are made (internal/probe); empty means the temp dir.
	ProbeDir string
	// ListModels overrides `opencode models --verbose` in tests.
	ListModels func(ctx context.Context, binary string, env map[string]string) (string, error)
	// UserHome returns the home directory used when env sets neither HOME nor XDG_*_HOME; nil defaults to
	// os.UserHomeDir. Tests set it (or pass HOME in env) to stay off the host's real home directory.
	UserHome func() (string, error)
	// Line overrides the version probe (`bin --version`) that picks V1 or V2 in tests.
	Line func(binary string) Line
}

func (a *Adapter) userHome() string {
	if a != nil && a.UserHome != nil {
		home, _ := a.UserHome()
		return home
	}
	home, _ := os.UserHomeDir()
	return home
}

// ConfigHome is OpenCode's global config folder from env: `$XDG_CONFIG_HOME/opencode`, else `~/.config/opencode`.
// It is where the user's own plugins live and where `mesh adopt` leaves its marker file.
func ConfigHome(env map[string]string) string {
	return (*Adapter)(nil).ConfigHome(env)
}

// ConfigHome is ConfigHome on a possibly nil adapter (its UserHome override is used for the fallback home).
func (a *Adapter) ConfigHome(env map[string]string) string {
	base := env["XDG_CONFIG_HOME"]
	if base == "" {
		home := env["HOME"]
		if home == "" {
			home = a.userHome()
		}
		if home == "" {
			return ""
		}
		base = filepath.Join(home, ".config")
	}
	return filepath.Join(base, "opencode")
}

// AdoptHint is what `mesh adopt` leaves the daemon when the session id is in its environment. OpenCode 2 puts the
// current session in OPENCODE_SESSION_ID for every shell tool command (its V1 plugin does the same through V1's
// `shell.env` hook), and a shared OpenCode 2 background service runs every session's shell from one process, so the
// caller's process and folder name none of them; the daemon cannot read the caller's environment, so the CLI leaves
// the session beside the adopt markers instead.
type AdoptHint struct {
	Session string    `json:"session"`
	Cwd     string    `json:"cwd"`
	At      time.Time `json:"at"`
}

// AdoptHintPath is where `mesh adopt` leaves an AdoptHint: `<opencode config>/agent-mesh/adopt/<pid>-<start>.hint.json`.
func AdoptHintPath(env map[string]string, pid int, start uint64) string {
	return filepath.Join(ConfigHome(env), "agent-mesh", "adopt", fmt.Sprintf("%d-%d.hint.json", pid, start))
}

// WriteAdoptHint writes h to path atomically (0600), creating the folder.
func WriteAdoptHint(path string, h AdoptHint) error {
	b, err := json.Marshal(h)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return fsutil.WriteAtomic(path, b, 0o600)
}

// ReadAdoptHint reads a hint that is no older than maxAge; ok is false for a missing, stale or empty one. The daemon
// ignores a stale file because a hint only helps the adopt call it was written for.
func ReadAdoptHint(path string, maxAge time.Duration) (h AdoptHint, ok bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return AdoptHint{}, false
	}
	if json.Unmarshal(b, &h) != nil || h.Session == "" || h.Cwd == "" {
		return AdoptHint{}, false
	}
	if h.At.IsZero() || time.Since(h.At) > maxAge {
		return AdoptHint{}, false
	}
	return h, true
}

// SessionExists reports whether the OpenCode database at dbPath has a session row for sessionID, in either line's
// tables. An unreadable database is an error, not a false answer; a database that is not there has no session.
func SessionExists(dbPath, sessionID string) (bool, error) {
	if sessionID == "" {
		return false, nil
	}
	db, err := openDB(dbPath)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	defer db.Close()
	if sessionInV2(db, sessionID) {
		return true, nil
	}
	var tables int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'session'`).Scan(&tables); err != nil {
		return false, err
	}
	if tables == 0 { // a V2-only database: no 1.x table to look in
		return false, nil
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM session WHERE id = ?`, sessionID).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

// IsProcess reports whether argv is an OpenCode CLI process: `opencode` itself, or a JS runtime (`node`, `bun`,
// `deno`) running it (a shebang script's argv is `[node, <script>, ...]`).
func IsProcess(argv []string) bool {
	return processName(argv) == "opencode"
}

func processName(argv []string) string {
	if len(argv) == 0 {
		return ""
	}
	first := strings.TrimSuffix(filepath.Base(argv[0]), ".exe")
	switch first {
	case "node", "bun", "deno":
		if len(argv) > 1 {
			return strings.TrimSuffix(filepath.Base(argv[1]), ".exe")
		}
	}
	return first
}

// SessionFromArgv is the session an OpenCode process was started on (`-s`, `--session` or `--session=<id>`), or ""
// when its command line names none (a plain TUI started without one).
func SessionFromArgv(argv []string) string {
	for i := 0; i < len(argv); i++ {
		switch a := argv[i]; {
		case a == "-s" || a == "--session":
			if i+1 < len(argv) {
				return argv[i+1]
			}
			return ""
		case strings.HasPrefix(a, "--session="):
			return strings.TrimPrefix(a, "--session=")
		case strings.HasPrefix(a, "-s="):
			return strings.TrimPrefix(a, "-s=")
		}
	}
	return ""
}

// New returns the OpenCode adapter.
func New() *Adapter { return &Adapter{} }

var _ adapter.Adapter = (*Adapter)(nil)

// Describe reports what the OpenCode adapter supports. OpenCode fires no hooks, so it omits "hooks" and
// "startup-hook" (the daemon marks it idle once initial terminal output settles) and supports "session-lookup".
func (a *Adapter) Describe(context.Context, *connect.Request[adapterv1.DescribeRequest]) (*connect.Response[adapterv1.DescribeResponse], error) {
	return connect.NewResponse(&adapterv1.DescribeResponse{
		Kind:             Kind,
		DisplayName:      "OpenCode",
		VerifiedVersions: VerifiedVersions,
		Capabilities:     []string{"session-lookup", "context", "compact-headless", capTranscript, adapter.CapInterruptEscEsc, capInboxSocket, "rewind"},
	}), nil
}

// statusCodeOf reads an error's status code, which OpenCode reports as a number or a string; anything else is 0
// (an unreadable one must not make the whole event a DecodeError).
func statusCodeOf(raw json.RawMessage) int {
	if len(raw) == 0 {
		return 0
	}
	var n int
	if json.Unmarshal(raw, &n) == nil {
		return n
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		n, _ = strconv.Atoi(strings.TrimSpace(s))
	}
	return n
}

// DecodeHook reads the mesh plugin's event (`share/opencode/mesh-plugin.js`). A turn's end is a TurnEnded. A turn that
// failed is classified here, by one rule: the abort error is an idle end (as the poll treats `MessageAbortedError`), a
// usage or availability error is a RateLimited (the poll's `ClassifyReplyError`, so a limit the plugin reports first is
// not overwritten as a plain error), and everything else a TurnFailed. A payload it can't read is a DecodeError; an
// event it doesn't know, or one of another session (a subagent's child session), is nothing.
func (a *Adapter) DecodeHook(_ context.Context, req *connect.Request[adapterv1.DecodeHookRequest]) (*connect.Response[adapterv1.DecodeHookResponse], error) {
	m := req.Msg
	out := &adapterv1.DecodeHookResponse{}
	emit := func(ev *adapterv1.AgentEvent) {
		ev.Time = m.FiredAt
		out.Events = append(out.Events, ev)
	}
	var p struct {
		Event     string `json:"event"`
		SessionID string `json:"sessionID"`
		Error     *struct {
			Name         string          `json:"name"`
			Message      string          `json:"message"`
			StatusCode   json.RawMessage `json:"statusCode"`
			ResponseBody string          `json:"responseBody"`
			RetryAfterMs int64           `json:"retryAfterMs"`
		} `json:"error"`
	}
	if err := json.Unmarshal(m.Payload, &p); err != nil {
		emit(&adapterv1.AgentEvent{Kind: &adapterv1.AgentEvent_DecodeError{DecodeError: &adapterv1.DecodeError{Error: err.Error()}}})
		return connect.NewResponse(out), nil
	}
	// One session's turn at a time: an event of another session (a `task` subagent's child session) is nothing, and so
	// is one that arrives before the daemon has learned the agent's session id — the poll of opencode.db ends that
	// first turn, late but safely, rather than risking a child's event for the parent's.
	if p.SessionID != "" && p.SessionID != m.SessionId {
		return connect.NewResponse(out), nil
	}
	switch p.Event {
	case "start":
		// OpenCode 2's plugin says a turn began (`session.execution.started`): the agent is WORKING from that moment, not
		// from the next poll, so a prompt asked in the turn's first second finds it working (`holdInput`).
		emit(&adapterv1.AgentEvent{Kind: &adapterv1.AgentEvent_TurnStarted{TurnStarted: &adapterv1.TurnStarted{}}})
	case "idle":
		emit(&adapterv1.AgentEvent{Kind: &adapterv1.AgentEvent_TurnEnded{TurnEnded: &adapterv1.TurnEnded{}}})
	case "permission-ended":
		// A prompt was answered at the terminal (or the model went on): the turn goes on, which clears NEEDS_INPUT.
		emit(&adapterv1.AgentEvent{Kind: &adapterv1.AgentEvent_Activity{Activity: &adapterv1.Activity{Detail: "opencode"}}})
	case "error":
		e := p.Error
		if e == nil {
			e = &struct {
				Name         string          `json:"name"`
				Message      string          `json:"message"`
				StatusCode   json.RawMessage `json:"statusCode"`
				ResponseBody string          `json:"responseBody"`
				RetryAfterMs int64           `json:"retryAfterMs"`
			}{}
		}
		if e.Name == "MessageAbortedError" {
			emit(&adapterv1.AgentEvent{Kind: &adapterv1.AgentEvent_TurnEnded{TurnEnded: &adapterv1.TurnEnded{}}})
			return connect.NewResponse(out), nil
		}
		if hit, ok := ClassifyReplyErrorAfter("hook", e.Name, e.Message, e.ResponseBody, statusCodeOf(e.StatusCode), time.Duration(e.RetryAfterMs)*time.Millisecond); ok {
			emit(&adapterv1.AgentEvent{Kind: &adapterv1.AgentEvent_RateLimited{RateLimited: &adapterv1.RateLimited{
				Message: hit.Message, ResetIn: hit.ResetIn}}})
			return connect.NewResponse(out), nil
		}
		text := firstLine(e.Message)
		if text == "" {
			text = firstLine(e.Name)
		}
		if text == "" {
			text = "the model call failed"
		}
		emit(&adapterv1.AgentEvent{Kind: &adapterv1.AgentEvent_TurnFailed{TurnFailed: &adapterv1.TurnFailed{Error: text}}})
	}
	return connect.NewResponse(out), nil
}

// DescribeModel returns empty: OpenCode model IDs do not encode effort.
func (a *Adapter) DescribeModel(context.Context, *connect.Request[adapterv1.DescribeModelRequest]) (*connect.Response[adapterv1.DescribeModelResponse], error) {
	return connect.NewResponse(&adapterv1.DescribeModelResponse{}), nil
}

// ── models ──

// ModelCost is a model's token pricing from `opencode models --verbose`.
type ModelCost struct {
	Input  *float64   `json:"input"`
	Output *float64   `json:"output"`
	Cache  ModelCache `json:"cache"`
}

type ModelCache struct {
	Read  *float64 `json:"read"`
	Write *float64 `json:"write"`
}

// ModelCaps is a model's capabilities from `opencode models --verbose`.
type ModelCaps struct {
	ToolCall *bool `json:"toolcall"`
	// Input is what the model takes (`capabilities.input.image` on OpenCode 1's verbose listing); nil when unstated.
	Input *ModelInputCaps `json:"input"`
}

// ModelInputCaps says which inputs a model takes beyond text: Image is nil when the listing doesn't state it.
type ModelInputCaps struct {
	Image *bool `json:"image"`
}

// ModelInfo is one entry parsed from `opencode models --verbose`.
type ModelLimits struct {
	Context int `json:"context"`
	Input   int `json:"input"`
	Output  int `json:"output"`
}

type ModelInfo struct {
	ID           string         `json:"id"`
	ProviderID   string         `json:"providerID"`
	Status       string         `json:"status"`
	ReleaseDate  string         `json:"release_date"`
	Cost         ModelCost      `json:"cost"`
	Capabilities ModelCaps      `json:"capabilities"`
	Variants     map[string]any `json:"variants"`
	Limit        ModelLimits    `json:"limit"`
	Family       string         `json:"family"`
}

var modelHeaderRE = regexp.MustCompile(`(?m)^([A-Za-z0-9_.-]+/[A-Za-z0-9_.:@/-]+)[ \t]*\r?$`)

// ParseModels parses `opencode models --verbose` output: each `provider/model` line followed by its JSON object.
func ParseModels(text string) map[string]ModelInfo {
	models := map[string]ModelInfo{}
	pos := 0
	for _, idx := range modelHeaderRE.FindAllStringSubmatchIndex(text, -1) {
		if idx[0] < pos {
			continue
		}
		name := text[idx[2]:idx[3]]
		tail := text[idx[1]:]
		trimmed := strings.TrimLeft(tail, " \t\r\n")
		ws := len(tail) - len(trimmed)
		dec := json.NewDecoder(strings.NewReader(trimmed))
		var info ModelInfo
		if err := dec.Decode(&info); err != nil {
			models[name] = ModelInfo{}
			continue
		}
		pos = idx[1] + ws + int(dec.InputOffset())
		models[name] = info
	}
	return models
}

// FreeModels returns OpenCode's own active, zero-cost, tool-calling `opencode/*` models, newest first.
func FreeModels(listing map[string]ModelInfo) []string {
	type cand struct {
		date  string
		model string
	}
	var found []cand
	for model, info := range listing {
		if !strings.HasPrefix(model, "opencode/") {
			continue
		}
		if info.Cost.Input == nil || *info.Cost.Input != 0 || info.Cost.Output == nil || *info.Cost.Output != 0 {
			continue
		}
		if info.Status != "" && info.Status != "active" {
			continue
		}
		if info.Capabilities.ToolCall != nil && !*info.Capabilities.ToolCall {
			continue
		}
		found = append(found, cand{date: info.ReleaseDate, model: model})
	}
	sort.Slice(found, func(i, j int) bool {
		if found[i].date != found[j].date {
			return found[i].date > found[j].date
		}
		return found[i].model > found[j].model
	})
	out := make([]string, len(found))
	for i, c := range found {
		out[i] = c.model
	}
	return out
}

// Cost classes of a model in OpenCode's own listing (`opencode models --verbose`, the cost fields).
const (
	// CostPaid: both token prices are listed and one is above zero.
	CostPaid = "paid"
	// CostZero: both token prices are listed and are zero, whatever the provider, status or tool support.
	CostZero = "zero"
)

// CostClasses classes every model of the listing by the cost OpenCode itself reports: CostZero or CostPaid. A model
// with a missing or unreadable cost (or one that is not listed) is left out: its cost is unknown.
func CostClasses(listing map[string]ModelInfo) map[string]string {
	out := make(map[string]string, len(listing))
	for model, info := range listing {
		in, o := info.Cost.Input, info.Cost.Output
		switch {
		case in == nil || o == nil:
		case *in == 0 && *o == 0:
			out[model] = CostZero
		default:
			out[model] = CostPaid
		}
	}
	return out
}

// Listing returns OpenCode's model listing (the cached one while it is fresh).
func (a *Adapter) Listing(ctx context.Context, bin string, env map[string]string) (map[string]ModelInfo, error) {
	return a.listModels(ctx, bin, env)
}

// ExpandChain expands any `free` family entry in `chain` to OpenCode's free models (newest first), deduplicating.
func (a *Adapter) ExpandChain(ctx context.Context, bin string, env map[string]string, chain []string) ([]string, error) {
	needListing := false
	for _, item := range chain {
		if item == FreeFamily {
			needListing = true
			break
		}
	}
	var free []string
	var listErr error
	if needListing {
		if listing, err := a.listModels(ctx, bin, env); err == nil {
			free = FreeModels(listing)
		} else {
			listErr = err
		}
	}
	var out []string
	seen := map[string]bool{}
	for _, item := range chain {
		var cands []string
		if item == FreeFamily {
			cands = free
		} else {
			cands = []string{item}
		}
		for _, m := range cands {
			if m == "" || seen[m] {
				continue
			}
			seen[m] = true
			out = append(out, m)
		}
	}
	if len(out) == 0 {
		if listErr != nil {
			return nil, fmt.Errorf("listing opencode models: %w", listErr)
		}
		return nil, errors.New("OpenCode lists no free model (`opencode models opencode`)")
	}
	return out, nil
}

// ListedFreeModels returns OpenCode's active zero-cost tool-calling `opencode/*` models, newest first (from the
// cached listing unless fresh is true). Returns nil, nil when !fresh and no cached listing exists yet.
func (a *Adapter) ListedFreeModels(ctx context.Context, bin string, env map[string]string, fresh bool) ([]string, error) {
	if bin == "" {
		bin = "opencode"
	}
	if !fresh {
		cacheFile := a.modelsCachePath(bin, env)
		if cacheFile == "" {
			return nil, nil
		}
		b, err := os.ReadFile(cacheFile)
		if err != nil {
			return nil, nil
		}
		var cached map[string]ModelInfo
		if json.Unmarshal(b, &cached) != nil || len(cached) == 0 {
			return nil, nil
		}
		return FreeModels(cached), nil
	}
	models, err := a.listModelsDirect(ctx, bin, env, true)
	if err != nil {
		return nil, err
	}
	return FreeModels(models), nil
}

func (a *Adapter) listModels(ctx context.Context, bin string, env map[string]string) (map[string]ModelInfo, error) {
	return a.listModelsDirect(ctx, bin, env, false)
}

func (a *Adapter) listModelsDirect(ctx context.Context, bin string, env map[string]string, force bool) (map[string]ModelInfo, error) {
	if bin == "" {
		bin = "opencode"
	}
	if a.ListModels != nil {
		raw, err := a.ListModels(ctx, bin, env)
		if err != nil {
			return nil, err
		}
		return ParseModels(raw), nil
	}
	line := a.LineOf(ctx, bin, env) // before the cache path: the cache is kept per line
	cacheFile := a.modelsCachePath(bin, env)
	if !force && cacheFile != "" {
		if st, err := os.Stat(cacheFile); err == nil && time.Since(st.ModTime()) < modelsCacheTTL {
			if b, err := os.ReadFile(cacheFile); err == nil {
				var cached map[string]ModelInfo
				if json.Unmarshal(b, &cached) == nil && len(cached) > 0 {
					return cached, nil
				}
			}
		}
	}
	// A probe: it can't open a login (internal/probe).
	var models map[string]ModelInfo
	settled := true // V1's listing has one answer; V2's may be cut at its timeout, and that result is not cached
	var err error
	if line == LineV2 {
		models, settled, err = a.listModelsV2(ctx, bin, env)
	} else {
		var out []byte
		out, err = probe.Run(ctx, probe.Spec{Bin: bin, Args: []string{"models", "--verbose"}, Env: mapToEnv(env), Dir: a.ProbeDir, Timeout: 60 * time.Second})
		if err == nil {
			models = ParseModels(string(out))
		}
	}
	if err == nil && len(models) > 0 {
		if cacheFile != "" && settled {
			if b, merr := json.Marshal(models); merr == nil {
				_ = os.MkdirAll(filepath.Dir(cacheFile), 0o700)
				_ = fsutil.WriteAtomic(cacheFile, b, 0o600)
			}
		}
		return models, nil
	}
	if !force && cacheFile != "" {
		if b, rerr := os.ReadFile(cacheFile); rerr == nil {
			var cached map[string]ModelInfo
			if json.Unmarshal(b, &cached) == nil && len(cached) > 0 {
				return cached, nil
			}
		}
	}
	if err != nil {
		return nil, err
	}
	return nil, errors.New("`opencode models` returned no models")
}

func (a *Adapter) modelsCachePath(bin string, env map[string]string) string {
	base := env["XDG_CACHE_HOME"]
	if base == "" {
		home := env["HOME"]
		if home == "" {
			home = a.userHome()
		}
		if home != "" {
			base = filepath.Join(home, ".cache")
		}
	}
	if base == "" {
		return ""
	}
	key := bin
	if account := env["AGENT_MESH_ACCOUNT"]; account != "" {
		key += "\x00" + account // an added account's own login or Go key may list other models: its own listing
	}
	if a.knownLine(bin, env) == LineV2 {
		key += "#v2s" // another listing (the server's catalog), kept apart from V1's; settled (the warm-up answers differ)
	}
	sum := sha256.Sum256([]byte(key))
	return filepath.Join(base, "agent-mesh", "opencode-models-"+hex.EncodeToString(sum[:6])+".json")
}

func mapToEnv(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+m[k])
	}
	return out
}

// ── launch config ──

// AgentName returns the deterministic OpenCode agent name for (model, effort), matching `bin/mesh`'s
// `opencode_agent` so reopening `-s <session>` with another model or effort uses a distinct agent and `-m` holds.
func AgentName(model, effort string) string {
	u := uuid.NewSHA1(uuid.NameSpaceURL, []byte(model+"|"+effort))
	return "mesh-" + hex.EncodeToString(u[:])[:6]
}

// PlanAgentName is the agent name of a worker in its plan phase: the same deterministic naming under a prefix of its
// own, so a plan launch never reuses the agent a session's last message ran on (the built-in `plan` agent keeps a
// session's stored model, so `-m` does not hold under its name), and a re-plan or a quota switch holds the model.
func PlanAgentName(model, effort string) string {
	u := uuid.NewSHA1(uuid.NameSpaceURL, []byte("plan|"+model+"|"+effort))
	return "mesh-plan-" + hex.EncodeToString(u[:])[:6]
}

// canonicalEfforts are the effort names a model may be switched between (the daemon's settings.Efforts): the
// fallback alias levels when the model's own listing is unavailable at launch.
var canonicalEfforts = []string{"low", "medium", "high", "xhigh", "max"}

// agentAliasLevels are the efforts a resumed session may carry this model's name at: the levels the model's
// listing offers, or every canonical level when no listing answered, plus the launch effort itself.
func agentAliasLevels(offered map[string]any, effort string) []string {
	seen := map[string]bool{}
	var levels []string
	add := func(level string) {
		if level != "" && !seen[level] {
			seen[level] = true
			levels = append(levels, level)
		}
	}
	for _, level := range canonicalEfforts {
		if _, ok := offered[level]; ok || offered == nil {
			add(level)
		}
	}
	extra := make([]string, 0, len(offered))
	for level := range offered {
		if !seen[level] {
			extra = append(extra, level)
		}
	}
	sort.Strings(extra)
	for _, level := range extra {
		add(level)
	}
	add(effort)
	return levels
}

// aliasAgentsTo adds, for every level, the exec and plan agent names of (model, level) that agents does not
// already hold, each a copy of base with variant set or dropped by level when offered says the model offers it
// (nil: no variant). A resumed session keeps the name it stored, which an effort switch (`mesh switch
// --effort`) changed under it: defining every name the session can carry means that stored name always resolves
// in a relaunched process, before the plugin has switched it to the launch name.
func aliasAgentsTo(agents map[string]any, base map[string]any, model string, levels []string, offered map[string]any) {
	for _, level := range levels {
		for _, name := range []string{AgentName(model, level), PlanAgentName(model, level)} {
			if _, ok := agents[name]; ok {
				continue
			}
			alias := make(map[string]any, len(base))
			for k, v := range base {
				alias[k] = v
			}
			if _, has := offered[level]; has {
				alias["variant"] = level
			} else {
				delete(alias, "variant")
			}
			agents[name] = alias
		}
	}
}

type orderedKV struct {
	key string
	val string
}

// marshalOrderedStringMap encodes key-value pairs in exact slice order, because OpenCode evaluates `edit`
// permission patterns last-match-wins and a standard Go map marshals keys alphabetically.
func marshalOrderedStringMap(pairs []orderedKV) ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, p := range pairs {
		if i > 0 {
			b.WriteByte(',')
		}
		kb, err := json.Marshal(p.key)
		if err != nil {
			return nil, err
		}
		vb, err := json.Marshal(p.val)
		if err != nil {
			return nil, err
		}
		b.Write(kb)
		b.WriteByte(':')
		b.Write(vb)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// toolchainDirs are what an agent that runs a repo's tests reads outside its worktree: the Go and build tools the
// daemon's own install uses (`daemon/CLAUDE.md`, "Toolchain"), the Go caches, and the scratch dirs tests write to.
// Relative ones are under the agent's HOME.
var toolchainDirs = []string{".local/go", "go", ".cache/go-build", ".local/opt", "/usr/local/go", "/usr/lib/go", "/tmp", "/var/tmp"}

// externalPermission is the config's `permission` for what is outside an agent's worktree. OpenCode's dialog for
// "Access external directory" (the default is ask) is never answered in a mesh: the agent hangs there until its
// ask times out. So everything outside is denied, which gives the agent a refusal it carries on from, except what
// it needs: the installed share folder (the protocol and skills its first doorbell names; read only, its edits are
// denied), the run's folder (`$AGENT_MESH_RUN_DIR`: plans and reports) and the toolchain dirs above (edits denied
// there too, except in the scratch dirs: an agent that may edit is not let overwrite a tool). Not the repo's main
// checkout: its untracked files are the user's. OpenCode evaluates the patterns last match wins, so `*` comes
// first and the allows after it, in the order written here. Always set: the deny holds when the daemon has no
// share path.
//
// A worker or a planner also reads the repo's main checkout (`allowRepo`, the run's repo): its worktree is a copy
// of it, and reading the checkout is how a Claude planner reads the user's untracked work and the docs beside its
// worktree. Its edits stay denied there, as the share's do.
func (a *Adapter) externalPermission(env map[string]string, cwd, repo string, allowRepo bool) (map[string]any, error) {
	share := ""
	if s := env["AGENT_MESH_SHARE"]; filepath.IsAbs(s) {
		share = filepath.ToSlash(filepath.Clean(s))
	}
	home := env["HOME"]
	if home == "" {
		home = a.userHome()
	}
	var dirs, tools []string // tools: the dirs whose files are not the agent's to edit
	add := func(d string) bool {
		d = filepath.ToSlash(filepath.Clean(d))
		if filepath.IsAbs(d) {
			dirs = append(dirs, d)
		}
		return filepath.IsAbs(d)
	}
	if share != "" {
		add(share)
	}
	if rd := env["AGENT_MESH_RUN_DIR"]; rd != "" {
		add(rd)
	}
	// A TMPDIR other than /tmp is where the agent's tools write too.
	if t := env["TMPDIR"]; filepath.IsAbs(t) && filepath.Clean(t) != "/" && filepath.Clean(t) != filepath.Clean(home) {
		add(t)
	}
	// The project's extra write folders (`AGENT_MESH_WRITE_DIRS`, from `projects.write_dirs`): the data folders
	// beside a worker's worktree, editable like TMPDIR (the daemon sets it only for an agent that may edit).
	for _, d := range strings.Split(env["AGENT_MESH_WRITE_DIRS"], string(os.PathListSeparator)) {
		if d != "" {
			add(d)
		}
	}
	for _, d := range toolchainDirs {
		if !filepath.IsAbs(d) {
			if home == "" {
				continue
			}
			d = filepath.Join(home, d)
		}
		if add(d) && d != "/tmp" && d != "/var/tmp" {
			tools = append(tools, filepath.ToSlash(filepath.Clean(d)))
		}
	}
	if allowRepo && filepath.IsAbs(repo) && filepath.Clean(repo) != filepath.Clean(cwd) {
		if add(repo) {
			tools = append(tools, filepath.ToSlash(filepath.Clean(repo)))
		}
	}
	pairs := []orderedKV{{key: "*", val: "deny"}}
	for _, d := range dirs {
		// The bare directory too: a pattern `d/*` does not match `d` itself.
		pairs = append(pairs, orderedKV{key: d, val: "allow"}, orderedKV{key: d + "/*", val: "allow"}, orderedKV{key: d + "/**", val: "allow"})
	}
	raw, err := marshalOrderedStringMap(pairs)
	if err != nil {
		return nil, err
	}
	perm := map[string]any{"external_directory": json.RawMessage(raw)}
	noEdit := map[string]string{}
	if share != "" {
		tools = append(tools, share)
	}
	for _, d := range tools {
		noEdit[d+"/*"], noEdit[d+"/**"] = "deny", "deny"
		// OpenCode matches an edit's pattern as the path relative to the worktree (`../../x` for a file outside
		// it), never absolute: the absolute rule above is for a tool that is given an absolute path.
		if rel, ok := relFrom(cwd, d); ok {
			noEdit[rel+"/*"], noEdit[rel+"/**"] = "deny", "deny"
		}
	}
	if len(noEdit) > 0 {
		perm["edit"] = noEdit
	}
	return perm, nil
}

// denyReadPaths adds `read` deny rules for paths (absolute and, when inside/relative to cwd, relative to the worktree).
func denyReadPaths(perm map[string]any, cwd string, paths ...string) {
	if len(paths) == 0 {
		return
	}
	read, _ := perm["read"].(map[string]string)
	if read == nil {
		read = map[string]string{}
	}
	for _, p := range paths {
		if p == "" {
			continue
		}
		read[p], read[p+"/**"] = "deny", "deny"
		if rel, ok := relFrom(cwd, p); ok {
			read[rel], read[rel+"/**"] = "deny", "deny"
		}
	}
	perm["read"] = read
}

// procedureReadPaths are the protocol paths an OpenCode root must read via `mesh protocol <part>` rather than directly,
// matching Claude's ProcedureReadRules.
func procedureReadPaths(share string) []string {
	if !filepath.IsAbs(share) {
		return nil
	}
	path := filepath.Join(share, "protocol", "ORCHESTRATE.md")
	out := []string{path}
	if real, err := filepath.EvalSymlinks(path); err == nil && real != "" && real != path {
		out = append(out, real)
	}
	return out
}

// denySecretPaths adds the daemon's secret paths (adapter.SecretPaths) to the `read` and `edit` permissions of every
// agent: the key of the stored secrets, the scratch folders of brokered runs and the host links. A rule has no `*`
// allow before it (OpenCode takes the last match, and a `*` allow would lift its own default of denying `.env`), and
// each path is spelled absolute and, for an edit, relative to the worktree, which is how OpenCode matches one. The
// external-directory rule already refuses these paths outside the worktree: this one holds if that is ever relaxed.
func denySecretPaths(perm map[string]any, cwd string, env map[string]string) {
	paths := adapter.SecretPaths(env)
	if len(paths) == 0 {
		return
	}
	denyReadPaths(perm, cwd, paths...)
	edit, _ := perm["edit"].(map[string]string)
	if edit == nil {
		edit = map[string]string{}
	}
	for _, p := range paths {
		edit[p], edit[p+"/**"] = "deny", "deny"
		if rel, ok := relFrom(cwd, p); ok {
			edit[rel], edit[rel+"/**"] = "deny", "deny"
		}
	}
	// Every agent's token (agents/<id>/token): OpenCode's `*` matches it, and the folder's other files (this agent's
	// own OpenCode config among them) stay readable.
	for _, g := range adapter.SecretGlobs(env) {
		denyReadPaths(perm, cwd, g)
		edit[g] = "deny"
		if rel, ok := relFrom(cwd, g); ok {
			edit[rel] = "deny"
		}
	}
	perm["edit"] = edit
}

// relFrom is d as OpenCode writes a path in an edit's permission pattern: relative to the worktree (cwd).
func relFrom(cwd, d string) (string, bool) {
	if cwd == "" || d == "" {
		return "", false
	}
	rel, err := filepath.Rel(resolvePathIncludingMissing(cwd), resolvePathIncludingMissing(d))
	if err != nil {
		return "", false
	}
	return filepath.ToSlash(rel), true
}

// readOnlyBash is what a read-only or planning agent may run in bash, as OpenCode patterns (last match wins, so
// `*` denies first, the allows follow and the denies of the dangerous forms of those come last). browser adds the
// browser tools: it is set only when the launch carries the `browse` MCP server (a courier, a researcher on
// `--chrome`), so an asker, reviewer or planner reading untrusted code has no way to drive the user's browser.
// OpenCode 1.19.6
// splits a command line into its simple commands (`&&`, `;`, `|`, `$( )`, backticks, subshells, `<( )`) and asks
// for each one alone, with the command's own text (the whole text, redirect included, when it is redirected): a
// command that matches no allow is denied, so `ls; rm x` is refused at `rm x`. A trailing ` *` also matches the
// command with no arguments. What it can't see: a bare redirect (`> file`, no command) is no command, so it
// is not asked for at all: `share/opencode/readonly-guard.js`, a plugin the launch loads (PlanLaunch), refuses
// a bash command with a `>` before it runs.
//
// Not listed on purpose: `sed` (`w` and `e` write and run inside the script), `xargs`, `env`, `sh`, `rm`, `mv`,
// `cp`, `tee`, `git -C`, `git branch` that is not a `--list`, `git fetch`, and a command with a leading
// `VAR=value` (its text starts with the variable, which no allow matches).
//
// Allowed on purpose, and not a fence: the test runners (`go test`, `pnpm test`, `uvx pytest`) run the worktree's own
// code, a PR head's included, as the user (SECURITY.md, "What the guards promise"). awk's program files are not.
func readOnlyBash(browser bool) []orderedKV {
	var p []orderedKV
	add := func(act string, pats ...string) {
		for _, x := range pats {
			p = append(p, orderedKV{key: x, val: act})
		}
	}
	add("deny", "*")
	var git []string
	for _, sub := range []string{"status", "diff", "show", "log", "rev-parse", "ls-files", "ls-tree", "cat-file", "merge-base",
		"blame", "grep", "show-ref", "shortlog", "describe", "branch --list", "branch --show-current", "branch -a",
		"branch -r", "branch -vv", "worktree list"} {
		git = append(git, "git "+sub+" *", "git --no-pager "+sub+" *")
	}
	add("allow", git...)
	add("allow", "gh pr view *", "gh pr diff *", "gh pr checks *", "gh pr list *", "gh issue view *", "gh issue list *", "gh repo view *", "gh release list *", "gh release view *", "gh search *")
	add("allow", "ls *", "cat *", "head *", "tail *", "wc *", "grep *", "rg *", "find *", "jq *", "awk *", "cut *", "tr *",
		"sort *", "diff *", "echo *", "printf *", "pwd", "stat *", "file *", "which *", "basename *", "dirname *",
		"realpath *", "test *", "[ *")
	add("allow", "go test *", "go vet *", "go build -o /tmp/*", "go env *", "gofmt -l *", "gofmt -d *", "buf lint *",
		"buf breaking *", "pnpm typecheck *", "pnpm test *", "pnpm run typecheck *", "pnpm run test *", "uvx pytest *",
		"mesh *")
	if browser {
		// The browser tools: the agent already has these same tools in its browse MCP server, so this is no wider
		// than the server it was started with (the daemon gives a browser-driving read-only agent that server with
		// the `execute` tool too, `browse mcp --tools all`). Not `browse settings` (it changes the user's own browser
		// setup) nor the setup commands (install, update, pair, …), which stay denied by the leading `*`.
		add("allow", "browse status *", "browse tabs *", "browse handoff *", "browse demonstrate *", "browse navigate *",
			"browse snapshot *", "browse click *", "browse fill *", "browse type *", "browse press *", "browse select *",
			"browse hover *", "browse drag *", "browse scroll *", "browse eval *", "browse wait_for *", "browse dialog *",
			"browse upload *", "browse emulate *", "browse webmcp *", "browse screenshot *", "browse screenshot_diff *",
			"browse network *", "browse console *", "browse recording *", "browse execute *")
	}
	// The dangerous forms of what is allowed. A `>` is a redirect (or an awk print to a file): `2>&1` goes too.
	add("deny", "*>*", "*-exec*", "*toolexec*", "*--output*",
		"find *-delete*", "find *-ok*", "find *-fprint*", "find *-fls*",
		"awk *system*", "awk *getline*", "awk *|*", "awk *-i *", "awk *-l *",
		// A program awk reads from a file (a PR head's `x.awk`) or includes runs what the command line doesn't show.
		// Long options by their shortest unique prefix (gawk takes `--fil=x` for `--file`), and `-W file=x`. Not caught: a
		// bundle of short options that ends in one of them (`-Pf x.awk`).
		"awk -f*", "awk * -f*", "awk --fil*", "awk * --fil*", "awk -E*", "awk * -E*", "awk --ex*", "awk * --ex*",
		"awk -i*", "awk * -i*", "awk --inc*", "awk * --inc*", "awk -l*", "awk * -l*", "awk --lo*", "awk * --lo*",
		"awk -W*", "awk * -W*", "awk *@include*", "awk *@load*",
		"sort *-o*", "sort *--compress-program*",
		"rg *--pre=*", "rg *--pre *", "rg *--hostname-bin*",
		"git grep*-O*", "git grep*--open-files-in-pager*",
		"git branch*-d*", "git branch*-D*", "git branch*-m*", "git branch*-M*", "git branch*-c*", "git branch*-C*",
		"git branch*-f*", "git branch*-u*", "git branch*-t*", "git branch*--edit*",
		"go test*-o *", "go test*-o=*", "go test*-c", "go test*-c *", "go test*profile*", "go test*-trace*",
		"go test*-outputdir*", "go test*-fuzz*", "go vet*-vettool*", "go env*-w*", "go env*-u*", "go build*/../*",
		"gofmt*-w*",
		"*cli-files*") // writes the user's own CLI folders (mesh refuses it to an agent too)
	return p
}

// hasBrowserServer is whether the launch's added MCP servers include the `browse` browser server (the daemon injects
// it for the agents that drive the user's browser: a courier, or a researcher on `--chrome`). Only then may the shell
// run the browser tools: no wider than the server the agent already has.
func hasBrowserServer(raw []byte) bool {
	var entries map[string]json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &entries) != nil {
		return false
	}
	_, ok := entries["browse"]
	return ok
}

// PermissionJSON builds `OPENCODE_PERMISSION` for a read-only or planning agent. Edits: denied everywhere (`*`)
// but the run folder's `reports/` (and `plans/` for a planner); and the main checkout, denied after. Each folder
// is allowed and denied twice: as a path relative to the worktree, which OpenCode 1.x matches, and by its
// absolute path (the cleaned one and the symlink-resolved one), which OpenCode 2.x matches for a file outside
// the project, so the relative rule alone left the leading `*` deny winning there. Bash: only the read-only
// commands of readOnlyBash (with the browser tools when the launch carries the browse server), then the publish
// commands denied.
func PermissionJSON(cwd, repo, runDir string, planner, browser bool) (string, error) {
	editPairs := []orderedKV{{key: "*", val: "deny"}}
	// absForms is a folder's absolute patterns: the cleaned path and, when it differs, the symlink-resolved one
	// (a state dir under a symlinked home reaches OpenCode by either spelling).
	absForms := func(p string) []string {
		if !filepath.IsAbs(p) {
			return nil
		}
		clean := filepath.ToSlash(filepath.Clean(p))
		forms := []string{clean}
		if resolved := filepath.ToSlash(resolvePathIncludingMissing(p)); resolved != clean {
			forms = append(forms, resolved)
		}
		return forms
	}
	if rel, ok := relFrom(cwd, runDir); ok && filepath.IsAbs(runDir) {
		editPairs = append(editPairs, orderedKV{key: rel + "/reports/*", val: "allow"})
		if planner {
			editPairs = append(editPairs, orderedKV{key: rel + "/plans/*", val: "allow"})
		}
	}
	for _, base := range absForms(runDir) {
		editPairs = append(editPairs, orderedKV{key: base + "/reports/*", val: "allow"})
		if planner {
			editPairs = append(editPairs, orderedKV{key: base + "/plans/*", val: "allow"})
		}
	}
	if rel, ok := relFrom(cwd, repo); ok && rel != "." {
		editPairs = append(editPairs, orderedKV{key: rel + "/*", val: "deny"})
	}
	for _, base := range absForms(repo) {
		editPairs = append(editPairs, orderedKV{key: base + "/*", val: "deny"})
	}
	editRaw, err := marshalOrderedStringMap(editPairs)
	if err != nil {
		return "", err
	}
	bashPairs := append([]orderedKV(nil), readOnlyBash(browser)...)
	for _, cmd := range publishCommands {
		bashPairs = append(bashPairs, orderedKV{key: cmd + "*", val: "deny"})
	}
	bashRaw, err := marshalOrderedStringMap(bashPairs)
	if err != nil {
		return "", err
	}
	b, err := json.Marshal(struct {
		Edit json.RawMessage `json:"edit"`
		Bash json.RawMessage `json:"bash"`
	}{editRaw, bashRaw})
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// mcpServers reads a launch's MCP file (the daemon's `{"mcpServers": …}`, Claude's shape) and translates it into
// OpenCode 1.19.6's `mcp` map: `{"type": "local", "command": [...], "environment": {...}, "enabled": true}` from a
// command and its args, `{"type": "remote", "url": …, "headers": {...}, "enabled": true}` from a url. A server with
// neither is left out; the file is the daemon's own (mode 0600, since a server's config may carry secrets), so an
// unreadable one is a bug, not a user's input. `${VAR}` and `${VAR:-default}` are expanded from the launch's env, as
// Claude Code does for its own config: OpenCode substitutes only `{env:VAR}`, so a `${…}` would reach it literally.
type claudeServer struct {
	Command string            `json:"command"`
	Args    []string          `json:"args"`
	Env     map[string]string `json:"env"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
}

type claudeDoc struct {
	McpServers map[string]claudeServer `json:"mcpServers"`
}

func translateClaudeDoc(doc claudeDoc, env map[string]string) map[string]any {
	expand := func(v string) string { return expandEnv(v, env) }
	out := map[string]any{}
	for name, s := range doc.McpServers {
		switch {
		case s.URL != "":
			server := map[string]any{"type": "remote", "url": expand(s.URL), "enabled": true}
			if len(s.Headers) > 0 {
				headers := make(map[string]string, len(s.Headers))
				for k, v := range s.Headers {
					headers[k] = expand(v)
				}
				server["headers"] = headers
			}
			out[name] = server
		case s.Command != "":
			command := make([]string, 0, len(s.Args)+1)
			command = append(command, expand(s.Command))
			for _, a := range s.Args {
				command = append(command, expand(a))
			}
			server := map[string]any{"type": "local", "command": command, "enabled": true}
			if len(s.Env) > 0 {
				vars := make(map[string]string, len(s.Env))
				for k, v := range s.Env {
					vars[k] = expand(v)
				}
				server["environment"] = vars
			}
			out[name] = server
		}
	}
	return out
}

func mcpServers(path string, env map[string]string) (map[string]any, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var doc claudeDoc
	if err := json.Unmarshal(b, &doc); err != nil {
		return nil, err
	}
	return translateClaudeDoc(doc, env), nil
}

// addedMCPServers parses the daemon's `added_mcp_servers` (a JSON object of Claude-shape entries, such as the
// `browse` server for `--chrome`) into OpenCode 1.x's `mcp` map. They join after the policy's disable loop, so
// the policy never disables them, and they apply under `inherit` too.
func addedMCPServers(added []byte, env map[string]string) (map[string]any, error) {
	if len(added) == 0 {
		return nil, nil
	}
	var entries map[string]claudeServer
	if err := json.Unmarshal(added, &entries); err != nil {
		return nil, err
	}
	return translateClaudeDoc(claudeDoc{McpServers: entries}, env), nil
}

// envRef is `${NAME}` or `${NAME:-default}`: Claude Code's substitution in an MCP server's config.
var envRef = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)(?::-([^}]*))?\}`)

// expandEnv substitutes each `${NAME}` with the launch environment's value (empty when unset, as Claude does) and
// `${NAME:-default}` with the default when the value is unset or empty.
func expandEnv(s string, env map[string]string) string {
	return envRef.ReplaceAllStringFunc(s, func(m string) string {
		parts := envRef.FindStringSubmatch(m)
		v, ok := env[parts[1]]
		if (!ok || v == "") && parts[2] != "" {
			return parts[2]
		}
		return v
	})
}

// accountProviderAlias is the provider an added OpenCode Go account's key runs a launch on: the canonical Go
// provider's definition under a name of the launch's own. A stored credential outranks a config key of the canonical
// provider (checked live on 2.5.1: a bogus `settings.apiKey` there still sent `Invalid credential` from the stored
// key), so the key goes on a provider of its own. Sessions, cost and the database stay shared; a model ref the
// launch records under the alias is read back as `opencode-go/<id>` (`CanonicalModelRef`).
const accountProviderAlias = "mesh-opencode-go"

// ZenAccountProviderAlias is the same device for an added account's Zen free models (`opencode/*-free`): the
// canonical Zen provider under a name of the launch's own, carrying the account's key, so the free model's quota
// is spent on the picked account — never silently on the default login's stored credential, which outranks a
// config key on the canonical provider. Checked live on 2.5.1 (direct `opencode run`, isolated HOMEs), with the
// exact launch-config shape written here (canonical + settings + declared models, no `npm`/`api` override — V2
// inherits the canonical provider's definition for an alias): the alias with the account's key file answered at
// cost 0 and used tools, and the same config with a bogus key file failed
// 401, so the key is really the one sent. A paid Zen model keeps its canonical ref: an added Go key is not a Zen
// workspace credential for those.
const ZenAccountProviderAlias = "mesh-opencode-zen"

// accountKeyEnvVar carries the added account's key file path to this adapter, never the key. It is removed from the
// launch's environment, and the config references the file (`{file:…}`), so no child of the CLI (the agent's own
// shell included) holds the key.
const accountKeyEnvVar = "AGENT_MESH_OPENCODE_KEY_FILE"

// goProviderAPI is OpenCode Go's inference endpoint, as models.dev lists the provider.
const goProviderAPI = "https://opencode.ai/inference/go/openai/v1"

// zenFreeModel reports whether `model` is a Zen free model: an `opencode/<id>` ref whose id ends `-free`, or one
// the listing prices at zero (`FreeModels`' rule). The suffix alone reads most: a listing miss must not leave a
// `-free` model unbound.
func zenFreeModel(model string, listing map[string]ModelInfo) bool {
	if !strings.HasPrefix(model, "opencode/") {
		return false
	}
	if strings.HasSuffix(model, "-free") {
		return true
	}
	info, ok := listing[model]
	return ok && info.Cost.Input != nil && *info.Cost.Input == 0 && info.Cost.Output != nil && *info.Cost.Output == 0
}

// boundModelRef rewrites a ref to the launch's account provider when the launch carries an added account's key:
// a Go model always, a Zen free one (`zenFree`, from the listing) as well. Every other model keeps its ref.
func boundModelRef(model, keyFile string, zenFree bool) string {
	if keyFile == "" {
		return model
	}
	if strings.HasPrefix(model, "opencode-go/") {
		return accountProviderAlias + "/" + strings.TrimPrefix(model, "opencode-go/")
	}
	if zenFree && strings.HasPrefix(model, "opencode/") {
		return ZenAccountProviderAlias + "/" + strings.TrimPrefix(model, "opencode/")
	}
	return model
}

// accountZenFree is zenFreeModel with the listing read when the suffix alone does not say: a launch deciding
// whether its Zen model is bound to the picked account. The listing is read only for an added-account launch
// (accountKey set) on a non-`-free` `opencode/…` model — the only case the answer can change the bound ref — and a
// listing failure there is an error, never a silent "not free": an unbound zero-cost model would run on the
// default login while the picked account was charged the hold.
func (a *Adapter) accountZenFree(ctx context.Context, bin string, env map[string]string, model, accountKey string) (bool, error) {
	if accountKey == "" || !strings.HasPrefix(model, "opencode/") || strings.HasSuffix(model, "-free") {
		return zenFreeModel(model, nil), nil
	}
	listing, err := a.listModels(ctx, bin, env)
	if err != nil {
		return false, fmt.Errorf("list models to bind Zen free model %s to its account: %w", model, err)
	}
	return zenFreeModel(model, listing), nil
}

// CanonicalModelRef maps a ref an added account's launch recorded under its own provider back to the canonical
// one (`opencode-go/<id>` or `opencode/<id>`): the model the daemon asked for and the one holds name.
func CanonicalModelRef(ref string) string {
	provider, id, ok := strings.Cut(ref, "/")
	if !ok {
		return ref
	}
	switch provider {
	case accountProviderAlias:
		return "opencode-go/" + id
	case ZenAccountProviderAlias:
		return "opencode/" + id
	}
	return ref
}

// tokenRefs are the refs a model's token rows may carry: its canonical one, and the alias one when a launch on an
// added account recorded it under its own provider ("" when the model never goes through an alias). A Zen ref's
// alias is named for every `opencode/*` model: the lookup asks for both whether or not this launch bound it.
func tokenRefs(model string) (string, string) {
	provider, id, ok := strings.Cut(model, "/")
	if !ok {
		return model, ""
	}
	switch provider {
	case "opencode-go":
		return model, accountProviderAlias + "/" + id
	case "opencode":
		return model, ZenAccountProviderAlias + "/" + id
	}
	return model, ""
}

// zenProviderAPI is Zen's OpenAI-compatible endpoint, as models.dev lists the provider (the V1 alias's base).
const zenProviderAPI = "https://opencode.ai/zen/v1"

// addAccountProvider puts the added account's key in a launch's config: the alias provider for the launch's model
// (Go's, or Zen's for a free model), the canonical provider's definition and models, with the key as its apiKey
// (V2's `settings.apiKey`, V1's `options.apiKey`), given as the config's `{file:…}` reference to the account's key
// file so the key itself never enters the environment. Both lines need the models declared: a provider that only
// names its canonical one does not inherit them. The Zen alias is the probe-proven V2 shape (canonical +
// settings, nothing else: Zen routes each model itself); on V1 it names the OpenAI-compatible package and Zen's
// endpoint, as the Go alias does for Go.
func (a *Adapter) addAccountProvider(ctx context.Context, bin string, env map[string]string, cfg map[string]any, keyFile, model string, v2 bool) {
	alias, canonical, api := accountProviderAlias, "opencode-go", goProviderAPI
	if strings.HasPrefix(model, "opencode/") {
		alias, canonical, api = ZenAccountProviderAlias, "opencode", zenProviderAPI
	}
	providersKey := "provider"
	if v2 {
		providersKey = "providers"
	}
	providers, _ := cfg[providersKey].(map[string]any)
	if providers == nil {
		providers = map[string]any{}
		cfg[providersKey] = providers
	}
	entry, _ := providers[alias].(map[string]any)
	if entry == nil {
		entry = map[string]any{}
		providers[alias] = entry
	}
	keyRef := "{file:" + keyFile + "}"
	if v2 {
		entry["canonical"] = canonical
		entry["settings"] = map[string]any{"apiKey": keyRef}
		if canonical == "opencode-go" {
			// Go's alias carries its endpoint and package beside the canonical name, as it always has.
			entry["npm"] = "@ai-sdk/openai-compatible"
			entry["api"] = api
		}
	} else {
		entry["npm"] = "@ai-sdk/openai-compatible"
		entry["api"] = api
		entry["options"] = map[string]any{"apiKey": keyRef}
	}
	models, _ := entry["models"].(map[string]any)
	if models == nil {
		models = map[string]any{}
		entry["models"] = models
	}
	// A minimal entry is enough (checked live): the launch's own model always, and the rest of the canonical
	// provider's bound models when the listing knows them (every Go model; only the free Zen ones), so the model
	// picker still shows them on this account. A model already declared here keeps its entry: the launch's model is
	// only declared when absent.
	id := strings.TrimPrefix(model, canonical+"/")
	if _, have := models[id]; !have {
		models[id] = map[string]any{"id": id}
	}
	if listing, err := a.listModels(ctx, bin, env); err == nil {
		for ref := range listing {
			provider, mid, ok := strings.Cut(ref, "/")
			if !ok || provider != canonical {
				continue
			}
			if canonical == "opencode" && !zenFreeModel(ref, listing) {
				continue
			}
			if _, have := models[mid]; !have {
				models[mid] = map[string]any{"id": mid}
			}
		}
	}
}

// PlanLaunch builds the OpenCode launch command and per-launch environment (`OPENCODE_CONFIG_CONTENT`,
// `OPENCODE_DISABLE_AUTOUPDATE`, and `OPENCODE_PERMISSION` when read-only or planning).
func (a *Adapter) PlanLaunch(ctx context.Context, req *connect.Request[adapterv1.PlanLaunchRequest]) (*connect.Response[adapterv1.PlanLaunchResponse], error) {
	m := req.Msg
	bin := m.Binary
	if bin == "" {
		bin = "opencode"
	}
	env := map[string]string{}
	for k, v := range m.Env {
		env[k] = v
	}
	// The added account's Go key file is this launch's provider only: its path is taken here and never handed to the
	// CLI's own process environment (nor to the agent's shell), the version and model probes included.
	accountKey := env[accountKeyEnvVar]
	delete(env, accountKeyEnvVar)
	local := takeLocalModel(env, m.Model) // the host's own model server, for this launch's config only
	// A conversation the database no longer has (deleted by hand, or a database replaced) starts fresh instead of
	// failing the reopen: the daemon tells the agent, and attaches its last task (tellContextLost). The plugin
	// reports the new session it starts.
	missing := false
	if m.ResumeSessionId != "" && !m.Standalone {
		if exists, err := SessionExists(a.DBPath(env), m.ResumeSessionId); err == nil && !exists {
			missing = true
			m.ResumeSessionId = ""
		}
	}
	model := m.Model
	if model == FreeFamily {
		expanded, err := a.ExpandChain(ctx, bin, env, []string{FreeFamily})
		if err != nil {
			return nil, err
		}
		model = expanded[0]
	}
	effort := m.Effort
	if effort == "" {
		effort = namedEffort
	}
	agentName := AgentName(model, effort)
	if m.PlanMode {
		// The plan phase runs as the mesh's own plan agent: the built-in `plan` agent stores the session's model, so a
		// re-plan or a switch would run on the old one (`AgentName`'s per-model names exist for that).
		agentName = PlanAgentName(model, effort)
	}
	if a.LineOf(ctx, bin, env) == LineV2 {
		res, err := a.planLaunchV2(ctx, m, bin, env, model, effort, agentName, accountKey, local)
		if res != nil {
			res.Msg.ResumeMissing = missing
		}
		return res, err
	}
	zenFree, err := a.accountZenFree(ctx, bin, env, model, accountKey)
	if err != nil {
		return nil, err
	}
	refModel := boundModelRef(model, accountKey, zenFree)
	agentCfg := map[string]any{
		"mode": "primary",
	}
	var offered map[string]any
	if model != "" {
		agentCfg["model"] = refModel
		if local != nil {
			// Not in the listing: its efforts are the pin's.
			offered = local.variants()
			if _, has := offered[effort]; has && effort != "" {
				agentCfg["variant"] = effort
			}
		} else if effort != "" {
			if listing, err := a.listModels(ctx, bin, env); err == nil {
				if info, ok := listing[model]; ok {
					offered = info.Variants
					if _, has := info.Variants[effort]; has {
						agentCfg["variant"] = effort
					}
				}
			}
		}
	}
	cfg := map[string]any{"agent": map[string]any{agentName: agentCfg}}
	// Workers and planners read the repo's main checkout (their worktree's source, and where the user's untracked
	// work is); its edits stay denied. A read-only role keeps the fence at everything outside.
	perm, err := a.externalPermission(env, m.Cwd, m.Repo, !adapter.Fenced(m.Role))
	if err != nil {
		return nil, err
	}
	// The mesh's skills, per launch (so lean agents don't load the user's own config, while user sessions get the
	// user-invocable skills and commands via install.sh): the share's `skills/` folder is in OpenCode's own SKILL.md
	// format, and an inline source list replaces the user's paths for this launch, which is what a mesh agent wants. The
	// four a root alone uses live in the root-only plugin's folder (RootSkillsDir), which only a root's list holds: a
	// worker, a planner, an asker and a reviewer never list them, lean or not (a plain OpenCode chat started from the
	// app is a root, and a root starts meshes).
	if share := env["AGENT_MESH_SHARE"]; filepath.IsAbs(share) {
		paths := []string{filepath.ToSlash(filepath.Join(share, "skills"))}
		if m.Role == agentmeshv1.AgentRole_AGENT_ROLE_ROOT {
			paths = append(paths, filepath.ToSlash(RootSkillsDir(share)))
		}
		cfg["skills"] = map[string]any{"paths": paths}
	}
	if m.Lean != nil {
		// A lean launch (the daemon's `opencode.*` settings): the skill IDs a role has no use for are hidden too (a
		// deny keeps them out of the listing), and the tools a role doesn't use are off (each schema costs every
		// call). A root keeps `question`: its terminal is the user's (the plugin refuses it only for a worker).
		if len(m.Lean.HiddenSkills) > 0 {
			skill := map[string]string{}
			if have, ok := perm["skill"].(map[string]string); ok {
				for id, v := range have {
					skill[id] = v
				}
			}
			for _, id := range m.Lean.HiddenSkills {
				skill[id] = "deny"
			}
			perm["skill"] = skill
		}
		if len(m.Lean.DenyTools) > 0 {
			tools := map[string]any{}
			for _, name := range m.Lean.DenyTools {
				if name == "question" && m.Role == agentmeshv1.AgentRole_AGENT_ROLE_ROOT {
					continue
				}
				tools[name] = false
			}
			if len(tools) > 0 {
				agentCfg["tools"] = tools
			}
		}
		if m.Lean.Lean {
			cfg["experimental"] = map[string]any{"image_generate": false, "video_generate": false}
		}
	}
	// The MCP servers the daemon chose for this launch (the user's Claude config read through `claude.mcp`,
	// `claude.mcp_keep` and the spawn's names), in OpenCode's own `mcp` shape.
	servers := map[string]any{}
	if m.Lean != nil && m.Lean.McpConfigPath != "" {
		var err error
		servers, err = mcpServers(m.Lean.McpConfigPath, env)
		if err != nil {
			return nil, err
		}
		// The servers the policy left out that the user's own config declares are switched off (the merge is per
		// name: see mcpcut.go). Under `opencode.lean` that config is not loaded at all.
		if !m.Lean.GetLean() {
			for _, name := range a.userMCPNames(env) {
				if _, chosen := servers[name]; !chosen {
					servers[name] = map[string]any{"enabled": false}
				}
			}
		}
	}
	// The daemon's added servers (the `browse` server for `--chrome`) join after the disable loop, so the
	// policy never disables them, and they apply under `inherit` too, where there is no lean file.
	if len(m.AddedMcpServers) > 0 {
		added, err := addedMCPServers(m.AddedMcpServers, env)
		if err != nil {
			return nil, err
		}
		for name, entry := range added {
			servers[name] = entry
		}
	}
	if len(servers) > 0 {
		cfg["mcp"] = servers
	}
	denySecretPaths(perm, m.Cwd, env)
	if m.Role == agentmeshv1.AgentRole_AGENT_ROLE_ROOT {
		denyReadPaths(perm, m.Cwd, procedureReadPaths(env["AGENT_MESH_SHARE"])...)
	}
	// A first web search asks the `websearch` permission in V1 and nobody in a mesh answers a prompt the daemon does
	// not hold, so allow it. The user's own `permission.websearch` (or the project's) wins: the launch's permission
	// map comes in above theirs. V1 has no provider form.
	cfgFiles := a.userMCPFiles(env)
	if !adapter.Fenced(m.Role) {
		cfgFiles = append(cfgFiles, repoMCPFiles(m.Cwd)...)
	}
	if !permissionWebsearchConfigured(cfgFiles) {
		perm["websearch"] = "allow"
	}
	soloLocal := env[adapter.LocalSoloEnv] == "1"
	delete(env, adapter.LocalSoloEnv)
	if soloLocal {
		// A 1-slot local engine serves one conversation at a time: a subagent or background title call would share
		// the slot and evict the agent's KV cache.
		perm["task"] = "deny"
	}
	cfg["permission"] = perm
	// The guards are files of the installed share; a meshd with no share has no protocol for its agents either, so it is
	// no real launch. Every agent's bash refuses a kill by pattern (kill-guard.js); a read-only or planning agent's also
	// closes what its bash patterns can't see, a bare redirect (readonly-guard.js, `readOnlyBash`).
	if share := env["AGENT_MESH_SHARE"]; !m.Standalone && filepath.IsAbs(share) {
		guard := func(name string) string {
			return fileURL(filepath.Join(share, "opencode", name))
		}
		// The mesh plugin reports a turn's end (and a failed one) through `mesh hook opencode` at once, and refuses the
		// `question` tool: OpenCode has no hooks, and a worker's question is its parent's.
		// guidance-plugin.js puts the user's guidance into the system prompt (the daemon decides what this agent may be told).
		plugins := []string{guard("mesh-plugin.js"), guard("kill-guard.js"), guard("shared-guard.js"), guard("guidance-plugin.js")}
		if adapter.ReadOnly(m.Role) || m.DenyEdits {
			// A read-only or planning agent's bash is fenced by patterns; this closes what no pattern sees, a bare
			// redirect (`> file`, `>> file`), which OpenCode 1.19.6 runs with no rule asked.
			plugins = append(plugins, guard("readonly-guard.js"))
		} else {
			// A worker's (and a planner's once approved) bash is not fenced, but the edit tools are denied outside its
			// worktree while a redirect is no command to OpenCode's scanner: this refuses a redirect into a path the
			// agent does not write (the repo's main checkout, the share, the toolchain), below the shell's view.
			plugins = append(plugins, guard("edit-guard.js"))
		}
		cfg["plugin"] = plugins
	}
	// The title agent is a second model call a session, so a lean launch or a 1-slot local engine turns it off.
	if m.Lean.GetLean() || soloLocal {
		if agents, ok := cfg["agent"].(map[string]any); ok {
			agents["title"] = map[string]any{"disable": true}
		}
	}
	if accountKey != "" && (strings.HasPrefix(model, "opencode-go/") || zenFree) {
		a.addAccountProvider(ctx, bin, env, cfg, accountKey, model, false)
	}
	if local != nil {
		addLocalProvider(cfg, model, local, false)
	}
	// Every name a resumed session may carry (each effort level, plan and exec) is defined beside the launch
	// name, so its stored name resolves in this process even before the plugin switches it (`aliasAgentsTo`).
	if agents, ok := cfg["agent"].(map[string]any); ok {
		aliasAgentsTo(agents, agentCfg, model, agentAliasLevels(offered, effort), offered)
	}
	cfgBytes, err := json.Marshal(cfg)
	if err != nil {
		return nil, err
	}
	env["OPENCODE_CONFIG_CONTENT"] = string(cfgBytes)
	env["OPENCODE_DISABLE_AUTOUPDATE"] = "1"
	if m.ResumeSessionId != "" {
		// The plugin's control channel publishes the session the daemon steers: a resumed TUI raises no
		// `session.created` for it, so the id comes with the launch.
		env["AGENT_MESH_OC_SESSION"] = m.ResumeSessionId
	}
	if m.Standalone {
		if m.ResumeSessionId == "" {
			return nil, errors.New("standalone launch requires resume_session_id")
		}
		argv := []string{bin, "--agent", agentName}
		if model != "" {
			// The bound ref, as on the normal path below: on an added account the canonical ref would select
			// the canonical provider and spend the default login's stored credential instead of the picked
			// account's key.
			argv = append(argv, "-m", refModel)
		}
		argv = append(argv, "-s", m.ResumeSessionId)
		argv = append(argv, m.ExtraArgs...)
		return connect.NewResponse(&adapterv1.PlanLaunchResponse{Argv: argv, Env: env}), nil
	}
	if adapter.Fenced(m.Role) {
		// An asker or a reviewer can sit on a PR head nobody trusted: its `opencode.json` and `.opencode/` can name
		// a plugin, an MCP server, a formatter or a command that runs code, and set permissions. 1.19.6 drops all
		// of the project's config under this variable (`opencode debug config`: plugin, mcp, command, formatter and
		// permission come back empty); the mesh's own config comes by OPENCODE_CONFIG_CONTENT, which stays.
		env["OPENCODE_DISABLE_PROJECT_CONFIG"] = "1"
		// Skills of the project's `.claude/` and `.agents/` load whatever that says (checked live on 1.19.6).
		env["OPENCODE_DISABLE_EXTERNAL_SKILLS"] = "1"
	}
	if adapter.ReadOnly(m.Role) || m.DenyEdits {
		perm, err := PermissionJSON(m.Cwd, m.Repo, env["AGENT_MESH_RUN_DIR"], !adapter.ReadOnly(m.Role), hasBrowserServer(m.AddedMcpServers))
		if err != nil {
			return nil, err
		}
		env["OPENCODE_PERMISSION"] = perm
		// A planner reads the repo's main checkout (externalPermission's allowRepo); readonly-guard.js reads this to
		// let its bash name it too. A researcher reads it the same way; a fenced asker or reviewer never does.
		if !adapter.Fenced(m.Role) && filepath.IsAbs(m.Repo) {
			env["AGENT_MESH_READ_DIRS"] = filepath.Clean(m.Repo)
		}
	}

	argv := []string{bin, "--agent", agentName}
	if model != "" {
		argv = append(argv, "-m", refModel)
	}
	if m.ResumeSessionId != "" {
		argv = append(argv, "-s", m.ResumeSessionId)
	}
	// With skip_permissions (the default) OpenCode takes every permission unasked: the mesh's own fences hold under it,
	// as the explicit denies (publish commands, a read-only role's edit and bash rules, a planner's edits) are enforced
	// whatever `--auto` says, like Claude's deny list under `--dangerously-skip-permissions`. Without it the mesh plugin
	// forwards each `permission.asked` to the agent's parent or the user (`mesh hook opencode permission-request`).
	if m.SkipPermissions {
		env[adapter.EnvSkipPermissions] = "1" // the mesh plugin then lets the TUI answer first
		argv = append(argv, "--auto")
	}
	argv = append(argv, m.ExtraArgs...) // the agent's own (`Agent.launch_args`), last
	return connect.NewResponse(&adapterv1.PlanLaunchResponse{
		Argv:          argv,
		Env:           env,
		WorktreeFiles: readOnlyFiles(m),
		ResumeMissing: missing,
	}), nil
}

// readOnlyFiles blanks the `opencode.json` and `opencode.jsonc` of a PR head in a read-only agent's own worktree.
// OPENCODE_DISABLE_PROJECT_CONFIG only reaches 1.19.6's legacy config loader (`opencode debug config`): the runtime's
// `@opencode/v2/Config` still imports the plugins of those files and of `.opencode/` (checked live, also with
// OPENCODE_PURE=1). The daemon quarantines `.opencode/` itself (`applyReadOnlyFences`), as a directory is no file.
func readOnlyFiles(m *adapterv1.PlanLaunchRequest) []*adapterv1.WorktreeFile {
	if !adapter.Fenced(m.Role) || !adapter.FencedWorktree(m.Cwd, m.Repo) {
		return nil
	}
	var files []*adapterv1.WorktreeFile
	for _, rel := range []string{"opencode.json", "opencode.jsonc"} {
		if nf := adapter.NeutralFile(m.Cwd, rel, "{}\n"); nf != nil {
			files = append(files, nf)
		}
	}
	return files
}

// ── session lookup and db inspection ──

// DBPath returns the OpenCode SQLite database path from `env` (or XDG_DATA_HOME / HOME).
func DBPath(env map[string]string) string {
	return (*Adapter)(nil).DBPath(env)
}

// DBEnv is the variable OpenCode itself reads to move its database (`packages/cli/src/database-path.ts`): the
// mesh sets it so its agents run on a database of their own, apart from the user's own sessions.
const DBEnv = "OPENCODE_DB"

// DBPath returns the OpenCode SQLite database path from `env` (or XDG_DATA_HOME / HOME / UserHome).
func (a *Adapter) DBPath(env map[string]string) string {
	if p := env["AGENT_MESH_OPENCODE_DB"]; p != "" {
		return p
	}
	if p := env["MESH_OPENCODE_DB"]; p != "" {
		return p
	}
	data := a.dataDir(env)
	if p := env[DBEnv]; p != "" {
		// OpenCode's own resolution: `:memory:` is not a file (nothing here can read it), an absolute path stays, and
		// a bare name is resolved against the data dir, not against the daemon's cwd.
		if p == ":memory:" {
			return ""
		}
		if filepath.IsAbs(p) {
			return p
		}
		if data == "" {
			return ""
		}
		return filepath.Join(data, p)
	}
	if data == "" {
		return ""
	}
	return filepath.Join(data, "opencode.db")
}

// dataDir is OpenCode's data dir (`Global.Path.data`): XDG_DATA_HOME, else ~/.local/share, then `opencode`.
func (a *Adapter) dataDir(env map[string]string) string {
	base := env["XDG_DATA_HOME"]
	if base == "" {
		home := env["HOME"]
		if home == "" {
			home = a.userHome()
		}
		if home != "" {
			base = filepath.Join(home, ".local", "share")
		}
	}
	if base == "" {
		return ""
	}
	return filepath.Join(base, "opencode")
}

func openDB(dbPath string) (*sql.DB, error) {
	if dbPath == "" {
		return nil, os.ErrNotExist
	}
	if _, err := os.Stat(dbPath); err != nil {
		return nil, err
	}
	uriPath := sqliteFileURI(dbPath)
	return sql.Open("sqlite", "file:"+uriPath+"?mode=ro&_pragma=busy_timeout(2000)")
}

// LookupSession finds an OpenCode agent's top-level session in its worktree (never in a shared main checkout)
// that is not older than `not_before`.
func (a *Adapter) LookupSession(_ context.Context, req *connect.Request[adapterv1.LookupSessionRequest]) (*connect.Response[adapterv1.LookupSessionResponse], error) {
	m := req.Msg
	var notBefore time.Time
	if m.NotBefore != nil {
		notBefore = m.NotBefore.AsTime()
	}
	db, err := openDB(a.DBPath(m.Env))
	if err != nil {
		return connect.NewResponse(&adapterv1.LookupSessionResponse{}), nil
	}
	defer db.Close()
	sid := lookupSessionDB(db, m.Cwd, m.Repo, notBefore)
	return connect.NewResponse(&adapterv1.LookupSessionResponse{SessionId: sid}), nil
}

func lookupSessionDB(db *sql.DB, cwd, repo string, notBefore time.Time) string {
	if cwd == "" || (repo != "" && resolvePathIncludingMissing(cwd) == resolvePathIncludingMissing(repo)) {
		return ""
	}
	if dbV2(db) {
		// A database holds both lines' tables once OpenCode 2 has opened a 1.x one: the agent's own session is the one made
		// in its worktree after its launch, whichever table the line that ran it writes.
		if id := lookupSessionV2(db, cwd, notBefore); id != "" {
			return id
		}
	}
	rows, err := db.Query(`SELECT id, directory, time_created FROM session WHERE parent_id IS NULL ORDER BY time_created DESC`)
	if err != nil {
		return ""
	}
	defer rows.Close()
	wantCwd := resolvePathIncludingMissing(cwd)
	minMs := int64(0)
	if !notBefore.IsZero() {
		minMs = notBefore.UnixMilli()
	}
	for rows.Next() {
		var id, dir string
		var created int64
		if err := rows.Scan(&id, &dir, &created); err != nil || id == "" {
			continue
		}
		if minMs > 0 && created < minMs {
			continue
		}
		if resolvePathIncludingMissing(dir) == wantCwd {
			return id
		}
	}
	return ""
}

// SessionInfo summarizes the latest state of an OpenCode session since a turn boundary.
type SessionInfo struct {
	SessionID string
	Status    string // "", "working", "idle", "limited", "error"
	MessageID string
	// LastRole is the newest message's role ("user" while the reply to it has no row yet).
	LastRole string
	// LastUserID is the newest user message's id: which prompt the turn the DB shows answers.
	LastUserID    string
	CreatedAt     time.Time
	CompletedAt   time.Time
	HasModelReply bool
	// ServedModel is the model the newest assistant message ran on (`provider/model`): what the server actually served,
	// which can differ from the one asked for when the TUI falls back to its default. Empty until a reply names one.
	ServedModel  string
	LimitMessage string
	ResetIn      string
	IsRate       bool
	Evidence     string
	ErrorText    string
	// UpdatedAt is when the open reply (Status "working") last changed: the later of its own row and its newest
	// part's. A reply that stays open with this unchanged for minutes is stalled. Zero when the DB doesn't say.
	UpdatedAt time.Time
	// ToolRunning is whether the open reply's newest part is a tool call still running (a bash command, a test suite):
	// the reply is not a stalled stream then, it is a long tool, and the daemon gives it longer.
	ToolRunning bool
}

type opencodeMessage struct {
	Role       string `json:"role"`
	ProviderID string `json:"providerID"`
	ModelID    string `json:"modelID"`
	Finish     string `json:"finish"`
	Time       struct {
		Created   int64 `json:"created"`
		Completed int64 `json:"completed"`
	} `json:"time"`
	Error *struct {
		Name string `json:"name"`
		Data struct {
			Message      string `json:"message"`
			StatusCode   int    `json:"statusCode"`
			ResponseBody string `json:"responseBody"`
		} `json:"data"`
	} `json:"error"`
}

// InspectSession reads OpenCode's SQLite DB read-only and reports the agent's session id and turn status since
// `since`. Returns os.ErrNotExist or a sqlite error when the DB cannot be read (so callers can distinguish an
// unreadable DB from one that has no replies yet).
func InspectSession(dbPath, sessionID, cwd, repo, model string, since, notBefore time.Time) (SessionInfo, error) {
	db, err := openDB(dbPath)
	if err != nil {
		return SessionInfo{}, err
	}
	defer db.Close()

	if sessionID == "" {
		sessionID = lookupSessionDB(db, cwd, repo, notBefore)
	}
	out := SessionInfo{SessionID: sessionID}
	if sessionID == "" {
		return out, nil
	}
	sinceMs := int64(0)
	if !since.IsZero() {
		sinceMs = since.UnixMilli()
	}
	if sessionInV2(db, sessionID) {
		return inspectSessionV2(db, sessionID, model, sinceMs, out)
	}
	rows, err := db.Query(`SELECT id, data, time_created FROM message WHERE session_id = ? AND time_created >= ? ORDER BY time_created ASC, rowid ASC`,
		sessionID, sinceMs)
	if err != nil {
		return out, err
	}
	defer rows.Close()

	var (
		lastID  string
		lastMsg opencodeMessage
		lastAt  int64
		hasLast bool
	)
	for rows.Next() {
		var id, raw string
		var createdMs int64
		if err := rows.Scan(&id, &raw, &createdMs); err != nil {
			continue
		}
		var m opencodeMessage
		if json.Unmarshal([]byte(raw), &m) != nil {
			continue
		}
		if id == "" {
			id = strconv.FormatInt(createdMs, 10)
		}
		if m.Role == "user" {
			out.LastUserID = id
		}
		if m.Role == "assistant" {
			msgModel := CanonicalModelRef(m.ProviderID + "/" + m.ModelID)
			if m.ProviderID != "" && m.ModelID != "" {
				out.ServedModel = msgModel
			}
			if model == "" || msgModel == model {
				out.HasModelReply = true
			}
		}
		lastID, lastMsg, lastAt, hasLast = id, m, createdMs, true
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	if !hasLast {
		return out, nil
	}
	out.MessageID = lastID
	out.LastRole = lastMsg.Role
	created := lastMsg.Time.Created
	if created == 0 {
		created = lastAt
	}
	if created > 0 {
		out.CreatedAt = time.UnixMilli(created)
	}
	if lastMsg.Time.Completed > 0 {
		out.CompletedAt = time.UnixMilli(lastMsg.Time.Completed)
	}

	if lastMsg.Role == "user" || (lastMsg.Role == "assistant" && (lastMsg.Time.Completed == 0 || lastMsg.Finish == "tool-calls") && lastMsg.Error == nil) {
		out.Status = "working"
		out.UpdatedAt = replyUpdatedAt(db, lastID)
		out.ToolRunning = latestPartRunning(db, lastID)
		return out, nil
	}
	if lastMsg.Role == "assistant" && lastMsg.Error != nil {
		// Only treat a reply error as belonging to the agent's current model (after a switch, an old reply may
		// still be on the previous model).
		msgModel := CanonicalModelRef(lastMsg.ProviderID + "/" + lastMsg.ModelID)
		if model != "" && msgModel != "/" && msgModel != model {
			return out, nil
		}
		if lastMsg.Error.Name == "MessageAbortedError" {
			out.Status = "idle"
			return out, nil
		}
		if hit, ok := ClassifyReplyError(lastID, lastMsg.Error.Name, lastMsg.Error.Data.Message, lastMsg.Error.Data.ResponseBody, lastMsg.Error.Data.StatusCode); ok {
			out.Status = "limited"
			out.LimitMessage = hit.Message
			out.ResetIn = hit.ResetIn
			out.IsRate = hit.IsRate
			out.Evidence = hit.Evidence
			return out, nil
		}
		out.Status = "error"
		out.ErrorText = firstLine(lastMsg.Error.Data.Message)
		if out.ErrorText == "" {
			out.ErrorText = firstLine(lastMsg.Error.Name)
		}
		if out.ErrorText == "" {
			out.ErrorText = "error"
		}
		return out, nil
	}
	if lastMsg.Role == "assistant" {
		out.Status = "idle"
	}
	return out, nil
}

// replyUpdatedAt is when a message, or any of its parts, last changed, from the DB's time_updated columns; zero when
// they can't be read (an older schema), so no stall is ever read from a DB that doesn't say.
// latestPartRunning reports whether a message has a tool call still running (a part whose state says "running"), not
// only whether its newest one is: one assistant message can issue parallel tool calls, and one of them finishing while
// another runs must not drop the longer tool threshold. An older schema, or a part that can't be read, says no: the
// plain stall threshold applies then.
func latestPartRunning(db *sql.DB, messageID string) bool {
	rows, err := db.Query(`SELECT data FROM part WHERE message_id = ?`, messageID)
	if err != nil {
		return false
	}
	defer rows.Close()
	for rows.Next() {
		var raw string
		if rows.Scan(&raw) != nil {
			continue
		}
		var p struct {
			Type  string `json:"type"`
			State struct {
				Status string `json:"status"`
			} `json:"state"`
		}
		if json.Unmarshal([]byte(raw), &p) != nil {
			continue
		}
		if p.Type == "tool" && p.State.Status == "running" {
			return true
		}
	}
	return false
}

func replyUpdatedAt(db *sql.DB, messageID string) time.Time {
	var ms sql.NullInt64
	if err := db.QueryRow(`SELECT time_updated FROM message WHERE id = ?`, messageID).Scan(&ms); err != nil || !ms.Valid {
		return time.Time{}
	}
	latest := ms.Int64
	var pms sql.NullInt64
	if err := db.QueryRow(`SELECT MAX(time_updated) FROM part WHERE message_id = ?`, messageID).Scan(&pms); err == nil && pms.Valid && pms.Int64 > latest {
		latest = pms.Int64
	}
	if latest <= 0 {
		return time.Time{} // a row that says 0 says nothing: never a stall of fifty years
	}
	return time.UnixMilli(latest)
}

// ── limits & screen parsing ──

// LimitHit describes a usage limit, rate limit, or withdrawn model detected from OpenCode's DB or terminal pane.
type LimitHit struct {
	Message  string
	ResetIn  string
	IsRate   bool
	Evidence string
	// Live is a pane banner drawn in the footer under the input box (after the spinner cells): OpenCode shows it
	// only while it retries, so it is this turn's and never a line of the conversation's history above. A `┃`
	// callout can be history (a resumed conversation redraws its earlier errors), so it needs a reply of this
	// model in the DB to count.
	Live bool
}

// OpenCode renders status, retry and error banners inside a heavy vertical-bar callout (`  ┃  ...`, U+2503).
// Anchoring on that gutter keeps fixture, comment, diff and thin-box lines (`│ …`, `// …`, `+ …`) from matching.
//
// OpenCode 1.19.6 draws the free-usage and 429 retry lines in the footer under the input box instead: after a
// spinner of `■` and `⬝` cells (`   ■■⬝⬝⬝⬝⬝⬝ Free usage exceeded, subscribe to Go [retrying in 5h 27m attempt #1]`),
// so a line may start with either. Both are anchored at the line start.
const bannerStart = "(?im)^[ \\t]*(?:\u2503|[\u25a0\u2b1d]{2,})[ \\t]+"

var (
	// FreeUsage/GoUsage/Model unavailable/429 retry lines on the pane (no named RE2 capture needed beyond simple groups).
	// A usage-limit line may lead with the plan's own `Go limit reached / ` (the Go plan's weekly window drew
	// `Go limit reached / weekly usage limit reached. It will reset in 3 days 18 hours. To continue using this model
	// now, enable usage from your available balance [retrying in …]`).
	paneFreeLimitRE = regexp.MustCompile(bannerStart + `(?:Free usage exceeded[^\n]*|Free usage limit reached[^\n]*|Free limit reached[^\n]*|(?:\w+ limit reached\s*/\s*)?(?:(?:[\w./-]+(?::[\w./-]+)?|\(\w[\w ]*\))\s+){0,4}usage limit reached\. It will reset in [^\n]*|(?:\w+ limit reached\s*/\s*)?(?:(?:[\w./-]+(?::[\w./-]+)?|\(\w[\w ]*\))\s+){0,4}usage limit (?:reached|exceeded)[^\n\[]*\[retrying in[^\n]*|Upstream request failed: Model is unavailable[^\n]*|Model unavailable: [^\n]*)`)
	paneRateRetryRE = regexp.MustCompile(bannerStart + `(?:(?:\w+ ?)?Error:?\s+)?(?:429(?:\s+Too Many Requests)?\s*|(?:Too Many Requests|Rate limit (?:reached|exceeded))[^\n\[]{0,160}?)\[retrying[^\]]*attempt #(?:[3-9]|[1-9]\d+)\]`)
	opencodeResetRE = regexp.MustCompile(`(?i)(?:reset in|(?:Free (?:usage exceeded|limit reached)|usage limit (?:reached|exceeded)\s*\[)[^\n]*?retrying in) ((?:\d+(?:\.\d+)?\s*[a-z]+\s*)+)`)
	durationPartRE  = regexp.MustCompile(`(\d+(?:\.\d+)?)\s*(d|h|m|s)[a-z]*`)
	modelUnavailRE  = regexp.MustCompile(`(?i)model (?:is )?unavailable`)
	// A plain rate limit: the AI SDK's error name (`rate_limit_error`, V2's `RATE_LIMIT`) and the provider's own
	// message ("Rate limit exceeded", "rate limit reached"). Free models report it with no 429 status and no usage
	// error body, so without these it read as a plain failure and its model was never held.
	rateLimitNameRE = regexp.MustCompile(`(?i)rate[ _-]?limit`)
	rateLimitMsgRE  = regexp.MustCompile(`(?i)rate[ _-]?limit\s+(?:reached|exceeded)`)
	// The end a limit message names for itself ("reset in 2h", "retrying in 30s", "resets in 9m"). A plain rate
	// limit that names none is a cap on a free model, which the daemon holds far longer (NamedReset).
	rateResetRE       = regexp.MustCompile(`(?i)(?:reset in|resets in|retrying in|try again in)\s*((?:\d+(?:\.\d+)?\s*[a-z]+\s*)+)`)
	squeezeSpaceRE    = regexp.MustCompile(`\s+`)
	cursorPosEscRE    = regexp.MustCompile(`\x1b\[\d+(?:;\d+)?[Hf]`)
	oscEscRE          = regexp.MustCompile(`\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)
	csiEscRE          = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
	otherTwoByteEscRE = regexp.MustCompile(`\x1b[@-Z\\-_]`)
)

// ParseDuration parses durations like "4h 12m", "3 hours", "30s", "2 days". Returns 0 when nothing parses.
func ParseDuration(text string) time.Duration {
	var total float64
	for _, m := range durationPartRE.FindAllStringSubmatch(strings.ToLower(text), -1) {
		val, err := strconv.ParseFloat(m[1], 64)
		if err != nil {
			continue
		}
		switch m[2] {
		case "d":
			total += val * 86400
		case "h":
			total += val * 3600
		case "m":
			total += val * 60
		case "s":
			total += val
		}
	}
	if total <= 0 {
		return 0
	}
	return time.Duration(total * float64(time.Second))
}

// NamedReset is the end a limit message names for itself ("reset in 2h", "resets in 9m", "try again in 20s"), or the
// delay of a retry still in flight ("retrying in 30s"), and whether it named one. A rate limit that names none is a
// cap on a free model, which the daemon holds far longer than a retry (noteLimit, opencode.DefaultLimitHold); one
// that names a retry is left to the CLI, never stretched.
func NamedReset(text string) (time.Duration, bool) {
	m := rateResetRE.FindStringSubmatch(text)
	if m == nil {
		return 0, false
	}
	d := ParseDuration(m[1])
	if d <= 0 {
		return 0, false
	}
	return d, true
}

var freeTierSpentRE = regexp.MustCompile(`(?i)free usage (?:limit reached|exceeded)`)

// freeLimitErrRE matches the V2 free-pool error type (`FreeLimitGoActiveError`: the workspace's free pool is spent).
var freeLimitErrRE = regexp.MustCompile(`FreeLimit\w*Error`)

// FreeTierSpent reports whether a free-usage limit names the workspace, which means the whole free tier is spent
// for the account (not just this model).
func FreeTierSpent(msg string) bool {
	return freeTierSpentRE.MatchString(msg) && strings.Contains(strings.ToLower(msg), "workspace")
}

// The two ways a login is refused outright: the 403 `permission_error` for its workspace, and, on an added account
// only, the gateway's 400 with no body (`v2Error.classify`: it turns a request down before reading it).
const (
	deniedPhrase  = "Workspace access denied"
	refusedPhrase = "account request refused (HTTP 400, no body)"
)

// ModelUnavailable reports whether a limit or error message says the model cannot be served at all (OpenCode 2's
// "Model unavailable: <id>", V1's "Model is unavailable"): the model is held, and the agent is moved off it.
func ModelUnavailable(msg string) bool { return modelUnavailRE.MatchString(msg) }

// AccountDenied reports whether an error says the provider refuses the login: no model answers on it until the user,
// or a fix, changes what it sends.
func AccountDenied(msg string) bool {
	return strings.Contains(msg, deniedPhrase) || strings.Contains(msg, refusedPhrase)
}

// ClassifyReplyError checks whether an OpenCode stored assistant error is a usage limit, 429 rate limit, refused
// workspace (AccountDenied) or withdrawn model ("Upstream request failed: Model is unavailable"). It is the
// zero-retry wrapper of ClassifyReplyErrorAfter (V1 rows carry no retryAfterMs).
func ClassifyReplyError(msgID, errName, errMsg, respBody string, statusCode int) (LimitHit, bool) {
	return ClassifyReplyErrorAfter(msgID, errName, errMsg, respBody, statusCode, 0)
}

// ClassifyReplyErrorAfter is ClassifyReplyError with the retry delay the server asked for (`retryAfterMs`, 0 when
// the error carries none): a usage limit holds for that delay when it is stated, else the reset the message names,
// else DefaultFreeTierHold for a workspace-wide free-tier limit, else DefaultLimitHold. A plain rate limit takes the
// delay only when it is longer than DefaultRateHold (as NamedReset is today).
func ClassifyReplyErrorAfter(msgID, errName, errMsg, respBody string, statusCode int, retryAfter time.Duration) (LimitHit, bool) {
	freeOrGo := strings.Contains(respBody, "FreeUsageLimitError") || strings.Contains(respBody, "GoUsageLimitError") ||
		freeLimitErrRE.MatchString(respBody) ||
		strings.Contains(errName, "go-limit") || strings.Contains(errName, "free-limit") // V2's names of the same errors
	unavailable := modelUnavailRE.MatchString(errMsg) || modelUnavailRE.MatchString(respBody)
	// A plain rate limit (`rate_limit_error`, "Rate limit exceeded") is a limit too: a model at its cap reports it
	// with no usage error body and no 429 status, and its model must be held like any other limit's.
	rate := rateLimitNameRE.MatchString(errName) || rateLimitMsgRE.MatchString(errMsg)
	denied := AccountDenied(errMsg)
	if !freeOrGo && !unavailable && !rate && !denied && statusCode != 429 {
		return LimitHit{}, false
	}
	text := firstLine(errMsg)
	if text == "" {
		text = firstLine(errName)
	}
	if text == "" {
		if statusCode == 429 {
			text = "rate limited (429)"
		} else {
			text = "limit reached"
		}
	}
	if denied {
		// The daemon reads the refusal off Message (noteLimit), so a later line of a long error must reach it.
		text = deniedPhrase
		if strings.Contains(errMsg, refusedPhrase) {
			text = refusedPhrase
		}
	}
	isRate := (statusCode == 429 || rate) && !freeOrGo && !unavailable && !denied
	hold := DefaultLimitHold
	switch {
	case denied:
		hold = DefaultDeniedHold
	case isRate:
		hold = DefaultRateHold
		if retryAfter > hold {
			hold = retryAfter
		}
		// A rate limit that names its own end takes that end when it is longer ("reset in 3 days"), never a shorter
		// one: an in-flight retry's delay ("retrying in 5s") is not the end of the limit.
		if d, ok := NamedReset(text); ok && d > hold {
			hold = d
		}
	case retryAfter > 0:
		hold = retryAfter
	default:
		if rm := opencodeResetRE.FindStringSubmatch(text); rm != nil {
			if d := ParseDuration(rm[1]); d > 0 {
				hold = d
			}
		} else if FreeTierSpent(text) {
			hold = DefaultFreeTierHold
		}
	}
	return LimitHit{
		Message:  text,
		ResetIn:  hold.String(),
		IsRate:   isRate,
		Evidence: "reply:" + msgID,
	}, true
}

// paneFooterLine is whether a screen line is the retry footer: it starts with the spinner's cells, not the `┃` of a
// callout.
func paneFooterLine(line string) bool {
	t := strings.TrimLeft(line, " \t")
	return strings.HasPrefix(t, "\u25a0") || strings.HasPrefix(t, "\u2b1d")
}

// MatchPaneLimit inspects the last `limitLines` non-blank lines of a terminal screen for an OpenCode limit or
// retry banner (newest first).
func MatchPaneLimit(lines []string) (LimitHit, bool) {
	start := 0
	if len(lines) > limitLines {
		start = len(lines) - limitLines
	}
	tail := lines[start:]
	for i := len(tail) - 1; i >= 0; i-- {
		line := tail[i]
		live := paneFooterLine(line)
		if m := paneFreeLimitRE.FindString(line); m != "" {
			hold := DefaultLimitHold
			if rm := opencodeResetRE.FindStringSubmatch(m); rm != nil {
				if d := ParseDuration(rm[1]); d > 0 {
					hold = d
				}
			} else if FreeTierSpent(m) {
				hold = DefaultFreeTierHold
			}
			return LimitHit{
				Message:  strings.TrimSpace(m),
				ResetIn:  hold.String(),
				IsRate:   false,
				Evidence: "pane:" + squeezeWS(m),
				Live:     live,
			}, true
		}
		if m := paneRateRetryRE.FindString(line); m != "" {
			return LimitHit{
				Message:  strings.TrimSpace(m),
				ResetIn:  DefaultRateHold.String(),
				IsRate:   true,
				Evidence: "pane:" + squeezeWS(m),
				Live:     live,
			}, true
		}
	}
	return LimitHit{}, false
}

// ScreenLines converts raw ANSI/repaint terminal bytes into plain text lines, trimming trailing blank lines.
func ScreenLines(raw []byte) []string {
	s := string(raw)
	s = cursorPosEscRE.ReplaceAllString(s, "\n")
	s = oscEscRE.ReplaceAllString(s, "")
	s = csiEscRE.ReplaceAllString(s, "")
	s = otherTwoByteEscRE.ReplaceAllString(s, "")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	lines := strings.Split(s, "\n")
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func squeezeWS(s string) string {
	return strings.TrimSpace(squeezeSpaceRE.ReplaceAllString(s, " "))
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return strings.TrimSpace(s[:i])
	}
	return s
}

func resolvePathIncludingMissing(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return filepath.Clean(p)
	}
	cur := abs
	var tail []string
	for {
		if real, err := filepath.EvalSymlinks(cur); err == nil {
			parts := append([]string{real}, tail...)
			return filepath.Join(parts...)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
		cur = parent
	}
}

// ReadInputBox reads the input box from a repaint: OpenCode's `┃` gutter box, whose foot is the agent and model.
func (a *Adapter) ReadInputBox(_ context.Context, req *connect.Request[adapterv1.ReadInputBoxRequest]) (*connect.Response[adapterv1.ReadInputBoxResponse], error) {
	return connect.NewResponse(adapter.ReadInputBox(req.Msg, inputbox.OpenCode)), nil
}

// ── cost / message usage ──

// SessionCall is one assistant reply's token and cost usage from `opencode.db`.
type SessionCall struct {
	ID     string
	Time   time.Time
	Model  string
	Input  int64
	Write  int64 // cache writes
	Read   int64
	Output int64
	USD    float64
}

type opencodeUsageMessage struct {
	ID         string  `json:"id"`
	Role       string  `json:"role"`
	ProviderID string  `json:"providerID"`
	ModelID    string  `json:"modelID"`
	Cost       float64 `json:"cost"`
	Time       struct {
		Created int64 `json:"created"`
	} `json:"time"`
	Tokens *struct {
		Input     int64 `json:"input"`
		Output    int64 `json:"output"`
		Reasoning int64 `json:"reasoning"`
		Cache     struct {
			Read  int64 `json:"read"`
			Write int64 `json:"write"`
		} `json:"cache"`
	} `json:"tokens"`
}

// RecentSessions returns OpenCode session ids updated at or after `since` (all if zero).
func RecentSessions(dbPath string, since time.Time) []string {
	db, err := openDB(dbPath)
	if err != nil {
		return nil
	}
	defer db.Close()
	sinceMs := int64(0)
	if !since.IsZero() {
		sinceMs = since.UnixMilli()
	}
	var out []string
	if dbV2(db) {
		out = recentSessionsV2(db, sinceMs)
	}
	rows, err := db.Query(`SELECT id FROM session WHERE time_updated >= ? ORDER BY time_updated, id`, sinceMs)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil && id != "" {
			out = append(out, id)
		}
	}
	return out
}

// SessionMeta is where a session ran and which session started it: the record `mesh cost` uses to place a session
// the daemon never registered (a worker's own `opencode run` child).
type SessionMeta struct {
	ID        string
	Directory string
	ParentID  string
}

// RecentSessionMetas returns the metadata of every session updated at or after `since` (all if zero).
func RecentSessionMetas(dbPath string, since time.Time) []SessionMeta {
	db, err := openDB(dbPath)
	if err != nil {
		return nil
	}
	defer db.Close()
	sinceMs := int64(0)
	if !since.IsZero() {
		sinceMs = since.UnixMilli()
	}
	var out []SessionMeta
	if dbV2(db) {
		out = recentSessionMetasV2(db, sinceMs)
	}
	rows, err := db.Query(`SELECT id, directory, parent_id FROM session WHERE time_updated >= ? ORDER BY time_updated, id`, sinceMs)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var m SessionMeta
		var dir, parent sql.NullString
		if rows.Scan(&m.ID, &dir, &parent) != nil || m.ID == "" {
			continue
		}
		m.Directory, m.ParentID = dir.String, parent.String
		out = append(out, m)
	}
	return out
}

// ModelTokensSince is the tokens (input, cache writes, output and reasoning, as `mesh cost` counts them) the assistant
// replies of `model` ("provider/model") used since `since`, across every session in `opencode.db`: what one OpenCode
// free model spent toward its per-model cap when a limit is not the whole pool's. 0 when the database can't be read.
func ModelTokensSince(dbPath, model string, since time.Time) int64 {
	db, err := openDB(dbPath)
	if err != nil || model == "" {
		return 0
	}
	defer db.Close()
	var total int64
	if dbV2(db) {
		total = modelTokensSinceV2(db, model, since)
	}
	// A launch on an added account records its own provider under the same model id: both refs are the same model.
	ref, alias := tokenRefs(model)
	rows, err := db.Query(`SELECT data FROM message WHERE time_created >= ?
		AND json_extract(data, '$.role') = 'assistant'
		AND json_extract(data, '$.providerID') || '/' || json_extract(data, '$.modelID') IN (?, ?)`,
		since.UnixMilli(), ref, alias)
	if err != nil {
		return total
	}
	defer rows.Close()
	for rows.Next() {
		var raw string
		var m opencodeUsageMessage
		if rows.Scan(&raw) != nil || json.Unmarshal([]byte(raw), &m) != nil || m.Tokens == nil {
			continue
		}
		total += m.Tokens.Input + m.Tokens.Cache.Write + m.Tokens.Output + m.Tokens.Reasoning
	}
	return total
}

// FreeTokensSince is the tokens (input, cache writes, output and reasoning, as ModelTokensSince counts them) every
// zero-cost free model of one provider ref (`opencode` for the default account, `mesh-opencode-zen` for an added
// one) spent since `since` in `dbPath`: the whole workspace's free pool, one scan rather than one per model. `models`
// are the pool's canonical refs (`opencode/<id>`). 0 when the database can't be read.
func FreeTokensSince(dbPath, provider string, models []string, since time.Time) int64 {
	if dbPath == "" || provider == "" || len(models) == 0 {
		return 0
	}
	ids := make(map[string]bool, len(models))
	for _, m := range models {
		if id := strings.TrimPrefix(m, "opencode/"); id != "" {
			ids[id] = true
		}
	}
	if len(ids) == 0 {
		return 0
	}
	db, err := openDB(dbPath)
	if err != nil {
		return 0
	}
	defer db.Close()
	var total int64
	if dbV2(db) {
		total = freeTokensSinceV2(db, provider, ids, since)
	}
	rows, err := db.Query(`SELECT data FROM message WHERE time_created >= ?
		AND json_extract(data, '$.role') = 'assistant'
		AND json_extract(data, '$.providerID') = ?`, since.UnixMilli(), provider)
	if err != nil {
		return total
	}
	defer rows.Close()
	for rows.Next() {
		var raw string
		var m opencodeUsageMessage
		if rows.Scan(&raw) != nil || json.Unmarshal([]byte(raw), &m) != nil || m.Tokens == nil || !ids[m.ModelID] {
			continue
		}
		total += m.Tokens.Input + m.Tokens.Cache.Write + m.Tokens.Output + m.Tokens.Reasoning
	}
	return total
}

// SessionCalls reads assistant token and cost records for `session` from `opencode.db`, oldest first.
func SessionCalls(dbPath, session string) []SessionCall {
	if session == "" {
		return nil
	}
	db, err := openDB(dbPath)
	if err != nil {
		return nil
	}
	defer db.Close()
	if sessionInV2(db, session) {
		return sessionCallsV2(db, session)
	}
	rows, err := db.Query(`SELECT id, data FROM message WHERE session_id = ? ORDER BY time_created ASC, rowid ASC`, session)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var calls []SessionCall
	for rows.Next() {
		var rowID, raw string
		if err := rows.Scan(&rowID, &raw); err != nil {
			continue
		}
		var m opencodeUsageMessage
		if json.Unmarshal([]byte(raw), &m) != nil || m.Role != "assistant" || m.Time.Created <= 0 || m.Tokens == nil {
			continue
		}
		id := m.ID
		if id == "" {
			id = rowID
		}
		model := m.ModelID
		if m.ProviderID != "" && m.ModelID != "" {
			model = CanonicalModelRef(m.ProviderID + "/" + m.ModelID)
		}
		calls = append(calls, SessionCall{
			ID:     id,
			Time:   time.UnixMilli(m.Time.Created),
			Model:  model,
			Input:  m.Tokens.Input,
			Write:  m.Tokens.Cache.Write,
			Read:   m.Tokens.Cache.Read,
			Output: m.Tokens.Output + m.Tokens.Reasoning,
			USD:    m.Cost,
		})
	}
	return calls
}

// Variants is each listed model's variants (the efforts it offers: `high`, `max`, …), sorted; a model with none
// has an empty list. OpenCode launches a model without a variant when the effort asked is not one of them.
func (a *Adapter) Variants(ctx context.Context, bin string, env map[string]string, fresh bool) (map[string][]string, error) {
	listing, err := a.listModelsDirect(ctx, bin, env, fresh)
	if err != nil {
		return nil, err
	}
	out := make(map[string][]string, len(listing))
	for id, info := range listing {
		vs := []string{}
		for v := range info.Variants {
			vs = append(vs, v)
		}
		sort.Strings(vs)
		out[id] = vs
	}
	return out, nil
}

// RootSkillsDir is the skills folder of the share's root-only plugin (`agent-mesh-root`): delegate, delegate-review,
// find-peers and harvest-peers, which only a root's launch lists.
func RootSkillsDir(share string) string {
	return filepath.Join(share, "plugins", "agent-mesh-root", "skills")
}
