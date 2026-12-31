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
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// Promised word (migration 0076): one agent waits on another's word the daemon cannot see by itself. Either side
// records it; the daemon rings the one who owes when word is due, tells the waiter of news, slips and lapses, and
// ends it on a kept or dropped word, or after 7 days without news. A promise is talk, never a command: text from
// another run is quoted as that agent's words and starts no task.

const (
	promiseMaxOpen = 20                 // open promises per agent
	promiseLapse   = 7 * 24 * time.Hour // no news for this long ends it as lapsed
	promiseMaxGap  = 24 * time.Hour     // the no-word gap doubles to this at most
)

// AddPromise records promised word between two agents. `--from` names the one who owes (the caller waits),
// `--to` names the one who waits (the caller owes).
func (d *Daemon) AddPromise(ctx context.Context, req *connect.Request[v1.AddPromiseRequest]) (*connect.Response[v1.AddPromiseResponse], error) {
	actor := auth.ActorFrom(ctx)
	m := req.Msg
	if strings.TrimSpace(m.From) != "" && strings.TrimSpace(m.To) != "" {
		return nil, invalid("give --from or --to, not both: --from names who owes, --to names who waits")
	}
	if strings.TrimSpace(m.From) == "" && strings.TrimSpace(m.To) == "" {
		return nil, invalid("name the other agent with --from (who owes) or --to (who waits)")
	}
	body := strings.TrimSpace(m.Body)
	if body == "" {
		return nil, invalid("no word given (--body): what exactly ends the wait")
	}
	if len(body) > crossRunBodyMax {
		return nil, invalid("a promise is at most %d KiB", crossRunBodyMax>>10)
	}
	then := strings.TrimSpace(m.Then)
	if then == "" {
		return nil, invalid("say what the waiter does then (--then)")
	}
	if m.EndsOnMerge && strings.TrimSpace(m.PrUrl) == "" {
		return nil, invalid("--ends-on-merge needs --on-pr")
	}
	now := d.now()
	var by time.Time
	if strings.TrimSpace(m.By) != "" {
		var err error
		by, err = parsePromiseBy(m.By, now)
		if err != nil {
			return nil, err
		}
	}
	r := d.store.Read(ctx)
	self, other, err := d.promiseParties(r, actor, m.From, m.To)
	if err != nil {
		return nil, err
	}
	if other.RemoteId != "" || self.RemoteId != "" {
		return nil, denied("a promise to an agent on another paired host is refused: the record would have to live on both hosts")
	}
	if cross, _, err := d.checkSendScope(r, self, other, &v1.SendMessageRequest{To: other.Name}); err != nil {
		return nil, err
	} else if cross {
		if err := d.takeCrossRunSlot(self.Id, now); err != nil {
			return nil, err
		}
	}
	out := &v1.AddPromiseResponse{}
	var ringID string
	_, err = d.write(ctx, m.Meta, agentmeshv1connect.MeshServiceAddPromiseProcedure, out, func(t *store.Tx) error {
		// Same two agents, already open: one record, not two that both ring.
		open, err := t.OpenPromises()
		if err != nil {
			return err
		}
		for _, p := range open {
			if (p.PromiserId == self.Id && p.WaiterId == other.Id) || (p.PromiserId == other.Id && p.WaiterId == self.Id) {
				out.ExistingId = p.Id
				out.Promise = p
				return nil
			}
		}
		selfOpen, err := t.OpenPromisesFor(self.Id)
		if err != nil {
			return err
		}
		otherOpen, err := t.OpenPromisesFor(other.Id)
		if err != nil {
			return err
		}
		if len(selfOpen) >= promiseMaxOpen || len(otherOpen) >= promiseMaxOpen {
			return invalid("an agent may have at most %d open promises", promiseMaxOpen)
		}
		p := &v1.Promise{
			Id: ids.New("p", 10), Body: body, Then: then, PrUrl: strings.TrimSpace(m.PrUrl), EndsOnMerge: m.EndsOnMerge,
			CreatedAt: tsOf(t.Now()), UpdatedAt: tsOf(t.Now()), RecordedBy: actor.Id,
		}
		if by.IsZero() {
			if secs, ok := d.settingNumber(t.Reader, "promises.remind"); ok && secs > 0 {
				p.By = tsOf(t.Now().Add(time.Duration(secs * float64(time.Second))))
			}
		} else {
			p.By = tsOf(by)
		}
		if strings.TrimSpace(m.From) != "" {
			// Caller waits; the named agent owes.
			p.WaiterId, p.WaiterName, p.WaiterRunId = self.Id, self.Name, self.RunId
			p.PromiserId, p.PromiserName, p.PromiserRunId = other.Id, other.Name, other.RunId
		} else {
			p.PromiserId, p.PromiserName, p.PromiserRunId = self.Id, self.Name, self.RunId
			p.WaiterId, p.WaiterName, p.WaiterRunId = other.Id, other.Name, other.RunId
		}
		if err := t.PutPromise(p); err != nil {
			return err
		}
		out.Promise = p
		// The other side is rung once, so a promise nobody made does not stand.
		msg, err := tellTx(t, other, promiseRecordedLine(p, self))
		if err != nil {
			return err
		}
		ringID = msg.ToId
		return nil
	})
	if err != nil {
		return nil, err
	}
	if ringID != "" {
		d.deliverSoon(ringID)
	}
	return connect.NewResponse(out), nil
}

