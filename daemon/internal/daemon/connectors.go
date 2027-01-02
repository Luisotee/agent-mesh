package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/connectors"
	"github.com/Luisotee/agent-mesh/daemon/internal/ids"
	"github.com/Luisotee/agent-mesh/daemon/internal/notice"
	"github.com/Luisotee/agent-mesh/daemon/internal/remote"
	"github.com/Luisotee/agent-mesh/daemon/internal/say"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// The user's connected services (Gmail, Google Calendar, Drive, Docs, Sheets, Slides, Todoist). The knowledge home
// signs in to each service's own MCP server (internal/connectors) and makes every call; an agent of any CLI asks for
// one through `mesh connector call`. The sign-in is sealed as a secret is, in a table of its own so that no secret
// command reaches it, and no RPC returns it. The home decides for each call whether it runs now or waits for the user;
// a waiting call is kept on the host of the agent that made it (connector_requests.go). The user may sign in to several
// accounts of a service and says which project's agents use which (connector_access.go).

const (
	signInKeep       = 10 * time.Minute
	connectorWait    = 10 * time.Second // how long starting an agent waits for the home's answer about what is connected
	connectorRetry   = 30 * time.Second // how long a home that gave none is not waited for again
	connectorKeep    = time.Minute      // how long another host's answer about what is connected is used before it is asked again
	connectorTools   = time.Hour
	connectorArgsMax = 40 << 20 // a file's bytes travel in the arguments
	connectorLogKeep = 90 * 24 * time.Hour
	connectorSealed  = "oauth"
)

// connectorState is what is known in memory. A restart forgets the sign-ins under way.
type connectorState struct {
	tokenMu sync.Mutex // one refresh at a time: a refresh token may work only once

	// change is held alone by an approved call from its last look at what it is about until its answer, so no agent's
	// change slips in between; the calls that change something without an approval share it.
	change sync.RWMutex

	mu      sync.Mutex
	signIns map[string]*signIn
	tools   map[string]toolList
	list    *connSnap // the home's last answer, on a host that is not the home
	listAt  time.Time
	listOf  string // the home that gave it
	away    error  // why the last try to ask a home failed: nil when it answered
	awayAt  time.Time
	awayOf  string
}

type signIn struct {
	flow     *connectors.SignIn
	provider string
	by       string
	at       time.Time
	renew    string // the id of the account it signs in again: another address is then refused
	name     string // the name the user gave a new one
	access   *accessAsk
	done     *v1.FinishConnectorResponse // what it gave, for who waits for it
	failed   string                      // why it last failed
}

type toolList struct {
	at    time.Time
	tools []connectors.Tool
}

// ── who may use them ──

// connectorHolder reports whether an agent may be given the user's connected services at all: a root, worker or
// researcher of the user's own run, on a model `models.training` allows to see what is the user's alone. A run opened
// on a recording counts as any other here (it reads and drafts), and never approves.
func (d *Daemon) connectorHolder(r store.Reader, a *v1.Agent) bool {
	if a == nil || a.Peer || d.guestBarred(r, a) {
		return false
	}
	switch a.Role {
	case v1.AgentRole_AGENT_ROLE_ROOT, v1.AgentRole_AGENT_ROLE_WORKER, v1.AgentRole_AGENT_ROLE_RESEARCHER:
		return !d.freeAgent(a) || d.trainingAcceptAll(r)
	}
	return false
}

// connCaller is who asks for a call.
type connCaller struct {
	name     string
	agent    *v1.Agent // nil for a person's device and for another host
	host     bool
	readOnly bool
	lead     bool
}

func (d *Daemon) connectorCaller(ctx context.Context, r store.Reader) (connCaller, error) {
	a := auth.ActorFrom(ctx)
	if a == nil {
		return connCaller{}, connect.NewError(connect.CodeUnauthenticated, errors.New("no actor"))
	}
	switch a.Class {
	case v1.ActorClass_ACTOR_CLASS_DEVICE:
		return connCaller{name: a.Name}, nil
	case v1.ActorClass_ACTOR_CLASS_READ_ONLY_DEVICE:
		return connCaller{name: a.Name, readOnly: true}, nil
	case v1.ActorClass_ACTOR_CLASS_HOST:
		if local, _, err := d.knowledgeHome(r); err != nil || !local {
			return connCaller{}, denied("this host is not the home of the connected services")
		}
		if owned, _ := r.HostOwned(a.Id); !owned {
			return connCaller{}, denied("host %s is not marked as owned on this host, so it may not use its connected services (the user marks it owned in the app's Knowledge panel)", a.Name)
		}
		return connCaller{name: a.Name, host: true}, nil
	}
	me, err := r.GetAgent(a.Id)
	if err != nil || me == nil {
		return connCaller{}, denied("no agent %s", a.Id)
	}
	if !d.connectorHolder(r, me) {
		return connCaller{}, denied("this agent may not use the user's connected services: a root, worker or researcher of the user's own runs may (on a free model when `models.training` is `accept_all`; askers and reviewers never)")
	}
	_, lead := d.spokenLeadR(r, a)
	_, _, deny := target(me) // a pending reopen's list counts: `mesh plan` locks the services at once, before its turn ends
	return connCaller{name: me.Name, agent: me, readOnly: me.Role == v1.AgentRole_AGENT_ROLE_RESEARCHER || deny,
		lead: lead}, nil
}

// connectorGranted reports whether an agent may use one service: a root any, another only what it was given.
func connectorGranted(a *v1.Agent, service string) bool {
	return a.Role == v1.AgentRole_AGENT_ROLE_ROOT || slices.Contains(a.Connectors, service)
}

// ── what is connected ──

// connectorsNow lists the services from the home. On another host the last answer is used for a minute, and for longer
// when the home does not answer.
func (d *Daemon) connectorsNow(ctx context.Context, r store.Reader) (*connSnap, error) {
	local, home, err := d.knowledgeHome(r)
	if err != nil {
		return nil, err
	}
	if local {
		return d.homeSnap(r, d.daemonID)
	}
	list, at := d.lastConnectors(home)
	if d.now().Sub(at) < connectorKeep {
		return list, nil
	}
	fwd := &v1.ListConnectorsRequest{}
	_, err = d.atHome(ctx, func(ctx context.Context, c *remote.Client) error {
		resp, err := c.Mesh.ListConnectors(ctx, connect.NewRequest(fwd))
		if err == nil {
			list = &connSnap{connectors: resp.Msg.Connectors, accounts: resp.Msg.Accounts, access: resp.Msg.Access, replace: resp.Msg.ReplaceClaude, allowed: resp.Msg.Allowed}
		}
		return err
	})
	c := connect.CodeOf(err)
	if err != nil && c == connect.CodeUnimplemented {
		err = failedPrecondition("home host %s runs an agent-mesh too old for connected services: update it (%v)", home.GetName(), err)
	}
	if !errors.Is(ctx.Err(), context.Canceled) { // a caller that left says nothing about the home
		d.conns.mu.Lock()
		d.conns.away, d.conns.awayAt, d.conns.awayOf = err, d.now(), home.GetId()
		d.conns.mu.Unlock()
	}
	if err != nil && isHomeUnreachable(err) && !at.IsZero() {
		return list, nil
	}
	if err != nil && c != connect.CodePermissionDenied && c != connect.CodeUnauthenticated && c != connect.CodeUnimplemented {
		return nil, err
	}
	at = d.now()
	if err != nil { // a home that refuses this host, or knows no services, has nothing for it any more
		list, at = &connSnap{}, time.Time{}
	}
	d.conns.mu.Lock()
	d.conns.list, d.conns.listAt, d.conns.listOf = list, at, home.GetId()
	d.conns.mu.Unlock()
	return list, err
}

// connectorsSoon is connectorsNow for starting an agent, which a home that is away must not hold up: it waits
// connectorWait at most, and not again within connectorRetry.
func (d *Daemon) connectorsSoon(ctx context.Context, r store.Reader) (*connSnap, error) {
	if away, since := d.homeAway(r); away != nil && since < connectorRetry {
		if _, home, err := d.knowledgeHome(r); err == nil {
			if list, at := d.lastConnectors(home); !at.IsZero() {
				return list, nil
			}
		}
		return nil, away
	}
	ctx, cancel := context.WithTimeout(ctx, connectorWait)
	defer cancel()
	return d.connectorsNow(ctx, r)
}

// homeAway is why this host's home did not say what is connected when last asked, and how long ago that was. Nil when
// it answered, was not asked yet, or is this host.
func (d *Daemon) homeAway(r store.Reader) (why error, since time.Duration) {
	local, home, err := d.knowledgeHome(r)
	if err != nil || local {
		return err, 0
	}
	d.conns.mu.Lock()
	defer d.conns.mu.Unlock()
	if d.conns.awayOf != home.GetId() {
		return nil, 0
	}
	return d.conns.away, d.now().Sub(d.conns.awayAt)
}

