package daemon

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/connectors"
	"github.com/Luisotee/agent-mesh/daemon/internal/ids"
	"github.com/Luisotee/agent-mesh/daemon/internal/notice"
	"github.com/Luisotee/agent-mesh/daemon/internal/remote"
	"github.com/Luisotee/agent-mesh/daemon/internal/say"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// What the user lets agents do in a connected service without asking (connector_requests.go holds the rest). One
// permission is an account, a key (a shared thing, an action or a whole service) and whose it is: one agent's, kept on
// its host, or a project's or every project's, kept on the knowledge home. The user records any of them; an agent only
// what the user told it in its chat (person_word.go), and only with `connectors.agents_record` on.

const (
	agentsRecordKey = "connectors.agents_record"
	// agentsRecordNo (meta, on the home) is set once the user said no to turning it on: they are not asked again.
	agentsRecordNo = "connector_record_declined"
	recordTool     = "allow" // the tool a card that asks to turn the setting on is listed with
)

// allowKey is a permission's key as it goes to the home with a call: a bare one is the provider's first account.
func allowKey(accountID, service, key string) string {
	if s, ok := connectors.Find(service); ok && s.Provider == accountID {
		return key
	}
	return accountID + "|" + key
}

// orphan reports whether a permission is an agent's copy of a project's (keepForAgentToo, its id begins with that
// one's) which the home no longer has: taking the project's back takes the copy too, on whatever host it is.
func orphan(p *v1.ConnectorPermission, home []*v1.ConnectorPermission) bool {
	of, _, is := strings.Cut(p.Id, ".")
	return is && !slices.ContainsFunc(home, func(x *v1.ConnectorPermission) bool { return x.Id == of })
}

// agentAllowed are the permissions kept here for one agent, as a call takes them to the home.
func agentAllowed(r store.Reader, agentID string, home []*v1.ConnectorPermission) ([]string, error) {
	all, err := r.ConnectorPermissions()
	if err != nil {
		return nil, err
	}
	var out []string
	for _, p := range all {
		if p.AgentId == agentID && !orphan(p, home) {
			out = append(out, allowKey(p.AccountId, p.Service, p.Key))
		}
	}
	return out, nil
}

// projectAllows reports whether the user let a project of the caller's host use a key as an account.
func projectAllows(all []*v1.ConnectorPermission, hostID, project, accountID, key string) bool {
	return slices.ContainsFunc(all, func(p *v1.ConnectorPermission) bool {
		return p.AccountId == accountID && p.Key == key && (p.ProjectId == anyProject || project != "" && p.ProjectId == projectID(hostID, project))
	})
}

// thingKind is what a service's shared things are keyed as; "" for a service that has none.
func thingKind(service string) string {
	switch service {
	case connectors.Drive, connectors.Docs, connectors.Sheets, connectors.Slides:
		return "drive"
	case connectors.Calendar:
		return "calendar"
	case connectors.Todoist:
		return "todoist"
	}
	return ""
}

var (
	fileLink    = regexp.MustCompile(`(?:/d/|/folders/|[?&]id=)([-\w]+)`)
	projectLink = regexp.MustCompile(`/project/(?:[^/?#]*-)?(\w+)`)
)

// thingID takes a thing's id out of the link the user may have given.
func thingID(kind, ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	link := fileLink
	if kind == "todoist" {
		link = projectLink
	}
	if m := link.FindStringSubmatch(ref); m != nil {
		return m[1], nil
	}
	if ref == "" || strings.ContainsAny(ref, "/ |\n") {
		return "", invalid("give the id or the link of one thing: %q", connectors.Clean(ref))
	}
	return ref, nil
}

// projectLabel is the short name of an agent's project, for its cards; "" for none.
func projectLabel(a *v1.Agent) string {
	if repo := projectOf(a); repo != "" {
		return filepath.Base(repo)
	}
	return ""
}

// permissionWhat and permissionWho say a permission in words.
func permissionWhat(p *v1.ConnectorPermission) string {
	kind, id, _ := strings.Cut(p.Key, ":")
	name := orDefault(p.Title, id)
	var what string
	switch kind {
	case "drive":
		what = "edit the file “" + name + "”"
	case "calendar":
		what = "change events in the calendar " + name
	case "todoist":
		what = "change what is in the Todoist project “" + name + "”"
	case "tool":
		_, tool, _ := strings.Cut(id, "/")
		what = "use " + strings.ReplaceAll(tool, "_", " ") + " on anything in " + serviceTitle(p.Service)
	default:
		what = "do everything in " + serviceTitle(p.Service) + ", sending and deleting included"
	}
	if p.Account == "" { // one moved from the old meta keys
		return what
	}
	return what + " as " + plain(p.Account)
}

