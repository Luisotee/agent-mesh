package opencode

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"connectrpc.com/connect"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter"
	"github.com/Luisotee/agent-mesh/daemon/internal/probe"
)

// CommandsVersion is the OpenCode version the table below was read from (the `/` popup of 1.19.6, with and
// without a session; the dialog column was run live on it: an action command runs on one Enter, `/export` and
// `/rename` open their dialog even with an argument, `/fork` opens a modal, `/init` expands its prompt and starts a
// turn). The TUI lists its built-ins only in a terminal, so they are a table; the commands a repo or
// the user defines are read from `opencode debug config` (its `command` map, which includes the `command`
// folders' markdown files). A command a newer OpenCode has and this lacks is simply not offered.
const CommandsVersion = "1.19.6"

var builtinCommands = []adapter.Cmd{
	{Name: "agents", Desc: "Switch agent", Dialog: adapter.DialogAlways},
	{Name: "compact", Aliases: []string{"summarize"}, Desc: "Compact session"},
	{Name: "connect", Desc: "Connect provider", Dialog: adapter.DialogAlways},
	{Name: "copy", Desc: "Copy session transcript"},
	{Name: "debug", Desc: "View debug info", Dialog: adapter.DialogAlways},
	{Name: "diff", Desc: "Open diff viewer", Dialog: adapter.DialogAlways},
	{Name: "editor", Desc: "Open editor", Dialog: adapter.DialogAlways},
	{Name: "exit", Aliases: []string{"quit", "q"}, Desc: "Exit the app", Danger: true},
	{Name: "export", Desc: "Export session transcript", Dialog: adapter.DialogAlways},
	{Name: "fork", Desc: "Fork session", Dialog: adapter.DialogAlways},
	{Name: "help", Desc: "Help", Dialog: adapter.DialogAlways},
	{Name: "init", Desc: "Guided AGENTS.md setup"},
	{Name: "mcps", Desc: "Toggle MCPs", Dialog: adapter.DialogAlways},
	{Name: "models", Desc: "Switch model", Dialog: adapter.DialogAlways},
	{Name: "move", Desc: "Move to another project dir", Dialog: adapter.DialogAlways},
	{Name: "new", Desc: "New session"},
	{Name: "redo", Desc: "Redo"},
	{Name: "rename", Desc: "Rename session", Dialog: adapter.DialogAlways},
	{Name: "review", Desc: "Review changes [commit|branch|pr], defaults to uncommitted", Hint: "[commit|branch|pr]"},
	{Name: "sessions", Desc: "Switch session", Dialog: adapter.DialogAlways},
	{Name: "skills", Desc: "Skills", Dialog: adapter.DialogAlways},
	{Name: "status", Desc: "View status", Dialog: adapter.DialogAlways},
	{Name: "themes", Desc: "Switch theme", Dialog: adapter.DialogAlways},
	{Name: "thinking", Aliases: []string{"toggle-thinking"}, Desc: "Toggle thinking visibility"},
	{Name: "timeline", Desc: "Jump to message", Dialog: adapter.DialogAlways},
	{Name: "timestamps", Aliases: []string{"toggle-timestamps"}, Desc: "Toggle timestamps"},
	{Name: "undo", Desc: "Undo previous message"},
}

// SessionOnlyCommands are the built-ins that need a session: before the first prompt OpenCode answers
// `No matching items` to them (and `/rename` fuzzy-matches `/review`), so the daemon leaves them out of an agent's
// list until it has a session.
var SessionOnlyCommands = []string{"timestamps", "thinking", "copy", "export", "rename", "fork", "undo", "redo", "compact", "timeline"}

