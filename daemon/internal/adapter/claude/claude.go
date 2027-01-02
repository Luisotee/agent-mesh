// Package claude is the built-in adapter for Claude Code: launched in a PTY with per-launch `--settings`
// hooks that report to the daemon, and its hook payloads turned into neutral events.
package claude

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1/adapterv1connect"
	agentmeshv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter"
	"github.com/Luisotee/agent-mesh/daemon/internal/inputbox"
	"github.com/Luisotee/agent-mesh/daemon/internal/shellmatch"
)

// Kind is the adapter's kind.
const Kind = "claude"

// Label is the CLI's name for people and agents.
const Label = "Claude Code"

// VerifiedVersions are the Claude Code versions whose hook payloads this adapter was checked against: each has the
// scrubbed payloads of a real session in testdata/<version>/ (daemon/scripts/capture-claude-hooks.sh), decoded and
// replayed through the reducer by fixtures_test.go, which also fails when this list and testdata disagree. The
// decoding is tolerant (unknown fields ignored, missing ones defaulted), but a version outside the list gets a
// warning in the apps.
var VerifiedVersions = []string{"2.1.332"}

// PermissionTimeout is the seconds Claude Code gives a PermissionRequest or Elicitation hook: it is held while the agent's parent or
// the user decides (`permission.wait`, `permission.user_wait`, at most 3600).
const PermissionTimeout = 3700

// The tools whose permission prompt is a form for the user (the hook's `tool_name`).
const (
	ToolAskUserQuestion = "AskUserQuestion"
	ToolExitPlanMode    = "ExitPlanMode"
)

// HookTimeout is the seconds Claude Code gives each hook. The hook command never waits on a down daemon: it
// spools within about 3 seconds.
const HookTimeout = 10

// SessionVars are what Claude Code sets for the one session a process runs under; an agent never inherits
// them (bin/mesh's CLAUDE_SESSION_VARS).
var SessionVars = []string{"CLAUDECODE", "CLAUDE_CODE_SESSION_ID", "CLAUDE_CODE_CHILD_SESSION",
	"CLAUDE_CODE_SESSION_KIND", "CLAUDE_CODE_SESSION_ATTENDED", "CLAUDE_CODE_MESSAGING_SOCKET",
	"CLAUDE_CODE_MESSAGING_TOKEN", "CLAUDE_PID", "CLAUDE_EFFORT", "CLAUDE_JOB_DIR", "CLAUDE_BG_BACKEND",
	"CLAUDE_BG_SOCKET_TOKENS_PATH"}

// hookEvents are the hooks every launch registers, with their matcher ("*" for tool events).
var hookEvents = []struct{ name, matcher string }{
	{"SessionStart", ""}, {"UserPromptSubmit", ""}, {"PreToolUse", "*"}, {"PostToolUse", "*"},
	{"Notification", ""}, {"PermissionRequest", "*"}, {"Elicitation", ""}, {"ElicitationResult", ""}, {"Stop", ""}, {"StopFailure", ""}, {"SubagentStop", ""}, {"PreCompact", ""}, {"SessionEnd", ""},
}

// Adapter is the Claude Code adapter.
type Adapter struct {
	adapterv1connect.UnimplementedCliAdapterServiceHandler
	// NewSessionID picks a launch's conversation id; tests may fix it.
	NewSessionID func() string
	// ManagedDir is where managed policy is read from (default ManagedDir); tests point it at a folder of their own.
	ManagedDir string
	// ProcDir is where a process's command line is read from (default /proc); tests point it at a folder of their own.
	ProcDir string
	// ProbeDir is where the probe's stub openers are made (internal/probe); empty means the temp dir.
	ProbeDir string
	// CommandsTTL and ProbeTimeout tune the command list's probe (commands.go); zero is the default.
	CommandsTTL  time.Duration
	ProbeTimeout time.Duration

	cmdMu sync.Mutex
	cmds  map[string]*cmdEntry
	// probeSlots bounds the command list's probes running at once.
	probeSlots chan struct{}
}

// New returns the adapter.
func New() *Adapter { return &Adapter{NewSessionID: func() string { return uuid.NewString() }} }

var _ adapter.Adapter = (*Adapter)(nil)

// Describe says what the adapter is.
func (a *Adapter) Describe(context.Context, *connect.Request[adapterv1.DescribeRequest]) (*connect.Response[adapterv1.DescribeResponse], error) {
	return connect.NewResponse(&adapterv1.DescribeResponse{Kind: Kind, DisplayName: Label,
		VerifiedVersions: VerifiedVersions, Capabilities: []string{"hooks", "session-id", "startup-hook", "context", "compact-headless", "compact-live", CapInboxSocket, CapTranscript, CapBracketedPaste, CapInterruptEsc, adapter.CapSendNow, CapRewind}}), nil
}

// LookupSession returns empty: Claude picks its session id up front in PlanLaunch.
func (a *Adapter) LookupSession(context.Context, *connect.Request[adapterv1.LookupSessionRequest]) (*connect.Response[adapterv1.LookupSessionResponse], error) {
	return connect.NewResponse(&adapterv1.LookupSessionResponse{}), nil
}

