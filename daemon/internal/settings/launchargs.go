package settings

import (
	"fmt"
	"strings"
)

// Launch arguments (`launch.args.<cli>`, `launch.projects`, `SpawnAgentRequest.launch`): extra command-line arguments
// an agent's CLI starts with, such as `--chrome` (the user's browser on every CLI). The daemon builds every other flag itself (the model, the
// session, the permission mode, the plugins, the MCP servers, the deny list), so an argument that names one of those
// is refused: a user's flag must never undo a fence of the mesh or fight its reopen.

// ownedLaunchFlags are the flags the daemon sets for each CLI (the long form, and each short form the CLI has).
var ownedLaunchFlags = map[string][]string{
	"claude": {"--model", "--effort", "--resume", "-r", "--continue", "-c", "--session-id", "--print", "-p",
		"--permission-mode", "--dangerously-skip-permissions", "--allow-dangerously-skip-permissions", "--plugin-dir",
		"--mcp-config", "--strict-mcp-config", "--settings", "--setting-sources", "--disallowedTools", "--disallowed-tools"},
	"agy":      {"--conversation", "--model", "--settings", "--print", "-p", "--dangerously-skip-permissions"},
	"opencode": {"--agent", "--model", "-m", "--session", "-s", "--continue", "-c", "--auto", "--dangerously-skip-permissions"},
	"copilot": {"--model", "--reasoning-effort", "--auto-tier", "--session-id", "--resume", "--continue", "--deny-tool",
		"--yolo", "--allow-all", "--allow-all-tools", "--allow-all-paths", "--allow-all-urls", "--prompt", "-p"},
	"codex": {"--model", "-m", "-c", "--config", "--sandbox", "-s", "--ask-for-approval", "-a", "--full-auto",
		"--dangerously-bypass-approvals-and-sandbox", "--dangerously-bypass-hook-trust", "--profile", "-p"},
	"cursor": {"--model", "-m", "--effort", "--reasoning-effort", "--resume", "-r", "--continue", "-c",
		"--session-id", "-s", "--permission-mode", "--always-approve", "--yolo", "--allow", "--deny",
		"--allowedTools", "--allowed-tools", "--disallowedTools",
		"--trust", "--no-plan", "--tools", "--disallowed-tools", "--rules", "--system-prompt",
		"--system-prompt-file", "--system-prompt-override", "--cwd", "--worktree", "-w", "--worktree-ref",
		"--agent", "--agents",
		"--print", "-p", "--single", "--output-format", "--fork-session", "--add-dir", "--sandbox"},
}

// Launch argument limits: a list is a few flags, not a script.
const (
	maxLaunchArgs   = 32
	maxLaunchArgLen = 1024
)

// CheckLaunchArgs says why args may not be added to a kind's launch, or nil. An unknown kind has no owned flags to
// check, only the shape.
func CheckLaunchArgs(kind string, args []string) error {
	kind = CanonicalKind(kind)
	if len(args) > maxLaunchArgs {
		return fmt.Errorf("launch arguments: at most %d, got %d", maxLaunchArgs, len(args))
	}
	owned := ownedLaunchFlags[kind]
	for _, a := range args {
		if strings.TrimSpace(a) == "" {
			return fmt.Errorf("launch arguments: an argument is empty")
		}
		if len(a) > maxLaunchArgLen {
			return fmt.Errorf("launch arguments: an argument is longer than %d bytes", maxLaunchArgLen)
		}
		if strings.ContainsAny(a, "\x00\r\n") {
			return fmt.Errorf("launch arguments: an argument holds a control character")
		}
		name := a
		if i := strings.IndexByte(a, '='); i > 0 && strings.HasPrefix(a, "-") {
			name = a[:i]
		}
		for _, o := range owned {
			// A short flag takes its value joined to it (`-mfoo`, as yargs reads it): it names the owned flag too.
			if name == o || (len(o) == 2 && o[0] == '-' && o[1] != '-' && len(name) > 2 && strings.HasPrefix(name, o) && name[1] != '-') {
				return fmt.Errorf("launch arguments: %s is set by the mesh for %s agents, so it can't be added", o, kind)
			}
		}
	}
	return nil
}