func parsePromiseBy(s string, now time.Time) (time.Time, error) {
	s = strings.TrimSpace(s)
	if dur, err := time.ParseDuration(s); err == nil {
		if dur <= 0 {
			return time.Time{}, invalid("--by %s is not in the future: give a positive duration such as 6h, or a time", strconvQuote(s))
		}
		return now.Add(dur), nil
	}
	at, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, invalid("--by %s is neither a duration (6h) nor an RFC 3339 time", strconvQuote(s))
	}
	if !at.After(now) {
		return time.Time{}, invalid("--by %s is not in the future", strconvQuote(s))
	}
	return at, nil
}

func strconvQuote(s string) string { return `"` + s + `"` }

// promiseParties resolves the caller and the named other agent. A device names both sides through `from`/`to`
// only when it is recording for an agent it acts for; devices instead record with the other side as the caller
// via their own agent row, so a device without an agent row is refused here.
func (d *Daemon) promiseParties(r store.Reader, actor *v1.Actor, from, to string) (self, other *v1.Agent, err error) {
	if !IsAgent(actor.Class) {
		return nil, nil, invalid("a promise is between agents: an agent records it with --from or --to")
	}
	self, err = d.getAgent(r, actor.Id)
	if err != nil {
		return nil, nil, err
	}
	ref := from
	if ref == "" {
		ref = to
	}
	other, err = d.resolveSendTarget(r, actor, ref)
	if err != nil {
		return nil, nil, err
	}
	if other.Id == self.Id {
		return nil, nil, invalid("a promise is between two agents, not one")
	}
	return self, other, nil
}

func promiseRecordedLine(p *v1.Promise, recorder *v1.Agent) string {
	if p.PromiserId == recorder.Id {
		return fmt.Sprintf("[mesh promise] %s recorded that you owe them word: %s. Due %s. Tell them with `mesh promise-update --id %s --body …` "+
			"or drop it with `--dropped` if you did not promise it.", p.WaiterName, firstLineOf(p.Body, 140), promiseDueText(p), p.Id)
	}
	return fmt.Sprintf("[mesh promise] %s recorded that they owe you word: %s. Due %s. They tell you with `mesh promise-update --id %s`. "+
		"When it comes, do: %s", p.PromiserName, firstLineOf(p.Body, 140), promiseDueText(p), p.Id, firstLineOf(p.Then, 140))
}

func promiseDueText(p *v1.Promise) string {
	if p.By != nil {
		return p.By.AsTime().Format(time.RFC3339)
	}
	return "when they can"
}