// servicesUnknown reports whether this host has no answer from its home about what is connected, not even an old one.
func (d *Daemon) servicesUnknown(r store.Reader) bool {
	local, home, err := d.knowledgeHome(r)
	if err != nil || local {
		return err != nil
	}
	_, at := d.lastConnectors(home)
	return at.IsZero()
}

// lastConnectors is what this home last answered: nothing, when the answer kept is another home's.
func (d *Daemon) lastConnectors(home *v1.Host) (*connSnap, time.Time) {
	d.conns.mu.Lock()
	defer d.conns.mu.Unlock()
	if d.conns.listOf != home.GetId() || d.conns.list == nil {
		return &connSnap{}, time.Time{}
	}
	return d.conns.list, d.conns.listAt
}

// lastSnap is what is connected as last known, asking nobody: for the text agents read, and for starting them.
func (d *Daemon) lastSnap(r store.Reader) *connSnap {
	local, home, err := d.knowledgeHome(r)
	if err != nil {
		return nil
	}
	if local {
		snap, _ := d.homeSnap(r, d.daemonID)
		return snap
	}
	snap, _ := d.lastConnectors(home)
	return snap
}

// servicesFor are the connected services one agent's project may use, for the text about it: what it was given stays in
// it while the home has not said what is connected.
func (d *Daemon) servicesFor(r store.Reader, a *v1.Agent) []*v1.Connector {
	list := slices.DeleteFunc(slices.Clone(d.lastSnap(r).forProject(projectOf(a))), func(c *v1.Connector) bool { return !c.Connected })
	if len(list) == 0 && d.servicesUnknown(r) {
		list = append(list, asConnected(a.Connectors)...)
	}
	return list
}

// atHome runs fn against the home, under this host's own link rather than a caller's lease (a lease gives none of the
// services). sent says whether fn got as far as the home.
func (d *Daemon) atHome(ctx context.Context, fn func(ctx context.Context, c *remote.Client) error) (sent bool, err error) {
	_, err = d.withHome(auth.WithActor(ctx, nil), d.store.Read(ctx), func(ctx context.Context, c *remote.Client) error {
		sent = true
		return fn(ctx, c)
	})
	return sent, err
}

// ListConnectors lists the services and which are connected, with the accounts: all of them and the rules for the user,
// what its project may use for an agent.
func (d *Daemon) ListConnectors(ctx context.Context, _ *connect.Request[v1.ListConnectorsRequest]) (*connect.Response[v1.ListConnectorsResponse], error) {
	r := d.store.Read(ctx)
	who, err := d.connectorCaller(ctx, r)
	if err != nil {
		return nil, err
	}
	var snap *connSnap
	if who.host {
		id, _ := d.callerHost(ctx, r)
		snap, err = d.homeSnap(r, id)
	} else {
		snap, err = d.connectorsNow(ctx, r)
	}
	if err != nil {
		return nil, err
	}
	out := &v1.ListConnectorsResponse{Accounts: snap.accounts, Access: snap.access, ReplaceClaude: snap.replace}
	if out.Allowed, err = allowedFor(r, snap, who, d.daemonID); err != nil {
		return nil, err
	}
	list := snap.connectors
	if who.agent != nil {
		project := projectOf(who.agent)
		list, out.Accounts, out.Access = snap.forProject(project), snap.reach(project), nil
	}
	for _, c := range list {
		view := &v1.Connector{Service: c.Service, Title: c.Title, About: c.About, Provider: c.Provider, Connected: c.Connected,
			Account: c.Account, Broken: c.Broken, Granted: c.Connected && (who.agent == nil || connectorGranted(who.agent, c.Service))}
		out.Connectors = append(out.Connectors, view)
	}
	return connect.NewResponse(out), nil
}

// ── signing in ──

// connectorUser admits the user's own device, here or behind an owned host that checked it, for what stays theirs.
//
// A lead may too at its level (trust.go): it is returned on its own host, which counts and records the act. The home, told
// of one by its host (forwardedLead), checks that the user trusts their agents there.
func (d *Daemon) connectorUser(ctx context.Context, r store.Reader, level trustLevel, forwarded, forwardedLead string) (by string, local bool, lead *v1.Agent, err error) {
	a := auth.ActorFrom(ctx)
	local, _, err = d.knowledgeHome(r)
	if err != nil {
		return "", false, nil, err
	}
	switch {
	case a != nil && IsAgent(a.Class) && level != byUser && forwarded == "" && forwardedLead == "":
		if lead, err = d.mayTrust(ctx, level); err != nil {
			return "", false, nil, err
		}
		return "lead " + a.Name, local, lead, nil
	case a != nil && a.Class == v1.ActorClass_ACTOR_CLASS_HOST && forwarded == "" && forwardedLead != "" && local && level != byUser:
		if owned, _ := r.HostOwned(a.Id); owned && d.settingBool(r, trustKey) {
			return forwardedLead + " (through host " + a.Name + ")", true, nil, nil
		}
	case a != nil && a.Class == v1.ActorClass_ACTOR_CLASS_DEVICE && forwarded == "":
		return a.Name, local, nil, nil
	case a != nil && a.Class == v1.ActorClass_ACTOR_CLASS_HOST && forwarded != "" && local:
		if owned, _ := r.HostOwned(a.Id); owned {
			return forwarded + " (through host " + a.Name + ")", true, nil, nil
		}
	}
	return "", false, nil, denied("only the user, or a lead they trust and asked, connects or disconnects an account")
}

// ConnectConnector begins a sign-in. This host listens on a loopback address for the browser's return, so a browser on
// this machine finishes by itself; the home keeps what the sign-in needs to be finished.
func (d *Daemon) ConnectConnector(ctx context.Context, req *connect.Request[v1.ConnectConnectorRequest]) (*connect.Response[v1.ConnectConnectorResponse], error) {
	m := req.Msg
	r := d.store.Read(ctx)
	by, local, lead, hostID, host, err := d.accessCaller(ctx, r, m.ForwardedDevice, m.ForwardedLead)
	if err != nil {
		return nil, err
	}
	if m.SendMail && (lead != nil || m.ForwardedLead != "") {
		return nil, denied(sendMailUsers)
	}
	if m.ForwardedDevice != "" || m.ForwardedLead != "" {
		return d.beginSignIn(ctx, r, m, by, hostID, host, m.RedirectUri)
	}
	if m.RedirectUri != "" || len(m.ProjectPaths) > 0 {
		return nil, invalid("the return address and the projects' folders are set by meshd")
	}
	paths, err := d.ruleProjects(ctx, r, m.Project)
	if err != nil {
		return nil, err
	}
	m.ProjectPaths = paths
	if !local && (m.Name != "" || len(paths) > 0 || m.OtherProjects) {
		if err := d.oldHome(ctx, r); err != nil { // it would put this account in the place of the one it has
			return nil, err
		}
	}
	if err := d.takeTrust(ctx, lead); err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	redirect := "http://" + ln.Addr().String() + "/connector"
	var out *connect.Response[v1.ConnectConnectorResponse]
	if local {
		out, err = d.beginSignIn(ctx, r, m, by, hostID, host, redirect)
	} else {
		_, err = d.atHome(ctx, func(ctx context.Context, c *remote.Client) error {
			var err error
			out, err = c.Mesh.ConnectConnector(ctx, connect.NewRequest(&v1.ConnectConnectorRequest{Meta: m.Meta, Provider: m.Provider,
				ClientId: m.ClientId, ClientSecret: m.ClientSecret, ClientSecretName: m.ClientSecretName, ForwardedDevice: ifUser(lead, by), ForwardedLead: ifLead(lead, by), RedirectUri: redirect,
				Name: m.Name, ProjectPaths: paths, OtherProjects: m.OtherProjects, Service: m.Service, ReadOnly: m.ReadOnly, SendMail: m.SendMail}))
			return err
		})
	}
	if err != nil {
		ln.Close()
		return nil, err
	}
	id := out.Msg.Id
	if !d.goBG(func() { d.awaitSignIn(ln, id, by) }) {
		ln.Close()
		return nil, connect.NewError(connect.CodeUnavailable, errors.New("meshd is stopping"))
	}
	if lead != nil {
		d.tellTrust(ctx, lead, say.Say("{agent} started connecting a {provider} account", lead.Name, plain(m.Provider)), say.Say("Undo: disconnect it in the Knowledge panel."), false)
	}
	return out, nil
}

// ifUser and ifLead name who a call to the home is for: the user's device, or the lead that acts on their trust.
func ifUser(lead *v1.Agent, by string) string {
	if lead != nil {
		return ""
	}
	return by
}

