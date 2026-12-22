// The files `mesh service install` writes for the CLIs (Windows only: install.sh does this on Linux and macOS).

package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// `mesh service install|uninstall|start|stop|status` is the Windows install (service_windows.go): what install.sh
// does on Linux, in Go, so the desktop's NSIS installer can run it with no shell. The pieces that are plain file work
// are here, in step with install.sh: its markers, its skills and which plugin carries each, its hook commands.

const (
	rulesBegin = "<!-- agent-mesh:begin (managed by agent-mesh/install.sh) -->"
	rulesEnd   = "<!-- agent-mesh:end -->"
)

// serviceSkills is install.sh's SKILLS, and openCodeCommands its OPENCODE_COMMAND_NAMES.
var serviceSkills = []string{"delegate", "delegate-review", "check-plan", "self-review", "find-peers", "harvest-peers",
	"server-audit", "make-concise", "interpret-recording", "code-simplification", "code-review-and-quality", "diagnosing-bugs",
	"verification-before-completion", "codebase-design", "frontend-ui-engineering", "frontend-design", "animate", "source-driven-development"}
var openCodeCommands = []string{"delegate", "delegate-review", "check-plan", "self-review", "find-peers", "harvest-peers",
	"server-audit", "make-concise", "code-simplification", "code-review-and-quality", "diagnosing-bugs",
	"verification-before-completion", "codebase-design", "frontend-ui-engineering", "frontend-design", "animate", "source-driven-development"}

// skillPlugin is the Claude Code plugin that ships a skill (install.sh's skill_plugin).
func skillPlugin(skill string) string {
	switch skill {
	case "make-concise":
		return "make-concise"
	case "delegate", "delegate-review", "find-peers", "harvest-peers":
		return "agent-mesh-root"
	}
	return "agent-mesh"
}

// skillSource is a skill's folder in an installed share (install.sh's skill_source).
func skillSource(share, skill string) string {
	if p := skillPlugin(skill); p != "agent-mesh" {
		return filepath.Join(share, "plugins", p, "skills", skill)
	}
	return filepath.Join(share, "skills", skill)
}

// setRulesBlock rewrites a rules file without install.sh's marked block and, with add, appends a fresh one holding
// snippet. A file with no block is left alone when nothing is added; the old text is kept as <file>.bak-agent-mesh.
func setRulesBlock(file, snippet string, add bool) error {
	raw, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		if !add {
			return nil
		}
		raw = nil
	} else if err != nil {
		return err
	}
	text := string(raw)
	has := strings.Contains(text, rulesBegin) && strings.Contains(text, rulesEnd)
	if !has && !add {
		return nil
	}
	if len(raw) > 0 {
		if err := os.WriteFile(file+".bak-agent-mesh", raw, 0o644); err != nil {
			return err
		}
	}
	if has {
		head, rest, _ := strings.Cut(text, rulesBegin)
		_, tail, _ := strings.Cut(rest, rulesEnd)
		text = strings.TrimRight(head, "\n") + "\n"
		if strings.TrimSpace(tail) != "" {
			text += strings.TrimLeft(tail, "\n")
		}
	}
	if add {
		text = strings.TrimRight(text, "\n")
		if text != "" {
			text += "\n\n"
		}
		text += rulesBegin + "\n" + strings.TrimSpace(snippet) + "\n" + rulesEnd + "\n"
	}
	if !add && strings.TrimSpace(text) == "" {
		return os.Remove(file) // the block was all it held: install made it
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return err
	}
	return os.WriteFile(file, []byte(text), 0o644)
}

