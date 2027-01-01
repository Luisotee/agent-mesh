package cursor

import (
	"encoding/json"
	"strings"
)

// PermissionTimeout is the seconds a grok PreToolUse permission hook may run: it is held while the agent's
// parent or the user decides (`permission.wait`, `permission.user_wait`, at most 3600), as Claude's
// PermissionRequest hook is. Grok accepts any non-negative hook timeout (verified live on 2.0.21 with a
// 3700-second handler and a 6-second hold under it).
const PermissionTimeout = 3700

// EnvSkipPermissions marks a launch that already bypasses approvals (`--always-approve`): its permission
// hooks answer `allow` at once instead of putting every shell command and MCP call to the parent again.
// PlanLaunch sets it in the agent's environment (which its hooks inherit) only in that case; the agent's own
// shell commands run in children of the CLI process and cannot change the environment the CLI passes to its
// hooks.
const EnvSkipPermissions = "AGENT_MESH_CURSOR_SKIP_PERMISSIONS"

// ToolBash is the tool name a shell prompt is sent to the daemon under: the daemon's publish and deploy checks and
// its prompts read a shell command the same way a Claude `Bash` prompt's.
const ToolBash = "Bash"

// shellTools are the PreToolUse tool names grok gives its shell tool, on the routes it runs: the daemon
// route's and the compatibility preset's `Shell`, the native route's `run_terminal_command` (verified live).
var shellTools = map[string]bool{
	"run_terminal_command": true, "run_terminal_cmd": true, "Shell": true, "shell": true,
	"bash": true, "Bash": true, "shell_tool_call": true,
}

// IsShellTool reports whether a PreToolUse tool name is grok's shell tool.
func IsShellTool(tool string) bool { return shellTools[tool] }

// IsMCPTool reports whether a PreToolUse tool name is an MCP tool: grok names them `<server>__<tool>` (the
// form its MCPTool(server__tool) permission rules take).
func IsMCPTool(tool string) bool {
	return strings.Contains(tool, "__") && !IsShellTool(tool)
}

// IsPermissionTool reports whether a PreToolUse call is one the mesh relays to the daemon: a shell command
// or an MCP call (the old beforeShellExecution/beforeMCPExecution pair). Other tools — reads and edits —
// are the agent's ordinary work and are only reported.
func IsPermissionTool(tool string) bool { return IsShellTool(tool) || IsMCPTool(tool) }

// ToolQuestion is grok's tool for asking the person at its terminal a question, and the name the daemon's prompt has. Its
// Cursor toolset and the daemon route call it `AskQuestion` (grok's guide, "Tool Name Aliases"). PreToolUse runs before
// it as before any tool, and a denial's reason goes to the model (not seen live for this tool).
const ToolQuestion = "ask_user_question"

func isQuestionTool(tool string) bool {
	return tool == ToolQuestion || tool == "AskQuestion" || tool == "AskUserQuestion"
}

// QuestionInput is the input of a PreToolUse payload whose tool asks the user a question, or nil for any other tool.
func QuestionInput(payload []byte) (input json.RawMessage, toolUseID string) {
	var p preToolPayload
	if json.Unmarshal(payload, &p) != nil || !isQuestionTool(p.tool()) {
		return nil, ""
	}
	input = p.ToolInput
	if len(input) == 0 {
		input = p.ToolInputSnake
	}
	if len(input) == 0 {
		input = json.RawMessage("{}")
	}
	if p.ToolUseID == "" {
		p.ToolUseID = p.ToolUseIDSnake
	}
	return input, p.ToolUseID
}

// preToolPayload is the part of a PreToolUse payload ParsePermission reads, under either naming: live grok
// sends `toolName`/`toolInput` (camelCase) and `tool_name`/`tool_input` (snake_case) side by side. The tool
// inputs stay raw (as Claude's payload reads them): another tool's input may hold anything, a `command`
// that is not a string included, and must not fail the decoding of the whole payload.
type preToolPayload struct {
	ToolName       string          `json:"toolName"`
	ToolNameSnake  string          `json:"tool_name"`
	ToolInput      json.RawMessage `json:"toolInput"`
	ToolInputSnake json.RawMessage `json:"tool_input"`
	ToolUseID      string          `json:"toolUseId"`
	ToolUseIDSnake string          `json:"tool_use_id"`
	// The older Cursor events carried the command and the MCP server name at the top level.
	Command   string `json:"command"`
	MCPServer string `json:"mcp_server_name"`
}

func (p *preToolPayload) tool() string {
	if p.ToolName != "" {
		return p.ToolName
	}
	return p.ToolNameSnake
}

func (p *preToolPayload) command() string {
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
				return s // a string command only; a non-string command reads as no command (fail-closed upstream)
			}
		}
	}
	return p.Command
}

