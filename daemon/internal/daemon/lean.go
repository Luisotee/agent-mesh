package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"connectrpc.com/connect"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/agy"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/codex"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/cursor"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/fsutil"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// mcpAgentKind reports whether a kind's launch takes the mesh's MCP policy: a Claude agent's lean session
// (`--mcp-config`), an OpenCode agent's per-launch `mcp` config, and an agy agent's `.agents/mcp_config.json` all come
// from the user's Claude MCP definitions, with the same `claude.mcp`, `claude.mcp_keep` and spawn names, so the
// shared-server lease covers every kind listed.
func mcpAgentKind(kind string) bool {
	return kind == claude.Kind || kind == opencode.Kind || kind == agy.Kind || kind == codex.Kind || kind == cursor.Kind
}

// leanMCPFile is an agent's MCP file (Claude's `--mcp-config`, OpenCode's `mcp` source), in its own state folder
// (mode 0600: a server's config may carry secrets, and the folder is 0700).
func (d *Daemon) leanMCPFile(agentID string) string {
	return filepath.Join(d.paths.Agent(agentID), "mcp.json")
}

// leanOn reports `claude.lean`.
func (d *Daemon) leanOn(r store.Reader) bool {
	v, err := d.Setting(r, "claude.lean")
	on, ok := v.(bool)
	return err != nil || !ok || on // an unreadable setting keeps the default: lean
}

// leanForRole reports whether a Claude agent of this role gets the lean session: `claude.lean`, except that a root
// ignores it unless `claude.lean_roots` is on (a root starts with everything and so knows what its workers can have).
func (d *Daemon) leanForRole(r store.Reader, role v1.AgentRole) bool {
	if !d.leanSetting(r) {
		return false
	}
	if role != v1.AgentRole_AGENT_ROLE_ROOT {
		return true
	}
	v, err := d.Setting(r, "claude.lean_roots")
	on, ok := v.(bool)
	return err == nil && ok && on
}

// filterAdded removes any item that the agent added back via `mesh tools add`. A plugin skill has two spellings, the
// bare `<name>` and the namespaced `agent-mesh:<name>` (matchBarePluginSkill): adding either un-hides both.
func filterAdded(xs, added []string, matchBarePluginSkill bool) []string {
	if len(added) == 0 || len(xs) == 0 {
		return xs
	}
	have := make(map[string]bool, len(added))
	for _, n := range added {
		have[n] = true
		if matchBarePluginSkill {
			have[strings.TrimPrefix(n, pluginSkillPrefix)] = true
		}
	}
	var out []string
	for _, x := range xs {
		if have[x] || matchBarePluginSkill && have[strings.TrimPrefix(x, pluginSkillPrefix)] {
			continue
		}
		out = append(out, x)
	}
	return out
}

const pluginSkillPrefix = "agent-mesh:"

func filterAddedPlugins(xs, added []string) []string {
	if len(added) == 0 || len(xs) == 0 {
		return xs
	}
	have := make(map[string]bool, len(added))
	for _, n := range added {
		have[strings.SplitN(n, "@", 2)[0]] = true
	}
	var out []string
	for _, x := range xs {
		if have[strings.SplitN(x, "@", 2)[0]] {
			continue
		}
		out = append(out, x)
	}
	return out
}

