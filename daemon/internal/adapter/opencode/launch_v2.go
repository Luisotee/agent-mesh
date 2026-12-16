package opencode

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"path/filepath"
	"sort"
	"strings"

	"connectrpc.com/connect"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
	agentmeshv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter"
)

// The V2 launch (OpenCode 2.x), what differs from V1 (`PlanLaunch`), each checked live on 2.4.4 in an isolated prefix:
//
//   - The TUI has no `--agent` and no `-m`. A new session takes `default_agent` and `model` from the config; a resumed
//     one keeps the agent and model it stored, so the mesh plugin switches it at start (`AGENT_MESH_OC_*`).
//   - `OPENCODE_PERMISSION` is gone: the permissions are the config's ordered `permissions` array of {action,
//     resource, effect}, the last match wins as in V1, and the shell tool's action is `shell` (V1's `bash`).
//   - A deny of `*` for an action that is the last match for it removes the tool from the model's list (V1's
//     `tools: {name: false}`), so the lean `deny_tools` become such rules, last.
//   - The TUI and its server are one process tree under `--standalone` (a private server on a port of its own), so the
//     per-launch `OPENCODE_CONFIG_CONTENT` applies to this agent alone (the shared background service would give every
//     agent one config).
//   - Plugins are directories (`plugins: [dir]`, a file is skipped) whose default export is `{id, setup(ctx)}`; V1
//     plugins do not run (`share/opencode/v2`).
//   - Config keys: `agents` (not `agent`), `skills` as a list of folders, `mcp.servers`, `providers`, `plugins`.

// v2Dir is a V2 plugin's folder as a file URL (the share's path is percent-encoded the way V1's plugin URLs are).
func v2PluginURL(share, name string) string {
	return fileURL(filepath.Join(share, "opencode", "v2", name))
}

// fileURL is the file: URL of an absolute path: file:///home/x, and on Windows file:///C:/x (a drive path has no
// leading slash, which the URL's path needs, or the drive would read as the host).
func fileURL(abs string) string {
	p := filepath.ToSlash(abs)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return (&url.URL{Scheme: "file", Path: p}).String()
}

type permRule struct {
	Action   string `json:"action"`
	Resource string `json:"resource"`
	Effect   string `json:"effect"`
}

// v2Action is V1's permission (and tool) name in V2.
func v2Action(v1 string) string {
	switch v1 {
	case "bash":
		return "shell"
	case "task":
		return "subagent"
	case "write", "multiedit", "patch":
		return "edit"
	}
	return v1
}

// orderedPairs reads a JSON object's members in the order they are written (the order a permission pattern list is
// evaluated in).
func orderedPairs(raw []byte) ([]orderedKV, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return nil, fmt.Errorf("not an object")
	}
	var out []orderedKV
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return nil, err
		}
		var v string
		if err := dec.Decode(&v); err != nil {
			return nil, err
		}
		out = append(out, orderedKV{key: kt.(string), val: v})
	}
	return out, nil
}

// rulesFromV1 turns a V1 `permission` map into V2 rules: a string is one rule for every resource; an ordered JSON
// object (`json.RawMessage`) keeps its order; a plain map has no order, so its keys are sorted, which only matters
// between a deny and an allow of overlapping patterns, and those the mesh writes ordered. Actions go in sorted order.
func rulesFromV1(perm map[string]any) ([]permRule, error) {
	actions := make([]string, 0, len(perm))
	for k := range perm {
		actions = append(actions, k)
	}
	sort.Strings(actions)
	var rules []permRule
	for _, act := range actions {
		name := v2Action(act)
		switch v := perm[act].(type) {
		case string:
			rules = append(rules, permRule{name, "*", v})
		case json.RawMessage:
			pairs, err := orderedPairs(v)
			if err != nil {
				return nil, fmt.Errorf("permission %s: %w", act, err)
			}
			for _, p := range pairs {
				rules = append(rules, permRule{name, p.key, p.val})
			}
		case map[string]string:
			keys := make([]string, 0, len(v))
			for k := range v {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				rules = append(rules, permRule{name, k, v[k]})
			}
		default:
			return nil, fmt.Errorf("permission %s: unsupported value %T", act, perm[act])
		}
	}
	return rules, nil
}

