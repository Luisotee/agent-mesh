// Package copilot is the adapter for the GitHub Copilot CLI (`copilot`), design §22 of docs/design.md. Copilot
// fires no hooks, so its turns are read from the events file it writes for every session
// (`$COPILOT_HOME/session-state/<id>/events.jsonl`); its session id is chosen at launch (`--session-id`, new or
// reopened), so it has no session lookup; a read-only or planning agent runs under `--deny-tool` rules.
package copilot

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1/adapterv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/inputbox"
)

// Kind is the adapter's kind.
const Kind = "copilot"

// VerifiedVersions are the Copilot CLI versions the adapter was checked against.
var VerifiedVersions = []string{"1.0.115"}

// AutoModel is the model name that lets Copilot route each prompt; it refuses an effort and takes a routing
// profile instead.
const (
	AutoModel = "auto"
	AutoTier  = "intelligence"
)

// Holds: how long a Copilot limit keeps the kind out of review slots and tier chains when it names no reset.
const (
	// QuotaHold is for a 402 (its monthly quota): Copilot states no reset time.
	QuotaHold = 24 * time.Hour
	// PolicyHold is for a 403 policy refusal: an admin has to change a setting, so it is retried hourly.
	PolicyHold = time.Hour
	// RateHold is for a screen rate limit that names no reset: the longest window, as bin/mesh's
	// LIMIT_UNKNOWN_RESET counted any CLI whose reset it could not read.
	RateHold = 5 * time.Hour
)

// publishCommands are the shell commands a read-only or planning agent may not run (the other adapters' list).
var publishCommands = []string{
	"git push", "gh pr review", "gh pr comment", "gh pr merge", "gh pr edit", "gh pr close",
	"gh pr create", "gh pr ready", "gh pr reopen", "gh issue comment", "gh issue create", "gh issue close",
	"gh issue edit", "gh release create", "gh repo delete",
}

// DenyRules are the `--deny-tool` rules of a read-only or planning agent: no `write` tool (it writes its report
// or plan under $(mesh dir) with the shell, or sends it with `--body`) and no publishing. A shell rule needs
// `:*` to match the command with any arguments: Copilot ignores a bare `shell(gh pr comment)`.
func DenyRules() []string {
	rules := []string{"write"}
	for _, c := range publishCommands {
		rules = append(rules, "shell("+c+":*)")
	}
	return rules
}

// SecretRules are the `--deny-tool` rules every agent runs under: no `read` or `write` of the daemon's secret paths
// (adapter.SecretPaths: the key of the stored secrets, the scratch folders of brokered runs, the host links). A rule
// with a path does not apply to a shell command (`copilot help permissions`), so `cat` is not stopped: this is the
// file tools' guard, as the other CLIs' are. Each agent's token (adapter.SecretGlobs) is not named: whether a
// Copilot rule takes a pattern is not live-checked.
func SecretRules(env map[string]string) []string {
	var rules []string
	for _, p := range adapter.SecretPaths(env) {
		for _, tool := range []string{"read", "write"} {
			rules = append(rules, tool+"("+p+")", tool+"("+p+"/**)")
		}
	}
	return rules
}

// KillRules are the `--deny-tool` rules every agent runs under: no kill by pattern (`pkill`, `killall`), which on a
// shared host signals other sessions' processes too. We hook only Copilot's own question (HooksJSON), so a prefix rule is all it has: it
// misses `kill $(pgrep …)` and what `cmd.exe /c` or `powershell.exe` runs, which the protocol's rule covers (whether it matches `sudo pkill` or `/usr/bin/pkill` is not live-checked).
// taskkill is refused whole, since a rule can't tell its /IM from its /PID: `Stop-Process -Id` is left for a PID.
func KillRules() []string {
	return []string{"shell(pkill:*)", "shell(killall:*)", "shell(killall5:*)", "shell(taskkill:*)", "shell(taskkill.exe:*)"}
}

// Adapter is the Copilot CLI adapter.
type Adapter struct {
	adapterv1connect.UnimplementedCliAdapterServiceHandler
	// NewSessionID picks a launch's conversation id; tests may fix it.
	NewSessionID func() string
}