// claudeProjectEntry is an agent's repo's entry in `claude.projects` and whether it has one. A repo matches as one
// does in `launch.projects`: an absolute path, a path under the daemon's home, a bare name of its folder, or a linked
// worktree of it (which then takes its main checkout's entry). The first matching key wins.
func (d *Daemon) claudeProjectEntry(r store.Reader, repo string) (map[string]any, bool, error) {
	if repo == "" {
		return nil, false, nil
	}
	v, err := d.Setting(r, "claude.projects")
	if err != nil {
		return nil, false, err
	}
	m, _ := v.(map[string]any)
	if len(m) == 0 {
		return nil, false, nil
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	find := func(dir string) (map[string]any, bool) {
		for _, k := range keys {
			if !inRepoList([]string{k}, dir) {
				continue
			}
			if entry, ok := m[k].(map[string]any); ok {
				return entry, true
			}
		}
		return nil, false
	}
	if entry, ok := find(repo); ok {
		return entry, true, nil
	}
	if main := mainCheckout(repo); main != "" && main != repo {
		entry, ok := find(main)
		return entry, ok, nil
	}
	return nil, false, nil
}

// claudeList is one of a Claude agent's lean lists: the repo's `claude.projects` entry when it names the key (an
// empty list clears it), else the host's `claude.<key>`.
func (d *Daemon) claudeList(r store.Reader, repo, key string) ([]string, error) {
	entry, ok, err := d.claudeProjectEntry(r, repo)
	if err != nil {
		return nil, err
	}
	return d.claudeListEntry(r, entry, ok, key)
}

// claudeListEntry is claudeList with the repo's entry already resolved, so four lists cost one `claude.projects`
// lookup (and one `mainCheckout` for a worktree) rather than four.
func (d *Daemon) claudeListEntry(r store.Reader, entry map[string]any, ok bool, key string) ([]string, error) {
	if ok {
		if v, ok := entry[key]; ok {
			return settings.LaunchArgsOf(v)
		}
	}
	return d.settingStrings(r, "claude."+key)
}

// leanClaudeLists is the four lists a lean Claude agent's launch cuts, its repo's own where `claude.projects` names
// one: the deny list of its role, the skills hidden for everyone, the worker-only ones, and the plugins turned off.
func (d *Daemon) leanClaudeLists(r store.Reader, a *v1.Agent) (deny, skills, workerSkills, plugins []string, err error) {
	denyKey := "deny_tools"
	if a.Role == v1.AgentRole_AGENT_ROLE_ROOT {
		denyKey = "root_deny_tools"
	}
	entry, ok, err := d.claudeProjectEntry(r, a.Repo)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	list := func(key string) ([]string, error) { return d.claudeListEntry(r, entry, ok, key) }
	if deny, err = list(denyKey); err != nil {
		return nil, nil, nil, nil, err
	}
	if skills, err = list("skills_hidden"); err != nil {
		return nil, nil, nil, nil, err
	}
	if workerSkills, err = list("worker_skills_hidden"); err != nil {
		return nil, nil, nil, nil, err
	}
	if plugins, err = list("plugins_off"); err != nil {
		return nil, nil, nil, nil, err
	}
	return deny, skills, workerSkills, plugins, nil
}

// leanLaunch is the lean policy of a Claude agent's launch (design §11): the deny list of its role, the skills and
// plugins hidden, `--system-prompt-snapshot off` once a built-in tool was added back, and the file of the MCP
// servers it loads (`claude.mcp` `repo`, `claude.mcp_keep`, and the agent's `mcp`). nil when the agent isn't
// Claude or `claude.lean` is off. An OpenCode agent gets the MCP file alone (its adapter inlines it into
// OPENCODE_CONFIG_CONTENT); the other fields are Claude's. env is the agent's.
func (d *Daemon) leanLaunch(ctx context.Context, a *v1.Agent, env map[string]string) (*adapterv1.LeanLaunch, error) {
	lean, err := d.leanPolicy(ctx, a, env)
	if err != nil || a.Kind != claude.Kind {
		return lean, err
	}
	// Claude's own connectors the user replaced with the services connected here, for a launch that loads connectors.
	if lean != nil && !lean.ConnectorsAll && len(lean.DeniedConnectors) == 0 && lean.McpConfigPath != "" {
		return lean, nil
	}
	r := d.store.Read(ctx)
	back := claudeOwn(r, a.Id)
	for _, n := range d.replacedConnectors(r) {
		if slices.ContainsFunc(back, func(o string) bool { return sameConnector(o, n) }) {
			continue // the user gave it back to this one
		}
		if lean == nil {
			lean = &adapterv1.LeanLaunch{}
		}
		if !slices.ContainsFunc(lean.DeniedConnectors, func(o string) bool { return sameConnector(o, n) }) {
			lean.DeniedConnectors = append(lean.DeniedConnectors, n)
		}
	}
	return lean, nil
}

func (d *Daemon) leanPolicy(ctx context.Context, a *v1.Agent, env map[string]string) (*adapterv1.LeanLaunch, error) {
	if a.Kind == opencode.Kind {
		// An OpenCode agent's MCP servers, the same policy as a lean Claude one (the adapter inlines them into
		// OPENCODE_CONFIG_CONTENT); `inherit` leaves them to the user's own config, so there is no file. The lean
		// session is OpenCode's own (`opencode.lean`): the user's global config is kept out of the launch (its MCP
		// servers and skills cost ~75.9k of a ~89.7k-token first call, measured 2026-11-30), and the tools and skills
		// below are cut.
		pc, err := d.writeMCPFile(d.store.Read(ctx), a, env, false)
		if err != nil {
			return nil, err
		}
		lean := &adapterv1.LeanLaunch{McpConfigPath: pc}
		if d.opencodeLeanOn(d.store.Read(ctx)) {
			lean.Lean = true
			root := a.Role == v1.AgentRole_AGENT_ROLE_ROOT
			hidden, err := d.settingStrings(d.store.Read(ctx), "opencode.skills_hidden")
			if err != nil {
				return nil, err
			}
			if !root {
				more, err := d.settingStrings(d.store.Read(ctx), "opencode.worker_skills_hidden")
				if err != nil {
					return nil, err
				}
				hidden = append(hidden, more...)
			}
			deny, err := d.settingStrings(d.store.Read(ctx), "opencode.deny_tools")
			if err != nil {
				return nil, err
			}
			if adapter.Fenced(a.Role) {
				more, err := d.settingStrings(d.store.Read(ctx), "opencode.read_only_deny_tools")
				if err != nil {
					return nil, err
				}
				deny = append(deny, more...)
			}
			lean.HiddenSkills = filterAdded(dedupe(hidden), a.AddedTools, true)
			lean.DenyTools = dedupe(deny)
		}
		return lean, nil
	}
	if a.Kind == agy.Kind || a.Kind == codex.Kind || a.Kind == cursor.Kind {
		// An agy, Codex or Cursor agent's per-launch MCP servers, using the same `claude.mcp`, `claude.mcp_keep`,
		// `claude.mcp_exclusive`, and `--mcp` policy as Claude and OpenCode (written as `.agents/mcp_config.json`,
		// `[mcp_servers.*]` in `.codex/config.toml`, or `.cursor/mcp.json` by the respective adapter). `inherit`
		// writes no file so the CLI reads only its own global/repo configs. None of them has a strict-config
		// or config-dir isolation to cut global servers, so lean tool/skill cuts stay Claude/OpenCode-only.
		pc, err := d.writeMCPFile(d.store.Read(ctx), a, env, false)
		if err != nil {
			return nil, err
		}
		if pc == "" {
			return nil, nil
		}
		return &adapterv1.LeanLaunch{McpConfigPath: pc}, nil
	}
	if a.Kind != claude.Kind || !d.leanForRole(d.store.Read(ctx), a.Role) {
		// A non-lean Claude launch still carries a `--mcp browse` server: its adapter has no added-servers path,
		// so the synthetic entry rides an MCP file holding everything the launch loads anyway.
		if a.Kind == claude.Kind && browserWanted(a.Kind, a.Role, a.LaunchArgs, a.Mcp, a.Model) {
			// Claude's adapter has no added-servers path, so a browse server (native `--mcp browse` on its own
			// provider, or the translated `--chrome` on a gateway launch) arrives through an MCP file. forceAll:
			// this launch is not lean, so its file must hold every known server (a policy file would silently cut
			// the user-scope servers a non-lean launch loads); with no resolvable browse binary the file is ""
			// and the launch loads its config as before.
			path, err := d.writeMCPFile(d.store.Read(ctx), a, env, true)
			if err != nil {
				return nil, err
			}
			if path != "" {
				// A non-lean launch loads every connector unless it named a subset (then the rest are denied).
				ll := &adapterv1.LeanLaunch{McpConfigPath: path, ConnectorsAll: true}
				if len(a.McpConnectors) > 0 && !a.McpAll {
					ll.DeniedConnectors = claude.ConnectorDenials(a.McpConnectors, claude.ConnectorNames(env))
					ll.ConnectorsAll = len(ll.DeniedConnectors) == 0
				}
				return ll, nil
			}
		}
		return nil, nil
	}
	r := d.store.Read(ctx)
	root := a.Role == v1.AgentRole_AGENT_ROLE_ROOT
	deny, hidden, workerHidden, plugins, err := d.leanClaudeLists(r, a)
	if err != nil {
		return nil, err
	}
	skills := append([]string{}, hidden...)
	if !root {
		skills = append(skills, workerHidden...)
	}
	keepSkills, err := d.Setting(r, "claude.claudeai_skills")
	if err != nil {
		return nil, err
	}
	lean := &adapterv1.LeanLaunch{
		DenyTools:             filterAdded(deny, a.AddedTools, false),
		HiddenSkills:          filterAdded(dedupe(skills), a.AddedTools, true),
		OffPlugins:            filterAddedPlugins(plugins, a.AddedTools),
		HideClaudeaiSkills:    keepSkills != true && !slices.Contains(a.AddedTools, claude.ClaudeAISkills),
		DisablePromptSnapshot: a.ToolsAdded,
	}
	path, err := d.writeMCPFile(r, a, env, false)
	if err != nil {
		return nil, err
	}
	lean.McpConfigPath = path
	// A named connector keeps the CLI's own config loading (there is no per-connector flag): the known connectors
	// it did not name are denied, and one the account added since is unknown here and loads too.
	if len(a.McpConnectors) > 0 && !a.McpAll {
		lean.DeniedConnectors = claude.ConnectorDenials(a.McpConnectors, claude.ConnectorNames(env))
		lean.ConnectorsAll = len(lean.DeniedConnectors) == 0 // it named every known one: nothing to deny
	}
	// An MCP file is strict, and turns claude.ai connectors off, unless the adapter is told they load beside it:
	// every connector when `mcp_all` or an `inherit` load named none (named ones are settled above, by what they
	// leave to deny).
	if a.McpAll {
		lean.ConnectorsAll = true
	} else if len(a.McpConnectors) == 0 {
		if mode, err := d.settingString(r, "claude.mcp"); err == nil && mode == claude.MCPInherit {
			lean.ConnectorsAll = true
		} else if err != nil {
			return nil, err
		}
	}
	return lean, nil
}

// writeMCPFile writes the file of the MCP servers a launch loads (the user's Claude config read through `claude.mcp`,
// `claude.mcp_keep`, the spawn's names and the shared-server lease), and returns its path: "" when the launch loads
// everything the user's config has (`claude.mcp` `inherit`, or `mcp_all`), where no file is needed. One exception:
// a Claude `--mcp browse` launch always gets a file, holding every server it would load anyway plus the synthetic
// `browse` entry, because Claude's adapter has no added-servers path. Other kinds take `browse` through
// `added_mcp_servers` only, so when the synthetic entry resolves the name is filtered out of their file list
// here (only Claude's file merges it). forceAll makes the file hold every known server: a non-lean Claude
// launch's, which would otherwise be narrowed to the policy file.
func (d *Daemon) writeMCPFile(r store.Reader, a *v1.Agent, env map[string]string, forceAll bool) (string, error) {
	mode, err := d.settingString(r, "claude.mcp")
	if err != nil {
		return "", err
	}
	allKnown := forceAll || mode == claude.MCPInherit || everyServer(a.McpAll, a.McpConnectors)
	var browse map[string]any
	if browserWanted(a.Kind, a.Role, a.LaunchArgs, a.Mcp, a.Model) {
		browse, _ = d.browseEntry(r, env) // a missing binary leaves it out; browserLaunch notes it
	}
	// Only Claude's file can carry the synthetic entry (it has no added-servers path); for every other
	// kind an all-known launch loads its own config, so a resolvable browse must not force a file holding
	// the user's Claude config onto it.
	if allKnown && (browse == nil || a.Kind != claude.Kind) {
		return "", nil
	}
	keep, err := d.settingStrings(r, "claude.mcp_keep")
	if err != nil {
		return "", err
	}
	if mode != claude.MCPNone {
		mode = claude.MCPRepo
	}
	// A server this launch loads unnamed (its repo's own) that another agent holds stays out of the file.
	held, err := d.heldUnnamed(r, a, env)
	if err != nil {
		return "", err
	}
	var except []string
	for n, h := range held {
		except = append(except, n)
		d.log.Info("an exclusive MCP server another agent holds is left out", "agent", a.Name, "server", n, "holder", h.Name)
	}
	// The synthetic entry, when it resolves, replaces any user entry named `browse`; when it does not, a
	// user's own `browse` server stays reachable by name.
	extra := slices.Clone(a.Mcp)
	if browse != nil {
		extra = slices.DeleteFunc(extra, func(n string) bool { return n == browserServer })
	}
	// A peer asker's repo is a third party's clone: its own settings approve none of its servers.
	cfg, missing, err := claude.LeanMCPConfig(env, a.Repo, a.Peer, mode, keep, extra, except)
	if err != nil {
		return "", err
	}
	if len(missing) > 0 {
		d.log.Warn("MCP servers the user's Claude config doesn't define are left out", "agent", a.Name, "servers", missing)
	}
	if a.Kind == claude.Kind && (allKnown || browse != nil) {
		var doc struct {
			Servers map[string]any `json:"mcpServers"`
		}
		if err := json.Unmarshal(cfg, &doc); err != nil {
			return "", err
		}
		if doc.Servers == nil {
			doc.Servers = map[string]any{}
		}
		if allKnown {
			for n, s := range claude.KnownMCPServersOf(env, a.Repo, a.Peer, nil) {
				if !slices.Contains(except, n) {
					doc.Servers[n] = s.Config
				}
			}
		}
		// Claude takes browse through its MCP file (no added-servers path), on its own provider and on a gateway.
		if browse != nil && a.Kind == claude.Kind {
			doc.Servers[browserServer] = browse
		}
		cfg, err = json.MarshalIndent(map[string]any{"mcpServers": doc.Servers}, "", " ")
		if err != nil {
			return "", err
		}
	}
	path := d.leanMCPFile(a.Id)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	if err := fsutil.WriteAtomic(path, cfg, 0o600); err != nil {
		return "", err
	}
	return path, nil
}

// parseMCPArg splits comma-separated names and treats a lone "none" as an explicit empty list.
func parseMCPArg(in []string) (names []string, none bool, err error) {
	var parts []string
	for _, raw := range in {
		for _, p := range strings.Split(raw, ",") {
			if p = strings.TrimSpace(p); p != "" {
				parts = append(parts, p)
			}
		}
	}
	parts = dedupe(parts)
	if len(parts) == 0 {
		return nil, false, nil
	}
	if slices.Contains(parts, "none") {
		if len(parts) > 1 {
			return nil, false, invalid("mcp \"none\" clears servers and cannot be combined with other names (%s)", strings.Join(parts, ", "))
		}
		return nil, true, nil
	}
	return parts, false, nil
}

// isConnectorName is whether an `mcp` name means claude.ai connectors rather than a server of the user's config
// (a server's own name wins): `claude.ai`, or one connector's name (`Gmail`, `claude.ai Gmail`).
func isConnectorName(known map[string]claude.MCPServer, connectors []string, name string) bool {
	if _, ok := known[name]; ok {
		return false
	}
	if claude.IsConnectorGroup(name) || claudeAIConnectorRE.MatchString(name) {
		return true
	}
	_, ok := claude.MatchConnector(connectors, name)
	return ok
}

// splitMCP separates the servers of an `mcp` list from the connector names in it. `claude.ai` means every
// connector (`all`); one connector's name goes to connectors and loads only that one (every other known connector
// is denied, and the user's whole MCP config loads beside it, as Claude Code has no per-connector switch).
func (d *Daemon) splitMCP(r store.Reader, repo string, names []string) (servers, connectors []string, all bool) {
	env := d.agentEnvR(r, &v1.Agent{}, "")
	known := claude.KnownMCPServers(env, repo)
	connectorsKnown := claude.ConnectorNames(env)
	for _, n := range names {
		if _, ok := known[n]; ok {
			servers = append(servers, n)
			continue
		}
		switch {
		case claude.IsConnectorGroup(n):
			all = true
		default:
			if full, ok := claude.MatchConnector(connectorsKnown, n); ok {
				connectors = append(connectors, full)
			} else if claudeAIConnectorRE.MatchString(n) {
				connectors = append(connectors, n) // a full name the machine hasn't connected: keep it as typed
			} else {
				servers = append(servers, n)
			}
		}
	}
	if all {
		connectors = nil // `claude.ai` turns every connector on: a named one is redundant
	}
	return servers, dedupe(connectors), all
}

// everyServer reports whether a launch loads the user's whole MCP config: it named `claude.ai`, or a connector
// (whose only way in is the CLI's own config loading).
func everyServer(all bool, connectors []string) bool {
	return all || len(connectors) > 0
}

// leaseNames are the servers whose exclusive lease a launch takes: the named ones, and with the user's whole MCP
// config loaded (connectors, `mcp_all`) the whole exclusive set. Connectors themselves are not servers, so they
// add no name.
func (d *Daemon) leaseNames(r store.Reader, servers []string, all bool) ([]string, error) {
	out := slices.Clone(servers)
	if all {
		excl, err := d.settingStrings(r, "claude.mcp_exclusive")
		if err != nil {
			return nil, err
		}
		out = append(out, excl...)
	}
	return out, nil
}

// checkMCP refuses a spawn's or resume's `mcp` names the agent can't have: not an MCP-capable CLI, a launch that isn't
// lean (every server loads already), or a name the user's config doesn't define for the repo. `claude.ai` and a
// connector's name are for a Claude agent. The synthetic `browse` needs no user entry and works in every MCP mode,
// but a fenced role gets no browser.
func (d *Daemon) checkMCP(ctx context.Context, r store.Reader, kind string, role v1.AgentRole, repo string, names []string) error {
	if len(names) == 0 {
		return nil
	}
	if !mcpAgentKind(kind) {
		return connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("mcp is for Claude, OpenCode, agy, Codex and Cursor agents: %s has no per-launch MCP config to pass servers into%s", kind, d.connectHint(r, role, names[0])))
	}
	var rest []string
	for _, n := range names {
		if n == browserServer {
			if adapter.Fenced(role) {
				return connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("`browse` is the user's browser: a fenced agent (asker or reviewer) gets no browser"))
			}
			continue
		}
		rest = append(rest, n)
	}
	if len(rest) == 0 {
		return nil
	}
	names = rest
	mode, err := d.settingString(r, "claude.mcp")
	if err != nil {
		return err
	}
	lean := d.leanOn(r)
	if mode == claude.MCPInherit || (kind == claude.Kind && !lean) {
		why := "claude.mcp is `inherit`"
		if kind == claude.Kind && !lean {
			why = "claude.lean is off"
		}
		return connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("mcp has nothing to add: %s, so every agent loads all of the user's servers already", why))
	}
	env := d.agentEnvR(r, &v1.Agent{}, "")
	known := claude.KnownMCPServers(env, repo)
	connectors := claude.ConnectorNames(env)
	var missing []string
	for _, n := range names {
		if _, ok := known[n]; ok {
			continue
		}
		if isConnectorName(known, connectors, n) {
			if kind != claude.Kind {
				return connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("%s is a claude.ai connector: Claude's own connectors are for Claude agents, not %s%s", n, kind, d.connectHint(r, role, n)))
			}
			continue
		}
		missing = append(missing, n)
	}
	if len(missing) > 0 {
		have := make([]string, 0, len(known))
		for n := range known {
			have = append(have, n)
		}
		slices.Sort(have)
		msg := fmt.Sprintf("no MCP server named %s in the user's config (it has: %s)", strings.Join(missing, ", "), strings.Join(have, ", "))
		if kind == claude.Kind {
			var short []string
			for _, c := range connectors {
				short = append(short, claude.ConnectorShort(c))
			}
			msg += "; claude.ai connectors: `claude.ai`"
			if len(short) > 0 {
				msg += ", " + strings.Join(short, ", ")
			}
			msg += " (name one, or `claude.ai` for all)"
		}
		msg += d.connectHint(r, role, missing[0])
		return connect.NewError(connect.CodeInvalidArgument, errors.New(msg))
	}
	return nil
}