func permissionWho(p *v1.ConnectorPermission) string {
	switch {
	case p.AgentId != "":
		return orDefault(p.AgentName, p.AgentId) + " (until it ends)"
	case p.ProjectId == anyProject:
		return "every agent"
	}
	return "the agents of " + filepath.Base(p.Path)
}

// ── recording one ──

// AllowConnector records that agents may do something without asking.
func (d *Daemon) AllowConnector(ctx context.Context, req *connect.Request[v1.AllowConnectorRequest]) (*connect.Response[v1.AllowConnectorResponse], error) {
	m := req.Msg
	r := d.store.Read(ctx)
	a := auth.ActorFrom(ctx)
	if a == nil {
		return nil, connect.NewError(connect.CodeUnauthenticated, errors.New("no actor"))
	}
	if a.Class == v1.ActorClass_ACTOR_CLASS_HOST {
		local, _, err := d.knowledgeHome(r)
		if err != nil {
			return nil, err
		}
		if owned, _ := r.HostOwned(a.Id); !local || !owned || m.ForwardedDevice == "" && m.OnBehalfOf == "" {
			return nil, denied("only an owned host records a permission here, for its user or an agent of its own")
		}
		hostID, host := d.callerHost(ctx, r)
		out, err := d.allowAtHome(ctx, m, hostID, host)
		if err != nil {
			return nil, err
		}
		return connect.NewResponse(out), nil
	}
	if m.ForwardedDevice != "" || m.OnBehalfOf != "" || m.AgentId != "" || m.ProjectPath != "" || len(m.Above) > 0 || m.NeverUnasked ||
		m.Words != "" || m.TurnOn || m.KeepOff {
		return nil, denied("only a linked host's meshd says who a permission is for")
	}
	var out *v1.AllowConnectorResponse
	var err error
	if IsAgent(a.Class) {
		out, err = d.allowByAgent(ctx, m)
	} else {
		out, err = d.allowByUser(ctx, m, a.Name)
	}
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(out), nil
}

// allowByUser records what the user themselves allows.
func (d *Daemon) allowByUser(ctx context.Context, m *v1.AllowConnectorRequest, by string) (*v1.AllowConnectorResponse, error) {
	if m.Request != "" {
		return nil, invalid("answer a waiting call with `mesh connector approve --id %s --for-project` (or --for-agent, --for-every-project)", connectors.Clean(m.Request))
	}
	if m.ThisAgent {
		return nil, invalid("--this-agent is for an agent recording its own: give --project or --every-project")
	}
	fwd := &v1.AllowConnectorRequest{Service: m.Service, Tool: m.Tool, File: m.File, Account: m.Account, EveryProject: m.EveryProject, ForwardedDevice: by}
	if !m.EveryProject {
		paths, err := d.ruleProjects(ctx, d.store.Read(ctx), []string{m.Project})
		if err != nil {
			return nil, err
		}
		if len(paths) != 1 {
			return nil, invalid("say whose it is: --project <repo or super project>, or --every-project")
		}
		fwd.ProjectPath = paths[0]
	}
	out, err := d.allowHome(ctx, fwd)
	if err != nil {
		return nil, err
	}
	p := out.Permission
	out.Note = fmt.Sprintf("Recorded (%s): %s may %s without asking.", p.Id, permissionWho(p), permissionWhat(p))
	return out, nil
}

