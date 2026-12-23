package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"time"

	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/agy"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/codex"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/cursor"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/client"
	"github.com/Luisotee/agent-mesh/daemon/internal/probe"
)

// One-shot call backends (llm.go): how one routed pick is reached for a single prompt. A local engine is called over
// its OpenAI-compatible HTTP API; everything else through a CLI's headless one-shot mode, with no tools, no mesh
// identity, no ssh agent and no provider credentials its model doesn't use. OpenCode's own gateway is never called
// by the daemon's HTTP client: its free models are for OpenCode itself and its Go models for coding agents
// (opencode.ai/docs/zen, /docs/go), so they go through `opencode run` or, for Go, Claude Code's gateway.

// oneShotReq is one prompt for a backend.
type oneShotReq struct {
	System, Prompt string
	Schema         string // JSON Schema text; "" for a text answer
	Effort         string
	MaxOutput      int
	Images         []callImage // sent with the prompt; a backend that can't take them is never picked for them
}

// oneShotOut is a backend's answer and what it reported spending.
type oneShotOut struct {
	Text       string
	Structured string // the JSON a native schema produced, when the backend has one
	In, Out    int64
	Reasoning  int64 // of Out, when the backend says
	Cost       float64
}

// oneShotBackend is one candidate's way in.
type oneShotBackend struct {
	kind, model string // as the pick names it, for the record and for a hold
	effort      string
	via         string // "http" or "cli"
	engine      string // the local engine, for its slot
	native      bool   // takes the schema itself
	argvPrompt  bool   // the prompt goes in argv (its size is bounded)
	run         func(ctx context.Context, q oneShotReq) (oneShotOut, error)
}

// argvPromptMax is the most text a backend that takes its prompt in argv may be given: Linux bounds one argument at
// 128 KiB, Windows a whole command line at 32K characters.
func argvPromptMax() int {
	if goruntime.GOOS == "windows" {
		return 30000
	}
	return 120000
}

// errNoOneShot is a candidate with no one-shot way in on this host; its text is the reason.
type errNoOneShot struct{ why string }

func (e errNoOneShot) Error() string { return e.why }

// oneShotBackendFor is the way a pick (a CLI kind and its route id) is reached for one prompt, or why it can't be.
func (d *Daemon) oneShotBackendFor(ctx context.Context, kind, model, effort string, goUsable func() string) (oneShotBackend, error) {
	b := oneShotBackend{kind: kind, model: model, effort: effort, via: "cli"}
	if isLocalModel(model) {
		spec, v, ok := d.localSpec(model)
		if !ok {
			return b, errNoOneShot{d.localDownReason(model)}
		}
		b.kind, b.via, b.engine, b.native = "local", "http", v.name, true
		base, served := spec.BaseURL, spec.ServedID
		if served == "" {
			served = localServedID(model)
		}
		b.run = func(ctx context.Context, q oneShotReq) (oneShotOut, error) {
			return localChat(ctx, base, served, q)
		}
		return b, nil
	}
	if goModel(kind, model) {
		// OpenCode Go: through Claude Code's gateway (a coding agent, as Go asks), else OpenCode 1.x's `run`.
		if reason := goUsable(); reason == "" {
			b.kind, b.native = claude.Kind, true
			b.run = func(ctx context.Context, q oneShotReq) (oneShotOut, error) {
				return d.claudeOneShot(ctx, model, true, q)
			}
			b.kind = kind // recorded and held as the OpenCode Go model it is
			return b, nil
		} else if why := d.openCodeOneShotBlocked(ctx); why != "" {
			return b, errNoOneShot{"OpenCode Go " + bareGoModel(model) + ": Claude Code's gateway can't take it (" + reason + "), and " + why}
		}
		b.argvPrompt = true
		b.run = func(ctx context.Context, q oneShotReq) (oneShotOut, error) {
			return d.openCodeOneShot(ctx, model, q)
		}
		return b, nil
	}
	if reason := d.cliSkipReason(kind); reason != "" {
		return b, errNoOneShot{kind + ": " + reason}
	}
	switch kind {
	case claude.Kind:
		b.native = true
		b.run = func(ctx context.Context, q oneShotReq) (oneShotOut, error) {
			return d.claudeOneShot(ctx, model, false, q)
		}
	case opencode.Kind:
		if why := d.openCodeOneShotBlocked(ctx); why != "" {
			return b, errNoOneShot{why}
		}
		b.argvPrompt = true
		b.run = func(ctx context.Context, q oneShotReq) (oneShotOut, error) { return d.openCodeOneShot(ctx, model, q) }
	case agy.Kind:
		id := model
		if got, _ := d.resolveAgyModelDisplay(ctx, model, effort, true); got != "" {
			id = got
		}
		b.argvPrompt = true
		b.run = func(ctx context.Context, q oneShotReq) (oneShotOut, error) { return d.agyOneShot(ctx, id, q) }
	case cursor.Kind:
		b.argvPrompt = true
		b.run = func(ctx context.Context, q oneShotReq) (oneShotOut, error) { return d.grokOneShot(ctx, model, q) }
	case codex.Kind:
		b.native = true
		b.run = func(ctx context.Context, q oneShotReq) (oneShotOut, error) { return d.codexOneShot(ctx, model, q) }
	default:
		return b, errNoOneShot{kind + " has no headless one-shot mode"}
	}
	return b, nil
}