// exclusiveSet returns the set of `claude.mcp_exclusive` server names (excluding always-loaded `claude.mcp_keep`).
func (d *Daemon) exclusiveSet(r store.Reader) (map[string]bool, error) {
	excl, err := d.settingStrings(r, "claude.mcp_exclusive")
	if err != nil {
		return nil, err
	}
	keep, err := d.settingStrings(r, "claude.mcp_keep")
	if err != nil {
		return nil, err
	}
	keepSet := map[string]bool{}
	for _, n := range keep {
		keepSet[n] = true
	}
	out := map[string]bool{}
	for _, n := range excl {
		if !keepSet[n] {
			out[n] = true
		}
	}
	return out, nil
}

// actualLoadedNames are the MCP servers a's launch loads, by name, as each CLI really loads them: Claude's from
// the user's Claude config through the lean policy (`mcpLoad`), an OpenCode agent's from that policy's file plus
// its own config where that loads (under `inherit` the user's global config unless `opencode.lean` isolated the
// launch, and the repo's `opencode.json` in every mode), an agy agent's from the policy plus its global config,
// which loads in every mode because agy has no config isolation. A Claude root that starts with everything holds
// nothing unnamed (ready below), and neither does a root under `claude.lean_roots` off. Named servers are the
// caller's to add; this is the unnamed loading.
func (d *Daemon) actualLoadedNames(r store.Reader, a *v1.Agent, env map[string]string, cache map[string]map[string]any) ([]string, error) {
	if a.Kind == claude.Kind {
		if a.Role == v1.AgentRole_AGENT_ROLE_ROOT && !d.leanForRole(r, a.Role) {
			return nil, nil
		}
		if !d.leanForRole(r, a.Role) {
			known := claude.KnownMCPServersOf(env, a.Repo, a.Peer, cache)
			names := make([]string, 0, len(known))
			for n := range known {
				names = append(names, n)
			}
			slices.Sort(names)
			return names, nil
		}
		_, loaded, _, err := d.mcpLoad(r, a, env, cache)
		return loaded, err
	}
	if !mcpAgentKind(a.Kind) {
		return nil, nil
	}
	mode, loaded, _, err := d.mcpLoad(r, a, env, cache)
	if err != nil {
		return nil, err
	}
	set := map[string]bool{}
	repoDir := a.Worktree
	if repoDir == "" {
		repoDir = a.Repo
	}
	add := func(m map[string]string) {
		for n := range m {
			set[n] = true
		}
	}
	if a.Kind == opencode.Kind {
		// OpenCode merges its config layers per server name, the repo's over the user's: a name the repo's
		// `opencode.json` switches off loads nothing even when the user's config enables it.
		repoDisabled := opencode.RepoDisabledMCPServers(repoDir)
		if mode == claude.MCPInherit {
			if !d.opencodeLeanOn(r) {
				for n := range opencode.UserMCPServers(env) {
					if !repoDisabled[n] {
						set[n] = true
					}
				}
			}
		} else {
			for _, n := range loaded {
				set[n] = true
			}
		}
		for _, n := range loaded {
			if repoDisabled[n] {
				delete(set, n)
			}
		}
		add(opencode.RepoMCPServers(repoDir))
	} else if a.Kind == agy.Kind {
		if mode != claude.MCPInherit {
			// The policy file's servers load beside agy's own configs (it cannot cut the global ones).
			for _, n := range loaded {
				set[n] = true
			}
		} // under `inherit` no file is written: only its global and repo configs load
		add(agy.GlobalMCPServers(env))
		add(agy.RepoMCPServers(repoDir))
	} else if a.Kind == codex.Kind {
		if mode != claude.MCPInherit {
			for _, n := range loaded {
				set[n] = true
			}
		}
		// Codex loads its global config in every launch, and the repo's own `.codex/config.toml` beside
		// the mesh block the launch writes, so both count toward an exclusive lease.
		add(codex.GlobalMCPServers(env))
		add(codex.RepoMCPServers(repoDir))
	} else if a.Kind == cursor.Kind {
		if mode != claude.MCPInherit {
			for _, n := range loaded {
				set[n] = true
			}
		}
		add(cursor.GlobalMCPServers(env))
		add(cursor.RepoMCPServers(repoDir))
	}
	names := make([]string, 0, len(set))
	for n := range set {
		names = append(names, n)
	}
	slices.Sort(names)
	return names, nil
}

