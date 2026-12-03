package cli

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// memoryDenyReason is what a Claude agent is told when it tries to save a preference or a project fact to Claude's own
// memory.
const memoryDenyReason = "agent-mesh: not saved. A preference of the user's, or a fact about a project, does not go in Claude's own memory: " +
	"only Claude reads it, so every other agent (free models included) never sees it. Record how the user works with " +
	"`mesh guidance set --scope all --append --body \"…\"` in their words, a project fact with `--scope repo` or " +
	"`--scope group:<name>`, a server in the knowledge store (`mesh knowledge`), or the setting that holds it. If the " +
	"daemon is down, tell the user instead."

var memoryTypeRe = regexp.MustCompile(`(?m)^\s*type:\s*["']?(user|feedback|project)["']?\s*$`)

// memoryNoteWrite reports whether a Claude tool call writes a memory note of type user, feedback or project: a file
// under `<claude config>/projects/<project>/memory/` (not its MEMORY.md index) whose frontmatter says so. A write
// carries the text; an edit is judged by the note already on disk.
func memoryNoteWrite(tool string, in map[string]any) bool {
	switch tool {
	case "Write", "Edit", "MultiEdit":
	default:
		return false
	}
	path, _ := in["file_path"].(string)
	slash := filepath.ToSlash(path)
	if !strings.HasSuffix(slash, ".md") || filepath.Base(slash) == "MEMORY.md" ||
		!strings.Contains(slash, "/projects/") || !strings.Contains(slash, "/memory/") {
		return false
	}
	text, _ := in["content"].(string)
	if tool != "Write" {
		b, _ := os.ReadFile(path)
		text = string(b)
	}
	head, _, _ := strings.Cut(strings.TrimPrefix(text, "\xef\xbb\xbf"), "\n---\n") // the frontmatter only
	return strings.HasPrefix(strings.TrimSpace(text), "---") && memoryTypeRe.MatchString(head)
}

// MemoryHook is a Claude PreToolUse hook (`mesh memory-hook claude`): it refuses a write of a preference or a project
// fact to Claude's own memory and says where it goes (agent-mesh's guidance). It always exits 0, and a payload it cannot
// read lets the call through: a hook must never stop a session.
func MemoryHook(env Env, args []string) int {
	if env.Stdin == nil {
		return ExitOK
	}
	if f, ok := env.Stdin.(*os.File); ok && isTerminal(f) {
		return ExitOK
	}
	b, _ := io.ReadAll(io.LimitReader(env.Stdin, 4<<20))
	var payload struct {
		Tool  string         `json:"tool_name"`
		Input map[string]any `json:"tool_input"`
	}
	if json.Unmarshal(b, &payload) != nil || !memoryNoteWrite(payload.Tool, payload.Input) {
		return ExitOK
	}
	out, _ := json.Marshal(map[string]any{"hookSpecificOutput": map[string]any{
		"hookEventName": "PreToolUse", "permissionDecision": "deny", "permissionDecisionReason": memoryDenyReason}})
	_, _ = env.Stdout.Write(append(out, '\n'))
	return ExitOK
}
