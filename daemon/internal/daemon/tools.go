package daemon

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/agy"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/codex"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/cursor"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/ids"
	"github.com/Luisotee/agent-mesh/daemon/internal/repoarg"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

var claudeAIConnectorRE = regexp.MustCompile(`(?i)^claude[._ ]ai\b`)

// barredSelfTools reports whether a itself (actor is a) is kept from the user's MCP servers: a fenced or
// read-only role (a reviewer on an untrusted PR head, an asker on a third-party repo), a peer asker, or a
// guest-barred agent. Such a session must not attach a cut user MCP server to itself (`mesh tools add` runs
// from its own terminal, prompt-injectable like any shell command), nor enumerate the cut servers: only a
// trusted parent or device grants servers to it, at launch or resume.
func (d *Daemon) barredSelfTools(r store.Reader, actor *v1.Actor, a *v1.Agent) bool {
	if !IsAgent(actor.Class) || actor.Id != a.Id {
		return false
	}
	return adapter.Fenced(a.Role) || adapter.ReadOnly(a.Role) || a.Peer || d.guestBarred(r, a)
}

func barredSelfToolsMsg(a *v1.Agent) error {
	return denied("%s is a %s session: it cannot attach MCP servers to itself; its parent grants them at launch or resume", a.Name, a.Kind)
}

// canAccessTools reports whether actor may inspect (when write is false) or modify (when write is true) a's lean tools.
func canAccessTools(actor *v1.Actor, a *v1.Agent, write bool) error {
	if !IsAgent(actor.Class) {
		return nil
	}
	if a.Id == actor.Id {
		return nil
	}
	if write {
		if actor.Class == v1.ActorClass_ACTOR_CLASS_ROOT && a.ParentId == actor.Id {
			return nil
		}
		return denied("%s may only add tools to itself (or a root to its children)", actor.Name)
	}
	if actor.RunId != "" && a.RunId != actor.RunId {
		return denied("cannot inspect agent %s from another run", a.Name)
	}
	return nil
}

func (d *Daemon) resolveTargetAgent(r store.Reader, actor *v1.Actor, ref string) (*v1.Agent, error) {
	if strings.TrimSpace(ref) == "" {
		if !IsAgent(actor.Class) {
			return nil, invalid("name an agent (--agent)")
		}
		return d.getAgent(r, actor.Id)
	}
	return d.FindAgent(r, actor, ref)
}

func (d *Daemon) leanCut(ctx context.Context, r store.Reader, a *v1.Agent, env map[string]string) (*v1.ListToolsResponse, error) {
	if !d.leanForRole(r, a.Role) {
		// No McpMode: the CLI's message for this shape names claude.lean, and a non-Claude session's (which
		// always carries its mode) names its MCP mode instead.
		return &v1.ListToolsResponse{Lean: false}, nil
	}
	root := a.Role == v1.AgentRole_AGENT_ROLE_ROOT
	deny, hidden, workerHidden, pluginsRaw, err := d.leanClaudeLists(r, a)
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
	toolsCut := dedupe(filterAdded(deny, a.AddedTools, false))
	skillsCut := dedupe(filterAdded(skills, a.AddedTools, true))
	var pluginNames []string
	for _, p := range claude.LeanPlugins(env, filterAddedPlugins(pluginsRaw, a.AddedTools)) {
		pluginNames = append(pluginNames, strings.SplitN(p, "@", 2)[0])
	}
	pluginNames = dedupe(pluginNames)
	slices.Sort(toolsCut)
	slices.Sort(skillsCut)
	slices.Sort(pluginNames)

	claudeaiSkills := ""
	if keepSkills != true && !slices.Contains(a.AddedTools, claude.ClaudeAISkills) {
		claudeaiSkills = claude.ClaudeAISkills
	}

	mode, mcpLoaded, mcpCut, err := d.mcpLoad(r, a, env)
	if err != nil {
		return nil, err
	}

	connectors := ""
	var connectorInfo []*v1.ConnectorInfo
	// A connector is addable unless every one of them already loads: under `claude.mcp` `inherit` or `mcp_all`.
	// A launch that named one loads it and denies the rest, so the others are still offered.
	if !a.McpAll && (mode != claude.MCPInherit || len(a.McpConnectors) > 0) {
		on := map[string]bool{}
		for _, c := range a.McpConnectors {
			on[strings.ToLower(claude.ConnectorShort(c))] = true
		}
		aboutV, err := d.Setting(r, "claude.mcp_about")
		if err != nil {
			return nil, err
		}
		custom, _ := aboutV.(map[string]any)
		replaced := d.replacedConnectors(r)
		for _, n := range claude.ConnectorNames(env) {
			if on[strings.ToLower(claude.ConnectorShort(n))] {
				continue // it is already on
			}
			if byUser := auth.ActorFrom(ctx); (byUser == nil || IsAgent(byUser.Class)) && slices.ContainsFunc(replaced, func(o string) bool { return sameConnector(o, n) }) {
				continue // the user's connected service takes its place, and only they give it back
			}
			connectorInfo = append(connectorInfo, &v1.ConnectorInfo{Name: n, About: claude.ConnectorAbout(n, custom)})
		}
		if len(connectorInfo) > 0 {
			connectors = claude.ClaudeAIConnectors
		}
	}

	added := append([]string{}, a.AddedTools...)
	added = append(added, a.Mcp...)
	if a.McpAll {
		added = append(added, claude.ClaudeAIConnectors)
	}
	if !a.McpAll {
		added = append(added, connectorShorts(a.McpConnectors)...)
	}
	added = dedupe(added)
	slices.Sort(added)

	return &v1.ListToolsResponse{
		Lean:               true,
		Tools:              toolsCut,
		Skills:             skillsCut,
		Plugins:            pluginNames,
		ClaudeaiSkills:     claudeaiSkills,
		McpMode:            mode,
		McpLoaded:          mcpLoaded,
		McpCut:             mcpCut,
		ClaudeaiConnectors: connectors,
		Connectors:         connectorInfo,
		Added:              added,
	}, nil
}

