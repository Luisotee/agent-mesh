package daemon

import (
	"sort"
	"strings"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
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