// allowByAgent records what the user told this agent it may do, for no one wider than the agent's place allows.
func (d *Daemon) allowByAgent(ctx context.Context, m *v1.AllowConnectorRequest) (*v1.AllowConnectorResponse, error) {
	r := d.store.Read(ctx)
	who, err := d.connectorCaller(ctx, r)
	if err != nil {
		return nil, err
	}
	me := who.agent
	if _, ok := d.trustedAgentRowR(r, auth.ActorFrom(ctx)); !ok || me == nil || who.readOnly {
		return nil, denied("this agent may not record a permission: a root or worker of the user's own run may, on a model trusted with what is theirs")
	}
	if strings.TrimSpace(m.Said) == "" {
		return nil, invalid("quote the user's own words that say you may: --said \"<what they wrote>\"")
	}
	fwd := &v1.AllowConnectorRequest{Service: m.Service, Tool: m.Tool, File: m.File, Account: m.Account, Said: m.Said, OnBehalfOf: me.Name, AgentId: me.Id}
	target := ""
	if id := strings.TrimSpace(m.Request); id != "" {
		held, err := r.HeldCalls()
		if err != nil {
			return nil, err
		}
		i := slices.IndexFunc(held, func(h store.HeldCall) bool {
			return h.Request.Id == id && h.Request.Record == nil && (h.Request.AgentId == me.Id || who.lead && h.Request.RunId == me.RunId)
		})
		if i < 0 {
			return nil, notFound("no call %q of yours waits", connectors.Clean(id))
		}
		q := held[i].Request
		fwd.Service, fwd.Account, fwd.Tool, fwd.File = q.Service, "", "", ""
		if q.AccountId != "" {
			fwd.Account = connectorIDPref + q.AccountId
		}
		if _, thing, ok := strings.Cut(held[i].Resource, ":"); ok {
			fwd.File = thing
		} else {
			fwd.Tool = q.Tool
		}
		if ag, err := r.GetAgent(q.AgentId); err == nil {
			target = projectOf(ag)
		}
	}
	snap, err := d.connectorsNow(ctx, r)
	if err != nil {
		return nil, err
	}
	s, err := connectedService(snap.connectors, fwd.Service)
	if err != nil {
		return nil, err
	}
	if !connectorGranted(me, s.Name) {
		return nil, failedPrecondition("%s is not turned on for this agent: `mesh tools add %s` turns it on at once", s.Title, s.Name)
	}
	project, above, known := d.callerChain(r, me)
	if !known {
		return nil, denied("nothing was recorded: who stands behind this run can't all be vouched for, so no lasting permission applies to it. The user approves each call, or records it themselves")
	}
	fwd.Above = above
	switch {
	case m.ThisAgent && (m.EveryProject || m.Project != ""):
		return nil, invalid("--this-agent is for you alone: give no --project or --every-project with it")
	case m.ThisAgent:
		fwd.ThisAgent, fwd.ProjectPath = true, project
	case m.EveryProject:
		if !who.lead {
			return nil, denied("only a run's lead records for every project: record it for your own project, or with --this-agent")
		}
		fwd.EveryProject, fwd.ProjectPath = true, project
	default:
		if m.Project != "" {
			paths, err := d.ruleProjects(ctx, r, []string{m.Project})
			if err != nil {
				return nil, err
			}
			if len(paths) != 1 {
				return nil, invalid("name one repo or super project in --project, or give --this-agent")
			}
			target = paths[0]
		}
		target = orDefault(target, project)
		if target != project {
			agents, err := r.ListAgents(me.RunId)
			if err != nil {
				return nil, err
			}
			if !who.lead || !slices.ContainsFunc(agents, func(x *v1.Agent) bool { return projectOf(x) == target }) {
				return nil, denied("an agent records for its own project; a run's lead also for the project of an agent in its run")
			}
		}
		if target == "" {
			return nil, invalid("this agent works for no project: give --this-agent")
		}
		fwd.ProjectPath = target
	}
	if fwd.Words, err = d.personSaid(ctx, me, m.Said); err != nil {
		return nil, err
	}
	out, err := d.allowHome(ctx, fwd)
	if err != nil {
		return nil, err
	}
	if out.Off {
		return d.askToRecord(ctx, me, out.Permission)
	}
	return d.recorded(ctx, me, out.Permission)
}

// allowHome records a permission on the knowledge home, wherever that is.
func (d *Daemon) allowHome(ctx context.Context, m *v1.AllowConnectorRequest) (*v1.AllowConnectorResponse, error) {
	local, _, err := d.knowledgeHome(d.store.Read(ctx))
	if err != nil {
		return nil, err
	}
	if local {
		return d.allowAtHome(ctx, m, d.daemonID, d.hostName)
	}
	var out *v1.AllowConnectorResponse
	_, err = d.atHome(ctx, func(ctx context.Context, c *remote.Client) error {
		resp, err := c.Mesh.AllowConnector(ctx, connect.NewRequest(m))
		if err == nil {
			out = resp.Msg
		}
		return err
	})
	d.servicesChanged()
	if connect.CodeOf(err) == connect.CodeUnimplemented {
		return nil, failedPrecondition("nothing was recorded: the home host runs an agent-mesh too old for this, update it first")
	}
	return out, err
}