func ifLead(lead *v1.Agent, by string) string {
	if lead == nil {
		return ""
	}
	return by
}

// sendMailUsers refuses a lead the rule that lets a project's agents send mail unasked: it has no daily limit and covers
// leads nobody asked for anything.
const sendMailUsers = "letting a project send mail without asking (--send-mail) stays for the user, in the app's Knowledge panel: a lead sends by itself while the user lets it (`" + sendKey + "`)"

// beginSignIn starts the flow on the home.
func (d *Daemon) beginSignIn(ctx context.Context, r store.Reader, m *v1.ConnectConnectorRequest, by, hostID, host, redirect string) (*connect.Response[v1.ConnectConnectorResponse], error) {
	if u, err := url.Parse(redirect); err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.User != nil {
		return nil, invalid("a sign-in returns to 127.0.0.1")
	}
	prov := strings.ToLower(strings.TrimSpace(m.Provider))
	if s, ok := connectors.Find(prov); ok {
		prov = s.Provider // `mesh connector connect gmail` means the account behind it
	}
	rows, err := r.Connectors()
	if err != nil {
		return nil, err
	}
	// The account it signs in again: the one the name says, or for its client alone the only one there is.
	name := strings.ToLower(strings.TrimSpace(m.Name))
	var again, client store.ConnectorRow
	same := slices.DeleteFunc(slices.Clone(rows), func(row store.ConnectorRow) bool { return row.Provider != prov })
	for _, row := range rows {
		if name == "" || row.Name != name && !strings.EqualFold(row.Account, name) {
			continue
		}
		if row.Provider == prov {
			again, client, name = row, row, ""
			break
		}
		if row.Name == name {
			return nil, invalid("%s already has the name %s: choose another", connectedAs(row.Name, row.Account)+" at "+row.Provider, name)
		}
	}
	if name != "" {
		if err := checkAccountName(name, prov); err != nil {
			return nil, err
		}
	}
	if again.ID == "" && len(same) == 1 {
		client = same[0]
	}
	ask, err := d.accessAskOf(r, prov, hostID, host, m.ProjectPaths, nil, m.OtherProjects, m.Service, m.ReadOnly, m.SendMail)
	if err != nil {
		return nil, err
	}
	if len(ask.rules) == 0 && (len(m.Service) > 0 || m.ReadOnly) {
		return nil, invalid("--service and --read-only are for the projects named with them: --project <repo or super project>, or --other-projects")
	}
	id, secret := strings.TrimSpace(m.ClientId), strings.TrimSpace(m.ClientSecret)
	if prov == connectors.Google {
		if name := strings.TrimSpace(m.ClientSecretName); name != "" {
			if id, secret, err = d.storedClient(r, name); err != nil {
				return nil, err
			}
		} else if id == "" {
			if client.ID == "" && len(same) > 1 {
				return nil, invalid("there are several %s accounts: say which one to sign in again with --name, or give the client of a new one", prov)
			}
			g, _, err := d.connectorGrant(r, client.ID)
			if err != nil {
				return nil, invalid("give the OAuth client of your own Google project: --client-id, and its secret when asked (docs/configuration.md, \"Connected services\", says how to make one)")
			}
			id, secret = g.ClientID, g.ClientSecret
		}
		if !strings.HasSuffix(id, ".apps.googleusercontent.com") || secret == "" {
			return nil, invalid("a Google client has an id that ends in .apps.googleusercontent.com, and a secret")
		}
	}
	flow, err := connectors.Start(ctx, prov, id, secret, redirect, again.Account)
	if err != nil {
		return nil, failedPrecondition("%v", err)
	}
	now := d.now()
	s := &signIn{flow: flow, provider: prov, by: by, at: now, renew: again.ID, name: name, access: ask}
	sid := ids.New("cn", 10)
	d.conns.mu.Lock()
	defer d.conns.mu.Unlock()
	for k, v := range d.conns.signIns {
		if now.Sub(v.at) > signInKeep {
			delete(d.conns.signIns, k)
		}
	}
	open := 0
	for _, v := range d.conns.signIns {
		if v.done == nil {
			open++
		}
	}
	if open >= 10 {
		return nil, failedPrecondition("ten sign-ins are already under way: finish one, or wait ten minutes")
	}
	if d.conns.signIns == nil {
		d.conns.signIns = map[string]*signIn{}
	}
	d.conns.signIns[sid] = s
	out := &v1.ConnectConnectorResponse{Id: sid, Url: flow.URL, Waits: true}
	if ask.send {
		out.Note = sendWarning(orDefault(name, orDefault(again.Name, "this account")))
	}
	return connect.NewResponse(out), nil
}

// storedClient reads a Google client from a stored `env` secret: the file Google downloads, or its two fields alone.
func (d *Daemon) storedClient(r store.Reader, name string) (id, secret string, err error) {
	info, v, err := d.openSecret(r, name)
	if err != nil {
		return "", "", err
	}
	defer v.wipe()
	if info.Kind != "env" && info.Kind != "file" {
		return "", "", invalid("%s is a %s secret, not a client's JSON", name, info.Kind)
	}
	type client struct {
		ID     string `json:"client_id"`
		Secret string `json:"client_secret"`
	}
	var c struct {
		client
		Installed client `json:"installed"`
	}
	if json.Unmarshal(v.expose(), &c) != nil { // the error could quote the value
		return "", "", invalid("the secret %s is not a client's JSON", name)
	}
	if c.Installed.ID != "" {
		return c.Installed.ID, c.Installed.Secret, nil
	}
	return c.ID, c.Secret, nil
}

// awaitSignIn serves the loopback address a sign-in returns to, until it came back or its time is up.
func (d *Daemon) awaitSignIn(ln net.Listener, id, by string) {
	ctx, cancel := d.stopCtx()
	defer cancel()
	ctx, stop := context.WithTimeout(ctx, signInKeep)
	defer stop()
	host := ln.Addr().String()
	srv := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		if q.Method != http.MethodGet || q.Host != host || q.URL.Path != "/connector" {
			http.NotFound(w, q)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		done, err := d.finishSignIn(q.Context(), id, "http://"+host+q.URL.RequestURI(), by)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprintf(w, "agent-mesh: not connected. %s\n", connectWords(err)) //nolint:gosec // G705: plain text, never sniffed as HTML
			return
		}
		as := ""
		if a := done.Account; a != nil {
			as = " as " + connectedAs(a.Name, a.Address)
		}
		fmt.Fprintf(w, "agent-mesh: connected %s%s. You can close this tab.\n", strings.Join(serviceTitles(done.Connectors), ", "), as)
		stop()
	})}
	go func() { _ = srv.Serve(ln) }()
	<-ctx.Done()
	sctx, scancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer scancel()
	_ = srv.Shutdown(sctx)
}

func serviceTitles(list []*v1.Connector) []string {
	var out []string
	for _, c := range list {
		if c.Connected {
			out = append(out, c.Title)
		}
	}
	return out
}

func connectWords(err error) string {
	var ce *connect.Error
	if errors.As(err, &ce) {
		return ce.Message()
	}
	return err.Error()
}

// FinishConnector finishes a sign-in from the address its browser ended on.
func (d *Daemon) FinishConnector(ctx context.Context, req *connect.Request[v1.FinishConnectorRequest]) (*connect.Response[v1.FinishConnectorResponse], error) {
	m := req.Msg
	by, _, _, err := d.connectorUser(ctx, d.store.Read(ctx), byUser, m.ForwardedDevice, "")
	if err != nil {
		return nil, err
	}
	out, err := d.finishSignIn(ctx, strings.TrimSpace(m.Id), strings.TrimSpace(m.Url), by)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(out), nil
}