// ToolNameOf reads a PreToolUse payload's tool name ("" when the payload carries none readable).
func ToolNameOf(payload []byte) string {
	var p preToolPayload
	if json.Unmarshal(payload, &p) != nil {
		return ""
	}
	return p.tool()
}

// ParsePermission reads a PreToolUse payload (or an old beforeShellExecution/beforeMCPExecution one) into
// the tool and summary a prompt is made of. A shell prompt's summary is the command itself. An MCP prompt's
// summary is only "<server>/<tool>": the call's arguments could carry file contents or secrets (Claude's
// prompts never send an Edit's or a Write's text either), and the parent can open the agent's terminal to
// see the call in full.
//
// ok is false when the call is not one to relay: tool then names the tool ("" when the payload itself was
// unreadable, the fail-closed case the hook must deny), and the hook reports the call and allows it.
func ParsePermission(event string, payload []byte) (tool, summary string, ok bool) {
	var p preToolPayload
	if json.Unmarshal(payload, &p) != nil {
		return "", "", false
	}
	name := p.tool()
	if event == "beforeMCPExecution" {
		tool = strings.TrimSpace(p.tool())
		server := strings.TrimSpace(p.MCPServer)
		if tool == "" && server == "" {
			return "", "", false // nothing readable to decide on: the caller denies (fail closed)
		}
		if tool == "" {
			tool = "MCP"
		}
		summary = tool
		if server != "" {
			summary = server + "/" + tool
		}
		return tool, summary, true
	}
	if event == "beforeShellExecution" {
		cmd := strings.TrimSpace(p.command())
		if cmd == "" {
			return "", "", false
		}
		return ToolBash, cmd, true
	}
	// PreToolUse.
	if name == "" {
		return "", "", false
	}
	switch {
	case IsShellTool(name):
		cmd := strings.TrimSpace(p.command())
		if cmd == "" {
			// A shell call whose command cannot be read is not an ordinary tool: report nothing readable
			// (tool "") so the hook denies it fail-closed instead of allowing it past the relay.
			return "", "", false
		}
		return ToolBash, cmd, true
	case IsMCPTool(name):
		summary = name
		if server, mcpTool, found := strings.Cut(name, "__"); found && server != "" && mcpTool != "" {
			summary = server + "/" + mcpTool
		}
		return name, summary, true
	default:
		// Any other tool carrying a string command is a shell call whatever grok names it on this route or
		// version (as Claude's shellCommand reads it): relay it as Bash rather than letting a rename slip
		// commands past the relay unexamined.
		if cmd := strings.TrimSpace(p.command()); cmd != "" {
			return ToolBash, cmd, true
		}
		return name, "", false // an ordinary tool: reported, not relayed
	}
}

// IsPermissionPayload reports whether a PreToolUse payload is one the mesh relays or, for a foreign session,
// asks about: a shell or MCP tool, or any tool carrying a string command (see ParsePermission).
func IsPermissionPayload(payload []byte) bool {
	var p preToolPayload
	if json.Unmarshal(payload, &p) != nil {
		return false
	}
	if IsPermissionTool(p.tool()) {
		return true
	}
	return strings.TrimSpace(p.command()) != ""
}

// PermissionJSON is what a grok PreToolUse permission hook prints, in the Claude-shaped form grok reads
// (verified live on 2.0.21): `{"decision":"allow"}`, `{"decision":"deny","reason":…}` (the reason is shown
// to the user and given to the model), `{"decision":"defer"}` (no opinion: the call takes grok's normal
// permission flow exactly as if the hook had not answered — grok's bundled guide, "State no opinion"),
// or an `ask` in `hookSpecificOutput`, which puts the prompt to the person at grok's terminal — the fallback
// for a session that is not the agent's; an agent's own shell/MCP prompts are held by the hook and answered
// allow/deny, because grok refuses to ask in a headless run. An empty message is left out. It returns nil
// only for a permission grok does not know, which the hook must never print.
func PermissionJSON(permission, userMessage, agentMessage string) []byte {
	reason := agentMessage
	if reason == "" {
		reason = userMessage
	}
	var out map[string]any
	switch permission {
	case "allow":
		out = map[string]any{"decision": "allow"}
	case "defer":
		out = map[string]any{"decision": "defer"}
	case "deny":
		out = map[string]any{"decision": "deny"}
		if reason != "" {
			out["reason"] = reason
		}
	case "ask":
		id := map[string]any{}
		if reason != "" {
			id["permissionDecisionReason"] = reason
		}
		id["hookEventName"] = "PreToolUse"
		id["permissionDecision"] = "ask"
		out = map[string]any{"hookSpecificOutput": id}
	default:
		return nil
	}
	b, _ := json.Marshal(out)
	return append(b, '\n')
}
