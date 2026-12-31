package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	neturl "net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/fsutil"
	"github.com/Luisotee/agent-mesh/daemon/internal/ids"
	"github.com/Luisotee/agent-mesh/daemon/internal/notice"
	"github.com/Luisotee/agent-mesh/daemon/internal/pairing"
	"github.com/Luisotee/agent-mesh/daemon/internal/remote"
	"github.com/Luisotee/agent-mesh/daemon/internal/say"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
	"google.golang.org/protobuf/proto"
)

// hostLinkFile is one paired host's link as kept beside the state dir: the device token this daemon holds for the
// other host, and the route it was paired over. Never in the database and never in a list response.
type hostLinkFile struct {
	HostID           string `json:"host_id"`
	Token            string `json:"token"`
	CertFingerprint  string `json:"cert_fingerprint"`
	DirectURL        string `json:"direct_url,omitempty"`
	RelayURL         string `json:"relay_url,omitempty"`
	RelayTCP         string `json:"relay_tcp,omitempty"`
	RelayClientToken string `json:"relay_client_token,omitempty"`
}

func (d *Daemon) putHostLink(f hostLinkFile) error {
	if err := os.MkdirAll(d.paths.Hosts(), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	return fsutil.WriteAtomic(d.paths.HostLink(f.HostID), append(b, '\n'), 0o600)
}

func (d *Daemon) hostLink(hostID string) (hostLinkFile, error) {
	var f hostLinkFile
	b, err := os.ReadFile(d.paths.HostLink(hostID))
	if err != nil {
		return f, err
	}
	if err := json.Unmarshal(b, &f); err != nil {
		return f, fmt.Errorf("host link for %s: %w", hostID, err)
	}
	return f, nil
}

// hostRoute is the stored row plus the secret beside it, ready to dial.
func (d *Daemon) hostRoute(h *v1.Host) (remote.Route, string, error) {
	f, err := d.hostLink(h.HostId)
	if err != nil {
		return remote.Route{}, "", failedPrecondition("no link for host %s: %v", h.Name, err)
	}
	return remote.Route{
		HostID:           h.HostId,
		DirectURL:        h.DirectUrl,
		RelayURL:         h.RelayUrl,
		RelayTCP:         h.RelayTcp,
		RelayClientToken: f.RelayClientToken,
		CertFingerprint:  h.CertFingerprint,
		OnHello: func(hello *v1.HelloResponse) {
			tcp := strings.TrimSpace(hello.GetRelayTcp())
			if tcp == "" {
				return
			}
			tok := strings.TrimSpace(hello.GetRelayClientToken())
			if strings.ContainsAny(tok, " \t\r\n") {
				tok = ""
			}
			if tcp == h.RelayTcp && hello.GetRelayUrl() == h.RelayUrl && (tok == "" || tok == f.RelayClientToken) {
				return // same route, and no new token: nothing to follow
			}
			d.learnHostRelay(h.HostId, hello)
		},
	}, f.Token, nil
}

// learnHostRelay follows a paired host that moved its relay: the host names its relay in `Hello` (to a host link
// only), and a link that reaches the host over a relay (it holds a relay token) keeps the new address instead of
// the one it was paired over. The Hello token for the new relay is stored together with the address in the same
// link-file write, so a crash between the two cannot leave a new address with the old token; an empty token (a host
// older than per-move tokens) keeps the stored one and never clears it. The answer is trusted as far as the pinned
// certificate and the host's token are: a relay never sees the token (MESH2 sends only a proof of it) and the inner
// TLS is pinned to the link's fingerprint, so a wrong address costs reach, not secrecy. It runs in the background
// and never fails a dial.
func (d *Daemon) learnHostRelay(hostID string, hello *v1.HelloResponse) {
	tcp, url := strings.TrimSpace(hello.GetRelayTcp()), strings.TrimSpace(hello.GetRelayUrl())
	tok := strings.TrimSpace(hello.GetRelayClientToken())
	if strings.ContainsAny(tok, " \t\r\n") {
		tok = "" // a token never holds whitespace: keep the stored one, never store a broken one
	}
	if tcp == "" || hello.GetActor().GetClass() != v1.ActorClass_ACTOR_CLASS_HOST || !validRelayTCP(tcp) {
		return
	}
	d.goBG(func() {
		d.learnMu.Lock()
		defer d.learnMu.Unlock()
		f, err := d.hostLink(hostID)
		if err != nil || f.RelayClientToken == "" {
			return // no relay route to move
		}
		if url == "" || !validRelayURL(url) {
			url = f.RelayURL // a host with only --relay-tcp says no URL: keep the one we have
		}
		if tok == "" {
			tok = f.RelayClientToken // an older host names no token: keep the stored one, never clear it
		}
		// Dials that overlapped this one may have written it already, and so may an earlier answer.
		if cur, err := d.store.Read(context.Background()).GetHostByHostID(hostID); err == nil && cur.RelayTcp == tcp && cur.RelayUrl == url && tok == f.RelayClientToken {
			return
		}
		// The row is what a dial reads, so it goes first: a failure here leaves both as they were, and the next dial tries again.
		var old string
		_, err = d.write(auth.WithActor(context.Background(), meshActor), nil, agentmeshv1connect.MeshServicePingHostProcedure, &v1.PingHostResponse{},
			func(t *store.Tx) error {
				h, err := t.GetHostByHostID(hostID)
				if err != nil {
					return err
				}
				old = h.RelayTcp
				h.RelayTcp, h.RelayUrl = tcp, url
				return t.PutHost(h)
			})
		if err != nil {
			d.log.Warn("could not record a host's new relay address", "host", hostID, "err", err)
			return
		}
		f.RelayTCP, f.RelayURL, f.RelayClientToken = tcp, url, tok
		if err := d.putHostLink(f); err != nil {
			d.log.Warn("could not save a host's new relay address", "host", hostID, "err", err)
			return
		}
		d.log.Info("a paired host moved its relay: following it", "host", hostID, "from", old, "to", tcp)
	})
}

// validRelayTCP reports whether s is a `host:port` that is safe to dial and to write on the relay's one-line preamble.
func validRelayTCP(s string) bool {
	if strings.ContainsAny(s, " \t\r\n/\\@") {
		return false
	}
	host, port, err := net.SplitHostPort(s)
	if err != nil || host == "" {
		return false
	}
	n, err := strconv.Atoi(port)
	return err == nil && n >= 1 && n <= 65535
}

// validRelayURL reports whether s is an http(s) URL with a host and no credentials.
func validRelayURL(s string) bool {
	u, err := neturl.Parse(s)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != "" && u.User == nil
}

// hostByRef resolves a paired host by its record id or its name; a name must be unique.
func hostByRef(r store.Reader, ref string) (*v1.Host, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil, invalid("no host given")
	}
	h, err := r.GetHost(ref)
	if err == nil {
		return h, nil
	}
	if !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	same, err := r.HostsNamed(ref)
	if err != nil {
		return nil, err
	}
	switch len(same) {
	case 0:
		return nil, notFound("no host %q", ref)
	case 1:
		return same[0], nil
	}
	return nil, invalid("more than one host is named %q: use its id", ref)
}