// finishSignIn exchanges the code for the sign-in and seals it, on the home. With no address it says how the sign-in
// stands.
func (d *Daemon) finishSignIn(ctx context.Context, id, back, by string) (*v1.FinishConnectorResponse, error) {
	r := d.store.Read(ctx)
	local, _, err := d.knowledgeHome(r)
	if err != nil {
		return nil, err
	}
	if !local {
		var out *v1.FinishConnectorResponse
		_, err := d.atHome(ctx, func(ctx context.Context, c *remote.Client) error {
			resp, err := c.Mesh.FinishConnector(ctx, connect.NewRequest(&v1.FinishConnectorRequest{Id: id, Url: back, ForwardedDevice: by}))
			if err == nil {
				out = resp.Msg
			}
			return err
		})
		if back != "" {
			d.servicesChanged()
		}
		return out, err
	}
	d.conns.mu.Lock()
	s := d.conns.signIns[id]
	var done *v1.FinishConnectorResponse
	failed := ""
	if s != nil {
		done, failed = s.done, s.failed
	}
	d.conns.mu.Unlock()
	switch {
	case s == nil || done == nil && d.now().Sub(s.at) > signInKeep:
		return nil, notFound("no sign-in %q is under way (one lasts ten minutes): start again with `mesh connector connect`", id)
	case done != nil:
		return done, nil
	case back == "" && failed != "":
		return nil, failedPrecondition("%s", failed)
	case back == "":
		return &v1.FinishConnectorResponse{Pending: true}, nil
	}
	// The code works once: what the exchange gives is kept even if the browser goes away.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 60*time.Second)
	defer cancel()
	g, err := s.flow.Finish(ctx, back)
	if errors.Is(err, connectors.ErrOtherSignIn) { // it says nothing about this one
		return nil, failedPrecondition("%v", err)
	}
	if err != nil {
		err = failedPrecondition("%v", err)
	} else {
		done, err = d.keepSignIn(ctx, s, g)
	}
	d.conns.mu.Lock()
	defer d.conns.mu.Unlock()
	if err != nil {
		s.failed = connectWords(err)
		return nil, err
	}
	s.done, s.failed = done, ""
	d.conns.tools = nil
	d.log.Info("connected an account", "provider", g.Provider, "name", done.Account.GetName(), "by", by)
	return done, nil
}

// keepSignIn stores what a sign-in gave: in the account of its address, or as a new account.
func (d *Daemon) keepSignIn(ctx context.Context, s *signIn, g *connectors.Grant) (*v1.FinishConnectorResponse, error) {
	if g.Account == "" {
		address, err := connectors.Address(ctx, g.Provider, func(context.Context, string) (string, error) { return g.AccessToken, nil })
		if err != nil {
			d.log.Warn("the service did not say whose account a sign-in is", "provider", g.Provider, "err", err)
		}
		g.Account = address
	}
	d.fillAddresses(ctx, g.Provider)
	d.conns.tokenMu.Lock()
	defer d.conns.tokenMu.Unlock()
	rows, err := d.store.Read(ctx).Connectors()
	if err != nil {
		return nil, err
	}
	var same []store.ConnectorRow
	renew, others := -1, false // others: another account of the service works
	for _, row := range rows {
		if row.Provider != g.Provider {
			continue
		}
		same = append(same, row)
		if row.ID == s.renew || s.renew == "" && g.Account != "" && strings.EqualFold(row.Account, g.Account) {
			renew = len(same) - 1
		}
	}
	if s.renew == "" && renew < 0 && s.name == "" && len(same) == 1 && (same[0].Account == "" || g.Account == "") {
		renew = 0 // one side has no address to compare: the one account there is, signed in again
	}
	row := store.ConnectorRow{Provider: g.Provider}
	var note []string
	switch {
	case s.renew != "" && renew < 0:
		return nil, failedPrecondition("the account this signs in again was forgotten meanwhile: start again")
	case renew >= 0:
		row = same[renew]
		me := connectedAs(row.Name, row.Account)
		if s.name != "" {
			return nil, failedPrecondition("you signed in as %s, which is connected already as %s. Nothing was changed: start again and choose the other account in the browser", g.Account, row.Name)
		}
		if row.Account != "" && !strings.EqualFold(row.Account, g.Account) && (s.renew != "" || g.Account != "") {
			return nil, failedPrecondition("you signed in as %s, and this was for %s. Nothing was changed: start again and choose that account in the browser", orDefault(g.Account, "an account the service does not name"), me)
		}
		if row.Account == "" && g.Account != "" && slices.ContainsFunc(same, func(o store.ConnectorRow) bool { return o.ID != row.ID && strings.EqualFold(o.Account, g.Account) }) {
			return nil, failedPrecondition("you signed in as %s, which is connected already under another name. Nothing was changed: start again and choose the other account in the browser", g.Account)
		}
	default:
		if g.Account == "" && len(same) > 0 {
			return nil, failedPrecondition("the service did not say whose account this is, so it can't be told from the one connected already. Nothing was changed")
		}
		// Never an id that was in use before: a call may still wait for the account that had it.
		row.ID, row.Name = ids.New("ca", 8), s.name
		if row.Name == "" {
			row.Name = newAccountName(rows, g.Provider, g.Account)
		} else if slices.ContainsFunc(rows, func(o store.ConnectorRow) bool { return o.Name == row.Name }) {
			return nil, failedPrecondition("another account took the name %s meanwhile: start again", row.Name)
		}
	}
	for _, o := range same {
		others = others || o.ID != row.ID // a signed-out one too: it was kept for the projects it is limited to
	}
	ask := s.access
	if renew < 0 && len(ask.rules) == 0 {
		if others {
			note = append(note, "No agent may use "+row.Name+" yet: say which projects may, with `mesh connector access "+row.Name+" --project <repo or super project>` (or --other-projects), or in the app's Knowledge panel.")
		} else {
			ask = &accessAsk{rules: []store.ConnectorRule{{Project: anyProject}}}
		}
	}
	if g.Account == "" {
		g.Account = row.Account
	}
	if err := d.putGrant(ctx, &row, g, ask); err != nil {
		return nil, err
	}
	a := accountOf(row)
	out := &v1.FinishConnectorResponse{Account: a, Note: strings.Join(note, "\n")}
	for _, c := range servicesOf([]*v1.ConnectorAccount{a}) {
		if c.Provider == g.Provider {
			out.Connectors = append(out.Connectors, c)
		}
	}
	return out, nil
}

// fillAddresses asks a service for the address of an account that was connected before agent-mesh kept it.
func (d *Daemon) fillAddresses(ctx context.Context, provider string) {
	rows, err := d.store.Read(ctx).Connectors()
	if err != nil {
		return
	}
	for _, row := range rows {
		if row.Provider != provider || row.Account != "" || row.Broken != "" {
			continue
		}
		address, err := connectors.Address(ctx, provider, d.connectorTokens(row.ID))
		if err != nil || address == "" {
			continue
		}
		d.conns.tokenMu.Lock()
		g, now, err := d.connectorGrant(d.store.Read(ctx), row.ID)
		if err == nil {
			g.Account = address
			err = d.putGrant(ctx, &now, g, nil)
		}
		d.conns.tokenMu.Unlock()
		if err != nil {
			d.log.Warn("keeping an account's address", "provider", provider, "err", err)
		}
	}
}

// DisconnectConnector withdraws an account's sign-in at the service and forgets it.
func (d *Daemon) DisconnectConnector(ctx context.Context, req *connect.Request[v1.DisconnectConnectorRequest]) (*connect.Response[v1.DisconnectConnectorResponse], error) {
	m := req.Msg
	r := d.store.Read(ctx)
	by, local, lead, err := d.connectorUser(ctx, r, byWord, m.ForwardedDevice, m.ForwardedLead)
	if err != nil {
		return nil, err
	}
	if err := d.takeTrust(ctx, lead); err != nil {
		return nil, err
	}
	tell := func() {
		if lead != nil {
			d.tellTrust(ctx, lead, say.Say("{agent} disconnected the account {account}", lead.Name, plain(m.Provider)), say.Say("To have it back, sign in again in the Knowledge panel."), true)
		}
	}
	if !local {
		provider := m.Provider
		snap, err := d.connectorsNow(ctx, r)
		if err != nil {
			return nil, err
		}
		if snap.old() { // it knows an account by its service only
			i := slices.IndexFunc(snap.connectors, func(c *v1.Connector) bool {
				return c.Connected && (strings.EqualFold(c.Provider, provider) || c.Account != "" && strings.EqualFold(c.Account, provider))
			})
			if i < 0 {
				return nil, notFound("no connected account %q (`mesh connector` lists them)", connectors.Clean(provider))
			}
			provider = snap.connectors[i].Provider
		}
		var out *connect.Response[v1.DisconnectConnectorResponse]
		_, err = d.atHome(ctx, func(ctx context.Context, c *remote.Client) error {
			var err error
			out, err = c.Mesh.DisconnectConnector(ctx, connect.NewRequest(&v1.DisconnectConnectorRequest{Meta: m.Meta, Provider: provider, Forget: m.Forget, ForwardedDevice: ifUser(lead, by), ForwardedLead: ifLead(lead, by)}))
			return err
		})
		if err == nil {
			tell()
		}
		d.servicesChanged()
		return out, err
	}
	d.conns.tokenMu.Lock()
	defer d.conns.tokenMu.Unlock()
	rows, err := r.Connectors()
	if err != nil {
		return nil, err
	}
	row, err := findAccount(rows, m.Provider)
	if err != nil {
		return nil, err
	}
	rules, err := r.ConnectorRules()
	if err != nil {
		return nil, err
	}
	// Where another account could take its place, or a project was given this one, the account stays listed as signed
	// out: what used it gets an error, never the other one.
	keep := !m.Forget && (slices.ContainsFunc(rows, func(o store.ConnectorRow) bool { return o.ID != row.ID && o.Provider == row.Provider }) ||
		slices.ContainsFunc(rules, func(c store.ConnectorRule) bool { return c.AccountID == row.ID && c.Project != anyProject }))
	out := &v1.DisconnectConnectorResponse{}
	if len(row.Sealed) > 0 {
		g, _, err := d.connectorGrant(r, row.ID)
		if err == nil {
			err = g.Revoke(ctx)
		}
		if err != nil {
			out.Note = "agent-mesh forgot the sign-in, but could not withdraw it at the service: remove agent-mesh's access in your account's settings there too"
		}
	} else if keep {
		return nil, failedPrecondition("%s is signed out already: --forget also drops it and which projects may use it", row.Name)
	}
	if err := d.store.Write(ctx, auth.ActorFrom(ctx), "", func(t *store.Tx) error {
		if !keep {
			return t.DeleteConnector(row.ID)
		}
		row.Sealed, row.KeyID, row.Broken = nil, "", signedOut+": connect it again"
		return t.PutConnector(row)
	}); err != nil {
		return nil, err
	}
	if keep {
		out.Note = strings.TrimSpace(out.Note + "\n" + row.Name + " stays listed as signed out, so the projects that use it get an error and not another account. `mesh connector disconnect " + row.Name + " --forget` drops it and its rules.")
	}
	tell()
	d.log.Info("disconnected an account", "provider", row.Provider, "name", row.Name, "forgotten", !keep, "by", by)
	return connect.NewResponse(out), nil
}

