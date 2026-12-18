package daemon

import (
	"context"
	"sort"
	"strings"
	"sync"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/proc"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// Launch arguments: the extra command-line arguments an agent's CLI starts with (`claude --chrome`), kept on the
// agent (`Agent.launch_args`) so its spawn, resume, reopen and restart carry them, as `Agent.mcp` does. Where a new
// agent's come from, first match: its spawn's own (`SpawnAgentRequest.launch`), its project's entry in
// `launch.projects`, the host's `launch.args.<cli>`. The daemon refuses a flag it sets itself (settings.CheckLaunchArgs).

// effectiveLaunch is the launch arguments of a new agent of kind in repo: the request's when it gave some (an empty
// list means none), else the project's, else the host's.
func (d *Daemon) effectiveLaunch(r store.Reader, kind, repo string, req *v1.LaunchArgs) ([]string, error) {
	kind = settings.CanonicalKind(kind)
	if req != nil {
		args := append([]string(nil), req.Args...)
		return args, d.checkLaunch(kind, args)
	}
	if args, ok := d.projectLaunch(r, kind, repo); ok {
		return args, d.checkLaunch(kind, args)
	}
	args, err := d.settingStrings(r, "launch.args."+kind)
	if err != nil {
		return nil, nil // a kind with no leaf: none
	}
	return args, d.checkLaunch(kind, args)
}

func (d *Daemon) checkLaunch(kind string, args []string) error {
	if err := settings.CheckLaunchArgs(kind, args); err != nil {
		return invalid("%v", err)
	}
	return nil
}

// projectLaunch is the repo's own arguments for kind in `launch.projects` (the repo's top folder, or a linked
// worktree of it, as `projectMode` matches), and whether its entry names the kind at all (an empty list is an answer).
func (d *Daemon) projectLaunch(r store.Reader, kind, repo string) ([]string, bool) {
	if repo == "" {
		return nil, false
	}
	v, err := d.Setting(r, "launch.projects")
	if err != nil {
		return nil, false
	}
	m, _ := v.(map[string]any)
	if len(m) == 0 {
		return nil, false
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	find := func(dir string) ([]string, bool) {
		for _, k := range keys {
			if !inRepoList([]string{k}, dir) {
				continue
			}
			byKind, _ := m[k].(map[string]any)
			if list, ok := byKind[kind]; ok {
				args, err := settings.LaunchArgsOf(list)
				return args, err == nil
			}
			for bk, list := range byKind { // a `launch.projects` entry under a kind alias ("grok" for cursor)
				if settings.CanonicalKind(bk) == kind {
					args, err := settings.LaunchArgsOf(list)
					return args, err == nil
				}
			}
		}
		return nil, false
	}
	if args, ok := find(repo); ok {
		return args, true
	}
	if main := mainCheckout(repo); main != "" && main != repo {
		return find(main)
	}
	return nil, false
}

// launchEnv adds what an agent's launch arguments need in its environment. Claude loads a folder added with
// `--add-dir` for its skills and subagents only; its CLAUDE.md and rules come with this variable.
func launchEnv(a *v1.Agent, env map[string]string) {
	if a.Kind != claude.Kind {
		return
	}
	for _, arg := range a.LaunchArgs {
		if arg == "--add-dir" || strings.HasPrefix(arg, "--add-dir=") {
			env["CLAUDE_CODE_ADDITIONAL_DIRECTORIES_CLAUDE_MD"] = "1"
			return
		}
	}
}

// gitBashEnv points every agent's shell tool at Git Bash on Windows, so the commands an agent runs are bash, which the
// mesh's guards read (shellmatch), instead of PowerShell: Claude Code by CLAUDE_CODE_GIT_BASH_PATH with its PowerShell
// tool off, OpenCode by OPENCODE_GIT_BASH_PATH with SHELL naming it (it keeps pwsh first otherwise). A value the user
// set (`--agent-env`, meshd's own environment) stays. Without Git Bash the CLIs keep their own shells, and the guards'
// PowerShell and cmd forms still apply; that is logged once. agy has no such setting: it runs PowerShell or cmd.
var noGitBashOnce sync.Once

func (d *Daemon) gitBashEnv(env map[string]string) {
	if !isWindows {
		return
	}
	bash := proc.GitBash()
	if bash == "" {
		noGitBashOnce.Do(func() {
			d.log.Warn("no Git Bash found (Git for Windows): agents run commands in PowerShell or cmd, which the guards read less fully than bash")
		})
		return
	}
	for k, v := range map[string]string{
		"CLAUDE_CODE_GIT_BASH_PATH":       bash,
		"CLAUDE_CODE_USE_POWERSHELL_TOOL": "0",
		"OPENCODE_GIT_BASH_PATH":          bash,
		"SHELL":                           bash,
	} {
		if env[k] == "" {
			env[k] = v
		}
	}
}

// reaperEnv turns off Claude Code's own low-memory kill of an agent's background commands unless `claude.bg_shell_reaper`
// is true. Claude stops a background shell (a gate, a long test run) with SIGTERM when the host is short of memory,
// whatever a gate was admitted to run; the variable is read from the process environment at start, so it goes in the launch's
// env, not in `--settings`.
func (d *Daemon) reaperEnv(ctx context.Context, a *v1.Agent, env map[string]string) {
	if a.Kind != claude.Kind {
		return
	}
	if v, err := d.Setting(d.store.Read(ctx), "claude.bg_shell_reaper"); err == nil {
		if on, ok := v.(bool); ok && on {
			return
		}
	}
	env["CLAUDE_CODE_DISABLE_BG_SHELL_PRESSURE_REAP"] = "1"
}

// memoryEnv turns off Claude Code's own auto-memory for an agent unless `claude.auto_memory` is true. The user's
// preferences go in agent-mesh's guidance and their servers in the knowledge store, which every agent (free models
// included) reads; a Claude-only memory file is read by nobody else and drifts from them. Claude's memory prompt sits
// in its system prompt, which outranks any rules file, so the variable (read from the process environment) is the
// only reliable switch.
func (d *Daemon) memoryEnv(ctx context.Context, a *v1.Agent, env map[string]string) {
	if a.Kind != claude.Kind {
		return
	}
	if v, err := d.Setting(d.store.Read(ctx), "claude.auto_memory"); err == nil {
		if on, ok := v.(bool); ok && on {
			return
		}
	}
	env["CLAUDE_CODE_DISABLE_AUTO_MEMORY"] = "1"
}

// todoToolsEnv gives a lead or a worker Claude Code's task tools unless `claude.todo_tools` is false. Claude 5 models
// get no `TodoWrite` or `Task*` tools without CLAUDE_CODE_ENABLE_TODO_TOOLS=true, so the plan progress the apps show
// (read from those calls) stays empty; the variable is read from the process environment. Askers, reviewers and a
// plain chat keep their tool set: they have no plan to show.
func (d *Daemon) todoToolsEnv(ctx context.Context, a *v1.Agent, env map[string]string) {
	if a.Kind != claude.Kind || a.Plain || (a.Role != v1.AgentRole_AGENT_ROLE_WORKER && a.Role != v1.AgentRole_AGENT_ROLE_ROOT) {
		return
	}
	if v, err := d.Setting(d.store.Read(ctx), "claude.todo_tools"); err == nil {
		if on, ok := v.(bool); ok && !on {
			return
		}
	}
	env["CLAUDE_CODE_ENABLE_TODO_TOOLS"] = "true"
}
