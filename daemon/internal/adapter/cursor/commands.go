package cursor

import (
	"context"
	"path/filepath"

	"connectrpc.com/connect"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter"
)

// builtinCommands are Grok Build's slash commands (grok's bundled user guide, 04-slash-commands.md on
// 2.0.21). DialogBare marks the ones that open a picker or modal in the TUI instead of taking typed text.
var builtinCommands = []adapter.Cmd{
	{Name: "new", Desc: "Start a new conversation"},
	{Name: "resume", Desc: "Resume a previous conversation", Dialog: adapter.DialogBare},
	{Name: "dashboard", Desc: "Open the agent dashboard", Dialog: adapter.DialogBare},
	{Name: "compact", Desc: "Compress the conversation history"},
	{Name: "context", Desc: "Show the context window split"},
	{Name: "session-info", Desc: "Show session details and usage"},
	{Name: "fork", Desc: "Fork the conversation"},
	{Name: "rewind", Desc: "Rewind to an earlier turn"},
	{Name: "tree", Desc: "Show the conversation tree"},
	{Name: "copy", Desc: "Copy the last response"},
	{Name: "export", Desc: "Export the session transcript"},
	{Name: "quit", Desc: "Exit Grok Build", Danger: true},
	{Name: "home", Desc: "Return to the welcome screen"},
	{Name: "delete", Desc: "Delete the current session", Danger: true},
	{Name: "rename", Desc: "Rename the session", Hint: "<title>"},
	{Name: "model", Desc: "Choose the model", Hint: "[model]", Dialog: adapter.DialogBare},
	{Name: "models", Desc: "List available models", Dialog: adapter.DialogBare},
	{Name: "effort", Desc: "Set the reasoning effort", Hint: "<level>"},
	{Name: "context-window", Desc: "Set the context window size", Hint: "<size>"},
	{Name: "always-approve", Desc: "Auto-approve tool executions"},
	{Name: "auto-review", Desc: "Auto-review tool executions"},
	{Name: "multiline", Desc: "Toggle multiline input"},
	{Name: "history", Desc: "Show prompt history", Dialog: adapter.DialogBare},
	{Name: "compact-mode", Desc: "Toggle compact display"},
	{Name: "density", Desc: "Set the tool-call display density", Dialog: adapter.DialogBare},
	{Name: "vim-mode", Desc: "Toggle vim mode"},
	{Name: "minimal", Desc: "Switch to the minimal screen"},
	{Name: "fullscreen", Desc: "Switch to the fullscreen screen"},
	{Name: "plan", Desc: "Switch to plan mode"},
	{Name: "view-plan", Desc: "Preview the saved plan"},
	{Name: "memory", Desc: "Manage memory", Dialog: adapter.DialogBare},
	{Name: "flush", Desc: "Flush memory capture"},
	{Name: "dream", Desc: "Run memory consolidation"},
	{Name: "remember", Desc: "Save a memory note", Hint: "<text>"},
	{Name: "hooks", Desc: "Manage hooks", Dialog: adapter.DialogBare},
	{Name: "plugins", Desc: "Manage plugins", Dialog: adapter.DialogBare},
	{Name: "marketplace", Desc: "Open the plugin marketplace", Dialog: adapter.DialogBare},
	{Name: "skills", Desc: "List skills", Hint: "[name]", Dialog: adapter.DialogBare},
	{Name: "imagine", Desc: "Generate an image", Hint: "<description>"},
	{Name: "imagine-video", Desc: "Generate a video", Hint: "<description>"},
	{Name: "loop", Desc: "Run a prompt on an interval", Hint: "[interval] <prompt>"},
	{Name: "goal", Desc: "Set or show the session goal"},
	{Name: "deep-research", Desc: "Run deep research", Hint: "<query>"},
	{Name: "workflow", Desc: "Run a workflow", Dialog: adapter.DialogBare},
	{Name: "workflows", Desc: "List workflows", Dialog: adapter.DialogBare},
	{Name: "theme", Desc: "Choose the theme", Dialog: adapter.DialogBare},
	{Name: "feedback", Desc: "Send feedback", Hint: "[message]"},
	{Name: "btw", Desc: "Ask a side question"},
	{Name: "mcps", Desc: "Manage MCP servers", Dialog: adapter.DialogBare},
	{Name: "doctor", Desc: "Check terminal and input support"},
	{Name: "release-notes", Desc: "Show release notes"},
	{Name: "docs", Desc: "Browse the Grok Build guides", Dialog: adapter.DialogBare},
	{Name: "tutorial", Desc: "Open the tutorial"},
	{Name: "import-claude", Desc: "Import Claude Code configuration"},
	{Name: "config-agents", Desc: "Manage agent definitions", Dialog: adapter.DialogBare},
	{Name: "personas", Desc: "Manage personas", Dialog: adapter.DialogBare},
	{Name: "login", Desc: "Log in to Grok Build", Dialog: adapter.DialogAlways},
	{Name: "logout", Desc: "Log out of Grok Build", Danger: true},
	{Name: "team", Desc: "List or switch the team", Hint: "[id|name]"},
	{Name: "usage", Desc: "Show plan usage"},
	{Name: "privacy", Desc: "Show privacy settings"},
	{Name: "settings", Desc: "Open settings", Dialog: adapter.DialogBare},
	{Name: "timestamps", Desc: "Set timestamp display", Hint: "<off|minimal|on>"},
	{Name: "help", Desc: "Show help", Dialog: adapter.DialogAlways},
}

// ListCommands lists the built-ins plus the skills grok reads from disk (~/.grok/skills, ~/.cursor/skills,
// ~/.agents/skills, and the worktree's .grok/skills, .cursor/skills and .agents/skills).
func (a *Adapter) ListCommands(_ context.Context, req *connect.Request[adapterv1.ListCommandsRequest]) (*connect.Response[adapterv1.ListCommandsResponse], error) {
	var skills []adapter.Cmd
	env := req.Msg.Env
	if home := env["HOME"]; home != "" {
		skills = append(skills, adapter.SkillCmds(filepath.Join(home, ".grok", "skills"), "", "user")...)
		skills = append(skills, adapter.SkillCmds(filepath.Join(home, ".cursor", "skills"), "", "user")...)
		skills = append(skills, adapter.SkillCmds(filepath.Join(home, ".agents", "skills"), "", "user")...)
	}
	if cwd := req.Msg.Cwd; cwd != "" {
		for _, d := range []string{".grok/skills", ".cursor/skills", ".agents/skills"} {
			skills = append(skills, adapter.SkillCmds(filepath.Join(cwd, d), "", "project")...)
		}
	}
	return connect.NewResponse(&adapterv1.ListCommandsResponse{Commands: adapter.MergeCommands(adapter.Commands(builtinCommands), adapter.Commands(skills))}), nil
}
