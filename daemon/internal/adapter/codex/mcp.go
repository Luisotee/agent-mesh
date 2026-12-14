package codex

import (
	"encoding/json"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// mcpServer is one Claude-shape MCP server entry (`command`/`args`/`env` or `url`/`headers`), the shape
// the daemon's MCP file and `added_mcp_servers` carry.
type mcpServer struct {
	Command string            `json:"command"`
	Args    []string          `json:"args"`
	Env     map[string]string `json:"env"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
}

var bareKey = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// tomlKey is a TOML key, quoted when it is not bare.
func tomlKey(s string) string {
	if bareKey.MatchString(s) {
		return s
	}
	return tomlString(s)
}

// tomlString is a TOML basic string.
func tomlString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"', '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case '\n':
			b.WriteString(`\n`)
		case '\t':
			b.WriteString(`\t`)
		case '\r':
			b.WriteString(`\r`)
		default:
			if r < 0x20 || r == 0x7f {
				hex := strconv.FormatInt(int64(r), 16)
				b.WriteString(`\u` + strings.Repeat("0", 4-len(hex)) + hex)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

func tomlStringMap(m map[string]string, env map[string]string) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, tomlKey(k)+" = "+tomlString(expandEnv(m[k], env)))
	}
	return "{ " + strings.Join(parts, ", ") + " }"
}

// mcpConfigTOML renders Claude-shape MCP entries as Codex `[mcp_servers.<name>]` tables (from docs,
// unverified live), expanding `${VAR}`/`${VAR:-default}` against env as the agy adapter does. It
// returns "" when no entry is usable.
func mcpConfigTOML(entries map[string]mcpServer, env map[string]string) string {
	names := make([]string, 0, len(entries))
	for n, s := range entries {
		if s.Command != "" || s.URL != "" {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	var b strings.Builder
	for _, n := range names {
		s := entries[n]
		b.WriteString("[mcp_servers." + tomlKey(n) + "]\n")
		if s.URL != "" {
			b.WriteString("url = " + tomlString(expandEnv(s.URL, env)) + "\n")
			if len(s.Headers) > 0 {
				b.WriteString("http_headers = " + tomlStringMap(s.Headers, env) + "\n")
			}
		} else {
			b.WriteString("command = " + tomlString(expandEnv(s.Command, env)) + "\n")
			if len(s.Args) > 0 {
				args := make([]string, len(s.Args))
				for i, a := range s.Args {
					args[i] = tomlString(expandEnv(a, env))
				}
				b.WriteString("args = [" + strings.Join(args, ", ") + "]\n")
			}
			if len(s.Env) > 0 {
				b.WriteString("env = " + tomlStringMap(s.Env, env) + "\n")
			}
		}
	}
	return b.String()
}

// readMCPEntries reads the daemon's Claude-shape MCP file at path.
func readMCPEntries(path string) (map[string]mcpServer, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var doc struct {
		McpServers map[string]mcpServer `json:"mcpServers"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		return nil, err
	}
	return doc.McpServers, nil
}

// parseAddedMCP parses the daemon's `added_mcp_servers` (Claude-shape entries, such as the `browser`
// server for `--chrome`).
func parseAddedMCP(added []byte) (map[string]mcpServer, error) {
	if len(added) == 0 {
		return nil, nil
	}
	var entries map[string]mcpServer
	if err := json.Unmarshal(added, &entries); err != nil {
		return nil, err
	}
	return entries, nil
}

// mcpBlockMarkers fence the mesh's MCP tables inside `.codex/config.toml`, so a relaunch replaces them
// instead of appending duplicates beside a repo's own config.
const (
	mcpBlockBegin = "# agent-mesh MCP servers (written at launch; changed with --mcp or `mesh tools add`)"
	mcpBlockEnd   = "# end agent-mesh MCP servers"
)