// exclusiveHolders maps each currently held exclusive MCP server name to an agent (not skipID) holding it: a live
// one that named it (`mcp`, `mcp_all`), or whose launch loads it unnamed (a server of its repo under `claude.mcp`
// `repo`, everything under `inherit` or with `claude.lean` off; an OpenCode or agy agent's own config counts where
// it loads, see actualLoadedNames), or a stopped one whose recorded browser tabs are not yet cleaned up (its
// baseline in `browsertabs.go` keeps the lease until the cleanup forgets it, so the next holder cannot baseline
// over its leftover tabs). Must be called inside a store transaction when enforcing mutual exclusion.
func (d *Daemon) exclusiveHolders(r store.Reader, skipID string) (map[string]*v1.Agent, error) {
	exclSet, err := d.exclusiveSet(r)
	if err != nil || len(exclSet) == 0 {
		return nil, err
	}
	all, err := r.AllAgents()
	if err != nil {
		return nil, err
	}
	holders := map[string]*v1.Agent{}
	cache := map[string]map[string]any{} // ~/.claude.json, read once for all the agents asked about
	hold := func(n string, a *v1.Agent) {
		// A live holder is the one named, not a stopped agent whose leftover tabs also keep the lease.
		if cur, ok := holders[n]; !ok || !hasProcess(cur) && hasProcess(a) {
			holders[n] = a
		}
	}
	for _, other := range all {
		if other.Id == skipID {
			continue
		}
		for n := range d.browserBaselines(r, other.Id) {
			if exclSet[n] {
				hold(n, other)
			}
		}
		if !hasProcess(other) {
			continue
		}
		if other.McpAll || len(other.McpConnectors) > 0 {
			for n := range exclSet {
				hold(n, other)
			}
		}
		for _, n := range other.Mcp {
			if exclSet[n] {
				hold(n, other)
			}
		}
		if !mcpAgentKind(other.Kind) {
			continue
		}
		// A Claude root that starts with everything (`claude.lean_roots` off, or `claude.lean` off) holds no shared
		// server unnamed, though it does load them (actualLoadedNames): it would lock every worker out of
		// Playwright's browser, and a root rarely drives it. A root that names one (`mcp`, `mcp_all`) still holds
		// it, above.
		env := d.agentEnvR(r, other, "")
		loaded, err := d.actualLoadedNames(r, other, env, cache)
		if err != nil {
			return nil, err
		}
		for _, n := range loaded {
			if exclSet[n] {
				hold(n, other)
			}
		}
	}
	return holders, nil
}