// New returns the adapter.
func New() *Adapter { return &Adapter{NewSessionID: func() string { return uuid.NewString() }} }

var _ adapter.Adapter = (*Adapter)(nil)

// Describe says what the adapter is: no hooks that report (the one it has answers its question, questions.go) and no startup hook (the daemon marks it idle once its first
// output settles), and no session lookup (the id is its own).
func (a *Adapter) Describe(context.Context, *connect.Request[adapterv1.DescribeRequest]) (*connect.Response[adapterv1.DescribeResponse], error) {
	return connect.NewResponse(&adapterv1.DescribeResponse{Kind: Kind, DisplayName: "GitHub Copilot",
		VerifiedVersions: VerifiedVersions, Capabilities: []string{"session-id", capTranscript}}), nil
}

// DecodeHook returns empty: no Copilot hook reports.
func (a *Adapter) DecodeHook(context.Context, *connect.Request[adapterv1.DecodeHookRequest]) (*connect.Response[adapterv1.DecodeHookResponse], error) {
	return connect.NewResponse(&adapterv1.DecodeHookResponse{}), nil
}

// DescribeModel returns empty: Copilot's model ids do not encode an effort.
func (a *Adapter) DescribeModel(context.Context, *connect.Request[adapterv1.DescribeModelRequest]) (*connect.Response[adapterv1.DescribeModelResponse], error) {
	return connect.NewResponse(&adapterv1.DescribeModelResponse{}), nil
}

// LookupSession returns empty: the session id is chosen in PlanLaunch.
func (a *Adapter) LookupSession(context.Context, *connect.Request[adapterv1.LookupSessionRequest]) (*connect.Response[adapterv1.LookupSessionResponse], error) {
	return connect.NewResponse(&adapterv1.LookupSessionResponse{}), nil
}

// ModelArgs are the model flags: Auto picks the model per prompt and takes a routing profile; a named model
// takes its effort.
func ModelArgs(model, effort string) []string {
	if model == "" {
		return nil
	}
	if model == AutoModel {
		return []string{"--model", model, "--auto-tier", AutoTier}
	}
	args := []string{"--model", model}
	if effort != "" {
		args = append(args, "--reasoning-effort", effort)
	}
	return args
}

// PlanLaunch builds the command. The session id goes in `--session-id` for a first launch and a reopen alike (it
// starts a session with that id, and reopens it after), so a switch of model keeps the conversation. Each deny
// rule is its own `--deny-tool=<rule>`: the flag takes several values, so the `=` form can't swallow the flag
// after it, and a deny rule wins over `--yolo`.
func (a *Adapter) PlanLaunch(_ context.Context, req *connect.Request[adapterv1.PlanLaunchRequest]) (*connect.Response[adapterv1.PlanLaunchResponse], error) {
	m := req.Msg
	bin := m.Binary
	if bin == "" {
		bin = "copilot"
	}
	sid := m.ResumeSessionId
	if m.Standalone {
		if sid == "" {
			return nil, errors.New("standalone launch requires resume_session_id")
		}
		argv := append([]string{bin, "--session-id", sid}, ModelArgs(m.Model, m.Effort)...)
		argv = append(argv, m.ExtraArgs...)
		env := map[string]string{}
		for k, v := range m.Env {
			env[k] = v
		}
		return connect.NewResponse(&adapterv1.PlanLaunchResponse{Argv: argv, Env: env, SessionId: sid}), nil
	}
	if sid == "" {
		sid = a.NewSessionID()
	}
	env := map[string]string{}
	for k, v := range m.Env {
		env[k] = v
	}
	// A conversation Copilot no longer keeps starts fresh under the same id instead of failing the reopen: the
	// daemon tells the agent, and attaches its last task (tellContextLost).
	missing := m.ResumeSessionId != "" && m.ResumeSessionId == sid
	if missing {
		if _, err := os.Stat(EventsPath(env, sid)); err == nil {
			missing = false
		}
	}
	argv := []string{bin}
	for _, rule := range KillRules() {
		argv = append(argv, "--deny-tool="+rule)
	}
	for _, rule := range SecretRules(m.Env) {
		argv = append(argv, "--deny-tool="+rule)
	}
	if adapter.ReadOnly(m.Role) || m.DenyEdits {
		for _, rule := range DenyRules() {
			argv = append(argv, "--deny-tool="+rule)
		}
	}
	// An asker or a reviewer can sit on a PR head nobody trusted. Copilot has no flag for the project's settings, hooks,
	// MCP and LSP servers (checked live on 1.0.117): the flags drop what they can, and `readOnlyFiles` neutralizes the rest.
	if adapter.Fenced(m.Role) {
		argv = append(argv, "--no-custom-instructions", "--no-experimental", "--no-bash-env")
	}
	argv = append(argv, "--session-id", sid)
	argv = append(argv, ModelArgs(m.Model, m.Effort)...)
	if m.SkipPermissions {
		argv = append(argv, "--yolo")
	}
	argv = append(argv, m.ExtraArgs...) // the agent's own (`Agent.launch_args`), last
	var files []*adapterv1.WorktreeFile
	if adapter.Fenced(m.Role) {
		files = readOnlyFiles(m.Cwd, m.Repo)
	} else if len(m.HookArgv) > 0 {
		content, err := HooksJSON(m.HookArgv)
		if err != nil {
			return nil, err
		}
		files = append(files, &adapterv1.WorktreeFile{Path: ".github/hooks/agent-mesh.json", Content: content, Mode: 0o600, GitExclude: true})
	}
	return connect.NewResponse(&adapterv1.PlanLaunchResponse{Argv: argv, Env: env, SessionId: sid, ResumeMissing: missing, WorktreeFiles: files}), nil
}