// AddHost redeems a host link (`mesh pair --for-host` on the other host) and records that host here. The host's
// own device pairs at once; a root's request is held for the user (holdAddHost), never paired on the root's word.
func (d *Daemon) AddHost(ctx context.Context, req *connect.Request[v1.AddHostRequest]) (*connect.Response[v1.AddHostResponse], error) {
	actor := auth.ActorFrom(ctx)
	if actor == nil || (actor.Id != localDeviceID && actor.Class != v1.ActorClass_ACTOR_CLASS_ROOT) {
		return nil, denied("only the host's own device may pair a host (a root may ask the user to allow it)")
	}
	// A retry of an applied add must replay its answer without redeeming the one-time link again: the token is
	// spent by then, so the network work would fail before the write could find the stored response. A root's
	// request that the user allowed is stored under the root's mutation id too, so its retry replays the host.
	if replay, done, err := d.replayedMutation(ctx, req.Msg.Meta, agentmeshv1connect.MeshServiceAddHostProcedure); err != nil {
		return nil, err
	} else if done {
		out := &v1.AddHostResponse{}
		if err := proto.Unmarshal(replay, out); err != nil {
			return nil, err
		}
		return connect.NewResponse(out), nil
	}
	p, err := d.parseHostLink(req.Msg.Uri)
	if err != nil {
		return nil, err
	}
	var lead *v1.Agent
	if actor.Id != localDeviceID {
		// A lead the user asked, in a turn of theirs, pairs a new host by itself. One that is paired already waits: a link
		// may name a host and lead to another. So does a new knowledge home, which gets every secret.
		_, known := d.store.Read(ctx).GetHostByHostID(p.HostID)
		if lead, err = d.mayTrust(ctx, byWord); err != nil || req.Msg.KnowledgeHome || !errors.Is(known, store.ErrNotFound) {
			return d.holdAddHost(ctx, actor, req.Msg, p)
		}
		if err := d.takeTrust(ctx, lead); err != nil {
			return nil, err
		}
	}
	h, err := d.addHost(ctx, req.Msg.Meta, p, req.Msg.Name, req.Msg.KnowledgeHome)
	if err != nil {
		return nil, err
	}
	if lead != nil {
		d.tellTrust(ctx, lead, say.Say("{agent} paired this computer with {host}", lead.Name, h.Name), say.Say("Undo: remove the host in Settings."), false)
	}
	return connect.NewResponse(&v1.AddHostResponse{Host: h}), nil
}

// parseHostLink reads and checks a host link before anything is redeemed or asked.
func (d *Daemon) parseHostLink(uri string) (pairing.Payload, error) {
	p, err := pairing.ParseURI(strings.TrimSpace(uri))
	if err != nil {
		return p, invalid("%v", err)
	}
	if !p.ForHost {
		return p, invalid("that is a device link, not a host link: mint it with `mesh pair --for-host`")
	}
	if p.HostID == d.daemonID {
		return p, invalid("that link is this host's own")
	}
	if p.CertFingerprint == "" {
		return p, invalid("the host link has no certificate fingerprint")
	}
	if !validHostID(p.HostID) {
		return p, invalid("the host link names an unusable daemon id %q", p.HostID)
	}
	return p, nil
}

