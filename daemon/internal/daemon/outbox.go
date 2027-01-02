package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/ids"
	"github.com/Luisotee/agent-mesh/daemon/internal/remote"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// The remote outbox: a message to an agent on a paired host that could not be delivered is kept, with the local
// trace of it marked queued, and replayed when the host answers. The message row is the local one (an app drops
// its queued chip when the MessageSent of the replay reaches it), and the outbox row has everything the send needs.

// outboxEvery is how often queued messages are tried again; a host that answers sooner kicks the loop.
const outboxEvery = 15 * time.Second

// outboxMaxError is how much of a permanent error a queued message keeps as its reason.
const outboxMaxError = 300

// outboxLoop replays the queued messages of every host, on a tick and when a host answers.
func (d *Daemon) outboxLoop(ctx context.Context) {
	d.replayOutbox(ctx)
	t := time.NewTicker(outboxEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-d.outboxWake:
		}
		d.replayOutbox(ctx)
	}
}

// outboxKick asks the replay loop to try now (a host answered): never blocks.
func (d *Daemon) outboxKick() {
	select {
	case d.outboxWake <- struct{}{}:
	default:
	}
}

// replayOutbox walks the hosts with queued messages, oldest first, and drains what it can.
func (d *Daemon) replayOutbox(ctx context.Context) {
	hosts, err := d.store.Read(ctx).OutboxHosts()
	if err != nil {
		return
	}
	for _, hostID := range hosts {
		if ctx.Err() != nil {
			return
		}
		d.replayHostOutbox(ctx, hostID)
	}
}

// replayHostOutbox tries a host's queued messages in order: a message that has to wait holds back the ones after
// it, so a worker's task never overtakes the message it answers.
func (d *Daemon) replayHostOutbox(ctx context.Context, hostID string) {
	h, err := d.store.Read(ctx).GetHost(hostID)
	if err != nil {
		return // no host row: its rows went with it (DeleteHost)
	}
	d.pruneOutbox(ctx, h)
	rows, err := d.store.Read(ctx).OutboxRows(hostID)
	if err != nil {
		return
	}
	for _, o := range rows {
		if ctx.Err() != nil {
			return
		}
		if !d.replayOutboxRow(ctx, h, o) {
			return // the host can't be reached or refused the write: next pass
		}
	}
}

// replayOutboxRow sends one queued message; false means stop with this host (it is down, or the send may work on
// a later pass).
func (d *Daemon) replayOutboxRow(ctx context.Context, h *v1.Host, o store.OutboxRow) bool {
	r := d.store.Read(ctx)
	run, err := r.GetRun(o.RunID)
	if errors.Is(err, store.ErrNotFound) || err == nil && run.Status != v1.RunStatus_RUN_STATUS_OPEN {
		d.dropOutbox(ctx, h, o.ID, "its run is closed") // DeleteRun drops a run's rows with it
		return true
	} else if err != nil {
		return false
	}
	if o.Kind == "host-send" {
		return d.replayCrossOutbox(ctx, h, o)
	}
	if o.Kind != "mirror" {
		return true
	}
	if _, err := d.getAgent(r, o.TargetID); err != nil {
		d.dropOutbox(ctx, h, o.ID, "the agent is gone") // its mirror was retired here
		return true
	}
	l, ok := d.localGuestLink(ctx, h, o.RunID)
	if !ok {
		d.dropOutbox(ctx, h, o.ID, fmt.Sprintf("no guest run on %s: stop the run and spawn it again", h.Name))
		return true
	}
	c, err := d.dialForQueue(ctx, h, l.Token)
	if err != nil {
		if undeliverable(err) {
			d.dropOutbox(ctx, h, o.ID, err.Error()) // the link is gone or refused: a retry says the same
			return true
		}
		d.bumpOutbox(ctx, h, o.ID, err)
		return false
	}
	defer c.HTTP.CloseIdleConnections()
	re := ""
	if o.Re != "" {
		if local, err := r.MessageByID(o.Re); err == nil && local.RemoteId != "" {
			re = local.RemoteId
		}
	}
	// The caller's own mutation id when it had one, so a send B applied before the connection died is not made
	// again; else one from the local id, which a resend after a lost answer dedupes on.
	mid := "mirror:" + o.ID
	if o.Mid != "" {
		mid = o.Mid
	}
	send := func(direct bool) (*connect.Response[v1.SendMessageResponse], error) {
		return c.Mesh.SendMessage(ctx, connect.NewRequest(&v1.SendMessageRequest{
			To: o.TargetID, Type: v1.MessageType(o.Type), Body: o.Body, Until: o.Until, Re: re, About: o.About,
			Plan: o.Plan, Direct: direct,
			Tier: o.Tier, Effort: o.Effort, Meta: &v1.RequestMeta{MutationId: mid},
		}))
	}
	// The stored flag first: a task queued as an addition to a remote planner's plan queues with neither
	// flag and must arrive that way. A row from before `--direct` was stored carries neither either, and
	// the far host refuses it naming the flag: only then is it sent again, direct.
	res, err := send(o.Direct)
	if err != nil && !o.Direct && !o.Plan && o.Type == int32(v1.MessageType_MESSAGE_TYPE_TASK) &&
		strings.Contains(err.Error(), "add --plan or --direct") {
		res, err = send(true)
	}
	if err != nil {
		if undeliverable(err) {
			d.dropOutbox(ctx, h, o.ID, err.Error())
			return true
		}
		d.bumpOutbox(ctx, h, o.ID, err)
		return false
	}
	d.finishOutboxSend(ctx, h, o.ID, false, res.Msg)
	return true
}