// heldUnnamed maps the exclusive servers a's lean launch would load without a name (its repo's own, under
// `claude.mcp` `repo`) that another live agent holds, to that agent. Servers it names are the lease check's, and
// under `inherit` (or `mcp_all`) nothing is cut, so none are listed.
func (d *Daemon) heldUnnamed(r store.Reader, a *v1.Agent, env map[string]string) (map[string]*v1.Agent, error) {
	if !mcpAgentKind(a.Kind) {
		return nil, nil
	}
	if a.Kind == claude.Kind && !d.leanForRole(r, a.Role) {
		return nil, nil
	}
	mode, loaded, _, err := d.mcpLoad(r, a, env, nil)
	if err != nil || mode == claude.MCPInherit {
		return nil, err
	}
	holders, err := d.exclusiveHolders(r, a.Id)
	if err != nil || len(holders) == 0 {
		return nil, err
	}
	out := map[string]*v1.Agent{}
	for _, n := range loaded {
		if h, ok := holders[n]; ok && !slices.Contains(a.Mcp, n) {
			out[n] = h
		}
	}
	return out, nil
}

// bringBackNote is how an agent gets an exclusive server back once its holder is done. A Claude agent adds it to its
// own session (`mesh tools add`, which reopens it). An OpenCode agent cannot: `mesh tools add` is Claude's, and a
// running agent cannot resume itself (`mesh resume` is for a stopped one), so it asks its parent to stop it and resume
// it with the server named — the parent's call, since it also has to want the restart.
func bringBackNote(a *v1.Agent, server string) string {
	if a.Kind == opencode.Kind || a.Kind == agy.Kind {
		return "once the holder is done, ask your parent to stop you and run `mesh resume " + a.Name + " --mcp " + server + "`"
	}
	return "`mesh tools add " + server + "` once the holder is done"
}

