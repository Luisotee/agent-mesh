package codex

import (
	"context"
	"path/filepath"

	"connectrpc.com/connect"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter"
)

// builtinCommands are Codex's TUI slash commands (from OpenAI's docs; not verified live on this host).
var builtinCommands = []adapter.Cmd{
	{Name: "approvals", Desc: "Choose what Codex may do without asking first", Hint: "[mode]", Dialog: adapter.DialogBare},
	{Name: "clear", Desc: "Clear the terminal and start a new conversation"},
	{Name: "compact", Desc: "Summarize the conversation so far to free context"},
	{Name: "copy", Desc: "Copy the last response to the clipboard"},
	{Name: "diff", Desc: "Show the changes made in this session", Dialog: adapter.DialogAlways},
	{Name: "exit", Desc: "Exit Codex", Danger: true},
	{Name: "feedback", Desc: "Send feedback on Codex", Dialog: adapter.DialogBare},
	{Name: "fork", Desc: "Fork the current conversation"},
	{Name: "goal", Desc: "Set or view the goal for this conversation", Hint: "[text]"},
	{Name: "help", Desc: "Show help", Dialog: adapter.DialogAlways},
	{Name: "hooks", Desc: "View and manage lifecycle hooks", Dialog: adapter.DialogBare},
	{Name: "init", Desc: "Create an AGENTS.md with instructions for this project"},
	{Name: "mcp", Desc: "List configured MCP servers", Dialog: adapter.DialogBare},
	{Name: "mention", Desc: "Mention a file in the prompt", Hint: "<path>"},
	{Name: "model", Desc: "Choose the model and reasoning effort", Hint: "[model]", Dialog: adapter.DialogBare},
	{Name: "new", Desc: "Start a new conversation in the same CLI"},
	{Name: "personality", Desc: "Choose the assistant's personality", Hint: "[name]", Dialog: adapter.DialogBare},
	{Name: "plan", Desc: "Switch to plan mode and ask for a plan"},
	{Name: "permissions", Desc: "Show Codex's sandbox and approval settings", Dialog: adapter.DialogAlways},
	{Name: "quit", Desc: "Exit Codex", Danger: true},
	{Name: "resume", Desc: "Resume a previous conversation", Hint: "[id]", Dialog: adapter.DialogBare},
	{Name: "review", Desc: "Review the working tree", Hint: "[focus]"},
	{Name: "rewind", Desc: "Go back to an earlier point in the conversation", Dialog: adapter.DialogBare},
	{Name: "status", Desc: "Show session, model and token status", Dialog: adapter.DialogAlways},
	{Name: "usage", Desc: "Show usage and limits", Dialog: adapter.DialogBare},
	{Name: "vim", Desc: "Toggle Vim mode for the input"},
}

// ListCommands lists the built-ins plus the skills Codex reads from disk ($CODEX_HOME/skills, ~/.agents/skills,
// and the worktree's .codex/skills and .agents/skills).
func (a *Adapter) ListCommands(_ context.Context, req *connect.Request[adapterv1.ListCommandsRequest]) (*connect.Response[adapterv1.ListCommandsResponse], error) {
	var skills []adapter.Cmd
	env := req.Msg.Env
	if h := env["CODEX_HOME"]; h != "" {
		skills = append(skills, adapter.SkillCmds(filepath.Join(h, "skills"), "", "user")...)
	} else if home := env["HOME"]; home != "" {
		skills = append(skills, adapter.SkillCmds(filepath.Join(home, ".codex", "skills"), "", "user")...)
		skills = append(skills, adapter.SkillCmds(filepath.Join(home, ".agents", "skills"), "", "user")...)
	}
	if cwd := req.Msg.Cwd; cwd != "" {
		for _, d := range []string{".codex/skills", ".agents/skills"} {
			skills = append(skills, adapter.SkillCmds(filepath.Join(cwd, d), "", "project")...)
		}
	}
	return connect.NewResponse(&adapterv1.ListCommandsResponse{Commands: adapter.MergeCommands(adapter.Commands(builtinCommands), adapter.Commands(skills))}), nil
}
