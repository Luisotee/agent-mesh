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
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// The user's connected services (Gmail, Google Calendar, Drive, Docs, Sheets, Slides, Todoist). The knowledge home
// signs in to each service's own MCP server (internal/connectors) and makes every call; an agent of any CLI asks for
// one through `mesh connector call`. The sign-in is sealed as a secret is, in a table of its own so that no secret
// command reaches it, and no RPC returns it. The home decides for each call whether it runs now or waits for the user;
// a waiting call is kept on the host of the agent that made it (connector_requests.go).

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
	list    []*v1.Connector // the home's last answer, on a host that is not the home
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
	return connCaller{name: me.Name, agent: me, readOnly: me.Role == v1.AgentRole_AGENT_ROLE_RESEARCHER || me.DenyEdits,
		lead: d.isTrustedRootR(r, ctx)}, nil
}

// connectorGranted reports whether an agent may use one service: a root any, another only what it was given.
func connectorGranted(a *v1.Agent, service string) bool {
	return a.Role == v1.AgentRole_AGENT_ROLE_ROOT || slices.Contains(a.Connectors, service)
}

// ── what is connected ──

// homeConnectors lists every service with its state, on the home.
func (d *Daemon) homeConnectors(r store.Reader) ([]*v1.Connector, error) {
	rows, err := r.Connectors()
	if err != nil {
		return nil, err
	}
	out := make([]*v1.Connector, 0, len(connectors.Services()))
	for _, s := range connectors.Services() {
		c := &v1.Connector{Service: s.Name, Title: s.Title, About: s.About, Provider: s.Provider}
		for _, row := range rows {
			g := connectors.Grant{Provider: row.Provider, Scopes: strings.Fields(row.Scopes)}
			if row.Provider == s.Provider && slices.ContainsFunc(g.Connected(), func(x connectors.Service) bool { return x.Name == s.Name }) {
				c.Connected, c.Account, c.Broken = true, row.Account, row.Broken
			}
		}
		out = append(out, c)
	}
	return out, nil
}

