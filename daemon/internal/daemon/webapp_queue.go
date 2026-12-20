package daemon

import (
	"context"
	"fmt"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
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
	q := store.QueuedAsk{ID: fmt.Sprintf("%s-%d", w.Name, d.now().UnixNano()), Site: w.Name, Label: w.Label, Body: body, CBody: cbody,
		Top: top, Job: pk.Job, Research: research, Request: reqBytes, Actor: actBytes, Deadline: deadline}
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
		select {
		case <-ctx.Done():
			return // the daemon stops: the row stays, and the next start gives it to a CLI
		case <-time.After(webappSlotPoll):
		}
		if d.webappCapFull(d.store.Read(ctx), w) {
			continue
		}
		_, err := d.webappStartQueued(ctx, actor, m, q.Top, w, pk, q.CBody)
		if connect.CodeOf(err) == connect.CodeResourceExhausted {
			continue // no room yet: the agent cap or the memory floor
		}
		d.dropWebappQueued(q.ID)
		if err == nil {
			return
		}
		d.webappCLIFallback(ctx, m, q.Body, q.Label, q.Research)
		return
	}
	d.dropWebappQueued(q.ID)
	d.webappCLIFallback(ctx, m, q.Body, q.Label, q.Research)
}

// webappStartQueued starts a courier for a queued ask (a routed research ask gets the Search tool, as at queue time).
func (d *Daemon) webappStartQueued(ctx context.Context, actor *v1.Actor, m *v1.AskRequest, top string, w *webappRecipe, pk webappPickReq, cbody string) (*connect.Response[v1.AskResponse], error) {
	if pk.Job == "research" {
		if u, _ := d.webappToolFor(ctx, d.store.Read(ctx), w, top, toolSearch); u != nil {
			pk.Tool = u
		}
	}
	res, err := d.courierAsk(ctx, actor, m, cbody, top, w, false, pk, "")
	if err != nil {
		d.log.Warn("starting a queued web app courier", "site", w.Name, "err", err)
	}
	return res, err
}

// webappCLIFallback takes a queued question on a CLI when no slot came in time, or the daemon restarted with it queued.
func (d *Daemon) webappCLIFallback(ctx context.Context, m *v1.AskRequest, body, label string, research bool) {
	m2 := proto.Clone(m).(*v1.AskRequest)
	m2.Webapp = ""
	if _, err := d.askFresh(withoutWebApp(ctx), m2, body, research); err != nil {
		d.log.Warn("a queued web app ask fell back to a CLI", "site", label, "err", err)
	}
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
// outlive the daemon that held it.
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
		d.dropWebappQueued(q.ID)
		actx := auth.WithActor(ctx, actor)
		d.goBG(func() { d.webappCLIFallback(actx, m, q.Body, q.Label, q.Research) })
	}
}

// queuedResponse is what a caller gets for an ask queued for a site's courier slot.
func queuedResponse(w *webappRecipe, limit time.Duration) *connect.Response[v1.AskResponse] {
	return connect.NewResponse(&v1.AskResponse{Notes: []string{fmt.Sprintf(
		"queued for %s: its couriers are all out; the question starts on its next free slot (up to %d minutes), then a CLI takes it if none frees",
		w.Label, int(limit/time.Minute))}})
}
