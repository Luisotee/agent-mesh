package daemon

// Messages between runs on paired hosts (PROTOCOL.md, "Sending messages"). A run's lead names an agent of a run on a
// host the user paired (`mesh send <host>/<ref>`); a worker answers an agent of another host that wrote to it. The
// rules are the cross-run ones, one host further: a root may start, a worker only replies, an asker or reviewer never,
// a question, an answer or an info, and a message the sender's own vouch names. The sender keeps this run's trace of
// it; the receiver checks the vouch the host link carries, resolves the target the way a root here would, and stores
// a message whose From is the agent of the other host, marked with that host. A host that does not answer holds the
// message in the outbox (outbox.go) until it does.

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/ids"
	"github.com/Luisotee/agent-mesh/daemon/internal/remote"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

const (
	crossHostRefused = "a message to another host"
	crossIDMax       = 128 // bytes of an id one host hands another: a daemon, run or agent id
	crossNameMax     = 200 // bytes of an agent name a vouch carries
)

// crossHostSend is SendMessage's branch for a message that leaves for a paired host. done is false when the message
// stays on this host, and the plain path goes on: a ref that is not `<host>/...` for a host this daemon owns, or one
// that resolves here after all.
func (d *Daemon) crossHostSend(ctx context.Context, m *v1.SendMessageRequest) (*v1.SendMessageResponse, bool, error) {
	actor := auth.ActorFrom(ctx)
	if actor == nil || !IsAgent(actor.Class) || strings.TrimSpace(m.To) == "" {
		return nil, false, nil
	}
	r := d.store.Read(ctx)
	self, err := d.getAgent(r, actor.Id)
	if err != nil {
		return nil, false, nil // the plain write says why an agent with no row can't send
	}
	// An agent of a guest run, or its bridge root, is led from another host: it sends nothing to a third host, the
	// pivot remote.go bars for a spawn. Its message takes the plain path, where `<host>/<name>` names nothing, so the
	// refusal says no more than any unknown ref (and shows nothing of the hosts this one pairs with).
	if d.crossHostBarred(r, self) {
		return nil, false, nil
	}
	ref := strings.TrimSpace(m.To)
	if host, target, ok := strings.Cut(ref, "/"); ok && host != "" && target != "" {
		h, herr := hostByRef(r, host)
		if herr != nil {
			if connect.CodeOf(herr) != connect.CodeNotFound {
				return nil, true, herr
			}
		} else {
			// A worker of this run running on that host: the normal forward keeps one message on both hosts, where a
			// cross-host send would put a second trace beside it.
			if a, aerr := d.findAgentCrossRun(r, actor, target); aerr == nil && a.RemoteId != "" && a.HostId == h.Id {
				m.To = target
				return nil, false, nil
			}
			// A worker starts no conversation there: `<host>/<ref>` is the reply the protocol asks for when an agent
			// of that host wrote to it.
			if self.Role == v1.AgentRole_AGENT_ROLE_WORKER {
				reply, rerr := crossHostWriter(r, actor.Id, h.Id, target)
				if rerr != nil {
					return nil, true, rerr
				}
				if reply != nil {
					return d.crossToHost(ctx, self, h, ref, reply.From.Id, m, reply)
				}
			}
			return d.crossToHost(ctx, self, h, ref, target, m, nil)
		}
	}
	// A ref that names no agent here may be an agent of another host that wrote to this one (the reply). Only then
	// is it a send: every other unknown ref keeps the plain path's error.
	_, terr := d.resolveSendTarget(r, actor, ref)
	local := terr == nil
	if terr != nil && connect.CodeOf(terr) != connect.CodeNotFound {
		return nil, false, nil
	}
	from, ferr := crossHostWriter(r, actor.Id, "", ref)
	if ferr != nil {
		return nil, true, ferr
	}
	if from == nil || local && self.Role != v1.AgentRole_AGENT_ROLE_WORKER {
		return nil, false, nil
	}
	if local {
		// A worker's reply must not be guessed: the same name here and there is refused, never shadowed.
		return nil, true, denied("%q names an agent of this run and one of another host that wrote to you: give an id", ref)
	}
	h, herr := r.GetHostByHostID(from.FromHostId)
	if errors.Is(herr, store.ErrNotFound) {
		return nil, true, failedPrecondition("%s is on host %s, which this host no longer pairs with: pair it again to reply", from.From.Name, from.FromHostName)
	} else if herr != nil {
		return nil, true, herr
	}
	return d.crossToHost(ctx, self, h, h.Name+"/"+from.From.Name, from.From.Id, m, from)
}