// readOnlyFiles are the files of a read-only agent's own worktree (never the main checkout) that make a PR head's
// project config run nothing. `disableAllHooks` in `.github/copilot/settings.local.json` stops the hooks of all four
// places Copilot reads them from (`.github/hooks/*.json`, `.github/copilot/settings.json`, `.claude/settings.json`,
// `.claude/settings.local.json`) even when a repo file says otherwise; the rest are blanked when the head has them
// (`enabledPlugins` and `extraKnownMarketplaces` auto-install plugins on folder trust, `.mcp.json` and
// `.github/mcp.json` start MCP servers, `.github/lsp.json` language servers).
func readOnlyFiles(cwd, repo string) []*adapterv1.WorktreeFile {
	if !adapter.FencedWorktree(cwd, repo) {
		return nil
	}
	files := []*adapterv1.WorktreeFile{{
		Path: ".github/copilot/settings.local.json", Content: []byte(`{"disableAllHooks":true}` + "\n"), Mode: 0o600, GitExclude: true,
	}}
	for _, f := range []struct{ rel, content string }{
		{".github/copilot/settings.json", `{"disableAllHooks":true}`},
		{".claude/settings.json", `{}`},
		{".claude/settings.local.json", `{}`},
		{".mcp.json", `{"mcpServers":{}}`},
		{".github/mcp.json", `{"mcpServers":{}}`},
		{".github/lsp.json", `{"lspServers":{}}`},
	} {
		if nf := adapter.NeutralFile(cwd, f.rel, f.content+"\n"); nf != nil {
			files = append(files, nf)
		}
	}
	return files
}

// ReadInputBox reads the input box from a repaint: Copilot's `┃` gutter box between `╻▄▄` and `╹▀▀`, its
// placeholder dim.
func (a *Adapter) ReadInputBox(_ context.Context, req *connect.Request[adapterv1.ReadInputBoxRequest]) (*connect.Response[adapterv1.ReadInputBoxResponse], error) {
	return connect.NewResponse(adapter.ReadInputBox(req.Msg, inputbox.Copilot)), nil
}

// ── session events ──

// Home is Copilot's state folder: $COPILOT_HOME, else ~/.copilot.
func Home(env map[string]string) string {
	if h := env["COPILOT_HOME"]; h != "" {
		return h
	}
	home := env["HOME"]
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	return filepath.Join(home, ".copilot")
}

// EventsPath is the file Copilot writes every event of a session to.
func EventsPath(env map[string]string, sessionID string) string {
	return filepath.Join(Home(env), "session-state", sessionID, "events.jsonl")
}

// tailBytes is how much of the events file's end is read: the newest turn is what matters.
const tailBytes = 1 << 18