// replayCrossOutbox sends one queued cross-host message again: the trace holds who wrote it here, and the message of
// that host it answers (if any) holds the id that host knows it by.
func (d *Daemon) replayCrossOutbox(ctx context.Context, h *v1.Host, o store.OutboxRow) bool {
	r := d.store.Read(ctx)
	trace, err := r.MessageByID(o.ID)
	if err != nil {
		d.dropOutbox(ctx, h, o.ID, "its message is gone")
		return true
	}
	replyTo := ""
	if o.Re != "" {
		if answered, err := r.MessageByID(o.Re); err == nil {
			replyTo = answered.GetRemoteId()
		}
	}
	role := v1.AgentRole_AGENT_ROLE_WORKER
	if trace.From.GetClass() == v1.ActorClass_ACTOR_CLASS_ROOT {
		role = v1.AgentRole_AGENT_ROLE_ROOT
	}
	c, err := d.dialForQueue(ctx, h, "")
	if err != nil {
		if undeliverable(err) {
			d.dropOutbox(ctx, h, o.ID, err.Error())
			return true
		}
		d.bumpOutbox(ctx, h, o.ID, err)
		return false
	}
	defer c.HTTP.CloseIdleConnections()
	mid := "xrun:" + o.ID
	if o.Mid != "" {
		mid = o.Mid
	}
	res, err := c.Mesh.SendCrossRun(ctx, connect.NewRequest(&v1.SendCrossRunRequest{
		To: o.TargetID, Type: v1.MessageType(o.Type), Body: o.Body, Id: o.ID,
		Vouch: &v1.Vouch{SenderAgentId: trace.From.Id, SenderRunId: trace.From.RunId, SenderName: trace.From.Name,
			SenderRole: role, SenderDaemonId: d.daemonID, SenderHostName: d.hostName, ReplyToRemoteId: replyTo},
		Meta: &v1.RequestMeta{MutationId: mid},
	}))
	if err != nil {
		if undeliverable(err) {
			d.dropOutbox(ctx, h, o.ID, err.Error())
			return true
		}
		d.bumpOutbox(ctx, h, o.ID, err)
		return false
	}
	d.finishOutboxSend(ctx, h, o.ID, true, &v1.SendMessageResponse{Message: res.Msg.GetMessage()})
	return true
}

