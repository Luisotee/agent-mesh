package claude

import (
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
)

// Lean sessions (docs/design.md §11): a Claude agent starts without the tools, skills, plugins and MCP servers
// nothing in a mesh uses, which are about 39k tokens of the first call, re-read on every call after it. The
// daemon picks what stays out (`claude.*` settings, LeanLaunch); this file turns that into Claude's flags and
// reads what Claude's own config holds. Checked on Claude Code 2.1.332 (bin/mesh passes the same keys the same
// way): `--settings` overrides the user's own `skillOverrides`, `enabledPlugins` and `syncClaudeAiSkills` for
// this session only, and `--strict-mcp-config` loads only the servers of `--mcp-config`.

// MCP modes of `claude.mcp`: which servers a lean agent loads besides the always-loaded ones.
const (
	MCPRepo            = "repo"    // the repo's own (its project entry in ~/.claude.json, its approved .mcp.json)
	MCPNone            = "none"    // only the always-loaded ones
	MCPInherit         = "inherit" // not lean about MCP: whatever the user's config loads
	ClaudeAISkills     = "anthropic-skills"
	ClaudeAIConnectors = "claude.ai"
)

// readObject is a JSON file's top-level object; {} when it is missing, unreadable or not an object.
func readObject(path string) map[string]any {
	b, err := os.ReadFile(path)
	if err != nil {
		return map[string]any{}
	}
	var m map[string]any
	if json.Unmarshal(b, &m) != nil || m == nil {
		return map[string]any{}
	}
	return m
}

// globalConfigs keeps, by path, what globalConfig last read of a file.
var globalConfigs = struct {
	sync.Mutex
	m map[string]globalConfigRead
}{m: map[string]globalConfigRead{}}

type globalConfigRead struct {
	info  os.FileInfo
	state map[string]any
}

// globalConfigKeys are the parts of Claude Code's global config (`~/.claude.json`) that are read here. The file also holds
// each project's history and can pass a megabyte, so only these are kept.
var (
	globalConfigKeys  = []string{"mcpServers", "claudeAiMcpEverConnected"}
	projectConfigKeys = []string{"mcpServers", "enableAllProjectMcpServers", "enabledMcpjsonServers", "disabledMcpjsonServers"}
)

// globalConfig is the parts of the global config named above, decoded once for each state of the file: it is asked for
// per agent, many times a minute. The result is shared: read it, never change it.
func globalConfig(path string) map[string]any {
	info, err := os.Stat(path)
	if err != nil {
		return map[string]any{}
	}
	globalConfigs.Lock()
	defer globalConfigs.Unlock()
	if had, ok := globalConfigs.m[path]; ok && os.SameFile(had.info, info) && had.info.Size() == info.Size() && had.info.ModTime().Equal(info.ModTime()) {
		return had.state
	}
	pick := func(from map[string]any, keys []string) map[string]any {
		out := map[string]any{}
		for _, k := range keys {
			if v, ok := from[k]; ok {
				out[k] = v
			}
		}
		return out
	}
	all := readObject(path)
	if len(all) == 0 {
		return all // unreadable just now, or half written: not kept, so the next call reads it again
	}
	state := pick(all, globalConfigKeys)
	projects := map[string]any{}
	for dir, p := range object(all["projects"]) {
		if kept := pick(object(p), projectConfigKeys); len(kept) > 0 {
			projects[dir] = kept
		}
	}
	state["projects"] = projects
	globalConfigs.m[path] = globalConfigRead{info, state}
	return state
}

func object(v any) map[string]any {
	m, _ := v.(map[string]any)
	if m == nil {
		return map[string]any{}
	}
	return m
}

