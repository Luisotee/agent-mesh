// Package cursor is the adapter for Grok Build (formerly Cursor; the kind id stays "cursor", the way "agy"
// stands for Antigravity), driven by its `grok` CLI. Grok reads hooks from a project's `.grok/hooks/*.json`
// in Claude Code's shape, so every agent gets the mesh's hooks written into its own worktree as
// `.grok/hooks/agent-mesh.json`, and every launch passes `--trust` so those project hooks (and the project's
// MCP servers) actually load. A new session's id is chosen at launch (`-s <uuid>`), a reopen resumes it by id
// (`-r <id>`), and `--effort` is passed through. Checked live against grok 2.0.21 on the Free plan
// (2026-12-18): hook payloads (camelCase and snake_case fields side by side), a 3700-second PreToolUse hook
// timeout, deny replies, `-s`/`-r` sessions, `.cursor/mcp.json` compatibility, `grok models` and
// `grok usage --json`. Grok also reads the old `.cursor/hooks.json`, which is why the mesh no longer writes
// one: both would fire.
package cursor

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1/adapterv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter"
	"github.com/Luisotee/agent-mesh/daemon/internal/inputbox"
)

// Kind is the adapter's kind. It stays "cursor" (the product is now Grok Build) so stored agents, settings
// keys, feed routes and model pins keep resolving; "grok" is accepted as an alias at the entry points that
// take a kind from the user (settings.CanonicalKind).
const Kind = "cursor"

// VerifiedVersions are the Grok Build versions the adapter was checked against live.
var VerifiedVersions = []string{"2.0.21"}

// HookTimeout is the seconds grok gives each non-permission hook (its own default is 5; the mesh's quick
// reports spool or fail fast, as Claude's do).
const HookTimeout = 10

// hookEvents are the Grok hook names the mesh registers, with the mesh event each reports (its DecodeHook).
var hookEvents = []string{"SessionStart", "UserPromptSubmit", "PreToolUse", "PostToolUse", "Notification", "Stop", "StopFailure", "PreCompact", "SessionEnd"}

// permissionEvent reports whether a hook event answers a permission prompt: PreToolUse is held for the parent
// or user and failClosed, so a hook that crashes or times out blocks the action instead of letting it through
// (grok fails hooks open otherwise). The hook itself always prints a valid answer (allow or deny), so
// failClosed is the backstop for a hook that never runs.
func permissionEvent(ev string) bool {
	return ev == "PreToolUse"
}

// GuidanceTimeout bounds a guidance hook, as Claude's.
const GuidanceTimeout = 15

func guidanceCmd(hookArgv []string) string {
	if len(hookArgv) == 0 {
		return ""
	}
	argv := []string{hookArgv[0], "guidance-hook", Kind}
	for i, a := range hookArgv {
		if a == "--state" && i+1 < len(hookArgv) {
			argv = append(argv, "--state", hookArgv[i+1])
		}
	}
	return adapter.CommandLine(argv...)
}

type hookCommand struct {
	Type       string `json:"type"`
	Command    string `json:"command"`
	Timeout    int    `json:"timeout"`
	FailClosed bool   `json:"failClosed,omitempty"`
}

type hookGroup struct {
	Matcher string        `json:"matcher,omitempty"`
	Hooks   []hookCommand `json:"hooks"`
}