// localGuestLink finds the guest run this local run leads on h, without a dial: a message for a run no host
// answers must wait for a spawn, not for the network.
func (d *Daemon) localGuestLink(ctx context.Context, h *v1.Host, runID string) (remoteRunLink, bool) {
	rrs, err := d.store.Read(ctx).ListRemoteRunsByLocalRun(runID)
	if err != nil {
		return remoteRunLink{}, false
	}
	for _, rr := range rrs {
		if rr.HostId != h.Id {
			continue
		}
		if l, err := d.remoteRunLinkFile(h.HostId, rr.RunId); err == nil {
			return l, true
		}
	}
	return remoteRunLink{}, false
}

// finishOutboxSend records a delivery: the local message goes from queued to sent, with the host's id of it. cross
// keeps the addressee as that host resolved it, which a reply is checked against.
func (d *Daemon) finishOutboxSend(ctx context.Context, h *v1.Host, id string, cross bool, sent *v1.SendMessageResponse) {
	ctx = auth.WithActor(ctx, d.hostActor(h))
	_, err := d.write(ctx, nil, agentmeshv1connect.MeshServiceSendMessageProcedure, &v1.SendMessageResponse{},
		func(t *store.Tx) error {
			local, err := t.MessageByID(id)
			if errors.Is(err, store.ErrNotFound) {
				return t.DeleteOutbox(id) // gone and queued: nothing to say
			} else if err != nil {
				return err
			}
			remoteID := sent.GetMessage().GetId()
			if remoteID != "" {
				// The mirror may have imported the message already: keep that row instead of two rows of one message.
				if seen, err := localMessageByRemote(t.Reader, local.RunId, remoteID); err != nil {
					return err
				} else if seen != "" && seen != id {
					if err := t.DeleteOutbox(id); err != nil && !errors.Is(err, store.ErrNotFound) {
						return err
					}
					if err := t.DeleteMessage(id); err != nil {
						return err
					}
					// Say the imported row is the message, so an app drops the queued one it shows.
					imported, err := t.MessageByID(seen)
					if err != nil {
						return err
					}
					_, err = t.AppendEvent(&v1.Event{RunId: imported.RunId, AgentId: imported.ToId,
						Payload: &v1.Event_MessageSent{MessageSent: &v1.MessageSent{Message: imported}}})
					return err
				}
			}
			local.RemoteId, local.Queued, local.QueuedReason = remoteID, false, ""
			if m := sent.GetMessage(); m != nil {
				if cross && m.GetToId() != "" {
					local.ToId = m.GetToId()
				}
				if m.CreatedAt != nil {
					local.CreatedAt = m.CreatedAt
				}
				local.WaitUntil = m.WaitUntil
			}
			if err := t.PutMessage(local); err != nil {
				return err
			}
			if err := t.DeleteOutbox(id); err != nil && !errors.Is(err, store.ErrNotFound) {
				return err
			}
			_, err = t.AppendEvent(&v1.Event{RunId: local.RunId, AgentId: local.ToId,
				Payload: &v1.Event_MessageSent{MessageSent: &v1.MessageSent{Message: local}}})
			return err
		})
	if err != nil {
		d.log.Warn("recording a queued message's delivery", "host", h.Name, "err", err)
	}
}

// dropOutbox ends a queued message that cannot be delivered: it is marked with why, and the apps see the message
// that will not come.
func (d *Daemon) dropOutbox(ctx context.Context, h *v1.Host, id, why string) {
	why = strings.Join(strings.Fields(why), " ")
	if len(why) > outboxMaxError {
		why = why[:outboxMaxError]
	}
	ctx = auth.WithActor(ctx, d.hostActor(h))
	_, err := d.write(ctx, nil, agentmeshv1connect.MeshServiceSendMessageProcedure, &v1.SendMessageResponse{},
		func(t *store.Tx) error {
			local, err := t.MessageByID(id)
			if errors.Is(err, store.ErrNotFound) {
				return t.DeleteOutbox(id)
			} else if err != nil {
				return err
			}
			local.Queued, local.QueuedReason = false, why
			if err := t.PutMessage(local); err != nil {
				return err
			}
			if err := t.DeleteOutbox(id); err != nil && !errors.Is(err, store.ErrNotFound) {
				return err
			}
			_, err = t.AppendEvent(&v1.Event{RunId: local.RunId, AgentId: local.ToId,
				Payload: &v1.Event_MessageSent{MessageSent: &v1.MessageSent{Message: local}}})
			return err
		})
	if err != nil {
		d.log.Warn("dropping a queued message", "host", h.Name, "err", err)
		return
	}
	d.log.Info("message to a paired host dropped", "host", h.Name, "why", why)
}

