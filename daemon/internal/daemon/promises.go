package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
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
	if len(then) > crossRunBodyMax {
		return nil, invalid("a promise's --then is at most %d KiB", crossRunBodyMax>>10)
	}
	// The waiter writes its own `then`; the one who owes (`--to`) may give one, but it is never repeated to
	// the waiter as something to do: it is the promiser's words, not the waiter's plan.
	if strings.TrimSpace(m.From) != "" && then == "" {
		return nil, invalid("say what you will do then (--then)")
	}
	onPR := strings.TrimSpace(m.OnPr)
	if onPR != "" {
		// The whole value must be the URL: a prefix match would let trailing junk (or a flag) ride along
		// into the daemon's own `gh pr view` call.
		if whole := prRepoRE.FindString(onPR); whole != onPR {
			return nil, invalid("--on-pr %q is not a GitHub pull request URL (https://github.com/<owner>/<repo>/pull/<number>)", onPR)
		}
	}
	if m.EndsOnMerge && onPR == "" {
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
	// Recording a promise is talk to the other agent, under that agent's own scope rule: judged as a
	// question (the talk shape a peer message may take), so cross-run and sibling promises follow the
	// same gates and count in the same peer cap as the notes that carry them.
	if cross, lateral, err := d.checkSendScope(r, self, other, &v1.SendMessageRequest{To: other.Name, Type: v1.MessageType_MESSAGE_TYPE_QUESTION, Body: body}); err != nil {
		return nil, err
	} else if cross || lateral {
		if err := d.takeCrossRunSlot(self.Id, now); err != nil {
			return nil, err
		}
	}
	desiredPromiser, desiredWaiter := self.Id, other.Id
	if strings.TrimSpace(m.From) != "" {
		desiredPromiser, desiredWaiter = other.Id, self.Id
	}
	out := &v1.AddPromiseResponse{}
	var ringIDs []string
	_, err = d.write(ctx, m.Meta, agentmeshv1connect.MeshServiceAddPromiseProcedure, out, func(t *store.Tx) error {
		// Both sides recorded the same wait: same direction, recorded by the other side. Offer that record
		// instead of making a second that would ring twice; any other second promise is a new record.
		open, err := t.OpenPromises()
		if err != nil {
			return err
		}
		for _, p := range open {
			if p.PromiserId == desiredPromiser && p.WaiterId == desiredWaiter && p.RecordedBy == other.Id {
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
			Id: ids.New("p", 10), Body: body, BodyBy: self.Name, Then: then, OnPr: onPR, EndsOnMerge: m.EndsOnMerge,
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
		ringIDs = append(ringIDs, msg.ToId)
		return nil
	})
	if err != nil {
		return nil, err
	}
	ringPromises(ringIDs, d.deliverSoon)
	return connect.NewResponse(out), nil
}

// ringPromises rings every agent a promise line was told to.
func ringPromises(ids []string, ring func(string)) {
	seen := map[string]bool{}
	for _, id := range ids {
		if id != "" && !seen[id] {
			seen[id] = true
			ring(id)
		}
	}
}

func parsePromiseBy(s string, now time.Time) (time.Time, error) {
	s = strings.TrimSpace(s)
	if dur, err := time.ParseDuration(s); err == nil {
		if dur <= 0 {
			return time.Time{}, invalid("--by %q is not in the future: give a positive duration such as 6h, or a time", s)
		}
		return now.Add(dur), nil
	}
	at, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, invalid("--by %q is neither a duration (6h) nor an RFC 3339 time", s)
	}
	if !at.After(now) {
		return time.Time{}, invalid("--by %q is not in the future", s)
	}
	return at, nil
}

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

// promiseRecordedLine is told to the side that did not record the promise. The recorder is the author of
// `body`; each text is quoted under its author's name, never as the daemon's words. The recipient here
// never wrote `then`, so it is not repeated to it at all.
func promiseRecordedLine(p *v1.Promise, recorder *v1.Agent) string {
	quoted := promiseQuoted(recorder.Name, p.Body, 200)
	pr := ""
	if p.OnPr != "" {
		pr = " PR: " + p.OnPr + "."
	}
	if p.PromiserId == recorder.Id {
		// The recorder owes; the recipient waits.
		return fmt.Sprintf("[mesh promise] %s recorded promise %s, that you wait on their word: %s. Due %s.%s "+
			"They tell you with `mesh promise-update --id %s --body …`.", recorder.Name, p.Id, quoted, promiseDueText(p), pr, p.Id)
	}
	// The recorder waits; the recipient owes.
	return fmt.Sprintf("[mesh promise] %s recorded promise %s, that you owe them word: %s. Due %s.%s "+
		"Tell them with `mesh promise-update --id %s --body …`, or drop it with `--dropped` if you did not promise it.",
		recorder.Name, p.Id, quoted, promiseDueText(p), pr, p.Id)
}

// promiseQuoted quotes one agent's text under its author's name: `X wrote: "…"`.
func promiseQuoted(author, text string, max int) string {
	text = firstLineOf(strings.TrimSpace(text), max)
	if text == "" {
		return ""
	}
	return fmt.Sprintf("%s wrote: %q", orDefault(author, "another agent"), text)
}

// promiseThenForReader repeats a `then` only when the reader wrote it itself (it recorded the promise as
// the waiter): then it is the reader's own plan. Anyone else's `then` is not an instruction to the reader.
func promiseThenForReader(p *v1.Promise, readerID string) string {
	if p.WaiterId != readerID || p.RecordedBy != readerID || strings.TrimSpace(p.Then) == "" {
		return ""
	}
	return fmt.Sprintf("You wrote you would then: %q", firstLineOf(p.Then, 200))
}

func promiseDueText(p *v1.Promise) string {
	if p.By != nil {
		return p.By.AsTime().Local().Format(time.RFC3339)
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
	if len(m.What) > crossRunBodyMax {
		return nil, invalid("a promise's --what is at most %d KiB", crossRunBodyMax>>10)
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
	if !d.promiseMayTouch(r, actor, p) {
		return nil, denied("only the two sides, their leads, or a device may change a promise")
	}
	// A side writing to the other side is peer talk like recording one, and counts in the same peer cap.
	// The scope itself was checked when the promise was recorded (the sides only move by hand-over, which
	// re-checks nothing), and re-checking it here would refuse news to a side that merely stopped.
	if actor != nil && IsAgent(actor.Class) && (actor.Id == p.PromiserId || actor.Id == p.WaiterId) {
		self, serr := d.getAgent(r, actor.Id)
		if serr != nil {
			return nil, serr
		}
		otherID := p.PromiserId
		if actor.Id == p.PromiserId {
			otherID = p.WaiterId
		}
		other, oerr := d.getAgent(r, otherID)
		if oerr != nil {
			return nil, oerr
		}
		cross := self.RunId != other.RunId
		lateral := !cross && self.Role == v1.AgentRole_AGENT_ROLE_WORKER && other.Role == v1.AgentRole_AGENT_ROLE_WORKER && self.RunId != ""
		if cross || lateral {
			if serr := d.takeCrossRunSlot(self.Id, now); serr != nil {
				return nil, serr
			}
		}
	}
	out := &v1.UpdatePromiseResponse{}
	var ringIDs []string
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
		writerName := actorName(actor)
		if actor != nil && IsAgent(actor.Class) {
			if ag, gerr := t.GetAgent(actor.Id); gerr == nil && ag != nil {
				writerName = ag.Name
			}
		}
		if strings.TrimSpace(m.What) != "" {
			cur.Body = strings.TrimSpace(m.What)
			cur.BodyBy = writerName
		}
		if !by.IsZero() {
			cur.By = tsOf(by)
			// A slip is news too: the rings restart, due at the new time.
			cur.PromiserRings, cur.WaiterRings = 0, 0
			cur.PromiserLastRingAt, cur.WaiterLastRingAt, cur.LastRingAt = nil, nil, nil
		}
		if strings.TrimSpace(m.Body) != "" {
			cur.LastNews = strings.TrimSpace(m.Body)
			cur.LastNewsBy = writerName
			cur.LastNewsAt = tsOf(now)
			cur.PromiserRings, cur.WaiterRings = 0, 0 // any news resets the rings
			cur.PromiserLastRingAt, cur.WaiterLastRingAt, cur.LastRingAt = nil, nil, nil
			// News without a new due time moves the due time out, so the one who just wrote is not rung
			// at once for a `by` already past; a due time still ahead stays.
			if by.IsZero() && (cur.By == nil || !cur.By.AsTime().After(now)) {
				if secs, ok := d.settingNumber(t.Reader, "promises.remind"); ok && secs > 0 {
					cur.By = tsOf(now.Add(time.Duration(secs * float64(time.Second))))
				} else {
					cur.By = nil
				}
			}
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
		// Who hears it: the other side when a side wrote it; both sides when a lead or a device wrote on
		// behalf. A kept or dropped word from the one who owes goes to the waiter as an answer, which
		// reaches it while busy. Every line names who really wrote it and quotes their text.
		type recipient struct {
			party   *v1.Agent
			typ     v1.MessageType
			lateral bool
		}
		var recipients []recipient
		switch {
		case actor != nil && actor.Id == cur.PromiserId:
			if waiter := d.promiseParty(t.Reader, cur, false); waiter != nil {
				typ := v1.MessageType_MESSAGE_TYPE_INFO
				if cur.Outcome != "" {
					typ = v1.MessageType_MESSAGE_TYPE_ANSWER
				}
				// Between sibling workers of one run the answer is peer talk, marked lateral like a
				// sibling's own message, never a parent's answer.
				lateral := false
				if pa, perr := t.GetAgent(cur.PromiserId); perr == nil && pa != nil &&
					cur.PromiserRunId == cur.WaiterRunId && cur.PromiserRunId != "" &&
					pa.Role == v1.AgentRole_AGENT_ROLE_WORKER && waiter.Role == v1.AgentRole_AGENT_ROLE_WORKER {
					lateral = true
				}
				recipients = append(recipients, recipient{waiter, typ, lateral})
			}
		case actor != nil && actor.Id == cur.WaiterId:
			if promiser := d.promiseParty(t.Reader, cur, true); promiser != nil {
				recipients = append(recipients, recipient{party: promiser, typ: v1.MessageType_MESSAGE_TYPE_INFO})
			}
		default:
			if waiter := d.promiseParty(t.Reader, cur, false); waiter != nil {
				recipients = append(recipients, recipient{party: waiter, typ: v1.MessageType_MESSAGE_TYPE_INFO})
			}
			if promiser := d.promiseParty(t.Reader, cur, true); promiser != nil {
				recipients = append(recipients, recipient{party: promiser, typ: v1.MessageType_MESSAGE_TYPE_INFO})
			}
		}
		for _, rc := range recipients {
			var b strings.Builder
			switch cur.Outcome {
			case "kept":
				fmt.Fprintf(&b, "[mesh promise] promise %s kept by %s", cur.Id, writerName)
			case "dropped":
				fmt.Fprintf(&b, "[mesh promise] promise %s dropped by %s", cur.Id, writerName)
			default:
				fmt.Fprintf(&b, "[mesh promise] news on promise %s from %s", cur.Id, writerName)
			}
			if strings.TrimSpace(m.Body) != "" {
				fmt.Fprintf(&b, ": %s", promiseQuoted(writerName, cur.LastNews, 200))
			}
			if strings.TrimSpace(m.What) != "" {
				fmt.Fprintf(&b, ". The condition is now: %s", promiseQuoted(writerName, cur.Body, 200))
			}
			if !by.IsZero() {
				fmt.Fprintf(&b, ". Due now %s", promiseDueText(cur))
			}
			if cur.Outcome != "dropped" {
				if s := promiseThenForReader(cur, rc.party.Id); s != "" {
					b.WriteString(". " + s)
				}
			}
			b.WriteString(".")
			line := b.String()
			if rc.typ == v1.MessageType_MESSAGE_TYPE_ANSWER {
				if _, err := storeMessageLateral(t, rc.party, rc.typ, line, rc.lateral); err != nil {
					return err
				}
			} else if _, err := tellTx(t, rc.party, line); err != nil {
				return err
			}
			if !stopped(rc.party) {
				ringIDs = append(ringIDs, rc.party.Id)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	ringPromises(ringIDs, d.deliverSoon)
	return connect.NewResponse(out), nil
}

func (d *Daemon) promiseMayTouch(r store.Reader, actor *v1.Actor, p *v1.Promise) bool {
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
	self, err := d.getAgent(r, actor.Id)
	if err != nil || self == nil {
		return false
	}
	return d.promiseLeadsRun(r, self, p.PromiserRunId) || d.promiseLeadsRun(r, self, p.WaiterRunId)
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
		// An agent sees its own; the lead of an agent's run also sees that agent's. Anyone else is refused,
		// never quietly answered with something else.
		if a.Id != self.Id && !d.promiseLeadsRun(r, self, a.RunId) {
			return nil, denied("%s's promises are not yours to read: an agent sees its own, a lead also its run's agents'", a.Name)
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

// promiseLeadsRun reports whether the agent leads a run: the run's named lead, or its own root.
func (d *Daemon) promiseLeadsRun(r store.Reader, a *v1.Agent, runID string) bool {
	if a == nil || runID == "" {
		return false
	}
	if run, err := r.GetRun(runID); err == nil && run.LeadId == a.Id {
		return true
	}
	root, err := d.runRoot(r, runID)
	return err == nil && root != nil && root.Id == a.Id
}

// promiseParty resolves who holds a side now: the side itself while it runs; its executor's successor
// when it stopped and handed over (a fallback for links made before the record itself moved); a stopped
// root through its run's current lead. A stopped agent with no successor is still returned, so a line
// for it is stored where it will read it on resume: callers ring it only while it is live, and the lost
// check below ends the promise outright when it retired for good.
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
		if a.Role == v1.AgentRole_AGENT_ROLE_ROOT {
			if lead, lerr := d.runRoot(r, runID); lerr == nil && lead != nil && lead.Id != a.Id && !stopped(lead) {
				return lead
			}
		}
		return a
	}
	if lead, lerr := d.runRoot(r, runID); lerr == nil && lead != nil && !stopped(lead) {
		if run, rerr := r.GetRun(runID); rerr == nil && run.Status == v1.RunStatus_RUN_STATUS_OPEN {
			return lead
		}
	}
	return nil
}

// promiseSideLost reports whether a side can no longer hold or answer for its promise: its run is closed
// (or gone), or the agent retired with no live successor. An exited agent is not lost yet (it may be
// resumed, or brought back at its limit), and a root is not lost while its run has a live lead.
func (d *Daemon) promiseSideLost(r store.Reader, p *v1.Promise, promiser bool) bool {
	id, runID := p.WaiterId, p.WaiterRunId
	if promiser {
		id, runID = p.PromiserId, p.PromiserRunId
	}
	if run, err := r.GetRun(runID); err != nil {
		return true
	} else if run.Status != v1.RunStatus_RUN_STATUS_OPEN {
		return true
	}
	a, err := r.GetAgent(id)
	if err != nil || a == nil {
		return d.promiseParty(r, p, promiser) == nil
	}
	if !stopped(a) {
		return false
	}
	if a.ExecutorId != "" {
		if succ, serr := r.GetAgent(a.ExecutorId); serr == nil && succ != nil && !stopped(succ) {
			return false
		}
	}
	if a.Role == v1.AgentRole_AGENT_ROLE_ROOT {
		if lead, lerr := d.runRoot(r, runID); lerr == nil && lead != nil && lead.Id != a.Id && !stopped(lead) {
			return false
		}
		return a.State == v1.AgentState_AGENT_STATE_RETIRED
	}
	if a.State != v1.AgentState_AGENT_STATE_RETIRED {
		return false
	}
	if _, atLimit := limitRetiredUntil(a); atLimit {
		return false // retired at a limit: it comes back when the limit ends
	}
	return true
}

// promiseAskWho names whom the waiter can ask about a lost promiser: the promiser's run lead, else the
// promiser's parent, else the waiter's own lead. "" when nobody live is named.
func (d *Daemon) promiseAskWho(r store.Reader, p *v1.Promise) string {
	if lead, err := d.runRoot(r, p.PromiserRunId); err == nil && lead != nil && !stopped(lead) {
		return lead.Name
	}
	if a, err := r.GetAgent(p.PromiserId); err == nil && a != nil && a.ParentId != "" {
		if parent, perr := r.GetAgent(a.ParentId); perr == nil && parent != nil && !stopped(parent) {
			return parent.Name
		}
	}
	if lead, err := d.runRoot(r, p.WaiterRunId); err == nil && lead != nil && !stopped(lead) {
		return lead.Name
	}
	return ""
}

// promiseLostCheck ends a promise whose promiser is lost, or whose waiter's run closed, and tells the
// side that can still hear. True when it ended the promise (or it was already ended).
func (d *Daemon) promiseLostCheck(ctx context.Context, p *v1.Promise) bool {
	r := d.store.Read(ctx)
	promiserLost := d.promiseSideLost(r, p, true)
	waiterLost := d.promiseSideLost(r, p, false)
	if !promiserLost && !waiterLost {
		return false
	}
	var ringIDs []string
	_ = d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		cur, err := tx.GetPromise(p.Id)
		if err != nil || cur.Outcome != "" {
			return nil
		}
		cur.Outcome = "lost"
		cur.UpdatedAt = tsOf(tx.Now())
		if err := tx.PutPromise(cur); err != nil {
			return err
		}
		quoted := promiseQuoted(cur.BodyBy, cur.Body, 200)
		if promiserLost {
			if waiter := d.promiseParty(tx.Reader, cur, false); waiter != nil {
				ask := ""
				if who := d.promiseAskWho(tx.Reader, cur); who != "" {
					ask = fmt.Sprintf(" Ask %s about it.", who)
				}
				line := fmt.Sprintf("[mesh promise] promise %s is lost: %s is gone, so no word is coming on it (%s).%s",
					cur.Id, cur.PromiserName, quoted, ask)
				if _, err := tellTx(tx, waiter, line); err != nil {
					return err
				}
				if !stopped(waiter) {
					ringIDs = append(ringIDs, waiter.Id)
				}
			}
		}
		if waiterLost {
			if promiser := d.promiseParty(tx.Reader, cur, true); promiser != nil {
				line := fmt.Sprintf("[mesh promise] promise %s has ended as lost: the one waiting (%s, %s) is gone (%s).",
					cur.Id, cur.WaiterName, cur.WaiterRunId, quoted)
				if _, err := tellTx(tx, promiser, line); err != nil {
					return err
				}
				if !stopped(promiser) {
					ringIDs = append(ringIDs, promiser.Id)
				}
			}
		}
		return nil
	})
	ringPromises(ringIDs, d.deliverSoon)
	return true
}

// movePromisePartyTx moves a promise side from one agent to the one taking its duties over, in the same
// write: ids, names and runs, open or ended. Scoped to one run when runID is given (a lead handing over
// one run keeps its promises in the runs it still leads). While open, the other side is told who holds
// it now. It returns the promises moved, still open ones included.
func (d *Daemon) movePromisePartyTx(tx *store.Tx, from, to *v1.Agent, runID string) ([]*v1.Promise, error) {
	if from == nil || to == nil || from.Id == to.Id {
		return nil, nil
	}
	ps, err := tx.PromisesFor(from.Id)
	if err != nil {
		return nil, err
	}
	var moved []*v1.Promise
	for _, p := range ps {
		if runID != "" && p.PromiserRunId != runID && p.WaiterRunId != runID {
			continue
		}
		promiserSide := p.PromiserId == from.Id
		if !promiserSide && p.WaiterId != from.Id {
			continue
		}
		wasRecorder := p.RecordedBy == from.Id
		if promiserSide {
			p.PromiserId, p.PromiserName, p.PromiserRunId = to.Id, to.Name, to.RunId
		} else {
			p.WaiterId, p.WaiterName, p.WaiterRunId = to.Id, to.Name, to.RunId
		}
		if p.PromiserId == p.WaiterId {
			continue // the taker-over is the other side itself: leave the record as it was
		}
		// The successor takes over the old holder's plan, its `then` included: when the side that moves
		// recorded the promise, the recording moves with it, so the inherited `then` stays the new
		// waiter's own (in the daemon's lines and in the apps' overview alike).
		if wasRecorder {
			p.RecordedBy = to.Id
		}
		p.UpdatedAt = tsOf(tx.Now())
		if err := tx.PutPromise(p); err != nil {
			return nil, err
		}
		moved = append(moved, p)
		if p.Outcome != "" {
			continue
		}
		other := d.promiseParty(tx.Reader, p, !promiserSide)
		if other == nil || other.Id == to.Id {
			continue
		}
		// The line goes to the other side, about the new holder: from where that reader stands.
		role := "waits on your word"
		if promiserSide {
			role = "you wait on their word"
		}
		line := fmt.Sprintf("[mesh promise] promise %s: %s holds it now (%s). %s",
			p.Id, to.Name, role, promiseQuoted(p.BodyBy, p.Body, 200))
		if !promiserSide && wasRecorder && strings.TrimSpace(p.Then) != "" {
			// The new waiter inherited the old waiter's `then` with the record: quote it, attributed.
			line += fmt.Sprintf(" %s wrote they would then: %q.", to.Name, firstLineOf(p.Then, 200))
		}
		msg, err := tellTx(tx, other, line)
		if err != nil {
			return nil, err
		}
		tx.AfterCommit(func() { d.ringMsg(msg) })
	}
	return moved, nil
}

// promiseInRun reports whether an agent of a run owes word or waits on it: closing the run would end the promise as lost.
// A read that fails counts as one.
func promiseInRun(r store.Reader, runID string) bool {
	ps, err := r.OpenPromises()
	return err != nil || slices.ContainsFunc(ps, func(p *v1.Promise) bool { return p.WaiterRunId == runID || p.PromiserRunId == runID })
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

// promiseNextRing is when the next ring to a side is due: the promiser's first ring is at `due`, the
// waiter's first after `grace`. Later rings space from that side's own last ring, so a ring that sat
// unread for hours is not followed at once by the next: each gap doubles from `grace` (the waiter's
// first gap is 2×grace, its due-to-first gap being grace), capped at promiseMaxGap. Without a last
// ring time (a record from before they were kept) the schedule anchors on `due` as before.
func promiseNextRing(due time.Time, grace time.Duration, rings int32, waiter bool, lastRing time.Time) time.Time {
	start := due
	if waiter {
		start = due.Add(grace)
	}
	if rings == 0 {
		return start
	}
	gap := grace
	if waiter {
		gap *= 2
	}
	for i := int32(1); i < rings; i++ {
		gap *= 2
	}
	if gap > promiseMaxGap {
		gap = promiseMaxGap
	}
	if !lastRing.IsZero() && lastRing.After(start) {
		return lastRing.Add(gap)
	}
	at := start
	interval := gap
	for i := int32(0); i < rings; i++ {
		if interval > promiseMaxGap {
			interval = promiseMaxGap
		}
		at = at.Add(interval)
		interval *= 2
	}
	return at
}

// hasUnreadPromiseRing reports whether the agent still has an unread daemon ring about this promise.
func hasUnreadPromiseRing(r store.Reader, agentID, promiseID string) bool {
	msgs, err := r.Inbox(agentID, false)
	if err != nil {
		return false
	}
	for _, m := range msgs {
		if strings.HasPrefix(m.Body, "[mesh promise]") && strings.Contains(m.Body, promiseID) {
			return true
		}
	}
	return false
}

// promiseOtherState says what the one who owes is doing, in words: working, idle, at a limit until …,
// retired, exited.
func (d *Daemon) promiseOtherState(r store.Reader, a *v1.Agent, now time.Time) string {
	switch a.State {
	case v1.AgentState_AGENT_STATE_WORKING:
		return "working"
	case v1.AgentState_AGENT_STATE_STARTING:
		return "starting"
	case v1.AgentState_AGENT_STATE_LIMITED:
		if until, err := d.limitEnd(r, a, now); err == nil && until.After(now) {
			return "at a limit until " + holdWhen(until, now)
		}
		return "at a limit"
	case v1.AgentState_AGENT_STATE_RETIRED:
		if until, ok := limitRetiredUntil(a); ok && until.After(now) {
			return "retired at a limit until " + holdWhen(until, now)
		}
		return "retired"
	case v1.AgentState_AGENT_STATE_EXITED:
		return "exited"
	case v1.AgentState_AGENT_STATE_NEEDS_INPUT:
		return "waiting to run"
	case v1.AgentState_AGENT_STATE_UNKNOWN:
		return "quiet for a while"
	default:
		return "idle"
	}
}

func (d *Daemon) promiseDueOne(ctx context.Context, p *v1.Promise, now time.Time, remindSecs, graceSecs float64) {
	if d.promiseLostCheck(ctx, p) {
		return
	}
	// Lapse after 7 days without news, but never before word was due: a promise due in 240h is not
	// lapsed at day 7. A slip (`--by`) therefore also pushes the lapse out.
	last := now
	if p.CreatedAt != nil {
		last = p.CreatedAt.AsTime()
	}
	if p.LastNewsAt != nil {
		last = p.LastNewsAt.AsTime()
	}
	if p.By != nil && p.By.AsTime().After(last) {
		last = p.By.AsTime()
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
	var ringIDs []string
	_ = d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		cur, err := tx.GetPromise(p.Id)
		if err != nil || cur.Outcome != "" {
			return nil
		}
		grace := time.Duration(graceSecs * float64(time.Second))
		var promiserLast, waiterLast time.Time
		if cur.PromiserLastRingAt != nil {
			promiserLast = cur.PromiserLastRingAt.AsTime()
		}
		if cur.WaiterLastRingAt != nil {
			waiterLast = cur.WaiterLastRingAt.AsTime()
		}
		// Ring the one who owes when due, then with the gap doubling from its last ring; no second ring
		// while the last about this promise is unread.
		if cur.PromiserRings == 0 || (grace > 0 && !now.Before(promiseNextRing(due, grace, cur.PromiserRings, false, promiserLast))) {
			if party := d.promiseParty(tx.Reader, cur, true); party != nil && !hasUnreadPromiseRing(tx.Reader, party.Id, cur.Id) {
				if _, err := tellTx(tx, party, fmt.Sprintf("[mesh promise] word due on promise %s: %s. "+
					"Tell %s with `mesh promise-update --id %s --body …`, or drop it with `--dropped`.",
					cur.Id, promiseQuoted(cur.BodyBy, cur.Body, 200), cur.WaiterName, cur.Id)); err != nil {
					return err
				}
				cur.PromiserRings++
				cur.LastRingAt = tsOf(now)
				cur.PromiserLastRingAt = tsOf(now)
				if !stopped(party) {
					ringIDs = append(ringIDs, party.Id)
				}
			}
		}
		// After grace, tell the waiter, with the gap doubling from its last ring.
		if grace > 0 && !now.Before(promiseNextRing(due, grace, cur.WaiterRings, true, waiterLast)) {
			if party := d.promiseParty(tx.Reader, cur, false); party != nil && !hasUnreadPromiseRing(tx.Reader, party.Id, cur.Id) {
				state := ""
				if a, err := tx.GetAgent(cur.PromiserId); err == nil && a != nil {
					state = " (" + d.promiseOtherState(tx.Reader, a, now) + ")"
				}
				news := "no news yet"
				if cur.LastNews != "" {
					news = promiseQuoted(cur.LastNewsBy, cur.LastNews, 200)
				}
				if _, err := tellTx(tx, party, fmt.Sprintf("[mesh promise] no word yet on promise %s from %s%s. Last news: %s. Due %s.",
					cur.Id, cur.PromiserName, state, news, promiseDueText(cur))); err != nil {
					return err
				}
				cur.WaiterRings++
				cur.LastRingAt = tsOf(now)
				cur.WaiterLastRingAt = tsOf(now)
				if !stopped(party) {
					ringIDs = append(ringIDs, party.Id)
				}
			}
		}
		return tx.PutPromise(cur)
	})
	ringPromises(ringIDs, d.deliverSoon)
}

func (d *Daemon) promiseEnd(ctx context.Context, p *v1.Promise, outcome, why string) {
	var ringIDs []string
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
		quoted := promiseQuoted(cur.BodyBy, cur.Body, 200)
		for _, promiser := range []bool{false, true} {
			if party := d.promiseParty(tx.Reader, cur, promiser); party != nil {
				line := fmt.Sprintf("[mesh promise] promise %s ended as %s: %s (%s).",
					cur.Id, outcome, why, quoted)
				if outcome != "dropped" && outcome != "lost" {
					if s := promiseThenForReader(cur, party.Id); s != "" {
						line += " " + s + "."
					}
				}
				if _, err := tellTx(tx, party, line); err != nil {
					return err
				}
				if !stopped(party) {
					ringIDs = append(ringIDs, party.Id)
				}
			}
		}
		return nil
	})
	ringPromises(ringIDs, d.deliverSoon)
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
		if ctx.Err() != nil || strings.TrimSpace(p.OnPr) == "" {
			continue
		}
		// Its state was told: never looked up again — except a closed PR under --ends-on-merge, which a
		// reopen-and-merge can still end.
		if p.PrTold == "merged" || (p.PrTold == "closed" && !p.EndsOnMerge) {
			continue
		}
		if d.promiseLostCheck(ctx, p) {
			continue
		}
		owner, err := r.GetAgent(p.WaiterId)
		if err != nil {
			owner, err = r.GetAgent(p.PromiserId)
			if err != nil {
				continue
			}
		}
		st, err := d.viewPR(ctx, owner, p.OnPr)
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
	var ringIDs []string
	_ = d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		cur, err := tx.GetPromise(p.Id)
		if err != nil || cur.Outcome != "" {
			return nil
		}
		if cur.PrTold == state {
			return nil // already told this state: its own field, so a later update can neither re-tell nor lose it
		}
		cur.PrTold = state
		cur.UpdatedAt = tsOf(tx.Now())
		if err := tx.PutPromise(cur); err != nil {
			return err
		}
		quoted := promiseQuoted(cur.BodyBy, cur.Body, 200)
		if waiter := d.promiseParty(tx.Reader, cur, false); waiter != nil {
			line := fmt.Sprintf("[mesh promise] the pull request %s on promise %s %s; what is still to come: %s.",
				cur.OnPr, cur.Id, state, quoted)
			if s := promiseThenForReader(cur, waiter.Id); s != "" {
				line += " " + s + "."
			}
			if _, err := tellTx(tx, waiter, line); err != nil {
				return err
			}
			if !stopped(waiter) {
				ringIDs = append(ringIDs, waiter.Id)
			}
		}
		if promiser := d.promiseParty(tx.Reader, cur, true); promiser != nil {
			if _, err := tellTx(tx, promiser, fmt.Sprintf("[mesh promise] the pull request on promise %s %s: give %s a time "+
				"with `mesh promise-update --id %s --body …`.", cur.Id, state, cur.WaiterName, cur.Id)); err != nil {
				return err
			}
			if !stopped(promiser) {
				ringIDs = append(ringIDs, promiser.Id)
			}
		}
		return nil
	})
	ringPromises(ringIDs, d.deliverSoon)
}
