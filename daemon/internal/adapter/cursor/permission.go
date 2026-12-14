package cursor

import (
	"encoding/json"
	"strings"
)

// PermissionTimeout is the seconds a Cursor permission hook may run: it is held while the agent's parent or the
// user decides (`permission.wait`, `permission.user_wait`, at most 3600), as Claude's PermissionRequest hook is.
const PermissionTimeout = 3700

// EnvSkipPermissions marks a launch that already bypasses approvals (`-f`, `--approve-mcps`): its permission hooks
// answer `allow` at once instead of putting every shell command and MCP call to the parent again. PlanLaunch sets
// it in the agent's environment (which its hooks inherit) only in that case; the agent's own shell commands run in
// children of the CLI process and cannot change the environment the CLI passes to its hooks.
const EnvSkipPermissions = "AGENT_MESH_CURSOR_SKIP_PERMISSIONS"

// ToolBash is the tool name a shell prompt is sent to the daemon under: the daemon's publish and deploy checks and
// its prompts read a shell command the same way a Claude `Bash` prompt's.
const ToolBash = "Bash"

// ParsePermission reads a beforeShellExecution or beforeMCPExecution payload into the tool and summary a prompt is
// made of. A shell prompt's summary is the command itself. An MCP prompt's summary is only "<server>/<tool>": the
// call's arguments could carry file contents or secrets (Claude's prompts never send an Edit's or a Write's text
// either), and the parent can open the agent's terminal to see the call in full. ok is false for a payload with
// nothing readable in it; the hook then answers `ask`, so Cursor prompts the person at its terminal.
func ParsePermission(event string, payload []byte) (tool, summary string, ok bool) {
	if event == "beforeMCPExecution" {
		var in struct {
			ToolName string `json:"tool_name"`
			Server   string `json:"mcp_server_name"`
		}
		if json.Unmarshal(payload, &in) != nil {
			return "", "", false
		}
		tool = strings.TrimSpace(in.ToolName)
		server := strings.TrimSpace(in.Server)
		if tool == "" && server == "" {
			return "", "", false // nothing readable to decide on: the caller answers `ask`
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
	var in struct {
		Command string `json:"command"`
	}
	if json.Unmarshal(payload, &in) != nil || strings.TrimSpace(in.Command) == "" {
		return "", "", false
	}
	return ToolBash, in.Command, true
}

// PermissionJSON is what a Cursor permission hook prints: `allow`, `deny` with the messages Cursor shows the user
// and the agent, or `ask`, which puts the prompt to the person at Cursor's terminal. An empty message is left out.
// It returns nil only for a permission Cursor does not know, which the hook must never print: an invalid response
// blocks the action, so every path in the hook prints one of the three.
func PermissionJSON(permission, userMessage, agentMessage string) []byte {
	out := map[string]any{"continue": true}
	switch permission {
	case "allow":
		out["permission"] = "allow"
	case "deny":
		out["permission"] = "deny"
		if userMessage != "" {
			out["user_message"] = userMessage
		}
		if agentMessage != "" {
			out["agent_message"] = agentMessage
		}
	case "ask":
		out["permission"] = "ask"
		if userMessage != "" {
			out["user_message"] = userMessage
		}
		if agentMessage != "" {
			out["agent_message"] = agentMessage
		}
	default:
		return nil
	}
	b, _ := json.Marshal(out)
	return append(b, '\n')
}