// bumpOutbox records a failed attempt; the message keeps waiting.
func (d *Daemon) bumpOutbox(ctx context.Context, h *v1.Host, id string, cause error) {
	ctx = auth.WithActor(ctx, d.hostActor(h))
	_, err := d.write(ctx, nil, agentmeshv1connect.MeshServiceSendMessageProcedure, &v1.SendMessageResponse{},
		func(t *store.Tx) error {
			return t.BumpOutbox(id, strings.Join(strings.Fields(cause.Error()), " "))
		})
	if err != nil {
		d.log.Debug("recording a queued message's failed attempt", "host", h.Name, "err", err)
	}
}

// pruneOutbox keeps a host's queue within `hosts.outbox_max` and `hosts.outbox_days`: the dropped messages are
// marked with why, so the user can see them.
func (d *Daemon) pruneOutbox(ctx context.Context, h *v1.Host) {
	r := d.store.Read(ctx)
	max := 0
	if v, err := d.Setting(r, "hosts.outbox_max"); err == nil {
		if f, ok := v.(float64); ok {
			max = int(f)
		}
	}
	var before time.Time
	if v, err := d.Setting(r, "hosts.outbox_days"); err == nil {
		if f, ok := v.(float64); ok && f > 0 {
			before = d.now().Add(-time.Duration(f * float64(24*time.Hour)))
		}
	}
	var drop []store.OutboxDrop
	ctx = auth.WithActor(ctx, d.hostActor(h))
	_, err := d.write(ctx, nil, agentmeshv1connect.MeshServiceSendMessageProcedure, &v1.SendMessageResponse{},
		func(t *store.Tx) error {
			var err error
			drop, err = t.PruneOutbox(h.Id, max, before)
			return err
		})
	if err != nil || len(drop) == 0 {
		return
	}
	for _, o := range drop {
		why := fmt.Sprintf("dropped: more than %d messages wait for %s", max, h.Name)
		if o.Why == "age" {
			why = fmt.Sprintf("dropped: waited more than %d days for %s", int(d.now().Sub(before)/(24*time.Hour)), h.Name)
		}
		d.dropOutboxMarked(ctx, o.ID, why)
	}
	d.log.Info("queued messages dropped", "host", h.Name, "count", len(drop))
}

// dropOutboxMarked marks a pruned message's row without touching the outbox (its row is gone).
func (d *Daemon) dropOutboxMarked(ctx context.Context, id, why string) {
	_, err := d.write(ctx, nil, agentmeshv1connect.MeshServiceSendMessageProcedure, &v1.SendMessageResponse{},
		func(t *store.Tx) error {
			local, err := t.MessageByID(id)
			if err != nil {
				return nil
			}
			local.Queued, local.QueuedReason = false, why
			if err := t.PutMessage(local); err != nil {
				return err
			}
			_, err = t.AppendEvent(&v1.Event{RunId: local.RunId, AgentId: local.ToId,
				Payload: &v1.Event_MessageSent{MessageSent: &v1.MessageSent{Message: local}}})
			return err
		})
	if err != nil {
		d.log.Debug("marking a pruned queued message", "err", err)
	}
}

// hostSendError wraps a failure from the host itself, so the caller can tell it from a local store error.
type hostSendError struct{ err error }

func (e hostSendError) Error() string { return e.err.Error() }
func (e hostSendError) Unwrap() error { return e.err }