// connectorsNow lists the services from the home. On another host the last answer is used for a minute, and for longer
// when the home does not answer.
func (d *Daemon) connectorsNow(ctx context.Context, r store.Reader) ([]*v1.Connector, error) {
	local, home, err := d.knowledgeHome(r)
	if err != nil {
		return nil, err
	}
	if local {
		return d.homeConnectors(r)
	}
	list, at := d.lastConnectors(home)
	if d.now().Sub(at) < connectorKeep {
		return list, nil
	}
	fwd := &v1.ListConnectorsRequest{}
	_, err = d.atHome(ctx, func(ctx context.Context, c *remote.Client) error {
		resp, err := c.Mesh.ListConnectors(ctx, connect.NewRequest(fwd))
		if err == nil {
			list = resp.Msg.Connectors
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
		list, at = nil, time.Time{}
	}
	d.conns.mu.Lock()
	d.conns.list, d.conns.listAt, d.conns.listOf = list, at, home.GetId()
	d.conns.mu.Unlock()
	return list, err
}

// connectorsSoon is connectorsNow for starting an agent, which a home that is away must not hold up: it waits
// connectorWait at most, and not again within connectorRetry.
func (d *Daemon) connectorsSoon(ctx context.Context, r store.Reader) ([]*v1.Connector, error) {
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
func (d *Daemon) lastConnectors(home *v1.Host) ([]*v1.Connector, time.Time) {
	d.conns.mu.Lock()
	defer d.conns.mu.Unlock()
	if d.conns.listOf != home.GetId() {
		return nil, time.Time{}
	}
	return d.conns.list, d.conns.listAt
}

// connectedServices are the connected services as last known, asking nobody: for the text agents read.
func (d *Daemon) connectedServices(r store.Reader) []*v1.Connector {
	local, home, err := d.knowledgeHome(r)
	if err != nil {
		return nil
	}
	var list []*v1.Connector
	if local {
		list, _ = d.homeConnectors(r)
	} else {
		list, _ = d.lastConnectors(home)
	}
	return slices.DeleteFunc(slices.Clone(list), func(c *v1.Connector) bool { return !c.Connected })
}

// servicesFor is connectedServices for the text about one agent: what it was given stays in it while the home has not
// said what is connected.
func (d *Daemon) servicesFor(r store.Reader, a *v1.Agent) []*v1.Connector {
	list := d.connectedServices(r)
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

// ListConnectors lists the services and which are connected.
func (d *Daemon) ListConnectors(ctx context.Context, _ *connect.Request[v1.ListConnectorsRequest]) (*connect.Response[v1.ListConnectorsResponse], error) {
	r := d.store.Read(ctx)
	who, err := d.connectorCaller(ctx, r)
	if err != nil {
		return nil, err
	}
	list, err := d.connectorsNow(ctx, r)
	if err != nil {
		return nil, err
	}
	out := &v1.ListConnectorsResponse{}
	for _, c := range list {
		view := &v1.Connector{Service: c.Service, Title: c.Title, About: c.About, Provider: c.Provider, Connected: c.Connected,
			Account: c.Account, Broken: c.Broken, Granted: c.Connected && (who.agent == nil || connectorGranted(who.agent, c.Service))}
		out.Connectors = append(out.Connectors, view)
	}
	return connect.NewResponse(out), nil
}

// ── signing in ──

// connectorUser admits the user's own device, here or behind an owned host that checked it, for what stays theirs.
func (d *Daemon) connectorUser(ctx context.Context, r store.Reader, forwarded string) (by string, local bool, err error) {
	a := auth.ActorFrom(ctx)
	local, _, err = d.knowledgeHome(r)
	if err != nil {
		return "", false, err
	}
	switch {
	case a != nil && a.Class == v1.ActorClass_ACTOR_CLASS_DEVICE && forwarded == "":
		return a.Name, local, nil
	case a != nil && a.Class == v1.ActorClass_ACTOR_CLASS_HOST && forwarded != "" && local:
		if owned, _ := r.HostOwned(a.Id); owned {
			return forwarded + " (through host " + a.Name + ")", true, nil
		}
	}
	return "", false, denied("only the user connects or disconnects an account, in the app or with `mesh connector connect` in their own terminal")
}

// ConnectConnector begins a sign-in. This host listens on a loopback address for the browser's return, so a browser on
// this machine finishes by itself; the home keeps what the sign-in needs to be finished.
func (d *Daemon) ConnectConnector(ctx context.Context, req *connect.Request[v1.ConnectConnectorRequest]) (*connect.Response[v1.ConnectConnectorResponse], error) {
	m := req.Msg
	r := d.store.Read(ctx)
	by, local, err := d.connectorUser(ctx, r, m.ForwardedDevice)
	if err != nil {
		return nil, err
	}
	if m.ForwardedDevice != "" {
		return d.beginSignIn(ctx, r, m, by, m.RedirectUri)
	}
	if m.RedirectUri != "" {
		return nil, invalid("the return address is set by meshd")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	redirect := "http://" + ln.Addr().String() + "/connector"
	var out *connect.Response[v1.ConnectConnectorResponse]
	if local {
		out, err = d.beginSignIn(ctx, r, m, by, redirect)
	} else {
		_, err = d.atHome(ctx, func(ctx context.Context, c *remote.Client) error {
			var err error
			out, err = c.Mesh.ConnectConnector(ctx, connect.NewRequest(&v1.ConnectConnectorRequest{Meta: m.Meta, Provider: m.Provider,
				ClientId: m.ClientId, ClientSecret: m.ClientSecret, ClientSecretName: m.ClientSecretName, ForwardedDevice: by, RedirectUri: redirect}))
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
	return out, nil
}

// beginSignIn starts the flow on the home.
func (d *Daemon) beginSignIn(ctx context.Context, r store.Reader, m *v1.ConnectConnectorRequest, by, redirect string) (*connect.Response[v1.ConnectConnectorResponse], error) {
	if u, err := url.Parse(redirect); err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.User != nil {
		return nil, invalid("a sign-in returns to 127.0.0.1")
	}
	prov := strings.ToLower(strings.TrimSpace(m.Provider))
	if s, ok := connectors.Find(prov); ok {
		prov = s.Provider // `mesh connector connect gmail` means the account behind it
	}
	id, secret := strings.TrimSpace(m.ClientId), strings.TrimSpace(m.ClientSecret)
	if prov == connectors.Google {
		var err error
		if name := strings.TrimSpace(m.ClientSecretName); name != "" {
			if id, secret, err = d.storedClient(r, name); err != nil {
				return nil, err
			}
		} else if id == "" {
			g, _, err := d.connectorGrant(r, prov)
			if err != nil {
				return nil, invalid("give the OAuth client of your own Google project: --client-id, and its secret when asked (docs/configuration.md, \"Connected services\", says how to make one)")
			}
			id, secret = g.ClientID, g.ClientSecret
		}
		if !strings.HasSuffix(id, ".apps.googleusercontent.com") || secret == "" {
			return nil, invalid("a Google client has an id that ends in .apps.googleusercontent.com, and a secret")
		}
	}
	flow, err := connectors.Start(ctx, prov, id, secret, redirect)
	if err != nil {
		return nil, failedPrecondition("%v", err)
	}
	now := d.now()
	s := &signIn{flow: flow, provider: prov, by: by, at: now}
	sid := ids.New("cn", 10)
	d.conns.mu.Lock()
	defer d.conns.mu.Unlock()
	for k, v := range d.conns.signIns {
		if now.Sub(v.at) > signInKeep {
			delete(d.conns.signIns, k)
		}
	}
	if len(d.conns.signIns) >= 10 {
		return nil, failedPrecondition("ten sign-ins are already under way: finish one, or wait ten minutes")
	}
	if d.conns.signIns == nil {
		d.conns.signIns = map[string]*signIn{}
	}
	d.conns.signIns[sid] = s
	return connect.NewResponse(&v1.ConnectConnectorResponse{Id: sid, Url: flow.URL}), nil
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
		fmt.Fprintf(w, "agent-mesh: connected %s. You can close this tab.\n", strings.Join(serviceTitles(done), ", "))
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
	by, _, err := d.connectorUser(ctx, d.store.Read(ctx), m.ForwardedDevice)
	if err != nil {
		return nil, err
	}
	list, err := d.finishSignIn(ctx, strings.TrimSpace(m.Id), m.Url, by)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&v1.FinishConnectorResponse{Connectors: list}), nil
}

// finishSignIn exchanges the code for the sign-in and seals it, on the home. It returns the account's services.
func (d *Daemon) finishSignIn(ctx context.Context, id, back, by string) ([]*v1.Connector, error) {
	r := d.store.Read(ctx)
	local, _, err := d.knowledgeHome(r)
	if err != nil {
		return nil, err
	}
	if !local {
		var out []*v1.Connector
		_, err := d.atHome(ctx, func(ctx context.Context, c *remote.Client) error {
			resp, err := c.Mesh.FinishConnector(ctx, connect.NewRequest(&v1.FinishConnectorRequest{Id: id, Url: back, ForwardedDevice: by}))
			if err == nil {
				out = resp.Msg.Connectors
			}
			return err
		})
		d.conns.mu.Lock()
		d.conns.listAt = time.Time{}
		d.conns.mu.Unlock()
		return out, err
	}
	d.conns.mu.Lock()
	s := d.conns.signIns[id]
	d.conns.mu.Unlock()
	if s == nil || d.now().Sub(s.at) > signInKeep {
		return nil, notFound("no sign-in %q is under way (one lasts ten minutes): start again with `mesh connector connect`", id)
	}
	// The code works once: what the exchange gives is kept even if the browser goes away.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	g, err := s.flow.Finish(ctx, back)
	if err != nil {
		return nil, failedPrecondition("%v", err)
	}
	d.conns.tokenMu.Lock()
	err = d.putGrant(ctx, g)
	d.conns.tokenMu.Unlock()
	if err != nil {
		return nil, err
	}
	d.conns.mu.Lock()
	delete(d.conns.signIns, id)
	d.conns.tools = nil
	d.conns.mu.Unlock()
	d.log.Info("connected an account", "provider", g.Provider, "by", by)
	list, err := d.homeConnectors(d.store.Read(ctx))
	return slices.DeleteFunc(list, func(c *v1.Connector) bool { return c.Provider != g.Provider }), err
}

// DisconnectConnector withdraws an account's sign-in at the service and forgets it.
func (d *Daemon) DisconnectConnector(ctx context.Context, req *connect.Request[v1.DisconnectConnectorRequest]) (*connect.Response[v1.DisconnectConnectorResponse], error) {
	m := req.Msg
	r := d.store.Read(ctx)
	by, local, err := d.connectorUser(ctx, r, m.ForwardedDevice)
	if err != nil {
		return nil, err
	}
	if !local {
		var out *connect.Response[v1.DisconnectConnectorResponse]
		_, err := d.atHome(ctx, func(ctx context.Context, c *remote.Client) error {
			var err error
			out, err = c.Mesh.DisconnectConnector(ctx, connect.NewRequest(&v1.DisconnectConnectorRequest{Meta: m.Meta, Provider: m.Provider, ForwardedDevice: by}))
			return err
		})
		d.conns.mu.Lock()
		d.conns.listAt = time.Time{}
		d.conns.mu.Unlock()
		return out, err
	}
	prov := strings.ToLower(strings.TrimSpace(m.Provider))
	d.conns.tokenMu.Lock()
	defer d.conns.tokenMu.Unlock()
	rows, err := r.Connectors()
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(rows, func(c store.ConnectorRow) bool { return c.Provider == prov }) {
		return nil, notFound("no connected account %q (`mesh connector` lists them)", prov)
	}
	out := &v1.DisconnectConnectorResponse{}
	g, _, err := d.connectorGrant(r, prov)
	if err == nil {
		err = g.Revoke(ctx)
	}
	if err != nil {
		out.Note = "agent-mesh forgot the sign-in, but could not withdraw it at the service: remove agent-mesh's access in your account's settings there too"
	}
	if err := d.store.Write(ctx, auth.ActorFrom(ctx), "", func(t *store.Tx) error { return t.DeleteConnector(prov) }); err != nil {
		return nil, err
	}
	d.log.Info("disconnected an account", "provider", prov, "by", by)
	return connect.NewResponse(out), nil
}

// ── the sign-in, on the home ──

func (d *Daemon) connectorGrant(r store.Reader, provider string) (*connectors.Grant, store.ConnectorRow, error) {
	rows, err := r.Connectors()
	if err != nil {
		return nil, store.ConnectorRow{}, err
	}
	for _, row := range rows {
		if row.Provider != provider {
			continue
		}
		box, err := d.loadSecretBox(r, false)
		if err != nil {
			return nil, row, err
		}
		if box.id != row.KeyID {
			return nil, row, failedPrecondition("the %s sign-in was sealed under another key than this host's secrets.key: the user connects it again (`mesh connector connect %s`)", provider, provider)
		}
		v, err := box.open(provider, connectorSealed, row.Sealed)
		if err != nil {
			return nil, row, err
		}
		defer v.wipe()
		g := &connectors.Grant{}
		if json.Unmarshal(v.expose(), g) != nil {
			return nil, row, failedPrecondition("the stored %s sign-in can't be read: the user connects it again", provider)
		}
		return g, row, nil
	}
	return nil, store.ConnectorRow{}, notConnected(provider)
}

func notConnected(provider string) error {
	return failedPrecondition("no %s account is connected: the user connects it in the app's Knowledge panel, or with `mesh connector connect %s` in their own terminal", provider, provider)
}

// putGrant seals a sign-in. The caller holds tokenMu.
func (d *Daemon) putGrant(ctx context.Context, g *connectors.Grant) error {
	box, err := d.loadSecretBox(d.store.Read(ctx), true)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(g) //nolint:gosec // G117: sealed two lines below, and wiped
	if err != nil {
		return err
	}
	defer wipeBytes(raw)
	sealed, err := box.seal(g.Provider, connectorSealed, raw)
	if err != nil {
		return err
	}
	return d.store.Write(ctx, nil, "", func(t *store.Tx) error {
		return t.PutConnector(store.ConnectorRow{Provider: g.Provider, KeyID: box.id, Sealed: sealed, Account: g.Account, Scopes: strings.Join(g.Scopes, " ")})
	})
}

// connectorTokens gives the access tokens of an account's calls, refreshing the sign-in when it is due.
func (d *Daemon) connectorTokens(provider string) connectors.Tokens {
	return func(ctx context.Context, stale string) (string, error) {
		d.conns.tokenMu.Lock()
		defer d.conns.tokenMu.Unlock()
		g, row, err := d.connectorGrant(d.store.Read(ctx), provider)
		if err != nil {
			return "", err
		}
		if row.Broken != "" {
			return "", connectors.ErrSignedOut
		}
		if g.AccessToken != stale && g.Fresh(d.now()) {
			return g.AccessToken, nil
		}
		// A refresh that began is finished and stored, whoever stopped waiting for it.
		ctx = context.WithoutCancel(ctx)
		if err := g.Refresh(ctx); err != nil {
			if errors.Is(err, connectors.ErrSignedOut) {
				d.connectorBroke(ctx, provider)
			}
			return "", err
		}
		if err := d.putGrant(ctx, g); err != nil {
			return "", err
		}
		return g.AccessToken, nil
	}
}

// connectorBroke records that an account's sign-in no longer works and tells the user once.
func (d *Daemon) connectorBroke(ctx context.Context, provider string) {
	why := "its sign-in was withdrawn or has lapsed: connect it again"
	if err := d.store.Write(ctx, nil, "", func(t *store.Tx) error { return t.BreakConnector(provider, why) }); err != nil {
		d.log.Warn("recording a broken connector", "provider", provider, "err", err)
		return
	}
	if _, err := d.record(ctx, "", &notice.Notice{Kind: notice.Notify, Title: "Connect " + provider + " again",
		Body: "Agents can't use your " + provider + " services: " + why + " in the Knowledge panel, or with `mesh connector connect " + provider + "`.",
		Tab:  notice.TabOverview, ForUser: true, Tag: "connector:" + provider, Notify: true}); err != nil {
		d.log.Warn("recording a broken connector's notice", "provider", provider, "err", err)
	}
}

// ── tools and calls, on the home ──

// homeCall is the connections of one call: to its service, and to the others its lookups read.
type homeCall struct {
	d    *Daemon
	open map[string]*connectors.Session
}

func (h *homeCall) session(ctx context.Context, s connectors.Service) (*connectors.Session, error) {
	if c := h.open[s.Name]; c != nil {
		return c, nil
	}
	c, err := connectors.Open(ctx, s, h.d.connectorTokens(s.Provider))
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
func connectedService(list []*v1.Connector, name string) (connectors.Service, *v1.Connector, error) {
	s, ok := connectors.Find(name)
	if !ok {
		var have []string
		for _, x := range connectors.Services() {
			have = append(have, x.Name)
		}
		return s, nil, notFound("no service %q: one of %s", connectors.Clean(name), strings.Join(have, ", "))
	}
	for _, c := range list {
		if c.Service == s.Name && c.Connected {
			if c.Broken != "" {
				return s, c, failedPrecondition("%s: %s (`mesh connector connect %s`, the user)", s.Title, c.Broken, s.Provider)
			}
			return s, c, nil
		}
	}
	return s, nil, notConnected(s.Provider)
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
	if _, err := d.connectorCaller(ctx, r); err != nil {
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
	list, err := d.homeConnectors(r)
	if err != nil {
		return nil, err
	}
	s, _, err := connectedService(list, req.Msg.Service)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, connectors.CallTimeout)
	defer cancel()
	h := &homeCall{d: d, open: map[string]*connectors.Session{}}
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
func (d *Daemon) callAtHome(ctx context.Context, m *v1.CallConnectorRequest, who string) (*v1.CallConnectorResponse, error) {
	r := d.store.Read(ctx)
	list, err := d.homeConnectors(r)
	if err != nil {
		return nil, err
	}
	s, conn, err := connectedService(list, m.Service)
	if err != nil {
		return nil, err
	}
	leads := d.settingBool(r, "connectors.leads_approve")
	if m.Lead && m.ApprovedBy != "" && !leads {
		return nil, denied("only the user approves this: they do it in the app's Knowledge panel, or let leads approve with the `connectors.leads_approve` setting")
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
	h := &homeCall{d: d, open: map[string]*connectors.Session{}}
	defer h.close()
	tools, err := h.tools(ctx, s)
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
	out := &v1.CallConnectorResponse{}
	approved, fingerprint := m.ApprovedBy, m.Fingerprint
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
		hold := connectors.Judge(ctx, s.Name, t, conn.Account, args, h.lookup)
		switch {
		case hold.Why == "":
		case hold.Resource != "" && slices.Contains(m.AllowedResources, hold.Resource):
			approved = "the user, for this file"
		case m.Lead && leads:
			approved, out.LeadRan = "lead "+who, true
		default:
			return d.holdCall(ctx, h, s, t, args, who, hold, "")
		}
	} else if fingerprint != "" {
		_, now, err := connectors.Preview(ctx, s.Name, t.Name, args, h.lookup)
		if err != nil && !connectors.Passing(err) {
			d.logConnectorCall(ctx, who, s.Name, t.Name, "refused: what it is about can't be read", approved)
			return nil, failedPrecondition("%v", err)
		}
		if err != nil {
			return nil, connect.NewError(connect.CodeAborted, fmt.Errorf("nothing ran and it still waits, because what it is about could not be checked again: %w", err))
		}
		if now != fingerprint {
			d.logConnectorCall(ctx, who, s.Name, t.Name, "refused: what it is about changed", approved)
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
		d.logConnectorCall(ctx, who, s.Name, t.Name, "failed: "+connect.CodeOf(err).String(), approved)
		return nil, err
	}
	if res.Asked != "" {
		if approved != "" {
			d.logConnectorCall(ctx, who, s.Name, t.Name, "refused: the service asked something else", approved)
			return nil, failedPrecondition("%s", res.Asked)
		}
		return d.holdCall(ctx, h, s, t, args, who, connectors.Hold{Why: s.Title + " itself asks for the user's yes"}, res.Asked)
	}
	outcome := "ran"
	if res.IsError {
		outcome = "the service refused it"
	}
	d.logConnectorCall(ctx, who, s.Name, t.Name, outcome, approved)
	out.Result, out.IsError = res.Text, res.IsError
	return out, nil
}

// holdCall answers a call that waits, with all the user is asked to approve.
func (d *Daemon) holdCall(ctx context.Context, h *homeCall, s connectors.Service, t connectors.Tool, args map[string]any, who string, hold connectors.Hold, asked string) (*v1.CallConnectorResponse, error) {
	text, fp, err := connectors.Preview(ctx, s.Name, t.Name, args, h.lookup)
	if err != nil {
		return nil, failedPrecondition("%v", err)
	}
	if asked != "" {
		text += "\n" + s.Title + " asks:\n" + asked + "\n"
	}
	d.logConnectorCall(ctx, who, s.Name, t.Name, "held", "")
	return &v1.CallConnectorResponse{Held: true, Hold: &v1.ConnectorHold{Why: hold.Why, Preview: text, Fingerprint: fp, Resource: hold.Resource}}, nil
}

func (d *Daemon) logConnectorCall(ctx context.Context, who, service, tool, outcome, by string) {
	if err := d.store.Write(context.WithoutCancel(ctx), nil, "", func(t *store.Tx) error {
		return t.LogConnectorCall(who, service, tool, outcome, by, connectorLogKeep)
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
		out, err := d.callAtHome(ctx, m, who.name+"/"+plain(m.OnBehalfOf))
		if err != nil {
			return nil, err
		}
		return connect.NewResponse(out), nil
	}
	if m.OnBehalfOf != "" || m.ReadOnly || m.Lead || m.ApprovedBy != "" || m.Fingerprint != "" || len(m.AllowedResources) > 0 {
		return nil, denied("only a linked host's meshd says who a call is for")
	}
	fwd := &v1.CallConnectorRequest{Service: m.Service, Tool: m.Tool, Args: m.Args, OnBehalfOf: who.name, ReadOnly: who.readOnly, Lead: who.lead}
	if a := who.agent; a != nil {
		list, err := d.connectorsNow(ctx, r)
		if err != nil {
			return nil, err
		}
		s, _, err := connectedService(list, m.Service)
		if err != nil {
			return nil, err
		}
		if !connectorGranted(a, s.Name) {
			if a.Role == v1.AgentRole_AGENT_ROLE_RESEARCHER {
				return nil, denied("a researcher uses only the services its parent gave it (`mesh tools add %s --agent %s`, the parent)", s.Name, a.Name)
			}
			return nil, failedPrecondition("%s is not turned on for this agent: `mesh tools add %s` turns it on at once", s.Title, s.Name)
		}
		if err := d.markStoreRead(r, a); err != nil { // what it reads from here on keeps it off free models, as the store does
			return nil, err
		}
		if fwd.AllowedResources, err = connectorAllowed(r, a.Id); err != nil {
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
	if out.Held {
		if who.agent == nil {
			return nil, denied("%s waits for the user, and this device only reads", m.Tool)
		}
		if out, err = d.keepHeldCall(ctx, who.agent, m, out.Hold); err != nil {
			return nil, err
		}
	}
	out.Hold = nil
	return connect.NewResponse(out), nil
}

// callHome makes a call on the home, wherever that is. sent is false when it never got there.
func (d *Daemon) callHome(ctx context.Context, m *v1.CallConnectorRequest) (out *v1.CallConnectorResponse, sent bool, err error) {
	local, _, err := d.knowledgeHome(d.store.Read(ctx))
	if err != nil {
		return nil, false, err
	}
	if local {
		out, err = d.callAtHome(ctx, m, m.OnBehalfOf)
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
func (d *Daemon) takeServices(ctx context.Context, r store.Reader, role v1.AgentRole, held, names []string) (services, rest []string, err error) {
	if role == v1.AgentRole_AGENT_ROLE_ASKER || role == v1.AgentRole_AGENT_ROLE_REVIEWER {
		return nil, names, nil
	}
	if !slices.ContainsFunc(names, func(n string) bool { _, ok := connectors.Find(n); return ok }) {
		return nil, names, nil
	}
	list, err := d.connectorsSoon(ctx, r)
	if err != nil {
		d.log.Warn("the home did not say which services are connected: Claude's own connectors are used", "err", err)
		before, _ := ctx.Value(heldServicesCtxKey{}).([]string)
		list = asConnected(slices.Concat(held, before))
	}
	services, rest = splitServices(list, names)
	err = nil
	if len(services) > 0 {
		err = d.mayGiveServices(r, auth.ActorFrom(ctx))
	}
	return services, rest, err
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
// it in that agent's report.
func (d *Daemon) mayGiveServices(r store.Reader, a *v1.Actor) error {
	if a == nil || !IsAgent(a.Class) {
		return nil
	}
	if me, err := r.GetAgent(a.Id); err != nil || !d.connectorHolder(r, me) {
		return denied("this agent may not use the user's connected services, so it can't give them to another either")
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
	return fmt.Sprintf(": the user can connect %s for agents of every CLI with `mesh connector connect %s` (or in the app's Knowledge panel)", s.Title, s.Provider)
}

// stillConnected are the services of a predecessor its successor keeps: all of them when the home can't say. The context
// is for the successor's spawn, which then keeps them too.
func (d *Daemon) stillConnected(ctx context.Context, r store.Reader, services []string) (context.Context, []string) {
	if len(services) == 0 {
		return ctx, nil
	}
	if have, err := d.connectorsSoon(ctx, r); err == nil {
		services, _ = splitServices(have, services)
	}
	return context.WithValue(ctx, heldServicesCtxKey{}, services), services
}