// crossHostBarred says whether an agent may not send across hosts: a bridge root, an agent of a run a host created
// (owned or not: the bar of remote.go's spawn), or one whose run can't be read. guestBarred alone would let a guest
// run of an owned host through.
func (d *Daemon) crossHostBarred(r store.Reader, a *v1.Agent) bool {
	if a.Bridge || d.guestBarred(r, a) {
		return true
	}
	run, err := r.GetRun(a.RunId)
	return err != nil || run == nil || run.CreatedBy.GetClass() == v1.ActorClass_ACTOR_CLASS_HOST
}

// crossHostWriter finds the message from another host that a ref names: its id, its name, or `<run or host>/<name or
// id>`, counting the agents that wrote, not their messages, and giving the newest message of that agent. hostID, when
// set, narrows it to one host. It is nil when no such agent exists, and an error when the ref names several.
func crossHostWriter(r store.Reader, selfID, hostID, ref string) (*v1.Message, error) {
	msgs, err := r.Inbox(selfID, true)
	if err != nil {
		return nil, err
	}
	newest := make(map[string]*v1.Message)
	for _, m := range msgs {
		if m.FromHostId == "" || m.From == nil {
			continue
		}
		if hostID != "" && m.FromHostId != hostID {
			continue
		}
		if !crossNames(ref, m.From.Id, m.From.Name) {
			continue
		}
		if prev := newest[m.From.Id]; prev == nil || newerMsg(m, prev) {
			newest[m.From.Id] = m
		}
	}
	if len(newest) == 1 {
		for _, m := range newest {
			return m, nil
		}
	}
	if len(newest) > 1 {
		return nil, failedPrecondition("%q names several agents of other hosts that wrote to you: give an id", ref)
	}
	return nil, nil
}

// newerMsg reports whether a arrived after b.
func newerMsg(a, b *v1.Message) bool {
	at, bt := a.GetCreatedAt(), b.GetCreatedAt()
	if at == nil {
		return false
	}
	return bt == nil || at.AsTime().After(bt.AsTime())
}

// crossToHost sends one message to h and keeps this run's trace of it: delivered with the host's id of it, or queued
// with an outbox row for the replay. reply is the message of another host this one answers, nil for a fresh send.
func (d *Daemon) crossToHost(ctx context.Context, self *v1.Agent, h *v1.Host, shown, target string,
	m *v1.SendMessageRequest, reply *v1.Message) (*v1.SendMessageResponse, bool, error) {
	if err := checkCrossHost(self, m, reply); err != nil {
		return nil, true, err
	}
	// A retry of a send whose answer was lost must not deliver a second message: the delivery goes out before the
	// write, so the recorded reply is read here first (write.go stores it under the actor and the mutation id).
	if mid := m.Meta.GetMutationId(); mid != "" {
		proc, resp, err := d.store.Read(ctx).Mutation(self.Id, mid)
		switch {
		case err == nil && proc != agentmeshv1connect.MeshServiceSendMessageProcedure:
			return nil, true, reusedMutation(mid, proc)
		case err == nil:
			out := &v1.SendMessageResponse{}
			if err := proto.Unmarshal(resp, out); err != nil {
				return nil, true, err
			}
			return out, true, nil
		case !errors.Is(err, store.ErrNotFound):
			return nil, true, err
		}
	}
	if err := d.takeCrossRunSlot(self.Id, d.now()); err != nil {
		return nil, true, err
	}
	replyTo := reply.GetRemoteId()
	msgID := ids.New("m", 10)
	sent, sendErr := d.crossDeliver(ctx, h, msgID, self, target, m, replyTo)
	if sendErr != nil && undeliverable(sendErr) {
		return nil, true, sendErr // the host refused it for good: nothing to keep
	}
	out := &v1.SendMessageResponse{}
	if _, err := d.write(ctx, m.Meta, agentmeshv1connect.MeshServiceSendMessageProcedure, out, func(t *store.Tx) error {
		trace := &v1.Message{Id: msgID, RunId: self.RunId, From: agentActor(self), ToName: shown, Type: m.Type,
			Body: m.Body, CreatedAt: tsOf(t.Now())}
		if reply != nil {
			trace.ToId = target
		}
		if sendErr != nil {
			trace.Queued, trace.QueuedReason = true, "waiting for "+h.Name
			if err := t.PutOutbox(&store.OutboxRow{ID: msgID, RunID: self.RunId, HostID: h.Id, Kind: "host-send",
				TargetID: target, Type: int32(m.Type), Body: m.Body, Re: reply.GetId(), Mid: m.Meta.GetMutationId(),
				CreatedAt: t.Now()}); err != nil {
				return err
			}
		} else {
			trace.RemoteId = sent.GetId()
			// The addressee as that host resolved it: the answer this one later gets must name that agent, whatever
			// ref was typed, so the trace keeps the id rather than compare names.
			if sent.GetToId() != "" {
				trace.ToId = sent.GetToId()
			}
			if sent.GetCreatedAt() != nil {
				trace.CreatedAt = sent.CreatedAt
			}
		}
		if err := t.PutMessage(trace); err != nil {
			return err
		}
		out.Message = trace
		_, err := t.AppendEvent(&v1.Event{RunId: self.RunId,
			Payload: &v1.Event_MessageSent{MessageSent: &v1.MessageSent{Message: trace}}})
		return err
	}); err != nil {
		return nil, true, err
	}
	if sendErr != nil {
		d.log.Info("message queued for a host that did not answer", "host", h.Name, "to", shown, "err", sendErr)
		d.pruneOutbox(ctx, h)
		d.outboxKick()
	}
	return out, true, nil
}