// UpdatePromise gives news on a promise, slips it, or ends it kept or dropped.
func (d *Daemon) UpdatePromise(ctx context.Context, req *connect.Request[v1.UpdatePromiseRequest]) (*connect.Response[v1.UpdatePromiseResponse], error) {
	actor := auth.ActorFrom(ctx)
	m := req.Msg
	if strings.TrimSpace(m.Id) == "" {
		return nil, invalid("name the promise (--id)")
	}
	if m.Kept && m.Dropped {
		return nil, invalid("give --kept or --dropped, not both")
	}
	if strings.TrimSpace(m.Body) == "" && strings.TrimSpace(m.What) == "" && strings.TrimSpace(m.By) == "" && !m.Kept && !m.Dropped {
		return nil, invalid("give news (--body), a new due time (--by), a new condition (--what), or --kept/--dropped")
	}
	if len(m.Body) > crossRunBodyMax {
		return nil, invalid("a promise update is at most %d KiB", crossRunBodyMax>>10)
	}
	now := d.now()
	var by time.Time
	if strings.TrimSpace(m.By) != "" {
		var err error
		by, err = parsePromiseBy(m.By, now)
		if err != nil {
			return nil, err
		}
	}
	r := d.store.Read(ctx)
	p, err := r.GetPromise(m.Id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, notFound("no promise %q (`mesh promises`)", m.Id)
	}
	if err != nil {
		return nil, err
	}
	if p.Outcome != "" {
		return nil, failedPrecondition("promise %s already ended (%s)", p.Id, p.Outcome)
	}
	if !promiseMayTouch(r, actor, p) {
		return nil, denied("only the two sides, their leads, or a device may change a promise")
	}
	out := &v1.UpdatePromiseResponse{}
	var ringID string
	_, err = d.write(ctx, m.Meta, agentmeshv1connect.MeshServiceUpdatePromiseProcedure, out, func(t *store.Tx) error {
		cur, err := t.GetPromise(m.Id)
		if err != nil {
			return err
		}
		if cur.Outcome != "" {
			return failedPrecondition("promise %s already ended (%s)", cur.Id, cur.Outcome)
		}
		now := t.Now()
		cur.UpdatedAt = tsOf(now)
		if strings.TrimSpace(m.What) != "" {
			cur.Body = strings.TrimSpace(m.What)
		}
		if !by.IsZero() {
			cur.By = tsOf(by)
		}
		if strings.TrimSpace(m.Body) != "" {
			cur.LastNews = strings.TrimSpace(m.Body)
			cur.LastNewsAt = tsOf(now)
			cur.PromiserRings, cur.WaiterRings = 0, 0 // any news resets the rings
		}
		if m.Kept || m.Dropped {
			if m.Dropped {
				cur.Outcome = "dropped"
			} else {
				cur.Outcome = "kept"
			}
		}
		if err := t.PutPromise(cur); err != nil {
			return err
		}
		out.Promise = cur
		// The other side hears news, kept or dropped; news from the promiser repeats the waiter's own `then`.
		// A kept or dropped word from the promiser goes as an answer, which reaches a busy waiter.
		type recipient struct {
			party *v1.Agent
			typ   v1.MessageType
		}
		var recipients []recipient
		switch {
		case actor != nil && actor.Id == cur.PromiserId:
			if waiter := d.promiseParty(t.Reader, cur, false); waiter != nil {
				typ := v1.MessageType_MESSAGE_TYPE_INFO
				if cur.Outcome == "kept" || cur.Outcome == "dropped" {
					typ = v1.MessageType_MESSAGE_TYPE_ANSWER
				}
				recipients = append(recipients, recipient{waiter, typ})
			}
		case actor != nil && actor.Id == cur.WaiterId:
			if promiser := d.promiseParty(t.Reader, cur, true); promiser != nil {
				recipients = append(recipients, recipient{promiser, v1.MessageType_MESSAGE_TYPE_INFO})
			}
		default: // a lead or a device, on behalf of a side: both hear it
			if waiter := d.promiseParty(t.Reader, cur, false); waiter != nil {
				recipients = append(recipients, recipient{waiter, v1.MessageType_MESSAGE_TYPE_INFO})
			}
			if promiser := d.promiseParty(t.Reader, cur, true); promiser != nil {
				recipients = append(recipients, recipient{promiser, v1.MessageType_MESSAGE_TYPE_INFO})
			}
		}
		for _, rc := range recipients {
			line := fmt.Sprintf("[mesh promise] news on promise %s from %s: %s. Do: %s", cur.Id, cur.PromiserName, firstLineOf(cur.LastNews, 200), firstLineOf(cur.Then, 140))
			if cur.Outcome == "kept" {
				line = fmt.Sprintf("[mesh promise] promise %s kept by %s: %s. Do: %s", cur.Id, cur.PromiserName, firstLineOf(cur.LastNews, 200), firstLineOf(cur.Then, 140))
			} else if cur.Outcome == "dropped" {
				line = fmt.Sprintf("[mesh promise] promise %s dropped by %s: %s", cur.Id, cur.PromiserName, firstLineOf(cur.LastNews, 200))
			}
			if rc.typ == v1.MessageType_MESSAGE_TYPE_ANSWER {
				if _, err := storeMessage(t, rc.party, rc.typ, line); err != nil {
					return err
				}
			} else if _, err := tellTx(t, rc.party, line); err != nil {
				return err
			}
			if ringID == "" {
				ringID = rc.party.Id
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if ringID != "" {
		d.deliverSoon(ringID)
	}
	return connect.NewResponse(out), nil
}

func promiseMayTouch(r store.Reader, actor *v1.Actor, p *v1.Promise) bool {
	if actor == nil {
		return false
	}
	if !IsAgent(actor.Class) {
		return true // a device
	}
	if actor.Id == p.PromiserId || actor.Id == p.WaiterId {
		return true
	}
	// A side's run lead.
	for _, runID := range []string{p.PromiserRunId, p.WaiterRunId} {
		if run, err := r.GetRun(runID); err == nil && run.LeadId == actor.Id {
			return true
		}
	}
	return false
}

// ListPromises lists an agent's promises in both directions.
func (d *Daemon) ListPromises(ctx context.Context, req *connect.Request[v1.ListPromisesRequest]) (*connect.Response[v1.ListPromisesResponse], error) {
	actor := auth.ActorFrom(ctx)
	r := d.store.Read(ctx)
	if !IsAgent(actor.Class) {
		// A device: an agent when named, every open promise when not.
		if strings.TrimSpace(req.Msg.Agent) == "" {
			ps, err := r.OpenPromises()
			if err != nil {
				return nil, err
			}
			return connect.NewResponse(&v1.ListPromisesResponse{Promises: ps}), nil
		}
		a, err := d.resolveSendTarget(r, actor, req.Msg.Agent)
		if err != nil {
			return nil, err
		}
		ps, err := r.PromisesFor(a.Id)
		if err != nil {
			return nil, err
		}
		return connect.NewResponse(&v1.ListPromisesResponse{Promises: ps}), nil
	}
	self, err := d.getAgent(r, actor.Id)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(req.Msg.Agent) != "" {
		a, err := d.resolveSendTarget(r, actor, req.Msg.Agent)
		if err != nil {
			return nil, err
		}
		if a.Id != self.Id && !promiseMayTouch(r, actor, &v1.Promise{PromiserId: a.Id, WaiterId: self.Id, PromiserRunId: a.RunId, WaiterRunId: self.RunId}) {
			// Only one's own promises, or a promise involving oneself.
			ps, err := r.OpenPromisesFor(self.Id)
			if err != nil {
				return nil, err
			}
			return connect.NewResponse(&v1.ListPromisesResponse{Promises: ps}), nil
		}
		ps, err := r.PromisesFor(a.Id)
		if err != nil {
			return nil, err
		}
		return connect.NewResponse(&v1.ListPromisesResponse{Promises: ps}), nil
	}
	ps, err := r.PromisesFor(self.Id)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&v1.ListPromisesResponse{Promises: ps}), nil
}

// promiseParty resolves who holds a side now: a root through its run's current lead, a worker through its
// successor, else its lead. Returns the agent to tell, or nil when the run is closed and nobody holds it.
func (d *Daemon) promiseParty(r store.Reader, p *v1.Promise, promiser bool) *v1.Agent {
	id, runID := p.WaiterId, p.WaiterRunId
	if promiser {
		id, runID = p.PromiserId, p.PromiserRunId
	}
	a, err := r.GetAgent(id)
	if err == nil && a != nil {
		if !stopped(a) {
			return a
		}
		if a.ExecutorId != "" {
			if succ, err := r.GetAgent(a.ExecutorId); err == nil && succ != nil && !stopped(succ) {
				return succ
			}
		}
		if lead, err := d.runRoot(r, runID); err == nil && lead != nil {
			return lead
		}
		return a
	}
	if lead, err := d.runRoot(r, runID); err == nil && lead != nil {
		return lead
	}
	return nil
}

func promiseDue(p *v1.Promise, now time.Time) time.Time {
	if p.By != nil {
		return p.By.AsTime()
	}
	if p.CreatedAt != nil {
		return p.CreatedAt.AsTime()
	}
	return now
}

// promiseDuePass rings the one who owes when word is due, and after `promises.grace` tells the waiter there is
// no word yet. The gap doubles to 24 hours; any news resets the counts. No second ring while the last is unread.
func (d *Daemon) promiseDuePass(ctx context.Context) {
	r := d.store.Read(ctx)
	remindSecs, _ := d.settingNumber(r, "promises.remind")
	graceSecs, _ := d.settingNumber(r, "promises.grace")
	ps, err := r.OpenPromises()
	if err != nil {
		return
	}
	now := d.now()
	for _, p := range ps {
		if ctx.Err() != nil {
			return
		}
		d.promiseDueOne(ctx, p, now, remindSecs, graceSecs)
	}
}

// promiseRingAt is when the next ring to a side is due: the promiser's first ring is at `due`, the waiter's
// first after `grace`; each later gap doubles from `grace`, capped at promiseMaxGap.
func promiseRingAt(due time.Time, grace time.Duration, rings int32, waiter bool) time.Time {
	if rings == 0 {
		if waiter {
			return due.Add(grace)
		}
		return due
	}
	at := due
	if waiter {
		at = due.Add(grace)
	}
	interval := grace
	if waiter {
		interval *= 2 // the waiter's first gap (due to first ring) was grace; later gaps double from there
	}
	for i := int32(0); i < rings; i++ {
		if interval > promiseMaxGap {
			interval = promiseMaxGap
		}
		at = at.Add(interval)
		interval *= 2
	}
	return at
}

// hasUnreadPromiseRing reports whether the agent still has an unread daemon ring about a promise.
func hasUnreadPromiseRing(r store.Reader, agentID string) bool {
	msgs, err := r.Inbox(agentID, false)
	if err != nil {
		return false
	}
	for _, m := range msgs {
		if strings.HasPrefix(m.Body, "[mesh promise]") {
			return true
		}
	}
	return false
}

func (d *Daemon) promiseDueOne(ctx context.Context, p *v1.Promise, now time.Time, remindSecs, graceSecs float64) {
	// Lapse after 7 days without news, whatever the due time says.
	last := now
	if p.CreatedAt != nil {
		last = p.CreatedAt.AsTime()
	}
	if p.LastNewsAt != nil {
		last = p.LastNewsAt.AsTime()
	}
	if last.Add(promiseLapse).Before(now) {
		d.promiseEnd(ctx, p, "lapsed", "no news for 7 days")
		return
	}
	due := promiseDue(p, now)
	if p.By == nil {
		if remindSecs <= 0 || p.CreatedAt == nil {
			return // no due time and no default: nothing rings by time
		}
		due = p.CreatedAt.AsTime().Add(time.Duration(remindSecs * float64(time.Second)))
	}
	if now.Before(due) {
		return
	}
	var ringID string
	_ = d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		cur, err := tx.GetPromise(p.Id)
		if err != nil || cur.Outcome != "" {
			return nil
		}
		grace := time.Duration(graceSecs * float64(time.Second))
		// Ring the one who owes when due, then with the gap doubling; no second ring while the last is unread.
		if cur.PromiserRings == 0 || (grace > 0 && !now.Before(promiseRingAt(due, grace, cur.PromiserRings, false))) {
			if party := d.promiseParty(tx.Reader, cur, true); party != nil && !hasUnreadPromiseRing(tx.Reader, party.Id) {
				if _, err := tellTx(tx, party, fmt.Sprintf("[mesh promise] word due on promise %s: %s. "+
					"Tell %s with `mesh promise-update --id %s --body …`, or drop it with `--dropped`.",
					cur.Id, firstLineOf(cur.Body, 140), cur.WaiterName, cur.Id)); err != nil {
					return err
				}
				cur.PromiserRings++
				cur.LastRingAt = tsOf(now)
				ringID = party.Id
			}
		}
		// After grace, tell the waiter, with the gap doubling.
		if grace > 0 && !now.Before(promiseRingAt(due, grace, cur.WaiterRings, true)) {
			if party := d.promiseParty(tx.Reader, cur, false); party != nil && !hasUnreadPromiseRing(tx.Reader, party.Id) {
				state := ""
				if a, err := tx.GetAgent(cur.PromiserId); err == nil && a != nil {
					state = " (" + a.State.String() + ")"
				}
				news := "no news yet"
				if cur.LastNews != "" {
					news = cur.LastNews
				}
				if _, err := tellTx(tx, party, fmt.Sprintf("[mesh promise] no word yet on promise %s from %s%s. Last news: %s. Due %s.",
					cur.Id, cur.PromiserName, state, news, promiseDueText(cur))); err != nil {
					return err
				}
				cur.WaiterRings++
				cur.LastRingAt = tsOf(now)
				if ringID == "" {
					ringID = party.Id
				}
			}
		}
		return tx.PutPromise(cur)
	})
	if ringID != "" {
		d.deliverSoon(ringID)
	}
}

func (d *Daemon) promiseEnd(ctx context.Context, p *v1.Promise, outcome, why string) {
	var ringID string
	_ = d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		cur, err := tx.GetPromise(p.Id)
		if err != nil || cur.Outcome != "" {
			return nil
		}
		cur.Outcome = outcome
		cur.UpdatedAt = tsOf(d.now())
		if err := tx.PutPromise(cur); err != nil {
			return err
		}
		for _, promiser := range []bool{false, true} {
			if party := d.promiseParty(tx.Reader, cur, promiser); party != nil {
				if _, err := tellTx(tx, party, fmt.Sprintf("[mesh promise] promise %s ended as %s: %s. %s.",
					cur.Id, outcome, why, firstLineOf(cur.Then, 140))); err != nil {
					return err
				}
				if ringID == "" {
					ringID = party.Id
				}
			}
		}
		return nil
	})
	if ringID != "" {
		d.deliverSoon(ringID)
	}
}

