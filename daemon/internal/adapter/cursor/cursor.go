// Package cursor is the adapter for the Cursor CLI (`cursor-agent`). Cursor reads hooks from a project's
// `.cursor/hooks.json` (sessionStart, beforeSubmitPrompt, afterAgentResponse, stop, ...), so every agent gets
// the mesh's hooks written into its own worktree. The TUI resumes only the last conversation in a folder (bare
// `--resume`; an exact id works only in print mode), and its effort is baked into its model ids, so there is no
// effort axis. Not verified live: Cursor's own CLI docs now redirect elsewhere and no `cursor-agent` was on the
// writing host, so flag and payload shapes come from peer tools' handling.
package cursor

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"connectrpc.com/connect"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1/adapterv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter"
	"github.com/Luisotee/agent-mesh/daemon/internal/inputbox"
)

// Kind is the adapter's kind.
const Kind = "cursor"

// VerifiedVersions are the Cursor CLI versions the adapter was checked against. None (see the package comment).
var VerifiedVersions = []string{}

// HookTimeout is the seconds Cursor gives each hook.
const HookTimeout = 10

// hookEvents are the Cursor hook names the mesh registers, with the mesh event each reports (its DecodeHook).
var hookEvents = []string{"sessionStart", "beforeSubmitPrompt", "afterAgentResponse", "stop", "beforeShellExecution", "beforeMCPExecution"}

