package hook

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/Luisotee/agent-mesh/daemon/internal/adapter"
)

// secretRead says whether a tool call names one of the daemon's secret paths (`adapter.SecretPaths`): a file tool
// reading it, or a shell command or search that spells it. It reads every string of the call, so the rule holds for
// Claude's and agy's tools alike. It fails open (a payload it can't read passes) and guards against a careless read,
// not a determined one: a path built in a variable, a `cd` and a relative name, or a script get past it.
func secretRead(raw []byte, stateDir string) (bool, string) {
	paths := withStateForms(withHomeForms(append(adapter.SecretPathsOf(stateDir), adapter.SecretGlobsOf(stateDir)...)), stateDir)
	if len(paths) == 0 {
		return false, ""
	}
	norm := func(s string) string { return s }
	if windowsPaths {
		norm = windowsSpelling
		for i, p := range paths {
			paths[i] = norm(p)
		}
	}
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return false, ""
	}
	var found string
	var walk func(x any, key string)
	walk = func(x any, key string) {
		if found != "" {
			return
		}
		switch t := x.(type) {
		case string:
			// Not the model's own prose: a prompt and a message are not a tool's argument.
			if key == "prompt" || key == "message" || key == "tool_response" {
				return
			}
			if p := namesPath(norm(t), paths); p != "" {
				found = p
			}
		case []any:
			for _, e := range t {
				walk(e, key)
			}
		case map[string]any:
			for k, e := range t {
				if k == "tool_response" || k == "tool_output" {
					continue
				}
				walk(e, k)
			}
		}
	}
	walk(v, "")
	if found == "" {
		return false, ""
	}
	if strings.Contains(found, "token") || strings.Contains(found, "adopted") {
		return true, found + " holds a token or an identity of the daemon's, which agents never read: an agent acts as " +
			"itself (`mesh whoami`), and an adopted session's root as its own (`mesh brief`; `mesh adopt` makes one)"
	}
	return true, found + " holds the user's secrets, which agents use through `mesh secret run` and `mesh ssh` and never read"
}

// namesPath returns the denied path s spells, with a boundary after it (`<state>/hosts` but not `<state>/hostsfile`).
func namesPath(s string, paths []string) string {
	for _, p := range paths {
		if strings.Contains(p, "*") {
			if namesGlob(s, p) {
				return p
			}
			continue
		}
		for i := 0; ; {
			j := strings.Index(s[i:], p)
			if j < 0 {
				break
			}
			end := i + j + len(p)
			if end == len(s) || !isNameByte(s[end]) {
				return p
			}
			i = end
		}
	}
	return ""
}

// namesGlob is namesPath for a pattern (adapter.SecretGlobs): each `*` is one path element of name bytes (or a
// shell's own pattern: `agents/*/token`).
func namesGlob(s, glob string) bool {
	parts := strings.Split(glob, "*")
	for i := 0; ; {
		j := strings.Index(s[i:], parts[0])
		if j < 0 {
			return false
		}
		end, ok := i+j+len(parts[0]), true
		for _, part := range parts[1:] {
			k := end
			for k < len(s) && (isNameByte(s[k]) || strings.IndexByte("*?[]", s[k]) >= 0) { // a shell's own glob too
				k++
			}
			if k == end || !strings.HasPrefix(s[k:], part) {
				ok = false
				break
			}
			end = k + len(part)
		}
		if ok && (end == len(s) || !isNameByte(s[end])) {
			return true
		}
		i += j + 1
	}
}

func isNameByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '_' || b == '-' || b == '.'
}

// withHomeForms adds, for a path under the user's home, the spellings a shell expands: `~/…`, `$HOME/…`, `${HOME}/…`.
func withHomeForms(paths []string) []string {
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) || home == "/" {
		return paths
	}
	out := slices.Clone(paths)
	for _, p := range paths {
		if rest, ok := strings.CutPrefix(p, home+string(filepath.Separator)); ok {
			rest = filepath.ToSlash(rest)
			out = append(out, "~/"+rest, "$HOME/"+rest, "${HOME}/"+rest)
			if windowsPaths { // windowsSpelling makes $env:USERPROFILE, %USERPROFILE% and ${env:USERPROFILE} this
				out = append(out, "$USERPROFILE/"+rest)
			}
		}
	}
	return out
}

// withStateForms adds `$AGENT_MESH_STATE/<path>` and `${AGENT_MESH_STATE}/<path>` for the paths under the state dir:
// every agent has the variable, so it is how one spells them.
func withStateForms(paths []string, stateDir string) []string {
	real, _ := filepath.EvalSymlinks(stateDir)
	out := slices.Clone(paths)
	for _, p := range paths {
		b, ok := underDir(p, stateDir)
		if !ok && real != "" {
			b, ok = underDir(p, real)
		}
		if ok {
			out = append(out, "$AGENT_MESH_STATE/"+b, "${AGENT_MESH_STATE}/"+b, `$AGENT_MESH_STATE"/`+b, `"$AGENT_MESH_STATE"/`+b,
				`${AGENT_MESH_STATE}"/`+b, `"${AGENT_MESH_STATE}"/`+b)
		}
	}
	return out
}

// underDir is p relative to dir when p is under it.
func underDir(p, dir string) (string, bool) {
	if dir == "" {
		return "", false
	}
	rel, err := filepath.Rel(dir, p)
	rel = filepath.ToSlash(rel)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, "../") {
		return "", false
	}
	return rel, true
}

var (
	psEnvRE  = regexp.MustCompile(`(?i)\$\{env:([A-Za-z_][A-Za-z0-9_]*)\}|\$env:([A-Za-z_][A-Za-z0-9_]*)`)
	cmdEnvRE = regexp.MustCompile(`%([A-Za-z_][A-Za-z0-9_]*)%`)
	driveRE  = regexp.MustCompile(`(?i)(^|[^A-Za-z0-9_])([a-z]):/`)
)

// windowsSpelling is a path or a command line in one spelling of Windows' many: forward slashes, `C:/` as Git Bash's
// `/c/`, PowerShell's `$env:X` and `${env:X}` and cmd's `%X%` as `$X`, and lower case (Windows' paths and variable
// names are case-blind). Both the denied paths and what a tool is given go through it, so `C:\Users\me\…`,
// `c:/users/me/…`, `/c/Users/me/…` and `$env:USERPROFILE\…` all meet.
func windowsSpelling(s string) string {
	s = strings.ReplaceAll(s, `\`, "/")
	s = psEnvRE.ReplaceAllStringFunc(s, func(m string) string {
		g := psEnvRE.FindStringSubmatch(m)
		return "$" + g[1] + g[2]
	})
	s = cmdEnvRE.ReplaceAllString(s, `$$$1`)
	s = driveRE.ReplaceAllString(s, "$1/$2/")
	return strings.ToLower(s)
}