// mcpLoad is the MCP side of a lean launch: the mode it runs in (`inherit` with `mcp_all` or a named connector,
// else `repo` or `none`) and which of the user's servers it loads and cuts, sorted.
func (d *Daemon) mcpLoad(r store.Reader, a *v1.Agent, env map[string]string) (mode string, loaded, cut []string, err error) {
	mode, err = d.settingString(r, "claude.mcp")
	if err != nil {
		return "", nil, nil, err
	}
	if everyServer(a.McpAll, a.McpConnectors) {
		mode = claude.MCPInherit
	} else if mode != claude.MCPNone && mode != claude.MCPInherit {
		mode = claude.MCPRepo
	}
	known := claude.KnownMCPServersOf(env, a.Repo, a.Peer)
	if mode == claude.MCPInherit {
		for n := range known {
			loaded = append(loaded, n)
		}
	} else {
		keep, err := d.settingStrings(r, "claude.mcp_keep")
		if err != nil {
			return "", nil, nil, err
		}
		want := map[string]bool{}
		if mode == claude.MCPRepo {
			for n, s := range known {
				if s.Scope != "user" {
					want[n] = true
				}
			}
		}
		for _, n := range append(append([]string{}, keep...), a.Mcp...) {
			if _, ok := known[n]; ok {
				want[n] = true
			}
		}
		for n := range known {
			if want[n] {
				loaded = append(loaded, n)
			} else {
				cut = append(cut, n)
			}
		}
	}
	// The synthetic `browse` server needs no user entry: it is loaded when this launch asked for the user's
	// browser, and cut (addable with `mesh tools add browse`) when the binary resolves but this launch lacks it.
	// A user entry named `browse` already took its place above.
	if _, isKnown := known[browserServer]; !isKnown && mcpAgentKind(a.Kind) && !adapter.Fenced(a.Role) {
		if _, ok := d.browseEntry(r, env); ok {
			if browserWanted(a.Kind, a.Role, a.LaunchArgs, a.Mcp, a.Model) {
				loaded = append(loaded, browserServer)
			} else {
				cut = append(cut, browserServer)
			}
		}
	}
	slices.Sort(loaded)
	slices.Sort(cut)
	return mode, loaded, cut, nil
}

func connectorNames(cut *v1.ListToolsResponse) []string {
	out := make([]string, 0, len(cut.Connectors))
	for _, c := range cut.Connectors {
		out = append(out, c.Name)
	}
	return out
}