// permissionEvents are the hook events that answer a permission prompt: held for the parent or user, and
// failClosed, so a hook that crashes or times out blocks the action instead of letting it through (Cursor hooks
// docs). The hook itself always prints a valid answer (an `ask` when nobody could be reached), so failClosed is
// the backstop for a hook that never runs.
func permissionEvent(ev string) bool {
	return ev == "beforeShellExecution" || ev == "beforeMCPExecution"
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

// HooksJSON is the `.cursor/hooks.json` a launch writes: every event runs the mesh hook, and sessionStart also
// runs the guidance hook, putting the user's guidance into the session's context.
func HooksJSON(hookArgv []string) ([]byte, error) {
	hooks := map[string]any{}
	for _, ev := range hookEvents {
		cmd := adapter.CommandLine(append(append(append([]string{}, hookArgv...), "--own"), ev)...) // --own: a session that is not this agent's exits silently (a permission event answers `ask`, see hook.Run)
		entry := map[string]any{"command": cmd, "timeout": HookTimeout}
		if permissionEvent(ev) {
			entry["timeout"] = PermissionTimeout
			entry["failClosed"] = true
		}
		entries := []any{entry}
		if ev == "sessionStart" {
			if g := guidanceCmd(hookArgv); g != "" {
				entries = append(entries, map[string]any{"command": g, "timeout": GuidanceTimeout})
			}
		}
		hooks[ev] = entries
	}
	b, err := json.MarshalIndent(map[string]any{"version": 1, "hooks": hooks}, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// Adapter is the Cursor CLI adapter.
type Adapter struct {
	adapterv1connect.UnimplementedCliAdapterServiceHandler
}

func New() *Adapter { return &Adapter{} }

var _ adapter.Adapter = (*Adapter)(nil)

func (a *Adapter) Describe(context.Context, *connect.Request[adapterv1.DescribeRequest]) (*connect.Response[adapterv1.DescribeResponse], error) {
	return connect.NewResponse(&adapterv1.DescribeResponse{Kind: Kind, DisplayName: "Cursor",
		VerifiedVersions: VerifiedVersions, Capabilities: []string{"hooks", "startup-hook", "session-id", "permission-relay", "context", "compact-headless", capTranscript}}), nil
}

// LookupSession returns empty: the conversation id comes from the sessionStart hook, and a TUI reopen uses the
// bare `--resume` (the last conversation in the folder).
func (a *Adapter) LookupSession(context.Context, *connect.Request[adapterv1.LookupSessionRequest]) (*connect.Response[adapterv1.LookupSessionResponse], error) {
	return connect.NewResponse(&adapterv1.LookupSessionResponse{}), nil
}

// DescribeModel returns empty: Cursor bakes the effort into its model ids (or has none), so a model fixes none here.
func (a *Adapter) DescribeModel(context.Context, *connect.Request[adapterv1.DescribeModelRequest]) (*connect.Response[adapterv1.DescribeModelResponse], error) {
	return connect.NewResponse(&adapterv1.DescribeModelResponse{}), nil
}

// PlanLaunch builds the command. A read-only or planning agent runs in plan mode; skipping permissions
// auto-approves (`-f`, `--approve-mcps`). A reopen is the bare `--resume`: in the TUI an exact id cannot be
// named (only print mode takes one), and the folder's last conversation is this agent's.
func (a *Adapter) PlanLaunch(_ context.Context, req *connect.Request[adapterv1.PlanLaunchRequest]) (*connect.Response[adapterv1.PlanLaunchResponse], error) {
	m := req.Msg
	bin := m.Binary
	if bin == "" {
		bin = "cursor-agent"
	}
	env := map[string]string{}
	for k, v := range m.Env {
		env[k] = v
	}
	var flags []string
	if m.Model != "" && m.Model != "auto" { // "auto" is the chains' word for the CLI's own default model
		flags = append(flags, "--model", m.Model)
	}
	// m.Effort has no flag: Cursor's effort, where it has one, is part of the model id the chain named.
	switch {
	case adapter.ReadOnly(m.Role) || m.DenyEdits || m.PlanMode:
		flags = append(flags, "--mode", "plan")
	case m.SkipPermissions:
		flags = append(flags, "-f", "--approve-mcps")
		env[EnvSkipPermissions] = "1" // the permission hooks allow at once: the launch already bypassed them
	}
	if m.Standalone {
		if m.ResumeSessionId == "" {
			return nil, errors.New("standalone launch requires resume_session_id")
		}
		argv := append([]string{bin, "--resume"}, append(flags, m.ExtraArgs...)...) // the TUI names no id: bare --resume reopens the folder's last conversation
		return connect.NewResponse(&adapterv1.PlanLaunchResponse{Argv: argv, Env: env, SessionId: m.ResumeSessionId}), nil
	}
	argv := []string{bin}
	if m.ResumeSessionId != "" {
		argv = append(argv, "--resume")
	}
	argv = append(argv, append(flags, m.ExtraArgs...)...)
	var files []*adapterv1.WorktreeFile
	if len(m.HookArgv) > 0 {
		content, err := HooksJSON(m.HookArgv)
		if err != nil {
			return nil, err
		}
		files = append(files, &adapterv1.WorktreeFile{Path: ".cursor/hooks.json", Content: content, Mode: 0o600,
			GitExclude: true, MergeTracked: !adapter.Fenced(m.Role)})
	}
	// The launch's MCP servers (`claude.mcp`, `claude.mcp_keep`, `--mcp`, and the daemon's added servers such
	// as the browser): written as `.cursor/mcp.json`. A worker preserves and merges a repo's committed
	// `.cursor/mcp.json` and writes nothing when none are chosen; a fenced launch always writes (the chosen
	// servers, or empty), so a PR head's own servers never start.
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
	return connect.NewResponse(&adapterv1.PlanLaunchResponse{Argv: argv, Env: env, SessionId: m.ResumeSessionId, WorktreeFiles: files}), nil
}

// payload is the part of a Cursor hook's stdin the adapter reads, under either naming (camelCase in current
// Cursor, PascalCase in peer handling).
type payload struct {
	ConversationID      string `json:"conversation_id"`
	ConversationIDCamel string `json:"conversationId"`
	SessionID           string `json:"session_id"`
	ID                  string `json:"id"`
	HookEventName       string `json:"hook_event_name"`
	EventName           string `json:"event_name"`
	Prompt              string `json:"prompt"`
	Message             string `json:"message"`
	Model               string `json:"model"`
	Command             string `json:"command"`
}

func (p payload) id() string {
	for _, s := range []string{p.ConversationID, p.ConversationIDCamel, p.SessionID, p.ID} {
		if s != "" {
			return s
		}
	}
	return ""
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

// DecodeHook turns a Cursor hook payload into neutral events.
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
	if m.SessionId != "" && p.id() != "" && p.id() != m.SessionId && name != "sessionStart" && name != "SessionStart" {
		return connect.NewResponse(out), nil
	}
	switch name {
	case "sessionStart", "SessionStart":
		emit(&adapterv1.AgentEvent{Kind: &adapterv1.AgentEvent_SessionStarted{SessionStarted: &adapterv1.SessionStarted{
			SessionId: p.id(), Model: p.Model}}})
	case "beforeSubmitPrompt", "UserPromptSubmit":
		emit(&adapterv1.AgentEvent{Kind: &adapterv1.AgentEvent_TurnStarted{TurnStarted: &adapterv1.TurnStarted{
			ByMesh: strings.HasPrefix(strings.TrimSpace(p.Prompt), MeshPromptPrefix)}}})
	case "beforeShellExecution", "PreToolUse":
		emit(&adapterv1.AgentEvent{Kind: &adapterv1.AgentEvent_Activity{Activity: &adapterv1.Activity{Detail: "shell"}}})
	case "beforeMCPExecution":
		emit(&adapterv1.AgentEvent{Kind: &adapterv1.AgentEvent_Activity{Activity: &adapterv1.Activity{Detail: "mcp"}}})
	case "afterAgentResponse":
		emit(&adapterv1.AgentEvent{Kind: &adapterv1.AgentEvent_Activity{Activity: &adapterv1.Activity{Detail: "response"}}})
	case "Stop", "stop":
		emit(&adapterv1.AgentEvent{Kind: &adapterv1.AgentEvent_TurnEnded{TurnEnded: &adapterv1.TurnEnded{Model: p.Model}}})
	}
	return connect.NewResponse(out), nil
}

// ReadInputBox reads the input box from a repaint (unverified live).
func (a *Adapter) ReadInputBox(_ context.Context, req *connect.Request[adapterv1.ReadInputBoxRequest]) (*connect.Response[adapterv1.ReadInputBoxResponse], error) {
	return connect.NewResponse(adapter.ReadInputBox(req.Msg, inputbox.Cursor)), nil
}

// Home is Cursor's state folder: ~/.cursor.
func Home(env map[string]string) string {
	home := env["HOME"]
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	return filepath.Join(home, ".cursor")
}

// SessionFile finds a conversation's transcript under ~/.cursor/projects/*/agent-transcripts/<id>.jsonl.
func SessionFile(env map[string]string, sessionID string) string {
	if sessionID == "" || strings.ContainsAny(sessionID, `/\`) {
		return ""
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
