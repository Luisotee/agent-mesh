package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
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
func (d *Daemon) remoteRun(ctx context.Context, h *v1.Host, run *v1.Run) (remoteRunLink, *remote.Client, error) {
	r := d.store.Read(ctx)
	if rr, err := r.GetRemoteRunByLocalRun(h.Id, run.Id); err == nil {
		if l, err := d.remoteRunLinkFile(h.HostId, rr.RunId); err == nil {
			if c, err := d.dialHost(ctx, h, l.Token); err == nil {
				return l, c, nil
			}
		}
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
	if len(title) > maxRunTitle {
		title = title[:maxRunTitle]
	}
	res, err := c.Mesh.CreateGuestRun(ctx, connect.NewRequest(&v1.CreateGuestRunRequest{Title: title, Name: "bridge"}))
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
	rr := &v1.RemoteRun{Id: ids.New("rr", 10), HostId: h.Id, RunId: res.Msg.Run.Id, LocalRunId: run.Id,
		BridgeAgentId: res.Msg.Agent.Id, CreatedAt: tsOf(d.now())}
	if err := d.store.Write(ctx, d.hostActor(h), "", func(tx *store.Tx) error {
		return tx.PutRemoteRun(rr)
	}); err != nil {
		c.HTTP.CloseIdleConnections()
		return remoteRunLink{}, nil, err
	}
	l := remoteRunLink{HostID: h.HostId, RunID: res.Msg.Run.Id, BridgeAgentID: res.Msg.Agent.Id, Token: res.Msg.Token}
	if err := d.putRemoteRunLink(l); err != nil {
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
		return nil, invalid("slug %q: lowercase letters, digits and dashes", m.Slug)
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
	link, c, err := d.remoteRun(ctx, h, run)
	if err != nil {
		return nil, err
	}
	defer c.HTTP.CloseIdleConnections()
	// B runs this as the guest run's ROOT, which must say what a worker is for; a caller that may leave it out
	// (a device or a worker, not a root) gets it derived here the way a local spawn does.
	about, _ := spawnAbout(m, role, run)
	res, err := c.Mesh.SpawnAgent(ctx, connect.NewRequest(&v1.SpawnAgentRequest{
		RunId: link.RunID, Repo: m.Repo, Slug: m.Slug, Role: role, Kind: m.Kind, Model: m.Model, Effort: m.Effort,
		Base: m.Base, Tier: m.Tier, ExecTier: m.ExecTier, Plan: m.Plan, About: about, Mcp: m.Mcp, Reviews: m.Reviews,
		Profile: m.Profile, ExecProfile: m.ExecProfile, Meta: m.Meta,
	}))
	if err != nil {
		return nil, err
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
		return nil, err
	}
	if strings.TrimSpace(m.Task) != "" {
		// The task goes over as the bridge root: the worker sees the root's message, and this host keeps the
		// mirror of it under the mirror agent.
		body := m.Task
		if _, err := d.remoteSend(ctx, c, link, actor, run.Id, out.Agent,
			&v1.SendMessageRequest{Type: v1.MessageType_MESSAGE_TYPE_TASK, Body: body},
			taskMutation(m.Meta.GetMutationId()), r); err != nil {
			return nil, err
		}
	}
	return connect.NewResponse(out), nil
}

func taskMutation(mid string) string {
	if mid == "" {
		return ""
	}
	return mid + "-task"
}

// mirrorOf is the local trace of a remote agent: its ids are remote, its worktree is there, and it never runs here.
func mirrorOf(runID string, h *v1.Host, actor *v1.Actor, a *v1.Agent, now time.Time) *v1.Agent {
	m := &v1.Agent{Id: ids.New("a", 10), RunId: runID, Name: a.Name, Role: a.Role, Kind: a.Kind,
		Repo: a.Repo, Branch: a.Branch, Model: a.Model, Effort: a.Effort, Tier: a.Tier, ExecTier: a.ExecTier,
		Phase: a.Phase, State: a.State, DenyEdits: a.DenyEdits, Pinned: a.Pinned, Plain: a.Plain,
		Mcp: a.Mcp, About: a.About, AboutSource: a.AboutSource, HostId: h.Id, RemoteId: a.Id,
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
		Tier: m.Tier, Effort: m.Effort, Meta: &v1.RequestMeta{MutationId: mid},
	}))
	if err != nil {
		return nil, err
	}
	out := &v1.SendMessageResponse{}
	_, err = d.write(ctx, &v1.RequestMeta{MutationId: mid}, agentmeshv1connect.MeshServiceSendMessageProcedure, out,
		func(tx *store.Tx) error {
			local := &v1.Message{Id: ids.New("m", 10), RunId: localRunID, From: actor, ToId: to.Id, ToName: to.Name,
				Type: m.Type, Body: m.Body, CreatedAt: res.Msg.Message.CreatedAt,
				WaitUntil: res.Msg.Message.WaitUntil, RemoteId: res.Msg.Message.Id}
			if local.CreatedAt == nil {
				local.CreatedAt = tsOf(tx.Now())
			}
			if re != "" {
				local.Re = re
			}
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
// guest run) so it needs no stream state of its own.
func (d *Daemon) mirrorRemote(l remoteRunLink) {
	ctx, cancel := d.stopCtx()
	defer cancel()
	after := ""
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for {
		if err := d.mirrorOnce(ctx, l, &after); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return // the guest run or its host row is gone: nothing left to mirror
			}
			d.log.Debug("mirror remote run", "host", l.HostID, "run", l.RunID, "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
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
	c, err := d.dialHost(ctx, h, l.Token)
	if err != nil {
		return err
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
	for remoteID, mirror := range byRemote {
		res, err := c.Mesh.GetAgent(ctx, connect.NewRequest(&v1.GetAgentRequest{Agent: remoteID}))
		if err != nil {
			continue
		}
		ra := res.Msg.Agent
		if ra.State == mirror.State && ra.StateDetail == mirror.StateDetail &&
			ra.NeedsInput == mirror.NeedsInput && ra.Phase == mirror.Phase && ra.ExitCode == mirror.ExitCode &&
			proto.Equal(ra.LastActivity, mirror.LastActivity) {
			continue
		}
		mirror.State, mirror.StateDetail, mirror.NeedsInput = ra.State, ra.StateDetail, ra.NeedsInput
		mirror.Phase, mirror.ExitCode, mirror.LastActivity = ra.Phase, ra.ExitCode, ra.LastActivity
		if err := d.store.Write(ctx, d.hostActor(h), "", func(tx *store.Tx) error {
			if err := tx.PutAgent(mirror); err != nil {
				return err
			}
			_, err := tx.AppendEvent(&v1.Event{RunId: mirror.RunId, AgentId: mirror.Id,
				Payload: &v1.Event_AgentStateChanged{AgentStateChanged: &v1.AgentStateChanged{
					To: mirror.State, Detail: mirror.StateDetail, NeedsInput: mirror.NeedsInput}}})
			return err
		}); err != nil {
			d.log.Debug("mirror agent state", "agent", mirror.Id, "err", err)
		}
	}
	for {
		res, err := c.Mesh.ListMessages(ctx, connect.NewRequest(&v1.ListMessagesRequest{
			RunId: l.RunID, AfterId: *after, Limit: 200}))
		if err != nil {
			return err
		}
		for _, msg := range res.Msg.Messages {
			if msg.RemoteId != "" || msg.ToId != l.BridgeAgentID {
				*after = msg.Id
				continue
			}
			mirror, ok := byRemote[msg.From.GetId()]
			if !ok {
				*after = msg.Id
				continue
			}
			if err := d.importRemoteMessage(ctx, r, h, local.LocalRunId, mirror, msg); err != nil {
				// Leave the cursor on this message: the next tick retries it (dedupe makes that safe).
				return err
			}
			*after = msg.Id
		}
		if !res.Msg.More {
			return nil
		}
	}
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
	return d.store.Write(ctx, from, "", func(tx *store.Tx) error {
		local := &v1.Message{Id: ids.New("m", 10), RunId: runID, From: from, ToId: toID, ToName: toName,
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
	to, err := d.FindAgent(r, actor, m.To)
	if err != nil || to.RemoteId == "" {
		return nil, false, nil
	}
	if m.After != "" {
		return nil, true, invalid("a task held with --after is sent on this host only")
	}
	h, err := r.GetHost(to.HostId)
	if err != nil {
		return nil, true, notFound("no host for agent %s", to.Name)
	}
	rr, err := r.GetRemoteRunByLocalRun(h.Id, to.RunId)
	if err != nil {
		return nil, true, failedPrecondition("run %s leads no guest run on %s", to.RunId, h.Name)
	}
	l, err := d.remoteRunLinkFile(h.HostId, rr.RunId)
	if err != nil {
		return nil, true, err
	}
	c, err := d.dialHost(ctx, h, l.Token)
	if err != nil {
		return nil, true, err
	}
	defer c.HTTP.CloseIdleConnections()
	out, err := d.remoteSend(ctx, c, l, actor, to.RunId, to, m, m.Meta.GetMutationId(), r)
	return out, true, err
}

// remoteStop forwards a stop or retire to the host that runs a mirror agent.
func (d *Daemon) remoteStop(ctx context.Context, a *v1.Agent, retire bool) error {
	r := d.store.Read(ctx)
	h, err := r.GetHost(a.HostId)
	if err != nil {
		return nil // the host is gone; the mirror can still be stopped here
	}
	rr, err := r.GetRemoteRunByLocalRun(h.Id, a.RunId)
	if err != nil {
		return nil
	}
	l, err := d.remoteRunLinkFile(h.HostId, rr.RunId)
	if err != nil {
		return nil
	}
	c, err := d.dialHost(ctx, h, l.Token)
	if err != nil {
		return err
	}
	defer c.HTTP.CloseIdleConnections()
	if retire {
		_, err = c.Mesh.RetireAgent(ctx, connect.NewRequest(&v1.RetireAgentRequest{Agent: a.RemoteId}))
	} else {
		_, err = c.Mesh.StopAgent(ctx, connect.NewRequest(&v1.StopAgentRequest{Agent: a.RemoteId}))
	}
	return err
}
