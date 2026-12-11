package agy

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
)

// emptyMCPConfig is the neutral `.agents/mcp_config.json` written for a read-only agy agent when no MCP servers are
// configured: applyReadOnlyFences quarantines any committed `.agents/mcp_config.json` on an untrusted PR head first.
var emptyMCPConfig = []byte("{\n  \"mcpServers\": {}\n}\n")

// mcpServer is one Claude-shape MCP server entry (`command`/`args`/`env` or `url`/`headers`).
type mcpServer struct {
	Command string            `json:"command"`
	Args    []string          `json:"args"`
	Env     map[string]string `json:"env"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
}

// translateMCPServers turns Claude-shape entries into agy's `.agents/mcp_config.json` format
// (`command`/`args`/`env` for stdio, `serverUrl`/`headers` for remote HTTP), expanding `${VAR}` and
// `${VAR:-default}` against env.
func translateMCPServers(entries map[string]mcpServer, env map[string]string) map[string]any {
	expand := func(v string) string { return expandEnv(v, env) }
	servers := map[string]any{}
	for name, s := range entries {
		switch {
		case s.URL != "":
			entry := map[string]any{"serverUrl": expand(s.URL)}
			if len(s.Headers) > 0 {
				headers := make(map[string]string, len(s.Headers))
				for k, v := range s.Headers {
					headers[k] = expand(v)
				}
				entry["headers"] = headers
			}
			servers[name] = entry
		case s.Command != "":
			entry := map[string]any{"command": expand(s.Command)}
			if len(s.Args) > 0 {
				args := make([]string, len(s.Args))
				for i, a := range s.Args {
					args[i] = expand(a)
				}
				entry["args"] = args
			}
			if len(s.Env) > 0 {
				vars := make(map[string]string, len(s.Env))
				for k, v := range s.Env {
					vars[k] = expand(v)
				}
				entry["env"] = vars
			}
			servers[name] = entry
		}
	}
	return servers
}

// mcpConfigJSON reads the daemon's Claude-shape MCP file (written by writeMCPFile) and translates it into agy's
// `.agents/mcp_config.json` format, expanding `${VAR}` and `${VAR:-default}` against env. It also returns how
// many servers were translated.
func mcpConfigJSON(path string, env map[string]string) ([]byte, int, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, 0, err
	}
	var doc struct {
		McpServers map[string]mcpServer `json:"mcpServers"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		return nil, 0, err
	}
	servers := translateMCPServers(doc.McpServers, env)
	out, err := json.MarshalIndent(map[string]any{"mcpServers": servers}, "", "  ")
	if err != nil {
		return nil, 0, err
	}
	return append(out, '\n'), len(servers), nil
}

// addedMCPServers parses the daemon's `added_mcp_servers` (a JSON object of Claude-shape entries, such as the
// `browser` server for `--chrome`) into agy's format. They are never disabled by the MCP policy's cut.
func addedMCPServers(added []byte, env map[string]string) (map[string]any, error) {
	if len(added) == 0 {
		return nil, nil
	}
	var entries map[string]mcpServer
	if err := json.Unmarshal(added, &entries); err != nil {
		return nil, err
	}
	return translateMCPServers(entries, env), nil
}

// GlobalMCPServers are the MCP servers the user's global agy config declares (`~/.gemini/config/mcp_config.json`),
// name to remote url ("" for a stdio server). agy loads them in every launch: it has no config isolation to hold
// them out (see the daemon's lean launch), so a lease over a shared server must count them.
func GlobalMCPServers(env map[string]string) map[string]string {
	home := env["HOME"]
	if home == "" {
		return nil
	}
	return mcpsInFile(filepath.Join(home, ".gemini", "config", "mcp_config.json"))
}

// RepoMCPServers are the MCP servers a repo's committed `.agents/mcp_config.json` declares, name to remote url.
func RepoMCPServers(dir string) map[string]string {
	if dir == "" {
		return nil
	}
	return mcpsInFile(filepath.Join(dir, ".agents", "mcp_config.json"))
}

func mcpsInFile(path string) map[string]string {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var doc struct {
		McpServers map[string]struct {
			ServerURL string `json:"serverUrl"`
			URL       string `json:"url"`
		} `json:"mcpServers"`
	}
	if json.Unmarshal(b, &doc) != nil {
		return nil
	}
	out := map[string]string{}
	for name, s := range doc.McpServers {
		out[name] = s.ServerURL
		if out[name] == "" {
			out[name] = s.URL
		}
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