// addHost redeems a checked host link and records the host, and with knowledgeHome makes it the knowledge home in
// the same write. ctx carries the actor the write is recorded under.
func (d *Daemon) addHost(ctx context.Context, meta *v1.RequestMeta, p pairing.Payload, label string, knowledgeHome bool) (*v1.Host, error) {
	route := remote.FromPayload(p)
	// The same id on every try of this link from here: a try whose answer was lost is answered again by the host.
	var redeemID string
	if key, kerr := d.redeemKey(); kerr == nil {
		redeemID = remote.RedeemID(key, p.Token)
	} else {
		d.log.Warn("no redeem key: this link can't be retried if its answer is lost", "err", kerr)
	}
	agent, err := remote.Redeem(ctx, route, p.Token, redeemID, d.daemonID, d.hostName)
	if err != nil {
		if strings.Contains(err.Error(), "pairing token already used") {
			// The link was redeemed before, and not by a try from here the host could answer again: by someone else, a
			// host that predates redeem ids, or a try too late or too often retried.
			if old, gerr := d.store.Read(ctx).GetHostByHostID(p.HostID); gerr == nil {
				return nil, failedPrecondition("cannot reach host %s: %v. This host already has a link to it, as %q: the user can check it with `mesh host ping %s`; else mint a new link there and pair again",
					p.HostName, err, old.Name, old.Name)
			}
			return nil, failedPrecondition("cannot reach host %s: %v. Mint a new link there (`mesh pair --for-host`) and pair again; its log (`pairing refused` or `pairing redeemed`) says when this one was spent",
				p.HostName, err)
		}
		return nil, failedPrecondition("cannot reach host %s: %v", p.HostName, err)
	}
	// The name the user was shown (addHostSummary): the label, else the link's own name, cut the same way; never the
	// name the other host answers with, which nobody approved.
	name := cutLine(strings.TrimSpace(label), maxHostLabel)
	if name == "" {
		name = cutLine(strings.TrimSpace(p.HostName), maxHostLabel)
	}
	if name == "" {
		name = agent.HostID
	}
	if agent.HostID != p.HostID {
		return nil, failedPrecondition("host %s answered as %s: remove it and pair again", name, agent.HostID)
	}
	if !validHostID(agent.HostID) {
		return nil, failedPrecondition("host %s answered with an unusable daemon id %q", name, agent.HostID)
	}
	if cert := agent.CertFingerprint; cert != "" && cert != p.CertFingerprint {
		return nil, failedPrecondition("host %s answered with a different certificate than its link names", name)
	}
	if agent.Class != v1.ActorClass_ACTOR_CLASS_HOST {
		return nil, failedPrecondition("host %s answered as %s, not as a host: remove it and pair again", name, agent.Class)
	}
	var homeLeaf settings.Leaf
	if knowledgeHome {
		if homeLeaf, err = d.leaf("knowledge.home"); err != nil {
			return nil, err
		}
	}
	now := d.now()
	h := &v1.Host{
		Id:              ids.New("ho", 10),
		HostId:          agent.HostID,
		Name:            name,
		CertFingerprint: p.CertFingerprint,
		DirectUrl:       p.DirectURL,
		RelayUrl:        p.RelayURL,
		RelayTcp:        p.RelayTCP,
		AddedAt:         tsOf(now),
		LastSeenAt:      tsOf(now),
		Version:         "",
	}
	link := hostLinkFile{HostID: agent.HostID, Token: agent.DeviceToken, CertFingerprint: p.CertFingerprint,
		DirectURL: p.DirectURL, RelayURL: p.RelayURL, RelayTCP: p.RelayTCP, RelayClientToken: p.RelayClientToken}
	// Keep the link in step with the row: a second pairing of the same host rewrites both, and a failed write must
	// leave the link this state dir already had (the row it belongs to was not changed either).
	prev, prevErr := os.ReadFile(d.paths.HostLink(agent.HostID))
	if err := d.putHostLink(link); err != nil {
		return nil, err
	}
	out := &v1.AddHostResponse{}
	_, werr := d.write(ctx, meta, agentmeshv1connect.MeshServiceAddHostProcedure, out, func(t *store.Tx) error {
		if old, err := t.GetHostByHostID(agent.HostID); err == nil {
			h.Id = old.Id
		} else if !errors.Is(err, store.ErrNotFound) {
			return err
		}
		if err := t.PutHost(h); err != nil {
			return err
		}
		if knowledgeHome {
			// By the record id, never the name: a ref is looked up as an id first (hostByRef), so a name that is
			// another host's id would point the home at that host instead of the one the user approved.
			if _, _, err := d.changeSetting(t, homeLeaf, h.Id, false); err != nil {
				return err
			}
		}
		out.Host = h
		return nil
	})
	if werr != nil {
		if prevErr == nil {
			_ = os.WriteFile(d.paths.HostLink(agent.HostID), prev, 0o600)
		} else {
			_ = os.Remove(d.paths.HostLink(agent.HostID))
		}
		return nil, werr
	}
	d.log.Info("paired a host", "host", h.HostId, "name", h.Name, "by", auth.ActorFrom(ctx).GetName(), "knowledge_home", knowledgeHome)
	if knowledgeHome {
		d.removeKnowledgeCache()
		d.refreshKnowledgeSoon()
	}
	return h, nil
}

// maxHostLabel is the longest name a root may give a host it asks to pair: the prompt shows it whole, so the user
// approves the name that is stored.
const maxHostLabel = 60

// addHostTool names a root's held pairing request in the prompt lists.
const addHostTool = "mesh host add"

// addHostSummary is what the user is shown of a root's pairing request: what the link names, never its tokens.
// Making the host the knowledge home leads, since it is the part a misled root would ask for.
func addHostSummary(p pairing.Payload, label string, knowledgeHome bool, replaces string) string {
	// The label is the root's text: quoted and short, so it can't pass for the daemon's words; the link's own name and
	// the daemon id, from the link, follow it.
	// Every string but the daemon id (checked by parseHostLink) comes from the link or the root: each is quoted and
	// cut, so a crafted link can't write words of its own into what the user approves.
	quote := func(s string, n int) string { return codeSpan(cutLine(s, n)) }
	name := quote(label, maxHostLabel)
	if strings.TrimSpace(label) == "" {
		name = p.HostID
		if strings.TrimSpace(p.HostName) != "" {
			name = quote(p.HostName, maxHostLabel)
		}
	}
	fp := quote(strings.TrimPrefix(p.CertFingerprint, "sha256:"), 16)
	var route []string
	if p.RelayTCP != "" {
		route = append(route, "relay "+quote(p.RelayTCP, 120))
	} else if p.RelayURL != "" {
		route = append(route, "relay "+quote(p.RelayURL, 120))
	}
	if p.DirectURL != "" {
		route = append(route, "direct "+quote(p.DirectURL, 120))
	}
	who := fmt.Sprintf("%s (%s, fingerprint %s)", name, p.HostID, fp)
	var b strings.Builder
	if knowledgeHome {
		fmt.Fprintf(&b, "Make %s your knowledge home: agents will read secrets and server notes from it", who)
		if replaces != "" {
			fmt.Fprintf(&b, " instead of %s", quote(replaces, maxHostLabel))
		}
		b.WriteString(". Pairs it first")
	} else {
		fmt.Fprintf(&b, "Pair %s with this host", who)
	}
	if strings.TrimSpace(label) != "" && p.HostName != "" && strings.TrimSpace(label) != p.HostName {
		fmt.Fprintf(&b, "; its link calls it %s", quote(p.HostName, maxHostLabel))
	}
	if len(route) > 0 {
		fmt.Fprintf(&b, "; reached by %s", strings.Join(route, ", "))
	}
	return b.String()
}