// SplitLaunchArgs splits a free-text field of arguments the way a shell would for plain words and quotes
// (`--add-dir "/a b"` is two arguments), without expanding anything.
func SplitLaunchArgs(s string) ([]string, error) {
	var out []string
	var cur strings.Builder
	var quote rune
	started := false
	for _, r := range s {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '"' || r == '\'':
			quote, started = r, true
		case r == ' ' || r == '\t' || r == '\n':
			if started {
				out = append(out, cur.String())
				cur.Reset()
				started = false
			}
		default:
			cur.WriteRune(r)
			started = true
		}
	}
	if quote != 0 {
		return nil, fmt.Errorf("launch arguments: an unclosed %c quote", quote)
	}
	if started {
		out = append(out, cur.String())
	}
	return out, nil
}

// checkLaunchProjects is the `launch.projects` leaf's check: an object from a repo to an object from a CLI to a
// list of arguments, each list passing CheckLaunchArgs.
func checkLaunchProjects(v any) error {
	m, ok := v.(map[string]any)
	if !ok {
		return fmt.Errorf("launch.projects must be a JSON object from a repo to an object from a CLI to its arguments")
	}
	for repo, x := range m {
		if strings.TrimSpace(repo) == "" {
			return fmt.Errorf("launch.projects has an empty repo name")
		}
		byKind, ok := x.(map[string]any)
		if !ok {
			return fmt.Errorf("launch.projects[%q] must be an object from a CLI to a list of arguments", repo)
		}
		for kind, list := range byKind {
			if !knownKind(kind) {
				return fmt.Errorf("launch.projects[%q] names %q: one of %s", repo, kind, strings.Join(AgentKinds, ", "))
			}
			args, err := LaunchArgsOf(list)
			if err != nil {
				return fmt.Errorf("launch.projects[%q][%q]: %w", repo, kind, err)
			}
			if err := CheckLaunchArgs(kind, args); err != nil {
				return fmt.Errorf("launch.projects[%q][%q]: %w", repo, kind, err)
			}
		}
	}
	return nil
}

// LaunchArgsOf reads a JSON list of strings.
func LaunchArgsOf(v any) ([]string, error) {
	switch l := v.(type) {
	case nil:
		return nil, nil
	case []string:
		return l, nil
	case []any:
		out := make([]string, 0, len(l))
		for _, x := range l {
			s, ok := x.(string)
			if !ok {
				return nil, fmt.Errorf("an argument is not a string: %v", x)
			}
			out = append(out, s)
		}
		return out, nil
	}
	return nil, fmt.Errorf("must be a list of strings")
}

func knownKind(k string) bool {
	for _, x := range AgentKinds {
		if x == CanonicalKind(k) {
			return true
		}
	}
	return false
}

// checkProjectGroups is the `projects.groups` leaf's check: an object from a group's name to a list of at least two
// repo paths.
func checkProjectGroups(v any) error {
	m, ok := v.(map[string]any)
	if !ok {
		return fmt.Errorf("projects.groups must be a JSON object from a group's name to its repos")
	}
	for name, x := range m {
		if strings.TrimSpace(name) == "" || strings.ContainsAny(name, "/\\\x00") || name == "." || name == ".." {
			return fmt.Errorf("projects.groups: %q is not a usable group name (no slash)", name)
		}
		repos, err := LaunchArgsOf(x)
		if err != nil {
			return fmt.Errorf("projects.groups[%q]: %w", name, err)
		}
		if len(repos) < 2 {
			return fmt.Errorf("projects.groups[%q]: a super project holds at least two repos", name)
		}
		for _, r := range repos {
			if strings.TrimSpace(r) == "" {
				return fmt.Errorf("projects.groups[%q] has an empty repo", name)
			}
		}
	}
	return nil
}