// allowAtHome makes the permission a request asks for and, unless it is one agent's (its host keeps that), stores it.
// forwarded_device says it is the user's own word; without it an agent asks, which the setting allows or not.
func (d *Daemon) allowAtHome(ctx context.Context, m *v1.AllowConnectorRequest, hostID, host string) (*v1.AllowConnectorResponse, error) {
	r := d.store.Read(ctx)
	byUser := m.ForwardedDevice != ""
	if (m.TurnOn || m.KeepOff) && !byUser {
		return nil, denied("only the user turns `%s` on or off", agentsRecordKey)
	}
	if m.KeepOff {
		if err := d.store.Write(ctx, auth.ActorFrom(ctx), "", func(t *store.Tx) error { return t.PutMeta(agentsRecordNo, "1") }); err != nil {
			return nil, err
		}
		return &v1.AllowConnectorResponse{}, nil
	}
	snap, err := d.homeSnap(r, hostID)
	if err != nil {
		return nil, err
	}
	s, err := connectedService(snap.connectors, m.Service)
	if err != nil {
		return nil, err
	}
	may := snap.accounts
	if !byUser {
		may = snap.reach(m.ProjectPath)
	}
	acc, err := pickAccount(may, s, m.Account, true)
	if err != nil {
		return nil, err
	}
	if err := accountWorks(s, acc); err != nil {
		return nil, err
	}
	p := &v1.ConnectorPermission{Id: ids.New("cp", 8), Service: s.Name, AccountId: acc.Id, Account: connectedAs(acc.Name, acc.Address),
		Said: m.Words, By: m.OnBehalfOf, CreatedAt: tsOf(d.now())}
	if p.By == "" || byUser && m.Words == "" {
		p.By = m.ForwardedDevice
	}
	if m.OnBehalfOf != "" && m.Words != "" {
		p.ByAgent = hostID + ":" + m.AgentId
	}
	h := &homeCall{d: d, account: acc.Id, open: map[string]*connectors.Session{}}
	defer h.close()
	cctx, cancel := context.WithTimeout(ctx, connectors.CallTimeout)
	defer cancel()
	switch tool := strings.TrimSpace(m.Tool); {
	case m.File != "" && tool != "":
		return nil, invalid("give one thing (--file) or one action (--tool), not both")
	case m.File != "":
		kind := thingKind(s.Name)
		if kind == "" {
			return nil, invalid("%s has no shared things to allow one by one: give --tool, or neither for the whole service", s.Title)
		}
		id, err := thingID(kind, m.File)
		if err != nil {
			return nil, err
		}
		p.Key = kind + ":" + id
		if p.Title = connectors.Title(cctx, p.Key, h.lookup); p.Title == "" {
			return nil, notFound("%s shows no such thing as %s to %s", s.Title, connectors.Clean(id), p.Account)
		}
	case tool != "":
		tools, err := h.tools(cctx, s)
		if err != nil {
			return nil, connectorErr(err)
		}
		if !slices.ContainsFunc(tools, func(t connectors.Tool) bool { return t.Name == tool }) {
			return nil, notFound("%s has no tool %q (`mesh connector tools %s`)", s.Title, connectors.Clean(tool), s.Name)
		}
		p.Key = "tool:" + s.Name + "/" + tool
	default:
		p.Key = "service:" + s.Name
	}
	switch {
	case m.ThisAgent && m.AgentId != "":
		p.AgentId, p.AgentName = m.AgentId, m.OnBehalfOf
	case m.EveryProject:
		p.ProjectId = anyProject
	case m.ProjectPath != "":
		p.ProjectId, p.Host, p.Path = projectID(hostID, m.ProjectPath), host, m.ProjectPath
	default:
		return nil, invalid("say whose it is: a project, every project or one agent")
	}
	if !byUser && !d.settingBool(r, agentsRecordKey) {
		if v, _ := r.Meta(agentsRecordNo); v != "" {
			return nil, failedPrecondition("nothing was recorded: the user keeps `%s` off and said no when asked. They can allow a waiting call for good from its card (Always allow), or turn the setting on in the app", agentsRecordKey)
		}
		return &v1.AllowConnectorResponse{Off: true, Permission: p}, nil
	}
	leaf, err := d.leaf(agentsRecordKey)
	if err != nil {
		return nil, err
	}
	if err := d.store.Write(ctx, auth.ActorFrom(ctx), "", func(t *store.Tx) error {
		if m.TurnOn {
			if _, _, err := d.changeSetting(t, leaf, true, false); err != nil {
				return err
			}
		}
		if p.AgentId != "" {
			return nil
		}
		p, err = t.PutConnectorPermission(p)
		return err
	}); err != nil {
		return nil, err
	}
	d.log.Info("recorded a permission to act without asking", "account", p.Account, "key", p.Key, "for", permissionWho(p), "by", p.By)
	return &v1.AllowConnectorResponse{Permission: p}, nil
}