// crossDeliver hands one message to h. A host that cannot be reached is the caller's to queue; one that refuses it
// for good (a coded refusal) is an error the sender sees.
func (d *Daemon) crossDeliver(ctx context.Context, h *v1.Host, msgID string, self *v1.Agent,
	target string, m *v1.SendMessageRequest, replyTo string) (*v1.Message, error) {
	c, err := d.dialForQueue(ctx, h, "")
	if err != nil {
		return nil, err
	}
	defer c.HTTP.CloseIdleConnections()
	res, err := c.Mesh.SendCrossRun(ctx, connect.NewRequest(&v1.SendCrossRunRequest{
		To: target, Type: m.Type, Body: m.Body, Id: msgID, Vouch: d.crossVouch(self, replyTo),
		Meta: &v1.RequestMeta{MutationId: "xrun:" + msgID},
	}))
	if err != nil {
		return nil, err
	}
	return res.Msg.GetMessage(), nil
}

// crossVouch is what the sender swears to the other host: which agent and run wrote, this host's own identity, and the
// message of that host this one answers (its id, as that host reads it).
func (d *Daemon) crossVouch(self *v1.Agent, replyTo string) *v1.Vouch {
	role := v1.AgentRole_AGENT_ROLE_WORKER
	if self.Role == v1.AgentRole_AGENT_ROLE_ROOT {
		role = v1.AgentRole_AGENT_ROLE_ROOT
	}
	return &v1.Vouch{SenderAgentId: self.Id, SenderRunId: self.RunId, SenderName: self.Name, SenderRole: role,
		SenderDaemonId: d.daemonID, SenderHostName: d.hostName, ReplyToRemoteId: replyTo}
}

// checkCrossHost is who may send across hosts, and what: the cross-run table, one host further.
func checkCrossHost(self *v1.Agent, m *v1.SendMessageRequest, reply *v1.Message) error {
	switch self.Role {
	case v1.AgentRole_AGENT_ROLE_ROOT:
	case v1.AgentRole_AGENT_ROLE_WORKER:
		if reply == nil {
			return denied("a worker answers an agent of another host that wrote to it, and starts no conversation " +
				"there: only a lead sends to a host")
		}
	default:
		return denied("an asker or a reviewer sends only inside its own run, not to another host")
	}
	switch m.Type {
	case v1.MessageType_MESSAGE_TYPE_QUESTION, v1.MessageType_MESSAGE_TYPE_ANSWER, v1.MessageType_MESSAGE_TYPE_INFO:
	default:
		return denied("%s is a question, an answer or an info: a task, plan, report or wait stays on its own host", crossHostRefused)
	}
	if m.After != "" || m.Until != "" || strings.TrimSpace(m.Re) != "" || m.Plan || m.Tier != "" || m.Effort != "" {
		return invalid("%s takes only a type and a body: no --after, --until, --re, --plan, --tier or --effort", crossHostRefused)
	}
	return crossBodyLimit(m.Body)
}

// crossBodyLimit is the size both ends of a cross-host message agree on.
func crossBodyLimit(body string) error {
	if len(body) > crossRunBodyMax {
		return invalid("%s is at most %d KiB (this one is %d bytes): put the rest in a file the other agent can read, and name it",
			crossHostRefused, crossRunBodyMax>>10, len(body))
	}
	return nil
}

