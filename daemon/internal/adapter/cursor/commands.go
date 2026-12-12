package cursor

import (
	"context"
	"path/filepath"

	"connectrpc.com/connect"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter"
)

// builtinCommands are the Cursor CLI's slash commands (from peer tools' handling; not verified live).
var builtinCommands = []adapter.Cmd{
	{Name: "agent", Desc: "Switch to agent mode"},
	{Name: "allowlist", Desc: "Manage allowed commands", Dialog: adapter.DialogBare},
	{Name: "approve", Desc: "Approve pending actions"},
	{Name: "background", Desc: "Run in the background"},
	{Name: "chat", Desc: "Ask a chat question without editing"},
	{Name: "clear", Desc: "Clear the conversation"},
	{Name: "cloud", Desc: "Run the task in the cloud"},
	{Name: "copy", Desc: "Copy the last response"},
	{Name: "edit", Desc: "Switch to edit mode"},
	{Name: "exit", Desc: "Exit Cursor", Danger: true},
	{Name: "feedback", Desc: "Send feedback", Dialog: adapter.DialogBare},
	{Name: "fork", Desc: "Fork the conversation"},
	{Name: "help", Desc: "Show help", Dialog: adapter.DialogAlways},
	{Name: "login", Desc: "Log in to Cursor", Dialog: adapter.DialogAlways},
	{Name: "logout", Desc: "Log out of Cursor", Dialog: adapter.DialogBare, Danger: true},
	{Name: "mcp", Desc: "Manage MCP servers", Dialog: adapter.DialogBare},
	{Name: "model", Desc: "Choose the model", Hint: "[model]", Dialog: adapter.DialogBare},
	{Name: "new", Desc: "Start a new conversation"},
	{Name: "plan", Desc: "Switch to plan mode"},
	{Name: "quit", Desc: "Exit Cursor", Danger: true},
	{Name: "resume", Desc: "Resume a previous conversation", Dialog: adapter.DialogBare},
	{Name: "rules", Desc: "Show the rules in effect", Dialog: adapter.DialogAlways},
	{Name: "run", Desc: "Run a command", Hint: "<command>"},
	{Name: "settings", Desc: "Open settings", Dialog: adapter.DialogBare},
	{Name: "status", Desc: "Show session status", Dialog: adapter.DialogAlways},
	{Name: "terminal", Desc: "Open the terminal"},
	{Name: "undo", Desc: "Undo the last edit"},
	{Name: "version", Desc: "Show the Cursor version", Dialog: adapter.DialogAlways},
}

// ListCommands lists the built-ins plus the skills Cursor reads from disk (~/.cursor/skills, ~/.agents/skills,
// and the worktree's .cursor/skills and .agents/skills).
func (a *Adapter) ListCommands(_ context.Context, req *connect.Request[adapterv1.ListCommandsRequest]) (*connect.Response[adapterv1.ListCommandsResponse], error) {
	var skills []adapter.Cmd
	env := req.Msg.Env
	if home := env["HOME"]; home != "" {
		skills = append(skills, adapter.SkillCmds(filepath.Join(home, ".cursor", "skills"), "", "user")...)
		skills = append(skills, adapter.SkillCmds(filepath.Join(home, ".agents", "skills"), "", "user")...)
	}
	if cwd := req.Msg.Cwd; cwd != "" {
		for _, d := range []string{".cursor/skills", ".agents/skills"} {
			skills = append(skills, adapter.SkillCmds(filepath.Join(cwd, d), "", "project")...)
		}
	}
	return connect.NewResponse(&adapterv1.ListCommandsResponse{Commands: adapter.MergeCommands(adapter.Commands(builtinCommands), adapter.Commands(skills))}), nil
}