// promptWithSchema is the one text a backend with no system flag or no schema flag is given: the system prompt, the
// schema to answer by (when the backend can't take it itself), then the prompt.
func promptWithSchema(q oneShotReq, system, schema bool) string {
	var b strings.Builder
	if system && q.System != "" {
		b.WriteString(q.System)
		b.WriteString("\n\n")
	}
	if schema && q.Schema != "" {
		b.WriteString("Answer with only a JSON value that matches this JSON Schema, and nothing else (no prose, no code fence):\n")
		b.WriteString(q.Schema)
		b.WriteString("\n\n")
	}
	b.WriteString(q.Prompt)
	return argvSafe(b.String())
}

// argvSafe keeps a prompt given in argv from reading as an option: one that starts with a dash gets a line before it.
func argvSafe(s string) string {
	if strings.HasPrefix(strings.TrimLeft(s, " \t\r\n"), "-") {
		return "Prompt:\n" + s
	}
	return s
}

// reasoningBudget is the most reasoning tokens a local engine may spend on an answer at an effort (0: no limit), at
// most three quarters of the caller's output cap. The effort alone does not bound a small model: at `low` one reasoned
// for 20,000 tokens before a 1,000-token answer.
func reasoningBudget(effort string, maxOutput int) int {
	n := 16384 // high, or no effort picked
	switch effort {
	case "max":
		return 0
	case "low":
		n = 4096
	case "medium":
		n = 8192
	case "xhigh":
		n = 32768
	}
	if maxOutput > 0 {
		n = min(n, max(1, maxOutput*3/4))
	}
	return n
}