func names(v any) []string {
	var out []string
	xs, _ := v.([]any)
	for _, x := range xs {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// configHome is Claude's own config folder: $CLAUDE_CONFIG_DIR, else ~/.claude.
func configHome(env map[string]string) string {
	if d := env["CLAUDE_CONFIG_DIR"]; d != "" {
		return d
	}
	if h := env["HOME"]; h != "" {
		return filepath.Join(h, ".claude")
	}
	return ""
}

// UserPlugins are the plugins the user's settings enable (`name@marketplace`), sorted.
func UserPlugins(env map[string]string) []string {
	home := configHome(env)
	if home == "" {
		return nil
	}
	var out []string
	for k, v := range object(readObject(filepath.Join(home, "settings.json"))["enabledPlugins"]) {
		if on, _ := v.(bool); on {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// LeanPlugins are the enabled plugins whose name (before the `@marketplace`) is in off.
func LeanPlugins(env map[string]string, off []string) []string {
	skip := map[string]bool{}
	for _, n := range off {
		skip[n] = true
	}
	var out []string
	for _, k := range UserPlugins(env) {
		if skip[strings.SplitN(k, "@", 2)[0]] {
			out = append(out, k)
		}
	}
	return out
}

// leanSettings are the keys a lean launch adds to its `--settings`.
func leanSettings(env map[string]string, l *adapterv1.LeanLaunch) map[string]any {
	out := map[string]any{}
	if len(l.HiddenSkills) > 0 {
		skills := map[string]string{}
		for _, s := range l.HiddenSkills {
			skills[s] = "user-invocable-only"
		}
		out["skillOverrides"] = skills
	}
	if l.HideClaudeaiSkills {
		out["syncClaudeAiSkills"] = false
	}
	if plugins := LeanPlugins(env, l.OffPlugins); len(plugins) > 0 {
		off := map[string]bool{}
		for _, p := range plugins {
			off[p] = false
		}
		out["enabledPlugins"] = off
	}
	if l.McpConfigPath != "" && !connectorsOn(l) {
		out["env"] = map[string]string{"ENABLE_CLAUDEAI_MCP_SERVERS": "false"}
	}
	if len(l.DeniedConnectors) > 0 {
		// A connector has no flag of its own: the CLI loads the account's connectors beside the user's config, and
		// `deniedMcpServers` is how the rest of them stay out when one is named (checked live on 2.1.336).
		denied := make([]map[string]string, 0, len(l.DeniedConnectors))
		for _, n := range l.DeniedConnectors {
			denied = append(denied, map[string]string{"serverName": n})
		}
		out["deniedMcpServers"] = denied
	}
	return out
}

// connectorsOn is whether a launch loads claude.ai connectors: all of them, or all but the denied ones.
func connectorsOn(l *adapterv1.LeanLaunch) bool {
	return l.ConnectorsAll || len(l.DeniedConnectors) > 0
}

// LeanArgs are the flags of a lean launch: the MCP config and, once a built-in tool has been added back
// via `mesh tools add`, `--system-prompt-snapshot off` so subsequent resumes include the newly added tool.
// The config is strict unless the launch loads connectors: `--strict-mcp-config` drops every claude.ai connector,
// whatever the settings say (checked live on 2.1.354), so the file is then added to the user's own config.
func LeanArgs(l *adapterv1.LeanLaunch) []string {
	if l == nil {
		return nil
	}
	var args []string
	if l.McpConfigPath != "" {
		if !connectorsOn(l) {
			args = append(args, "--strict-mcp-config")
		}
		args = append(args, "--mcp-config", l.McpConfigPath)
	}
	if l.DisablePromptSnapshot {
		args = append(args, "--system-prompt-snapshot", "off")
	}
	return args
}

// MCPAbout formats one summary line for an MCP server without leaking headers, env vars, or arguments.
func MCPAbout(name string, server MCPServer, custom map[string]any) string {
	if s, ok := custom[name].(string); ok && s != "" {
		return s
	}
	if rawURL, ok := server.Config["url"].(string); ok && rawURL != "" {
		host := "?"
		if u, err := url.Parse(rawURL); err == nil && u.Hostname() != "" {
			host = u.Hostname()
			if p := u.Port(); p != "" {
				host += ":" + p
			}
		}
		typ, _ := server.Config["type"].(string)
		if typ == "" {
			typ = "http"
		}
		return typ + " " + host
	}
	typ, _ := server.Config["type"].(string)
	if typ == "" {
		typ = "stdio"
	}
	cmd, _ := server.Config["command"].(string)
	if cmd == "" {
		cmd = "?"
	} else {
		cmd = filepath.Base(cmd)
	}
	return typ + " " + cmd
}

// MCPServer is a server the user's Claude config defines, with where it comes from.
type MCPServer struct {
	Config map[string]any
	// Scope is `user` (the global config's own), `local` (the repo's project entry there) or `project` (its
	// .mcp.json, only when the user approved the server).
	Scope string
}

// KnownMCPServers are the servers the user's Claude config defines for a repo, by name. A later scope wins a
// name, as in Claude Code.
func KnownMCPServers(env map[string]string, repo string) map[string]MCPServer {
	return KnownMCPServersOf(env, repo, false)
}

// KnownMCPServersOf is KnownMCPServers for a repo that may not be the user's: with untrustedRepo (a registered
// peer's clone, a third party's code) its `.mcp.json` servers count only when the user approved them in their own
// config, never because the repo's own `.claude/settings*.json` approves them.
func KnownMCPServersOf(env map[string]string, repo string, untrustedRepo bool) map[string]MCPServer {
	found := map[string]MCPServer{}
	cfg, err := configFile(env)
	if err != nil || cfg == "" {
		return found
	}
	state := globalConfig(cfg)
	add := func(servers any, scope string, allow func(string) bool) {
		for n, c := range object(servers) {
			if cm, ok := c.(map[string]any); ok && allow(n) {
				found[n] = MCPServer{Config: cm, Scope: scope}
			}
		}
	}
	always := func(string) bool { return true }
	add(state["mcpServers"], "user", always)
	if repo != "" {
		project := object(object(state["projects"])[repo])
		every, yes, no := approvedProject(repo, project, untrustedRepo)
		add(readObject(filepath.Join(repo, ".mcp.json"))["mcpServers"], "project",
			func(n string) bool { return !no[n] && (every || yes[n]) })
		add(project["mcpServers"], "local", always)
	}
	return found
}

// approvedProject is which of a repo's `.mcp.json` servers the user approved, from its project entry in the
// global config and the repo's own `.claude/settings*.json`, as Claude Code asks the user once per server. An
// untrusted repo's own files approve nothing: only the user's project entry does.
func approvedProject(repo string, project map[string]any, untrustedRepo bool) (every bool, yes, no map[string]bool) {
	yes, no = map[string]bool{}, map[string]bool{}
	sources := []map[string]any{project}
	if !untrustedRepo {
		sources = append(sources, readObject(filepath.Join(repo, ".claude", "settings.json")),
			readObject(filepath.Join(repo, ".claude", "settings.local.json")))
	}
	for _, src := range sources {
		if b, _ := src["enableAllProjectMcpServers"].(bool); b {
			every = true
		}
		for _, n := range names(src["enabledMcpjsonServers"]) {
			yes[n] = true
		}
		for _, n := range names(src["disabledMcpjsonServers"]) {
			no[n] = true
		}
	}
	return every, yes, no
}

// LeanMCPConfig is the `--mcp-config` file of a lean agent: with mode `repo` the repo's own servers (`local` and
// approved `project` ones), then, in any mode, the servers of `keep` and `extra` the user's config defines. A
// name the config doesn't define is skipped. The second result is the names asked for but not defined. The repo's
// own servers named in except are left out (another agent holds them). untrustedRepo is KnownMCPServersOf's.
func LeanMCPConfig(env map[string]string, repo string, untrustedRepo bool, mode string, keep, extra, except []string) ([]byte, []string, error) {
	known := KnownMCPServersOf(env, repo, untrustedRepo)
	want := map[string]any{}
	if mode == MCPRepo {
		for n, s := range known {
			if s.Scope != "user" && !slices.Contains(except, n) {
				want[n] = s.Config
			}
		}
	}
	var missing []string
	for _, n := range append(append([]string{}, keep...), extra...) {
		if s, ok := known[n]; ok {
			want[n] = s.Config
		} else {
			missing = append(missing, n)
		}
	}
	b, err := json.MarshalIndent(map[string]any{"mcpServers": want}, "", " ")
	return b, missing, err
}

// meshPluginNames are the names the mesh's own Claude plugin has had: the repo's marketplace plugin (bin/mesh's
// skills, then the daemon's once it replaced them) and the daemon's share folder before the rename, and the
// root-only plugin (a user's installed copy must not bring its skills to a worker the launch leaves it out of).
var meshPluginNames = []string{"agent-mesh", "agent-mesh-daemon", "agent-mesh-root"}

// PluginDirs are the plugin folders a launch loads: AGENT_MESH_PLUGIN_DIRS, one absolute path per line with
// the share first, else the share from AGENT_MESH_SHARE. A folder is a Claude plugin only with its own
// `.claude-plugin/plugin.json`, so one without it is skipped (a profile-only plugin has no skills to load).
func PluginDirs(env map[string]string) []string {
	// The share comes first, whether or not the daemon's list has it: an older installed share, or one whose
	// manifest is broken, must not cost the mesh's own skills while an installed plugin works.
	var candidates []string
	if share := env["AGENT_MESH_SHARE"]; share != "" {
		candidates = append(candidates, share)
	}
	for _, dir := range strings.Split(env["AGENT_MESH_PLUGIN_DIRS"], "\n") {
		if dir = strings.TrimSpace(dir); dir != "" {
			candidates = append(candidates, dir)
		}
	}
	var out []string
	seen := map[string]bool{}
	for _, dir := range candidates {
		if !filepath.IsAbs(dir) || seen[dir] {
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, ".claude-plugin", "plugin.json")); err != nil {
			continue
		}
		seen[dir] = true
		out = append(out, dir)
	}
	return out
}

// sharePluginName is the name in the share folder's `.claude-plugin/plugin.json`, "" without one.
func sharePluginName(share string) string {
	name, _ := readObject(filepath.Join(share, ".claude-plugin", "plugin.json"))["name"].(string)
	return name
}

// shadowedPlugins are the user's enabled copies of the plugins a launch loads (`name@marketplace`), which a
// launch with `--plugin-dir` turns off for that session (the user's own sessions keep theirs). Checked live on
// Claude Code 2.1.332: an inline plugin of the same name replaces the installed one (no duplicates), but one of
// another name loads beside it, and a daemon agent then lists two sets of skills (`agent-mesh-daemon:delegate`
// beside the installed `agent-mesh:delegate-claude`, which points at bin/mesh).
func shadowedPlugins(env map[string]string, dirs []string) map[string]any {
	names := append([]string{}, meshPluginNames...)
	for _, dir := range dirs {
		if n := sharePluginName(dir); n != "" {
			names = append(names, n)
		}
	}
	off := map[string]any{}
	for _, k := range UserPlugins(env) {
		for _, n := range names {
			if n != "" && strings.SplitN(k, "@", 2)[0] == n {
				off[k] = false
			}
		}
	}
	return off
}