// undeliverable is whether a host refused a message for good: replaying it would fail the same way.
func undeliverable(err error) bool {
	switch connect.CodeOf(err) {
	case connect.CodeInvalidArgument, connect.CodePermissionDenied, connect.CodeFailedPrecondition,
		connect.CodeNotFound, connect.CodeUnauthenticated:
		return true
	}
	return false
}

// queueRemote stores a message it could not deliver to a mirror agent, with its outbox row.
func (d *Daemon) queueRemote(ctx context.Context, actor *v1.Actor, h *v1.Host, to *v1.Agent,
	m *v1.SendMessageRequest, cause error) (*v1.SendMessageResponse, error) {
	out := &v1.SendMessageResponse{}
	_, err := d.write(ctx, m.Meta, agentmeshv1connect.MeshServiceSendMessageProcedure, out, func(t *store.Tx) error {
		now := t.Now()
		waitFor, err := parseWaitUntil(m.Type, m.Until, now)
		if err != nil {
			return err
		}
		local := &v1.Message{Id: ids.New("m", 10), RunId: to.RunId, From: actor, ToId: to.Id, ToName: to.Name,
			Type: m.Type, Body: m.Body, Re: m.Re, CreatedAt: tsOf(now), WaitUntil: tsOf(waitFor), Queued: true,
			QueuedReason: "waiting for " + h.Name}
		if err := t.PutMessage(local); err != nil {
			return err
		}
		out.Message = local
		if err := t.PutOutbox(&store.OutboxRow{ID: local.Id, RunID: to.RunId, HostID: h.Id, Kind: "mirror",
			TargetID: to.RemoteId, Type: int32(m.Type), Body: m.Body, Until: m.Until, About: m.About, Plan: m.Plan,
			Direct: (m.Direct || m.Type == v1.MessageType_MESSAGE_TYPE_TASK && !IsAgent(actor.Class)) && !m.Plan,
			Tier:   m.Tier, Effort: m.Effort, Re: m.Re, Mid: m.Meta.GetMutationId(), CreatedAt: now}); err != nil {
			return err
		}
		_, err = t.AppendEvent(&v1.Event{RunId: to.RunId, AgentId: to.Id,
			Payload: &v1.Event_MessageSent{MessageSent: &v1.MessageSent{Message: local}}})
		return err
	})
	if err != nil {
		return nil, err
	}
	if cause != nil {
		d.log.Info("message queued for a host that did not answer", "host", h.Name, "agent", to.Name, "err", cause)
	} else {
		d.log.Info("message queued behind earlier ones", "host", h.Name, "agent", to.Name)
	}
	d.pruneOutbox(ctx, h)
	d.outboxKick()
	return out, nil
}

// remoteLink attempts to reach the guest run a mirror agent belongs to, trying each guest run row it has here.
// An unreachable host is an error the caller queues on; a host that answers but has no such agent is permanent.
func (d *Daemon) remoteLink(ctx context.Context, h *v1.Host, to *v1.Agent) (remoteRunLink, *remote.Client, error) {
	rrs, err := d.store.Read(ctx).ListRemoteRunsByLocalRun(to.RunId)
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
		c, err := d.dialForQueue(ctx, h, l.Token)
		if err != nil {
			if undeliverable(err) {
				return remoteRunLink{}, nil, err // the link is gone or refused: a replay would say the same
			}
			return remoteRunLink{}, nil, hostDownError{err} // the host is down: queue, never look for another row
		}
		if _, err := c.Mesh.GetAgent(ctx, connect.NewRequest(&v1.GetAgentRequest{Agent: to.RemoteId})); err != nil {
			c.HTTP.CloseIdleConnections()
			if !undeliverable(err) {
				return remoteRunLink{}, nil, hostDownError{err} // the host dropped the call: queue it
			}
			last = err
			continue
		}
		return l, c, nil
	}
	if last == nil {
		last = store.ErrNotFound
	}
	return remoteRunLink{}, nil, failedPrecondition("no guest run on %s answers for %s: stop the run and spawn "+
		"it again (%v)", h.Name, to.Name, last)
}
