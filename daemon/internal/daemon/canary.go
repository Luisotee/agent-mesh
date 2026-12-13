package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// The Claude Code canary: a Go model launched by Claude Code is only as good as the version the user's CLI happens
// to be on, so after a version change the daemon runs one headless turn per Go model a Claude chain names. A failed
// model is held on the Claude kind and left out of every Go pick until the hold lapses, when it is tried again.
const (
	canaryMetaKey  = "canary.claude"
	canaryAlertKey = "canary-claude"
	canaryTimeout  = 5 * time.Minute
)

type canaryState struct {
	Version   string                  `json:"version"`
	CheckedAt time.Time               `json:"checked_at"`
	Results   map[string]canaryResult `json:"results"`
}

type canaryResult struct {
	OK     bool      `json:"ok"`
	Detail string    `json:"detail,omitempty"`
	At     time.Time `json:"at"`
}

// claudeCanaryPass runs the models this Claude Code version has not passed yet. It is called at start and from the
// 15-minute reserve pass; one pass at a time.
func (d *Daemon) claudeCanaryPass(ctx context.Context) {
	if !d.canaryRunning.CompareAndSwap(false, true) {
		return
	}
	defer d.canaryRunning.Store(false)

	r := d.store.Read(ctx)
	if v, err := d.Setting(r, "canary.claude.enabled"); err != nil {
		return
	} else if on, _ := v.(bool); !on {
		return
	}
	models := d.claudeGoModels(r)
	if len(models) == 0 {
		return // no Claude chain names a Go model: nothing to check, and the binary is not probed
	}
	version := d.claudeVersion(ctx)
	if version == "" {
		return
	}
	state := d.readCanaryState(ctx)
	if state.Version != version {
		state = canaryState{Version: version, Results: map[string]canaryResult{}}
	}
	now := d.now()
	retry := d.canaryRetry(r)
	var todo []string
	for _, m := range models {
		if res, ok := state.Results[m]; ok {
			if res.OK {
				continue // this version passed it
			}
			if now.Before(res.At.Add(retry)) {
				continue // failed recently: its hold stands until the retry
			}
		}
		todo = append(todo, m)
	}
	if len(todo) == 0 {
		return
	}
	if _, err := d.goKey(); err != nil {
		return // no Go key: the canary waits
	}
	if meter, ok := d.goUsage(ctx, "", true, false); !ok || goMeterLocked(meter, d.now()) {
		return // the meter is locked: a canary turn would only be refused
	}
	for _, m := range todo {
		detail := d.runClaudeCanary(ctx, r, m)
		state.Results[m] = canaryResult{OK: detail == "", Detail: detail, At: now}
		if err := d.canaryRecord(ctx, m, detail, now.Add(retry)); err != nil {
			d.log.Warn("recording the Claude canary", "model", m, "err", err)
		}
	}
	state.CheckedAt = now
	d.saveCanaryState(ctx, state)
	d.claudeCanaryAlert(ctx, state.Version, todo, state.Results)
}

// claudeVersion is the user's `claude --version`, first line, or "" when the binary can't be run.
func (d *Daemon) claudeVersion(ctx context.Context) string {
	return d.cliVersionOf(ctx, claude.Kind, 30*time.Second)
}

// cliVersionOf is `<kind's binary> --version`, first line, or "" when the binary can't be run.
func (d *Daemon) cliVersionOf(ctx context.Context, kind string, timeout time.Duration) string {
	bin := d.rt.cfg.Binaries[kind]
	if bin == "" {
		bin = binaryName(kind)
	}
	rctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	run := d.rt.cfg.RunCLI
	if run == nil {
		run = runCLI
	}
	out, err := run(rctx, []string{bin, "--version"}, d.cliBaseEnv(), "")
	if err != nil {
		return ""
	}
	line, _, _ := strings.Cut(strings.TrimSpace(out), "\n")
	return strings.TrimSpace(line)
}

