package daemon

import (
	"context"
	"path/filepath"
	"strings"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// noWebAppKey marks a context whose ask may not take a web app: the re-run of an ask whose courier failed.
type noWebAppKey struct{}

// withoutWebApp is ctx for an ask that must not go to a web app again.
func withoutWebApp(ctx context.Context) context.Context {
	return context.WithValue(ctx, noWebAppKey{}, true)
}

// noWebApp reports whether ctx forbids a web app for its ask.
func noWebApp(ctx context.Context) bool {
	v, _ := ctx.Value(noWebAppKey{}).(bool)
	return v
}

// needsLocalAccess is the marker a courier's answer carries, at the start of a line, when the question needs this
// machine: the recipe's instruction asks for it, and the courier's own done carries it back.
const needsLocalAccess = "NEEDS LOCAL ACCESS:"

// importFailed is the marker a slot's courier sends as its whole answer when its Import Code of the pull request's branch
// failed: the slot then goes to the next ranked candidate (replaceStuckReviewers).
const importFailed = "IMPORT FAILED:"

// importFailedLine is the line of a round's member whose courier reported it.
const importFailedLine = "could not import the pull request's branch in the app"

// materialCut marks a web review member whose prompt had to leave code out (files over the cap, or the repository kept
// from the app): its answer is not a full review, and the router replaces it (replaceStuckReviewers).
const materialCut = "material cut:"

// answerNeedsLocal is whether a courier's done body opens a line with the marker (page text quoting it does not count
// when it sits mid-line).
func answerNeedsLocal(body string) bool { return answerHasMarker(body, needsLocalAccess) }

// answerHasMarker is whether a body opens a line with the marker.
func answerHasMarker(body, marker string) bool {
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), marker) {
			return true
		}
	}
	return false
}

// courierImportFailed is whether a slot's courier reports its Import Code failed (its last report is `IMPORT FAILED:`).
func courierImportFailed(r store.Reader, a *v1.Agent) bool {
	report, err := lastReport(r, a)
	if err != nil || report == nil {
		return false
	}
	return report.Type == v1.MessageType_MESSAGE_TYPE_DONE && answerHasMarker(report.Body, importFailed)
}

// markRouted records a courier this daemon started for a routed research ask: only those are re-run (an explicit
// second opinion or a file-tool ask is the caller's own, and a courier from before this daemon's start is not re-run).
func (d *Daemon) markRouted(id string) {
	d.rerunMu.Lock()
	defer d.rerunMu.Unlock()
	if d.routedCours == nil {
		d.routedCours = map[string]bool{}
	}
	d.routedCours[id] = true
}

// routedCourier is whether a courier is one of this daemon's routed research couriers.
func (d *Daemon) routedCourier(id string) bool {
	d.rerunMu.Lock()
	defer d.rerunMu.Unlock()
	return d.routedCours[id]
}

// limitWhy is courierFailure's reason for a courier at its usage limit.
const limitWhy = "at its usage limit"

// courierFailure says why a courier's answer is not usable: it failed, it exited with no answer, or its answer says the
// question needs this machine. "" when its answer stands (or it is still at work, or it is not a courier).
func courierFailure(r store.Reader, a *v1.Agent) string {
	if !isCourier(a) {
		return ""
	}
	report, err := lastReport(r, a)
	if err == nil && report != nil {
		switch report.Type {
		case v1.MessageType_MESSAGE_TYPE_FAILED:
			return "failed: " + firstLine(report.Body)
		case v1.MessageType_MESSAGE_TYPE_DONE:
			if answerNeedsLocal(report.Body) {
				return "the app said the question needs this machine"
			}
			return ""
		}
	}
	// A courier at its CLI's usage limit is replaced, not waited for (limit_replace.go): the caller takes the
	// replacement's answer instead, once.
	if courierAtLimit(a) {
		return limitWhy
	}
	if a.State == v1.AgentState_AGENT_STATE_EXITED || a.State == v1.AgentState_AGENT_STATE_ERROR {
		return "exited with no answer"
	}
	return ""
}