type hookCommand struct {
	Type    string `json:"type"`
	Command string `json:"command"`
	Timeout int    `json:"timeout"`
}

type hookGroup struct {
	Matcher string        `json:"matcher,omitempty"`
	Hooks   []hookCommand `json:"hooks"`
}

// Settings is the `--settings` JSON a launch gets: its hooks, each running the hook command with the event's
// name appended, and (when hookArgv names `--state <dir>`) a `statusLine` command that records Claude's
// `rate_limits` and chains to the user's own global `statusLine` if configured. Claude Code adds hooks to the
// user's and the repo's own hooks. With denyPublish its PreToolUse hook also checks every shell command
// against the publish rules (EvaluatePreToolUse), and a denial from a hook holds in every permission mode.
func Settings(hookArgv []string, denyPublish bool) (string, error) {
	return settingsWith(hookArgv, denyPublish, nil)
}

// settingsWith is Settings plus extra top-level keys (a lean launch's).
func settingsWith(hookArgv []string, denyPublish bool, extra map[string]any) (string, error) {
	hooks := map[string][]hookGroup{}
	events := hookEvents
	// A capture run (scripts/capture-claude-cases.sh) registers more events to record what they carry; meshd's
	// environment names them, so a production launch is untouched.
	for _, name := range strings.Split(os.Getenv("AGENT_MESH_HOOK_CAPTURE_EVENTS"), ",") {
		if name = strings.TrimSpace(name); name != "" {
			events = append(events[:len(events):len(events)], struct{ name, matcher string }{name, ""})
		}
	}
	for _, ev := range events {
		argv := append([]string{}, hookArgv...)
		if denyPublish && ev.name == "PreToolUse" {
			argv = append(argv, "--deny-publish")
		}
		cmd := adapter.CommandLine(append(argv, ev.name)...)
		timeout := HookTimeout
		if ev.name == "PermissionRequest" || ev.name == "Elicitation" {
			timeout = PermissionTimeout
		}
		cmds := []hookCommand{{Type: "command", Command: cmd, Timeout: timeout}}
		if ev.name == "SessionStart" && len(hookArgv) > 0 {
			cmds = append(cmds, guidanceHooks(hookArgv[0], flagValue(hookArgv, "--state"))...)
		}
		hooks[ev.name] = []hookGroup{{Matcher: ev.matcher, Hooks: cmds}}
	}
	// Every launch takes cross-session messages unprompted (the daemon writes its doorbells into the inbox socket),
	// which beats the user's own value; only managed policy or a tightening repo overrides it (inboundSetting).
	// No skill or command runs its inline shell (`!` and a backtick, a fence opened with `!`) as it loads: that runs
	// before the model reads it, outside every permission check, and a plugin or a repo's skill may be someone else's.
	doc := map[string]any{"hooks": hooks, "crossSessionInbound": InboundAccept, "disableSkillShellExecution": true}
	for k, v := range extra {
		doc[k] = v
	}
	if len(hookArgv) > 0 {
		if stateDir := flagValue(hookArgv, "--state"); stateDir != "" {
			doc["statusLine"] = map[string]any{
				"type":    "command",
				"command": adapter.CommandLine(hookArgv[0], "statusline", "--state", stateDir),
			}
		}
	}
	b, err := json.Marshal(doc)
	return string(b), err
}

// GuidanceTimeout bounds a guidance hook: the daemon gives the home host 8 s to answer.
const GuidanceTimeout = 15

// guidanceHooks are the SessionStart commands that put the user's guidance into the session's context, at its start
// and again after a compaction, a /clear or a resume: the `all` part (the user's preferences) and the project part
// (the repo's and its super projects' notes) apart, so each has a hook output's 10,000 characters to itself. The
// daemon decides what this agent may be told.
func guidanceHooks(mesh, stateDir string) []hookCommand {
	var out []hookCommand
	for _, part := range []string{"all", "project"} {
		argv := []string{mesh, "guidance-hook", Kind}
		if stateDir != "" {
			argv = append(argv, "--state", stateDir)
		}
		out = append(out, hookCommand{Type: "command", Command: adapter.CommandLine(append(argv, "--part", part)...), Timeout: GuidanceTimeout})
	}
	return out
}

func flagValue(argv []string, flag string) string {
	for i := 0; i+1 < len(argv); i++ {
		if argv[i] == flag {
			return argv[i+1]
		}
	}
	return ""
}

// publishCommands are the shell commands a read-only agent may not run, as `--disallowedTools` prefix rules: the
// backstop to the PreToolUse check (EvaluatePreToolUse), which reads a command line the way a careful person
// would (`git -C . push`, `gh pr --repo o/r merge`, `bash -c "git push"`, gh api writes), where a prefix rule
// misses all of them, and which a hook that fails to run lets through. The same writes as bin/mesh's
// PUBLISH_COMMANDS, and more.
var publishCommands = []string{"git push", "gh pr review", "gh pr comment", "gh pr merge", "gh pr edit", "gh pr close",
	"gh pr create", "gh pr ready", "gh pr reopen", "gh issue comment", "gh issue create", "gh issue close",
	"gh issue edit", "gh release create", "gh repo delete"}

