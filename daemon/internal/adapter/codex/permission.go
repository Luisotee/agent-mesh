package codex

import (
	"encoding/json"
	"strings"
)

// PermissionTimeout is the seconds a Codex PermissionRequest hook may run: it is held while the agent's parent or
// the user decides (`permission.wait`, `permission.user_wait`, at most 3600), as Claude's PermissionRequest hook is.
const PermissionTimeout = 3700

// ToolApplyPatch is the tool name Codex reports a patch edit under; its prompt is judged as a file write.
const ToolApplyPatch = "apply_patch"

// PermissionTool is the tool name a prompt is sent to the daemon under: a shell prompt always as `Bash`, so the
// daemon's publish and deploy checks read it as they read a Claude `Bash` prompt's, whatever name a Codex version
// gives the shell tool (`exec_command` in some). Any other name is its own.
func PermissionTool(tool string) string {
	switch tool {
	case "exec_command", "shell", "shell_command", "local_shell":
		return "Bash"
	}
	return tool
}

// PermissionSummary is what a parent is told of a PermissionRequest: the tool's command or path, never a patch body
// (an apply_patch prompt's summary is only the paths its patch headers name) and never an MCP call's arguments (an
// `mcp__…` tool's summary is its name alone; an argument could carry file contents or secrets). The input's own
// `command`/`cmd` (a string, or a string array as some versions send) or path is the summary: never Codex's
// human-readable `description`, which could name a harmless-looking action while the command does another.
// Anything else gives an empty summary, and the hook then does not forward the prompt at all:
// Codex prints nothing and its own prompt follows, so nobody is asked to decide blind.
func PermissionSummary(tool string, input json.RawMessage) string {
	if strings.HasPrefix(tool, "mcp__") {
		return tool
	}
	var in map[string]json.RawMessage
	if json.Unmarshal(input, &in) != nil {
		return ""
	}
	field := func(k string) string {
		var s string
		if raw, ok := in[k]; ok && json.Unmarshal(raw, &s) == nil {
			return s
		}
		return ""
	}
	command := func() string {
		for _, k := range []string{"command", "cmd"} {
			raw, ok := in[k]
			if !ok {
				continue
			}
			var s string
			if json.Unmarshal(raw, &s) == nil && s != "" {
				return s
			}
			var parts []string
			if json.Unmarshal(raw, &parts) == nil && len(parts) > 0 {
				return strings.Join(parts, " ")
			}
		}
		return ""
	}
	if tool == ToolApplyPatch {
		return patchPaths(command())
	}
	if s := command(); s != "" {
		return s
	}
	for _, k := range []string{"file_path", "notebook_path", "path", "url", "pattern", "query"} {
		if s := field(k); s != "" {
			return s
		}
	}
	return ""
}

// patchPaths is the target paths a patch names, one to a line (the file-write prompt shape the daemon judges):
// its `*** Add File:`, `*** Update File:`, `*** Delete File:` and `*** Move to:` headers. The patch body is not
// read beyond those lines. Empty when the patch names no path the headers can be read from.
func patchPaths(patch string) string {
	var paths []string
	for _, line := range strings.Split(patch, "\n") {
		line = strings.TrimSpace(line) // a header indented or padded must not hide its target path
		for _, prefix := range []string{"*** Add File:", "*** Update File:", "*** Delete File:", "*** Move to:"} {
			if rest, ok := strings.CutPrefix(line, prefix); ok {
				if p := strings.TrimSpace(rest); p != "" {
					paths = append(paths, p)
				}
				break
			}
		}
	}
	return strings.Join(paths, "\n")
}

// PermissionJSON is what a Codex PermissionRequest hook prints to answer a prompt: `allow`, or `deny` with the
// message Codex shows. Any other decision prints nothing, and Codex then falls through to its normal approval
// prompt: a dead or unanswered daemon never silently allows (Codex hooks docs, "PermissionRequest").
func PermissionJSON(decision, reason string) []byte {
	var d map[string]any
	switch decision {
	case "allow":
		d = map[string]any{"behavior": "allow"}
	case "deny":
		d = map[string]any{"behavior": "deny", "message": reason}
	default:
		return nil
	}
	b, _ := json.Marshal(map[string]any{"hookSpecificOutput": map[string]any{"hookEventName": "PermissionRequest", "decision": d}})
	return append(b, '\n')
}