// rerunFailedCouriers is the periodic pass beside the review passes: a courier whose answer failed, never came, or said
// the question needs this machine has its ask run again on the CLIs (the app is not a candidate for the re-run), once.
// The caller gets the re-run's answer in the ask it already made; nothing is sent twice for the same courier.
func (d *Daemon) rerunFailedCouriers(ctx context.Context) {
	r := d.store.Read(ctx)
	all, err := r.AllAgents()
	if err != nil {
		return
	}
	for _, a := range all {
		// A courier this daemon routed, or a replacement in a chain (which survives a restart: its meta says so).
		if !d.routedCourier(a.Id) && limitChainOrigin(r, a) == a.Id {
			continue
		}
		why := courierFailure(r, a)
		if why == "" {
			continue
		}
		if courierIsFollowup(r, a) {
			// A follow-up in an existing chat is never re-run on a CLI (it would not have the chat) and
			// never replaced by a fresh courier: a failed one is the caller's to ask again, and one at its
			// CLI's usage limit waits and resumes in its own conversation, as an asker's follow-up does.
			continue
		}
		if d.courierRerun(r, a) {
			// Replaced already: a limit it is still at is retired, so it cannot resume and answer a second time.
			if why == limitWhy {
				if err := d.retireReplaced(ctx, a.Id, "replaced by a courier of the same app: its usage limit"); err != nil {
					d.log.Warn("retiring a replaced courier", "courier", a.Name, "err", err)
				}
			}
			continue
		}
		if why == limitWhy && !d.limitOutlasts(r, a, d.askTimeoutOf(r)) {
			continue // the limit ends within the wait: its own reopen takes it
		}
		if !d.rerunTry(a.Id) {
			continue // tried once in this daemon's life
		}
		ask := courierAskOfChain(r, a)
		if ask == nil {
			continue
		}
		caller, err := d.getAgent(r, ask.CallerId)
		if err != nil || stopped(caller) || caller.State == v1.AgentState_AGENT_STATE_ERROR {
			continue // its answer would reach nobody
		}
		if why == limitWhy && limitChainFull(r, a) {
			d.capLimitedChain(ctx, r, a)
			continue
		}
		if why == limitWhy {
			started, fallback := d.replaceLimitedCourier(ctx, r, a, caller, ask)
			if started {
				if err := d.retireReplaced(ctx, a.Id, "replaced by a courier of the same app: its usage limit"); err != nil {
					d.log.Warn("retiring a replaced courier", "courier", a.Name, "err", err)
				}
				continue
			}
			if !fallback {
				continue // a start that failed is retried on a later pass, not sent to a CLI now
			}
		}
		actor := askerActor(caller, ask)
		actx := auth.WithActor(withoutWebApp(ctx), actor)
		m := &v1.AskRequest{Repo: ask.Repo, Slug: rerunSlug(a)}
		res, err := d.askFresh(actx, m, ask.Body, true)
		if err != nil {
			d.rerunUntry(a.Id)
			d.log.Warn("re-running a web app question on a CLI", "courier", a.Name, "why", why, "err", err)
			continue
		}
		if why == limitWhy {
			if len(res.Msg.Agents) > 0 {
				if err := d.store.Write(ctx, meshActor, "", func(tx *store.Tx) error {
					return recordReplacement(tx, r, a, res.Msg.Agents[0].Id)
				}); err != nil {
					d.log.Warn("recording a courier's replacement", "courier", a.Name, "err", err)
				}
			}
			if err := d.retireReplaced(ctx, a.Id, "replaced by a CLI researcher: its usage limit"); err != nil {
				d.log.Warn("retiring a replaced courier", "courier", a.Name, "err", err)
			}
		}
		d.log.Info("web app question re-run on a CLI", "courier", a.Name, "why", why, "agents", len(res.Msg.Agents))
		d.markWebappReroute(ctx, a.Id, why)
	}
}

// courierAskOf is the newest ask a courier answers: the one whose first member it is, latest first (RunAsks
// orders by creation), so a courier asked more than once — a follow-up after its first question — is judged
// on its current question, not its first.
func courierAskOf(r store.Reader, a *v1.Agent) *v1.Ask {
	asks, err := r.RunAsks(a.RunId)
	if err != nil {
		return nil
	}
	var found *v1.Ask
	for _, k := range asks {
		if len(k.Members) > 0 && k.Members[0].AgentId == a.Id {
			found = k
		}
	}
	return found
}

// rerunSlug is the slug of a courier's re-run: short (a slug is 40 characters at most) and fixed for the courier.
func rerunSlug(a *v1.Agent) string {
	return "rerun-" + strings.ToLower(a.Id)
}

// rerunTry records one attempt at a courier's re-run and reports whether this is the first: a re-run that fails is not
// tried again on the next pass.
func (d *Daemon) rerunTry(courierID string) bool {
	d.rerunMu.Lock()
	defer d.rerunMu.Unlock()
	if d.rerunTried == nil {
		d.rerunTried = map[string]bool{}
	}
	if d.rerunTried[courierID] {
		return false
	}
	d.rerunTried[courierID] = true
	return true
}

// rerunUntry forgets a try whose replacement could not start (no CLI usable now): the next pass tries again, so a limited
// agent moves once a CLI has quota, not at the first pass that found none.
func (d *Daemon) rerunUntry(courierID string) {
	d.rerunMu.Lock()
	defer d.rerunMu.Unlock()
	delete(d.rerunTried, courierID)
}

// courierRerun is whether a courier's question was already re-run in its run: an agent named for the re-run exists.
func (d *Daemon) courierRerun(r store.Reader, a *v1.Agent) bool {
	if _, err := r.Meta(courierReplacedKey(a.Id)); err == nil {
		return true
	}
	base := filepath.Base(a.Repo)
	prefix := base + "-" + rerunSlug(a)
	all, err := r.AllAgents()
	if err != nil {
		return true // cannot tell: do not re-run
	}
	for _, o := range all {
		if o.RunId == a.RunId && strings.HasPrefix(o.Name, prefix) {
			return true
		}
	}
	return false
}
