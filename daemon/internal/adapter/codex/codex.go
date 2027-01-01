// Package codex is the adapter for the OpenAI Codex CLI (`codex`). Codex reads hooks from a project's
// `.codex/hooks.json` (runnable after trust, which the launch bypass flag grants), so every agent gets the mesh's
// hooks written into its own worktree. Codex chooses its session id (it cannot be pinned at launch), so the id is
// captured from the SessionStart hook; a reopen resumes it with `codex resume <id>`. Not verified live: neither
// CLI was installed on the host this was written on, so the flag and payload shapes come from OpenAI's docs.
package codex

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1/adapterv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter"
	"github.com/Luisotee/agent-mesh/daemon/internal/inputbox"
)

// Kind is the adapter's kind.
const Kind = "codex"

// VerifiedVersions are the Codex CLI versions the adapter was checked against. None: it was written from the
// docs and peer CLIs' handling, never run live (no `codex` on the writing host).
var VerifiedVersions = []string{}

// HookTimeout is the seconds Codex gives each hook.
const HookTimeout = 10

var hookEvents = []struct {
	name    string
	matcher string
}{
	{"SessionStart", ""}, {"UserPromptSubmit", ""}, {"PreToolUse", ".*"}, {"PostToolUse", ".*"}, {"PermissionRequest", ".*"}, {"Stop", ""}, {"PostModelRequest", ""}, {"Notification", ""}, {"PreCompact", ""}, {"PostCompact", ""}, {"SessionEnd", ""},
}

// GuidanceTimeout bounds a guidance hook, as Claude's (the daemon gives the home host 8 s to answer).
const GuidanceTimeout = 15

// guidanceCmd is the `mesh guidance-hook codex` command a SessionStart runs beside the mesh hook, putting the
// user's guidance into the session's context (derived from the hook argv's mesh binary and state dir).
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