// connectorList names the cut connectors by their short names, or `claude.ai` when this machine knows none.
func connectorList(cut *v1.ListToolsResponse) string {
	var xs []string
	for _, c := range cut.Connectors {
		xs = append(xs, claude.ConnectorShort(c.Name))
	}
	if len(xs) == 0 {
		return "`" + claude.ClaudeAIConnectors + "`"
	}
	return strings.Join(xs, ", ")
}

// connectorsNote is what adding `claude.ai` says plainly: Claude Code loads them together, with the user's whole
// MCP config.
const connectorsNote = "claude.ai connectors load together (Claude Code has no per-connector switch here): all of them and all of the user's MCP servers are on now, which costs context"

// connectorNote is what adding one connector says: it loads alone (the others are denied), but Claude Code has no
// per-connector flag, so the user's whole MCP config loads beside it.
const connectorNote = "a claude.ai connector has no flag of its own: the user's whole MCP config loads beside it, and every other connector is denied, which costs context"

// toolsAddedWhy is the `Why` of the reopen `mesh tools add` requests.
const toolsAddedWhy = "tools added"

func resolveAddition(cut *v1.ListToolsResponse, name string) (kind string, canonical string, err error) {
	if slices.Contains(cut.Tools, name) {
		return "tool", name, nil
	}
	if slices.Contains(cut.Skills, name) {
		return "skill", name, nil
	}
	if bare := strings.SplitN(name, "@", 2)[0]; slices.Contains(cut.Plugins, bare) {
		return "plugin", bare, nil
	}
	if cut.ClaudeaiSkills != "" && name == cut.ClaudeaiSkills {
		return "claudeai", cut.ClaudeaiSkills, nil
	}
	if slices.Contains(cut.McpCut, name) {
		return "mcp", name, nil
	}
	if cut.ClaudeaiConnectors != "" {
		// `claude.ai` names the group; one connector's name enables only it.
		if claude.IsConnectorGroup(name) {
			return "connectors", cut.ClaudeaiConnectors, nil
		}
		if full, ok := claude.MatchConnector(connectorNames(cut), name); ok {
			return "connector", full, nil
		}
		if claudeAIConnectorRE.MatchString(name) {
			return "connector", name, nil
		}
	}
	var sections []string
	addSec := func(label string, xs []string) {
		if len(xs) > 0 {
			sections = append(sections, label+": "+strings.Join(xs, ", "))
		}
	}
	addSec("tools", cut.Tools)
	addSec("skills", cut.Skills)
	addSec("plugins", cut.Plugins)
	addSec("mcp_cut", cut.McpCut)
	summary := strings.Join(sections, "; ")
	if summary == "" {
		summary = "nothing is cut"
	}
	if cut.ClaudeaiConnectors != "" {
		summary += "; claude.ai connectors: " + connectorList(cut) + " (name one, or `claude.ai` for all)"
	}
	if cut.ClaudeaiSkills != "" {
		summary += "; " + cut.ClaudeaiSkills
	}
	return "", "", invalid("%s is not something this session runs without (%s)", name, summary)
}

// mcpTrimKind reports whether a kind's launch takes the mesh's MCP policy (the servers it loads and cuts
// are written into its launch config): agy, OpenCode, Codex and Cursor. Their tool/skill lists have no
// per-agent cut, but their MCP cut is the same policy as a lean Claude session's.
func mcpTrimKind(kind string) bool {
	return kind == agy.Kind || kind == opencode.Kind || kind == codex.Kind || kind == cursor.Kind
}

// ownMCPServers are the servers of a Codex or Cursor agent's own global and repo configs; another CLI's are not known.
func ownMCPServers(a *v1.Agent, env map[string]string) []string {
	repoDir := orDefault(a.Worktree, a.Repo)
	var from []map[string]string
	switch a.Kind {
	case codex.Kind:
		from = []map[string]string{codex.GlobalMCPServers(env), codex.RepoMCPServers(repoDir)}
	case cursor.Kind:
		from = []map[string]string{cursor.GlobalMCPServers(env), cursor.RepoMCPServers(repoDir)}
	}
	var own []string
	for _, m := range from {
		for n := range m {
			own = append(own, n)
		}
	}
	return own
}