// HooksJSON is the `.grok/hooks/agent-mesh.json` a launch writes, in grok's Claude-shaped schema: every event
// runs the mesh hook, and SessionStart also runs the guidance hook, putting the user's guidance into the
// session's context. The old `.cursor/hooks.json` is not written any more, so grok's compatibility reader
// cannot fire the same hooks twice. A deny-edits launch's PreToolUse also carries --deny-publish, so the
// hook itself refuses publishing shell commands (shellmatch unwraps env/sh -c, which grok's prefix deny
// rules alone would miss), as Claude's and agy's PreToolUse hooks do.
func HooksJSON(hookArgv []string, denyPublish bool) ([]byte, error) {
	hooks := map[string]any{}
	for _, ev := range hookEvents {
		argv := append([]string{}, hookArgv...)
		if denyPublish && ev == "PreToolUse" {
			argv = append(argv, "--deny-publish")
		}
		cmd := adapter.CommandLine(append(append(argv, "--own"), ev)...) // --own: a session that is not this agent's exits silently (a permission event answers `ask`, see hook.Run)
		hc := hookCommand{Type: "command", Command: cmd, Timeout: HookTimeout}
		if permissionEvent(ev) {
			hc.Timeout = PermissionTimeout
			hc.FailClosed = true
		}
		group := hookGroup{Hooks: []hookCommand{hc}}
		if ev == "SessionStart" {
			if g := guidanceCmd(hookArgv); g != "" {
				group.Hooks = append(group.Hooks, hookCommand{Type: "command", Command: g, Timeout: GuidanceTimeout})
			}
		}
		hooks[ev] = []any{group}
	}
	b, err := json.MarshalIndent(map[string]any{"hooks": hooks}, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// Adapter is the Grok Build CLI adapter.
type Adapter struct {
	adapterv1connect.UnimplementedCliAdapterServiceHandler
	// NewSessionID picks a launch's conversation id; tests may fix it.
	NewSessionID func() string
}

func (a *Adapter) newSessionID() string {
	if a.NewSessionID != nil {
		return a.NewSessionID()
	}
	return uuid.NewString()
}

// New returns the adapter.
func New() *Adapter { return &Adapter{NewSessionID: func() string { return uuid.NewString() }} }

var _ adapter.Adapter = (*Adapter)(nil)

func (a *Adapter) Describe(context.Context, *connect.Request[adapterv1.DescribeRequest]) (*connect.Response[adapterv1.DescribeResponse], error) {
	return connect.NewResponse(&adapterv1.DescribeResponse{Kind: Kind, DisplayName: "Grok Build",
		VerifiedVersions: VerifiedVersions, Capabilities: []string{"hooks", "startup-hook", "session-id", "permission-relay", "context", "compact-headless", capTranscript}}), nil
}

// LookupSession returns empty: the launch picks the conversation id up front (`-s`/`-r`), and the
// SessionStart hook confirms it.
func (a *Adapter) LookupSession(context.Context, *connect.Request[adapterv1.LookupSessionRequest]) (*connect.Response[adapterv1.LookupSessionResponse], error) {
	return connect.NewResponse(&adapterv1.LookupSessionResponse{}), nil
}

// DescribeModel returns empty: grok takes its effort as a launch flag (`--effort`), so a model fixes none here.
func (a *Adapter) DescribeModel(context.Context, *connect.Request[adapterv1.DescribeModelRequest]) (*connect.Response[adapterv1.DescribeModelResponse], error) {
	return connect.NewResponse(&adapterv1.DescribeModelResponse{}), nil
}

// publishCommands are the shell commands a read-only or planning agent may not run, as grok `--deny` Bash
// rules (the same list Claude's DenyRules carries). A deny rule wins over --always-approve, so a
// read-only agent stays read-only under it.
var publishCommands = []string{"git push", "gh pr review", "gh pr comment", "gh pr merge", "gh pr edit", "gh pr close",
	"gh pr create", "gh pr ready", "gh pr reopen", "gh issue comment", "gh issue create", "gh issue close",
	"gh issue edit", "gh release create", "gh repo delete"}

// denyRules is the `--deny` rule list of a read-only or planning launch: no edits under its worktree or the
// main checkout (a report under the mesh's state dir stays writable), no publishing commands.
func denyRules(cwd, repo string) []string {
	var rules []string
	seen := map[string]bool{}
	for _, p := range []string{cwd, repo} {
		if p == "" {
			continue
		}
		if abs, err := filepath.Abs(p); err == nil {
			p = abs
		}
		if real, err := filepath.EvalSymlinks(p); err == nil {
			p = real
		}
		if !seen[p] {
			seen[p] = true
			rules = append(rules, "Edit("+filepath.ToSlash(p)+"/**)")
		}
	}
	for _, c := range publishCommands {
		rules = append(rules, "Bash("+c+":*)")
	}
	return rules
}

// secretDenyRules keep every launch's file tools off the daemon's secret paths, as Claude's SecretReadRules
// do: grok's Read/Edit deny rules govern its file tools (and the paths a shell command touches).
func secretDenyRules(env map[string]string) []string {
	var rules []string
	for _, p := range adapter.SecretPaths(env) {
		for _, tool := range []string{"Read", "Edit"} {
			rules = append(rules, tool+"("+filepath.ToSlash(p)+")", tool+"("+filepath.ToSlash(p)+"/**)")
		}
	}
	for _, g := range adapter.SecretGlobs(env) {
		for _, tool := range []string{"Read", "Edit"} {
			rules = append(rules, tool+"("+filepath.ToSlash(g)+")")
		}
	}
	return rules
}

// PlanLaunch builds the command. Every launch trusts the folder (`--trust`, so the worktree's hooks, MCP
// servers and rules load). A read-only or planning agent runs in grok's plan permission mode with deny rules
// on edits and publishing; skipping permissions auto-approves (`--always-approve`). A first launch picks the
// conversation id with `-s <uuid>`; a reopen resumes it by id (`-r <id>`), or starts it fresh under the same
// id when the earlier launch never had a turn (ResumeMissing).
func (a *Adapter) PlanLaunch(_ context.Context, req *connect.Request[adapterv1.PlanLaunchRequest]) (*connect.Response[adapterv1.PlanLaunchResponse], error) {
	m := req.Msg
	bin := m.Binary
	if bin == "" {
		bin = "grok"
	}
	env := map[string]string{}
	for k, v := range m.Env {
		env[k] = v
	}
	var flags []string
	if m.Model != "" && m.Model != "auto" { // "auto" is the chains' word for the CLI's own default model
		flags = append(flags, "--model", m.Model)
	}
	if m.Effort != "" {
		flags = append(flags, "--effort", m.Effort)
	}
	denyEdits := adapter.ReadOnly(m.Role) || m.DenyEdits || m.PlanMode
	var rules []string
	if denyEdits {
		flags = append(flags, "--permission-mode", "plan")
		rules = append(rules, denyRules(m.Cwd, m.Repo)...)
	}
	if m.SkipPermissions {
		flags = append(flags, "--always-approve")
		env[EnvSkipPermissions] = "1" // the permission hooks allow at once: the launch already bypassed them
	}
	rules = append(rules, secretDenyRules(env)...)
	for _, r := range rules {
		flags = append(flags, "--deny", r)
	}
	flags = append(flags, "--trust")
	if adapter.Fenced(m.Role) || env["AGENT_MESH_ACCOUNT"] != "" {
		// Grok's memory has a global (cross-project) scope beside the workspace one (its bundled guide):
		// a fenced agent reading an untrusted head must not persist an injected instruction a later
		// privileged session loads, and an added account's shadow home links the user's memory folders.
		// A default-login worker keeps grok's memory as the user's own CLI would.
		flags = append(flags, "--no-memory")
	}

	if m.Standalone {
		if m.ResumeSessionId == "" {
			return nil, errors.New("standalone launch requires resume_session_id")
		}
		argv := []string{bin, "-r", m.ResumeSessionId}
		missing := false
		if !SessionExists(env, m.ResumeSessionId) {
			// The id was chosen at the first launch, but that launch never had a turn: grok has no such
			// session yet, so start it fresh under the same id (as a reopen does).
			argv = []string{bin, "-s", m.ResumeSessionId}
			missing = true
		}
		argv = append(argv, append(flags, m.ExtraArgs...)...)
		return connect.NewResponse(&adapterv1.PlanLaunchResponse{Argv: argv, Env: env, SessionId: m.ResumeSessionId, ResumeMissing: missing}), nil
	}
	sid := m.ResumeSessionId
	resumeMissing := false
	var argv []string
	if sid != "" && SessionExists(env, sid) {
		argv = []string{bin, "-r", sid}
	} else {
		if sid != "" {
			resumeMissing = true // chosen at the first launch, but that launch never had a turn: grok has no such session yet
		} else {
			sid = a.newSessionID()
		}
		argv = []string{bin, "-s", sid}
	}
	argv = append(argv, append(flags, m.ExtraArgs...)...)
	var files []*adapterv1.WorktreeFile
	if len(m.HookArgv) > 0 {
		content, err := HooksJSON(m.HookArgv, denyEdits)
		if err != nil {
			return nil, err
		}
		files = append(files, &adapterv1.WorktreeFile{Path: ".grok/hooks/agent-mesh.json", Content: content, Mode: 0o600,
			GitExclude: true, MergeTracked: !adapter.Fenced(m.Role)})
	}
	// A fenced launch trusts the folder (--trust above), and grok loads a project's root .mcp.json MCP servers
	// at session start: a PR head's own .mcp.json would run its commands before the agent reads anything
	// (verified live on grok 2.0.21). Neutralise it, as Copilot's fenced launch does, so the fence sets the
	// original aside; the mesh's chosen servers still arrive by .cursor/mcp.json below.
	if adapter.Fenced(m.Role) && adapter.FencedWorktree(m.Cwd, m.Repo) {
		if nf := adapter.NeutralFile(m.Cwd, ".mcp.json", "{\"mcpServers\":{}}\n"); nf != nil {
			files = append(files, nf)
		}
	}
	// The launch's MCP servers (`claude.mcp`, `claude.mcp_keep`, `--mcp`, and the daemon's added servers such
	// as the browser): written as `.cursor/mcp.json`, which grok loads (verified live: `grok mcp list` and
	// `grok inspect` both show a project's `.cursor/mcp.json` servers). A worker preserves and merges a repo's
	// committed `.cursor/mcp.json` and writes nothing when none are chosen; a fenced launch always writes
	// (the chosen servers, or empty), so a PR head's own servers never start.
	servers := map[string]any{}
	var mcpContent []byte
	if m.Lean != nil && m.Lean.McpConfigPath != "" {
		raw, _, cerr := mcpConfigJSON(m.Lean.McpConfigPath, env)
		if cerr != nil {
			return nil, cerr
		}
		var doc struct {
			McpServers map[string]any `json:"mcpServers"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			return nil, err
		}
		for name, entry := range doc.McpServers {
			servers[name] = entry
		}
		mcpContent = raw
	}
	if len(m.AddedMcpServers) > 0 {
		added, aerr := addedMCPServers(m.AddedMcpServers, env)
		if aerr != nil {
			return nil, aerr
		}
		for name, entry := range added {
			servers[name] = entry
		}
	}
	// A repo's own `.cursor/mcp.json` already in the worktree (committed, copied in, or the agent's) keeps
	// its servers beside the launch's chosen ones, never overwritten away: merge it under the chosen (the
	// chosen win a name clash). When the daemon has snapshotted an earlier merge, that snapshot is the
	// repo's own bytes, not the merged file a later launch reads back.
	var ownRaw []byte
	if adapter.Fenced(m.Role) && adapter.FencedWorktree(m.Cwd, m.Repo) {
		// fenced: the PR head's own servers never merge (below)
	} else {
		if snap, serr := os.ReadFile(filepath.Join(m.Cwd, ".cursor", "mcp.json.agent-mesh-orig")); serr == nil {
			ownRaw = snap
		} else if own, oerr := os.ReadFile(filepath.Join(m.Cwd, ".cursor", "mcp.json")); oerr == nil {
			ownRaw = own
		}
		if len(ownRaw) > 0 {
			var doc struct {
				McpServers map[string]any `json:"mcpServers"`
			}
			if json.Unmarshal(ownRaw, &doc) == nil {
				for n, e := range doc.McpServers {
					if _, chosen := servers[n]; !chosen {
						servers[n] = e
					}
				}
			} else {
				ownRaw = nil // unreadable own config: not merged, and not snapshotted over either
			}
		}
	}
	if len(servers) > 0 {
		out, merr := json.MarshalIndent(map[string]any{"mcpServers": servers}, "", "  ")
		if merr != nil {
			return nil, merr
		}
		mcpContent = append(out, '\n')
	}
	// A fenced launch always writes (chosen servers, or empty) so a PR head's own servers never start — but
	// only on an isolated worktree: in the user's own checkout the daemon never rewrites a tracked file, so a
	// fenced agent there keeps the user's `.cursor/mcp.json` as it is (Codex's `fencedHead` gate, same reason).
	fencedHead := adapter.Fenced(m.Role) && adapter.FencedWorktree(m.Cwd, m.Repo)
	if len(servers) > 0 || fencedHead {
		if len(mcpContent) == 0 {
			mcpContent = []byte("{\"mcpServers\":{}}\n")
		}
		// Snapshot a repo's own file the daemon is about to overwrite, so its cleanup can put it back
		// (clearCursorMCPWorktree); an existing snapshot is the original already and stays untouched.
		if ownRaw != nil && !fencedHead {
			if _, serr := os.Stat(filepath.Join(m.Cwd, ".cursor", "mcp.json.agent-mesh-orig")); os.IsNotExist(serr) {
				files = append(files, &adapterv1.WorktreeFile{Path: ".cursor/mcp.json.agent-mesh-orig", Content: ownRaw, Mode: 0o600,
					GitExclude: true})
			}
		}
		files = append(files, &adapterv1.WorktreeFile{Path: ".cursor/mcp.json", Content: mcpContent, Mode: 0o600,
			GitExclude: true, MergeTracked: false}) // the adapter already merged a repo's own file in, per server name
	}
	return connect.NewResponse(&adapterv1.PlanLaunchResponse{Argv: argv, Env: env, SessionId: sid, ResumeMissing: resumeMissing, WorktreeFiles: files}), nil
}

// payload is the part of a grok hook's stdin the adapter reads. Live payloads carry both spellings side by
// side: camelCase (`hookEventName` "session_start", `sessionId`, `toolName`, `toolInput`) and snake_case
// (`hook_event_name` "SessionStart", `session_id`, `tool_name`, `tool_input`); the older Cursor names are
// kept as fallbacks.
type payload struct {
	ConversationID      string          `json:"conversation_id"`
	ConversationIDCamel string          `json:"conversationId"`
	SessionID           string          `json:"session_id"`
	SessionIDCamel      string          `json:"sessionId"`
	ID                  string          `json:"id"`
	HookEventName       string          `json:"hook_event_name"`
	HookEventNameCamel  string          `json:"hookEventName"`
	EventName           string          `json:"event_name"`
	Prompt              string          `json:"prompt"`
	Message             string          `json:"message"`
	Notification        string          `json:"notification_type"`
	NotificationCamel   string          `json:"notificationType"`
	Model               string          `json:"model"`
	Reason              string          `json:"reason"`
	Error               string          `json:"error"`
	ErrorDetails        string          `json:"errorDetails"`
	ErrorDetailsSnake   string          `json:"error_details"`
	LastMessage         string          `json:"lastAssistantMessage"`
	LastMessageSnake    string          `json:"last_assistant_message"`
	ToolName            string          `json:"tool_name"`
	ToolNameCamel       string          `json:"toolName"`
	ToolInput           json.RawMessage `json:"toolInput"`
	ToolInputSnake      json.RawMessage `json:"tool_input"`
}

// toolCommand is the payload's shell command when its tool input carries one as a string (either naming);
// a non-string command reads as none, never as a decode failure of the whole payload.
func (p payload) toolCommand() string {
	for _, raw := range []json.RawMessage{p.ToolInput, p.ToolInputSnake} {
		if len(raw) == 0 {
			continue
		}
		var in struct {
			Command json.RawMessage `json:"command"`
		}
		if json.Unmarshal(raw, &in) == nil && len(in.Command) > 0 {
			var s string
			if json.Unmarshal(in.Command, &s) == nil {
				return s
			}
		}
	}
	return ""
}

func (p payload) id() string {
	for _, s := range []string{p.SessionID, p.SessionIDCamel, p.ConversationID, p.ConversationIDCamel, p.ID} {
		if s != "" {
			return s
		}
	}
	return ""
}

func (p payload) event(fallback string) string {
	for _, s := range []string{p.HookEventName, p.HookEventNameCamel, p.EventName} {
		if s != "" {
			return s
		}
	}
	return fallback
}

// errorDetails is a StopFailure's raw error detail (either naming).
func (p payload) errorDetails() string {
	if p.ErrorDetails != "" {
		return p.ErrorDetails
	}
	return p.ErrorDetailsSnake
}

// lastMessage is a StopFailure's rendered error text (either naming).
func (p payload) lastMessage() string {
	if p.LastMessage != "" {
		return p.LastMessage
	}
	return p.LastMessageSnake
}

func (p payload) tool() string {
	if p.ToolName != "" {
		return p.ToolName
	}
	return p.ToolNameCamel
}

// MeshPromptPrefix starts every doorbell the daemon types.
const MeshPromptPrefix = "📬 [mesh]"

// DecodeHook turns a grok hook payload into neutral events.
func (a *Adapter) DecodeHook(_ context.Context, req *connect.Request[adapterv1.DecodeHookRequest]) (*connect.Response[adapterv1.DecodeHookResponse], error) {
	m := req.Msg
	out := &adapterv1.DecodeHookResponse{}
	emit := func(ev *adapterv1.AgentEvent) {
		ev.Time = m.FiredAt
		out.Events = append(out.Events, ev)
	}
	var p payload
	if err := json.Unmarshal(m.Payload, &p); err != nil {
		emit(&adapterv1.AgentEvent{Kind: &adapterv1.AgentEvent_DecodeError{DecodeError: &adapterv1.DecodeError{Error: err.Error()}}})
		return connect.NewResponse(out), nil
	}
	name := p.event(m.EventName)
	if m.SessionId != "" && p.id() != "" && p.id() != m.SessionId && name != "sessionStart" && name != "SessionStart" && name != "session_start" {
		return connect.NewResponse(out), nil
	}
	switch name {
	case "sessionStart", "SessionStart", "session_start":
		emit(&adapterv1.AgentEvent{Kind: &adapterv1.AgentEvent_SessionStarted{SessionStarted: &adapterv1.SessionStarted{
			SessionId: p.id(), Model: p.Model}}})
	case "beforeSubmitPrompt", "UserPromptSubmit", "user_prompt_submit":
		emit(&adapterv1.AgentEvent{Kind: &adapterv1.AgentEvent_TurnStarted{TurnStarted: &adapterv1.TurnStarted{
			ByMesh: strings.HasPrefix(strings.TrimSpace(p.Prompt), MeshPromptPrefix)}}})
	case "beforeShellExecution", "PreToolUse", "pre_tool_use":
		detail := "tool"
		switch {
		case IsShellTool(p.tool()) || p.toolCommand() != "":
			detail = "shell"
		case IsMCPTool(p.tool()):
			detail = "mcp"
		}
		emit(&adapterv1.AgentEvent{Kind: &adapterv1.AgentEvent_Activity{Activity: &adapterv1.Activity{Detail: detail}}})
	case "beforeMCPExecution":
		emit(&adapterv1.AgentEvent{Kind: &adapterv1.AgentEvent_Activity{Activity: &adapterv1.Activity{Detail: "mcp"}}})
	case "PostToolUse", "post_tool_use", "postToolUse":
		// Its reply context is the busy notice's channel (busynotice.go); the activity is the tool call's sign of life.
		detail := "tool"
		switch {
		case IsShellTool(p.tool()) || p.toolCommand() != "":
			detail = "shell"
		case IsMCPTool(p.tool()):
			detail = "mcp"
		}
		emit(&adapterv1.AgentEvent{Kind: &adapterv1.AgentEvent_Activity{Activity: &adapterv1.Activity{Detail: detail}}})
	case "afterAgentResponse":
		emit(&adapterv1.AgentEvent{Kind: &adapterv1.AgentEvent_Activity{Activity: &adapterv1.Activity{Detail: "response"}}})
	case "Stop", "stop":
		// Grok fires Stop again at shutdown (reason "shutdown", checked live); every other reason is a turn
		// end. Skipping only shutdown, rather than allowing one known end reason, keeps an unrecorded reason
		// (a cancel, a token limit) from leaving the agent "running" forever; failures arrive as StopFailure.
		if p.Reason != "shutdown" {
			emit(&adapterv1.AgentEvent{Kind: &adapterv1.AgentEvent_TurnEnded{TurnEnded: &adapterv1.TurnEnded{Model: p.Model}}})
		}
	case "StopFailure", "stop_failure":
		// A usage limit is a held limit (limits.go); any other API error ends the turn as a failure.
		if limit, ok := limitOf(p); ok {
			emit(&adapterv1.AgentEvent{Kind: &adapterv1.AgentEvent_RateLimited{RateLimited: limit}})
		} else {
			emit(&adapterv1.AgentEvent{Kind: &adapterv1.AgentEvent_TurnFailed{TurnFailed: &adapterv1.TurnFailed{Error: failureText(p)}}})
		}
	case "Notification", "notification":
		// A dialog of grok's own that no hook can answer (a hold always-approve keeps): the agent waits at its terminal.
		if p.Notification == "permission_prompt" || p.NotificationCamel == "permission_prompt" {
			reason := p.Message
			if reason == "" {
				reason = "permission"
			}
			emit(&adapterv1.AgentEvent{Kind: &adapterv1.AgentEvent_NeedsInput{NeedsInput: &adapterv1.NeedsInput{Reason: reason}}})
		}
	case "PreCompact", "pre_compact":
		emit(&adapterv1.AgentEvent{Kind: &adapterv1.AgentEvent_Compacting{Compacting: &adapterv1.Compacting{}}})
	case "SessionEnd", "session_end":
		emit(&adapterv1.AgentEvent{Kind: &adapterv1.AgentEvent_SessionEnded{SessionEnded: &adapterv1.SessionEnded{Reason: p.Reason}}})
	}
	return connect.NewResponse(out), nil
}

// ReadInputBox reads the input box from a repaint (unverified live).
func (a *Adapter) ReadInputBox(_ context.Context, req *connect.Request[adapterv1.ReadInputBoxRequest]) (*connect.Response[adapterv1.ReadInputBoxResponse], error) {
	return connect.NewResponse(adapter.ReadInputBox(req.Msg, inputbox.Cursor)), nil
}

// Home is the old Cursor state folder: ~/.cursor. Grok still reads `.cursor/mcp.json` from it, and its
// transcripts from before the rename live there.
func Home(env map[string]string) string {
	home := env["HOME"]
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	return filepath.Join(home, ".cursor")
}

// GrokHome is grok's state folder: $GROK_HOME, or ~/.grok.
func GrokHome(env map[string]string) string {
	if h := env["GROK_HOME"]; h != "" {
		return h
	}
	home := env["HOME"]
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	return filepath.Join(home, ".grok")
}

// SessionFile finds a conversation's transcript: grok writes
// <grok-home>/agent-host/projects/<encoded-cwd>/agent-transcripts/<id>/<id>.jsonl (verified live on 2.0.21);
// the pre-rename Cursor layout under ~/.cursor/projects/*/agent-transcripts/<id>.jsonl is kept as a fallback.
func SessionFile(env map[string]string, sessionID string) string {
	if sessionID == "" || strings.ContainsAny(sessionID, `/\`) {
		return ""
	}
	if projects := filepath.Join(GrokHome(env), "agent-host", "projects"); projects != "" {
		if entries, err := os.ReadDir(projects); err == nil {
			for _, e := range entries {
				p := filepath.Join(projects, e.Name(), "agent-transcripts", sessionID, sessionID+".jsonl")
				if _, err := os.Stat(p); err == nil {
					return p
				}
			}
		}
	}
	projects := filepath.Join(Home(env), "projects")
	entries, err := os.ReadDir(projects)
	if err != nil {
		return ""
	}
	for _, e := range entries {
		p := filepath.Join(projects, e.Name(), "agent-transcripts", sessionID+".jsonl")
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

// SessionExists reports whether grok has a session with this id on disk (its per-session folder, or a
// transcript): a launch that never had a turn may have chosen the id without grok writing either, and a
// reopen then starts fresh under the same id instead of resuming nothing.
func SessionExists(env map[string]string, sessionID string) bool {
	if sessionID == "" || strings.ContainsAny(sessionID, `/\`) {
		return false
	}
	if _, err := os.Stat(filepath.Join(GrokHome(env), "agent-host", "sessions", sessionID)); err == nil {
		return true
	}
	return SessionFile(env, sessionID) != ""
}