// HooksJSON is the `.codex/hooks.json` a launch writes: every event runs the mesh hook named for the event, and
// SessionStart also runs the guidance hook.
func HooksJSON(hookArgv []string) ([]byte, error) {
	hooks := map[string]any{}
	for _, ev := range hookEvents {
		cmd := adapter.CommandLine(append(append(append([]string{}, hookArgv...), "--own"), ev.name)...) // --own: a session that is not this agent's (a person's, another agent's) exits silently instead of reporting as this agent
		timeout := HookTimeout
		if ev.name == "PermissionRequest" { // held for the parent or user, like Claude's
			timeout = PermissionTimeout
		}
		entries := []map[string]any{{"type": "command", "command": cmd, "timeout": timeout}}
		if ev.name == "SessionStart" {
			// Codex cuts a hook's context at 2,500 tokens to a preview and a file path: 0 gives the model all of it.
			entries[0]["additionalContextLimit"] = 0
			if g := guidanceCmd(hookArgv); g != "" {
				entries = append(entries, map[string]any{"type": "command", "command": g, "timeout": GuidanceTimeout, "additionalContextLimit": 0})
			}
		}
		group := map[string]any{"hooks": entries}
		if ev.matcher != "" {
			group["matcher"] = ev.matcher
		}
		groups := []any{group}
		if ev.name == "PreToolUse" {
			// Codex's own question to the user, held for an answer (ToolQuestion); the group above reports the call.
			ask := adapter.CommandLine(append(append([]string{}, hookArgv...), "--own", "AskQuestion")...)
			groups = append(groups, map[string]any{"matcher": ".*" + ToolQuestion + "$",
				"hooks": []map[string]any{{"type": "command", "command": ask, "timeout": PermissionTimeout}}})
		}
		hooks[ev.name] = groups
	}
	b, err := json.MarshalIndent(map[string]any{"hooks": hooks}, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// ToolQuestion is Codex's tool for asking the person at its terminal a question (off by Codex's own default outside its
// plan mode: `features.default_mode_request_user_input`). It runs the PreToolUse hooks as any function tool, and a hook
// that refuses it hands the model its reason (codex-rs/core/src/tools/registry.rs; not seen live).
const ToolQuestion = "request_user_input"

// Adapter is the Codex CLI adapter.
type Adapter struct {
	adapterv1connect.UnimplementedCliAdapterServiceHandler
	// ListModels, when set, overrides `codex debug models` in tests (see models.go).
	ListModels func(ctx context.Context, binary string, env map[string]string) ([]string, error)
}

func New() *Adapter { return &Adapter{} }

var _ adapter.Adapter = (*Adapter)(nil)

func (a *Adapter) Describe(context.Context, *connect.Request[adapterv1.DescribeRequest]) (*connect.Response[adapterv1.DescribeResponse], error) {
	return connect.NewResponse(&adapterv1.DescribeResponse{Kind: Kind, DisplayName: "Codex",
		VerifiedVersions: VerifiedVersions, Capabilities: []string{"hooks", "startup-hook", "session-id", "permission-relay", "context", "compact-headless", adapter.CapRewind, capTranscript}}), nil
}

// LookupSession returns empty: the session id comes from the SessionStart hook (Codex picks it).
func (a *Adapter) LookupSession(context.Context, *connect.Request[adapterv1.LookupSessionRequest]) (*connect.Response[adapterv1.LookupSessionResponse], error) {
	return connect.NewResponse(&adapterv1.LookupSessionResponse{}), nil
}

// DescribeModel returns empty: a Codex model id does not encode its reasoning effort (it is a launch flag).
func (a *Adapter) DescribeModel(context.Context, *connect.Request[adapterv1.DescribeModelRequest]) (*connect.Response[adapterv1.DescribeModelResponse], error) {
	return connect.NewResponse(&adapterv1.DescribeModelResponse{}), nil
}

func modelArgs(model, effort string) []string {
	var args []string
	if model != "" && model != "auto" { // "auto" is the chains' word for the CLI's own default model
		args = append(args, "--model", model)
	}
	if effort != "" {
		args = append(args, "-c", "model_reasoning_effort="+jsonString(effort))
	}
	return args
}

func jsonString(s string) string { b, _ := json.Marshal(s); return string(b) }

// PlanLaunch builds the command. A reopen is `codex resume <id>`; a first launch is a bare `codex` (it picks the
// session id, which its SessionStart hook then reports). A read-only or planning agent runs in the read-only
// sandbox; skipping permissions bypasses approvals and the sandbox outright. The project hooks need trust:
// `--dangerously-bypass-hook-trust` grants it for this launch (it also trusts the user's own hooks, as the mesh's
// own must run anyway).
func (a *Adapter) PlanLaunch(_ context.Context, req *connect.Request[adapterv1.PlanLaunchRequest]) (*connect.Response[adapterv1.PlanLaunchResponse], error) {
	m := req.Msg
	bin := m.Binary
	if bin == "" {
		bin = "codex"
	}
	env := map[string]string{}
	for k, v := range m.Env {
		env[k] = v
	}
	local, model := localArgs(env, m.Model) // a local model's engine, for this launch's command line only
	flags := append(local, modelArgs(model, m.Effort)...)
	if env[adapter.LocalSoloEnv] == "1" {
		// A 1-slot local engine serves one conversation at a time: a subagent would share the slot and evict the KV cache.
		// `agents.enabled` would say it in one key, but an older Codex reads that as an agent role and fails to start.
		flags = append(flags, "-c", "features.multi_agent=false", "-c", "features.multi_agent_v2=false")
	}
	delete(env, adapter.LocalSoloEnv)
	deny := adapter.ReadOnly(m.Role) || m.DenyEdits || m.PlanMode
	// A conversation Codex no longer keeps starts fresh instead of failing the reopen: the daemon tells the agent,
	// and attaches its last task (tellContextLost). The fresh launch reports its new id through the SessionStart hook.
	resume := m.ResumeSessionId
	missing := resume != "" && !m.Standalone && SessionFile(env, resume) == ""
	if missing {
		resume = ""
	}
	switch {
	case deny: // the fence wins over the host's skip-permissions, as the deny list does for Claude
		flags = append(flags, "--sandbox", "read-only", "--ask-for-approval", "never") // never relayed to an AI parent either: the daemon denies writes (permission.go)
	case m.SkipPermissions:
		flags = append(flags, "--dangerously-bypass-approvals-and-sandbox")
	}
	if m.Standalone {
		if m.ResumeSessionId == "" {
			return nil, errors.New("standalone launch requires resume_session_id")
		}
		argv := append([]string{bin, "resume", m.ResumeSessionId}, append(flags, m.ExtraArgs...)...)
		return connect.NewResponse(&adapterv1.PlanLaunchResponse{Argv: argv, Env: env, SessionId: m.ResumeSessionId}), nil
	}
	var argv []string
	if resume != "" {
		argv = append(argv, bin, "resume", resume)
	} else {
		argv = append(argv, bin)
	}
	argv = append(argv, flags...)
	argv = append(argv, "--dangerously-bypass-hook-trust")
	argv = append(argv, m.ExtraArgs...)
	var files []*adapterv1.WorktreeFile
	if len(m.HookArgv) > 0 {
		content, err := HooksJSON(m.HookArgv)
		if err != nil {
			return nil, err
		}
		files = append(files, &adapterv1.WorktreeFile{Path: ".codex/hooks.json", Content: content, Mode: 0o600,
			GitExclude: true, MergeTracked: !adapter.Fenced(m.Role)})
	}
	// The launch's MCP servers (`claude.mcp`, `claude.mcp_keep`, `--mcp`, and the daemon's added servers such
	// as the browser): `[mcp_servers.*]` tables in `.codex/config.toml`, after a repo's own config. A fenced
	// launch on a PR head does not keep that config (it may start servers): only the mesh's block is written,
	// which also replaces the blanking below.
	entries := map[string]mcpServer{}
	if m.Lean != nil && m.Lean.McpConfigPath != "" {
		got, rerr := readMCPEntries(m.Lean.McpConfigPath)
		if rerr != nil {
			return nil, rerr
		}
		for name, entry := range got {
			entries[name] = entry
		}
	}
	if len(m.AddedMcpServers) > 0 {
		added, aerr := parseAddedMCP(m.AddedMcpServers)
		if aerr != nil {
			return nil, aerr
		}
		for name, entry := range added {
			entries[name] = entry
		}
	}
	fencedHead := adapter.Fenced(m.Role) && adapter.FencedWorktree(m.Cwd, m.Repo)
	if len(entries) > 0 {
		base := ""
		if !fencedHead {
			if b, rerr := os.ReadFile(filepath.Join(m.Cwd, ".codex", "config.toml")); rerr == nil {
				base = string(b)
			}
		}
		content := configWithMCP(base, entries, env)
		// Only a content carrying the mesh block is written: a block-less result (every entry unusable, or
		// already defined by the repo's own config) leaves the repo's file as it stands, instead of marking
		// it skip-worktree over an unchanged copy no cleanup could tell from a daemon-written one.
		if strings.Contains(content, mcpBlockBegin) {
			files = append(files, &adapterv1.WorktreeFile{Path: ".codex/config.toml", Content: []byte(content), Mode: 0o600,
				GitExclude: true, MergeTracked: false})
		} else if fencedHead {
			// Every entry was unusable, so nothing rendered: the fence must not depend on trusted entries
			// rendering non-empty, or a PR head's own config would survive untouched. Blank it as below.
			if nf := adapter.NeutralFile(m.Cwd, ".codex/config.toml", ""); nf != nil {
				files = append(files, nf)
			}
		}
	} else if fencedHead {
		// A PR head's project config may start MCP servers and define more hooks: blank it when it has one. The
		// mesh's hooks above are written after fencing, so they stay.
		if nf := adapter.NeutralFile(m.Cwd, ".codex/config.toml", ""); nf != nil {
			files = append(files, nf)
		}
	}
	return connect.NewResponse(&adapterv1.PlanLaunchResponse{Argv: argv, Env: env, SessionId: resume, ResumeMissing: missing, WorktreeFiles: files}), nil
}

// payload is the part of a Codex hook's stdin the adapter reads (Codex mirrors Claude Code's field names, with
// `conversation_id` where Claude has `session_id` in some versions).
type payload struct {
	SessionID     string `json:"session_id"`
	Conversation  string `json:"conversation_id"`
	HookEventName string `json:"hook_event_name"`
	EventName     string `json:"event_name"`
	Source        string `json:"source"`
	Prompt        string `json:"prompt"`
	ToolName      string `json:"tool_name"`
	Message       string `json:"message"`
	Model         string `json:"model"`
	// Status and Error are a PostModelRequest's: "completed", "failed" or "cancelled", and a failure's message.
	Status string `json:"status"`
	Error  string `json:"error"`
}

func (p payload) id() string {
	if p.SessionID != "" {
		return p.SessionID
	}
	return p.Conversation
}

func (p payload) event(fallback string) string {
	if p.HookEventName != "" {
		return p.HookEventName
	}
	if p.EventName != "" {
		return p.EventName
	}
	return fallback
}

// MeshPromptPrefix starts every doorbell the daemon types.
const MeshPromptPrefix = "📬 [mesh]"

// DecodeHook turns a Codex hook payload into neutral events.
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
	if m.SessionId != "" && p.id() != "" && p.id() != m.SessionId && name != "SessionStart" {
		return connect.NewResponse(out), nil
	}
	switch name {
	case "SessionStart":
		emit(&adapterv1.AgentEvent{Kind: &adapterv1.AgentEvent_SessionStarted{SessionStarted: &adapterv1.SessionStarted{
			SessionId: p.id(), Source: p.Source, Model: p.Model}}})
	case "UserPromptSubmit":
		emit(&adapterv1.AgentEvent{Kind: &adapterv1.AgentEvent_TurnStarted{TurnStarted: &adapterv1.TurnStarted{
			ByMesh: strings.HasPrefix(strings.TrimSpace(p.Prompt), MeshPromptPrefix)}}})
	case "PreToolUse", "PostToolUse":
		emit(&adapterv1.AgentEvent{Kind: &adapterv1.AgentEvent_Activity{Activity: &adapterv1.Activity{Detail: p.ToolName}}})
	case "Notification":
		lower := strings.ToLower(p.Message)
		if strings.Contains(lower, "approv") || strings.Contains(lower, "permission") || strings.Contains(lower, "question") {
			emit(&adapterv1.AgentEvent{Kind: &adapterv1.AgentEvent_NeedsInput{NeedsInput: &adapterv1.NeedsInput{Reason: p.Message}}})
		}
	case "PreCompact":
		emit(&adapterv1.AgentEvent{Kind: &adapterv1.AgentEvent_Compacting{Compacting: &adapterv1.Compacting{}}})
	case "PostCompact": // the turn goes on, or the agent is idle again: SessionStart (compact) may come only with its next turn
		emit(&adapterv1.AgentEvent{Kind: &adapterv1.AgentEvent_SessionStarted{SessionStarted: &adapterv1.SessionStarted{
			SessionId: p.id(), Source: "compact"}}})
	case "Stop":
		emit(&adapterv1.AgentEvent{Kind: &adapterv1.AgentEvent_TurnEnded{TurnEnded: &adapterv1.TurnEnded{Model: p.Model}}})
	case "SessionEnd":
		emit(&adapterv1.AgentEvent{Kind: &adapterv1.AgentEvent_SessionEnded{SessionEnded: &adapterv1.SessionEnded{}}})
	case "PostModelRequest":
		// Only a usage limit is read (limits.go): every other failed request is a retry or an error Codex handles.
		if p.Status == "failed" {
			fired := time.Now()
			if m.FiredAt != nil {
				fired = m.FiredAt.AsTime()
			}
			if limit, ok := limitOf(p.Error, fired); ok {
				emit(&adapterv1.AgentEvent{Kind: &adapterv1.AgentEvent_RateLimited{RateLimited: limit}})
			}
		}
	}
	return connect.NewResponse(out), nil
}

// ReadInputBox reads the input box from a repaint (Codex's prompt box, like Claude's rules box; unverified live).
func (a *Adapter) ReadInputBox(_ context.Context, req *connect.Request[adapterv1.ReadInputBoxRequest]) (*connect.Response[adapterv1.ReadInputBoxResponse], error) {
	return connect.NewResponse(adapter.ReadInputBox(req.Msg, inputbox.Codex)), nil
}

// Home is Codex's state folder: $CODEX_HOME, else ~/.codex.
func Home(env map[string]string) string {
	if h := env["CODEX_HOME"]; h != "" {
		return h
	}
	home := env["HOME"]
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	return filepath.Join(home, ".codex")
}

// SessionFile finds a session's rollout file under $CODEX_HOME/sessions (rollout-<timestamp>-<session id>.jsonl).
func SessionFile(env map[string]string, sessionID string) string {
	if sessionID == "" || strings.ContainsAny(sessionID, `/\`) {
		return ""
	}
	root := filepath.Join(Home(env), "sessions")
	key := [2]string{root, sessionID}
	if p, ok := sessionFiles.Load(key); ok { // the tree holds every session ever: it is walked once for each asked for
		if _, err := os.Stat(p.(string)); err == nil {
			return p.(string)
		}
	}
	// An added account's home links sessions to the user's own: WalkDir does not descend into a symlink root.
	if r, err := filepath.EvalSymlinks(root); err == nil {
		root = r
	}
	var found string
	_ = filepath.WalkDir(root, func(path string, e os.DirEntry, err error) error {
		if err == nil && strings.HasSuffix(path, "-"+sessionID+".jsonl") && strings.HasPrefix(filepath.Base(path), "rollout-") {
			found = path
			return filepath.SkipAll
		}
		return nil
	})
	if found != "" {
		sessionFiles.Store(key, found)
	}
	return found
}

var sessionFiles sync.Map // {sessions folder, session id} -> path