// ReadOnly reports whether a role may not change code: an asker or a reviewer.
func ReadOnly(role agentmeshv1.AgentRole) bool { return adapter.ReadOnly(role) }

// DenyRules is the `--disallowedTools` list of a read-only agent: no edits under its worktree or the main
// checkout, no publishing commands. Deny rules win over `--dangerously-skip-permissions`, so a read-only agent
// stays read-only under it. The flag takes several values: put another flag after it. An edit rule stops Write
// too; an agent can still write its report under the mesh's state dir.
func DenyRules(paths ...string) []string {
	var args []string
	seen := map[string]bool{}
	for _, p := range paths {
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
			args = append(args, "Edit("+rulePath(p)+"/**)")
		}
	}
	for _, c := range publishCommands {
		args = append(args, "Bash("+c+":*)")
	}
	return args
}

// ProcedureReadRules are the deny rules that keep a root's Read tool off the whole of ORCHESTRATE.md (50 KB, most
// of it for workers): the root reads the part for its step with `mesh protocol <part>`. A rule for the path as
// given and for its symlink-resolved path (the user's config folder links into the install). It stops the Read
// tool only: the card's rule is what stops a `cat`.
func ProcedureReadRules(share string) []string {
	if share == "" {
		return nil
	}
	path := filepath.Join(share, "protocol", "ORCHESTRATE.md")
	var rules []string
	add := func(p string) {
		if abs, err := filepath.Abs(p); err == nil {
			r := "Read(" + rulePath(abs) + ")"
			for _, have := range rules {
				if have == r {
					return
				}
			}
			rules = append(rules, r)
		}
	}
	add(path)
	if real, err := filepath.EvalSymlinks(path); err == nil {
		add(real)
	}
	return rules
}

// SecretReadRules are the deny rules that keep every Claude agent's file tools (Read, Edit, Write, Glob, Grep) off the
// daemon's secret paths (adapter.SecretPaths, SecretGlobs): the key of the stored secrets, the scratch folders of
// brokered runs, the host links and the bearer tokens. A path as given and its symlink-resolved form, the file and
// what is under it. They stop the file tools only: the `PreToolUse` hook (`hook.secretRead`) also refuses a shell
// command that names one.
func SecretReadRules(env map[string]string) []string {
	var rules []string
	for _, p := range adapter.SecretPaths(env) {
		for _, tool := range []string{"Read", "Edit"} {
			rules = append(rules, tool+"("+rulePath(p)+")", tool+"("+rulePath(p)+"/**)")
		}
	}
	for _, g := range adapter.SecretGlobs(env) { // every agent's token: a rule's `*` is one path element, as the glob's
		rules = append(rules, "Read("+rulePath(g)+")", "Edit("+rulePath(g)+")")
	}
	return rules
}

// DenyArgs is DenyRules as the flag's argv.
func DenyArgs(paths ...string) []string {
	return append([]string{"--disallowedTools"}, DenyRules(paths...)...)
}