// ── the sign-in, on the home ──

// connectorGrant opens an account's sign-in.
func (d *Daemon) connectorGrant(r store.Reader, id string) (*connectors.Grant, store.ConnectorRow, error) {
	rows, err := r.Connectors()
	if err != nil {
		return nil, store.ConnectorRow{}, err
	}
	for _, row := range rows {
		if row.ID != id {
			continue
		}
		if len(row.Sealed) == 0 {
			return nil, row, failedPrecondition("%s is signed out: the user connects it again", connectedAs(row.Name, row.Account))
		}
		box, err := d.loadSecretBox(r, false)
		if err != nil {
			return nil, row, err
		}
		if box.id != row.KeyID {
			return nil, row, failedPrecondition("the sign-in of %s was sealed under another key than this host's secrets.key: the user connects it again (`mesh connector connect %s --name %s`)", row.Name, row.Provider, row.Name)
		}
		v, err := box.open(row.ID, connectorSealed, row.Sealed)
		if err != nil {
			return nil, row, err
		}
		defer v.wipe()
		g := &connectors.Grant{}
		if json.Unmarshal(v.expose(), g) != nil {
			return nil, row, failedPrecondition("the stored sign-in of %s can't be read: the user connects it again", row.Name)
		}
		return g, row, nil
	}
	return nil, store.ConnectorRow{}, failedPrecondition("that account is not connected any more")
}

func notConnected(provider string) error {
	return failedPrecondition("no %s account is connected: a lead the user trusts and asked starts it (`mesh connector connect %s`), else the user connects it in the app's Knowledge panel", provider, provider)
}

// putGrant seals a sign-in into its account's row, with the rules that come with it. The caller holds tokenMu.
func (d *Daemon) putGrant(ctx context.Context, row *store.ConnectorRow, g *connectors.Grant, ask *accessAsk) error {
	box, err := d.loadSecretBox(d.store.Read(ctx), true)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(g) //nolint:gosec // G117: sealed two lines below, and wiped
	if err != nil {
		return err
	}
	defer wipeBytes(raw)
	if row.Sealed, err = box.seal(row.ID, connectorSealed, raw); err != nil {
		return err
	}
	row.KeyID, row.Account, row.Scopes, row.Broken = box.id, g.Account, strings.Join(g.Scopes, " "), ""
	return d.store.Write(ctx, nil, "", func(t *store.Tx) error {
		if err := t.PutConnector(*row); err != nil || ask == nil {
			return err
		}
		return ask.save(t, row.ID)
	})
}

// connectorTokens gives the access tokens of an account's calls, refreshing the sign-in when it is due.
func (d *Daemon) connectorTokens(id string) connectors.Tokens {
	return func(ctx context.Context, stale string) (string, error) {
		d.conns.tokenMu.Lock()
		defer d.conns.tokenMu.Unlock()
		g, row, err := d.connectorGrant(d.store.Read(ctx), id)
		if err != nil {
			return "", err
		}
		if row.Broken != "" {
			return "", &connectors.SignedOut{Account: connectedAs(row.Name, row.Account)}
		}
		if g.AccessToken != stale && g.Fresh(d.now()) {
			return g.AccessToken, nil
		}
		// A refresh that began is finished and stored, whoever stopped waiting for it.
		ctx = context.WithoutCancel(ctx)
		if err := g.Refresh(ctx); err != nil {
			if errors.Is(err, connectors.ErrSignedOut) {
				d.connectorBroke(ctx, row)
				return "", &connectors.SignedOut{Account: connectedAs(row.Name, row.Account)}
			}
			return "", err
		}
		if err := d.putGrant(ctx, &row, g, nil); err != nil {
			return "", err
		}
		return g.AccessToken, nil
	}
}

// connectorBroke records that an account's sign-in no longer works and tells the user once.
func (d *Daemon) connectorBroke(ctx context.Context, row store.ConnectorRow) {
	why := "its sign-in was withdrawn or has lapsed: connect it again"
	if err := d.store.Write(ctx, nil, "", func(t *store.Tx) error { return t.BreakConnector(row.ID, why) }); err != nil {
		d.log.Warn("recording a broken connector", "account", row.Name, "err", err)
		return
	}
	me := connectedAs(row.Name, row.Account)
	if _, err := d.record(ctx, "", &notice.Notice{Kind: notice.Notify, Title: say.Say("Connect {account} again", me),
		Body: say.Say("Agents can't use your {provider} services as {account}: its sign-in was withdrawn or has lapsed: connect it again in the Knowledge panel, or with `mesh connector connect {with} --name {name}`.",
			row.Provider, me, row.Provider, row.Name),
		Tab: notice.TabOverview, ForUser: true, Tag: "connector:" + row.ID, Notify: true}); err != nil {
		d.log.Warn("recording a broken connector's notice", "account", row.Name, "err", err)
	}
}

// ── tools and calls, on the home ──

// homeCall is the connections of one call as one account: to its service, and to the others its lookups read.
type homeCall struct {
	d       *Daemon
	account string // its id
	open    map[string]*connectors.Session
}

func (h *homeCall) session(ctx context.Context, s connectors.Service) (*connectors.Session, error) {
	if c := h.open[s.Name]; c != nil {
		return c, nil
	}
	c, err := connectors.Open(ctx, s, h.d.connectorTokens(h.account))
	if err != nil {
		return nil, err
	}
	h.open[s.Name] = c
	return c, nil
}

func (h *homeCall) close() {
	for _, c := range h.open {
		c.Close()
	}
}

func (h *homeCall) lookup(ctx context.Context, service, tool string, args map[string]any) (map[string]any, error) {
	s, ok := connectors.Find(service)
	if !ok {
		return nil, fmt.Errorf("no service %s", service)
	}
	c, err := h.session(ctx, s)
	if err != nil {
		return nil, err
	}
	res, err := c.Call(ctx, s, tool, args, false)
	if err != nil {
		return nil, err
	}
	if res.IsError && connectors.Limited(res.Text) {
		return nil, connectors.ErrLimit
	}
	if res.IsError || res.Asked != "" || res.Data == nil {
		return nil, errors.New("the service does not show it, so it may be gone")
	}
	return res.Data, nil
}

func (h *homeCall) tools(ctx context.Context, s connectors.Service) ([]connectors.Tool, error) {
	d := h.d
	d.conns.mu.Lock()
	have := d.conns.tools[s.Name]
	d.conns.mu.Unlock()
	if d.now().Sub(have.at) < connectorTools {
		return have.tools, nil
	}
	c, err := h.session(ctx, s)
	if err != nil {
		return nil, err
	}
	list, err := c.Tools(ctx, s)
	if err != nil {
		return nil, err
	}
	d.conns.mu.Lock()
	if d.conns.tools == nil {
		d.conns.tools = map[string]toolList{}
	}
	d.conns.tools[s.Name] = toolList{at: d.now(), tools: list}
	d.conns.mu.Unlock()
	return list, nil
}