// mcpToolsResponse is `mesh tools` for a non-Claude session: no lean tool list, but the MCP servers its
// launch loaded and cut, and what was added back.
func (d *Daemon) mcpToolsResponse(r store.Reader, a *v1.Agent) (*v1.ListToolsResponse, error) {
	mode, loaded, cut, err := d.mcpLoad(r, a, d.agentEnvR(r, a, ""))
	if err != nil {
		return nil, err
	}
	// Under `inherit` a Codex/Cursor launch writes no policy file and reads only its own global/repo configs,
	// so the listing names those servers as loaded (the policy list alone would claim Claude's servers load).
	if mode == claude.MCPInherit {
		if own := ownMCPServers(a, d.agentEnvR(r, a, "")); len(own) > 0 {
			loaded = dedupe(append(loaded, own...))
		}
	}
	added := dedupe(append(append([]string{}, a.AddedTools...), a.Mcp...))
	slices.Sort(added)
	return &v1.ListToolsResponse{Lean: false, McpMode: mode, McpLoaded: loaded, McpCut: cut, Added: added}, nil
}

// ListTools lists what a lean Claude session runs without and what it added back; for an agy, OpenCode,
// Codex or Cursor session, the MCP servers its launch loaded and cut.
func (d *Daemon) ListTools(ctx context.Context, req *connect.Request[v1.ListToolsRequest]) (*connect.Response[v1.ListToolsResponse], error) {
	actor := auth.ActorFrom(ctx)
	r := d.store.Read(ctx)
	a, err := d.resolveTargetAgent(r, actor, req.Msg.Agent)
	if err != nil {
		return nil, err
	}
	if err := canAccessTools(actor, a, false); err != nil {
		return nil, err
	}
	// The user's connected services, which every CLI uses the same way (connectors.go).
	var services, addable []string
	if d.connectorHolder(r, a) {
		for _, c := range d.servicesFor(r, a) {
			if connectorGranted(a, c.Service) {
				services = append(services, c.Service)
			} else if a.Role != v1.AgentRole_AGENT_ROLE_RESEARCHER || actor.Id != a.Id {
				addable = append(addable, c.Service)
			}
		}
	}
	if a.Kind != claude.Kind {
		out := &v1.ListToolsResponse{McpMode: claude.MCPNone} // a CLI that takes no MCP servers from the mesh
		if mcpTrimKind(a.Kind) {
			if out, err = d.mcpToolsResponse(r, a); err != nil {
				return nil, err
			}
			if d.barredSelfTools(r, actor, a) {
				out.McpCut = nil // a fenced/guest session does not enumerate the user's cut servers
			}
		} else if len(services)+len(addable) == 0 {
			return nil, notLeanKind(a)
		}
		out.Services, out.ServicesAddable = services, addable
		return connect.NewResponse(out), nil
	}
	out, err := d.leanCut(ctx, r, a, d.agentEnvR(r, a, ""))
	if err != nil {
		return nil, err
	}
	if d.barredSelfTools(r, actor, a) {
		out.McpCut = nil
	}
	out.Services, out.ServicesAddable = services, addable
	return connect.NewResponse(out), nil
}