// localChat is one chat completion on a local engine's OpenAI-compatible API.
func localChat(ctx context.Context, base, served string, q oneShotReq) (oneShotOut, error) {
	var out oneShotOut
	msgs := []map[string]any{}
	if q.System != "" {
		msgs = append(msgs, map[string]any{"role": "system", "content": q.System})
	}
	var user any = q.Prompt
	if len(q.Images) > 0 {
		user = openAIImageContent(q)
	}
	msgs = append(msgs, map[string]any{"role": "user", "content": user})
	body := map[string]any{"model": served, "messages": msgs, "stream": false}
	if q.MaxOutput > 0 {
		body["max_tokens"] = q.MaxOutput
	}
	if q.Effort != "" {
		body["reasoning_effort"] = q.Effort
	}
	if q.Schema != "" {
		body["response_format"] = map[string]any{"type": "json_schema",
			"json_schema": map[string]any{"name": "answer", "strict": true, "schema": json.RawMessage(q.Schema)}}
	}
	budget := reasoningBudget(q.Effort, q.MaxOutput)
	if budget > 0 {
		body["reasoning_budget_tokens"] = budget // Basalt, llama.cpp
		body["thinking_token_budget"] = budget   // vLLM
	}
	status, b, err := postChat(ctx, base, body)
	if err == nil && status == http.StatusBadRequest && budget > 0 {
		// A server may refuse the budget (vLLM does without a reasoning parser): once more without it.
		delete(body, "reasoning_budget_tokens")
		delete(body, "thinking_token_budget")
		status, b, err = postChat(ctx, base, body)
	}
	if err != nil {
		return out, err
	}
	if status != http.StatusOK {
		return out, fmt.Errorf("the engine answered %d: %s", status, lastChars(strings.TrimSpace(string(b)), 500))
	}
	var res struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int64 `json:"prompt_tokens"`
			CompletionTokens int64 `json:"completion_tokens"`
			Details          struct {
				ReasoningTokens int64 `json:"reasoning_tokens"`
			} `json:"completion_tokens_details"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(b, &res); err != nil {
		return out, fmt.Errorf("unreadable answer: %s", lastChars(string(b), 300))
	}
	if len(res.Choices) == 0 {
		return out, errors.New("the engine answered no choice")
	}
	out.Text = res.Choices[0].Message.Content
	out.In, out.Out, out.Reasoning = res.Usage.PromptTokens, res.Usage.CompletionTokens, res.Usage.Details.ReasoningTokens
	if q.Schema != "" {
		out.Structured = strings.TrimSpace(out.Text)
	}
	return out, nil
}

// postChat posts one chat completion and returns the status and body.
func postChat(ctx context.Context, base string, body map[string]any) (int, []byte, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(base, "/")+"/chat/completions", bytes.NewReader(raw))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req) //nolint:gosec // G107: the URL is the user's own `local.engines` entry, a loopback or private address
	if err != nil {
		return 0, nil, fmt.Errorf("the engine did not answer: %w", err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	return resp.StatusCode, b, err
}

// oneShotEnv is a headless CLI turn's environment: no mesh identity, never the device token, no ssh agent, and no
// provider credentials the model does not use.
func (d *Daemon) oneShotEnv(kind, model string) []string {
	env := d.cliBaseEnv()
	for k := range env {
		if strings.HasPrefix(k, "AGENT_MESH_") {
			delete(env, k)
		}
	}
	env[client.NoDeviceEnv] = "1"
	delete(env, "SSH_AUTH_SOCK")
	withholdProviderEnv(env, kind, model, d.rt.cfg.Env)
	return envSlice(env)
}

// oneShotDir is the empty folder a headless CLI turn runs in.
func (d *Daemon) oneShotDir(kind string) (string, error) {
	dir := filepath.Join(d.cfg.StateDir, "llm", kind)
	return dir, os.MkdirAll(dir, 0o700)
}

// probeOneShot runs a headless CLI turn as a probe (it can never open a login) and returns its output.
func (d *Daemon) probeOneShot(ctx context.Context, kind, bin string, args []string, stdin []byte, env []string) (string, error) {
	dir, err := d.oneShotDir(kind)
	if err != nil {
		return "", err
	}
	timeout := time.Hour
	if dl, ok := ctx.Deadline(); ok {
		timeout = time.Until(dl)
	}
	out, err := probe.Run(ctx, probe.Spec{Bin: bin, Args: args, Stdin: stdin, Env: env, Cwd: dir, Dir: d.paths.Probe(), Timeout: timeout})
	if errors.Is(err, probe.ErrLoginNeeded) {
		if kind == agy.Kind {
			d.noteAgyLogin("")
		}
		return "", errors.New(kind + " needs a login")
	}
	if err != nil {
		return string(out), fmt.Errorf("the run failed: %s", lastChars(strings.TrimSpace(string(out)+" "+err.Error()), 1000))
	}
	return string(out), nil
}

// claudeOneShot is one `claude -p` turn: no tools, no settings, no saved session, the prompt on stdin, the system
// prompt as Claude Code's own, and the schema as `--json-schema` (Claude Code checks the answer against it).
func (d *Daemon) claudeOneShot(ctx context.Context, model string, onGo bool, q oneShotReq) (oneShotOut, error) {
	var out oneShotOut
	env, flag, work, err := d.claudeHeadlessEnv(ctx, model, onGo)
	if err != nil {
		return out, err
	}
	env[client.NoDeviceEnv] = "1"
	delete(env, "SSH_AUTH_SOCK")
	if n := argvPromptMax(); len(q.System) > n || len(q.Schema) > n {
		return out, errors.New("the system prompt or schema is too long to pass as an argument")
	}
	args := []string{"-p", "--model", flag, "--tools", "", "--setting-sources", "", "--strict-mcp-config",
		"--no-session-persistence", "--output-format", "json"}
	stdin := []byte(q.Prompt)
	if len(q.Images) > 0 {
		// Images go in as stream-json user turns on stdin; the answer comes back as stream-json too.
		args = []string{"-p", "--model", flag, "--tools", "", "--setting-sources", "", "--strict-mcp-config",
			"--no-session-persistence", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose"}
		if stdin, err = claudeStreamInput(q); err != nil {
			return out, err
		}
	}
	if q.System != "" {
		args = append(args, "--system-prompt="+q.System)
	}
	if q.Schema != "" {
		args = append(args, "--json-schema="+q.Schema)
	}
	// A Go model's effort goes through the gateway too: without the flag Claude Code asks for `high`.
	if q.Effort != "" {
		args = append(args, "--effort", q.Effort)
	}
	timeout := time.Hour
	if dl, ok := ctx.Deadline(); ok {
		timeout = time.Until(dl)
	}
	raw, err := probe.Run(ctx, probe.Spec{Bin: d.claudeBin(), Args: args, Stdin: stdin, Env: envSlice(env), Cwd: work,
		Dir: d.paths.Probe(), Timeout: timeout})
	if errors.Is(err, probe.ErrLoginNeeded) {
		return out, errors.New("claude needs a login")
	}
	if err != nil {
		return out, fmt.Errorf("the run failed: %s", lastChars(strings.TrimSpace(string(raw)+" "+err.Error()), 1000))
	}
	var res claudeHeadlessResult
	if len(q.Images) > 0 {
		res, err = parseClaudeStreamResult(string(raw))
	} else {
		res, err = parseClaudeHeadless(string(raw))
	}
	if err != nil {
		return out, err
	}
	out.Text = res.Result
	if len(res.StructuredOutput) > 0 && string(res.StructuredOutput) != "null" {
		out.Structured = string(res.StructuredOutput)
	}
	out.In = res.Usage.InputTokens + res.Usage.CacheReadInputTokens + res.Usage.CacheCreationInputTokens
	out.Out, out.Reasoning, out.Cost = res.Usage.OutputTokens, res.Usage.OutputTokensDetails.ThinkingTokens, res.TotalCostUSD
	return out, nil
}

// openCodeOneShotBlocked says why `opencode run` can't take a one-shot turn here ("" when it can): OpenCode 2's
// `run` takes neither `--pure` nor `OPENCODE_PERMISSION`, so its tools could not be denied.
func (d *Daemon) openCodeOneShotBlocked(ctx context.Context) string {
	if reason := d.cliSkipReason(opencode.Kind); reason != "" {
		return "opencode " + reason
	}
	version := d.cliVersionOf(ctx, opencode.Kind, 20*time.Second)
	if opencode.VersionOf(version) == "" {
		return "opencode --version gave no version"
	}
	if opencode.LineOfVersion(version) == opencode.LineV2 {
		return "OpenCode 2 has no headless turn with its tools denied (`opencode run` takes no --pure and no OPENCODE_PERMISSION)"
	}
	return ""
}

// openCodeOneShot is one `opencode run --pure` turn on OpenCode 1.x with every tool denied (opencodeHeadlessTurn's
// rules); OpenCode has no system or schema flag, so both go into the one message.
func (d *Daemon) openCodeOneShot(ctx context.Context, model string, q oneShotReq) (oneShotOut, error) {
	var out oneShotOut
	bin, ok := d.cliBinary(opencode.Kind)
	if !ok {
		return out, errors.New("opencode is not installed on this host")
	}
	env := d.cliBaseEnv()
	for k := range env {
		if strings.HasPrefix(k, "AGENT_MESH_") {
			delete(env, k)
		}
	}
	env[client.NoDeviceEnv] = "1"
	env["OPENCODE_PERMISSION"] = headlessDenyAll
	delete(env, "SSH_AUTH_SOCK")
	withholdProviderEnv(env, opencode.Kind, model, nil)
	args := []string{"run", "--pure", "-m", model}
	if slices.Contains(d.levelsFor(ctx, d.store.Read(ctx), opencode.Kind, model), q.Effort) {
		args = append(args, "--variant", q.Effort)
	}
	args = append(args, promptWithSchema(q, true, true))
	raw, err := d.probeOneShot(ctx, opencode.Kind, bin, args, nil, envSlice(env))
	if err != nil {
		return out, err
	}
	out.Text = cleanOpenCodeAnswer(raw)
	return out, nil
}

// agyOneShot is one `agy -p` turn on the daemon's own agy login, as a probe; any tool call is denied (no
// `--dangerously-skip-permissions`). agy has no system or schema flag.
func (d *Daemon) agyOneShot(ctx context.Context, model string, q oneShotReq) (oneShotOut, error) {
	var out oneShotOut
	if d.agyProbeBlocked("") {
		return out, errors.New("agy is not logged in on this host")
	}
	bin, ok := d.agyBinary()
	if !ok {
		return out, errors.New("agy is not installed on this host")
	}
	raw, err := d.probeOneShot(ctx, agy.Kind, bin, []string{"--model", model, "-p", promptWithSchema(q, true, true)}, nil, d.oneShotEnv(agy.Kind, model))
	if err != nil {
		return out, err
	}
	out.Text = strings.TrimSpace(raw)
	return out, nil
}

// grokOneShot is one Grok Build (`cursor` kind) single turn in plan permission mode, which runs no edit or command.
func (d *Daemon) grokOneShot(ctx context.Context, model string, q oneShotReq) (oneShotOut, error) {
	var out oneShotOut
	bin, ok := d.cliBinary(cursor.Kind)
	if !ok {
		return out, errors.New("the Grok Build CLI is not installed on this host")
	}
	args := []string{"--permission-mode", "plan", "--output-format", "json"}
	if model != "" && model != "auto" {
		args = append(args, "--model", model)
	}
	if q.Effort != "" {
		args = append(args, "--effort", q.Effort)
	}
	if len(q.Images) > 0 {
		dir, err := os.MkdirTemp("", "mesh-llm-grok-")
		if err != nil {
			return out, err
		}
		defer os.RemoveAll(dir)
		paths, err := writeCallImages(dir, q.Images)
		if err != nil {
			return out, err
		}
		for _, p := range paths {
			args = append(args, "--image", p)
		}
	}
	args = append(args, "-p", promptWithSchema(q, true, true))
	raw, err := d.probeOneShot(ctx, cursor.Kind, bin, args, nil, d.oneShotEnv(cursor.Kind, model))
	if err != nil {
		return out, err
	}
	text, err := grokAnswer(raw)
	if err != nil {
		return out, err
	}
	out.Text = text
	return out, nil
}

// grokAnswer is the answer of a `--output-format json` single turn: its `result` (or `text`) field when the output
// is such an object, else the output itself.
func grokAnswer(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	var v struct {
		Result  *string `json:"result"`
		Text    *string `json:"text"`
		IsError bool    `json:"is_error"`
	}
	if json.Unmarshal([]byte(s), &v) == nil {
		answer := ""
		switch {
		case v.Result != nil:
			answer = *v.Result
		case v.Text != nil:
			answer = *v.Text
		}
		if v.IsError {
			return "", fmt.Errorf("the run reported an error: %s", lastChars(firstNonEmpty(answer, s), 1000))
		}
		if v.Result != nil || v.Text != nil {
			return answer, nil
		}
	}
	return s, nil
}

// codexOneShot is one `codex exec` turn: ephemeral, the user's config left out (its login still used), a read-only
// sandbox, the prompt on stdin and the schema as `--output-schema`; the last message is read from its file.
func (d *Daemon) codexOneShot(ctx context.Context, model string, q oneShotReq) (oneShotOut, error) {
	var out oneShotOut
	bin, ok := d.cliBinary(codex.Kind)
	if !ok {
		return out, errors.New("codex is not installed on this host")
	}
	dir, err := os.MkdirTemp("", "mesh-llm-codex-")
	if err != nil {
		return out, err
	}
	defer os.RemoveAll(dir)
	last := filepath.Join(dir, "last.txt")
	args := []string{"exec", "--ephemeral", "--ignore-user-config", "--sandbox", "read-only", "--skip-git-repo-check", "-o", last}
	if model != "" && model != "auto" {
		args = append(args, "-m", model)
	}
	paths, err := writeCallImages(dir, q.Images)
	if err != nil {
		return out, err
	}
	for _, p := range paths {
		args = append(args, "-i", p)
	}
	if q.Effort != "" {
		eff, _ := json.Marshal(q.Effort)
		args = append(args, "-c", "model_reasoning_effort="+string(eff))
	}
	if q.Schema != "" {
		sf := filepath.Join(dir, "schema.json")
		if err := os.WriteFile(sf, []byte(q.Schema), 0o600); err != nil {
			return out, err
		}
		args = append(args, "--output-schema", sf)
	}
	args = append(args, "-")
	if _, err := d.probeOneShot(ctx, codex.Kind, bin, args, []byte(promptWithSchema(q, true, false)), d.oneShotEnv(codex.Kind, model)); err != nil {
		return out, err
	}
	b, err := os.ReadFile(last) //nolint:gosec // G304: a file in the temp folder made just above
	if err != nil {
		return out, fmt.Errorf("codex wrote no answer: %w", err)
	}
	out.Text = strings.TrimSpace(string(b))
	if q.Schema != "" {
		out.Structured = out.Text
	}
	return out, nil
}