// noteHeldUnnamed tells a launched agent which servers of its repo another agent holds, so stayed out of its MCP
// file (leanLaunch); false when none did.
func (d *Daemon) noteHeldUnnamed(tx *store.Tx, a *v1.Agent) (bool, error) {
	held, err := d.heldUnnamed(tx.Reader, a, d.agentEnvR(tx.Reader, a, ""))
	if err != nil || len(held) == 0 {
		return false, err
	}
	var left []string
	for n, h := range held {
		left = append(left, fmt.Sprintf("%s (held by %s)", n, holderLabelOrElse(h, a.RunId)))
	}
	slices.Sort(left)
	_, err = tellTx(tx, a, "left this repo's exclusive MCP server(s) out of your MCP file: "+strings.Join(left, ", ")+" ("+bringBackNote(a, "<name>")+")")
	return err == nil, err
}

// opencodeLeanOn reports `opencode.lean` (an unreadable setting keeps the default: lean): the launch gets its own
// XDG_CONFIG_HOME, so the user's global OpenCode config (MCP servers, skills, custom providers) does not load.
func (d *Daemon) opencodeLeanOn(r store.Reader) bool {
	v, err := d.Setting(r, "opencode.lean")
	on, ok := v.(bool)
	return err != nil || !ok || on
}

