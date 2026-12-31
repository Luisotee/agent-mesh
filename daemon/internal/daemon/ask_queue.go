package daemon

// The queue of single asks that must wait: for a local engine's slot, a free model at its limit, a paid one when nothing
// else can take a default pick, or room on the host. A fresh asker, researcher, courier or single reviewer is stored as a
// QUEUED ask with its request (as a queued review round is) and the call returns; reviewQueueLoop starts it, as its
// caller, oldest first, on whatever fits by then, not only what it waited for. A local slot stays kept for its run
// meanwhile. After `pace.patient.max_wait` it waits for no free or local model any more. `mesh cancel-held <ask id>`
// drops it.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/ids"
	"github.com/Luisotee/agent-mesh/daemon/internal/routing"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// localQueueRetry is how often a queued ask is tried again while its engine still reads busy: something else than the
// engine may have changed (the run's pace, the chains).
const localQueueRetry = 30 * time.Second

// localWait is the engine model a queued ask waits for ("" for anything else) and when it was last tried. In memory: after a restart the
// first try finds it again.
type localWait struct {
	local string
	at    time.Time
}

// isQuestionAsk is whether an ask is a plain question or research, not a round or a step of one.
func isQuestionAsk(a *v1.Ask) bool {
	return a.Kind == v1.AskKind_ASK_KIND_QUESTION || a.Kind == v1.AskKind_ASK_KIND_RESEARCH
}

// askOnce starts a fresh single ask as Ask does: a web app's courier, one reviewer, else an asker or researcher.
func (d *Daemon) askOnce(ctx context.Context, actor *v1.Actor, m *v1.AskRequest, body string) (*connect.Response[v1.AskResponse], error) {
	if m.Webapp != "" {
		return d.askWebapp(ctx, actor, m, body)
	}
	if m.Review != "" {
		return d.reviewOne(ctx, actor, m, body, false)
	}
	return d.askFresh(ctx, m, body, m.Research)
}

// orQueue is a fresh single ask's answer, or, when it was refused only because it must wait, the queued ask that starts it
// by itself. A CLI or model the caller named is refused at its limit, as it asked for that one; it still waits for a local
// slot and for room.
func (d *Daemon) orQueue(ctx context.Context, actor *v1.Actor, m *v1.AskRequest, body string, res *connect.Response[v1.AskResponse], err error) (*connect.Response[v1.AskResponse], error) {
	// A default pick whose local engine did not come up is made once more: that engine is passed over now, so the next
	// model takes the ask (a patient one may queue for it instead, below).
	if lw := (*localWakeErr)(nil); errors.As(err, &lw) && ctx.Err() == nil && m.Model == "" {
		if res, err = d.askOnce(ctx, actor, m, body); err == nil && len(res.Msg.Agents) > 0 {
			res.Msg.Notes = append(res.Msg.Notes, localPassedNote(lw, res.Msg.Agents[0]))
		}
	}
	var pw *patientWaitErr
	local, why := "", ""
	switch {
	case errors.As(err, &pw):
		local, why = pw.rem.local, pw.why
	case connect.CodeOf(err) == connect.CodeResourceExhausted && (m.Kind == "" && m.Model == "" && m.Profile == "" || !d.roomFor(d.store.Read(ctx), "an agent", nil)):
		why = lineOf(err.Error())
	default:
		return res, err
	}
	if !IsAgent(actor.Class) { // only an agent can be told later
		d.patientRemind(actor.RunId, patientReminder{local: local})
		return res, err
	}
	m = proto.Clone(m).(*v1.AskRequest)
	if m.Meta.GetMutationId() == "" {
		m.Meta = &v1.RequestMeta{MutationId: ids.New("q", 16)}
	}
	m.Meta.ExpiresAt = nil // the request was made in time; the question starts later
	raw, merr := proto.Marshal(m)
	if merr != nil {
		return nil, merr
	}
	kind := v1.AskKind_ASK_KIND_QUESTION
	if m.Research || m.Webapp != "" {
		kind = v1.AskKind_ASK_KIND_RESEARCH
	}
	ask := &v1.Ask{Id: askIDFor(actor, m.Meta), RunId: actor.RunId, CallerId: actor.Id, CallerName: actor.Name, Kind: kind,
		Status: v1.AskStatus_ASK_STATUS_QUEUED, Repo: m.Repo, Body: body, CreatedAt: timestamppb.New(d.now()), QueuedRequest: raw}
	repo := m.Repo // a web app ask may name none: its caller's own, for the run's pace
	if repo == "" {
		if caller, gerr := d.store.Read(ctx).GetAgent(actor.Id); gerr == nil {
			repo = caller.Repo
		}
	}
	if top, terr := d.repoTop(ctx, repo); terr == nil {
		ask.Repo = top
	}
	if serr := d.store.Write(ctx, actor, "", func(tx *store.Tx) error {
		if err := stillLeads(ctx, tx.Reader); err != nil {
			return err
		}
		if cur, err := tx.GetAsk(ask.Id); err == nil {
			ask = cur // the same request again: it keeps its place
			return nil
		}
		return tx.PutAsk(ask)
	}); serr != nil {
		return nil, serr
	}
	// The run's own reminder of this wait would tell its root to ask again: the queue does that.
	if v, ok := d.patientWait.Load(actor.RunId); ok && local != "" && m.Tier != "" && v.(patientReminder).local == local {
		d.patientWait.CompareAndDelete(actor.RunId, v) // the spawn's refusal stored one
	}
	d.keepQueuedSlot(ask, local)
	return connect.NewResponse(&v1.AskResponse{Ask: ask, Notes: []string{fmt.Sprintf(
		"queued (ask %s): %s. It starts by itself as soon as a model that fits can take it, and you are told: do not ask again or poll. `mesh cancel-held %s` drops it",
		ask.Id, why, ask.Id)}}), nil
}

