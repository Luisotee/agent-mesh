package codex

import "encoding/json"

// PermissionTimeout is the seconds a Codex PermissionRequest hook may run: it is held while the agent's parent or
// the user decides (`permission.wait`, `permission.user_wait`, at most 3600), as Claude's PermissionRequest hook is.
const PermissionTimeout = 3700

// PermissionSummary is what a parent is told of a PermissionRequest: the tool's command or path, never a patch body or
// an MCP argument blob. Codex's human-readable approval reason (`description`) is the fallback when the input has no
// command or path of its own. Anything else gives an empty summary; the parent still sees the tool name.
func PermissionSummary(input json.RawMessage) string {
	var in map[string]json.RawMessage
	if json.Unmarshal(input, &in) != nil {
		return ""
	}
	for _, k := range []string{"command", "file_path", "notebook_path", "path", "url", "pattern", "query", "description"} {
		var s string
		if raw, ok := in[k]; ok && json.Unmarshal(raw, &s) == nil && s != "" {
			return s
		}
	}
	return ""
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