// keepAllowed stores one agent's permission on its host, and returns the one kept there.
func (d *Daemon) keepAllowed(ctx context.Context, p *v1.ConnectorPermission) (*v1.ConnectorPermission, error) {
	if p.AgentId == "" {
		return p, nil
	}
	err := d.store.Write(ctx, auth.ActorFrom(ctx), "", func(t *store.Tx) (err error) {
		p, err = t.PutConnectorPermission(p)
		return err
	})
	return p, err
}

// keepForAgentToo records a project's permission for one of its agents as well, when the project's would leave it out:
// an action or a service needs every project above an agent to have it too, and the user said it to this one.
func (d *Daemon) keepForAgentToo(ctx context.Context, a *v1.Agent, p *v1.ConnectorPermission) (bool, error) {
	kind, _, _ := strings.Cut(p.Key, ":")
	if p.AgentId != "" || p.ProjectId == anyProject || kind != "tool" && kind != "service" {
		return false, nil
	}
	project, above, known := d.callerChain(d.store.Read(ctx), a)
	other := func(x string) bool { return projectID(d.daemonID, x) != p.ProjectId }
	if !known || other(project) || !slices.ContainsFunc(above, other) {
		return false, nil
	}
	own := proto.Clone(p).(*v1.ConnectorPermission)
	own.Id, own.ProjectId, own.Host, own.Path, own.AgentId, own.AgentName = p.Id+"."+a.Id, "", "", "", a.Id, a.Name
	_, err := d.keepAllowed(ctx, own)
	return true, err
}

// keepForWaiting is keepForAgentToo for a card the user answered: what they allowed is recorded, so a failure is only logged.
func (d *Daemon) keepForWaiting(ctx context.Context, agentID string, p *v1.ConnectorPermission) {
	a, err := d.store.Read(ctx).GetAgent(agentID)
	if err != nil {
		return
	}
	if _, err := d.keepForAgentToo(ctx, a, p); err != nil {
		d.log.Warn("recording a permission for its agent too", "id", p.Id, "err", err)
	}
}

// recorded keeps what an agent just recorded, tells the user, and drops the agent's waiting calls it covers.
func (d *Daemon) recorded(ctx context.Context, a *v1.Agent, p *v1.ConnectorPermission) (*v1.AllowConnectorResponse, error) {
	p, err := d.keepAllowed(ctx, p)
	if err != nil {
		return nil, err
	}
	also, err := d.keepForAgentToo(ctx, a, p)
	if err != nil {
		return nil, err
	}
	d.servicesChanged()
	if p.ByAgent == "" { // the user had recorded it: nothing is new
		d.dropCovered(ctx, a.Id, p)
		return &v1.AllowConnectorResponse{Permission: p, Note: "Already allowed: the user recorded that " + permissionWho(p) + " may " + permissionWhat(p) + " without asking. Make your call."}, nil
	}
	if _, err := d.record(ctx, a.RunId, &notice.Notice{Kind: notice.Notify, Title: say.Say("{agent} may now act without asking", a.Name),
		Body: say.Say("{agent} recorded that {who} may {what}, because you wrote: {words}. Take it back in the Knowledge panel.",
			a.Name, permissionWho(p), permissionWhat(p), "“"+plain(cut(p.Said, 200))+"”"),
		AgentID: a.Id, Tab: notice.TabOverview, ForUser: true, Tag: "connector-allowed:" + p.Id, Notify: true}); err != nil {
		d.log.Warn("telling the user of a recorded permission", "id", p.Id, "err", err)
	}
	note := fmt.Sprintf("Recorded (%s): %s may %s without asking. Tell the user in one line what you recorded. They see it in the Knowledge panel and can take it back; so can you (`mesh connector disallow %s`).",
		p.Id, permissionWho(p), permissionWhat(p), p.Id)
	if also {
		note += " It was recorded for you alone too: a project above you has no such permission, so the project's alone would not let you."
	}
	if d.dropCovered(ctx, a.Id, p) > 0 {
		note += " Your waiting calls that it covers were dropped and did NOT run: make them again now."
	}
	return &v1.AllowConnectorResponse{Permission: p, Note: note}, nil
}

