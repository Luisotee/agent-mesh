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
	"`mesh guidance set --scope all --append --body \"…\"` plainly, keeping their hedges and meaning, one for a single kind of job with `--scope topic:<name>`, a project fact with `--scope repo` or " +
	"`--scope group:<name>`, a server in the knowledge store (`mesh knowledge`), or the setting that holds it. If the " +
	"daemon is down, tell the user instead."

var memoryTypeRe = regexp.MustCompile(`(?m)^\s*type:\s*["']?(user|feedback|project)["']?\s*$`)

// memoryDirs are where Claude keeps its memory notes: the `projects` folder of its config home ($CLAUDE_CONFIG_DIR, else
// ~/.claude), whose notes are in `<project>/memory/`, and the `autoMemoryDirectory` its user settings may name.
func memoryDirs(env Env) (projects, custom string) {
	cfg := env.Getenv("CLAUDE_CONFIG_DIR")
	home := env.Getenv("HOME")
	if cfg == "" && home != "" {
		cfg = filepath.Join(home, ".claude")
	}
	if cfg == "" {
		return "", ""
	}
	if b, err := os.ReadFile(filepath.Join(cfg, "settings.json")); err == nil {
		var doc struct {
			Dir string `json:"autoMemoryDirectory"`
		}
		if json.Unmarshal(b, &doc) == nil && doc.Dir != "" {
			custom = doc.Dir
			if strings.HasPrefix(custom, "~/") && home != "" {
				custom = filepath.Join(home, custom[2:])
			}
		}
	}
	return filepath.Join(cfg, "projects"), custom
}

func under(path, dir string) bool {
	if dir == "" {
		return false
	}
	rel, err := filepath.Rel(filepath.Clean(dir), filepath.Clean(path))
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// memoryNoteWrite reports whether a Claude tool call writes a memory note of type user, feedback or project: a `.md`
// file in Claude's memory folders (not its MEMORY.md index; a repo's own `memory/` folder is not one) whose frontmatter
// says so. A write carries the text; an edit is judged by the note on disk and by the text it puts in, so an edit that
// turns a reference note into a preference is caught too.
func memoryNoteWrite(env Env, tool string, in map[string]any) bool {
	switch tool {
	case "Write", "Edit", "MultiEdit":
	default:
		return false
	}
	path, _ := in["file_path"].(string)
	if !strings.HasSuffix(path, ".md") || filepath.Base(path) == "MEMORY.md" || !filepath.IsAbs(path) {
		return false
	}
	projects, custom := memoryDirs(env)
	if !under(path, custom) && !(under(path, projects) && strings.Contains(filepath.ToSlash(path), "/memory/")) {
		return false
	}
	if tool == "Write" {
		text, _ := in["content"].(string)
		return typedNote(text)
	}
	b, _ := os.ReadFile(path)
	if typedNote(string(b)) {
		return true
	}
	news := []string{}
	if s, ok := in["new_string"].(string); ok {
		news = append(news, s)
	}
	if edits, ok := in["edits"].([]any); ok {
		for _, e := range edits {
			if m, ok := e.(map[string]any); ok {
				if s, ok := m["new_string"].(string); ok {
					news = append(news, s)
				}
			}
		}
	}
	for _, s := range news {
		if memoryTypeRe.MatchString(s) {
			return true
		}
	}
	return false
}

// typedNote reports whether a note's frontmatter says its type is user, feedback or project.
func typedNote(text string) bool {
	text = strings.TrimPrefix(text, "\xef\xbb\xbf")
	if !strings.HasPrefix(strings.TrimSpace(text), "---") {
		return false
	}
	head, _, _ := strings.Cut(text, "\n---\n") // the frontmatter only
	return memoryTypeRe.MatchString(head)
}

// MemoryHook is a Claude PreToolUse hook (`mesh memory-hook claude`): it refuses a write of a preference or a project
// fact to Claude's own memory and says where it goes (agent-mesh's guidance). It always exits 0, and a payload it cannot
// read lets the call through: a hook must never stop a session.
func MemoryHook(env Env, args []string) int {
	// A mesh agent has Claude's memory off, or on by the user's choice (`claude.auto_memory`): either way not ours to refuse.
	if env.Stdin == nil || env.Getenv("AGENT_MESH_AGENT") != "" {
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
	if json.Unmarshal(b, &payload) != nil || !memoryNoteWrite(env, payload.Tool, payload.Input) {
		return ExitOK
	}
	out, _ := json.Marshal(map[string]any{"hookSpecificOutput": map[string]any{
		"hookEventName": "PreToolUse", "permissionDecision": "deny", "permissionDecisionReason": memoryDenyReason}})
	_, _ = env.Stdout.Write(append(out, '\n'))
	return ExitOK
}