// SendCrossRun delivers a message of a paired host's run into this one: the host link's side of crossHostSend.
func (d *Daemon) SendCrossRun(ctx context.Context, req *connect.Request[v1.SendCrossRunRequest]) (*connect.Response[v1.SendCrossRunResponse], error) {
	actor := auth.ActorFrom(ctx)
	if actor == nil || actor.Class != v1.ActorClass_ACTOR_CLASS_HOST {
		return nil, denied("only a paired host's link delivers a message across hosts")
	}
	m, v := req.Msg, req.Msg.GetVouch()
	if v == nil {
		return nil, invalid("the message carries no vouch of who wrote it")
	}
	if err := checkVouch(v); err != nil {
		return nil, err
	}
	if !validCrossID(m.GetId()) {
		return nil, invalid("the message has no id")
	}
	if err := crossBodyLimit(m.GetBody()); err != nil {
		return nil, err
	}
	r := d.store.Read(ctx)
	owned, peerID, peerName, err := r.HostPeer(actor.Id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, connect.NewError(connect.CodeUnauthenticated, errors.New("unknown host link"))
	} else if err != nil {
		return nil, err
	}
	if !owned {
		return nil, denied("this host link is not one the user here owns")
	}
	if peerID == "" {
		return nil, failedPrecondition("this host was paired before it vouched for itself: mint a new link there and pair again")
	}
	if v.SenderDaemonId != peerID {
		return nil, denied("the vouch names host %q, but this link is to %q", v.SenderDaemonId, peerID)
	}
	// One hop per message: the sender's run cannot be one of this host's own, and a mirror here (an agent that runs on
	// another host) is never written to directly, so a message never travels through a host it does not name.
	if _, err := r.GetRun(v.SenderRunId); err == nil {
		return nil, denied("%s is one of this host's own runs: hosts exchange messages between their runs, not within one", v.SenderRunId)
	}
	if _, err := r.GetAgent(v.SenderAgentId); err == nil {
		return nil, denied("%s names an agent of this host: a vouch names the sending host's own agent", v.SenderName)
	}
	to, err := d.resolveSendTarget(r, actor, m.GetTo())
	if err != nil {
		return nil, err
	}
	if to.RemoteId != "" {
		return nil, denied("%s is an agent on another host; a message names the host it is for", to.Name)
	}
	run, err := r.GetRun(to.RunId)
	if err != nil {
		return nil, err
	}
	if run.Status != v1.RunStatus_RUN_STATUS_OPEN {
		return nil, failedPrecondition("run %s of %s is closed", to.RunId, to.Name)
	}
	if stopped(to) {
		return nil, failedPrecondition("%s is stopped, and a message from another host does not resume it: the user here starts it", to.Name)
	}
	if v.SenderRole == v1.AgentRole_AGENT_ROLE_WORKER {
		if err := crossReplied(r, to, v); err != nil {
			return nil, err
		}
	}
	// The window is the host's own, so it counts per link and sender: a host that picks a new id per message gets no
	// more than one named there, and the id can never be one this host already uses.
	if wait := d.crossRun.allow(peerID+":"+v.SenderAgentId, d.now(), crossRunCap, crossRunWindow); wait > 0 {
		return nil, connect.NewError(connect.CodeResourceExhausted,
			fmt.Errorf("%s sent %d messages in %s: wait %s", v.SenderName, crossRunCap, crossRunWindow, wait.Round(1e9)))
	}
	fromHostName := peerName
	if fromHostName == "" {
		fromHostName = v.SenderHostName
	}
	out := &v1.SendCrossRunResponse{}
	replayed, err := d.write(ctx, m.GetMeta(), agentmeshv1connect.MeshServiceSendCrossRunProcedure, out, func(t *store.Tx) error {
		// The same message again: a resend after a lost answer finds the one already stored.
		if seen, err := localMessageByRemote(t.Reader, to.RunId, m.GetId()); err != nil {
			return err
		} else if seen != "" {
			msg, err := t.MessageByID(seen)
			if err != nil {
				return err
			}
			out.Message = msg
			return nil
		}
		msg := &v1.Message{Id: ids.New("m", 10), RunId: to.RunId,
			From: &v1.Actor{Class: crossActorClass(v.SenderRole), Id: v.SenderAgentId, Name: v.SenderName, RunId: v.SenderRunId},
			ToId: to.Id, ToName: to.Name, Type: m.GetType(), Body: m.GetBody(), CreatedAt: tsOf(t.Now()),
			RemoteId: m.GetId(), FromHostId: peerID, FromHostName: fromHostName}
		if err := t.PutMessage(msg); err != nil {
			return err
		}
		out.Message = msg
		_, err := t.AppendEvent(&v1.Event{RunId: to.RunId, AgentId: to.Id,
			Payload: &v1.Event_MessageSent{MessageSent: &v1.MessageSent{Message: msg}}})
		return err
	})
	if err != nil {
		return nil, err
	}
	if !replayed && out.Message != nil && d.notify != nil {
		d.notify(out.Message.ToId)
	}
	return connect.NewResponse(out), nil
}