// PlanLaunch builds the command line: a conversation id chosen now (so a resume finds it) or the one to resume,
// the model and effort, the deny list (a read-only role, or a planner), and the hooks.
func (a *Adapter) PlanLaunch(_ context.Context, req *connect.Request[adapterv1.PlanLaunchRequest]) (*connect.Response[adapterv1.PlanLaunchResponse], error) {
	m := req.Msg
	bin := m.Binary
	if bin == "" {
		bin = "claude"
	}
	env := map[string]string{}
	for k, v := range m.Env {
		env[k] = v
	}
	for _, k := range SessionVars {
		delete(env, k)
	}
	if m.SkipPermissions {
		env[adapter.EnvSkipPermissions] = "1"
	}
	if m.Standalone {
		if m.ResumeSessionId == "" {
			return nil, fmt.Errorf("standalone launch requires resume_session_id")
		}
		argv := []string{bin, "--resume", m.ResumeSessionId}
		missing := !SessionExists(m.Env, m.ResumeSessionId)
		if missing {
			argv = []string{bin, "--session-id", m.ResumeSessionId} // an agent that never had a turn has no conversation to open
		}
		if m.Model != "" {
			argv = append(argv, "--model", m.Model)
		}
		if m.Effort != "" {
			argv = append(argv, "--effort", m.Effort)
		}
		argv = append(argv, m.ExtraArgs...)
		return connect.NewResponse(&adapterv1.PlanLaunchResponse{Argv: argv, Env: env, SessionId: m.ResumeSessionId, ResumeMissing: missing}), nil
	}
	deny := ReadOnly(m.Role) || m.DenyEdits
	extra := map[string]any{}
	if m.Lean != nil {
		extra = leanSettings(m.Env, m.Lean)
	}
	pluginDirs := PluginDirs(m.Env)
	if len(pluginDirs) > 0 {
		if off := shadowedPlugins(m.Env, pluginDirs); len(off) > 0 {
			merged := map[string]any{}
			if cur, ok := extra["enabledPlugins"].(map[string]bool); ok {
				for k, v := range cur {
					merged[k] = v
				}
			}
			for k, v := range off {
				merged[k] = v
			}
			extra["enabledPlugins"] = merged
		}
	}
	if adapter.Fenced(m.Role) && adapter.FencedWorktree(m.Cwd, m.Repo) { // never the user's own checkout: its rules are trusted
		if ex := claudeMdExcludes(m.Cwd, m.Repo); len(ex) > 0 {
			extra["claudeMdExcludes"] = ex
		}
	}
	settings, err := settingsWith(m.HookArgv, deny, extra)
	if err != nil {
		return nil, err
	}
	// A folder Claude hasn't seen shows a trust dialog before any hook fires: trust the worktree first.
	if err := Pretrust(m.Env, m.Cwd); err != nil {
		return nil, fmt.Errorf("trusting %s for Claude Code: %w", m.Cwd, err)
	}
	// Every folder the launch adds (`--add-dir`) asks the same, as its own dialog ("Adding a new directory").
	for _, dir := range AddDirs(m.ExtraArgs, m.Cwd) {
		if err := Pretrust(m.Env, dir); err != nil {
			return nil, fmt.Errorf("trusting %s (--add-dir) for Claude Code: %w", dir, err)
		}
	}
	// A reopen resumes the agent's own conversation (same id, its context kept); a first launch picks the id now.
	sid := m.ResumeSessionId
	argv := []string{bin, "--resume", sid}
	resumeMissing := false
	if sid == "" {
		sid = a.NewSessionID()
		argv = []string{bin, "--session-id", sid}
	} else if !SessionExists(m.Env, sid) {
		// The id was chosen at the first launch, but Claude Code writes the conversation only with its first turn: an
		// agent reopened before then has nothing to resume (`--resume` exits 1 with "No conversation found"). The same
		// id starts it fresh, and the first turn is then the conversation `--resume` finds next time.
		argv = []string{bin, "--session-id", sid}
		resumeMissing = true
	} else if otherOwner(m.Env, sid) {
		// The conversation ran under another sign-in (owner.go): Claude Code would stop at its "belongs to another
		// account" dialog and exit. A new conversation starts instead, on a new id (the daemon tells this apart from a
		// lost conversation by the id) and the agent is given its task again; copying the old one over is the user's
		// consent to give, never the daemon's.
		sid = a.NewSessionID()
		argv = []string{bin, "--session-id", sid}
		resumeMissing = true
	}
	if m.Model != "" {
		argv = append(argv, "--model", m.Model)
	}
	if m.Effort != "" {
		argv = append(argv, "--effort", m.Effort)
	}
	// One `--disallowedTools` carries both lists: the read-only rules and the lean tools.
	var rules []string
	if deny {
		rules = DenyRules(m.Cwd, m.Repo)
	}
	if m.Lean != nil {
		rules = append(rules, m.Lean.DenyTools...)
	}
	if m.Env[adapter.LocalSoloEnv] == "1" {
		// A 1-slot local engine serves one conversation at a time: subagents would share the slot and evict the KV cache.
		rules = append(rules, "Agent", "Task")
		delete(env, adapter.LocalSoloEnv)
	}
	rules = append(rules, SecretReadRules(m.Env)...)
	if m.Role == agentmeshv1.AgentRole_AGENT_ROLE_ROOT {
		rules = append(rules, ProcedureReadRules(m.Env["AGENT_MESH_SHARE"])...)
	}
	if len(rules) > 0 {
		argv = append(append(argv, "--disallowedTools"), rules...)
	}
	argv = append(argv, LeanArgs(m.Lean)...)
	if adapter.Fenced(m.Role) {
		// An asker or a reviewer can sit on a PR head nobody trusted: its `.claude/settings.json` hooks, its project
		// settings and its `.mcp.json` servers must not run. `user` loads only the user's own settings; the mesh's
		// hooks and statusLine (`--settings`) and its plugin (`--plugin-dir`) are not settings sources and stay.
		// Checked live on 2.1.333 against a hostile repo: with it none of the repo's hooks, `.mcp.json` servers,
		// `CLAUDE.md` / `CLAUDE.local.md` / `.claude/CLAUDE.md` / `.claude/rules`, skills, commands or agents load, and
		// the mesh's hooks, `~/.claude/CLAUDE.md` and `/code-review` stay. `claudeMdExcludes` (above) also keeps a
		// `CLAUDE.md` read lazily from a subfolder out of the context.
		argv = append(argv, "--setting-sources", "user")
	}
	argv = append(argv, "--settings", settings)
	// The daemon's skills, loaded for this session only (never installed into the user's own): the share folder
	// and the bundled and installed declarative plugins, each a Claude plugin (`.claude-plugin/plugin.json`,
	// `skills/`). The share is first in the list.
	for _, dir := range pluginDirs {
		argv = append(argv, "--plugin-dir", dir)
	}
	switch {
	case m.PlanMode && m.SkipPermissions:
		// Claude Code's own plan mode, with bypass kept in the mode cycle so the worker's shell (the mesh, tests) still runs
		// without prompts: the deny list above is what stops an edit, not plan mode.
		argv = append(argv, "--permission-mode", "plan", "--allow-dangerously-skip-permissions")
	case m.PlanMode:
		argv = append(argv, "--permission-mode", "plan")
	case m.SkipPermissions:
		argv = append(argv, "--dangerously-skip-permissions")
	}
	// A resumed session restores the mode it was in (a planner's `plan`) unless one is passed: a worker that executes
	// names it, so its ExitPlanMode does not open Claude's own dialog. A resumed root, plain agent or reviewer keeps the
	// mode its user set, and a planner with plan mode off keeps what it had.
	if !m.PlanMode && m.Role == agentmeshv1.AgentRole_AGENT_ROLE_WORKER && !m.DenyEdits && argv[1] == "--resume" {
		mode := "default"
		if m.SkipPermissions {
			mode = "bypassPermissions"
		}
		argv = append(argv, "--permission-mode", mode)
	}
	// The agent's own extra arguments (`Agent.launch_args`) go last: the daemon refused every flag above.
	argv = append(argv, m.ExtraArgs...)
	return connect.NewResponse(&adapterv1.PlanLaunchResponse{Argv: argv, Env: env, SessionId: sid, ResumeMissing: resumeMissing}), nil
}