// dropCovered drops an agent's waiting calls that a new permission lets it make itself.
func (d *Daemon) dropCovered(ctx context.Context, agentID string, p *v1.ConnectorPermission) (dropped int) {
	if p.AgentId == "" && p.ProjectId != anyProject { // a lead may record for another project than its own
		if a, err := d.store.Read(ctx).GetAgent(agentID); err != nil || projectID(d.daemonID, projectOf(a)) != p.ProjectId {
			return 0
		}
	}
	held, err := d.store.Read(ctx).HeldCalls()
	if err != nil {
		d.log.Warn("reading held connector calls", "err", err)
		return 0
	}
	for _, h := range held {
		q := h.Request
		if h.Running || q.AgentId != agentID || q.Record != nil || q.AccountId != p.AccountId {
			continue
		}
		if p.Key != "service:"+q.Service && p.Key != "tool:"+q.Service+"/"+q.Tool && h.Resource != allowKey(p.AccountId, p.Service, p.Key) {
			continue
		}
		gone, err := d.dropHeld(ctx, h)
		if err != nil || !gone {
			continue
		}
		dropped++
		if _, err := d.record(ctx, q.RunId, notice.Resolved(heldTagPref+q.Id, "Connector call allowed", q.AgentName)); err != nil {
			d.log.Warn("clearing a held connector call's notice", "id", q.Id, "err", err)
		}
	}
	return dropped
}

// ── the card that offers to turn the setting on ──

// askToRecord asks the user, once, to turn the setting on and record what an agent was about to.
func (d *Daemon) askToRecord(ctx context.Context, a *v1.Agent, p *v1.ConnectorPermission) (*v1.AllowConnectorResponse, error) {
	var id string
	fresh, others := false, false
	if err := d.store.Write(ctx, auth.ActorFrom(ctx), "", func(t *store.Tx) error {
		held, err := t.HeldCalls()
		if err != nil {
			return err
		}
		for _, h := range held {
			if r := h.Request.Record; r != nil && !t.Now().After(h.Request.ExpiresAt.AsTime()) {
				if r.Key == p.Key && r.AccountId == p.AccountId && r.ProjectId == p.ProjectId && r.AgentId == p.AgentId {
					id, others = h.Request.Id, h.Request.AgentId != a.Id
					return nil
				}
			}
		}
		if len(held) >= heldMax {
			return failedPrecondition("too many calls already wait for the user (`mesh connector requests`)")
		}
		id, fresh = ids.New("cr", 8), true
		return t.PutHeldCall(store.HeldCall{Request: &v1.ConnectorRequest{Id: id, Service: p.Service, Tool: recordTool, AgentId: a.Id, AgentName: a.Name, RunId: a.RunId,
			Why: "you told it that it may", Reason: "agents may not record that yet (`" + agentsRecordKey + "` is off)",
			Preview: "Turn on “Agents may record what you allow in chat”, and let " + permissionWho(p) + " " + permissionWhat(p) + " without asking.\n\nYour message:\n" + p.Said + "\n",
			Account: p.Account, AccountId: p.AccountId, ResourceTitle: p.Title, Project: projectLabel(a), Record: p,
			CreatedAt: tsOf(t.Now()), ExpiresAt: tsOf(t.Now().Add(heldKeep))}})
	}); err != nil {
		return nil, err
	}
	if fresh {
		if _, err := d.record(ctx, a.RunId, &notice.Notice{Kind: notice.Notify, Title: say.Say("Let {agent} remember this?", a.Name),
			Body: say.Say("You told {agent} that {who} may {what}. Agents may not record that yet: turn it on, or not, in the Knowledge panel.",
				a.Name, permissionWho(p), permissionWhat(p)),
			AgentID: a.Id, Tab: notice.TabOverview, ForUser: true, Tag: heldTagPref + id, Notify: true}); err != nil {
			d.log.Warn("recording a permission card's notice", "id", id, "err", err)
		}
	}
	then := "You get a message with their answer."
	if others {
		then = "Another agent's card asks the same, so no message comes to you: go on, and it applies once they answer."
	}
	return &v1.AllowConnectorResponse{Permission: p, Asked: true, RequestId: id,
		Note: "NOT recorded yet: `" + agentsRecordKey + "` is off, so the user has a card to turn it on and record this (request " + id + "). Don't ask them in words too. " + then}, nil
}

