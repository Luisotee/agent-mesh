package claude

import (
	"regexp"
	"strings"
)

// claude.ai connectors (Gmail, Google Drive, …) are the account's own MCP servers, which Claude Code loads
// beside the user's config unless ENABLE_CLAUDEAI_MCP_SERVERS=false. Claude keeps no list of them on disk except
// the names of those a session on this machine connected at least once (`claudeAiMcpEverConnected` in the global
// config): a connector the account added since is missing until a session connects it. It keeps no description at all.

// ConnectorNames are the connectors this machine has connected, as Claude names them (`claude.ai Gmail`), sorted
// by the config's own order.
func ConnectorNames(env map[string]string) []string {
	return ConnectorNamesCached(env, nil)
}

// ConnectorNamesCached is ConnectorNames reading the global config once per file into cache (nil: every call reads it).
func ConnectorNamesCached(env map[string]string, cache map[string]map[string]any) []string {
	cfg, err := configFile(env)
	if err != nil || cfg == "" {
		return nil
	}
	state, ok := cache[cfg]
	if !ok {
		state = readObject(cfg)
		if cache != nil {
			cache[cfg] = state
		}
	}
	var out []string
	seen := map[string]bool{}
	for _, n := range names(state["claudeAiMcpEverConnected"]) {
		if n = strings.TrimSpace(n); n != "" && !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	return out
}

var connectorPrefix = regexp.MustCompile(`(?i)^claude[\s._-]*ai[\s._-]+`)

// ConnectorShort is a connector's name without the `claude.ai ` prefix: `Gmail`.
func ConnectorShort(full string) string {
	return strings.TrimSpace(connectorPrefix.ReplaceAllString(strings.TrimSpace(full), ""))
}

var connectorSep = regexp.MustCompile(`[\s._-]+`)

// connectorKey is a name compared loosely: lower case, `.`, `_`, `-` and spaces alike (`claude_ai_Gmail` is how
// Claude spells it in a tool name).
func connectorKey(s string) string {
	return strings.TrimSpace(connectorSep.ReplaceAllString(strings.ToLower(s), " "))
}

// IsConnectorGroup is whether a name means the claude.ai connectors as a group (`claude.ai`, `claude_ai`,
// `Claude AI`), rather than one connector.
func IsConnectorGroup(name string) bool {
	return connectorKey(name) == "claude ai"
}

// ConnectorDenials are the known connectors to deny so that only the ones a launch named load: every connector in
// known that no name in allowed matches (`Gmail`, `claude.ai Gmail`). nil when none are named.
func ConnectorDenials(allowed, known []string) []string {
	if len(allowed) == 0 {
		return nil
	}
	keep := map[string]bool{}
	for _, a := range allowed {
		keep[connectorKey(a)] = true
		if s := connectorKey(ConnectorShort(a)); s != "" {
			keep[s] = true
		}
	}
	var out []string
	for _, c := range known {
		k := connectorKey(c)
		if keep[k] || keep[strings.TrimPrefix(k, "claude ai ")] {
			continue
		}
		out = append(out, c)
	}
	return out
}

// MatchConnector finds the connector a name means (`Gmail`, `gmail`, `claude.ai Gmail`, `claude_ai_Gmail`).
func MatchConnector(connectors []string, name string) (string, bool) {
	key := connectorKey(name)
	if key == "" {
		return "", false
	}
	for _, c := range connectors {
		if k := connectorKey(c); k == key || strings.TrimPrefix(k, "claude ai ") == key {
			return c, true
		}
	}
	return "", false
}

// connectorAbout describes the well-known connectors, by lower-case short name. An unknown one has no description
// unless the user wrote one in `claude.mcp_about`.
var connectorAbout = map[string]string{
	"gmail":           "read, search and draft email",
	"google drive":    "search and read files",
	"google calendar": "read and create events",
	"google docs":     "read and edit documents",
	"google sheets":   "read and edit spreadsheets",
	"google slides":   "read and edit presentations",
	"todoist":         "tasks and projects",
	"context7":        "current library documentation",
}

// ConnectorAbout is a connector's one-line description: the user's own (`claude.mcp_about`, under the full or the
// short name), else the built-in one, else empty.
func ConnectorAbout(full string, custom map[string]any) string {
	for _, k := range []string{full, ConnectorShort(full)} {
		if s, ok := custom[k].(string); ok && s != "" {
			return s
		}
	}
	return connectorAbout[strings.ToLower(ConnectorShort(full))]
}