// Event is one line of events.jsonl, the fields the adapter reads.
type Event struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	Timestamp string          `json:"timestamp"`
	Data      json.RawMessage `json:"data"`
}

type eventData struct {
	Content      string            `json:"content"`
	ToolRequests []json.RawMessage `json:"toolRequests"`
	ToolCallID   string            `json:"toolCallId"`
	ToolName     string            `json:"toolName"`
	ErrorType    string            `json:"errorType"`
	ErrorCode    string            `json:"errorCode"`
	StatusCode   int               `json:"statusCode"`
	Message      string            `json:"message"`
}

func (e Event) data() eventData {
	var d eventData
	_ = json.Unmarshal(e.Data, &d)
	return d
}

// Time is when the event was written (zero when it carries no readable timestamp).
func (e Event) Time() time.Time {
	t, err := time.Parse(time.RFC3339Nano, e.Timestamp)
	if err != nil {
		return time.Time{}
	}
	return t
}

// ReadEvents reads the events in the last tailBytes of an events file, skipping a line that is not JSON (and a
// first line cut by the tail). A missing file is no events.
func ReadEvents(path string) ([]Event, error) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	cut := false
	if st.Size() > tailBytes {
		if _, err := f.Seek(st.Size()-tailBytes, io.SeekStart); err != nil {
			return nil, err
		}
		cut = true
	}
	var out []Event
	r := bufio.NewReaderSize(f, int(min(st.Size(), tailBytes)))
	for first := true; ; first = false {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 && !(first && cut) {
			var e Event
			if json.Unmarshal(line, &e) == nil && e.Type != "" {
				out = append(out, e)
			}
		}
		if err != nil {
			break
		}
	}
	return out, nil
}

// Limit is a limit Copilot answered a turn with.
type Limit struct {
	Message string
	// Hold is how long to count Copilot out: Copilot names no reset time.
	Hold time.Duration
	// Policy marks a 403 refusal by the account's Copilot policy rather than a quota.
	Policy bool
	// PerModel marks a rate limit on the model the agent runs ("the rate limit for this model"): the account's
	// other models are free. Every other limit is on the whole account.
	PerModel bool
	At       time.Time
}

var policyRE = regexp.MustCompile(`(?i)not authorized to use this Copilot feature|access denied by Copilot policy`)

// ClassifyError reads a `session.error` event as a limit: a 402 (`errorType` quota, `errorCode`
// quota_exceeded, or `statusCode` 402: the monthly quota) or a 403 policy refusal. Anything else is no limit.
func ClassifyError(e Event) (Limit, bool) {
	if e.Type != "session.error" {
		return Limit{}, false
	}
	d := e.data()
	switch {
	case d.ErrorType == "quota" || d.StatusCode == 402 || d.ErrorCode == "quota_exceeded":
		return Limit{Message: firstLine(d.Message, "quota exceeded"), Hold: QuotaHold, At: e.Time()}, true
	case policyRE.MatchString(d.Message):
		return Limit{Message: firstLine(d.Message, "access denied by Copilot policy"), Hold: PolicyHold, Policy: true, At: e.Time()}, true
	}
	return Limit{}, false
}

func firstLine(s, otherwise string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	if len(s) > 300 {
		s = s[:300]
	}
	if s == "" {
		return otherwise
	}
	return s
}

// Status is what a session's events say its agent is doing.
type Status struct {
	// State is "working" (a prompt got in, no final answer yet), "idle" (the newest prompt was answered) or ""
	// (no prompt yet).
	State string
	// Key identifies the newest event that decided State, so a poll acts once per change.
	Key string
	// Limit is the newest limit error with no user or assistant message after it: the session is stopped at it.
	Limit *Limit
	// AnsweredAt is when the newest assistant message with text was written, and PromptAt when the prompt it
	// answers was typed (zero when that prompt is out of the events read). A hold set after PromptAt says nothing
	// of the answer: the turn began before the limit did.
	AnsweredAt, PromptAt time.Time
	// Asking is the id of an open ask_user call: the question is with the daemon's card, or at the terminal.
	Asking string
}