// v2ModelRef is a model and its variant (the effort) in the config's object form.
func v2ModelRef(model, variant string) any {
	provider, id, ok := strings.Cut(model, "/")
	if !ok {
		return model
	}
	ref := map[string]any{"providerID": provider, "model": id}
	if variant != "" {
		ref["variant"] = variant
	}
	return ref
}

// v2MCPServers translates the daemon's MCP file into V2's `mcp.servers` (the entries the V1 translation makes, without
// V1's `enabled`, which V2's schema refuses).
func v2MCPServers(path string, env map[string]string) (map[string]any, error) {
	servers, err := mcpServers(path, env)
	if err != nil {
		return nil, err
	}
	stripEnabled(servers)
	return servers, nil
}

// stripEnabled drops V1's `enabled` key, which V2's schema refuses.
func stripEnabled(servers map[string]any) {
	for _, s := range servers {
		if m, ok := s.(map[string]any); ok {
			delete(m, "enabled")
		}
	}
}

// addedV2MCPServers parses the daemon's `added_mcp_servers` (such as the `browse` server for `--chrome`) into V2's
// `mcp.servers`. They join after the lean file's servers, and apply with or without one.
func addedV2MCPServers(added []byte, env map[string]string) (map[string]any, error) {
	if len(added) == 0 {
		return nil, nil
	}
	servers, err := addedMCPServers(added, env)
	if err != nil {
		return nil, err
	}
	stripEnabled(servers)
	return servers, nil
}