// MeshPromptPrefix starts every doorbell the daemon types (`Doorbell`): a turn that began with it is the mesh's,
// not the user's.
const MeshPromptPrefix = "📬 [mesh]"

// payload is the part of a hook's stdin the adapter reads; anything else is ignored.
type payload struct {
	SessionID        string `json:"session_id"`
	HookEventName    string `json:"hook_event_name"`
	Source           string `json:"source"`
	Reason           string `json:"reason"`
	NotificationType string `json:"notification_type"`
	Message          string `json:"message"`
	// Prompt is the text of a UserPromptSubmit.
	Prompt   string `json:"prompt"`
	ToolName string `json:"tool_name"`
	// ToolInput is read only for a Bash call: another tool's (an MCP tool's) may hold anything, a `command` that
	// isn't a string included, and must not fail the decoding of the whole payload.
	ToolInput json.RawMessage `json:"tool_input"`
	// StopFailure: the turn ended on an API error (`rate_limit`, `billing_error`, `authentication_failed`, …).
	Error       string `json:"error"`
	ErrorDetail string `json:"error_details"`
	LastMessage string `json:"last_assistant_message"`
	// Model is on a SessionStart: the model the session runs on. Every hook carries the effort level.
	Model  string `json:"model"`
	Effort struct {
		Level string `json:"level"`
	} `json:"effort"`
	TranscriptPath string `json:"transcript_path"`
	// On a Stop: what still runs in the session and will wake it, and the timers it has set. Raw, so that a shape this
	// adapter doesn't know never fails the Stop itself.
	BackgroundTasks json.RawMessage `json:"background_tasks"`
	SessionCrons    json.RawMessage `json:"session_crons"`
}

type backgroundTask struct {
	Type        string `json:"type"`
	Status      string `json:"status"`
	Description string `json:"description"`
	Command     string `json:"command"`
}

type sessionCron struct {
	Schedule string `json:"schedule"`
	Prompt   string `json:"prompt"`
}

// openWork is what a Stop says goes on after the turn.
func openWork(p payload) []*adapterv1.OpenWork {
	var out []*adapterv1.OpenWork
	var tasks []backgroundTask
	if len(p.BackgroundTasks) > 0 && json.Unmarshal(p.BackgroundTasks, &tasks) != nil {
		out = append(out, &adapterv1.OpenWork{What: "a background task"}) // unreadable: said, so it is not taken for none
	}
	for _, t := range tasks {
		switch t.Status {
		case "completed", "failed", "killed", "stopped", "cancelled":
			continue
		}
		what := orDefault(t.Command, t.Description)
		if t.Type != "" && t.Type != "shell" {
			what = strings.TrimSuffix(t.Type+": "+what, ": ")
		}
		out = append(out, &adapterv1.OpenWork{What: orDefault(what, "a background task")})
	}
	var crons []sessionCron
	if len(p.SessionCrons) > 0 && json.Unmarshal(p.SessionCrons, &crons) != nil {
		out = append(out, &adapterv1.OpenWork{What: "a timer", Timer: true})
	}
	for _, c := range crons {
		out = append(out, &adapterv1.OpenWork{What: fmt.Sprintf("timer (%s): %s", c.Schedule, c.Prompt), Timer: true})
	}
	return out
}