// Inspect reads the state of a session from its events. A turn ends in `assistant.turn_end`, but a model call
// that asked for tools is followed by another turn: only a final answer (an assistant message with no tool
// requests) followed by its turn end means idle. The events are the tail of the file, so a turn can begin before
// them: its model calls still say it is working, and its end says it is over, whatever came before the window.
func Inspect(events []Event) Status {
	var st Status
	finalAnswer := false
	var promptAt time.Time
	for _, e := range events {
		switch e.Type {
		case "user.message":
			st.State, st.Key, st.Limit, finalAnswer, promptAt = "working", e.ID, nil, false, e.Time()
			st.Asking = ""
		case "assistant.turn_start":
			st.State, st.Key, finalAnswer = "working", e.ID, false
			st.Asking = ""
		case "tool.execution_start":
			if d := e.data(); d.ToolName == ToolAskUser {
				st.Asking = d.ToolCallID
			}
		case "tool.execution_complete":
			if e.data().ToolCallID == st.Asking {
				st.Asking = ""
			}
		case "assistant.message":
			d := e.data()
			st.Limit = nil
			if strings.TrimSpace(d.Content) != "" {
				st.AnsweredAt, st.PromptAt = e.Time(), promptAt
			}
			finalAnswer = len(d.ToolRequests) == 0
		case "assistant.turn_end":
			if finalAnswer {
				st.State, st.Key = "idle", e.ID
			}
		case "session.error":
			if l, ok := ClassifyError(e); ok {
				l := l
				st.Limit, st.Key = &l, e.ID
			}
		}
	}
	return st
}

// ── screen ──

// limitRE matches Copilot's rate-limit messages (`copilot help limits`): "You've hit the rate limit for this
// model.", "You've hit your session rate limit.", "You've reached your weekly rate limit.", "You've hit your
// rate limit." Anchored at the line start (past box and gutter glyphs) so the agent quoting one doesn't count.
var limitRE = regexp.MustCompile(`(?i)^[^A-Za-z\n]*You've (?:hit (?:your|the) .*rate limit|reached your weekly rate limit)`)

// perModelRE is the one rate-limit message about a single model; the session and weekly ones are the account's.
var perModelRE = regexp.MustCompile(`(?i)rate limit for this model`)

var resetRE = regexp.MustCompile(`(?i)(?:resets?|try again)\s+in\s+((?:\d+(?:\.\d+)?\s*[a-z]+\s*)+)`)

// Key identifies a limit line across polls: the line without its countdown ("resets in 3h 20m"), which changes
// while the line stays on the screen.
func (l Limit) Key() string {
	return strings.Join(strings.Fields(resetRE.ReplaceAllString(l.Message, "")), " ")
}

// ScreenLimit finds a rate limit or a policy refusal on the last lines of a screen.
func ScreenLimit(lines []string) (Limit, bool) {
	if len(lines) > 20 {
		lines = lines[len(lines)-20:]
	}
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if limitRE.MatchString(line) {
			hold := RateHold
			if m := resetRE.FindStringSubmatch(line); m != nil {
				if d := opencode.ParseDuration(m[1]); d > 0 {
					hold = d
				}
			}
			return Limit{Message: firstLine(line, "rate limit"), Hold: hold, PerModel: perModelRE.MatchString(line)}, true
		}
		if strings.Contains(line, "Failed to load models: access denied by Copilot policy") {
			return Limit{Message: firstLine(line, "access denied by Copilot policy"), Hold: PolicyHold, Policy: true}, true
		}
	}
	return Limit{}, false
}

// TrustDialog reports whether the screen shows the folder-trust dialog, which neither `--yolo` nor `--add-dir`
// skips (1.0.115) and which holds the session until answered. The first option ("Yes", the default) trusts the
// folder for this session only: Enter answers it and writes nothing to Copilot's config.
func TrustDialog(lines []string) bool {
	trust, option := false, false
	for _, l := range lines {
		switch {
		case strings.Contains(l, "Confirm folder trust"):
			trust = true
		case strings.Contains(l, "1. Yes") && strings.Contains(l, "❯"):
			option = true
		}
	}
	return trust && option
}

// ScreenLines converts a terminal's repaint bytes to text lines.
func ScreenLines(raw []byte) []string { return opencode.ScreenLines(raw) }
