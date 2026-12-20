package daemon

import (
	"context"
	"fmt"
	"time"

	"connectrpc.com/connect"
	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/routing"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
	"google.golang.org/protobuf/proto"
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

// webappQueue holds a routed ask for a full site: the caller is told it is queued, and a background wait starts the
// courier when a slot frees (or a CLI takes the question when the wait ends first). It reports false when the daemon is
// closing, so the caller falls to a CLI now.
func (d *Daemon) webappQueue(actor *v1.Actor, m *v1.AskRequest, body, top string, w *webappRecipe, pk webappPickReq, cbody string, research bool, limit time.Duration) bool {
	deadline := d.now().Add(limit)
	return d.goBG(func() {
		ctx, cancel := d.stopCtx()
		defer cancel()
		ctx = auth.WithActor(ctx, actor)
		for d.now().Before(deadline) {
			if ctx.Err() != nil {
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(webappSlotPoll):
			}
			if !d.webappCapFull(d.store.Read(ctx), w) {
				d.webappStartQueued(ctx, actor, m, top, w, pk, cbody)
				return
			}
		}
		d.webappCLIFallback(ctx, m, body, w, research)
	})
}

// webappStartQueued starts a queued ask's courier; a courier that cannot start takes the question on a CLI.
func (d *Daemon) webappStartQueued(ctx context.Context, actor *v1.Actor, m *v1.AskRequest, top string, w *webappRecipe, pk webappPickReq, cbody string) {
	res, err := d.courierAsk(ctx, actor, m, cbody, top, w, false, pk, "")
	if err != nil || res == nil {
		d.log.Warn("starting a queued web app courier", "site", w.Name, "err", err)
		d.webappCLIFallback(ctx, m, cbody, w, true)
	}
}

// webappCLIFallback takes a queued question on a CLI when no slot came in time, saying why in the ask's notes.
func (d *Daemon) webappCLIFallback(ctx context.Context, m *v1.AskRequest, body string, w *webappRecipe, research bool) {
	m2 := proto.Clone(m).(*v1.AskRequest)
	m2.Webapp = ""
	if _, err := d.askFresh(withoutWebApp(ctx), m2, body, research); err != nil {
		d.log.Warn("a queued web app ask fell back to a CLI", "site", w.Name, "err", err)
	}
}

// queuedResponse is what a caller gets for an ask queued for a site's courier slot.
func queuedResponse(w *webappRecipe, limit time.Duration) *connect.Response[v1.AskResponse] {
	return connect.NewResponse(&v1.AskResponse{Notes: []string{fmt.Sprintf(
		"queued for %s: its couriers are all out; the question starts on its next free slot (up to %d minutes), then a CLI takes it if none frees",
		w.Label, int(limit/time.Minute))}})
}