// promisePRPass tells the waiter when a promise's PR merged or closed, and asks the one who owes for a time.
// With --ends-on-merge the merge is the word.
func (d *Daemon) promisePRPass(ctx context.Context) {
	r := d.store.Read(ctx)
	ps, err := r.OpenPromises()
	if err != nil {
		return
	}
	for _, p := range ps {
		if ctx.Err() != nil || strings.TrimSpace(p.PrUrl) == "" {
			continue
		}
		owner, err := r.GetAgent(p.WaiterId)
		if err != nil {
			owner, err = r.GetAgent(p.PromiserId)
			if err != nil {
				continue
			}
		}
		st, err := d.viewPR(ctx, owner, p.PrUrl)
		if err != nil || st.State == "" {
			continue
		}
		switch strings.ToUpper(st.State) {
		case "MERGED":
			if p.EndsOnMerge {
				d.promiseEnd(ctx, p, "kept", "the pull request merged")
			} else {
				d.promisePRTell(ctx, p, "merged")
			}
		case "CLOSED":
			d.promisePRTell(ctx, p, "closed")
		}
	}
}

func (d *Daemon) promisePRTell(ctx context.Context, p *v1.Promise, state string) {
	var ringID string
	_ = d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		cur, err := tx.GetPromise(p.Id)
		if err != nil || cur.Outcome != "" {
			return nil
		}
		if cur.LastNews == "pr:"+state {
			return nil // already told
		}
		cur.LastNews = "pr:" + state
		cur.LastNewsAt = tsOf(d.now())
		if err := tx.PutPromise(cur); err != nil {
			return err
		}
		if waiter := d.promiseParty(tx.Reader, cur, false); waiter != nil {
			if _, err := tellTx(tx, waiter, fmt.Sprintf("[mesh promise] the pull request on promise %s %s; what is still to come: %s. "+
				"Do: %s", cur.Id, state, firstLineOf(cur.Body, 140), firstLineOf(cur.Then, 140))); err != nil {
				return err
			}
			ringID = waiter.Id
		}
		if promiser := d.promiseParty(tx.Reader, cur, true); promiser != nil {
			if _, err := tellTx(tx, promiser, fmt.Sprintf("[mesh promise] the pull request on promise %s %s: give %s a time "+
				"with `mesh promise-update --id %s --body …`.", cur.Id, state, cur.WaiterName, cur.Id)); err != nil {
				return err
			}
			if ringID == "" {
				ringID = promiser.Id
			}
		}
		return nil
	})
	if ringID != "" {
		d.deliverSoon(ringID)
	}
}