// ListCommands lists the built-ins and the custom commands of the agent's worktree and the user's config.
func (a *Adapter) ListCommands(ctx context.Context, req *connect.Request[adapterv1.ListCommandsRequest]) (*connect.Response[adapterv1.ListCommandsResponse], error) {
	m := req.Msg
	cmds := adapter.Commands(builtinCommands)
	bin := m.Binary
	if bin == "" {
		bin = "opencode"
	}
	if m.Cwd == "" {
		return connect.NewResponse(&adapterv1.ListCommandsResponse{Commands: cmds}), nil // no directory: the table alone
	}
	args := []string{"debug", "config"}
	env := commandsEnv(m)
	a.LineOf(ctx, bin, env)
	if line, known := a.cachedLine(bin, env); !known || line == LineV2 {
		// On V2 a plain `debug config` goes through the shared background service (`serve --service`), and when that
		// service is unresponsive the client restarts it as a recovery (checked live 2026-12-12). The restarted
		// service boots every recent location with no mesh config and drains their busy sessions, which refuse with
		// `Agent not found: "mesh-…"` (their stored agents exist only in a mesh launch's config) and are interrupted.
		// `--standalone` reads the config with a private server instead, as every mesh launch and headless run does,
		// so this probe can never start or repair that service. An unknown line (the `--version` probe failed, which
		// happens under the same load as an unresponsive service) counts as V2 here: plain on a real V2 is the harm,
		// while `--standalone` on a real V1 at worst loses the custom-command list, which the error path tolerates.
		args = append(args, "--standalone")
	}
	out, err := probe.Run(ctx, probe.Spec{Bin: bin, Args: args, Cwd: m.Cwd, Env: mapToEnv(env),
		Dir: a.ProbeDir, Timeout: 10 * time.Second})
	if err == nil {
		cmds = adapter.MergeCommands(cmds, adapter.Commands(customCommands(out)))
	}
	return connect.NewResponse(&adapterv1.ListCommandsResponse{Commands: cmds}), nil
}

type configCommand struct {
	Description string `json:"description"`
	Template    string `json:"template"`
}

// customCommands reads the custom-command map of `opencode debug config`: V1 prints one object carrying `command`,
// V2 an array of its config sources, whose documents carry `commands` (checked live on 2.5.1).
func customCommands(out []byte) []adapter.Cmd {
	text := strings.TrimSpace(string(out))
	// The command prints its JSON after any log lines: from the first bracket or brace.
	if i := strings.IndexAny(text, "[{"); i >= 0 {
		text = text[i:]
	}
	commands := map[string]configCommand{}
	if strings.HasPrefix(text, "[") {
		var docs []struct {
			Info *struct {
				Commands map[string]configCommand `json:"commands"`
			} `json:"info"`
		}
		if json.Unmarshal([]byte(text), &docs) != nil {
			return nil
		}
		for _, d := range docs { // later sources override earlier ones, as the config resolves
			if d.Info == nil {
				continue
			}
			for name, c := range d.Info.Commands {
				commands[name] = c
			}
		}
	} else {
		var cfg struct {
			Command map[string]configCommand `json:"command"`
		}
		if json.Unmarshal([]byte(text), &cfg) != nil {
			return nil
		}
		commands = cfg.Command
	}
	var cs []adapter.Cmd
	for name, c := range commands {
		desc := c.Description
		if desc == "" {
			desc = oneLine(c.Template)
		}
		cs = append(cs, adapter.Cmd{Name: name, Desc: desc, Source: "custom"})
	}
	return cs
}

func oneLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if r := []rune(s); len(r) > 120 { // by characters: a cut inside one would be invalid UTF-8, which a proto string refuses
		s = string(r[:120]) + "…"
	}
	return s
}

// commandsEnv is the environment of `opencode debug config`: no mesh identity (the probe is nobody's agent) and, for an
// asker or a reviewer, no project config: a PR head's `.opencode/` plugins run when the config is read, which the
// agent's own launch prevents the same way (`OPENCODE_DISABLE_PROJECT_CONFIG`).
func commandsEnv(m *adapterv1.ListCommandsRequest) map[string]string {
	env := map[string]string{}
	for k, v := range m.Env {
		if !strings.HasPrefix(k, "AGENT_MESH_") {
			env[k] = v
		}
	}
	if m.ReadOnly {
		env["OPENCODE_DISABLE_PROJECT_CONFIG"] = "1"
		env["OPENCODE_DISABLE_EXTERNAL_SKILLS"] = "1"
	}
	return env
}