// decideRecord answers that card: yes turns the setting on and records; no keeps it off for good.
func (d *Daemon) decideRecord(ctx context.Context, h store.HeldCall, decline bool, by string) (*v1.DecideConnectorRequestResponse, error) {
	q, p := h.Request, h.Request.Record
	claimed := false
	if err := d.store.Write(ctx, auth.ActorFrom(ctx), "", func(t *store.Tx) (err error) {
		claimed, err = t.RunHeldCall(q.Id)
		return err
	}); err != nil {
		return nil, err
	}
	if !claimed {
		return nil, failedPrecondition("%s is being answered now", q.Id)
	}
	ctx = context.WithoutCancel(ctx)
	fwd := &v1.AllowConnectorRequest{ForwardedDevice: by, KeepOff: decline}
	if !decline {
		fwd = &v1.AllowConnectorRequest{ForwardedDevice: by, TurnOn: true, Service: p.Service, Account: connectorIDPref + p.AccountId, AgentId: q.AgentId,
			OnBehalfOf: q.AgentName, Said: p.Said, Words: p.Said, ThisAgent: p.AgentId != "", EveryProject: p.ProjectId == anyProject, ProjectPath: p.Path}
		switch kind, id, _ := strings.Cut(p.Key, ":"); kind {
		case "service":
		case "tool":
			_, fwd.Tool, _ = strings.Cut(id, "/")
		default:
			fwd.File = id
		}
	}
	res, err := d.allowHome(ctx, fwd)
	if err == nil && !decline {
		res.Permission, err = d.keepAllowed(ctx, res.Permission)
	}
	if err != nil {
		if rerr := d.store.Write(ctx, nil, "", func(t *store.Tx) error { return t.ReleaseHeldCall(q.Id) }); rerr != nil {
			d.log.Warn("putting a permission card back", "id", q.Id, "err", rerr)
		}
		return nil, err
	}
	h.Running = true
	if _, err := d.dropHeld(ctx, h); err != nil {
		d.log.Warn("dropping an answered permission card", "id", q.Id, "err", err)
	}
	if decline {
		d.tellHeld(ctx, q, "declined: a permission", "The user said NO to turning `"+agentsRecordKey+"` on: nothing was recorded, and they are not asked again. Calls that wait for them still do.", "")
		return &v1.DecideConnectorRequestResponse{Note: "kept off: nothing was recorded"}, nil
	}
	d.keepForWaiting(ctx, q.AgentId, res.Permission)
	d.servicesChanged()
	told := "The user turned it on: " + permissionWho(res.Permission) + " may " + permissionWhat(res.Permission) + " without asking. Tell them in one line what is recorded."
	if d.dropCovered(ctx, q.AgentId, res.Permission) > 0 {
		told += " Your waiting calls that it covers were dropped and did NOT run: make them again now."
	}
	d.tellHeld(ctx, q, "recorded: a permission", told, "")
	return &v1.DecideConnectorRequestResponse{Note: "turned on and recorded: " + permissionWho(res.Permission) + " may " + permissionWhat(res.Permission)}, nil
}

// allowFromCard records what the user picked beside their approval of a waiting call.
func (d *Daemon) allowFromCard(ctx context.Context, h store.HeldCall, m *v1.DecideConnectorRequestRequest, by string) (*v1.ConnectorPermission, error) {
	q := h.Request
	account := q.AccountId
	s, _ := connectors.Find(q.Service)
	if account == "" {
		account = s.Provider
	}
	_, thing, isThing := strings.Cut(h.Resource, ":")
	if m.ForAgent { // kept here, so it needs nothing new of the home
		p := &v1.ConnectorPermission{Id: ids.New("cp", 8), Service: q.Service, Key: "tool:" + q.Service + "/" + q.Tool, Account: q.Account, AccountId: account,
			AgentId: q.AgentId, AgentName: q.AgentName, By: by, CreatedAt: tsOf(d.now())}
		if isThing {
			p.Key, p.Title = h.Resource[strings.Index(h.Resource, "|")+1:], q.ResourceTitle
		}
		return d.keepAllowed(ctx, p)
	}
	fwd := &v1.AllowConnectorRequest{ForwardedDevice: by, Service: q.Service, Account: connectorIDPref + account, AgentId: q.AgentId, EveryProject: m.ForEveryProject}
	if isThing {
		fwd.File = thing
	} else {
		fwd.Tool = q.Tool
	}
	if m.ForProject {
		a, err := d.store.Read(ctx).GetAgent(q.AgentId)
		if err != nil {
			return nil, err
		}
		if fwd.ProjectPath = projectOf(a); fwd.ProjectPath == "" {
			return nil, invalid("%s works for no project", q.AgentName)
		}
	}
	out, err := d.allowHome(ctx, fwd)
	if err != nil {
		return nil, err
	}
	d.keepForWaiting(ctx, q.AgentId, out.Permission)
	d.servicesChanged()
	return out.Permission, nil
}

// ── listing and taking back ──