// configWithMCP is base (a repo's own `.codex/config.toml` content, or "") with the mesh's MCP block for
// entries appended: a block from an earlier launch is stripped first.
func configWithMCP(base string, entries map[string]mcpServer, env map[string]string) string {
	base = stripMCPBlock(base)
	// A server the repo's own config already defines keeps that definition: appending a second
	// `[mcp_servers.<name>]` table for it would be a duplicate table Codex should reject.
	if own := ownMCPNames(base); len(own) > 0 {
		filtered := make(map[string]mcpServer, len(entries))
		for n, e := range entries {
			if !own[n] {
				filtered[n] = e
			}
		}
		entries = filtered
	}
	body := mcpConfigTOML(entries, env)
	if body == "" {
		return base
	}
	var b strings.Builder
	if strings.TrimSpace(base) != "" {
		b.WriteString(strings.TrimRight(base, "\n"))
		b.WriteString("\n\n")
	}
	b.WriteString(mcpBlockBegin + "\n")
	b.WriteString(body)
	b.WriteString(mcpBlockEnd + "\n")
	return b.String()
}

// StripMCPBlock removes the mesh's MCP block from a `.codex/config.toml` content, leaving a repo's own
// config as it stands without it (the daemon's stale-file cleanup on a relaunch that loads no servers).
func StripMCPBlock(s string) string { return stripMCPBlock(s) }

func stripMCPBlock(s string) string {
	// Match markers on whole lines: a begin marker with no end (an agent edit, a partial write) must not
	// truncate the repo settings that follow it, so the input is then left unchanged.
	lines := strings.SplitAfter(s, "\n")
	begin, end := -1, -1
	for i, l := range lines {
		trimmed := strings.TrimRight(l, "\r\n")
		switch {
		case begin < 0 && trimmed == mcpBlockBegin:
			begin = i
		case begin >= 0 && end < 0 && trimmed == mcpBlockEnd:
			end = i
		}
	}
	if begin < 0 || end < 0 {
		return s
	}
	return strings.Join(lines[:begin], "") + strings.Join(lines[end+1:], "")
}

// ownMCPNames are the MCP server names a `.codex/config.toml` content already defines as
// `[mcp_servers.<name>]` tables (bare or quoted TOML keys).
func ownMCPNames(content string) map[string]bool {
	out := map[string]bool{}
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "[mcp_servers.") || !strings.HasSuffix(line, "]") {
			continue
		}
		name := strings.TrimSpace(line[len("[mcp_servers.") : len(line)-1])
		if unq, err := strconv.Unquote(name); err == nil {
			name = unq
		} else {
			name = strings.Trim(name, `"`)
		}
		if name != "" {
			out[name] = true
		}
	}
	return out
}

// RepoMCPServers are the MCP servers a repo's own `.codex/config.toml` defines.
func RepoMCPServers(dir string) map[string]string {
	if dir == "" {
		return nil
	}
	b, err := os.ReadFile(dir + "/.codex/config.toml")
	if err != nil {
		return nil
	}
	out := map[string]string{}
	for n := range ownMCPNames(string(b)) {
		out[n] = ""
	}
	return out
}

// GlobalMCPServers are the MCP servers the user's global Codex config (`$CODEX_HOME/config.toml`, else
// `~/.codex/config.toml`) defines. Codex loads them in every launch, so a lease must count them.
func GlobalMCPServers(env map[string]string) map[string]string {
	home := env["CODEX_HOME"]
	if home == "" {
		home = env["HOME"]
		if home == "" {
			return nil
		}
		home += "/.codex"
	}
	b, err := os.ReadFile(home + "/config.toml")
	if err != nil {
		return nil
	}
	out := map[string]string{}
	for n := range ownMCPNames(string(b)) {
		out[n] = ""
	}
	return out
}

// envRef matches `${NAME}` and `${NAME:-default}` (Claude Code's MCP config substitution).
var envRef = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)(?::-([^}]*))?\}`)

func expandEnv(s string, env map[string]string) string {
	return envRef.ReplaceAllStringFunc(s, func(match string) string {
		m := envRef.FindStringSubmatch(match)
		if v, ok := env[m[1]]; ok && v != "" {
			return v
		}
		return m[2]
	})
}
