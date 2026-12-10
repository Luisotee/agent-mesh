package agy

import (
	"encoding/json"
	"os"
	"regexp"
)

// emptyMCPConfig is the neutral `.agents/mcp_config.json` written for a read-only agy agent when no MCP servers are
// configured: applyReadOnlyFences quarantines any committed `.agents/mcp_config.json` on an untrusted PR head first.
var emptyMCPConfig = []byte("{\n  \"mcpServers\": {}\n}\n")

// mcpConfigJSON reads the daemon's Claude-shape MCP file (written by writeMCPFile) and translates it into agy's
// `.agents/mcp_config.json` format (`command`/`args`/`env` for stdio, `serverUrl`/`headers` for remote HTTP),
// expanding `${VAR}` and `${VAR:-default}` against env. It also returns how many servers were translated.
func mcpConfigJSON(path string, env map[string]string) ([]byte, int, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, 0, err
	}
	var doc struct {
		McpServers map[string]struct {
			Command string            `json:"command"`
			Args    []string          `json:"args"`
			Env     map[string]string `json:"env"`
			URL     string            `json:"url"`
			Headers map[string]string `json:"headers"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		return nil, 0, err
	}
	expand := func(v string) string { return expandEnv(v, env) }
	servers := map[string]any{}
	for name, s := range doc.McpServers {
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
	out, err := json.MarshalIndent(map[string]any{"mcpServers": servers}, "", "  ")
	if err != nil {
		return nil, 0, err
	}
	return append(out, '\n'), len(servers), nil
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
