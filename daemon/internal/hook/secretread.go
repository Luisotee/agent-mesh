package hook

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Luisotee/agent-mesh/daemon/internal/adapter"
)

// secretRead says whether a tool call names one of the daemon's secret paths (`adapter.SecretPaths`): a file tool
// reading it, or a shell command or search that spells it. It reads every string of the call, so the rule holds for
// Claude's and agy's tools alike. It fails open (a payload it can't read passes) and guards against a careless read,
// not a determined one: a path built in a variable, a `cd` and a relative name, or a script get past it.
func secretRead(raw []byte, stateDir string) (bool, string) {
	paths := withStateForms(withHomeForms(adapter.SecretPathsOf(stateDir)), stateDir)
	if len(paths) == 0 {
		return false, ""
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
			if p := namesPath(t, paths); p != "" {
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
	return true, found + " holds the user's secrets, which agents use through `mesh secret run` and `mesh ssh` and never read"
}

// namesPath returns the denied path s spells, with a boundary after it (`<state>/hosts` but not `<state>/hostsfile`).
func namesPath(s string, paths []string) string {
	for _, p := range paths {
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
		if rest, ok := strings.CutPrefix(p, home+"/"); ok {
			out = append(out, "~/"+rest, "$HOME/"+rest, "${HOME}/"+rest)
		}
	}
	return out
}

// withStateForms adds `$AGENT_MESH_STATE/<name>` and `${AGENT_MESH_STATE}/<name>` for the paths directly in the state
// dir: every agent has the variable, so it is how one spells them.
func withStateForms(paths []string, stateDir string) []string {
	real, _ := filepath.EvalSymlinks(stateDir)
	out := slices.Clone(paths)
	for _, p := range paths {
		if d := filepath.Dir(p); d == stateDir || d == real {
			b := filepath.Base(p)
			out = append(out, "$AGENT_MESH_STATE/"+b, "${AGENT_MESH_STATE}/"+b, `$AGENT_MESH_STATE"/`+b, `"$AGENT_MESH_STATE"/`+b,
				`${AGENT_MESH_STATE}"/`+b, `"${AGENT_MESH_STATE}"/`+b)
		}
	}
	return out
}