// claudeUserHooks puts the guidance and memory hooks of the user's own Claude sessions into settings.json (add), or
// takes them out, as install.sh's claude_guidance_hook does; every other hook and key stays. mesh is the command.
func claudeUserHooks(path, mesh string, add bool) error {
	doc := map[string]any{}
	raw, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if !add {
			return nil
		}
	case err != nil:
		return err
	default:
		if json.Unmarshal(raw, &doc) != nil {
			return fmt.Errorf("%s is not valid JSON, so the guidance hook is not changed there", path)
		}
	}
	hooks, _ := doc["hooks"].(map[string]any)
	if hooks == nil {
		hooks = map[string]any{}
	}
	marks := map[string]string{"SessionStart": "guidance-hook claude --user", "PreToolUse": "memory-hook claude"}
	for _, event := range []string{"SessionStart", "PreToolUse"} {
		mark := marks[event]
		groups, _ := hooks[event].([]any)
		var kept []any
		for _, g := range groups {
			if gm, ok := g.(map[string]any); ok {
				if hs, ok := gm["hooks"].([]any); ok {
					var left []any
					for _, h := range hs {
						if hm, ok := h.(map[string]any); ok && strings.Contains(fmt.Sprint(hm["command"]), mark) {
							continue
						}
						left = append(left, h)
					}
					if len(left) == 0 {
						continue
					}
					c := map[string]any{}
					for k, v := range gm {
						c[k] = v
					}
					c["hooks"] = left
					g = c
				}
			}
			kept = append(kept, g)
		}
		if add {
			if event == "SessionStart" {
				kept = append(kept, map[string]any{"hooks": []any{
					map[string]any{"type": "command", "command": mesh + " guidance-hook claude --user --part all", "timeout": 15},
					map[string]any{"type": "command", "command": mesh + " guidance-hook claude --user --part project", "timeout": 15},
				}})
			} else {
				kept = append(kept, map[string]any{"matcher": "Write|Edit|MultiEdit", "hooks": []any{
					map[string]any{"type": "command", "command": mesh + " memory-hook claude", "timeout": 10},
				}})
			}
		}
		if len(kept) > 0 {
			hooks[event] = kept
		} else {
			delete(hooks, event)
		}
	}
	if len(hooks) > 0 {
		doc["hooks"] = hooks
	} else {
		delete(doc, "hooks")
	}
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, append(out, '\n'), 0o644)
}

// claudePluginAtUserScope says whether Claude Code has the named plugin installed at user scope (install.sh's
// claude_plugin_user_scope): then its skills and hooks come from the plugin.
func claudePluginAtUserScope(claudeDir, name string) bool {
	raw, err := os.ReadFile(filepath.Join(claudeDir, "plugins", "installed_plugins.json"))
	if err != nil {
		return false
	}
	var doc struct {
		Plugins map[string][]map[string]any `json:"plugins"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return false
	}
	for key, entries := range doc.Plugins {
		if n, _, _ := strings.Cut(key, "@"); n != name {
			continue
		}
		for _, e := range entries {
			if e["scope"] == "user" {
				return true
			}
		}
	}
	return false
}

// copyTree copies the regular files under src into dst (made as needed), overwriting, and returns their paths
// relative to src with forward slashes. A link is not followed.
func copyTree(src, dst string) ([]string, error) {
	var files []string
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		if err := copyFile(p, filepath.Join(dst, rel)); err != nil {
			return err
		}
		files = append(files, filepath.ToSlash(rel))
		return nil
	})
	slices.Sort(files)
	return files, err
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".new-agent-mesh"
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dst)
}

// installManifest is what `mesh service install` put outside its own folder, which uninstall takes out again:
// each copied skill folder, command file and plugin, and the rules files and settings it wrote a block or hook into.
type installManifest struct {
	Dirs     []string `json:"dirs,omitempty"`
	Files    []string `json:"files,omitempty"`
	Rules    []string `json:"rules,omitempty"`
	Settings []string `json:"settings,omitempty"`
}

func readManifest(path string) installManifest {
	var m installManifest
	if raw, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(raw, &m)
	}
	return m
}

func (m installManifest) write(path string) error {
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(raw, '\n'), 0o644)
}

// add records p once.
func addOnce(list []string, p string) []string {
	if slices.Contains(list, p) {
		return list
	}
	return append(list, p)
}