// DecodeHook turns a hook's payload into neutral events. A hook from another conversation is dropped, except
// a SessionStart (a /clear starts a new conversation in the same process). An unparseable payload is a
// DecodeError, never a Stop.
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
	name := p.HookEventName
	if name == "" {
		name = m.EventName
	}
	if m.SessionId != "" && p.SessionID != "" && p.SessionID != m.SessionId && name != "SessionStart" {
		return connect.NewResponse(out), nil
	}
	switch name {
	case "SessionStart":
		emit(&adapterv1.AgentEvent{Kind: &adapterv1.AgentEvent_SessionStarted{SessionStarted: &adapterv1.SessionStarted{
			SessionId: p.SessionID, Source: p.Source, Model: p.Model, Effort: p.Effort.Level, Atis: lastAtis(p.TranscriptPath)}}})
	case "UserPromptSubmit":
		emit(&adapterv1.AgentEvent{Kind: &adapterv1.AgentEvent_TurnStarted{TurnStarted: &adapterv1.TurnStarted{
			ByMesh: strings.HasPrefix(strings.TrimSpace(p.Prompt), MeshPromptPrefix), Effort: p.Effort.Level, Atis: lastAtis(p.TranscriptPath)}}})
	case "PreToolUse", "PostToolUse":
		emit(&adapterv1.AgentEvent{Kind: &adapterv1.AgentEvent_Activity{Activity: &adapterv1.Activity{Detail: p.ToolName}}})
	case "Notification":
		if reason, ok := needsInput(p); ok {
			emit(&adapterv1.AgentEvent{Kind: &adapterv1.AgentEvent_NeedsInput{NeedsInput: &adapterv1.NeedsInput{Reason: reason}}})
		}
	case "Stop":
		emit(&adapterv1.AgentEvent{Kind: &adapterv1.AgentEvent_TurnEnded{TurnEnded: &adapterv1.TurnEnded{Model: lastModel(p.TranscriptPath), Atis: lastAtis(p.TranscriptPath), Open: openWork(p)}}})
	case "StopFailure":
		fired := time.Now()
		if m.FiredAt != nil {
			fired = m.FiredAt.AsTime()
		}
		if limit, ok := limitOf(p, fired); ok {
			emit(&adapterv1.AgentEvent{Kind: &adapterv1.AgentEvent_RateLimited{RateLimited: limit}})
		} else {
			emit(&adapterv1.AgentEvent{Kind: &adapterv1.AgentEvent_TurnFailed{TurnFailed: &adapterv1.TurnFailed{
				Error: failureText(p)}}})
		}
	case "PreCompact":
		emit(&adapterv1.AgentEvent{Kind: &adapterv1.AgentEvent_Compacting{Compacting: &adapterv1.Compacting{}}})
	case "SessionEnd":
		emit(&adapterv1.AgentEvent{Kind: &adapterv1.AgentEvent_SessionEnded{SessionEnded: &adapterv1.SessionEnded{Reason: p.Reason}}})
	case "SubagentStop":
		// A subagent's turn ended; the agent's own turn goes on. Subagents get their own roster later.
	}
	return connect.NewResponse(out), nil
}

// needsInput reads a Notification: a permission prompt or a question waits on the user; the idle reminder
// and login notices don't.
func needsInput(p payload) (string, bool) {
	switch p.NotificationType {
	case "permission_prompt":
		return orDefault(p.Message, "permission"), true
	case "elicitation_dialog":
		return orDefault(p.Message, "question"), true
	case "":
		// Versions without notification_type: only the permission message waits on the user.
		if strings.Contains(strings.ToLower(p.Message), "permission") {
			return p.Message, true
		}
	}
	return "", false
}

func orDefault(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

// ── limits ──

// limitRE reads the message of a usage limit ("You've hit your session limit · resets 3pm (America/Sao_Paulo)",
// "You're out of extra usage · resets …", "You've hit your monthly spend limit"): its prefixes are Claude Code's
// RATE_LIMIT_ERROR_PREFIXES for the rejected case, and the words after "your" name the limit. A capacity 429
// ("API Error: Request rejected (429) …") is a `rate_limit` error too, but is no usage limit: it names none of these.
var limitRE = regexp.MustCompile(`(?i)(?:you've hit your ([^·\n]*?limit)|(you're out of extra usage))`)

// modelLimitRE are the limits of one model family ("Opus limit", "Sonnet limit"); the others (session, weekly,
// usage, monthly spend, extra usage) are the account's, which every model of a chain shares.
var modelLimitRE = regexp.MustCompile(`(?i)\b(?:opus|sonnet|haiku)\b`)

// limitOf reads a StopFailure as a usage limit.
func limitOf(p payload, fired time.Time) (*adapterv1.RateLimited, bool) {
	if p.Error != "" && p.Error != "rate_limit" && p.Error != "billing_error" {
		return nil, false
	}
	for _, text := range []string{p.LastMessage, p.ErrorDetail} {
		m := limitRE.FindStringSubmatch(text)
		if m == nil {
			continue
		}
		out := &adapterv1.RateLimited{Message: firstLine(text), AllModels: !modelLimitRE.MatchString(m[1])}
		if at, ok := parseReset(text, fired); ok {
			out.ResetAt = timestamppb.New(at)
		}
		return out, true
	}
	return nil, false
}

// failureText is what a StopFailure that isn't a usage limit says: its message, else its details, else its error.
func failureText(p payload) string {
	for _, s := range []string{p.LastMessage, p.ErrorDetail, p.Error} {
		if t := firstLine(s); t != "" {
			return t
		}
	}
	return "error"
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return strings.TrimSpace(s[:i])
	}
	return s
}

// resetRE reads the time of a "resets …" tail as Claude Code writes it (utils/format.ts formatResetTime): `3pm`
// or `3:30pm` within a day, `Nov 27, 3pm` past one (the year too when it isn't this one: `Nov 27, 2027, 3pm`),
// then the zone in parentheses.
var resetRE = regexp.MustCompile(`(?i)\bresets\s+(?:([a-z]{3})\s+(\d{1,2}),\s+(?:(\d{4}),\s+)?)?(\d{1,2})(?::(\d{2}))?\s*([ap])m\b(?:\s*\(([^)]+)\))?`)

