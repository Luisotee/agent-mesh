package daemon

import (
	"context"
	"fmt"
	"strings"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/ids"
	"github.com/Luisotee/agent-mesh/daemon/internal/routing"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

// webappSlotPoll is how often a queued web app ask looks for a free courier slot.
const webappSlotPoll = 20 * time.Second

// webappWait is how long a routed ask waits for a courier slot of a site whose couriers are all out: patient pace until
// `pace.patient.max_wait`, normal up to `webapps.wait`; frugal and urgent take a CLI at once (zero, no wait).
func (d *Daemon) webappWait(r store.Reader, pace string) time.Duration {
	switch pace {
	case routing.PacePatient:
		return d.secondsLeaf(r, "pace.patient.max_wait")
	case routing.PaceNormal:
		return d.secondsLeaf(r, "webapps.wait")
	}
	return 0
}

// webappQueue holds a routed ask for a full site. The queue is stored (migration 0057), so a daemon restart does not drop
// it: the caller is told it is queued, a background wait starts the courier when a slot frees, and a CLI takes the question
// when the wait ends first or the daemon starts again with it still queued (resumeQueuedAsks). It reports false when the
// ask could not be queued, so the caller falls to a CLI now.
func (d *Daemon) webappQueue(actor *v1.Actor, m *v1.AskRequest, body, top string, w *webappRecipe, pk webappPickReq, cbody string, research bool, limit time.Duration) bool {
	reqBytes, err1 := proto.Marshal(m)
	actBytes, err2 := proto.Marshal(actor)
	if err1 != nil || err2 != nil {
		return false
	}
	deadline := d.now().Add(limit)
	job := pk.Job
	if pk.Tool != nil && pk.Tool.Tool.Name == toolDeepResearch {
		job = toolDeepResearch // a queued Deep Research ask is told apart from a chat
	}
	q := store.QueuedAsk{ID: ids.New("wq", 12), Site: w.Name, Label: w.Label, Body: body, CBody: cbody,
		Top: top, Job: job, Research: research, Request: reqBytes, Actor: actBytes, Deadline: deadline}
	ctx, cancel := d.stopCtx()
	err := d.store.Write(ctx, meshActor, "", func(tx *store.Tx) error { return tx.PutQueuedAsk(q) })
	cancel()
	if err != nil {
		d.log.Warn("queuing a web app ask", "site", w.Name, "err", err)
		return false
	}
	if !d.goBG(func() { d.webappWaitQueued(q, actor, m, w, pk, deadline) }) {
		d.dropWebappQueued(q.ID)
		return false
	}
	return true
}

// webappWaitQueued tries to start the queued ask's courier each poll, until a slot and room are there or its deadline
// passes; then a CLI takes the question. A start refused for want of room (ResourceExhausted) just waits on.
func (d *Daemon) webappWaitQueued(q store.QueuedAsk, actor *v1.Actor, m *v1.AskRequest, w *webappRecipe, pk webappPickReq, deadline time.Time) {
	ctx, cancel := d.stopCtx()
	defer cancel()
	ctx = auth.WithActor(ctx, actor)
	for d.now().Before(deadline) {
		wait := webappSlotPoll
		if rem := deadline.Sub(d.now()); rem < wait {
			wait = rem
		}
		select {
		case <-ctx.Done():
			return // the daemon stops: the row stays, and the next start gives it to a CLI
		case <-time.After(wait):
		}
		r := d.store.Read(ctx)
		if why := d.webappHoldOrRule(r, w, q.Top, d.now()); why != "" {
			break // the site was held or refused while the ask waited: a CLI takes it now
		}
		if d.webappCapFull(r, w) {
			if d.freeCLINow(ctx, r, actor, m, q) {
				break // a free or local model that fits can take it now: nobody waits for the site's slot
			}
			continue
		}
		res, err := d.webappStartQueued(ctx, actor, m, q, w, pk)
		if connect.CodeOf(err) == connect.CodeResourceExhausted {
			continue // no room yet: the agent cap or the memory floor
		}
		if err == nil && res != nil {
			if len(res.Msg.Agents) > 0 {
				d.markRouted(res.Msg.Agents[0].Id) // only a routed ask is queued
			}
			d.dropWebappQueued(q.ID)
			return
		}
		break
	}
	d.webappCLIFallback(ctx, m, q, actor)
}

// freeCLINow is whether the ask a full site holds back would start now on a CLI model that costs nothing (a local
// one, or one free on its plan) and fits it: the walk a fresh ask makes, without the web apps, asked and not started.
func (d *Daemon) freeCLINow(ctx context.Context, r store.Reader, actor *v1.Actor, m *v1.AskRequest, q store.QueuedAsk) bool {
	role := "asker"
	if q.Research {
		role = "researcher"
	}
	pick, err := d.askerWalk(withoutWebApp(ctx), r, role, actor.RunId, q.Top, "", m.Effort, "a queued ask", nil, lean{tier: m.Tier}, "")
	return err == nil && pick.Kind != "" && pick.Kind != webappPickCLI && d.costFreeRoute(r, pick.Kind, pick.Model)
}

// webappStartQueued starts a courier for a queued ask. A queued Deep Research ask whose tool is held or gone as of now falls
// to the app's chat (its Search tool, or none), saying why; a routed research chat gets Search the same way.
func (d *Daemon) webappStartQueued(ctx context.Context, actor *v1.Actor, m *v1.AskRequest, q store.QueuedAsk, w *webappRecipe, pk webappPickReq) (*connect.Response[v1.AskResponse], error) {
	pk.Tool = nil
	toolNote := ""
	deep := q.Job == toolDeepResearch
	chat := q.Job == "research"
	if deep {
		if u, why := d.webappToolFor(ctx, d.store.Read(ctx), w, q.Top, toolDeepResearch, ""); u != nil {
			pk.Tool, pk.Job, pk.Tier = u, "research", routing.Strong.String()
			deep = true
		} else {
			deep, chat = false, true
			toolNote = why + ": the chat answer went instead"
		}
	}
	if chat {
		if u, why := d.webappToolFor(ctx, d.store.Read(ctx), w, q.Top, toolSearch, ""); u != nil {
			pk.Tool = u
		} else if toolNote == "" {
			toolNote = why + ": the chat answer went without it"
		}
	}
	res, err := d.courierAsk(ctx, actor, m, q.CBody, q.Top, w, deep, pk, toolNote)
	if err != nil {
		d.log.Warn("starting a queued web app courier", "site", w.Name, "err", err)
	}
	return res, err
}

// webappCLIFallback takes a queued question on a CLI when no slot came in time, or the daemon restarted with it queued. The
// row goes once the CLI has taken it; a failure is told to the caller (it was told the ask was queued).
func (d *Daemon) webappCLIFallback(ctx context.Context, m *v1.AskRequest, q store.QueuedAsk, actor *v1.Actor) {
	m2 := proto.Clone(m).(*v1.AskRequest)
	m2.Webapp = ""
	m2.Research = q.Research
	ctx = withDaemonPick(ctx)
	res, err := d.askFresh(withoutWebApp(ctx), m2, q.Body, q.Research)
	if res, err = d.orQueue(withoutWebApp(ctx), actor, m2, q.Body, res, err); err == nil && res.Msg.Ask.GetStatus() == v1.AskStatus_ASK_STATUS_QUEUED {
		if caller, gerr := d.store.Read(ctx).GetAgent(actor.GetId()); gerr == nil {
			d.tellQueued(ctx, caller, fmt.Sprintf("the question queued for %s went to a CLI, which is %s", q.Label, strings.Join(res.Msg.Notes, " ")), nil)
		}
	}
	if err != nil {
		d.log.Warn("a queued web app ask fell back to a CLI", "site", q.Site, "err", err)
		d.tellQueuedFailed(ctx, actor, q, err)
	}
	d.dropWebappQueued(q.ID)
}

// tellQueuedFailed tells the caller of a queued ask that it failed, so it is not left waiting.
func (d *Daemon) tellQueuedFailed(ctx context.Context, actor *v1.Actor, q store.QueuedAsk, err error) {
	caller, gerr := d.store.Read(ctx).GetAgent(actor.GetId())
	if gerr != nil || caller == nil {
		return // a user's ask: its answer is the response it got, and the log holds the reason
	}
	d.tellQueued(ctx, caller, fmt.Sprintf("the question queued for %s did not run: %v. Ask it again.", q.Label, err), nil)
}

// dropWebappQueued removes a queued ask's row.
func (d *Daemon) dropWebappQueued(id string) {
	ctx, cancel := d.stopCtx()
	defer cancel()
	if err := d.store.Write(ctx, meshActor, "", func(tx *store.Tx) error { return tx.DeleteQueuedAsk(id) }); err != nil {
		d.log.Warn("dropping a queued web app ask", "id", id, "err", err)
	}
}

// resumeQueuedAsks gives every ask still queued from before this start to a CLI, as an expired wait does: a queue does not
// outlive the daemon that held it. A row stays if its CLI cannot be started.
func (d *Daemon) resumeQueuedAsks(ctx context.Context) {
	qs, err := d.store.Read(ctx).WebappQueued()
	if err != nil {
		d.log.Warn("reading the queued web app asks", "err", err)
		return
	}
	for _, q := range qs {
		m := &v1.AskRequest{}
		actor := &v1.Actor{}
		if proto.Unmarshal(q.Request, m) != nil || proto.Unmarshal(q.Actor, actor) != nil {
			d.dropWebappQueued(q.ID)
			continue
		}
		actx := auth.WithActor(ctx, actor)
		if !d.goBG(func() { d.webappCLIFallback(actx, m, q, actor) }) {
			d.log.Warn("a queued web app ask waits for a later start: the daemon is closing", "site", q.Site)
		}
	}
}

// queuedResponse is what a caller gets for an ask queued for a site's courier slot.
func queuedResponse(w *webappRecipe, limit time.Duration) *connect.Response[v1.AskResponse] {
	return connect.NewResponse(&v1.AskResponse{Notes: []string{fmt.Sprintf(
		"queued for %s: no room for its courier now (the agent cap, the memory floor or its own cap); it starts when room frees, up to %s, then a CLI takes it",
		w.Label, limit.Round(time.Second))}})
}