// keepQueuedSlot records what a queued ask waits for and keeps that slot for its run.
func (d *Daemon) keepQueuedSlot(a *v1.Ask, local string) {
	d.localWaits.Store(a.Id, localWait{local: local, at: d.now()})
	if local == "" {
		d.patientWait.Delete(queuedSlotKey(a.Id))
		return
	}
	d.patientWait.Store(queuedSlotKey(a.Id), patientReminder{local: local, run: a.RunId, repo: a.Repo, at: d.now(), notified: true})
}

func queuedSlotKey(askID string) string { return "ask:" + askID }

// forgetQueuedSlot drops what keepQueuedSlot recorded, and any local slot a queued round reserved.
func (d *Daemon) forgetQueuedSlot(askID string) {
	d.localWaits.Delete(askID)
	prefix := queuedSlotKey(askID)
	d.patientWait.Range(func(k, _ any) bool {
		if key, ok := k.(string); ok && (key == prefix || strings.HasPrefix(key, prefix+":")) {
			d.patientWait.Delete(key)
		}
		return true
	})
}

// startQueuedQuestion starts a queued single ask if something can take it. `taken` holds the engine models an older queued
// ask of this pass still waits for: a later one is tried after it, so it never gets that slot first.
func (d *Daemon) startQueuedQuestion(ctx context.Context, a *v1.Ask, caller *v1.Agent, taken map[string]bool) {
	r := d.store.Read(ctx)
	if v, ok := d.localWaits.Load(a.Id); ok {
		w := v.(localWait)
		recent := d.now().Sub(w.at) < localQueueRetry
		if w.local == "" {
			if recent {
				return // refused a moment ago
			}
		} else if pace, _ := d.paceFor(r, a.RunId, a.Repo); recent && (taken[w.local] ||
			d.localUnavailableFor(r, a.RunId, w.local, "", pace == routing.PacePatient, false, false) != "" || d.localKeptOff(r, a.RunId, a.Repo) != "") {
			taken[w.local] = true
			d.patientWait.Store(queuedSlotKey(a.Id), patientReminder{local: w.local, run: a.RunId, repo: a.Repo, at: d.now(), notified: true})
			return
		}
	}
	mu := d.agentLock(queuedSlotKey(a.Id)) // not cancelled while it starts
	mu.Lock()
	defer mu.Unlock()
	if cur, err := d.store.Read(ctx).GetAsk(a.Id); err != nil || len(cur.QueuedRequest) == 0 {
		d.forgetQueuedSlot(a.Id)
		return
	}
	req := &v1.AskRequest{}
	if err := proto.Unmarshal(a.QueuedRequest, req); err != nil {
		d.dropQueued(ctx, a, caller, "its request could not be read")
		return
	}
	actor := askerActor(caller, a)
	actx := withDaemonPick(auth.WithActor(ctx, actor))
	if (req.Kind != "" || req.Model != "") && req.Webapp == "" {
		actx = withPinCarry(actx, req.Why, actorName(actor))
	}
	over := d.waitedOut(r, a)
	if over {
		actx = withWaitOver(actx)
	}
	res, err := d.askOnce(actx, actor, req, a.Body)
	if ctx.Err() != nil {
		return // the daemon is stopping: the next one takes it up
	}
	var pw *patientWaitErr
	if lw := (*localWakeErr)(nil); errors.As(err, &lw) && req.Model == "" {
		d.keepQueuedSlot(a, "")
		return // its local engine did not come up: tried again in a moment, when that engine is passed over
	}
	if connect.CodeOf(err) == connect.CodeResourceExhausted && !over {
		local := ""
		if errors.As(err, &pw) && pw.rem.local != "" {
			local = pw.rem.local
			taken[local] = true
		}
		d.keepQueuedSlot(a, local)
		return // it waits on: a slot, a limit, the agent cap, the memory floor
	}
	d.forgetQueuedSlot(a.Id)
	if err != nil {
		var ce *connect.Error
		why := err.Error()
		if errors.As(err, &ce) {
			why = ce.Message()
		}
		d.dropQueued(ctx, a, caller, why)
		return
	}
	text := fmt.Sprintf("[mesh asks %s] your queued %s started", a.Id, queuedWhat(a))
	if len(res.Msg.Agents) > 0 {
		ag := res.Msg.Agents[0]
		text += fmt.Sprintf(" (%s on %s)", ag.Name, routePickName(ag.Kind, orDefaultModel(ag.Model)))
	}
	text += ": its `done` comes to you."
	if over {
		text += "\n" + d.waitedNote(a)
	}
	for _, n := range res.Msg.Notes {
		text += "\n" + n
	}
	// The started ask's own record replaces this one (same id); an ask that stored none leaves it finished.
	d.tellQueued(ctx, caller, text, func(tx *store.Tx) error {
		cur, err := tx.GetAsk(a.Id)
		if err != nil || len(cur.QueuedRequest) == 0 {
			return err
		}
		cur.QueuedRequest, cur.Status, cur.FinishedAt = nil, v1.AskStatus_ASK_STATUS_FINISHED, timestamppb.New(tx.Now())
		return tx.PutAsk(cur)
	})
}