// opencodeConfigDir prepares an OpenCode agent's own XDG_CONFIG_HOME and returns it: `opencode/AGENTS.md` is the
// user's global one (else `~/.claude/CLAUDE.md`), so the rules they give every OpenCode session still reach an agent,
// while their global config (MCP servers, skills, custom providers) does not.
func (d *Daemon) opencodeConfigDir(a *v1.Agent, env map[string]string, seedDeps bool) (string, error) {
	home := env["HOME"]
	dir := filepath.Join(d.paths.Agent(a.Id), "opencode-xdg")
	cfg := filepath.Join(dir, "opencode")
	if err := os.MkdirAll(cfg, 0o700); err != nil {
		return "", err
	}
	if seedDeps {
		d.seedOpenCodeDeps(cfg) // OpenCode 1's plugin package; OpenCode 2 has none
	}
	xdg := env["XDG_CONFIG_HOME"]
	if xdg == "" && home != "" {
		xdg = filepath.Join(home, ".config")
	}
	// Only OpenCode's own config is replaced: every other CLI the agent's shell runs (gh, gcloud, wrangler, netlify,
	// sentry) reads the same XDG_CONFIG_HOME, so their entries are linked in and keep working while `opencode/` is the
	// mesh's. Best effort: an unreadable entry fails no launch.
	if xdg != "" {
		if entries, err := os.ReadDir(xdg); err == nil {
			for _, e := range entries {
				name := e.Name()
				if name == "opencode" {
					continue
				}
				link := filepath.Join(dir, name)
				if _, err := os.Lstat(link); err == nil {
					continue
				}
				_ = os.Symlink(filepath.Join(xdg, name), link)
			}
		}
	}
	var src []string
	if xdg != "" {
		src = append(src, filepath.Join(xdg, "opencode", "AGENTS.md"))
	}
	if home != "" {
		src = append(src, filepath.Join(home, ".claude", "CLAUDE.md"))
	}
	for _, path := range src {
		b, err := os.ReadFile(path)
		if err != nil || len(b) == 0 {
			continue
		}
		// An older install's `private.files` value is not told to any agent: the daemon's block is cut from every copy,
		// and an agent not told of the store loses each line naming one of those paths.
		r := d.store.Read(context.Background())
		holder := d.knowledgeHolder(r, a) && d.hasKnowledgeStore(r)
		if holder {
			d.markTold(r, a) // the copy keeps the user's own lines that name a private file
		}
		if t := d.withoutPrivate(string(b), d.privateFiles(r), holder); strings.TrimSpace(t) != "" {
			b = []byte(t)
		} else {
			continue
		}
		return dir, fsutil.WriteAtomic(filepath.Join(cfg, "AGENTS.md"), b, 0o600)
	}
	return dir, nil
}

// leanSetting reads `claude.lean` (an unreadable setting keeps the default: lean).
func (d *Daemon) leanSetting(r store.Reader) bool {
	if v, err := d.Setting(r, "claude.lean"); err == nil {
		if on, ok := v.(bool); ok {
			return on
		}
	}
	return true
}