// holdAddHost holds a root's pairing request for the user, as a prompt the apps show (`mesh permissions`), and
// answers at once with its id: the root's call does not wait (a CLI's tool call would time out first). The link,
// token included, stays in this goroutine's memory only. Allowed, the host is paired with the root as the write's
// actor; allowed or not, the root is told the outcome. Like every prompt it lives in memory: a daemon restart
// drops it, and nothing is paired.
func (d *Daemon) holdAddHost(ctx context.Context, actor *v1.Actor, msg *v1.AddHostRequest, p pairing.Payload) (*connect.Response[v1.AddHostResponse], error) {
	r := d.store.Read(ctx)
	a, err := d.getAgent(r, actor.Id)
	if err != nil {
		return nil, err
	}
	if a.Bridge {
		return nil, denied("a bridge root may not pair a host here")
	}
	// A root told of the knowledge store, or a holder root on a host that has none at all yet (`knowledge.home`
	// unset and no local store: a new machine pairing its home). The request discloses nothing to it; the
	// user's yes decides. Told of private guidance alone (`models.training` `accept`) does not count.
	if !d.storeTold(r, a) && !(d.noKnowledgeYet(r) && d.knowledgeHolder(r, a)) {
		return nil, denied("only a root told of the user's knowledge store may ask to pair a host: the request is held for the user in the app; ask there, never ask them to run a command in their own terminal")
	}
	if n := len([]rune(strings.TrimSpace(msg.Name))); n > maxHostLabel {
		return nil, invalid("a host's name is at most %d characters (this one has %d)", maxHostLabel, n)
	}
	wait := d.permissionWait(r, true)
	if wait <= 0 {
		return nil, failedPrecondition("permission.user_wait is 0, so nothing is held for the user in the app: turn waiting on in Settings and ask again")
	}
	// The home it would replace, by the name the user knows it by.
	var replaces string
	if msg.KnowledgeHome {
		if v, err := d.Setting(r, "knowledge.home"); err == nil {
			if ref, _ := v.(string); strings.TrimSpace(ref) != "" {
				replaces = ref
				if h, err := hostByRef(r, ref); err == nil {
					replaces = h.Name
					if h.HostId == p.HostID {
						replaces = "" // the same host paired again: it stays the home
					}
				}
			} else if !d.noKnowledgeYet(r) {
				replaces = "this host's own store"
			}
		}
	}
	pp := &pendingPermission{ch: make(chan permDecision, 1), daemonHeld: true, heldHost: p.HostID}
	pp.Id, pp.RunId, pp.AgentId, pp.AgentName = ids.New("p", 8), a.RunId, a.Id, a.Name
	pp.Kind, pp.Tool, pp.ForUser = v1.PermissionKind_PERMISSION_KIND_TOOL, addHostTool, true
	pp.Summary = cutLine(addHostSummary(p, msg.Name, msg.KnowledgeHome, replaces), maxHeldSummary)
	pp.Since = tsOf(d.now())
	// Listed and said ("asked") in one write, as RequestPermission does: a decision can only come once it is listed.
	listed := false
	if err := d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error {
		// Checked and added under one lock: two calls at once for the same host hold one prompt.
		switch d.perms.addUnlessHeldHost(pp, maxHeldPerAgent) {
		case heldSameHost:
			return failedPrecondition("a request of yours to pair host %s already waits for the user: wait for its answer", p.HostID)
		case heldTooMany:
			return failedPrecondition("%d requests of yours to pair a host already wait for the user: wait for their answers", maxHeldPerAgent)
		}
		listed = true
		_, err := tx.AppendEvent(&v1.Event{RunId: pp.RunId, AgentId: pp.AgentId, Payload: &v1.Event_PermissionChanged{
			PermissionChanged: &v1.PermissionChanged{Id: pp.Id, AgentName: pp.AgentName, State: "asked"}}})
		return err
	}); err != nil {
		if listed {
			d.perms.take(pp.Id)
		}
		return nil, err
	}
	// Only what the approved write needs: the mutation id (a retry replays it), no expiry (the user answers later).
	meta := &v1.RequestMeta{MutationId: msg.Meta.GetMutationId()}
	label, knowledgeHome := msg.Name, msg.KnowledgeHome
	if !d.goBG(func() { d.awaitAddHost(actor, a, pp, wait, meta, p, label, knowledgeHome) }) {
		d.perms.take(pp.Id)
		d.permissionEvent(ctx, &pp.PendingPermission, "ended")
		return nil, connect.NewError(connect.CodeUnavailable, errors.New("the daemon is stopping"))
	}
	if d.push != nil {
		d.push.announce(context.WithoutCancel(ctx), &v1.Event{RunId: pp.RunId, AgentId: pp.AgentId}, &notice.Notice{Kind: notice.Input,
			// Only what to do: the request names the user's hosts and routes, which a push payload never carries.
			Title: say.Say("{agent} asks to pair a host", a.Name), Body: say.Say("Allow or deny it in the app."),
			AgentID: pp.AgentId, Tab: notice.TabChat, ForUser: true, Tag: "perm:" + pp.Id})
	}
	d.log.Info("a root asks to pair a host: held for the user", "agent", a.Name, "permission", pp.Id, "host", p.HostID, "knowledge_home", knowledgeHome)
	return connect.NewResponse(&v1.AddHostResponse{PermissionId: pp.Id}), nil
}

// maxHeldPerAgent is how many pairing requests of one agent may wait for the user at once: each is a prompt and a
// push notice, and a link is not checked with its host before it is held.
const maxHeldPerAgent = 3