// cancelQueuedRound drops a queued review round (or relay step) before it starts: its asker's, its run's root's
// or the user's (#942). A root cancelling another agent's round tells that agent, which asked and waits on it.
func (d *Daemon) cancelQueuedRound(ctx context.Context, actor *v1.Actor, m *v1.CancelHeldTaskRequest, a *v1.Ask) (*connect.Response[v1.CancelHeldTaskResponse], error) {
	r := d.store.Read(ctx)
	if own := runScope(actor); own != "" && own != a.RunId {
		return nil, notFound("no queued ask %q of yours", m.Id)
	}
	if IsAgent(actor.Class) && actor.Id != a.CallerId {
		root, err := d.runRoot(r, a.RunId)
		if err != nil || root == nil || root.Id != actor.Id {
			return nil, notFound("no queued ask %q of yours", m.Id)
		}
	}
	mu := d.agentLock(queuedSlotKey(a.Id)) // not while the queue is starting it
	mu.Lock()
	defer mu.Unlock()
	if cur, err := d.store.Read(ctx).GetAsk(a.Id); err != nil || len(cur.QueuedRequest) == 0 || cur.Status != v1.AskStatus_ASK_STATUS_QUEUED {
		return nil, failedPrecondition("queued ask %s already started or was dropped", a.Id)
	}
	out := &v1.CancelHeldTaskResponse{}
	var told *v1.Message
	_, err := d.write(ctx, m.Meta, agentmeshv1connect.MeshServiceCancelHeldTaskProcedure, out, func(t *store.Tx) error {
		cur, err := t.GetAsk(a.Id)
		if err != nil || len(cur.QueuedRequest) == 0 || cur.Status != v1.AskStatus_ASK_STATUS_QUEUED {
			return err
		}
		cur.QueuedRequest, cur.Status, cur.FinishedAt = nil, v1.AskStatus_ASK_STATUS_FINISHED, timestamppb.New(t.Now())
		if err := t.PutAsk(cur); err != nil {
			return err
		}
		if actor.Id != a.CallerId {
			if caller, err := t.GetAgent(a.CallerId); err == nil && caller != nil {
				told, err = tellTx(t, inRun(caller, a.RunId), fmt.Sprintf("[mesh asks %s] your queued %s was cancelled by %s.", a.Id, queuedWhat(a), actorName(actor)))
				return err
			}
		}
		return nil
	})
	d.ringMsg(told)
	if err == nil {
		d.forgetQueuedSlot(a.Id)
		d.peakUntil.Delete(a.Id)
		d.roomTold.Delete(a.Id)
		d.webTried.Delete(a.Id)
	}
	return connect.NewResponse(out), err
}

// cancelQueuedQuestion drops a queued question before it starts: its caller's, its run's lead's or the user's.
func (d *Daemon) cancelQueuedQuestion(ctx context.Context, actor *v1.Actor, m *v1.CancelHeldTaskRequest, a *v1.Ask) (*connect.Response[v1.CancelHeldTaskResponse], error) {
	if own := runScope(actor); own != "" && own != a.RunId || actor.Class == v1.ActorClass_ACTOR_CLASS_WORKER && actor.Id != a.CallerId {
		return nil, notFound("no queued question %q of yours", m.Id)
	}
	mu := d.agentLock(queuedSlotKey(a.Id))
	mu.Lock()
	defer mu.Unlock()
	if cur, err := d.store.Read(ctx).GetAsk(a.Id); err != nil || len(cur.QueuedRequest) == 0 {
		return nil, failedPrecondition("queued question %s already started or was dropped", a.Id)
	}
	out := &v1.CancelHeldTaskResponse{}
	_, err := d.write(ctx, m.Meta, agentmeshv1connect.MeshServiceCancelHeldTaskProcedure, out, func(t *store.Tx) error {
		cur, err := t.GetAsk(a.Id)
		if err != nil || len(cur.QueuedRequest) == 0 {
			return err
		}
		cur.QueuedRequest, cur.Status, cur.FinishedAt = nil, v1.AskStatus_ASK_STATUS_FINISHED, timestamppb.New(t.Now())
		return t.PutAsk(cur)
	})
	if err == nil {
		d.forgetQueuedSlot(a.Id)
	}
	return connect.NewResponse(out), err
}