// checkMCPLease refuses when any requested server in names is an exclusive MCP server currently held by another live agent.
func (d *Daemon) checkMCPLease(r store.Reader, names []string, skipID string, viewer *v1.Actor) error {
	if len(names) == 0 {
		return nil
	}
	holders, err := d.exclusiveHolders(r, skipID)
	if err != nil || len(holders) == 0 {
		return err
	}
	for _, n := range dedupe(names) {
		if holder, ok := holders[n]; ok {
			if label := holderLabel(holder, viewerRun(viewer)); label != "" {
				if holder.Kind == agy.Kind && hasProcess(holder) && !slices.Contains(holder.Mcp, n) && !everyServer(holder.McpAll, holder.McpConnectors) {
					return failedPrecondition("%s is one shared server, so one agent at a time holds it: %s does (its global agy config loads it in every launch, unnamed; `mesh retire %s` once it is done, or run without %s)",
						n, label, holder.Name, n)
				}
				return failedPrecondition("%s is one shared server, so one agent at a time holds it: %s does (`mesh retire %s` once it is done, or run without %s)",
					n, label, holder.Name, n)
			}
			return failedPrecondition("%s is one shared server, so one agent at a time holds it, and one of another run does (ask your parent, or run without %s)", n, n)
		}
	}
	return nil
}

// dropHeldExclusiveMCP drops any exclusive MCP server (or `mcp_all`) carried over on an implicit resume when another
// live agent now holds it, returning a short explanatory note if anything was dropped.
func (d *Daemon) dropHeldExclusiveMCP(r store.Reader, a *v1.Agent) (string, bool, error) {
	holders, err := d.exclusiveHolders(r, a.Id)
	if err != nil || len(holders) == 0 {
		return "", false, err
	}
	// A server it loads unnamed (its repo's own) leaves its MCP file at launch (leanLaunch): say so.
	unnamed, err := d.heldUnnamed(r, a, d.agentEnvR(r, a, ""))
	if err != nil {
		return "", false, err
	}
	var left []string
	for n, h := range unnamed {
		left = append(left, fmt.Sprintf("%s (held by %s)", n, holderLabelOrElse(h, a.RunId)))
	}
	slices.Sort(left)
	leftNote := ""
	if len(left) > 0 {
		leftNote = "left this repo's exclusive MCP server(s) out of its MCP file: " + strings.Join(left, ", ") + " (" + bringBackNote(a, "<name>") + ")"
	}
	if len(a.Mcp) == 0 && !everyServer(a.McpAll, a.McpConnectors) {
		return leftNote, leftNote != "", nil
	}
	var kept []string
	var dropped []string
	for _, n := range a.Mcp {
		if h, ok := holders[n]; ok {
			dropped = append(dropped, fmt.Sprintf("%s (held by %s)", n, holderLabelOrElse(h, a.RunId)))
			continue
		}
		kept = append(kept, n)
	}
	droppedAll := everyServer(a.McpAll, a.McpConnectors)
	back := "claude.ai"
	if len(a.McpConnectors) > 0 && !a.McpAll {
		back = `"` + strings.Join(connectorShorts(a.McpConnectors), `" "`) + `"` // quoted: a short name may hold a space
	}
	if droppedAll {
		a.McpAll = false
		a.McpConnectors = nil
	}
	if len(dropped) == 0 && !droppedAll {
		return leftNote, leftNote != "", nil
	}
	a.Mcp = kept
	var held []string
	for n, h := range holders {
		held = append(held, fmt.Sprintf("%s by %s", n, holderLabelOrElse(h, a.RunId)))
	}
	slices.Sort(held)
	if len(dropped) == 0 {
		return withNote(fmt.Sprintf("dropped the claude.ai connector launch on resume (exclusive servers held: %s; get it back with `mesh tools add %s` once the holder is done)", strings.Join(held, ", "), back), leftNote), true, nil
	}
	note := "dropped exclusive MCP server(s) on resume: " + strings.Join(dropped, ", ")
	if droppedAll {
		note += fmt.Sprintf("; and the claude.ai connector launch (exclusive servers held: %s; get it back with `mesh tools add %s` once the holder is done)", strings.Join(held, ", "), back)
	}
	return withNote(note, leftNote), true, nil
}

// connectorShorts are connector full names by their short names (`Gmail`).
func connectorShorts(full []string) []string {
	out := make([]string, 0, len(full))
	for _, n := range full {
		out = append(out, claude.ConnectorShort(n))
	}
	return out
}

func withNote(note, more string) string {
	if more == "" {
		return note
	}
	if note == "" {
		return more
	}
	return note + "; and " + more
}

// viewerRun is the run an actor may see agents of: its own when it is an agent, any (empty) for a user or device.
func viewerRun(actor *v1.Actor) string {
	if actor != nil && IsAgent(actor.Class) {
		return actor.RunId
	}
	return ""
}

// holderLabel names the agent holding a server for someone who may see agents of run viewer (empty: any): the
// name and run within that run, else "" (an agent of another run is not named to a worker).
func holderLabel(h *v1.Agent, viewer string) string {
	if viewer != "" && h.RunId != viewer {
		return ""
	}
	if viewer != "" {
		return h.Name
	}
	return fmt.Sprintf("%s (run %s)", h.Name, h.RunId)
}

func holderLabelOrElse(h *v1.Agent, viewer string) string {
	if l := holderLabel(h, viewer); l != "" {
		return l
	}
	return "an agent of another run"
}

// dedupe drops repeats, keeping the first of each in order.
func dedupe(xs []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(xs))
	for _, x := range xs {
		if !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	return out
}