// claudeGoModels is every allowed Go model a Claude tier chain or a Claude profile names, sorted and deduplicated.
func (d *Daemon) claudeGoModels(r store.Reader) []string {
	seen := map[string]bool{}
	var out []string
	add := func(models []string) {
		for _, m := range models {
			if m == "" || seen[m] || !goModel(claude.Kind, m) || !d.goAllowed(r, m) {
				continue
			}
			seen[m] = true
			out = append(out, m)
		}
	}
	for _, key := range d.schema.Keys("tiers." + claude.Kind + ".") {
		if !strings.HasSuffix(key, ".model") {
			continue
		}
		v, err := d.Setting(r, key)
		if err != nil {
			continue
		}
		models, _ := v.([]any)
		vals := make([]string, 0, len(models))
		for _, x := range models {
			m, _ := x.(string)
			vals = append(vals, m)
		}
		add(vals)
	}
	// A profile may name its own Go model chain instead of a tier's; Claude launches it through the same env.
	if profiles, err := d.allProfiles(r); err == nil {
		for _, p := range profiles {
			if p.Kind == claude.Kind && p.Err == nil && p.ShadowedBy == "" {
				add(p.Model)
			}
		}
	}
	sort.Strings(out)
	return out
}

// canaryJSON is the result object of a `--output-format json` run: runCLI merges stderr into the output, and Claude
// Code prints a notice there for a model it does not know (`[claude-code:unrecognized_model] ...`), which every Go
// model is, so the object is the last line that starts with a brace.
func canaryJSON(out string) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if l := strings.TrimSpace(lines[i]); strings.HasPrefix(l, "{") {
			return l
		}
	}
	return out
}

// runClaudeCanary runs one headless turn on the Go model and reports why it failed, or "" when it passed.
func (d *Daemon) runClaudeCanary(ctx context.Context, r store.Reader, model string) string {
	bin := d.rt.cfg.Binaries[claude.Kind]
	if bin == "" {
		bin = "claude"
	}
	dir := filepath.Join(d.cfg.StateDir, "canary", "claude")
	work := filepath.Join(dir, "work")
	if err := os.MkdirAll(work, 0o700); err != nil {
		return "making the canary's folder: " + err.Error()
	}
	// An isolated config, so the user's own hooks, plugins and MCP servers never run and the turn needs no login:
	// the Go key is in the environment.
	_ = os.WriteFile(filepath.Join(dir, ".claude.json"), []byte(`{"hasCompletedOnboarding":true}`), 0o600)
	env := d.cliBaseEnv()
	window, err := d.claudeGoEnv(ctx, r, model, env, 0)
	if err != nil {
		return err.Error()
	}
	env["CLAUDE_CONFIG_DIR"] = dir
	bare := bareGoModel(model)
	prompt := "Use the Bash tool to run `echo canary-ok`, then reply with exactly what it printed."
	argv := []string{bin, "-p", prompt, "--model", bare, "--output-format", "json", "--dangerously-skip-permissions"}
	rctx, cancel := context.WithTimeout(ctx, canaryTimeout)
	defer cancel()
	run := d.rt.cfg.RunCLI
	if run == nil {
		run = runCLI
	}
	out, err := run(rctx, argv, env, work)
	if err != nil {
		return "the run failed: " + lastChars(strings.TrimSpace(out+" "+err.Error()), 300)
	}
	var res struct {
		Result     string `json:"result"`
		IsError    bool   `json:"is_error"`
		ModelUsage map[string]struct {
			ContextWindow int64 `json:"contextWindow"`
		} `json:"modelUsage"`
	}
	if err := json.Unmarshal([]byte(canaryJSON(out)), &res); err != nil {
		return "unreadable output: " + lastChars(strings.TrimSpace(out), 300)
	}
	if res.IsError {
		return "the run reported an error: " + lastChars(res.Result, 300)
	}
	if !strings.Contains(res.Result, "canary-ok") {
		return "the answer has no canary-ok: " + lastChars(res.Result, 300)
	}
	usage, ok := res.ModelUsage[bare]
	if !ok {
		return "no usage was reported for " + bare
	}
	if usage.ContextWindow != window {
		return fmt.Sprintf("it reported a %d-token window, not %d", usage.ContextWindow, window)
	}
	return ""
}