// parseReset is when the limit a message names is over. A time of day with no date is the next one after fired
// (Claude says a bare time only within 24 hours). With no zone, or one this host doesn't know, the host's local
// zone reads it.
func parseReset(text string, fired time.Time) (time.Time, bool) {
	m := resetRE.FindStringSubmatch(text)
	if m == nil {
		return time.Time{}, false
	}
	loc := time.Local
	if m[7] != "" {
		if l, err := time.LoadLocation(strings.TrimSpace(m[7])); err == nil {
			loc = l
		}
	}
	var hour, min, day, year int
	fmt.Sscanf(m[4], "%d", &hour)
	fmt.Sscanf(m[5], "%d", &min)
	if hour < 1 || hour > 12 || min > 59 {
		return time.Time{}, false
	}
	hour %= 12
	if strings.EqualFold(m[6], "p") {
		hour += 12
	}
	now := fired.In(loc)
	if m[1] == "" {
		at := time.Date(now.Year(), now.Month(), now.Day(), hour, min, 0, 0, loc)
		if !at.After(now) {
			at = at.AddDate(0, 0, 1)
		}
		return at, true
	}
	month, ok := months[strings.ToLower(m[1])]
	if !ok {
		return time.Time{}, false
	}
	fmt.Sscanf(m[2], "%d", &day)
	if m[3] != "" {
		fmt.Sscanf(m[3], "%d", &year)
	} else {
		year = now.Year()
	}
	at := time.Date(year, month, day, hour, min, 0, 0, loc)
	if m[3] == "" && at.Before(now) {
		at = at.AddDate(1, 0, 0) // a date with no year that has passed this year is next year's
	}
	return at, true
}

var months = map[string]time.Month{"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6, "jul": 7, "aug": 8,
	"sep": 9, "oct": 10, "nov": 11, "dec": 12}

// ── PreToolUse publish check ──

// ShellTools are the Claude Code tools that run a shell command from their input's `command`: Bash, Monitor (a
// watch whose output lines are events; PROTOCOL tells agents to use it) and PowerShell (Windows). The hooks read
// any tool whose input carries a `command` string as a shell call (shellCommand), so a shell tool Claude Code adds
// later is read too; a permission prompt's routing (daemon `neverForward`), which sees only the tool's name and its
// summary, goes by this list.
var ShellTools = map[string]bool{"Bash": true, "Monitor": true, "PowerShell": true}

// shellCommand is the shell command a tool call runs: its input's `command` string, whatever the tool's name (as
// secretRead reads every tool's strings). shell is false for a tool whose input holds no `command` string (a Monitor
// on a WebSocket runs none); err is set when the input of one of ShellTools can't be read.
func shellCommand(p payload) (cmd string, shell bool, err error) {
	var in map[string]json.RawMessage
	if err := json.Unmarshal(p.ToolInput, &in); err != nil {
		return "", ShellTools[p.ToolName], err
	}
	raw, ok := in["command"]
	if !ok {
		return "", false, nil
	}
	if err := json.Unmarshal(raw, &cmd); err != nil {
		return "", ShellTools[p.ToolName], err
	}
	return cmd, true, nil
}

// EvaluatePreToolUse checks a Claude PreToolUse payload against the publish rules, and says whether the tool
// call is denied and why. A shell call's command (Bash's, Monitor's, any tool's input `command`: shellCommand) is
// read by shellmatch (the same list of gh reads, the same unwrapping of `env`, `sh -c` and the like). With
// denyPublish set, a payload that can't be read is denied: the rule fails closed. It guards against an agent's
// mistake, not a determined one (a script it writes, a git alias): the role's prompt says what it may do.
func EvaluatePreToolUse(raw []byte, denyPublish bool) (bool, string) {
	if !denyPublish {
		return false, ""
	}
	var p payload
	if err := json.Unmarshal(raw, &p); err != nil {
		return true, "read-only/planning agent: the tool call could not be checked (" + err.Error() + ")"
	}
	cmd, shell, err := shellCommand(p)
	if !shell {
		return false, ""
	}
	if err != nil {
		return true, "read-only/planning agent: the shell command could not be read (" + err.Error() + ")"
	}
	if pub := shellmatch.MatchPublishCommand(cmd); pub != "" {
		return true, fmt.Sprintf("read-only/planning agent may not run %q", pub)
	}
	return false, ""
}

// CommandOf is the shell command a PreToolUse payload carries ("" for any other call); Codex's has the same shape.
func CommandOf(raw []byte) string {
	var p payload
	if json.Unmarshal(raw, &p) != nil {
		return ""
	}
	cmd, _, _ := shellCommand(p)
	return cmd
}