func (a *Adapter) planLaunchV2(ctx context.Context, m *adapterv1.PlanLaunchRequest, bin string, env map[string]string, model, effort, agentName, accountKey string, local *localModel) (*connect.Response[adapterv1.PlanLaunchResponse], error) {
	zenFree, err := a.accountZenFree(ctx, bin, env, model, accountKey)
	if err != nil {
		return nil, err
	}
	refModel := boundModelRef(model, accountKey, zenFree)
	variant := ""
	var offered map[string]any
	if local != nil {
		// Not in the listing: its efforts are the pin's.
		offered = local.variants()
		if _, has := offered[effort]; has && effort != "" {
			variant = effort
		}
	} else if model != "" && effort != "" {
		if listing, err := a.listModels(ctx, bin, env); err == nil {
			if info, ok := listing[model]; ok {
				offered = info.Variants
				if _, has := info.Variants[effort]; has {
					variant = effort
				}
			}
		}
	}
	agentCfg := map[string]any{"mode": "primary"}
	cfg := map[string]any{"default_agent": agentName}
	if model != "" {
		agentCfg["model"] = v2ModelRef(refModel, variant)
		ref := refModel
		if variant != "" {
			ref += "#" + variant
		}
		cfg["model"] = ref
	}
	cfg["agents"] = map[string]any{agentName: agentCfg}

	perm, err := a.externalPermission(env, m.Cwd, m.Repo, !adapter.Fenced(m.Role))
	if err != nil {
		return nil, err
	}
	share := env["AGENT_MESH_SHARE"]
	if filepath.IsAbs(share) {
		paths := []string{filepath.ToSlash(filepath.Join(share, "skills"))}
		if m.Role == agentmeshv1.AgentRole_AGENT_ROLE_ROOT {
			paths = append(paths, filepath.ToSlash(RootSkillsDir(share)))
		}
		cfg["skills"] = paths
	}
	var denyLast []permRule
	if m.Lean != nil {
		if len(m.Lean.HiddenSkills) > 0 {
			skill := map[string]string{}
			if have, ok := perm["skill"].(map[string]string); ok {
				for id, v := range have {
					skill[id] = v
				}
			}
			for _, id := range m.Lean.HiddenSkills {
				skill[id] = "deny"
			}
			perm["skill"] = skill
		}
		for _, name := range m.Lean.DenyTools {
			if name == "question" && m.Role == agentmeshv1.AgentRole_AGENT_ROLE_ROOT {
				continue
			}
			if name == "todowrite" {
				continue // V2 has no such tool
			}
			denyLast = append(denyLast, permRule{v2Action(name), "*", "deny"})
		}
		if m.Lean.Lean {
			cfg["experimental"] = map[string]any{"image_generate": false, "video_generate": false}
		}
	}
	servers := map[string]any{}
	if m.Lean != nil && m.Lean.McpConfigPath != "" {
		var err error
		servers, err = v2MCPServers(m.Lean.McpConfigPath, env)
		if err != nil {
			return nil, err
		}
	}
	// The daemon's added servers (the `browse` server for `--chrome`): joined after the lean file's, with or
	// without one (`inherit` has none).
	if len(m.AddedMcpServers) > 0 {
		added, err := addedV2MCPServers(m.AddedMcpServers, env)
		if err != nil {
			return nil, err
		}
		for name, entry := range added {
			servers[name] = entry
		}
	}
	if len(servers) > 0 {
		cfg["mcp"] = map[string]any{"servers": servers}
	}

	// Rules, last match wins: the base (outside the worktree, the share's edits, skills), then a read-only or planning
	// role's own, then the secret paths (a deny no allow may follow), then the tools left off.
	rules, err := rulesFromV1(perm)
	if err != nil {
		return nil, err
	}
	if adapter.ReadOnly(m.Role) || m.DenyEdits {
		raw, err := PermissionJSON(m.Cwd, m.Repo, env["AGENT_MESH_RUN_DIR"], !adapter.ReadOnly(m.Role))
		if err != nil {
			return nil, err
		}
		var byAction map[string]json.RawMessage
		if err := json.Unmarshal([]byte(raw), &byAction); err != nil {
			return nil, err
		}
		ro := make(map[string]any, len(byAction))
		for k, v := range byAction {
			ro[k] = v
		}
		roRules, err := rulesFromV1(ro)
		if err != nil {
			return nil, err
		}
		rules = append(rules, roRules...)
	}
	secrets := map[string]any{}
	denySecretPaths(secrets, m.Cwd, env)
	if m.Role == agentmeshv1.AgentRole_AGENT_ROLE_ROOT {
		denyReadPaths(secrets, m.Cwd, procedureReadPaths(share)...)
	}
	secretRules, err := rulesFromV1(secrets)
	if err != nil {
		return nil, err
	}
	rules = append(rules, secretRules...)
	rules = append(rules, denyLast...)
	cfg["permissions"] = rules

	// The first web search asks which provider to use (a `forms.ask` dialog nobody in a mesh answers), unless the
	// config names one: `random` picks an available provider and fails over on its limits. A user's own `websearch`
	// (a provider, or `false` to turn the tool off) loads from their config or the project's and is left alone, since
	// OPENCODE_CONFIG_CONTENT comes in above both.
	cfgFiles := a.userMCPFiles(env)
	if !adapter.Fenced(m.Role) {
		cfgFiles = append(cfgFiles, repoMCPFiles(m.Cwd)...)
	}
	if !websearchConfigured(cfgFiles) {
		cfg["websearch"] = map[string]any{"provider": "random"}
	}

	if filepath.IsAbs(share) && !m.Standalone {
		plugins := []string{v2PluginURL(share, "mesh"), v2PluginURL(share, "kill-guard"), v2PluginURL(share, "guidance")}
		if adapter.ReadOnly(m.Role) || m.DenyEdits {
			plugins = append(plugins, v2PluginURL(share, "readonly-guard"))
		} else {
			plugins = append(plugins, v2PluginURL(share, "edit-guard"))
		}
		cfg["plugins"] = plugins
	}
	if m.Lean.GetLean() {
		if agents, ok := cfg["agents"].(map[string]any); ok {
			agents["title"] = map[string]any{"disabled": true}
		}
	}
	if m.CompactAt > 0 {
		// The daemon sets it for a Go model (`opencode.compact_at`) and for a free one in its trial (`mesh trials`).
		if provider, id, ok := strings.Cut(model, "/"); ok && (provider == "opencode-go" || provider == "opencode") {
			// Go's models are 1M; a free model's size is only what the listing says (none: no override, OpenCode's own).
			ctxLimit, outLimit, listed := 1000000, 32000, false
			if listing, lerr := a.listModels(ctx, bin, env); lerr == nil {
				if info, ok := listing[model]; ok {
					if info.Limit.Context > 0 {
						ctxLimit, listed = info.Limit.Context, true
					}
					if info.Limit.Output > 0 {
						outLimit = info.Limit.Output
					}
				}
			}
			if provider != "opencode" || listed {
				entryProvider := provider
				if accountKey != "" && provider == "opencode-go" {
					entryProvider = accountProviderAlias
				}
				if accountKey != "" && provider == "opencode" && zenFree {
					entryProvider = zenAccountProviderAlias
				}
				cfg["providers"] = map[string]any{entryProvider: map[string]any{"models": map[string]any{
					id: map[string]any{"limit": map[string]any{"context": ctxLimit, "input": int(m.CompactAt) + 20000, "output": outLimit}},
				}}}
			}
		}
	}
	if local != nil {
		addLocalProvider(cfg, model, local, true)
	}
	if accountKey != "" && (strings.HasPrefix(model, "opencode-go/") || zenFree) {
		a.addAccountProvider(ctx, bin, env, cfg, accountKey, model, true)
		// The alias would carry the console login's workspace header: the plugin takes it off, in a standalone launch
		// too, which loads no other. Without the plugin the account's requests are refused, so no launch leaves it out.
		if !filepath.IsAbs(share) {
			return nil, fmt.Errorf("an added account's OpenCode launch needs the share folder's absolute path, got %q", share)
		}
		plugins, _ := cfg["plugins"].([]string)
		cfg["plugins"] = append(plugins, v2PluginURL(share, "account-key"))
	}
	// Every name a resumed session may carry (each effort level, plan and exec) is defined beside the launch
	// name, so its stored name resolves in this process even before the plugin switches it (`agentAliasLevels`).
	if agents, ok := cfg["agents"].(map[string]any); ok {
		for _, level := range agentAliasLevels(offered, effort) {
			v := ""
			if _, has := offered[level]; has {
				v = level
			}
			for _, name := range []string{AgentName(model, level), PlanAgentName(model, level)} {
				if _, exists := agents[name]; exists {
					continue
				}
				alias := map[string]any{"mode": "primary"}
				if model != "" {
					alias["model"] = v2ModelRef(refModel, v)
				}
				agents[name] = alias
			}
		}
	}
	cfgBytes, err := json.Marshal(cfg)
	if err != nil {
		return nil, err
	}
	env["OPENCODE_CONFIG_CONTENT"] = string(cfgBytes)
	env["OPENCODE_DISABLE_AUTOUPDATE"] = "1"
	// What the mesh plugin applies to a resumed session, which keeps the agent and model it stored (the config's
	// `default_agent` and `model` are for a new session), and where the daemon's commands to it are read.
	env["AGENT_MESH_OC_AGENT"] = agentName
	env["AGENT_MESH_OC_MODEL"] = refModel
	env["AGENT_MESH_OC_VARIANT"] = variant
	env["AGENT_MESH_OC_SESSION"] = m.ResumeSessionId

	argv := []string{bin, "--standalone"}
	if m.Standalone {
		if m.ResumeSessionId == "" {
			return nil, fmt.Errorf("standalone launch requires resume_session_id")
		}
		argv = append(argv, "-s", m.ResumeSessionId)
		argv = append(argv, m.ExtraArgs...)
		return connect.NewResponse(&adapterv1.PlanLaunchResponse{Argv: argv, Env: env}), nil
	}
	if adapter.Fenced(m.Role) {
		// A PR head nobody trusted: its `opencode.json` and `.opencode/` can name a plugin, an MCP server or a command that
		// runs code (the daemon blanks the files, `readOnlyFiles`, and quarantines `.opencode/`; these two variables are
		// V2's own switches for the project's config and the `.claude` skills it reads).
		env["OPENCODE_DISABLE_PROJECT_CONFIG"] = "1"
		env["OPENCODE_CONFIG_PROJECT_DISABLE"] = "1"
		env["OPENCODE_DISABLE_CLAUDE_CODE_SKILLS"] = "1"
	}
	if m.DenyEdits && !adapter.Fenced(m.Role) && filepath.IsAbs(m.Repo) {
		env["AGENT_MESH_READ_DIRS"] = filepath.Clean(m.Repo)
	}
	if m.ResumeSessionId != "" {
		argv = append(argv, "-s", m.ResumeSessionId)
	}
	if m.SkipPermissions {
		argv = append(argv, "--auto")
	}
	argv = append(argv, m.ExtraArgs...)
	return connect.NewResponse(&adapterv1.PlanLaunchResponse{Argv: argv, Env: env, WorktreeFiles: readOnlyFiles(m)}), nil
}
