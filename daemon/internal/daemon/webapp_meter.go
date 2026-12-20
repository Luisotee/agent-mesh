package daemon

import (
	"context"
	"time"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

const (
	// webappDeepLabel is the label of a Deep Research courier's row (its kind is deep).
	webappDeepLabel = "Deep Research"
	// webappRedoneWithin is how soon after an answer the same caller's CLI ask counts as a redo (a heuristic).
	webappRedoneWithin = time.Hour
	// webappOutcomeWindow is the span the outcomes are counted over (the meter's week).
	webappOutcomeWindow = 7 * 24 * time.Hour
)

// recordWebappUse writes a courier's row at its start, for the site's meter.
func (d *Daemon) recordWebappUse(ctx context.Context, u store.WebappUse) {
	ctx = context.WithoutCancel(ctx)
	u.At = d.nowTime()
	if err := d.store.Write(ctx, nil, "", func(tx *store.Tx) error { return tx.PutWebappUse(u) }); err != nil {
		d.log.Warn("recording a web app courier", "agent", u.AgentID, "error", err)
	}
}

// markWebappReroute records on a courier's row why its question was re-run on a CLI.
func (d *Daemon) markWebappReroute(ctx context.Context, agentID, why string) {
	ctx = context.WithoutCancel(ctx)
	if err := d.store.Write(ctx, nil, "", func(tx *store.Tx) error { return tx.MarkWebappReroute(agentID, why) }); err != nil {
		d.log.Warn("recording a web app re-route", "agent", agentID, "error", err)
	}
}

// webappOutcomes is what became of a site's answers in the week: an answer is a courier's first `done`; a verdict is one
// its reviewer's ask recorded; a redo is the same caller's CLI ask within an hour of the answer (a heuristic). Meter
// windows are not counted here: the site's own meter is read (webapp_usage.go).
func (d *Daemon) webappOutcomes(r store.Reader, site string, now time.Time) *v1.WebappOutcomes {
	out := &v1.WebappOutcomes{}
	uses, err := r.WebappUses(site, now.Add(-webappOutcomeWindow))
	if err != nil || len(uses) == 0 {
		return out
	}
	for _, u := range uses {
		if u.Rerouted != "" {
			out.Rerouted++
		}
	}
	agents, err := r.AllAgents()
	if err != nil {
		return out
	}
	byID := map[string]*v1.Agent{}
	for _, a := range agents {
		byID[a.Id] = a
	}
	couriers := map[string]bool{}
	for _, u := range uses {
		couriers[u.AgentID] = true
	}
	// The answers: a courier whose last report is `done`, with the time of that report.
	msgsOf := map[string][]*v1.Message{}
	answers := map[string]*store.WebappUse{}
	answeredAt := map[string]time.Time{}
	for i := range uses {
		u := &uses[i]
		a := byID[u.AgentID]
		if a == nil {
			continue
		}
		msgs, ok := msgsOf[a.RunId]
		if !ok {
			msgs, _ = r.RunMessages(a.RunId, "", -1)
			msgsOf[a.RunId] = msgs
		}
		rep := firstDoneAfter(msgs, a, u.At)
		if rep == nil {
			continue
		}
		answers[u.AgentID] = u
		answeredAt[u.AgentID] = rep.CreatedAt.AsTime()
		out.Answers++
	}
	asks, err := r.AsksSince(now.Add(-webappOutcomeWindow))
	if err != nil {
		return out
	}
	redone := map[string]bool{}
	for _, ask := range asks {
		// A courier's own ask is not a CLI's: it is counted by the verdicts below, not as a redo.
		courierAsk := false
		for _, mem := range ask.Members {
			if couriers[mem.AgentId] {
				courierAsk = true
			}
		}
		for _, mem := range ask.Members {
			u := answers[mem.AgentId]
			if u == nil {
				continue
			}
			for _, v := range ask.Verdicts {
				if v.Reviewer == mem.Name {
					out.Verdicts++
					out.Blocking += v.Blocking
				}
			}
		}
		if courierAsk {
			continue
		}
		for id, u := range answers {
			at := answeredAt[id]
			if redone[id] || u.Rerouted != "" || u.CallerID != ask.CallerId {
				continue
			}
			if t := ask.CreatedAt.AsTime(); !t.Before(at) && t.Sub(at) <= webappRedoneWithin {
				redone[id] = true
				out.Redone++
			}
		}
	}
	return out
}

// firstDoneAfter is the courier's first `done` at or after since, from the run's messages: a later task or answer to
// the courier resets its last report, not its answer.
func firstDoneAfter(msgs []*v1.Message, a *v1.Agent, since time.Time) *v1.Message {
	for _, m := range msgs {
		if foreignMsg(m) || m.From.GetId() != a.Id || m.Type != v1.MessageType_MESSAGE_TYPE_DONE {
			continue
		}
		if m.CreatedAt.AsTime().Before(since) {
			continue
		}
		return m
	}
	return nil
}