// EvaluatePatternKill checks a Claude PreToolUse payload's shell call (shellCommand) for a kill by pattern (`pkill`,
// `killall`, `kill $(pgrep …)`) or a stop of the live daemon (`systemctl --user stop agent-mesh`), which every agent
// is refused, not only a read-only one: it fails open, so a payload it can't read passes.
func EvaluatePatternKill(raw []byte) (bool, string) {
	var p payload
	if json.Unmarshal(raw, &p) != nil {
		return false, ""
	}
	cmd, shell, err := shellCommand(p)
	if err != nil || !shell {
		return false, ""
	}
	if what := shellmatch.MatchPatternKill(cmd); what != "" {
		return true, shellmatch.KillAdvice(what)
	}
	if what := shellmatch.MatchLiveDaemonStop(cmd); what != "" {
		return true, shellmatch.DaemonStopAdvice(what)
	}
	return false, ""
}

// DenyJSON is what a Claude PreToolUse hook prints to deny a tool call.
func DenyJSON(reason string) []byte {
	b, _ := json.Marshal(map[string]any{"hookSpecificOutput": map[string]any{"hookEventName": "PreToolUse",
		"permissionDecision": "deny", "permissionDecisionReason": reason}})
	return append(b, '\n')
}

// PermissionJSON is what a Claude PermissionRequest hook prints to answer a prompt: `allow`, or `deny` with the
// reason Claude reads. Any other decision prints nothing (the prompt stays).
func PermissionJSON(decision, reason string) []byte {
	return PermissionAnswer{Decision: decision, Reason: reason}.JSON("", nil)
}

// PermissionAnswer is a decision on a prompt, with what a form tool needs on top of it.
type PermissionAnswer struct {
	Decision, Reason string
	// Answers are the user's answers to an AskUserQuestion, by the question's text.
	Answers map[string]string
	// Mode is the permission mode an approved ExitPlanMode goes on in (`default`, `acceptEdits`, `auto`), or empty to leave it
	// to Claude.
	Mode string
}

// JSON is what the hook prints for the tool and its input. Claude ignores an `allow` for AskUserQuestion and
// ExitPlanMode that has no `updatedInput` (it still shows its dialog), so those carry the input back: the questions
// with the user's `answers` added, the plan as it was, and, for a plan, `updatedPermissions` to set the mode.
func (a PermissionAnswer) JSON(tool string, input json.RawMessage) []byte {
	d := map[string]any{"behavior": a.Decision}
	switch a.Decision {
	case "allow":
		switch tool {
		case ToolAskUserQuestion:
			var in map[string]json.RawMessage
			if json.Unmarshal(input, &in) != nil || len(a.Answers) == 0 {
				return nil
			}
			ans, _ := json.Marshal(a.Answers)
			in["answers"] = ans
			d["updatedInput"] = in
		case ToolExitPlanMode:
			if !json.Valid(input) {
				return nil
			}
			d["updatedInput"] = input
			if a.Mode != "" {
				d["updatedPermissions"] = []map[string]string{{"type": "setMode", "mode": a.Mode, "destination": "session"}}
			}
		}
	case "deny":
		d["message"] = a.Reason
	default:
		return nil
	}
	b, _ := json.Marshal(map[string]any{"hookSpecificOutput": map[string]any{"hookEventName": "PermissionRequest", "decision": d}})
	return append(b, '\n')
}

// GuardPrompt says whether a tool prompt raised in a permission mode is Claude Code's own last guard: the mode asks for
// nothing else. skip is a launch with its prompts off (adapter.EnvSkipPermissions), which plan mode keeps for its shell.
// `default` and `acceptEdits` ask by themselves: a person switched the session to them.
func GuardPrompt(mode string, skip bool) bool {
	return mode == "bypassPermissions" || mode == "auto" || mode == "plan" && skip
}

// PermissionSummary is what a parent is told of a prompt: the tool's command or path, never what it would write
// (an Edit's new text, a Write's content). Tools whose input has neither give an empty summary.
func PermissionSummary(input json.RawMessage) string {
	var in map[string]json.RawMessage
	if json.Unmarshal(input, &in) != nil {
		return ""
	}
	for _, k := range []string{"command", "file_path", "notebook_path", "path", "url", "pattern", "query"} {
		var s string
		if raw, ok := in[k]; ok && json.Unmarshal(raw, &s) == nil && s != "" {
			return s
		}
	}
	return ""
}

// ReadInputBox reads the input box from a repaint: Claude's rules box, its `Try …` placeholder dim.
func (a *Adapter) ReadInputBox(_ context.Context, req *connect.Request[adapterv1.ReadInputBoxRequest]) (*connect.Response[adapterv1.ReadInputBoxResponse], error) {
	return connect.NewResponse(adapter.ReadInputBox(req.Msg, inputbox.Claude)), nil
}

// claudeMdExcludes lists the globs of `claudeMdExcludes` for a read-only agent's folder: every `CLAUDE.md` under its
// working folder (also by its symlink-resolved path) and under the repo's main checkout, so a file of a PR head Claude
// Code would read lazily from a subfolder never enters the context. Empty when there is no folder.
func claudeMdExcludes(cwd, repo string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(dir string) {
		if dir == "" {
			return
		}
		g := filepath.Join(filepath.Clean(dir), "**")
		if !seen[g] {
			seen[g] = true
			out = append(out, g)
		}
	}
	for _, dir := range []string{cwd, repo} {
		if dir == "" {
			continue
		}
		add(dir)
		if real, err := filepath.EvalSymlinks(dir); err == nil {
			add(real)
		}
	}
	return out
}