// connectedService finds a service by the name a caller gave and refuses one that is not connected.
func connectedService(list []*v1.Connector, name string) (connectors.Service, error) {
	s, ok := connectors.Find(name)
	if !ok {
		var have []string
		for _, x := range connectors.Services() {
			have = append(have, x.Name)
		}
		return s, notFound("no service %q: one of %s", connectors.Clean(name), strings.Join(have, ", "))
	}
	for _, c := range list {
		if c.Service == s.Name && c.Connected {
			return s, nil
		}
	}
	return s, notConnected(s.Provider)
}

// connectorErr gives a service's failure the code its caller acts on: nothing ran (Aborted), nobody knows
// (DeadlineExceeded), or the service said no.
func connectorErr(err error) error {
	var ce *connect.Error
	switch {
	case errors.As(err, &ce):
		return err
	case errors.Is(err, connectors.ErrDown):
		return connect.NewError(connect.CodeAborted, err)
	case errors.Is(err, connectors.ErrUnknown), errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return connect.NewError(connect.CodeDeadlineExceeded, connectors.ErrUnknown)
	}
	return failedPrecondition("%v", err)
}

// ListConnectorTools lists a service's tools in a line each, or one in full.
func (d *Daemon) ListConnectorTools(ctx context.Context, req *connect.Request[v1.ListConnectorToolsRequest]) (*connect.Response[v1.ListConnectorToolsResponse], error) {
	r := d.store.Read(ctx)
	who, err := d.connectorCaller(ctx, r)
	if err != nil {
		return nil, err
	}
	local, _, err := d.knowledgeHome(r)
	if err != nil {
		return nil, err
	}
	if !local {
		var out *connect.Response[v1.ListConnectorToolsResponse]
		_, err := d.atHome(ctx, func(ctx context.Context, c *remote.Client) error {
			var err error
			out, err = c.Mesh.ListConnectorTools(ctx, connect.NewRequest(req.Msg))
			return err
		})
		return out, err
	}
	snap, err := d.homeSnap(r, d.daemonID)
	if err != nil {
		return nil, err
	}
	s, err := connectedService(snap.connectors, req.Msg.Service)
	if err != nil {
		return nil, err
	}
	may := snap.accounts
	if who.agent != nil {
		may = snap.reach(projectOf(who.agent))
	}
	have := serving(may, s.Name)
	if len(have) == 0 {
		_, err := pickAccount(may, s, "", false)
		return nil, err
	}
	a := anyWorking(have) // the list is the same for each
	if err := accountWorks(s, a); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, connectors.CallTimeout)
	defer cancel()
	h := &homeCall{d: d, account: a.Id, open: map[string]*connectors.Session{}}
	defer h.close()
	tools, err := h.tools(ctx, s)
	if err != nil {
		return nil, connectorErr(err)
	}
	out := &v1.ListConnectorToolsResponse{}
	one := strings.TrimSpace(req.Msg.Tool)
	for _, t := range tools {
		ct := &v1.ConnectorTool{Name: t.Name, About: firstSentence(t.About), Access: connectors.Access(s.Name, t)}
		if one != "" {
			if t.Name != one {
				continue
			}
			ct.About, ct.Schema = connectors.Clean(t.About), t.Schema
		}
		out.Tools = append(out.Tools, ct)
	}
	if one != "" && len(out.Tools) == 0 {
		return nil, notFound("%s has no tool %q (`mesh connector tools %s`)", s.Title, connectors.Clean(one), s.Name)
	}
	return connect.NewResponse(out), nil
}

// anyWorking is the first account that works, else the first.
func anyWorking(list []*v1.ConnectorAccount) *v1.ConnectorAccount {
	for _, a := range list {
		if a.Broken == "" && a.Connected {
			return a
		}
	}
	return list[0]
}

// firstSentence is a tool's description in one short line.
func firstSentence(s string) string {
	s = connectors.Clean(s)
	if i := strings.Index(s, "\n"); i >= 0 {
		s = s[:i]
	}
	if i := strings.Index(s, ". "); i >= 0 {
		s = s[:i+1]
	}
	if r := []rune(s); len(r) > 160 {
		s = string(r[:160]) + "…"
	}
	return s
}