// noKnowledgeYet reports a host with no knowledge store at all: `knowledge.home` unset and nothing stored here.
func (d *Daemon) noKnowledgeYet(r store.Reader) bool {
	v, err := d.Setting(r, "knowledge.home")
	if s, ok := v.(string); err != nil || !ok || strings.TrimSpace(s) != "" {
		return false
	}
	// Read here, not by knowledgeCounts, which reads a failure as empty: a read error must not open the exception.
	hs, err := r.ListKnowledgeHosts()
	if err != nil {
		return false
	}
	ns, err := r.ListKnowledgeNotes()
	return err == nil && len(hs)+len(ns) == 0
}

// maxHeldSummary is how much of a daemon-held request's summary the user is shown: more than a command's, since it
// names a host, its id, fingerprint and routes.
const maxHeldSummary = 600

// awaitAddHost waits for the user's answer to a held pairing request, pairs on a yes, and tells the root.
func (d *Daemon) awaitAddHost(actor *v1.Actor, a *v1.Agent, pp *pendingPermission, wait time.Duration, meta *v1.RequestMeta, p pairing.Payload, label string, knowledgeHome bool) {
	ctx, cancel := d.stopCtx()
	defer cancel()
	timer := time.NewTimer(wait)
	defer timer.Stop()
	head := "[mesh host add " + pp.Id + "] "
	var dec permDecision
	select {
	case dec = <-pp.ch:
	case <-timer.C:
	case <-ctx.Done():
	}
	if dec.decision == "" {
		if _, pending := d.perms.take(pp.Id); !pending {
			// A decision was taken as the wait ended: it is on its way.
			select {
			case dec = <-pp.ch:
			case <-ctx.Done():
				return
			}
		} else {
			d.permissionEvent(context.Background(), &pp.PendingPermission, "ended")
			if ctx.Err() != nil {
				return // the daemon stops: the request goes with it, as every held prompt does
			}
			d.tellRoot(a, head+"The user did not answer in time: nothing was paired. Ask again with a fresh link (`mesh pair --for-host --ttl-seconds 3600` there) when the user is around.")
			return
		}
	}
	if dec.decision != "allow" {
		why := strings.TrimSpace(dec.reason)
		if why == "" {
			why = "no reason given"
		}
		d.tellRoot(a, head+"The user denied pairing the host: "+codeSpan(cutLine(why, maxPermissionSummary))+" (the user's words). Nothing was paired.")
		return
	}
	actx, acancel := context.WithTimeout(auth.WithActor(ctx, actor), 2*time.Minute)
	defer acancel()
	h, err := d.addHost(actx, meta, p, label, knowledgeHome)
	if err != nil {
		var ce *connect.Error
		msg := err.Error()
		if errors.As(err, &ce) {
			msg = ce.Message()
		}
		d.tellRoot(a, head+"The user allowed it, but pairing failed: "+msg)
		return
	}
	text := fmt.Sprintf("%sThe user allowed it: paired %s (%s).", head, h.Name, h.HostId)
	if knowledgeHome {
		text += " It is the knowledge home now: check it with `mesh knowledge status`."
	}
	d.tellRoot(a, text)
}

// tellRoot sends the daemon's info to an agent and rings it (a pairing request's outcome, a lease at its cap). A failure is only logged: the outcome is in the log too.
func (d *Daemon) tellRoot(a *v1.Agent, text string) {
	d.tellRootWith(a, text, false)
}

// tellRootQuiet is tellRoot for a host alert that needs nothing from the lead (unreachable, answers again).
func (d *Daemon) tellRootQuiet(a *v1.Agent, text string) {
	d.tellRootWith(a, text, true)
}

func (d *Daemon) tellRootWith(a *v1.Agent, text string, quiet bool) {
	var told *v1.Message
	err := d.store.Write(context.Background(), meshdActor, "", func(tx *store.Tx) error {
		cur, err := tx.GetAgent(a.Id)
		if err != nil {
			return err
		}
		if quiet {
			told, err = d.tellQuietTx(tx, inRun(cur, a.RunId), nil, text)
		} else {
			told, err = tellTx(tx, inRun(cur, a.RunId), text)
		}
		return err
	})
	if err != nil {
		d.log.Warn("could not tell a root", "agent", a.Name, "err", err, "text", text)
		return
	}
	d.ringMsg(told)
}