// AddTools adds cut tools, skills, plugins, MCP servers, or claude.ai connectors back to a Claude agent and
// schedules a reopen of its own conversation at its next IDLE. A non-Claude agent's only addable items are
// the MCP servers its launch cut: they join its `--mcp` names and the reopen writes them into its config.
func (d *Daemon) AddTools(ctx context.Context, req *connect.Request[v1.AddToolsRequest]) (*connect.Response[v1.AddToolsResponse], error) {
	m := req.Msg
	names := dedupe(func() []string {
		var xs []string
		for _, n := range m.Names {
			for _, p := range strings.Split(n, ",") {
				if p = strings.TrimSpace(p); p != "" {
					xs = append(xs, p)
				}
			}
		}
		return xs
	}())
	if len(names) == 0 {
		return nil, invalid("add what? `mesh tools` lists what this session runs without")
	}
	actor := auth.ActorFrom(ctx)
	targetRef := strings.TrimSpace(m.Agent)
	if targetRef == "" {
		if !IsAgent(actor.Class) {
			return nil, invalid("name an agent (--agent)")
		}
		targetRef = actor.Id
	}
	r0 := d.store.Read(ctx)
	if mid := m.Meta.GetMutationId(); mid != "" {
		if proc, resp, err := r0.Mutation(actor.Id, mid); err == nil && proc == agentmeshv1connect.MeshServiceAddToolsProcedure {
			out := &v1.AddToolsResponse{}
			if uerr := proto.Unmarshal(resp, out); uerr == nil {
				return connect.NewResponse(out), nil
			}
		}
	}
	// Learn session id before acquiring store write lock if needed.
	d.learnSession(ctx, actor, targetRef, func(a *v1.Agent) bool { return a.Kind == claude.Kind && !stopped(a) })

	a0, err := d.resolveTargetAgent(r0, actor, targetRef)
	if err != nil {
		return nil, err
	}
	if err := canAccessTools(actor, a0, true); err != nil {
		return nil, err
	}
	if d.barredSelfTools(r0, actor, a0) {
		return nil, barredSelfToolsMsg(a0)
	}
	services, names, err := d.takeServices(ctx, r0, a0.Role, projectOf(a0), a0.Connectors, names)
	if err != nil {
		return nil, err
	}
	if len(services) > 0 {
		if !d.connectorHolder(r0, a0) {
			return nil, denied("%s may not use the user's connected services (a free model may when `models.training` is `accept_all`)", a0.Name)
		}
		if len(names) == 0 {
			return d.grantServices(ctx, m, a0, services)
		}
	}
	if a0.Kind == claude.Kind && !d.leanForRole(r0, a0.Role) { // another CLI is refused below, as before
		if own, err := d.giveClaudeOwn(ctx, a0, names); own != nil || err != nil {
			return own, err
		}
		if a0.Role == v1.AgentRole_AGENT_ROLE_ROOT && d.leanSetting(r0) {
			return nil, failedPrecondition("a root starts with everything (claude.lean_roots is off): there is nothing to add")
		}
		return nil, failedPrecondition("claude.lean is off: this session runs with everything already")
	}
	mu := d.agentLock(a0.Id)
	mu.Lock()
	defer mu.Unlock()

	out := &v1.AddToolsResponse{}
	_, err = d.write(ctx, m.Meta, agentmeshv1connect.MeshServiceAddToolsProcedure, out, func(tx *store.Tx) error {
		a, err := tx.GetAgent(a0.Id)
		if err != nil {
			return err
		}
		if err := canAccessTools(tx.Actor, a, true); err != nil {
			return err
		}
		if d.barredSelfTools(tx.Reader, tx.Actor, a) {
			return barredSelfToolsMsg(a)
		}
		a.Connectors = dedupe(append(a.Connectors, services...))
		if len(services) > 0 {
			out.Notes = append(out.Notes, servicesNote(services))
		}
		if a.Kind != claude.Kind {
			// A non-Claude session has no lean tool list, but an MCP server its launch cut can be added back
			// the same way: it joins Agent.mcp and the reopened launch writes it into the CLI's MCP config.
			if !mcpTrimKind(a.Kind) {
				return notLeanKind(a)
			}
			if stopped(a) {
				return failedPrecondition("%s has stopped: resume it first, or pass --mcp on resume", a.Name)
			}
			if a.SessionId == "" {
				return failedPrecondition("%s never reported a conversation id yet, so it cannot be reopened", a.Name)
			}
			_, _, cut, cerr := d.mcpLoad(tx.Reader, a, d.agentEnvR(tx.Reader, a, ""))
			if cerr != nil {
				return cerr
			}
			for _, n := range names {
				if !slices.Contains(cut, n) {
					return invalid("%s is not an MCP server this %s session runs without (cut: %s)", n, a.Kind, strings.Join(cut, ", "))
				}
			}
			if err := d.checkMCPLease(tx.Reader, names, a.Id, tx.Actor); err != nil {
				return err
			}
			a.Mcp = dedupe(append(a.Mcp, names...))
			cm, ce, cd := target(a)
			if err := d.mayStart(tx.Reader, a, "waking"); err != nil {
				return err
			}
			rv, err := requestReopen(tx, a, cm, ce, cd, toolsAddedWhy, strings.Join(names, ", "))
			if err != nil {
				return err
			}
			carry := "where you stopped"
			if nxt := strings.TrimSpace(m.Next); nxt != "" {
				carry = nxt
			}
			body := fmt.Sprintf("mesh reopened this conversation with %s (`mesh tools add`). Carry on: %s.", strings.Join(names, ", "), carry)
			if _, err := tellTx(tx, a, body); err != nil {
				return err
			}
			if tx.Actor.GetId() == a.Id && a.ParentId != "" {
				if parent, err := tx.GetAgent(a.ParentId); err == nil {
					wait := &v1.Message{Id: ids.New("m", 10), RunId: a.RunId, From: tx.Actor, ToId: parent.Id, ToName: parent.Name,
						Type: v1.MessageType_MESSAGE_TYPE_WAIT, WaitOn: waitOnJob, Body: fmt.Sprintf("%s: reopening on its own request with %s (`mesh tools add`); its report is still to come.", a.Name, strings.Join(names, ", ")),
						CreatedAt: tsOf(tx.Now()), DeliveredAt: tsOf(tx.Now())}
					if err := tx.PutMessage(wait); err != nil {
						return err
					}
					if _, err := tx.AppendEvent(&v1.Event{RunId: a.RunId, AgentId: parent.Id,
						Payload: &v1.Event_MessageSent{MessageSent: &v1.MessageSent{Message: wait}}}); err != nil {
						return err
					}
				} else if !errors.Is(err, store.ErrNotFound) {
					return err
				}
			}
			if err := tx.PutAgent(a); err != nil {
				return err
			}
			out.Agent = a
			out.Reopen = rv
			out.Added = append([]string{}, names...)
			slices.Sort(out.Added)
			return nil
		}
		if stopped(a) {
			return failedPrecondition("%s has stopped: resume it first, or pass --mcp on resume", a.Name)
		}
		if a.SessionId == "" {
			return failedPrecondition("%s never reported a conversation id yet, so it cannot be reopened", a.Name)
		}
		cut, err := d.leanCut(ctx, tx.Reader, a, d.agentEnvR(tx.Reader, a, ""))
		if err != nil {
			return err
		}
		var addedTools, addedMCP, addedConnectors, every []string
		toolsAdded, allConnectors, oneConnector := false, false, false
		for _, n := range names {
			kind, canon, rerr := resolveAddition(cut, n)
			if rerr != nil {
				return rerr
			}
			switch kind {
			case "tool":
				toolsAdded = true
				addedTools = append(addedTools, canon)
				every = append(every, canon)
			case "mcp":
				addedMCP = append(addedMCP, canon)
				every = append(every, canon)
			case "connectors":
				allConnectors = true
				every = append(every, canon)
			case "connector":
				oneConnector = true
				addedConnectors = append(addedConnectors, canon)
				every = append(every, claude.ConnectorShort(canon))
			default:
				addedTools = append(addedTools, canon)
				every = append(every, canon)
			}
		}
		every = dedupe(every)
		slices.Sort(every)

		// Exclusive MCP lease check (connectors enable the user's whole MCP config, including exclusive servers).
		leaseCheck, err := d.leaseNames(tx.Reader, addedMCP, allConnectors || len(addedConnectors) > 0)
		if err != nil {
			return err
		}
		if err := d.checkMCPLease(tx.Reader, leaseCheck, a.Id, tx.Actor); err != nil {
			return err
		}

		a.AddedTools = dedupe(append(a.AddedTools, addedTools...))
		a.Mcp = dedupe(append(a.Mcp, addedMCP...))
		if toolsAdded {
			a.ToolsAdded = true
		}
		if allConnectors {
			a.McpAll = true
			a.McpConnectors = nil
		} else {
			a.McpConnectors = dedupe(append(a.McpConnectors, addedConnectors...))
			if err := keepClaudeOwn(ctx, tx, a.Id, addedConnectors); err != nil {
				return err
			}
		}
		cm, ce, cd := target(a)
		if err := d.mayStart(tx.Reader, a, "waking"); err != nil {
			return err
		}
		rv, err := requestReopen(tx, a, cm, ce, cd, toolsAddedWhy, strings.Join(every, ", "))
		if err != nil {
			return err
		}
		carry := "where you stopped"
		if nxt := strings.TrimSpace(m.Next); nxt != "" {
			carry = nxt
		}
		body := fmt.Sprintf("mesh reopened this conversation with %s (`mesh tools add`). Carry on: %s.", strings.Join(every, ", "), carry)
		if allConnectors {
			body += " Note: " + connectorsNote + "."
			out.Notes = append(out.Notes, connectorsNote)
		} else if oneConnector {
			body += " Note: " + connectorNote + "."
			out.Notes = append(out.Notes, connectorNote)
		}
		if _, err := tellTx(tx, a, body); err != nil {
			return err
		}
		// The agent adding its own tools tells its parent it is waiting (PROTOCOL.md rule 10): a `wait`, which
		// rings nothing and owes no answer, and which the watch counts as a declared wait.
		if tx.Actor.GetId() == a.Id && a.ParentId != "" {
			if parent, err := tx.GetAgent(a.ParentId); err == nil {
				wait := &v1.Message{Id: ids.New("m", 10), RunId: a.RunId, From: tx.Actor, ToId: parent.Id, ToName: parent.Name,
					Type: v1.MessageType_MESSAGE_TYPE_WAIT, WaitOn: waitOnJob, Body: fmt.Sprintf("%s: reopening on its own request with %s (`mesh tools add`); its report is still to come.", a.Name, strings.Join(every, ", ")),
					CreatedAt: tsOf(tx.Now()), DeliveredAt: tsOf(tx.Now())}
				if err := tx.PutMessage(wait); err != nil {
					return err
				}
				if _, err := tx.AppendEvent(&v1.Event{RunId: a.RunId, AgentId: parent.Id,
					Payload: &v1.Event_MessageSent{MessageSent: &v1.MessageSent{Message: wait}}}); err != nil {
					return err
				}
			} else if !errors.Is(err, store.ErrNotFound) {
				return err
			}
		}
		if err := tx.PutAgent(a); err != nil {
			return err
		}
		out.Agent = a
		out.Reopen = rv
		out.Added = every
		return nil
	})
	if err != nil {
		return nil, err
	}
	d.deliverSoon(out.Agent.Id)
	out.Agent = d.view(out.Agent)
	return connect.NewResponse(out), nil
}