// callAtHome judges a call and makes it, or says why it waits. who is for the record; the request's host-only fields
// are the caller's own when it is this host.
func (d *Daemon) callAtHome(ctx context.Context, m *v1.CallConnectorRequest, who, hostID string) (*v1.CallConnectorResponse, error) {
	r := d.store.Read(ctx)
	snap, err := d.homeSnap(r, hostID)
	if err != nil {
		return nil, err
	}
	s, err := connectedService(snap.connectors, m.Service)
	if err != nil {
		return nil, err
	}
	// Which accounts the caller has. A host older than several accounts says neither whose device nor which project it is.
	older := !m.ByDevice && m.Project == ""
	device := m.ByDevice || older && !m.Lead && m.ApprovedBy != "" && m.Fingerprint == ""
	want, approved, fingerprint := m.Account, m.ApprovedBy, m.Fingerprint
	if rest, ok := strings.CutPrefix(fingerprint, connectorOldPref); ok {
		id, fp, _ := strings.Cut(rest, "|")
		want, fingerprint = connectorIDPref+id, fp
	}
	may := snap.accounts
	if !device {
		if older && slices.ContainsFunc(snap.access, func(a *v1.ConnectorAccess) bool { return a.ProjectId != anyProject }) {
			return nil, failedPrecondition("nothing ran: the user says which project uses which account, and this host runs an agent-mesh too old to say which project its agent works for: update it")
		}
		may = snap.reach(m.Project)
	}
	probe := serving(may, s.Name)
	if len(probe) == 0 {
		_, err := pickAccount(may, s, want, false)
		return nil, err
	}
	leads := d.settingBool(r, "connectors.leads_approve")
	if m.Lead && m.ApprovedBy != "" && !leads {
		return nil, denied("only the user approves this, in the app's Knowledge panel, unless they let leads send and share in their name (`connectors.leads_approve`)")
	}
	const spent = "the leads of this project already sent and shared as often as `" + sendDailyKey + "` allows in 24 hours"
	if m.Lead && m.ApprovedBy != "" {
		if ok, err := d.takeSend(ctx, r, hostID, m.Project); err != nil {
			return nil, err
		} else if !ok {
			return nil, denied("%s: this one waits for the user, who was told", spent)
		}
	}
	if len(m.Args) > connectorArgsMax {
		return nil, invalid("the arguments are over %d MB", connectorArgsMax>>20)
	}
	args := map[string]any{}
	if strings.TrimSpace(m.Args) != "" {
		if err := json.Unmarshal([]byte(m.Args), &args); err != nil || args == nil {
			return nil, invalid("the arguments are one JSON object (`mesh connector tools %s <tool>` shows them)", s.Name)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, connectors.CallTimeout)
	defer cancel()
	// A tool's own words say whether it only reads, which decides the account: the list, the same for each, is read as any.
	one := anyWorking(probe)
	if want != "" {
		if one, err = pickAccount(may, s, want, false); err != nil {
			return nil, err
		}
	}
	if err := accountWorks(s, one); err != nil {
		return nil, err
	}
	lister := &homeCall{d: d, account: one.Id, open: map[string]*connectors.Session{}}
	defer lister.close()
	tools, err := lister.tools(ctx, s)
	if err != nil {
		return nil, connectorErr(err)
	}
	i := slices.IndexFunc(tools, func(t connectors.Tool) bool { return t.Name == strings.TrimSpace(m.Tool) })
	if i < 0 {
		return nil, notFound("%s has no tool %q (`mesh connector tools %s`)", s.Title, connectors.Clean(m.Tool), s.Name)
	}
	t := tools[i]
	if err := connectors.CheckArgs(t, args); err != nil {
		return nil, invalid("%v", err)
	}
	reads := connectors.Access(s.Name, t) == connectors.Read
	if m.ReadOnly && !reads {
		return nil, denied("this caller only reads: %s changes something", t.Name)
	}
	acc, err := pickAccount(may, s, want, !reads)
	if err != nil {
		return nil, err
	}
	if err := accountWorks(s, acc); err != nil {
		return nil, err
	}
	h := lister
	if acc.Id != one.Id {
		h = &homeCall{d: d, account: acc.Id, open: map[string]*connectors.Session{}}
		defer h.close()
	}
	out := &v1.CallConnectorResponse{Account: connectedAs(acc.Name, acc.Address)}
	log := func(outcome, by string) { d.logConnectorCall(ctx, who, out.Account, s.Name, t.Name, outcome, by) }
	held := func(hold connectors.Hold, asked string) (*v1.CallConnectorResponse, error) {
		res, err := d.holdCall(ctx, h, s, t, args, hold, asked)
		if err != nil {
			return nil, err
		}
		log("held", "")
		res.Account, res.Hold.AccountId = out.Account, acc.Id
		if older { // it shows the user this text alone
			res.Hold.Preview = "Account: " + out.Account + "\n" + res.Hold.Preview
			res.Hold.Fingerprint = connectorOldPref + acc.Id + "|" + res.Hold.Fingerprint
		}
		return res, nil
	}
	switch {
	case reads:
	case fingerprint != "":
		d.conns.change.Lock()
		defer d.conns.change.Unlock()
	default:
		d.conns.change.RLock()
		defer d.conns.change.RUnlock()
	}
	if approved == "" {
		// What the user allowed for good: this agent's own, sent by its host, and its project's. A project's action or
		// whole service needs every project above the caller to have it too, as sending mail unasked does.
		lasting := !m.NeverUnasked && m.Project != ""
		mine := func(key string) bool { return slices.Contains(m.AllowedResources, allowKey(acc.Id, s.Name, key)) }
		thing := func(key string) bool {
			return mine(key) || lasting && projectAllows(snap.allowed, hostID, m.Project, acc.Id, key)
		}
		wide := func(key string) bool {
			return mine(key) || lasting && projectAllows(snap.allowed, hostID, m.Project, acc.Id, key) &&
				!slices.ContainsFunc(m.Above, func(p string) bool { return !projectAllows(snap.allowed, hostID, p, acc.Id, key) })
		}
		hold := connectors.Judge(ctx, s.Name, t, acc.Address, args, h.lookup, thing)
		if hold.Resource != "" && acc.Id != acc.Provider { // leave to change a file is leave as this account
			hold.Resource = acc.Id + "|" + hold.Resource
		}
		switch {
		case !reads && (wide("tool:"+s.Name+"/"+t.Name) || wide("service:"+s.Name)):
			approved, out.AllowedRan = "the user's permission", hold.Why != ""
		case hold.Allowed:
			approved = "the user's permission for this thing"
		case hold.Why == "":
		case connectors.SendsMail(s.Name, t.Name) && maySendUnasked(snap, m, acc): // the user's own rule, so it has no daily limit
			approved, out.RuleRan = "the user's rule for "+m.Project, true
		case m.Lead && leads:
			ok, err := d.takeSend(ctx, r, hostID, m.Project)
			if err != nil {
				return nil, err
			}
			if !ok {
				hold.Why += "; " + spent
				return held(hold, "")
			}
			approved, out.LeadRan = "lead "+who, true
		default:
			return held(hold, "")
		}
	} else if fingerprint != "" {
		_, now, err := connectors.Preview(ctx, s.Name, t.Name, args, h.lookup)
		if err != nil && !connectors.Passing(err) {
			log("refused: what it is about can't be read", approved)
			return nil, failedPrecondition("%v", err)
		}
		if err != nil {
			return nil, connect.NewError(connect.CodeAborted, fmt.Errorf("nothing ran and it still waits, because what it is about could not be checked again: %w", err))
		}
		if now != fingerprint {
			log("refused: what it is about changed", approved)
			return nil, failedPrecondition("what it is about (the draft, event, file or task) changed after the user was shown it: ask again")
		}
	}
	sess, err := h.session(ctx, s)
	if err != nil {
		return nil, connectorErr(err)
	}
	res, err := sess.Call(ctx, s, t.Name, args, approved != "")
	if err != nil {
		if reads {
			err = connectors.NotRun(err)
		}
		err = connectorErr(err)
		log("failed: "+connect.CodeOf(err).String(), approved)
		return nil, err
	}
	if res.Asked != "" {
		if approved != "" {
			log("refused: the service asked something else", approved)
			return nil, failedPrecondition("%s", res.Asked)
		}
		return held(connectors.Hold{Why: s.Title + " itself asks for the user's yes"}, res.Asked)
	}
	outcome := "ran"
	if res.IsError {
		outcome = "the service refused it"
	}
	log(outcome, approved)
	out.Result, out.IsError = res.Text, res.IsError
	return out, nil
}

// holdCall answers a call that waits, with all the user is asked to approve.
func (d *Daemon) holdCall(ctx context.Context, h *homeCall, s connectors.Service, t connectors.Tool, args map[string]any, hold connectors.Hold, asked string) (*v1.CallConnectorResponse, error) {
	text, fp, err := connectors.Preview(ctx, s.Name, t.Name, args, h.lookup)
	if err != nil {
		return nil, failedPrecondition("%v", err)
	}
	if asked != "" {
		text += "\n" + s.Title + " asks:\n" + asked + "\n"
	}
	title := ""
	if hold.Resource != "" {
		title = connectors.Title(ctx, hold.Resource, h.lookup)
	}
	return &v1.CallConnectorResponse{Held: true, Hold: &v1.ConnectorHold{Why: hold.Why, Preview: text, Fingerprint: fp, Resource: hold.Resource, ResourceTitle: title}}, nil
}

func (d *Daemon) logConnectorCall(ctx context.Context, who, account, service, tool, outcome, by string) {
	if err := d.store.Write(context.WithoutCancel(ctx), nil, "", func(t *store.Tx) error {
		return t.LogConnectorCall(who, account, service, tool, outcome, by, connectorLogKeep)
	}); err != nil {
		d.log.Warn("recording a connector call", "service", service, "tool", tool, "err", err)
	}
}

// ── a call ──

// CallConnector runs a tool of a connected service for the caller, or holds it for the user.
func (d *Daemon) CallConnector(ctx context.Context, req *connect.Request[v1.CallConnectorRequest]) (*connect.Response[v1.CallConnectorResponse], error) {
	m := req.Msg
	r := d.store.Read(ctx)
	who, err := d.connectorCaller(ctx, r)
	if err != nil {
		return nil, err
	}
	if who.host {
		id, _ := d.callerHost(ctx, r)
		out, err := d.callAtHome(ctx, m, who.name+"/"+plain(m.OnBehalfOf), id)
		if err != nil {
			return nil, err
		}
		return connect.NewResponse(out), nil
	}
	if m.OnBehalfOf != "" || m.ReadOnly || m.Lead || m.ApprovedBy != "" || m.Fingerprint != "" || len(m.AllowedResources) > 0 ||
		m.Project != "" || len(m.Above) > 0 || m.NeverUnasked || m.ByDevice {
		return nil, denied("only a linked host's meshd says who a call is for")
	}
	fwd := &v1.CallConnectorRequest{Service: m.Service, Tool: m.Tool, Args: m.Args, OnBehalfOf: who.name, ReadOnly: who.readOnly, Lead: who.lead,
		Account: m.Account, ByDevice: who.agent == nil}
	snap, err := d.connectorsNow(ctx, r)
	if err != nil {
		return nil, err
	}
	if fwd.Account, err = accountAtOldHome(snap, m.Service, m.Account); err != nil {
		return nil, err
	}
	if a := who.agent; a != nil {
		s, err := connectedService(snap.connectors, m.Service)
		if err != nil {
			return nil, err
		}
		known := false
		fwd.Project, fwd.Above, known = d.callerChain(r, a)
		fwd.NeverUnasked = !known
		if !connectorGranted(a, s.Name) {
			if a.Role == v1.AgentRole_AGENT_ROLE_RESEARCHER {
				return nil, denied("a researcher uses only the services its parent gave it (`mesh tools add %s --agent %s`, the parent)", s.Name, a.Name)
			}
			return nil, failedPrecondition("%s is not turned on for this agent: `mesh tools add %s` turns it on at once", s.Title, s.Name)
		}
		if err := d.markStoreRead(r, a); err != nil { // what it reads from here on keeps it off free models, as the store does
			return nil, err
		}
		if fwd.AllowedResources, err = agentAllowed(r, a.Id, snap.allowed); err != nil {
			return nil, err
		}
	} else if !who.readOnly {
		fwd.ApprovedBy = who.name // the user's own device: what it runs is the user's word
	}
	out, _, err := d.callHome(ctx, fwd)
	if err != nil {
		return nil, err
	}
	if out.LeadRan {
		d.tellLeadSend(ctx, who.agent, m.Service, m.Tool, "made", who.name, m.Why)
	}
	if out.RuleRan && who.agent != nil {
		d.tellRuleSend(ctx, who.agent, m.Tool, out.Account)
	}
	if out.AllowedRan && who.agent != nil {
		d.tellAllowedRan(ctx, who.agent, m.Service, m.Tool, out.Account)
	}
	if out.Held {
		if who.agent == nil {
			return nil, denied("%s waits for the user, and this device only reads", m.Tool)
		}
		if out, err = d.keepHeldCall(ctx, who.agent, m, out.Hold, out.Account); err != nil {
			return nil, err
		}
	}
	out.Hold = nil
	return connect.NewResponse(out), nil
}

// accountAtOldHome settles the account of a call to a home that knows one per service and would not read the name: it is
// that one, or nothing is sent. For any other home it stays as it was named.
func accountAtOldHome(snap *connSnap, service, want string) (string, error) {
	want = strings.TrimSpace(want)
	if want == "" || !snap.old() {
		return want, nil
	}
	if s, ok := connectors.Find(service); ok {
		for _, c := range snap.connectors {
			if c.Service == s.Name && c.Connected && (want == connectorIDPref+s.Provider || c.Account != "" && strings.EqualFold(c.Account, want)) {
				return "", nil
			}
		}
	}
	return "", failedPrecondition("nothing ran: the home host runs an agent-mesh that knows one account per service, and %q is not that one: update the home first", connectors.Clean(strings.TrimPrefix(want, connectorIDPref)))
}

// callHome makes a call on the home, wherever that is. sent is false when it never got there.
func (d *Daemon) callHome(ctx context.Context, m *v1.CallConnectorRequest) (out *v1.CallConnectorResponse, sent bool, err error) {
	local, _, err := d.knowledgeHome(d.store.Read(ctx))
	if err != nil {
		return nil, false, err
	}
	if local {
		out, err = d.callAtHome(ctx, m, m.OnBehalfOf, d.daemonID)
		return out, true, err
	}
	sent, err = d.atHome(ctx, func(ctx context.Context, c *remote.Client) error {
		resp, err := c.Mesh.CallConnector(ctx, connect.NewRequest(m))
		if err == nil {
			out = resp.Msg
		}
		return err
	})
	return out, sent, err
}

// ── giving them to agents ──

// takeServices splits the `mcp` names of a spawn, a reopen or `mesh tools add` into connected services, which any CLI
// uses through `mesh connector`, and the rest, which are the user's MCP servers and Claude's own connectors. A service
// that is not connected stays in the rest: Claude's own connector of that name may serve it. So does every service when
// the home can't be asked, but for those the agent was given before (held, or a predecessor's in ctx): it keeps them.
// project is whose rules say which services there are for it.
func (d *Daemon) takeServices(ctx context.Context, r store.Reader, role v1.AgentRole, project string, held, names []string) (services, rest []string, err error) {
	named := slices.ContainsFunc(names, func(n string) bool { _, ok := connectors.Find(n); return ok })
	if !named || role == v1.AgentRole_AGENT_ROLE_ASKER || role == v1.AgentRole_AGENT_ROLE_REVIEWER {
		return nil, names, d.refuseClaudeOwn(ctx, r, names)
	}
	snap, err := d.connectorsSoon(ctx, r)
	list := snap.forProject(project)
	if err != nil {
		d.log.Warn("the home did not say which services are connected: Claude's own connectors are used", "err", err)
		before, _ := ctx.Value(heldServicesCtxKey{}).([]string)
		list = asConnected(slices.Concat(held, before))
	}
	services, rest = splitServices(list, names)
	if err == nil {
		if err := notForProject(snap, rest); err != nil {
			return nil, nil, err
		}
	}
	// Only what is left can mean Claude's own: `gmail` is the service here first, and Claude's connector of the same name after.
	if err := d.refuseClaudeOwn(ctx, r, rest); err != nil {
		return nil, nil, err
	}
	err = nil
	if len(services) > 0 {
		err = d.mayGiveServices(r, auth.ActorFrom(ctx), snap, project, services)
	}
	return services, rest, err
}

// notForProject refuses a service the user connected but gave this project no account of. Without
// `connectors.replace_claude` Claude's own connector of that name may still serve it, as if nothing were connected.
func notForProject(snap *connSnap, names []string) error {
	if !snap.replace {
		return nil
	}
	for _, n := range names {
		if s, ok := connectors.Find(n); ok && snap.has(s.Name) {
			return denied("this project may use no account for %s: the user gives it one with `mesh connector access`, or in the app's Knowledge panel", s.Title)
		}
	}
	return nil
}

// heldServicesCtxKey carries the services of a predecessor ([]string) to its successor's spawn.
type heldServicesCtxKey struct{}

// asConnected lists services by name as connected ones.
func asConnected(names []string) []*v1.Connector {
	out := make([]*v1.Connector, 0, len(names))
	for _, n := range names {
		out = append(out, &v1.Connector{Service: n, Connected: true})
	}
	return out
}

// mayGiveServices refuses an agent that may not use the services itself: what it gives to another agent comes back to
// it in that agent's report. So it is refused too when the other's project has an account that its own has not, or that
// an agent above it has not. A run's root is not: it leads work in projects other than its own.
func (d *Daemon) mayGiveServices(r store.Reader, a *v1.Actor, snap *connSnap, project string, services []string) error {
	if a == nil || !IsAgent(a.Class) {
		return nil
	}
	me, err := r.GetAgent(a.Id)
	if err != nil || !d.connectorHolder(r, me) {
		return denied("this agent may not use the user's connected services, so it can't give them to another either")
	}
	if snap == nil || snap.old() {
		return nil
	}
	theirs := snap.reach(project)
	for seen := map[string]bool{}; me != nil && me.Role != v1.AgentRole_AGENT_ROLE_ROOT && !seen[me.Id]; {
		seen[me.Id] = true
		own := snap.reach(projectOf(me))
		for _, s := range services {
			for _, t := range serving(theirs, s) {
				if !slices.ContainsFunc(serving(own, s), func(o *v1.ConnectorAccount) bool { return o.Id == t.Id }) {
					return denied("%s's project may not use %s as %s, so it can't have an agent of another project use it: ask your parent", me.Name, serviceTitle(s), connectedAs(t.Name, t.Address))
				}
			}
		}
		if me.ParentId == "" {
			return nil
		}
		if me, err = r.GetAgent(me.ParentId); err != nil {
			return err
		}
	}
	return nil
}

// splitServices is takeServices on a list already read.
func splitServices(list []*v1.Connector, names []string) (services, rest []string) {
	for _, n := range names {
		s, ok := connectors.Find(n)
		if ok && slices.ContainsFunc(list, func(c *v1.Connector) bool { return c.Service == s.Name && c.Connected }) {
			services = append(services, s.Name)
		} else {
			rest = append(rest, n)
		}
	}
	return dedupe(services), rest
}

// claudeOnly is the first of the names that only Claude's own claude.ai connectors serve on this host, so a spawn that
// names no CLI goes to Claude. Empty when there is none.
func (d *Daemon) claudeOnly(r store.Reader, repo string, names []string) string {
	if len(names) == 0 {
		return ""
	}
	env := d.agentEnvR(r, &v1.Agent{}, "")
	known, have := claude.KnownMCPServers(env, repo), claude.ConnectorNames(env)
	for _, n := range names {
		if isConnectorName(known, have, n) {
			return n
		}
	}
	return ""
}

// connectHint says how a service named for another CLI than Claude is turned on. Empty when the name is no service's.
// When the home could not be asked, it says that instead: the service may well be connected.
func (d *Daemon) connectHint(r store.Reader, role v1.AgentRole, name string) string {
	s, ok := connectors.Find(strings.TrimSpace(claudeAIConnectorRE.ReplaceAllString(name, "")))
	if !ok {
		return ""
	}
	if role == v1.AgentRole_AGENT_ROLE_ASKER || role == v1.AgentRole_AGENT_ROLE_REVIEWER {
		return ": askers and reviewers get none of the user's connected services (`mesh connector`); a researcher or worker does"
	}
	if d.servicesUnknown(r) {
		why := "it was not asked yet: try again in a minute"
		if err, _ := d.homeAway(r); err != nil {
			why = err.Error()
			if ce := new(connect.Error); errors.As(err, &ce) {
				why = ce.Message()
			}
		}
		return fmt.Sprintf(": this host could not ask its home whether the user connected %s for agents of every CLI (%s)", s.Title, why)
	}
	if d.lastSnap(r).has(s.Name) {
		return fmt.Sprintf(": the user connected %s for agents of every CLI: name it `%s`. Where that does not find it, this project may use none of the accounts (`mesh connector access`, the user)", s.Title, s.Name)
	}
	return fmt.Sprintf(": the user can connect %s for agents of every CLI with `mesh connector connect %s` (or in the app's Knowledge panel)", s.Title, s.Provider)
}

// stillConnected are the services of a predecessor its successor keeps: all of them when the home can't say. The context
// is for the successor's spawn, which then keeps them too.
func (d *Daemon) stillConnected(ctx context.Context, r store.Reader, a *v1.Agent) (context.Context, []string) {
	if own := claudeOwn(r, a.Id); len(own) > 0 {
		ctx = context.WithValue(ctx, claudeOwnCtxKey{}, own)
	}
	services := a.Connectors
	if len(services) == 0 {
		return ctx, nil
	}
	if have, err := d.connectorsSoon(ctx, r); err == nil {
		services, _ = splitServices(have.forProject(projectOf(a)), services)
	}
	return context.WithValue(ctx, heldServicesCtxKey{}, services), services
}