// validHostID keeps a daemon id from a link safe as a file name under the state dir.
func validHostID(id string) bool {
	if id == "" || len(id) > 128 {
		return false
	}
	for _, c := range id {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

// ListHosts lists the paired hosts, newest first. It carries no secret.
// Any device paired to this host may list them (a phone on another machine picks where a worker runs), and a root
// may once it was told of the user's knowledge store (the hosts' names and routes are the user's server facts); no
// other agent may.
func (d *Daemon) ListHosts(ctx context.Context, req *connect.Request[v1.ListHostsRequest]) (*connect.Response[v1.ListHostsResponse], error) {
	actor := auth.ActorFrom(ctx)
	if actor != nil && actor.Class == v1.ActorClass_ACTOR_CLASS_ROOT {
		r := d.store.Read(ctx)
		a, err := d.getAgent(r, actor.Id)
		if err != nil {
			return nil, err
		}
		if a.Bridge || !d.storeTold(r, a) {
			return nil, denied("only a device, or a root told of the user's knowledge store, may list paired hosts")
		}
		if err := d.markStoreRead(r, a); err != nil { // the hosts' names and routes are the user's server facts
			return nil, err
		}
	} else if actor == nil || actor.Class != v1.ActorClass_ACTOR_CLASS_DEVICE {
		return nil, denied("only a device, or a root told of the user's knowledge store, may list paired hosts")
	}
	hosts, err := d.store.Read(ctx).ListHosts()
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&v1.ListHostsResponse{Hosts: hosts}), nil
}

// RemoveHost forgets a paired host and its link. The other host keeps this one's device until it is revoked there.
func (d *Daemon) RemoveHost(ctx context.Context, req *connect.Request[v1.RemoveHostRequest]) (*connect.Response[v1.RemoveHostResponse], error) {
	var lead *v1.Agent
	if a := auth.ActorFrom(ctx); a != nil && IsAgent(a.Class) {
		var err error
		if lead, err = d.mayTrust(ctx, byWord); err != nil {
			return nil, err
		}
		r := d.store.Read(ctx)
		h, err := hostByRef(r, req.Msg.Host)
		if err != nil {
			return nil, err
		}
		if _, home, err := d.knowledgeHome(r); err != nil || home.GetId() == h.Id {
			return nil, denied("%s keeps the user's secrets and notes: removing it stays for the user", h.Name)
		}
		if err := d.takeTrust(ctx, lead); err != nil {
			return nil, err
		}
	} else if err := requireHostDevice(ctx, "remove a paired host"); err != nil {
		return nil, err
	}
	// Looked up inside the write only: a replay after the removal must get its stored answer, not NotFound.
	var found *v1.Host
	var rrs []*v1.RemoteRun // listed before DeleteHost, which deletes the host's remote runs with it
	out := &v1.RemoveHostResponse{}
	replayed, err := d.write(ctx, req.Msg.Meta, agentmeshv1connect.MeshServiceRemoveHostProcedure, out, func(t *store.Tx) error {
		h, err := hostByRef(t.Reader, req.Msg.Host)
		if err != nil {
			return err
		}
		found = h
		all, err := t.ListRemoteRuns()
		if err != nil {
			return err
		}
		for _, rr := range all {
			if rr.HostId == h.Id {
				rrs = append(rrs, rr)
			}
		}
		if err := t.DeleteHost(h.Id); err != nil {
			return err
		}
		out.HostId = h.HostId
		return nil
	})
	if err != nil {
		return nil, err
	}
	if replayed {
		// A replay's side effects ran with the first call: the link and guest runs may already be a new pairing.
		return connect.NewResponse(out), nil
	}
	if lead != nil {
		d.tellTrust(ctx, lead, say.Say("{agent} removed the host {host}", lead.Name, found.Name), say.Say("Undo: pair the two computers again."), false)
	}
	// Close the guest runs this daemon led there and drop their bridge tokens: a ROOT token left on disk is a
	// live credential even after the host row is gone. Best effort: the link may already be unreachable.
	if route, token, err := d.hostRoute(found); err == nil {
		if c, err := remote.Dial(ctx, route, token); err == nil {
			for _, rr := range rrs {
				if rr.HostId == found.Id {
					_, _ = c.Mesh.CloseGuestRun(ctx, connect.NewRequest(&v1.CloseGuestRunRequest{RunId: rr.RunId}))
				}
			}
			c.HTTP.CloseIdleConnections()
		}
	}
	for _, rr := range rrs {
		if rr.HostId == found.Id {
			_ = os.Remove(d.paths.RemoteRunLink(found.HostId, rr.RunId))
		}
	}
	_ = os.Remove(d.paths.HostLink(out.HostId))
	if paths, err := filepath.Glob(filepath.Join(d.paths.Hosts(), "remote-"+out.HostId+"-*.json")); err == nil {
		for _, p := range paths {
			_ = os.Remove(p)
		}
	}
	return connect.NewResponse(out), nil
}

// PingHost checks a paired host and records what it answered. A host that does not answer is reported as
// unreachable with why and the call fails with the same reason; the failure is stored on the host but not under
// the mutation id, so a retry dials again instead of replaying the failure.
func (d *Daemon) PingHost(ctx context.Context, req *connect.Request[v1.PingHostRequest]) (*connect.Response[v1.PingHostResponse], error) {
	if a := auth.ActorFrom(ctx); a != nil && IsAgent(a.Class) {
		if err := d.requireTrustedRoot(ctx); err != nil {
			return nil, err
		}
	} else if err := requireHostDevice(ctx, "ping a paired host"); err != nil {
		return nil, err
	}
	read := d.store.Read(ctx)
	h, err := hostByRef(read, req.Msg.Host)
	if err != nil {
		return nil, err
	}
	route, token, err := d.hostRoute(h)
	if err != nil {
		return nil, err
	}
	pingCtx, cancel := context.WithTimeout(ctx, 20e9)
	defer cancel()
	hello, pingErr := remote.Hello(pingCtx, route, token)
	out := &v1.PingHostResponse{Host: h}
	if pingErr == nil {
		if c := hello.GetActor().GetClass(); c != v1.ActorClass_ACTOR_CLASS_HOST {
			pingErr = failedPrecondition("host %s answers as %s, not a paired host", h.Name, c)
		}
	}
	if pingErr != nil {
		// Record why, with a plain write (no mutation id): a retry with the same id must dial again rather than
		// replay the failure, but the host list must still show it unreachable.
		_, _ = d.write(ctx, nil, agentmeshv1connect.MeshServicePingHostProcedure, &v1.PingHostResponse{},
			func(t *store.Tx) error {
				stored, err := t.GetHost(h.Id)
				if err != nil {
					return err
				}
				stored.Unreachable = true
				stored.LastError = pingErr.Error()
				return t.PutHost(stored)
			})
		return nil, failedPrecondition("host %s is unreachable: %v", h.Name, pingErr)
	} else {
		out.Host.Unreachable = false
		out.Host.LastError = ""
		out.Host.LastSeenAt = tsOf(d.now())
		out.Host.Version = hello.GetVersion()
		out.ServerTime = hello.GetServerTime()
		out.ProtocolVersion = hello.GetProtocolVersion()
		out.Version = hello.GetVersion()
		d.outboxKick() // what waited for the host may go now
		if id := hello.GetDaemonId(); id != "" && id != h.HostId {
			return nil, failedPrecondition("host %s now answers with daemon id %s: remove it and pair again", h.Name, id)
		}
	}
	_, werr := d.write(ctx, req.Msg.Meta, agentmeshv1connect.MeshServicePingHostProcedure, out, func(t *store.Tx) error {
		stored, err := t.GetHost(h.Id)
		if err != nil {
			return err
		}
		stored.Unreachable = out.Host.Unreachable
		stored.LastError = out.Host.LastError
		if !out.Host.Unreachable {
			stored.LastSeenAt = out.Host.LastSeenAt
			stored.Version = out.Host.Version
		}
		if err := t.PutHost(stored); err != nil {
			return err
		}
		out.Host = stored
		return nil
	})
	if werr != nil {
		return nil, werr
	}
	return connect.NewResponse(out), nil
}

// CreateGuestRun starts a run on this host for the paired host that called it, with a bridge ROOT agent and a
// run-scoped token for it: the caller then acts as that root, under the same run scope as any root here.
func (d *Daemon) CreateGuestRun(ctx context.Context, req *connect.Request[v1.CreateGuestRunRequest]) (*connect.Response[v1.CreateGuestRunResponse], error) {
	actor := auth.ActorFrom(ctx)
	if actor == nil || actor.Class != v1.ActorClass_ACTOR_CLASS_HOST {
		return nil, denied("only a paired host may create a guest run")
	}
	title := strings.TrimSpace(req.Msg.Title)
	if title == "" {
		title = "guest run"
	}
	if r := []rune(title); len(r) > maxRunTitle {
		title = string(r[:maxRunTitle])
	}
	localRunID := strings.TrimSpace(req.Msg.LocalRunId)
	if len(localRunID) > maxLocalRunID {
		return nil, invalid("the local run id is longer than %d bytes", maxLocalRunID)
	}
	if localRunID != "" {
		// A create whose answer was lost, retried without its mutation id: the run it already made is here.
		if g, err := d.store.Read(ctx).GuestRunByLocalRun(actor.Id, localRunID); err == nil {
			out, gerr := d.regrantGuestRun(ctx, actor, g)
			if gerr == nil {
				return connect.NewResponse(out), nil
			}
			if !errors.Is(gerr, errGuestRunGone) {
				return nil, gerr
			}
			// Its run is closed or gone: forget the row and make a new guest run for this caller.
			_ = d.store.Write(ctx, actor, "", func(t *store.Tx) error {
				return t.DeleteGuestRun(actor.Id, localRunID)
			})
		} else if !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
	}
	token := auth.NewToken()
	out := &v1.CreateGuestRunResponse{}
	replayed, err := d.writeRedacted(ctx, req.Msg.Meta, agentmeshv1connect.MeshServiceCreateGuestRunProcedure, out, func(t *store.Tx) error {
		if localRunID != "" {
			// Checked again here, inside the write transaction: a create retried at the same moment as another
			// commits its row after the read above, and must answer with that run, not make a second.
			g, err := t.GuestRunByLocalRun(t.Actor.Id, localRunID)
			switch {
			case err == nil:
				run, rerr := t.GetRun(g.RunID)
				if rerr != nil && !errors.Is(rerr, store.ErrNotFound) {
					return rerr
				}
				if rerr == nil && run.Status == v1.RunStatus_RUN_STATUS_OPEN {
					agent, aerr := regrantBridgeTokenTx(t, g.RunID, g.BridgeAgentID, localRunID, token)
					if aerr == nil {
						out.Run, out.Agent, out.Token = run, agent, token
						out.HostId, out.HostName = d.daemonID, d.hostName
						return nil
					}
					if !errors.Is(aerr, errGuestRunGone) {
						return aerr
					}
				}
				// Its run closed or its bridge agent is gone: forget the row and make a fresh guest run.
				if derr := t.DeleteGuestRun(t.Actor.Id, localRunID); derr != nil {
					return derr
				}
			case !errors.Is(err, store.ErrNotFound):
				return err
			}
		}
		var run *v1.Run
		for try := 0; ; try++ {
			run = &v1.Run{Id: ids.New("r", 6), Title: title, Status: v1.RunStatus_RUN_STATUS_OPEN,
				CreatedAt: tsOf(t.Now()), CreatedBy: t.Actor}
			err := t.PutRun(run)
			if err == nil {
				break
			}
			if !errors.Is(err, store.ErrExists) || try == 5 {
				return err
			}
		}
		if err := d.ensureRunDir(run.Id); err != nil {
			return err
		}
		base := strings.TrimSpace(req.Msg.Name)
		if base == "" {
			base = "bridge"
		}
		name, err := uniqueAgentName(t.Reader, run.Id, base)
		if err != nil {
			return err
		}
		now := t.Now()
		agent := &v1.Agent{Id: ids.New("a", 10), RunId: run.Id, Name: name,
			Role: v1.AgentRole_AGENT_ROLE_ROOT, Bridge: true, Job: "plan", State: v1.AgentState_AGENT_STATE_IDLE,
			About: strings.TrimSpace(req.Msg.About), AboutSource: "host", CreatedAt: tsOf(now), LastActivity: tsOf(now)}
		if err := t.PutAgent(agent); err != nil {
			return err
		}
		if err := t.PutToken(auth.Hash(token), store.TokenRecord{Class: v1.ActorClass_ACTOR_CLASS_ROOT,
			SubjectID: agent.Id, Name: agent.Name, RunID: run.Id}); err != nil {
			return err
		}
		if localRunID != "" {
			if err := t.PutGuestRun(store.GuestRun{HostID: actor.Id, LocalRunID: localRunID, RunID: run.Id,
				BridgeAgentID: agent.Id, CreatedAt: now}); err != nil {
				return err
			}
		}
		if _, err := t.AppendEvent(&v1.Event{RunId: run.Id,
			Payload: &v1.Event_RunStarted{RunStarted: &v1.RunStarted{Run: run}}}); err != nil {
			return err
		}
		if _, err := t.AppendEvent(&v1.Event{RunId: run.Id, AgentId: agent.Id,
			Payload: &v1.Event_AgentSpawned{AgentSpawned: &v1.AgentSpawned{Agent: agent}}}); err != nil {
			return err
		}
		out.Run, out.Agent, out.Token = run, agent, token
		out.HostId, out.HostName = d.daemonID, d.hostName
		return nil
	}, func(m proto.Message) proto.Message {
		// The bridge root token is a secret: keep the idempotency record, not the token, as CreatePairing does.
		r := proto.Clone(m).(*v1.CreateGuestRunResponse)
		r.Token = ""
		return r
	})
	if err != nil {
		return nil, err
	}
	if replayed && out.Token == "" {
		// The stored answer keeps the run and its bridge agent but not the token (a secret is scrubbed): mint a
		// fresh one for that agent, so a create the caller never saw answered is not a dead end.
		if out.Run.GetId() == "" || out.Agent.GetId() == "" || !out.Agent.GetBridge() {
			return nil, failedPrecondition("the guest run was already created: its token cannot be issued again")
		}
		fresh := auth.NewToken()
		agent, err := d.regrantBridgeToken(ctx, actor, out.Run.Id, out.Agent.Id, localRunID, fresh)
		if errors.Is(err, errGuestRunGone) {
			return nil, failedPrecondition("the guest run was already created and has since closed: spawn it again")
		}
		if err != nil {
			return nil, err
		}
		out.Agent, out.Token = agent, fresh
	}
	return connect.NewResponse(out), nil
}

// errGuestRunGone says a guest run row points at a run or bridge agent that is closed or deleted.
var errGuestRunGone = errors.New("the guest run is gone")

// maxLocalRunID bounds the caller's own run id the guest run is filed under.
const maxLocalRunID = 64

// regrantGuestRun answers a retried create from the guest run this caller already made: the same run and bridge
// agent, a fresh bridge token (the previous one is revoked), so no second run is started.
func (d *Daemon) regrantGuestRun(ctx context.Context, actor *v1.Actor, g store.GuestRun) (*v1.CreateGuestRunResponse, error) {
	run, err := d.store.Read(ctx).GetRun(g.RunID)
	if err != nil || run.Status != v1.RunStatus_RUN_STATUS_OPEN {
		return nil, errGuestRunGone
	}
	token := auth.NewToken()
	agent, err := d.regrantBridgeToken(ctx, actor, g.RunID, g.BridgeAgentID, g.LocalRunID, token)
	if err != nil {
		return nil, err
	}
	return &v1.CreateGuestRunResponse{Run: run, Agent: agent, Token: token, HostId: d.daemonID,
		HostName: d.hostName}, nil
}

// regrantBridgeToken replaces the bridge root's run token with token, keeping the run and the agent as they are.
func (d *Daemon) regrantBridgeToken(ctx context.Context, actor *v1.Actor, runID, agentID, localRunID,
	token string) (*v1.Agent, error) {
	var agent *v1.Agent
	err := d.store.Write(ctx, actor, "", func(t *store.Tx) error {
		a, err := regrantBridgeTokenTx(t, runID, agentID, localRunID, token)
		if err != nil {
			return err
		}
		agent = a
		return nil
	})
	return agent, err
}

// regrantBridgeTokenTx is regrantBridgeToken in a transaction the caller already holds.
func regrantBridgeTokenTx(t *store.Tx, runID, agentID, localRunID, token string) (*v1.Agent, error) {
	run, err := t.GetRun(runID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && run.Status != v1.RunStatus_RUN_STATUS_OPEN) {
		return nil, errGuestRunGone
	}
	if err != nil {
		return nil, err
	}
	a, err := t.GetAgent(agentID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && (a.RunId != runID || !a.Bridge)) {
		return nil, errGuestRunGone
	}
	if err != nil {
		return nil, err
	}
	if err := t.RevokeTokens(a.Id); err != nil {
		return nil, err
	}
	if err := t.PutToken(auth.Hash(token), store.TokenRecord{Class: v1.ActorClass_ACTOR_CLASS_ROOT,
		SubjectID: a.Id, Name: a.Name, RunID: runID}); err != nil {
		return nil, err
	}
	if localRunID != "" {
		if err := t.PutGuestRun(store.GuestRun{HostID: t.Actor.Id, LocalRunID: localRunID, RunID: runID,
			BridgeAgentID: a.Id, CreatedAt: t.Now()}); err != nil {
			return nil, err
		}
	}
	return a, nil
}

// CloseGuestRun closes a guest run for the host that created it, with StopRun's worktree removal. The bridge root
// token a leading host holds is a ROOT token and may not stop runs; this HOST-only call is how it closes its run.
func (d *Daemon) CloseGuestRun(ctx context.Context, req *connect.Request[v1.CloseGuestRunRequest]) (*connect.Response[v1.CloseGuestRunResponse], error) {
	actor := auth.ActorFrom(ctx)
	if actor == nil || actor.Class != v1.ActorClass_ACTOR_CLASS_HOST {
		return nil, denied("only the host that created a guest run may close it")
	}
	run, err := d.store.Read(ctx).GetRun(req.Msg.RunId)
	if errors.Is(err, store.ErrNotFound) {
		return nil, notFound("no run %q", req.Msg.RunId)
	}
	if err != nil {
		return nil, err
	}
	if run.CreatedBy.GetClass() != v1.ActorClass_ACTOR_CLASS_HOST || run.CreatedBy.GetId() != actor.Id {
		return nil, denied("run %q was not created by this host", req.Msg.RunId)
	}
	if _, _, err := d.stopRun(ctx, connect.NewRequest(&v1.StopRunRequest{RunId: run.Id}), false); err != nil {
		return nil, err
	}
	run.Status = v1.RunStatus_RUN_STATUS_CLOSED
	return connect.NewResponse(&v1.CloseGuestRunResponse{Run: run}), nil
}

// replayedMutation returns the stored response of an applied write by this actor and whether it was found.
func (d *Daemon) replayedMutation(ctx context.Context, meta *v1.RequestMeta, procedure string) ([]byte, bool, error) {
	actor := auth.ActorFrom(ctx)
	mid := meta.GetMutationId()
	if actor == nil || mid == "" {
		return nil, false, nil
	}
	proc, raw, err := d.store.Read(ctx).Mutation(actor.Id, mid)
	if errors.Is(err, store.ErrNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if proc != procedure {
		return nil, false, reusedMutation(mid, proc)
	}
	return raw, true, nil
}