// servicesNote says how an agent uses the services it was given.
func servicesNote(services []string) string {
	return strings.Join(services, ", ") + ": on now, with no reopen. `mesh connector tools " + services[0] + "` lists what it can do; `mesh connector call` does it"
}

// grantServices gives an agent connected services alone: nothing of its launch changes, so it goes on at once.
func (d *Daemon) grantServices(ctx context.Context, m *v1.AddToolsRequest, a0 *v1.Agent, services []string) (*connect.Response[v1.AddToolsResponse], error) {
	mu := d.agentLock(a0.Id)
	mu.Lock()
	defer mu.Unlock()
	out := &v1.AddToolsResponse{}
	told := false
	_, err := d.write(ctx, m.Meta, agentmeshv1connect.MeshServiceAddToolsProcedure, out, func(tx *store.Tx) error {
		a, err := tx.GetAgent(a0.Id)
		if err != nil {
			return err
		}
		if err := canAccessTools(tx.Actor, a, true); err != nil {
			return err
		}
		a.Connectors = dedupe(append(a.Connectors, services...))
		if err := tx.PutAgent(a); err != nil {
			return err
		}
		if tx.Actor.GetId() != a.Id && !stopped(a) {
			told = true
			body := "You were given " + servicesNote(services) + "."
			if next := strings.TrimSpace(m.Next); next != "" {
				body += " " + next
			}
			if _, err := tellTx(tx, a, body); err != nil {
				return err
			}
		}
		out.Agent, out.Added, out.Notes = a, services, []string{servicesNote(services)}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if told {
		d.deliverSoon(a0.Id)
	}
	out.Agent = d.view(out.Agent)
	return connect.NewResponse(out), nil
}

// ListMCPServers lists the user's known MCP servers, whether each is always loaded (`claude.mcp_keep`), whether it is
// exclusive (`claude.mcp_exclusive`), and any live agent currently holding it.
func (d *Daemon) ListMCPServers(ctx context.Context, req *connect.Request[v1.ListMCPServersRequest]) (*connect.Response[v1.ListMCPServersResponse], error) {
	r := d.store.Read(ctx)
	viewer := viewerRun(auth.ActorFrom(ctx))
	repo := strings.TrimSpace(req.Msg.Repo)
	if repo != "" {
		if top, err := d.repoTopR(ctx, r, repo); err == nil {
			repo = top
		} else if repoarg.IsBareName(repo) {
			return nil, err // a name that finds no repo is not a folder to read config from
		}
	}
	known := claude.KnownMCPServers(d.agentEnvR(r, &v1.Agent{}, ""), repo)
	keep, err := d.settingStrings(r, "claude.mcp_keep")
	if err != nil {
		return nil, err
	}
	exclSet, err := d.exclusiveSet(r)
	if err != nil {
		return nil, err
	}
	aboutV, err := d.Setting(r, "claude.mcp_about")
	if err != nil {
		return nil, err
	}
	customAbout, _ := aboutV.(map[string]any)
	keepSet := map[string]bool{}
	for _, n := range keep {
		keepSet[n] = true
	}
	holders, err := d.exclusiveHolders(r, "")
	if err != nil {
		return nil, err
	}
	var names []string
	for n := range known {
		names = append(names, n)
	}
	sort.Strings(names)
	out := &v1.ListMCPServersResponse{}
	for _, n := range names {
		srv := known[n]
		heldBy := ""
		if exclSet[n] {
			if h, ok := holders[n]; ok {
				heldBy = holderLabelOrElse(h, viewer)
			}
		}
		out.Servers = append(out.Servers, &v1.MCPServerInfo{
			Name:      n,
			Scope:     srv.Scope,
			About:     claude.MCPAbout(n, srv, customAbout),
			Always:    keepSet[n],
			Exclusive: exclSet[n],
			HeldBy:    heldBy,
		})
	}
	for _, n := range claude.ConnectorNames(d.agentEnvR(r, &v1.Agent{}, "")) {
		out.Servers = append(out.Servers, &v1.MCPServerInfo{Name: n, Scope: claude.ClaudeAIConnectors, About: claude.ConnectorAbout(n, customAbout)})
	}
	return connect.NewResponse(out), nil
}

// checkProfileTools refuses a profile's tools this session can't add: not a Claude agent, a launch that isn't
// lean (they are all there already), or a name no lean cut lists (`mesh tools` is where they come from).
func (d *Daemon) checkProfileTools(ctx context.Context, r store.Reader, kind string, role v1.AgentRole, names []string) error {
	if len(names) == 0 {
		return nil
	}
	if kind != claude.Kind {
		return invalid("tools are a Claude lean-session list: a %s session has no per-agent tool list to trim or add back", kind)
	}
	if !d.leanForRole(r, role) {
		return failedPrecondition("tools are for a lean session: this one starts with everything already (claude.lean is off, or the agent is a root and claude.lean_roots is off)")
	}
	denyKey := "claude.deny_tools"
	if role == v1.AgentRole_AGENT_ROLE_ROOT {
		denyKey = "claude.root_deny_tools"
	}
	deny, err := d.settingStrings(r, denyKey)
	if err != nil {
		return err
	}
	hidden, err := d.settingStrings(r, "claude.skills_hidden")
	if err != nil {
		return err
	}
	if role != v1.AgentRole_AGENT_ROLE_ROOT {
		more, err := d.settingStrings(r, "claude.worker_skills_hidden")
		if err != nil {
			return err
		}
		hidden = append(hidden, more...)
	}
	plugins, err := d.settingStrings(r, "claude.plugins_off")
	if err != nil {
		return err
	}
	for _, n := range names {
		ok := slices.Contains(deny, n) || slices.Contains(hidden, n) ||
			slices.Contains(plugins, strings.SplitN(n, "@", 2)[0]) || n == claude.ClaudeAISkills || n == claude.ClaudeAIConnectors
		if !ok {
			return invalid("%s is not something a lean session runs without (`mesh tools` lists them)", n)
		}
	}
	return nil
}

// notLeanKind is the refusal of `mesh tools` for an agent whose launch takes no MCP policy at all (Copilot):
// lean tool lists are a Claude launch mechanism, and the MCP-trimming kinds (agy, OpenCode, Codex, Cursor)
// are served by mcpToolsResponse and the MCP arm of AddTools instead of a refusal.
func notLeanKind(a *v1.Agent) error {
	return failedPrecondition("%s is a %s agent: lean tool lists are a Claude launch mechanism, and this CLI takes no MCP servers from the mesh, so there is no cut to list or add back", a.Name, a.Kind)
}