// canaryRecord holds a failed model until retry, and lifts the hold after a pass. It is keyed exactly on the Claude
// kind and the Go model, so it never stops a Claude plan model or an OpenCode Go pick; the Go key is one per host,
// the default account, so the hold sits on it.
func (d *Daemon) canaryRecord(ctx context.Context, model, detail string, retry time.Time) error {
	return d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error {
		if detail != "" {
			return tx.PutModelLimit(claude.Kind, "", model, retry)
		}
		return tx.DeleteModelLimit(claude.Kind, "", model)
	})
}

func (d *Daemon) canaryRetry(r store.Reader) time.Duration {
	if v, err := d.Setting(r, "canary.claude.retry"); err == nil {
		if f, ok := v.(float64); ok && f > 0 {
			return time.Duration(f * float64(time.Second))
		}
	}
	return time.Hour
}

func (d *Daemon) readCanaryState(ctx context.Context) canaryState {
	var st canaryState
	if raw, err := d.store.Read(ctx).Meta(canaryMetaKey); err == nil && raw != "" {
		_ = json.Unmarshal([]byte(raw), &st)
	}
	if st.Results == nil {
		st.Results = map[string]canaryResult{}
	}
	return st
}

func (d *Daemon) saveCanaryState(ctx context.Context, st canaryState) {
	b, err := json.Marshal(st)
	if err != nil {
		return
	}
	if err := d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error {
		return tx.PutMeta(canaryMetaKey, string(b))
	}); err != nil && ctx.Err() == nil {
		d.log.Warn("saving the Claude canary state", "err", err)
	}
}

// claudeCanaryAlert tells the lead of each open run with a Claude agent which Go models failed this version, once.
func (d *Daemon) claudeCanaryAlert(ctx context.Context, version string, tried []string, results map[string]canaryResult) {
	var failed []string
	for _, m := range tried {
		if !results[m].OK {
			failed = append(failed, m)
		}
	}
	if len(failed) == 0 {
		return
	}
	now := d.now()
	r := d.store.Read(ctx)
	agents, err := r.ListAgents("")
	if err != nil {
		return
	}
	leads := map[string]*v1.Agent{}
	usesClaude := map[string]bool{}
	for _, a := range agents {
		if stopped(a) {
			continue
		}
		if a.Role == v1.AgentRole_AGENT_ROLE_ROOT {
			leads[a.RunId] = a
		} else if a.Kind == claude.Kind {
			usesClaude[a.RunId] = true
		}
	}
	key := canaryAlertKey + "-" + version
	body := fmt.Sprintf("[mesh alert canary claude %s] Claude Code %s failed the Go canary on %s: %s. "+
		"Go picks skip the failed models until the hold lapses, when the daemon tries them again. Nothing for you to send.",
		version, version, strings.Join(failed, ", "), canaryDetails(failed, results))
	for runID, lead := range leads {
		if !usesClaude[runID] || !d.claimReserveAlert(runID, key, now, now.Add(24*time.Hour)) {
			continue
		}
		var delivered bool
		err := d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error {
			cur, err := tx.GetAgent(lead.Id)
			if err != nil || stopped(cur) {
				return nil
			}
			if _, err := storeMessage(tx, cur, v1.MessageType_MESSAGE_TYPE_INFO, body); err != nil {
				return err
			}
			delivered = true
			return nil
		})
		if err != nil || !delivered {
			d.unclaimReserveAlert(runID, key)
			continue
		}
		d.deliverSoon(lead.Id)
	}
}

func canaryDetails(models []string, results map[string]canaryResult) string {
	var parts []string
	for _, m := range models {
		if res := results[m]; !res.OK {
			parts = append(parts, m+": "+res.Detail)
		}
	}
	return strings.Join(parts, "; ")
}