// allowedFor are the permissions a caller of ListConnectors reads: the home's for a host, those and this host's own
// agents' for the user, and those that apply to it for an agent.
func allowedFor(r store.Reader, snap *connSnap, who connCaller, thisHost string) ([]*v1.ConnectorPermission, error) {
	out := slices.Clone(snap.allowed)
	if who.host {
		return out, nil
	}
	here, err := r.ConnectorPermissions()
	if err != nil {
		return nil, err
	}
	for _, p := range here {
		if p.AgentId == "" || orphan(p, snap.allowed) {
			continue // the home's are in the snapshot
		}
		if a, err := r.GetAgent(p.AgentId); err == nil && a != nil {
			p.AgentName = a.Name
			out = append(out, p)
		}
	}
	if who.agent != nil {
		project := projectOf(who.agent)
		out = slices.DeleteFunc(out, func(p *v1.ConnectorPermission) bool {
			if p.AgentId != "" {
				return p.AgentId != who.agent.Id
			}
			return p.ProjectId != anyProject && p.ProjectId != projectID(thisHost, project)
		})
	}
	return out, nil
}

// DisallowConnector takes a permission back: the user any, an agent only one it recorded itself.
func (d *Daemon) DisallowConnector(ctx context.Context, req *connect.Request[v1.DisallowConnectorRequest]) (*connect.Response[v1.DisallowConnectorResponse], error) {
	m := req.Msg
	r := d.store.Read(ctx)
	a := auth.ActorFrom(ctx)
	if a == nil {
		return nil, connect.NewError(connect.CodeUnauthenticated, errors.New("no actor"))
	}
	local, _, err := d.knowledgeHome(r)
	if err != nil {
		return nil, err
	}
	fwd := &v1.DisallowConnectorRequest{Meta: m.Meta, Id: strings.TrimSpace(m.Id)}
	// whose says whether the caller may take a permission back.
	whose := func(*v1.ConnectorPermission) bool { return true }
	switch {
	case a.Class == v1.ActorClass_ACTOR_CLASS_HOST:
		if owned, _ := r.HostOwned(a.Id); !local || !owned || m.ForwardedDevice == "" && m.AgentId == "" {
			return nil, denied("only an owned host takes a permission back here, for its user or an agent of its own")
		}
		hostID, _ := d.callerHost(ctx, r)
		if m.ForwardedDevice == "" {
			whose = func(p *v1.ConnectorPermission) bool { return p.ByAgent == hostID+":"+m.AgentId }
		}
	case m.ForwardedDevice != "" || m.AgentId != "":
		return nil, denied("only a linked host's meshd says who takes a permission back")
	case IsAgent(a.Class):
		who, err := d.connectorCaller(ctx, r)
		if err != nil {
			return nil, err
		}
		fwd.AgentId = who.agent.Id
		whose = func(p *v1.ConnectorPermission) bool { return strings.HasSuffix(p.ByAgent, ":"+fwd.AgentId) }
	default:
		fwd.ForwardedDevice = a.Name
	}
	all, err := r.ConnectorPermissions()
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(all, func(p *v1.ConnectorPermission) bool { return p.Id == fwd.Id })
	if i < 0 {
		if !local && a.Class != v1.ActorClass_ACTOR_CLASS_HOST {
			var out *connect.Response[v1.DisallowConnectorResponse]
			_, err := d.atHome(ctx, func(ctx context.Context, c *remote.Client) error {
				var err error
				out, err = c.Mesh.DisallowConnector(ctx, connect.NewRequest(fwd))
				return err
			})
			d.servicesChanged()
			return out, err
		}
		return nil, notFound("no permission %q (`mesh connector` lists them)", connectors.Clean(fwd.Id))
	}
	if !whose(all[i]) {
		return nil, denied("an agent takes back only what it recorded itself: the user takes back the others, in the Knowledge panel")
	}
	if err := d.store.Write(ctx, a, "", func(t *store.Tx) error {
		_, err := t.DeleteConnectorPermission(fwd.Id)
		return err
	}); err != nil {
		return nil, err
	}
	d.servicesChanged()
	return connect.NewResponse(&v1.DisallowConnectorResponse{Note: "taken back: from the next call on, " + permissionWho(all[i]) + " waits for the user again to " + permissionWhat(all[i])}), nil
}

// tellAllowedRan notes, for the app's list of what happened, a call that ran on a permission for its action or service.
// Nothing rings.
func (d *Daemon) tellAllowedRan(ctx context.Context, a *v1.Agent, service, tool, account string) {
	if _, err := d.record(ctx, a.RunId, &notice.Notice{Kind: notice.Notify, Title: say.Say("A call ran without asking: {service}", serviceAs(service, account)),
		Body:    say.Say("{agent} used {tool}, as you allowed. The Knowledge panel takes it back.", a.Name, strings.ReplaceAll(tool, "_", " ")),
		AgentID: a.Id, Tab: notice.TabOverview, Tag: "connector-allowed-ran:" + ids.New("", 6)}); err != nil {
		d.log.Warn("recording a call made on a permission", "err", err)
	}
}
