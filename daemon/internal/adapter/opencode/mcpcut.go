package opencode

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// OpenCode merges its config layers per MCP server name, so the mesh's own `mcp` map can add a server but not drop one
// the user's config names: a launch whose MCP policy chose the servers (`claude.mcp` `none` or `repo`, a file) and
// that still loads the user's own config (`opencode.lean` off) gets `{"enabled": false}` for each of their servers
// the file did not choose, which the merge turns into a disabled one (checked with
// `opencode debug config` on 1.19.6: the entry keeps its type and url and loads nothing).

// userMCPFiles are the user's own OpenCode config files (`~/.config/opencode` and OPENCODE_CONFIG).
func (a *Adapter) userMCPFiles(env map[string]string) []string {
	var files []string
	cfgHome := env["XDG_CONFIG_HOME"]
	if cfgHome == "" {
		if home := env["HOME"]; home != "" {
			cfgHome = filepath.Join(home, ".config")
		} else if home := a.userHome(); home != "" {
			cfgHome = filepath.Join(home, ".config")
		}
	}
	if cfgHome != "" {
		dir := filepath.Join(cfgHome, "opencode")
		files = append(files, filepath.Join(dir, "opencode.jsonc"), filepath.Join(dir, "opencode.json"), filepath.Join(dir, "config.json"))
	}
	if p := env["OPENCODE_CONFIG"]; p != "" {
		files = append(files, p)
	}
	return files
}

// repoMCPFiles are a repo's own OpenCode config files, which load in every launch mode.
func repoMCPFiles(dir string) []string {
	if dir == "" {
		return nil
	}
	return []string{filepath.Join(dir, "opencode.jsonc"), filepath.Join(dir, "opencode.json")}
}

// mcpEntriesInFiles reads the `mcp` map of each file that parses: name to its remote url ("" for a local server).
// The first file naming a server wins, switched off (`"enabled": false`) included: a name whose winning entry is
// off loads nothing and blocks a later file's entry. An unreadable file is skipped: it is the user's, OpenCode
// reports it, and the servers it names are left alone.
func mcpEntriesInFiles(files []string) map[string]string {
	entries := map[string]string{}
	seen := map[string]bool{}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		var doc struct {
			MCP map[string]struct {
				URL     string `json:"url"`
				Enabled *bool  `json:"enabled"`
			} `json:"mcp"`
		}
		if json.Unmarshal(stripJSONC(b), &doc) != nil {
			continue
		}
		for name, e := range doc.MCP {
			if seen[name] {
				continue
			}
			seen[name] = true
			if e.Enabled != nil && !*e.Enabled {
				continue
			}
			entries[name] = e.URL
		}
	}
	return entries
}

// UserMCPServers are the enabled MCP servers the user's own OpenCode config declares, name to remote url.
func UserMCPServers(env map[string]string) map[string]string {
	return (&Adapter{}).userMCPServers(env)
}

func (a *Adapter) userMCPServers(env map[string]string) map[string]string {
	return mcpEntriesInFiles(a.userMCPFiles(env))
}

// RepoMCPServers are the enabled MCP servers a repo's own `opencode.json(c)` declares, name to remote url.
func RepoMCPServers(dir string) map[string]string {
	return mcpEntriesInFiles(repoMCPFiles(dir))
}

// RepoDisabledMCPServers are the MCP server names a repo's own `opencode.json(c)` switches off
// (`"enabled": false` in the first file naming the name). OpenCode merges config layers per name with the
// repo's over the user's, so a repo-disabled name loads nothing whatever the user's config enables.
func RepoDisabledMCPServers(dir string) map[string]bool {
	return mcpDisabledInFiles(repoMCPFiles(dir))
}

// mcpDisabledInFiles is mcpEntriesInFiles' switched-off names: the first file naming a name wins.
func mcpDisabledInFiles(files []string) map[string]bool {
	off := map[string]bool{}
	seen := map[string]bool{}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		var doc struct {
			MCP map[string]struct {
				Enabled *bool `json:"enabled"`
			} `json:"mcp"`
		}
		if json.Unmarshal(stripJSONC(b), &doc) != nil {
			continue
		}
		for name, e := range doc.MCP {
			if seen[name] {
				continue
			}
			seen[name] = true
			if e.Enabled != nil && !*e.Enabled {
				off[name] = true
			}
		}
	}
	return off
}