// checkVouch is what the other host must say about its sender before this host reads the message as theirs.
func checkVouch(v *v1.Vouch) error {
	if v.SenderRole != v1.AgentRole_AGENT_ROLE_ROOT && v.SenderRole != v1.AgentRole_AGENT_ROLE_WORKER {
		return denied("only a run's lead or a worker sends across hosts")
	}
	if !validCrossID(v.SenderAgentId) || !validCrossID(v.SenderRunId) || !validCrossID(v.SenderDaemonId) {
		return invalid("the vouch is missing the sender's agent, run or host id")
	}
	if v.SenderName == "" || len(v.SenderName) > crossNameMax || strings.ContainsAny(v.SenderName, "\x00\r\n") {
		return invalid("the vouch is missing the sender's name")
	}
	if v.ReplyToRemoteId != "" && !validCrossID(v.ReplyToRemoteId) {
		return invalid("the vouch names no message of this host")
	}
	return nil
}

// crossReplied checks a worker's vouch: the message it answers must be one this host wrote to it.
func crossReplied(r store.Reader, to *v1.Agent, v *v1.Vouch) error {
	if v.ReplyToRemoteId == "" {
		return denied("a worker answers a message of this host that was written to it")
	}
	answered, err := r.MessageByID(v.ReplyToRemoteId)
	if errors.Is(err, store.ErrNotFound) {
		return failedPrecondition("%s answers a message this host no longer has: start no conversation there, ask it as a question from the user's side", v.SenderName)
	} else if err != nil {
		return err
	}
	if answered.RunId != to.RunId || answered.From.GetId() != to.Id {
		return denied("%s answers a message this host did not write to it", v.SenderName)
	}
	if answered.ToId != "" {
		// A delivered (or replayed) trace keeps the addressee as that host resolved it: the id decides, not a name
		// one run may share with another.
		if answered.ToId != v.SenderAgentId {
			return denied("%s answers a message that was not for it", v.SenderName)
		}
		return nil
	}
	if !crossNames(answered.ToName, v.SenderAgentId, v.SenderName) {
		return denied("%s answers a message that was not for it", v.SenderName)
	}
	return nil
}

// crossNames reports whether a message's addressee (an id, a name, or `<run or host>/<id or name>`) is the agent.
func crossNames(addressed, id, name string) bool {
	if addressed == id || addressed == name {
		return true
	}
	if name != "" && strings.HasSuffix(addressed, "/"+name) {
		return true
	}
	// A cross-host message is shown by the ref that was typed, and that may be the agent's id; the sender side keeps
	// that ref, so the answer it later gets must match its tail too.
	return id != "" && strings.HasSuffix(addressed, "/"+id)
}

// crossActorClass is the actor class of an agent role a vouch carries.
func crossActorClass(role v1.AgentRole) v1.ActorClass {
	if role == v1.AgentRole_AGENT_ROLE_ROOT {
		return v1.ActorClass_ACTOR_CLASS_ROOT
	}
	return v1.ActorClass_ACTOR_CLASS_WORKER
}

// agentActor is an agent row as the actor that wrote its messages.
func agentActor(a *v1.Agent) *v1.Actor {
	class := v1.ActorClass_ACTOR_CLASS_WORKER
	if a.Role == v1.AgentRole_AGENT_ROLE_ROOT {
		class = v1.ActorClass_ACTOR_CLASS_ROOT
	}
	return &v1.Actor{Class: class, Id: a.Id, Name: a.Name, RunId: a.RunId}
}

// validCrossID reports whether s is an id one host may hand another: short, lowercase, no surprise.
func validCrossID(s string) bool {
	if s == "" || len(s) > crossIDMax {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

// dialForQueue dials a host for a message that can wait. It keeps apart what dialHost flattens into one error: no
// link (the pairing is gone, permanent) and a host that does not answer (queue the message and try again).
func (d *Daemon) dialForQueue(ctx context.Context, h *v1.Host, token string) (*remote.Client, error) {
	route, routeToken, err := d.hostRoute(h)
	if err != nil {
		return nil, err
	}
	if token == "" {
		token = routeToken
	}
	c, err := remote.Dial(ctx, route, token)
	if err != nil {
		return nil, fmt.Errorf("cannot reach host %s: %w", h.Name, err)
	}
	return c, nil
}
