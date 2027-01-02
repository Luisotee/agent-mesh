package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/fsutil"
	"github.com/Luisotee/agent-mesh/daemon/internal/ids"
	"github.com/Luisotee/agent-mesh/daemon/internal/remote"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// remoteRunLink is the bridge root's side of one guest run on a paired host: the token `CreateGuestRun` returned
// once, and the ids that tie the guest run to the local run that leads it. Beside the host link, never in the
// database.
type remoteRunLink struct {
	HostID        string `json:"host_id"`
	RunID         string `json:"run_id"`
	BridgeAgentID string `json:"bridge_agent_id"`
	Token         string `json:"token"`
}

func (d *Daemon) putRemoteRunLink(l remoteRunLink) error {
	if err := os.MkdirAll(d.paths.Hosts(), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(l, "", "  ")
	if err != nil {
		return err
	}
	return fsutil.WriteAtomic(d.paths.RemoteRunLink(l.HostID, l.RunID), append(b, '\n'), 0o600)
}

func (d *Daemon) remoteRunLinkFile(hostID, runID string) (remoteRunLink, error) {
	var l remoteRunLink
	b, err := os.ReadFile(d.paths.RemoteRunLink(hostID, runID))
	if err != nil {
		return l, err
	}
	if err := json.Unmarshal(b, &l); err != nil {
		return l, fmt.Errorf("remote run link for %s on %s: %w", runID, hostID, err)
	}
	return l, nil
}

// remoteRun returns the guest run this local run leads on h, making it (and its bridge root) on first use.
//
// One guest run per (host, local run): parallel spawns take this lock, and an existing row whose guest run no
// longer answers is an error, not a reason to mint another run (a second one splits the mirrors over two bridge
// roots, so their tasks and stops go to the wrong one).
func (d *Daemon) remoteRun(ctx context.Context, h *v1.Host, run *v1.Run) (remoteRunLink, *remote.Client, error) {
	mu := d.agentLock("remote-run:" + h.Id + ":" + run.Id)
	mu.Lock()
	defer mu.Unlock()
	r := d.store.Read(ctx)
	rr, err := r.GetRemoteRunByLocalRun(h.Id, run.Id)
	switch {
	case err == nil:
		l, lerr := d.remoteRunLinkFile(h.HostId, rr.RunId)
		if lerr != nil {
			return remoteRunLink{}, nil, failedPrecondition("the guest run %s on %s has no link: stop the run and "+
				"spawn it again", rr.RunId, h.Name)
		}
		c, cerr := d.dialHost(ctx, h, l.Token)
		if cerr != nil {
			return remoteRunLink{}, nil, failedPrecondition("the guest run %s on %s is gone: stop the run and spawn "+
				"it again (%v)", rr.RunId, h.Name, cerr)
		}
		return l, c, nil
	case !errors.Is(err, store.ErrNotFound):
		return remoteRunLink{}, nil, err
	}
	route, token, err := d.hostRoute(h)
	if err != nil {
		return remoteRunLink{}, nil, err
	}
	c, err := remote.Dial(ctx, route, token)
	if err != nil {
		return remoteRunLink{}, nil, failedPrecondition("cannot reach host %s: %v", h.Name, err)
	}
	title := "remote: " + strings.TrimSpace(run.Title)
	if strings.TrimSpace(run.Title) == "" {
		title = "remote: " + run.Id
	}
	if r := []rune(title); len(r) > maxRunTitle {
		title = string(r[:maxRunTitle])
	}
	res, err := c.Mesh.CreateGuestRun(ctx, connect.NewRequest(&v1.CreateGuestRunRequest{Title: title, Name: "bridge",
		LocalRunId: run.Id}))
	if err != nil {
		c.HTTP.CloseIdleConnections()
		return remoteRunLink{}, nil, err
	}
	// From here on this daemon acts as the guest run's bridge root: spawn, send and list stay inside that run.
	bridge, err := remote.New(c.Route, res.Msg.Token, c.Direct)
	if err != nil {
		c.HTTP.CloseIdleConnections()
		return remoteRunLink{}, nil, failedPrecondition("cannot use the guest run token: %v", err)
	}
	c.HTTP.CloseIdleConnections()
	c = bridge
	created := &v1.RemoteRun{Id: ids.New("rr", 10), HostId: h.Id, RunId: res.Msg.Run.Id, LocalRunId: run.Id,
		BridgeAgentId: res.Msg.Agent.Id, CreatedAt: tsOf(d.now())}
	// The link goes first: a row without its token cannot be used or repaired, while a link whose row is missing
	// is only an extra file (removed here) and the row is what every later lookup reads.
	l := remoteRunLink{HostID: h.HostId, RunID: res.Msg.Run.Id, BridgeAgentID: res.Msg.Agent.Id, Token: res.Msg.Token}
	if err := d.putRemoteRunLink(l); err != nil {
		c.HTTP.CloseIdleConnections()
		return remoteRunLink{}, nil, err
	}
	if err := d.store.Write(ctx, d.hostActor(h), "", func(tx *store.Tx) error {
		return tx.PutRemoteRun(created)
	}); err != nil {
		_ = os.Remove(d.paths.RemoteRunLink(l.HostID, l.RunID))
		// The guest run exists on the host with a live bridge token that nothing here remembers now: close it.
		_, _ = c.Mesh.CloseGuestRun(ctx, connect.NewRequest(&v1.CloseGuestRunRequest{RunId: l.RunID}))
		c.HTTP.CloseIdleConnections()
		return remoteRunLink{}, nil, err
	}
	d.goBG(func() { d.mirrorRemote(l) })
	return l, c, nil
}

// dialHost dials a paired host as the bridge root of the guest run laid out in l.
func (d *Daemon) dialHost(ctx context.Context, h *v1.Host, token string) (*remote.Client, error) {
	route, _, err := d.hostRoute(h)
	if err != nil {
		return nil, err
	}
	c, err := remote.Dial(ctx, route, token)
	if err != nil {
		return nil, failedPrecondition("cannot reach host %s: %v", h.Name, err)
	}
	return c, nil
}

// clientForMirror opens the guest run a mirror belongs to on its host. It asks each guest run of the local run
// for the mirror's remote id rather than trusting the local-run lookup: that is the one truth about which bridge
// token can reach it, even for a database left with duplicate guest-run rows by an older build.
func (d *Daemon) clientForMirror(ctx context.Context, a *v1.Agent) (remoteRunLink, *remote.Client, error) {
	r := d.store.Read(ctx)
	h, err := r.GetHost(a.HostId)
	if err != nil {
		return remoteRunLink{}, nil, notFound("no host for agent %s", a.Name)
	}
	rrs, err := r.ListRemoteRunsByLocalRun(a.RunId)
	if err != nil {
		return remoteRunLink{}, nil, err
	}
	var last error
	for _, rr := range rrs {
		if rr.HostId != h.Id {
			continue
		}
		l, err := d.remoteRunLinkFile(h.HostId, rr.RunId)
		if err != nil {
			last = err
			continue
		}
		c, err := d.dialHost(ctx, h, l.Token)
		if err != nil {
			last = err
			continue
		}
		if _, err := c.Mesh.GetAgent(ctx, connect.NewRequest(&v1.GetAgentRequest{Agent: a.RemoteId})); err != nil {
			c.HTTP.CloseIdleConnections()
			last = err
			continue
		}
		return l, c, nil
	}
	if last == nil {
		last = store.ErrNotFound
	}
	return remoteRunLink{}, nil, failedPrecondition("no guest run on %s answers for %s: stop the run and spawn "+
		"it again (%v)", h.Name, a.Name, last)
}

// remoteStopRun closes the guest run this daemon leads on every paired host for a local run. Best effort: a host
// that is down must not keep a local stop-run from retiring its own agents.
func (d *Daemon) remoteStopRun(ctx context.Context, localRunID string) {
	r := d.store.Read(ctx)
	rrs, err := r.ListRemoteRunsByLocalRun(localRunID)
	if err != nil {
		return
	}
	for _, rr := range rrs {
		d.endLeasesOfRun(ctx, rr.RunId) // its workers' knowledge leases end with it, the host up or not (leases.go)
		h, err := r.GetHost(rr.HostId)
		if err != nil {
			continue
		}
		// The stored HOST token, not the bridge root's (a ROOT token may not stop a run on B).
		route, token, err := d.hostRoute(h)
		if err != nil {
			d.log.Warn("stopping a guest run", "host", h.Name, "run", rr.RunId, "err", err)
			continue
		}
		c, err := remote.Dial(ctx, route, token)
		if err != nil {
			d.log.Warn("stopping a guest run", "host", h.Name, "run", rr.RunId, "err", err)
			continue
		}
		_, err = c.Mesh.CloseGuestRun(ctx, connect.NewRequest(&v1.CloseGuestRunRequest{RunId: rr.RunId}))
		c.HTTP.CloseIdleConnections()
		if err != nil {
			d.log.Warn("stopping a guest run", "host", h.Name, "run", rr.RunId, "err", err)
			continue
		}
		// The guest run is closed and its token revoked: drop the secret beside the host link with it.
		_ = os.Remove(d.paths.RemoteRunLink(h.HostId, rr.RunId))
	}
}

func (d *Daemon) hostActor(h *v1.Host) *v1.Actor {
	return &v1.Actor{Class: v1.ActorClass_ACTOR_CLASS_HOST, Id: h.HostId, Name: "host " + h.Name}
}

// spawnRemote starts a worker on a paired host and keeps a mirror agent for it in this run. The worker launches
// there with that host's own CLI, model and tiers; only the trace of it is kept here.
func (d *Daemon) spawnRemote(ctx context.Context, req *connect.Request[v1.SpawnAgentRequest], actor *v1.Actor,
	runID string) (*connect.Response[v1.SpawnAgentResponse], error) {
	m := req.Msg
	role := m.Role
	if role == v1.AgentRole_AGENT_ROLE_UNSPECIFIED {
		role = v1.AgentRole_AGENT_ROLE_WORKER
	}
	if role == v1.AgentRole_AGENT_ROLE_ROOT {
		return nil, invalid("a root runs on this host: spawn a worker on the paired host instead")
	}
	if !slugRE.MatchString(m.Slug) {
		return nil, slugInvalid(m.Slug)
	}
	r := d.store.Read(ctx)
	run, err := r.GetRun(runID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, notFound("no run %q", runID)
	} else if err != nil {
		return nil, err
	}
	if run.Status != v1.RunStatus_RUN_STATUS_OPEN {
		return nil, failedPrecondition("run %s is closed", runID)
	}
	// A guest run is led by another host; letting its bridge root spawn here on a third host would chain pivots
	// and let a remote worker place processes the user never paired from this machine.
	if run.CreatedBy.GetClass() == v1.ActorClass_ACTOR_CLASS_HOST {
		return nil, denied("a guest run cannot spawn agents on another paired host")
	}
	if mid := m.Meta.GetMutationId(); mid != "" {
		if _, resp, err := r.Mutation(actor.Id, mid); err == nil {
			out := &v1.SpawnAgentResponse{}
			if err := proto.Unmarshal(resp, out); err != nil {
				return nil, err
			}
			return connect.NewResponse(out), nil
		}
	}
	h, err := hostByRef(r, m.Host)
	if err != nil {
		return nil, err
	}
	// From here until the mirror row is stored, the host may hold a worker this run has no mirror of: the mirror
	// loop must hold its cursor on a message from an unknown agent instead of skipping it.
	d.spawnStarted(run.Id)
	defer d.spawnDone(run.Id)
	link, c, err := d.remoteRun(ctx, h, run)
	if err != nil {
		return nil, err
	}
	defer c.HTTP.CloseIdleConnections()
	// B runs this as the guest run's ROOT, which must say what a worker is for; a caller that may leave it out
	// (a device or a worker, not a root) gets it derived here the way a local spawn does.
	about, _ := spawnAbout(m, role, run)
	// A worker on a host the user does not own uses the knowledge store through a lease (leases.go), held there for
	// its slug before it starts so its first prompt already has it.
	var lease *v1.MintLeaseResponse
	var leaseHomeID, leaseNote string
	kind := m.Kind
	if role == v1.AgentRole_AGENT_ROLE_WORKER && d.hasKnowledgeStore(r) {
		// The lease's CLI is resolved here, never taken from what the worker's host reports, and that host is told
		// to run it: a lease is bound to the CLI and model this host vouched for.
		leaseKind, why := d.leaseSpawnKind(r, run.Id, m)
		if why == "" {
			why = d.leaseBarred(r, actor)
		}
		if why != "" {
			leaseNote = "no knowledge lease: " + why
		} else {
			kind = leaseKind
			lease, leaseHomeID, leaseNote = d.leaseForSpawn(ctx, h, c, link, run, m.Slug, leaseKind)
			if lease == nil {
				kind = m.Kind
			}
		}
	}
	forwardWhy := m.Why
	if kind != "" || m.Model != "" {
		forwardWhy = forwardWhyText(ctx, forwardWhy, "named on its lead host (forwarded by its lead host)")
	}
	res, err := c.Mesh.SpawnAgent(ctx, connect.NewRequest(&v1.SpawnAgentRequest{
		RunId: link.RunID, Repo: m.Repo, Slug: m.Slug, Role: role, Kind: kind, Model: m.Model, Effort: m.Effort,
		Base: m.Base, Tier: m.Tier, ExecTier: m.ExecTier, Plan: m.Plan, Direct: (m.Direct || !IsAgent(actor.Class)) && !m.Plan, About: about, Mcp: m.Mcp, Reviews: m.Reviews, Risk: m.Risk, Security: m.Security, Title: capTitle(m.Title),
		Profile: m.Profile, ExecProfile: m.ExecProfile, Why: forwardWhy, Items: m.Items, Task: m.Task, Meta: m.Meta, Ui: m.Ui,
	}))
	if err != nil {
		d.dropLeaseFor(ctx, c, link.RunID, m.Slug, leaseHomeID, lease)
		return nil, err
	}
	if res.Msg.Agent == nil {
		// No agent came back (a held spawn on the far host, which this host cannot mirror): refuse here,
		// where the caller can spawn it on this host or name a model, instead of mirroring nothing.
		d.dropLeaseFor(ctx, c, link.RunID, m.Slug, leaseHomeID, lease)
		return nil, failedPrecondition("the spawn on %s did not start an agent (it is held there for a patient wait, which a paired host cannot mirror): spawn it here, or name a model", h.Name)
	}
	out := &v1.SpawnAgentResponse{}
	_, err = d.write(ctx, m.Meta, agentmeshv1connect.MeshServiceSpawnAgentProcedure, out, func(tx *store.Tx) error {
		mirror := mirrorOf(run.Id, h, actor, res.Msg.Agent, tx.Now())
		if err := tx.PutAgent(mirror); err != nil {
			return err
		}
		if _, err := tx.AppendEvent(&v1.Event{RunId: run.Id, AgentId: mirror.Id,
			Payload: &v1.Event_AgentSpawned{AgentSpawned: &v1.AgentSpawned{Agent: mirror}}}); err != nil {
			return err
		}
		out.Agent = mirror
		return nil
	})
	if err != nil {
		d.dropLeaseFor(ctx, c, link.RunID, m.Slug, leaseHomeID, lease)
		return nil, err
	}
	if lease != nil {
		leaseNote = d.leaseSpawned(ctx, h, c, link, out.Agent, res.Msg.Agent, lease, leaseHomeID, kind)
	}
	out.Lease = leaseNote
	out.Note = res.Msg.Note // what the far host said of the pick (fitted effort, a plan phase): the caller reads it here too
	// The task went in B's SpawnAgentRequest, in the same transaction as the worker there: a failed send can no
	// longer leave a worker that got no task, and a replay with the same mutation id returns that worker with it.
	return connect.NewResponse(out), nil
}

// spawnStarted and spawnDone count the remote spawns in flight in a local run.
func (d *Daemon) spawnStarted(runID string) {
	d.remoteSpawnsMu.Lock()
	defer d.remoteSpawnsMu.Unlock()
	if d.remoteSpawns == nil {
		d.remoteSpawns = map[string]int{}
	}
	d.remoteSpawns[runID]++
}

func (d *Daemon) spawnDone(runID string) {
	d.remoteSpawnsMu.Lock()
	defer d.remoteSpawnsMu.Unlock()
	if d.remoteSpawns[runID]--; d.remoteSpawns[runID] <= 0 {
		delete(d.remoteSpawns, runID)
	}
}

func (d *Daemon) spawning(runID string) bool {
	d.remoteSpawnsMu.Lock()
	defer d.remoteSpawnsMu.Unlock()
	return d.remoteSpawns[runID] > 0
}

// forwardWhyText keeps a forwarded hand pick's reason legible on the far host, where the pin is recorded
// against the guest run's root rather than whoever named it here: the reason itself names its author.
func forwardWhyText(ctx context.Context, why, fallback string) string {
	by := actorName(auth.ActorFrom(ctx))
	if strings.TrimSpace(why) != "" {
		return fmt.Sprintf("%s (named by %s on its lead host)", why, by)
	}
	return fallback + " (named by " + by + " on its lead host)"
}

// mirrorOf is the local trace of a remote agent: its ids are remote, its worktree is there, and it never runs here.
func mirrorOf(runID string, h *v1.Host, actor *v1.Actor, a *v1.Agent, now time.Time) *v1.Agent {
	m := &v1.Agent{Id: ids.New("a", 10), RunId: runID, Name: a.Name, Role: a.Role, Kind: a.Kind,
		Repo: a.Repo, Branch: a.Branch, Model: a.Model, Effort: a.Effort, Tier: a.Tier, ExecTier: a.ExecTier,
		Phase: a.Phase, State: a.State, DenyEdits: a.DenyEdits, Pinned: a.Pinned, PinWhy: a.PinWhy, PinBy: a.PinBy, Plain: a.Plain, Job: a.Job, Ui: a.Ui, UiBy: a.UiBy,
		Mcp: a.Mcp, McpAll: a.McpAll, McpConnectors: slices.Clone(a.McpConnectors), Connectors: slices.Clone(a.Connectors),
		About: a.About, AboutSource: a.AboutSource, Title: a.Title, HostId: h.Id, HostName: h.Name,
		RemoteId: a.Id, Security: a.Security, Items: a.Items, ReviewBy: a.ReviewBy, ReviewRisk: a.ReviewRisk,
		CreatedAt: a.CreatedAt, LastActivity: a.LastActivity}
	if m.CreatedAt == nil {
		m.CreatedAt = tsOf(now)
	}
	if m.LastActivity == nil {
		m.LastActivity = tsOf(now)
	}
	if IsAgent(actor.Class) {
		m.ParentId = actor.Id
	}
	return m
}

// remoteSend forwards one message to a mirror agent's host and stores the local mirror of it.
func (d *Daemon) remoteSend(ctx context.Context, c *remote.Client, link remoteRunLink, actor *v1.Actor, localRunID string,
	to *v1.Agent, m *v1.SendMessageRequest, mid string, r store.Reader) (*v1.SendMessageResponse, error) {
	re := ""
	if m.Re != "" {
		// The report answers a task that went over earlier: name it there by the remote id kept on its mirror.
		if local, err := r.MessageByID(m.Re); err == nil && local.RunId == localRunID && local.RemoteId != "" {
			re = local.RemoteId
		}
	}
	res, err := c.Mesh.SendMessage(ctx, connect.NewRequest(&v1.SendMessageRequest{
		To: to.RemoteId, Type: m.Type, Body: m.Body, Until: m.Until, Re: re, About: m.About, Plan: m.Plan,
		Direct: (m.Direct || m.Type == v1.MessageType_MESSAGE_TYPE_TASK && !IsAgent(actor.Class)) && !m.Plan,
		Tier:   m.Tier, Effort: m.Effort, Meta: &v1.RequestMeta{MutationId: mid},
	}))
	if err != nil {
		return nil, hostSendError{err} // the host failed it, not the local write: the caller may keep and replay it
	}
	out := &v1.SendMessageResponse{}
	_, err = d.write(ctx, &v1.RequestMeta{MutationId: mid}, agentmeshv1connect.MeshServiceSendMessageProcedure, out,
		func(tx *store.Tx) error {
			// The mirror may have imported this message already: it polls the same guest run, and the send's
			// remote id is what both sides dedupe on. Reuse that row instead of storing the message twice. An
			// empty id (an older host) must not match the local messages that carry none.
			if remoteID := res.Msg.Message.GetId(); remoteID != "" {
				if id, err := localMessageByRemote(tx.Reader, localRunID, remoteID); err != nil {
					return err
				} else if id != "" {
					seen, err := tx.MessageByID(id)
					if err != nil {
						return err
					}
					out.Message = seen
					out.Resumed = res.Msg.Resumed
					out.ResumeError = res.Msg.ResumeError
					out.Note = res.Msg.Note
					return nil
				}
			}
			local := &v1.Message{Id: ids.New("m", 10), RunId: localRunID, From: actor, ToId: to.Id, ToName: to.Name,
				Type: m.Type, Body: m.Body, CreatedAt: res.Msg.Message.CreatedAt,
				WaitUntil: res.Msg.Message.WaitUntil, WaitOn: res.Msg.Message.WaitOn, RemoteId: res.Msg.Message.Id}
			if local.CreatedAt == nil {
				local.CreatedAt = tsOf(tx.Now())
			}
			local.Re = m.Re
			if err := tx.PutMessage(local); err != nil {
				return err
			}
			if _, err := tx.AppendEvent(&v1.Event{RunId: localRunID, AgentId: to.Id,
				Payload: &v1.Event_MessageSent{MessageSent: &v1.MessageSent{Message: local}}}); err != nil {
				return err
			}
			out.Message = local
			out.Resumed = res.Msg.Resumed
			out.ResumeError = res.Msg.ResumeError
			out.Note = res.Msg.Note
			return nil
		})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// localMessageByRemote returns the id here of the message kept with remoteID, if one is.
func localMessageByRemote(r store.Reader, runID, remoteID string) (string, error) {
	msgs, err := r.RunMessages(runID, "", -1)
	if err != nil {
		return "", err
	}
	for _, m := range msgs {
		if m.RemoteId == remoteID {
			return m.Id, nil
		}
	}
	return "", nil
}

// mirrorRemote follows a guest run on its host: it copies what the remote workers report to the bridge root into
// their mirrors' parents' inboxes here, and keeps the mirrors' state current. It polls (a few seconds, one run per
// guest run) so it needs no stream state of its own. A host that stays unreachable for `hosts.unreachable_after` makes
// its mirrors read as unknown and tells the run's root once; the first tick that reaches it again says so.
func (d *Daemon) mirrorRemote(l remoteRunLink) {
	ctx, cancel := d.stopCtx()
	defer cancel()
	after := ""
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	var downSince time.Time // when the host first failed, in the run of failures that is going on
	told := false           // the root was told of this outage
	for {
		err := d.mirrorOnce(ctx, l, &after)
		var down hostDownError
		switch {
		case errors.Is(err, store.ErrNotFound) || errors.Is(err, errRemoteRunClosed):
			return // the local run closed, or the guest run or its host row is gone
		case errors.As(err, &down):
			d.log.Debug("mirror remote run", "host", l.HostID, "run", l.RunID, "err", err)
			if downSince.IsZero() {
				downSince = d.now()
			}
			if !told && d.hostDownLongEnough(ctx, downSince) {
				told = d.markMirrorHostDown(ctx, l, downSince)
			}
		default:
			if err != nil {
				d.log.Debug("mirror remote run", "host", l.HostID, "run", l.RunID, "err", err)
			}
			if !downSince.IsZero() { // B answered: the outage, if it was noticed, is over
				d.markMirrorHostUp(l, told)
				downSince, told = time.Time{}, false
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// hostDownError is a mirror tick that could not reach the host: the host link is down, refused or not dialable.
type hostDownError struct{ err error }

func (e hostDownError) Error() string { return e.err.Error() }
func (e hostDownError) Unwrap() error { return e.err }

// hostDownLongEnough is whether a host unreachable since `since` is past `hosts.unreachable_after` (0 turns it off).
func (d *Daemon) hostDownLongEnough(ctx context.Context, since time.Time) bool {
	v, err := d.Setting(d.store.Read(ctx), "hosts.unreachable_after")
	if err != nil {
		return false
	}
	secs, _ := v.(float64)
	return secs > 0 && d.now().Sub(since) >= time.Duration(secs*float64(time.Second))
}

// mirrorHostDown reports whether a mirror agent's host was marked unreachable, and since when.
func (d *Daemon) mirrorHostDown(a *v1.Agent) (time.Time, bool) {
	if a.HostId == "" || a.RemoteId == "" || a.State == v1.AgentState_AGENT_STATE_RETIRED || a.State == v1.AgentState_AGENT_STATE_EXITED ||
		a.State == v1.AgentState_AGENT_STATE_ERROR {
		return time.Time{}, false
	}
	v, ok := d.remoteDown.Load(a.HostId)
	if !ok {
		return time.Time{}, false
	}
	return v.(time.Time), true
}

// markMirrorHostDown makes the mirrors of a guest run's host read as unknown (`view`), puts that in the event log so the
// apps refresh, and tells the run's root once. It reports whether it did (false: try again next tick).
func (d *Daemon) markMirrorHostDown(ctx context.Context, l remoteRunLink, since time.Time) bool {
	r := d.store.Read(ctx)
	h, err := r.GetHostByHostID(l.HostID)
	if err != nil {
		return false
	}
	local, err := r.GetRemoteRunByRunID(h.Id, l.RunID)
	if err != nil {
		return false
	}
	d.remoteDown.Store(h.Id, since)
	mirrors := d.liveMirrors(r, h, local.LocalRunId)
	d.mirrorStateEvents(ctx, h, mirrors)
	if root, err := d.runRoot(r, local.LocalRunId); err == nil {
		names := make([]string, 0, len(mirrors))
		for _, m := range mirrors {
			names = append(names, m.Name)
		}
		text := fmt.Sprintf("[mesh alert host] %s has been unreachable since %s: its workers' states below may be stale (they read as unknown) until it answers again. A message to one is kept here and forwarded when it does.",
			h.Name, since.Local().Format("15:04"))
		if len(names) > 0 {
			text += " Workers there: " + strings.Join(names, ", ") + "."
		}
		d.tellRootQuiet(inRun(root, local.LocalRunId), text)
	}
	return true
}

// markMirrorHostUp ends the outage markMirrorHostDown noted: the mirrors read as they are stored again (the next sync
// brings them to B's states), the apps are told, and the run's root once if it was told of the outage (told).
func (d *Daemon) markMirrorHostUp(l remoteRunLink, told bool) {
	ctx := context.Background()
	r := d.store.Read(ctx)
	h, err := r.GetHostByHostID(l.HostID)
	if err != nil {
		return
	}
	_, was := d.remoteDown.LoadAndDelete(h.Id) // another guest run's loop on the same host may have cleared it already
	local, err := r.GetRemoteRunByRunID(h.Id, l.RunID)
	if err != nil {
		return
	}
	if was {
		d.mirrorStateEvents(ctx, h, d.liveMirrors(r, h, local.LocalRunId))
	}
	if told {
		if root, err := d.runRoot(r, local.LocalRunId); err == nil {
			d.tellRootQuiet(inRun(root, local.LocalRunId), fmt.Sprintf("[mesh alert host] %s answers again: its workers' states are current.", h.Name))
		}
	}
}

// liveMirrors are the mirror agents of a host in a local run that are not stopped.
func (d *Daemon) liveMirrors(r store.Reader, h *v1.Host, runID string) []*v1.Agent {
	agents, err := r.ListAgents(runID)
	if err != nil {
		return nil
	}
	var out []*v1.Agent
	for _, a := range agents {
		if a.HostId == h.Id && a.RemoteId != "" && a.State != v1.AgentState_AGENT_STATE_RETIRED && a.State != v1.AgentState_AGENT_STATE_EXITED &&
			a.State != v1.AgentState_AGENT_STATE_ERROR {
			out = append(out, a)
		}
	}
	return out
}

// mirrorStateEvents appends a state-change event for each mirror, with the state `view` shows now, so the apps read the
// agents again (nothing is stored: the unknown state is derived when read).
func (d *Daemon) mirrorStateEvents(ctx context.Context, h *v1.Host, mirrors []*v1.Agent) {
	if len(mirrors) == 0 {
		return
	}
	if err := d.store.Write(ctx, d.hostActor(h), "", func(tx *store.Tx) error {
		for _, m := range mirrors {
			cur, err := tx.GetAgent(m.Id)
			if err != nil {
				continue
			}
			shown := d.view(cur)
			if _, err := tx.AppendEvent(&v1.Event{RunId: cur.RunId, AgentId: cur.Id,
				Payload: &v1.Event_AgentStateChanged{AgentStateChanged: &v1.AgentStateChanged{
					To: shown.State, Detail: shown.StateDetail, NeedsInput: cur.NeedsInput}}}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		d.log.Debug("mirror host state events", "host", h.Name, "err", err)
	}
}

// resumeRemoteMirrors restarts the mirror of every guest run this daemon leads, after a restart.
func (d *Daemon) resumeRemoteMirrors(ctx context.Context) {
	runs, err := d.store.Read(ctx).ListRemoteRuns()
	if err != nil {
		return
	}
	seen := map[string]bool{}
	for _, rr := range runs {
		if seen[rr.Id] {
			continue
		}
		seen[rr.Id] = true
		if run, err := d.store.Read(ctx).GetRun(rr.LocalRunId); err != nil ||
			run.Status != v1.RunStatus_RUN_STATUS_OPEN {
			continue // its local run is closed or gone: there is nothing left to follow
		}
		h, err := d.store.Read(ctx).GetHost(rr.HostId)
		if err != nil {
			continue
		}
		l, err := d.remoteRunLinkFile(h.HostId, rr.RunId)
		if err != nil {
			continue
		}
		link := l
		d.goBG(func() { d.mirrorRemote(link) })
	}
}

// errRemoteRunClosed ends a mirror loop when the run it followed is no longer open.
var errRemoteRunClosed = errors.New("the local run is closed")

func (d *Daemon) mirrorOnce(ctx context.Context, l remoteRunLink, after *string) error {
	r := d.store.Read(ctx)
	h, err := r.GetHostByHostID(l.HostID)
	if errors.Is(err, store.ErrNotFound) {
		return err
	} else if err != nil {
		return err
	}
	local, err := r.GetRemoteRunByRunID(h.Id, l.RunID)
	if err != nil {
		return err
	}
	localRun, err := r.GetRun(local.LocalRunId)
	if errors.Is(err, store.ErrNotFound) {
		return errRemoteRunClosed
	} else if err != nil {
		return err
	}
	if localRun.Status != v1.RunStatus_RUN_STATUS_OPEN {
		return errRemoteRunClosed
	}
	c, err := d.dialHost(ctx, h, l.Token)
	if err != nil {
		return hostDownError{err}
	}
	defer c.HTTP.CloseIdleConnections()
	agents, err := r.ListAgents(local.LocalRunId)
	if err != nil {
		return err
	}
	byRemote := map[string]*v1.Agent{}
	for _, a := range agents {
		if a.HostId == h.Id && a.RemoteId != "" {
			byRemote[a.RemoteId] = a
		}
	}
	idle := false // one of them is, on its own host
	for remoteID, mirror := range byRemote {
		if mirror.State == v1.AgentState_AGENT_STATE_RETIRED {
			continue // retired here: a late answer from B must not bring the mirror back
		}
		res, err := c.Mesh.GetAgent(ctx, connect.NewRequest(&v1.GetAgentRequest{Agent: remoteID}))
		if err != nil {
			continue
		}
		ra := res.Msg.Agent
		idle = idle || ra.State == v1.AgentState_AGENT_STATE_IDLE
		if ra.State == mirror.State && ra.StateDetail == mirror.StateDetail &&
			ra.NeedsInput == mirror.NeedsInput && ra.Phase == mirror.Phase && ra.ExitCode == mirror.ExitCode &&
			ra.Kind == mirror.Kind && ra.Model == mirror.Model && ra.Effort == mirror.Effort &&
			ra.Tier == mirror.Tier && ra.ExecTier == mirror.ExecTier &&
			proto.Equal(ra.LastActivity, mirror.LastActivity) {
			continue
		}
		if err := d.store.Write(ctx, d.hostActor(h), "", func(tx *store.Tx) error {
			// Re-read: the snapshot above may be stale, and writing it whole would clobber a local retire,
			// stop or reassignment made since. Apply the remote fields to the row as it is now.
			cur, err := tx.GetAgent(mirror.Id)
			if errors.Is(err, store.ErrNotFound) {
				return nil
			} else if err != nil {
				return err
			}
			if cur.State == v1.AgentState_AGENT_STATE_RETIRED {
				return nil
			}
			changed := cur.State != ra.State || cur.StateDetail != ra.StateDetail ||
				cur.NeedsInput != ra.NeedsInput || cur.Phase != ra.Phase || cur.ExitCode != ra.ExitCode ||
				cur.Kind != ra.Kind || cur.Model != ra.Model || cur.Effort != ra.Effort ||
				cur.Tier != ra.Tier || cur.ExecTier != ra.ExecTier
			active := !proto.Equal(ra.LastActivity, cur.LastActivity)
			if !changed && !active {
				return nil
			}
			cur.State, cur.StateDetail, cur.NeedsInput = ra.State, ra.StateDetail, ra.NeedsInput
			cur.Phase, cur.ExitCode, cur.LastActivity = ra.Phase, ra.ExitCode, ra.LastActivity
			cur.Kind, cur.Model, cur.Effort = ra.Kind, ra.Model, ra.Effort
			cur.Tier, cur.ExecTier = ra.Tier, ra.ExecTier
			if err := tx.PutAgent(cur); err != nil {
				return err
			}
			if !changed {
				return nil // an activity tick is not a state change: keep the event log quiet
			}
			_, err = tx.AppendEvent(&v1.Event{RunId: cur.RunId, AgentId: cur.Id,
				Payload: &v1.Event_AgentStateChanged{AgentStateChanged: &v1.AgentStateChanged{
					To: cur.State, Detail: cur.StateDetail, NeedsInput: cur.NeedsInput}}})
			return err
		}); err != nil {
			d.log.Debug("mirror agent state", "agent", mirror.Id, "err", err)
		} else if ra.State != mirror.State {
			d.mirrored.change(l.RunID, mirror.Id, d.now())
		}
	}
	// What they wait on is read off this 2 s loop, as their pull requests are below.
	if idle && d.mirrored.due(l.RunID, d.now()) {
		mirrors, host, asked := maps.Clone(byRemote), proto.Clone(h).(*v1.Host), d.now()
		if !d.goBG(func() {
			defer d.mirrored.end(l.RunID)
			bg, stop := d.stopCtx()
			defer stop()
			wctx, cancel := context.WithTimeout(bg, mirrorWaitsEvery)
			defer cancel()
			wc, err := d.dialHost(wctx, host, l.Token)
			if err != nil {
				d.log.Debug("mirror agent waits", "host", host.Name, "err", err)
				return
			}
			defer wc.HTTP.CloseIdleConnections()
			res, err := wc.Mesh.ListAgentWaits(wctx, connect.NewRequest(&v1.ListAgentWaitsRequest{RunId: l.RunID}))
			if err != nil {
				d.log.Debug("mirror agent waits", "host", host.Name, "err", err)
				return
			}
			d.mirrored.take(res.Msg.Waits, mirrors, asked, d.now())
		}) {
			d.mirrored.end(l.RunID)
		}
	}
	// B's own PR read can be slow (its `gh` calls): it runs off this 2 s loop, on a client of its own, once every
	// prs.mirror_refresh per link, and never while an earlier pass still runs.
	if key := h.Id + "/" + local.LocalRunId; d.prs.mirrorStart(key, d.now(), d.mirrorRefreshEvery(ctx)) {
		mirrors := make(map[string]*v1.Agent, len(byRemote))
		for remoteID, mirror := range byRemote {
			mirrors[remoteID] = mirror
		}
		host := proto.Clone(h).(*v1.Host)
		d.goBG(func() {
			defer d.prs.mirrorEnd(key)
			bg, cancel := d.stopCtx()
			defer cancel()
			pc, err := d.dialHost(bg, host, l.Token)
			if err != nil {
				d.log.Debug("mirror pull requests", "host", host.Name, "err", err)
				now := d.now()
				for _, m := range mirrors {
					d.prs.finish(m.Id, now, false) // not read: its rows read as stale, never as the last state
				}
				return
			}
			defer pc.HTTP.CloseIdleConnections()
			d.mirrorPRs(bg, pc, host, l.RunID, local.LocalRunId, mirrors)
		})
	}
	for {
		res, err := c.Mesh.ListMessages(ctx, connect.NewRequest(&v1.ListMessagesRequest{
			RunId: l.RunID, AfterId: *after, Limit: 200}))
		if err != nil {
			return hostDownError{err} // the one call every tick makes: if it fails, B can't be reached
		}
		for _, msg := range res.Msg.Messages {
			if msg.RemoteId != "" {
				*after = msg.Id
				continue
			}
			if msg.ToId == l.BridgeAgentID {
				// Read before the lookup: a spawn that ends after the refresh below has stored its row by then, and
				// one still running when this is read began before B's worker existed.
				sp := d.spawning(local.LocalRunId)
				mirror, err := mirrorByRemote(r, h, local.LocalRunId, msg.From.GetId(), byRemote)
				if err != nil {
					return err
				}
				if mirror == nil {
					if sp {
						return nil // its spawn is still being stored here: retry this message next tick
					}
					*after = msg.Id
					continue
				}
				if err := d.importRemoteMessage(ctx, r, h, local.LocalRunId, mirror, msg); err != nil {
					// Leave the cursor on this message: the next tick retries it (dedupe makes that safe).
					return err
				}
				*after = msg.Id
				continue
			}
			// An answer or task the root on B sent to a mirrored worker: keep it in this host's trace too (an
			// approval written by B has no other way to show here). Dedupe skips the copies this host sent.
			sp := d.spawning(local.LocalRunId)
			mirror, err := mirrorByRemote(r, h, local.LocalRunId, msg.ToId, byRemote)
			if err != nil {
				return err
			}
			if mirror == nil && msg.From.GetId() == l.BridgeAgentID && sp {
				return nil
			}
			if mirror == nil || msg.From.GetId() != l.BridgeAgentID {
				*after = msg.Id
				continue
			}
			if err := d.importRemoteRootMessage(ctx, r, local.LocalRunId, mirror, msg); err != nil {
				return err
			}
			*after = msg.Id
		}
		if !res.Msg.More {
			return nil
		}
	}
}

// mirrorByRemote finds the local mirror of a remote agent, refreshing the map when a spawn landed after this
// tick read the run: advancing the cursor on that race would drop the message for good.
func mirrorByRemote(r store.Reader, h *v1.Host, runID, remoteID string,
	byRemote map[string]*v1.Agent) (*v1.Agent, error) {
	if a, ok := byRemote[remoteID]; ok {
		return a, nil
	}
	agents, err := r.ListAgents(runID)
	if err != nil {
		return nil, err
	}
	for _, a := range agents {
		if a.HostId == h.Id && a.RemoteId != "" {
			byRemote[a.RemoteId] = a
		}
	}
	return byRemote[remoteID], nil
}

// importRemoteMessage copies one report a remote worker sent to its bridge root into the mirror's parent's inbox
// here, keeping the remote id so the same message read on either host is one message.
func (d *Daemon) importRemoteMessage(ctx context.Context, r store.Reader, h *v1.Host, runID string,
	mirror *v1.Agent, msg *v1.Message) error {
	if seen, err := localMessageByRemote(r, runID, msg.Id); err != nil || seen != "" {
		return err
	}
	re := ""
	if msg.Re != "" {
		if local, err := localMessageByRemote(r, runID, msg.Re); err == nil {
			re = local
		}
	}
	toID, toName := mirror.ParentId, ""
	if toID == "" {
		toID, toName = mirror.Id, mirror.Name
	} else if p, err := r.GetAgent(toID); err == nil {
		toName = p.Name
	}
	from := &v1.Actor{Class: v1.ActorClass_ACTOR_CLASS_WORKER, Id: mirror.Id, RunId: runID, Name: mirror.Name}
	var stored *v1.Message
	err := d.store.Write(ctx, from, "", func(tx *store.Tx) error {
		// Authoritative check inside the write: a local send may have stored its copy since the read above.
		if seen, err := localMessageByRemote(tx.Reader, runID, msg.Id); err != nil {
			return err
		} else if seen != "" {
			return nil
		}
		local := &v1.Message{Id: ids.New("m", 10), RunId: runID, From: from, ToId: toID, ToName: toName,
			Type: msg.Type, Body: msg.Body, CreatedAt: msg.CreatedAt, Re: re, RemoteId: msg.Id,
			WaitOn: msg.WaitOn, WaitOnPr: msg.WaitOnPr, PersonRecord: msg.PersonRecord, PersonRefused: msg.PersonRefused}
		if local.CreatedAt == nil {
			local.CreatedAt = tsOf(tx.Now())
		}
		if err := tx.PutMessage(local); err != nil {
			return err
		}
		if _, err := tx.AppendEvent(&v1.Event{RunId: runID, AgentId: mirror.Id,
			Payload: &v1.Event_MessageSent{MessageSent: &v1.MessageSent{Message: local}}}); err != nil {
			return err
		}
		stored = local
		return nil
	})
	// A local send rings its recipient at once; a report from B must too, or the root waits for the next tick.
	if err == nil && stored != nil {
		d.ringMsg(stored)
	}
	return err
}

// importRemoteRootMessage keeps the host's trace of an answer or task the bridge root on B sent to a mirror.
func (d *Daemon) importRemoteRootMessage(ctx context.Context, r store.Reader, runID string,
	mirror *v1.Agent, msg *v1.Message) error {
	if seen, err := localMessageByRemote(r, runID, msg.Id); err != nil || seen != "" {
		return err
	}
	re := ""
	if msg.Re != "" {
		if local, err := localMessageByRemote(r, runID, msg.Re); err == nil {
			re = local
		}
	}
	from := &v1.Actor{Class: v1.ActorClass_ACTOR_CLASS_ROOT, Id: "root", RunId: runID, Name: "root"}
	if mirror.ParentId != "" {
		if p, err := r.GetAgent(mirror.ParentId); err == nil {
			from.Id, from.Name = p.Id, p.Name
			if p.Role == v1.AgentRole_AGENT_ROLE_WORKER {
				from.Class = v1.ActorClass_ACTOR_CLASS_WORKER
			}
		}
	}
	return d.store.Write(ctx, from, "", func(tx *store.Tx) error {
		// Authoritative check inside the write, as importRemoteMessage: a concurrent local write may win.
		if seen, err := localMessageByRemote(tx.Reader, runID, msg.Id); err != nil {
			return err
		} else if seen != "" {
			return nil
		}
		local := &v1.Message{Id: ids.New("m", 10), RunId: runID, From: from, ToId: mirror.Id, ToName: mirror.Name,
			Type: msg.Type, Body: msg.Body, CreatedAt: msg.CreatedAt, Re: re, RemoteId: msg.Id}
		if local.CreatedAt == nil {
			local.CreatedAt = tsOf(tx.Now())
		}
		if err := tx.PutMessage(local); err != nil {
			return err
		}
		_, err := tx.AppendEvent(&v1.Event{RunId: runID, AgentId: mirror.Id,
			Payload: &v1.Event_MessageSent{MessageSent: &v1.MessageSent{Message: local}}})
		return err
	})
}

// forwardRemote sends a message for a mirror agent to the host running it, and keeps the local mirror of it.
func (d *Daemon) forwardRemote(ctx context.Context, m *v1.SendMessageRequest) (*v1.SendMessageResponse, bool, error) {
	if m.To == "" || m.To == userRecipient || m.To == "parent" {
		return nil, false, nil
	}
	actor := auth.ActorFrom(ctx)
	r := d.store.Read(ctx)
	to, err := d.resolveSendTarget(r, actor, m.To)
	if err != nil || to.RemoteId == "" {
		return nil, false, nil
	}
	if m.After != "" {
		return nil, true, invalid("a task held with --after is sent on this host only")
	}
	// The checks the local write makes before it stores a message; forwarding used to skip them and let a worker
	// reach a sibling on B as the guest run's root, or send a sibling back to planning.
	if IsAgent(actor.Class) {
		self, err := d.getAgent(r, actor.Id)
		if err != nil {
			return nil, true, err
		}
		if _, _, err := d.checkSendScope(r, self, to, m); err != nil {
			return nil, true, err
		}
		if m.Plan || m.Tier != "" || m.Effort != "" {
			if to.ParentId != self.Id {
				return nil, true, denied("only a worker's parent, or a device, sends it back to planning")
			}
		}
	}
	if mid := m.Meta.GetMutationId(); mid != "" {
		// A retry of a send that went through returns its stored answer, even when the host is unreachable now.
		if _, resp, err := r.Mutation(actor.Id, mid); err == nil {
			out := &v1.SendMessageResponse{}
			if err := proto.Unmarshal(resp, out); err != nil {
				return nil, true, err
			}
			return out, true, nil
		}
	}
	h, err := r.GetHost(to.HostId)
	if err != nil {
		return nil, true, err
	}
	if n, err := r.OutboxCount(h.Id); err == nil && n > 0 {
		// Earlier messages for this host wait: this one goes behind them, in the outbox, so a task never
		// overtakes the message it answers even when the host answers between two ticks.
		out, qerr := d.queueRemote(ctx, actor, h, to, m, nil)
		return out, true, qerr
	}
	l, c, err := d.remoteLink(ctx, h, to)
	if err != nil {
		var down hostDownError
		if errors.As(err, &down) {
			// The host did not answer: the message is kept and replayed when it does, never lost as it was.
			out, qerr := d.queueRemote(ctx, actor, h, to, m, down.err)
			return out, true, qerr
		}
		return nil, true, err
	}
	defer c.HTTP.CloseIdleConnections()
	out, err := d.remoteSend(ctx, c, l, actor, to.RunId, to, m, m.Meta.GetMutationId(), r)
	var hs hostSendError
	if errors.As(err, &hs) && !undeliverable(hs.err) {
		qout, qerr := d.queueRemote(ctx, actor, h, to, m, hs.err)
		return qout, true, qerr
	}
	return out, true, err
}

// approveRemote sends a plan approval to the host that runs the mirror's worker, as the guest run's root: the
// mirror here has no conversation to reopen, so approving it locally could only fail.
func (d *Daemon) approveRemote(ctx context.Context, a *v1.Agent, m *v1.ApproveAgentRequest) (*connect.Response[v1.ApproveAgentResponse], error) {
	_, c, err := d.clientForMirror(ctx, a)
	if err != nil {
		return nil, err
	}
	defer c.HTTP.CloseIdleConnections()
	res, err := c.Mesh.ApproveAgent(ctx, connect.NewRequest(&v1.ApproveAgentRequest{
		Agent: a.RemoteId, Tier: m.Tier, Model: m.Model, Effort: m.Effort, Profile: m.Profile, KeepModel: m.KeepModel,
		// The agent's own kind when none is named: the host must not hand the plan to an executor this run has no
		// mirror of.
		Kind: orDefault(m.Kind, a.Kind), Reviews: m.Reviews, Risk: m.Risk, Security: m.Security, Body: m.Body,
		Why: forwardWhyText(ctx, m.Why, "forwarded approval from its lead host"), Ui: m.Ui, Meta: m.Meta,
	}))
	if err != nil {
		return nil, err
	}
	out := &v1.ApproveAgentResponse{Agent: a, Reopen: res.Msg.Reopen, Note: res.Msg.Note}
	if res.Msg.Agent != nil {
		out.Agent = mirrorView(a, res.Msg.Agent)
	}
	return connect.NewResponse(out), nil
}

// switchRemote sends a tier, model or effort change to the host that runs the mirror's worker. A cross-CLI move
// is refused before this is called (SwitchAgent); the kind, launch arguments and why still go with a same-CLI
// switch, and the host's cache verdict comes back.
func (d *Daemon) switchRemote(ctx context.Context, a *v1.Agent, m *v1.SwitchAgentRequest) (*connect.Response[v1.SwitchAgentResponse], error) {
	_, c, err := d.clientForMirror(ctx, a)
	if err != nil {
		return nil, err
	}
	defer c.HTTP.CloseIdleConnections()
	res, err := c.Mesh.SwitchAgent(ctx, connect.NewRequest(&v1.SwitchAgentRequest{
		Agent: a.RemoteId, Tier: m.Tier, Model: m.Model, Effort: m.Effort, Profile: m.Profile, Next: m.Next,
		Kind: m.Kind, Launch: m.Launch, Why: forwardWhyText(ctx, m.Why, "forwarded switch from its lead host"), Now: m.Now, Ui: m.Ui, Meta: m.Meta,
	}))
	if err != nil {
		return nil, err
	}
	out := &v1.SwitchAgentResponse{Agent: a, CacheLost: res.Msg.CacheLost, Reopen: res.Msg.Reopen, Note: res.Msg.Note}
	if res.Msg.Agent != nil {
		out.Agent = mirrorView(a, res.Msg.Agent)
	}
	if res.Msg.Executor != nil {
		out.Executor = res.Msg.Executor
	}
	return connect.NewResponse(out), nil
}

// mirrorView shows the host's fresh remote agent as this run's mirror keeps it: local ids and worktree, the
// remote model and phase.
func mirrorView(mirror, ra *v1.Agent) *v1.Agent {
	m := proto.Clone(mirror).(*v1.Agent)
	m.Model, m.Effort, m.Tier, m.ExecTier = ra.Model, ra.Effort, ra.Tier, ra.ExecTier
	m.PinWhy, m.PinBy = ra.PinWhy, ra.PinBy
	m.Job, m.Ui, m.UiBy = ra.Job, ra.Ui, ra.UiBy
	m.Phase, m.State, m.StateDetail, m.NeedsInput = ra.Phase, ra.State, ra.StateDetail, ra.NeedsInput
	m.ReviewBy, m.ReviewRisk = ra.ReviewBy, ra.ReviewRisk
	m.LastActivity = ra.LastActivity
	return m
}

// remoteStop forwards a stop or retire to the host that runs a mirror agent.
func (d *Daemon) remoteStop(ctx context.Context, a *v1.Agent, retire bool) error {
	if _, err := d.store.Read(ctx).GetHost(a.HostId); errors.Is(err, store.ErrNotFound) {
		return nil // the host is gone; the mirror can still be stopped here
	}
	_, c, err := d.clientForMirror(ctx, a)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	} else if err != nil {
		return err
	}
	defer c.HTTP.CloseIdleConnections()
	if retire {
		_, err = c.Mesh.RetireAgent(ctx, connect.NewRequest(&v1.RetireAgentRequest{Agent: a.RemoteId}))
		d.endLeaseOfMirror(ctx, a, c, "the worker was retired") // its knowledge lease ends with it (leases.go)
	} else {
		_, err = c.Mesh.StopAgent(ctx, connect.NewRequest(&v1.StopAgentRequest{Agent: a.RemoteId}))
	}
	if err != nil {
		return fmt.Errorf("stopping %s on its host: %w", a.Name, err)
	}
	return nil
}