// userMCPNames are the MCP server names the user's own OpenCode config declares (`~/.config/opencode` and
// OPENCODE_CONFIG), which load unless the launch has an isolated XDG_CONFIG_HOME (`opencode.lean`). A project's own
// `opencode.json` is the repo's servers: the policy's `repo` choice keeps them, so they are left alone.
func (a *Adapter) userMCPNames(env map[string]string) []string {
	seen := map[string]bool{}
	var names []string
	for _, f := range a.userMCPFiles(env) {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		var doc struct {
			MCP map[string]json.RawMessage `json:"mcp"`
		}
		if json.Unmarshal(stripJSONC(b), &doc) != nil {
			continue // an unreadable file is the user's: OpenCode reports it, and the servers it names are left alone
		}
		for name := range doc.MCP {
			if !seen[name] {
				seen[name] = true
				names = append(names, name)
			}
		}
	}
	return names
}

// jsonSet is whether a raw JSON value names a setting: an absent key, `null` and an empty object do not (`websearch:
// null`, `websearch: {}` and `permission.websearch: {}` name no provider and no rule, so the form still appears).
func jsonSet(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	return s != "" && s != "null" && s != "{}" && s != "[]"
}

// websearchConfigured is whether any of these config files sets OpenCode 2's top-level `websearch` (false, or a
// provider): the launch writes its own value through OPENCODE_CONFIG_CONTENT, which is above the user's layers, so a
// value there would silently overrule the user's choice. An unreadable file is skipped, as for mcpEntriesInFiles.
func websearchConfigured(files []string) bool {
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		var doc struct {
			WebSearch json.RawMessage `json:"websearch"`
		}
		if json.Unmarshal(stripJSONC(b), &doc) != nil {
			continue
		}
		if strings.TrimSpace(string(doc.WebSearch)) == "false" {
			return true // the tool itself is off: no first search, no form
		}
		var ws struct {
			Provider json.RawMessage `json:"provider"`
		}
		if json.Unmarshal(doc.WebSearch, &ws) == nil && jsonSet(ws.Provider) {
			return true
		}
	}
	return false
}

// permissionWebsearchConfigured is whether any of these config files sets OpenCode 1's `permission.websearch`, which
// the launch's own `permission` map would overrule (it comes in above the user's layers).
func permissionWebsearchConfigured(files []string) bool {
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		var doc struct {
			Permission struct {
				WebSearch json.RawMessage `json:"websearch"`
			} `json:"permission"`
		}
		if json.Unmarshal(stripJSONC(b), &doc) != nil {
			continue
		}
		if jsonSet(doc.Permission.WebSearch) {
			return true
		}
	}
	return false
}

// stripJSONC turns JSON with comments and trailing commas (OpenCode's `.jsonc`) into plain JSON: `//` and `/* */`
// comments are dropped and a comma before `}` or `]` is removed, outside strings.
func stripJSONC(in []byte) []byte {
	out := make([]byte, 0, len(in))
	for i := 0; i < len(in); i++ {
		c := in[i]
		switch {
		case c == '"':
			out = append(out, c)
			for i++; i < len(in); i++ {
				out = append(out, in[i])
				if in[i] == '\\' && i+1 < len(in) {
					i++
					out = append(out, in[i])
				} else if in[i] == '"' {
					break
				}
			}
		case c == '/' && i+1 < len(in) && in[i+1] == '/':
			for i < len(in) && in[i] != '\n' {
				i++
			}
			out = append(out, '\n')
		case c == '/' && i+1 < len(in) && in[i+1] == '*':
			i += 2
			for i+1 < len(in) && !(in[i] == '*' && in[i+1] == '/') {
				i++
			}
			i++
		case c == '}' || c == ']':
			j := len(out) - 1
			for j >= 0 && (out[j] == ' ' || out[j] == '\t' || out[j] == '\n' || out[j] == '\r') {
				j--
			}
			if j >= 0 && out[j] == ',' {
				out = append(out[:j], out[j+1:]...)
			}
			out = append(out, c)
		default:
			out = append(out, c)
		}
	}
	return out
}
