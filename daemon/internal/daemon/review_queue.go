package daemon

// The queue of review rounds. A round asked while the host has no room for a reviewer (the agent cap or the memory
// floor) is stored QUEUED with its request and the call returns; the daemon starts it, as its caller, when room frees,
// or after `review.wait_room` anyway (its members that can't start then say why). It is in the store, so it survives a
// restart. A round that was starting when the daemon stopped is taken up again.

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/ids"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// queuedRunKey marks the context of the queue's own start of a round: it neither waits nor queues again.
type queuedRunKey struct{}

func queuedRun(ctx context.Context) bool { v, _ := ctx.Value(queuedRunKey{}).(bool); return v }

const queuedNote = "queued: no room for a reviewer now (caps.agents or the memory floor). It starts when room frees, and you are told; its answers come as usual. Do not ask it again."

// errPeakWait is the queue's own start of a round finding it still in a peak window: it stays queued.
var errPeakWait = errors.New("waiting for a peak window to end")

// roundPeak is the latest-ending peak window among the reviewers a round would start on by a default pick: not one
// already running, and not one the caller named with its model. A relay's reviewers come from its setting.
// A patient round (ln) also waits for a pick whose free or local model can't start yet but comes back by itself
// (patientPickWait); a relay never does (its picks take no pace).
func (d *Daemon) roundPeak(r store.Reader, reviewers string, picks []reviewerPick, running []string, relay bool, ln lean) peakChoice {
	named := map[string]bool{}
	if !relay {
		for _, e := range strings.Split(reviewers, ",") {
			if k, model := splitSlot(strings.TrimSpace(e)); model != "" && !profileEntry(k, model) {
				named[k+":"+model] = true
			}
		}
	}
	var out peakChoice
	var locals []string
	for i, p := range picks {
		if running[i] != "" || named[p.Kind+":"+p.Model] {
			continue
		}
		pk := d.peakOf(r, p.Kind, p.Model)
		if !pk.ok() {
			pk = p.wait
		}
		if !pk.ok() && !relay {
			pk = d.patientPickWait(r, ln, p.Kind, p.Model)
		}
		locals = append(locals, pk.locals...)
		if pk.ok() && pk.releaseAt.After(out.releaseAt) {
			out = pk
		}
	}
	out.locals = locals
	return out
}

// keepRoundSlot keeps the local slots a patient review round is queued for between its looks (patientPickWait), so a
// normal pick leaves them alone (localHeldForPatient) until the round runs or the reservations expire. Any earlier
// reservation of the round that is no longer waited for is cleared.
func (d *Daemon) keepRoundSlot(askID, runID, repo string, peak peakChoice) {
	prefix := queuedSlotKey(askID)
	keep := map[string]bool{}
	for _, local := range peak.locals {
		key := prefix + ":" + local
		if keep[key] {
			continue
		}
		keep[key] = true
		d.patientWait.Store(key, patientReminder{local: local, run: runID, repo: repo, at: d.now(), notified: true})
	}
	d.patientWait.Range(func(k, _ any) bool {
		key, ok := k.(string)
		if ok && strings.HasPrefix(key, prefix) && !keep[key] {
			d.patientWait.Delete(key)
		}
		return true
	})
}

// nextLook is when a queued round is looked at again: at the end of what it waits for, and after patientRoundPoll at
// the latest, since another model that fits may be free before then (a peak window's own model is not started early:
// the round only picks again). A relay's step keeps its own time.
func (d *Daemon) nextLook(wait peakChoice, relay bool) time.Time {
	if relay {
		return wait.releaseAt
	}
	return soonerOf(wait.releaseAt, d.now().Add(patientRoundPoll))
}

// peakWait is when the peak window a queued ask waits for ends, false when it waits for none now.
func (d *Daemon) peakWait(askID string) (time.Time, bool) {
	v, ok := d.peakUntil.Load(askID)
	if !ok {
		return time.Time{}, false
	}
	until := v.(time.Time)
	return until, d.nowTime().Before(until)
}

// queuedNoteOf is the note a queued ask's answer carries: what it waits for. A relay step waits for a held model.
func (d *Daemon) queuedNoteOf(a *v1.Ask) string {
	if until, ok := d.peakWait(a.Id); ok {
		return fmt.Sprintf("queued: a reviewer's model is in a peak window or at its limit, or a patient round waits for its free or local model; it is looked at again at %s, the %s starts by itself once it can, and its answers come as usual. Do not ask it again",
			holdWhen(until, d.nowTime()), queuedWhat(a))
	}
	if a.RelayStep > 0 {
		return fmt.Sprintf("queued: relay step %d of PR #%d waits for a reviewer that is held or at its limit; it starts when one frees, or you are told it did not, and its answers come as usual. Do not ask it again", a.RelayStep, a.PrNumber)
	}
	return queuedNote
}

// queuedRoundOf is the queued round of a PR other than the ask `except`.
func queuedRoundOf(r store.Reader, pr, except string) (*v1.Ask, error) {
	all, err := r.PRAsks(pr)
	if err != nil {
		return nil, err
	}
	for _, a := range all {
		if a.Status == v1.AskStatus_ASK_STATUS_QUEUED && a.Id != except {
			return a, nil
		}
	}
	return nil, nil
}

// queuedCantStart is whether a queued round can never start as stored: its tier no longer exists (#942: stored
// before an unknown tier was refused when asked), or its PR is merged or closed. Room and windows come back by
// themselves; these do not.
func (d *Daemon) queuedCantStart(r store.Reader, a *v1.Ask) bool {
	if a.Tier != "" && d.reviewTierOK(r, a.Tier) != nil {
		return true
	}
	return prGone(r, a.Pr) != ""
}

func alreadyQueued(a *v1.Ask) error {
	return connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf(
		"a review round of PR #%d is already queued (ask %s by %s): it starts by itself", a.PrNumber, a.Id, a.CallerName))
}

// roomFor reports whether the host has room for a round's first reviewer, `shared` being the agents of it already
// running. A failure that isn't room counts as room: the start reports it.
func (d *Daemon) roomFor(r store.Reader, what string, shared []string) bool {
	if d.personWaits.Load() {
		return false // people go first (start_wait.go)
	}
	err := d.capGuard(r, what, "", shared...)
	if err == nil {
		err = d.checkMemoryGuard(r, what)
	}
	var ce *connect.Error
	return !errors.As(err, &ce) || ce.Code() != connect.CodeResourceExhausted
}

// queueable reports whether a round of this actor with these running reviewers goes to the queue: it needs a new
// process, there is no room for one, `review.wait_room` is on, and the caller is an agent the daemon can tell.
func (d *Daemon) queueable(ctx context.Context, actor *v1.Actor, running []string) (bool, error) {
	need := false
	var shared []string
	for _, id := range running {
		if id == "" {
			need = true
		} else {
			shared = append(shared, id)
		}
	}
	if !need || !IsAgent(actor.Class) {
		return false, nil
	}
	maxWait, err := d.secondsSetting(ctx, "review.wait_room")
	if err != nil || maxWait <= 0 {
		return false, err
	}
	r := d.store.Read(ctx)
	if _, err := r.GetAgent(actor.Id); err != nil {
		return false, nil
	}
	return !d.roomFor(r, "a review round", shared), nil
}

// queueRound stores a round as QUEUED. m has its defaults filled in; its mutation id names the ask the round becomes.
// why goes into the answer: what the round waits for.
func (d *Daemon) queueRound(ctx context.Context, actor *v1.Actor, m *v1.AskRequest, ask *v1.Ask, admit func(store.Reader) error, why ...string) (*connect.Response[v1.AskResponse], error) {
	m = proto.Clone(m).(*v1.AskRequest)
	if m.Meta.GetMutationId() == "" {
		m.Meta = &v1.RequestMeta{MutationId: ids.New("q", 16)}
		ask.Id = askIDFor(actor, m.Meta)
	}
	m.Meta.ExpiresAt = nil // the request was made in time; the round starts later
	raw, err := proto.Marshal(m)
	if err != nil {
		return nil, err
	}
	ask.Status, ask.QueuedRequest, ask.Starting = v1.AskStatus_ASK_STATUS_QUEUED, raw, false
	if err := d.store.Write(ctx, actor, "", func(tx *store.Tx) error {
		if err := stillLeads(ctx, tx.Reader); err != nil {
			return err
		}
		if other, err := queuedRoundOf(tx.Reader, ask.Pr, ask.Id); err != nil {
			return err
		} else if other != nil {
			return alreadyQueued(other)
		}
		if err := admit(tx.Reader); err != nil {
			return err
		}
		return tx.PutAsk(ask)
	}); err != nil {
		return nil, err
	}
	return connect.NewResponse(&v1.AskResponse{Ask: ask, Notes: append([]string{d.queuedNoteOf(ask)}, why...)}), nil
}

// reviewQueueLoop starts queued rounds, looking every roomPoll.
func (d *Daemon) reviewQueueLoop(ctx context.Context) {
	t := time.NewTicker(roomPoll)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			d.startQueuedRounds(ctx)
		}
	}
}

// startQueuedRounds takes the queued asks oldest first and starts those it can: the first round that must still wait
// for room holds the rounds behind it, and a question that waits for a local engine holds that engine (ask_queue.go).
func (d *Daemon) startQueuedRounds(ctx context.Context) {
	if d.startWaiting(ctx) { // people's starts and stopped agents first (start_wait.go)
		return
	}
	d.startHeldSpawns(ctx) // held spawns, oldest first, before the queued asks (held.go)
	r := d.store.Read(ctx)
	queued, err := r.QueuedAsks()
	if err != nil {
		d.log.Warn("reading the queued review rounds", "err", err)
		return
	}
	maxWait, err := d.secondsSetting(ctx, "review.wait_room")
	if err != nil {
		return
	}
	// A window that ended `review.wait_room` ago no longer changes a round's wait below: forget it.
	d.peakUntil.Range(func(id, until any) bool {
		if d.nowTime().Sub(until.(time.Time)) >= maxWait {
			d.peakUntil.Delete(id)
		}
		return true
	})
	// Drain same-model work before swapping the GPU, while always respecting `local.order` first and age within a tier.
	if len(queued) > 1 {
		snap := d.orderSnapshot(r)
		hotFor := func(id string) bool {
			if v, ok := d.localWaits.Load(id); ok {
				if w := v.(localWait); w.local != "" {
					return d.isModelHot(w.local)
				}
			}
			return false
		}
		sort.SliceStable(queued, func(i, j int) bool {
			a, b := queued[i], queued[j]
			if snap != nil {
				if snap.below(b.RunId, a.RunId) {
					return true
				}
				if snap.below(a.RunId, b.RunId) {
					return false
				}
			}
			hi, hj := hotFor(a.Id), hotFor(b.Id)
			return hi && !hj
		})
	}
	full, taken := false, map[string]bool{} // no room for a round; engines an older queued question waits for
	for _, a := range queued {
		if ctx.Err() != nil {
			return
		}
		r := d.store.Read(ctx)
		// The wait for room counts from when the round could start: not the time a peak window held it, and not the
		// time before a restart, which forgets the window and stops the caller until it is resumed.
		since := a.CreatedAt.AsTime()
		var peakEnd time.Time
		if v, ok := d.peakUntil.Load(a.Id); ok {
			peakEnd = v.(time.Time)
		}
		for _, t := range []time.Time{peakEnd, d.startedAt} {
			if t.After(since) {
				since = t
			}
		}
		expired := d.now().Sub(since) >= maxWait
		caller, err := r.GetAgent(a.CallerId)
		if err != nil {
			d.dropQueued(ctx, a, nil, "")
			continue
		}
		if run, err := r.GetRun(a.RunId); err != nil || run.Status == v1.RunStatus_RUN_STATUS_CLOSED {
			d.dropQueued(ctx, a, nil, "")
			continue
		}
		if stopped(caller) {
			// A restart leaves a caller stopped for a moment before it is resumed: give up only after the wait.
			if expired {
				d.dropQueued(ctx, a, caller, "you were stopped")
			}
			continue
		}
		if isQuestionAsk(a) {
			d.startQueuedQuestion(ctx, a, caller, taken)
			continue
		}
		if full {
			continue
		}
		if a.Status == v1.AskStatus_ASK_STATUS_QUEUED {
			if state := prGone(r, a.Pr); state != "" {
				d.dropQueued(ctx, a, caller, "the PR is "+state)
				continue
			}
			if a.Tier != "" && d.reviewTierOK(r, a.Tier) != nil {
				// Stored before an unknown tier was refused when asked (#942): it would wait for good, so
				// drop it now and tell its caller, whatever room there is.
				d.dropQueued(ctx, a, caller, fmt.Sprintf("its tier %q does not exist (light, mid, strong or top)", a.Tier))
				continue
			}
			if d.nowTime().Before(peakEnd) {
				continue // it holds no round behind it
			}
			// Past `review.wait_room` a round with no room is not given up: its caller hears once that it waits on, up to
			// the longest wait of a queued ask (waitedOut).
			if (!expired || maxWait > 0 && d.secondsLeaf(r, "pace.patient.max_wait") > 0 && !d.waitedOut(r, a)) && !d.roomFor(r, "a review round", nil) {
				full = true
				if _, told := d.roomTold.LoadOrStore(a.Id, true); expired && !told {
					d.tellQueued(ctx, caller, fmt.Sprintf("[mesh asks %s] your queued %s still waits for room (caps.agents or the memory floor). It starts by itself: do not ask again.", a.Id, queuedWhat(a)), nil)
				} else if !expired {
					d.roomTold.Delete(a.Id)
				}
				continue
			}
		}
		d.startQueued(ctx, a, caller)
	}
}

// prGone is "merged" or "closed" when the PR's record says so, else empty.
func prGone(r store.Reader, url string) string {
	rows, err := r.PRsByURL(url)
	if err != nil {
		return ""
	}
	for _, p := range rows {
		if p.State == "merged" || p.State == "closed" {
			return p.State
		}
	}
	return ""
}

// startQueued runs a queued round's request as its caller and tells the caller how it went. It holds the ask's
// slot lock (as startQueuedQuestion does), so `mesh cancel-held` cannot land mid-start and mark the ask finished
// while its reviewers still spawn (#941 fix review).
func (d *Daemon) startQueued(ctx context.Context, a *v1.Ask, caller *v1.Agent) {
	mu := d.agentLock(queuedSlotKey(a.Id))
	mu.Lock()
	defer mu.Unlock()
	req := &v1.AskRequest{}
	if err := proto.Unmarshal(a.QueuedRequest, req); err != nil {
		d.dropQueued(ctx, a, caller, "its request could not be read")
		return
	}
	actor := askerActor(caller, a)
	actx := withDaemonPick(context.WithValue(auth.WithActor(ctx, actor), queuedRunKey{}, true)) // checked as asked; the slots below are the daemon's picks
	over := !req.Relay && d.waitedOut(d.store.Read(ctx), a)
	if over {
		actx = withWaitOver(actx)
	}
	var res *connect.Response[v1.AskResponse]
	var err error
	if req.Relay {
		// A relay step queued for a hold: it is retried when the hold ends, not on every poll.
		if a.Deadline != nil && d.now().Before(a.Deadline.AsTime()) {
			return
		}
		res, err = d.relayStep(actx, actor, req, a.Body)
	} else {
		res, err = d.reviewRoundOf(actx, actor, req, a.Body, nil)
	}
	if ctx.Err() != nil || errors.Is(err, errPeakWait) {
		return // the daemon is stopping (the next one takes it up), or the window is still open
	}
	d.forgetQueuedSlot(a.Id) // the round started: the slots are agents' now
	if err != nil {
		var ce *connect.Error
		why := err.Error()
		if errors.As(err, &ce) {
			why = ce.Message()
		}
		d.dropQueued(ctx, a, caller, why)
		return
	}
	var names []string
	for _, mem := range res.Msg.Ask.Members {
		if mem.Status != v1.AskMemberStatus_ASK_MEMBER_STATUS_NOT_ASKED {
			names = append(names, mem.Name+" on "+routePickName(mem.Kind, orDefaultModel(mem.Model)))
		}
	}
	text := fmt.Sprintf("[mesh asks %s] your queued %s started (%s): its answers come in one message.", a.Id, queuedWhat(a), strings.Join(names, ", "))
	if over {
		text += "\n" + d.waitedNote(a)
	}
	if len(res.Msg.Notes) > 0 {
		text += "\n" + strings.Join(res.Msg.Notes, "\n")
	}
	d.tellQueued(ctx, caller, text, nil)
}

// queuedWhat names a queued ask for the caller's messages: a relay step, or a review round of the PR.
func queuedWhat(a *v1.Ask) string {
	if isQuestionAsk(a) {
		req := &v1.AskRequest{}
		if err := proto.Unmarshal(a.QueuedRequest, req); err == nil && req.Review != "" {
			return "review of " + req.Review
		}
		return "question"
	}
	if a.RelayStep > 0 {
		return fmt.Sprintf("relay step %d of PR #%d", a.RelayStep, a.PrNumber)
	}
	return fmt.Sprintf("review round of PR #%d", a.PrNumber)
}

// dropQueued gives a queued round up: the ask is finished with nobody asked, and the caller (nil: nobody to tell) is
// told why.
func (d *Daemon) dropQueued(ctx context.Context, a *v1.Ask, caller *v1.Agent, why string) {
	d.forgetQueuedSlot(a.Id)
	d.roomTold.Delete(a.Id)
	d.webTried.Delete(a.Id)
	text := fmt.Sprintf("[mesh asks %s] your queued %s did not start: %s.", a.Id, queuedWhat(a), strings.TrimRight(why, "."))
	d.tellQueued(ctx, caller, text, func(tx *store.Tx) error {
		cur, err := tx.GetAsk(a.Id)
		if err != nil || len(cur.QueuedRequest) == 0 {
			return err
		}
		cur.QueuedRequest = nil
		switch cur.Status {
		case v1.AskStatus_ASK_STATUS_QUEUED:
			cur.Status, cur.FinishedAt = v1.AskStatus_ASK_STATUS_FINISHED, timestamppb.New(tx.Now())
		case v1.AskStatus_ASK_STATUS_OPEN: // it failed while its members started: settle what it has, now
			cur.Starting = false
			_, err = d.finishIfDone(tx, cur) // its message goes to the same caller, who is rung below
			return err
		}
		return tx.PutAsk(cur)
	})
}

func (d *Daemon) tellQueued(ctx context.Context, caller *v1.Agent, text string, first func(*store.Tx) error) {
	var ring *v1.Message
	if err := d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		if first != nil {
			if err := first(tx); err != nil {
				return err
			}
		}
		if caller == nil {
			return nil
		}
		var err error
		ring, err = tellTx(tx, caller, text)
		return err
	}); err != nil {
		d.log.Warn("settling a queued review round", "err", err)
		return
	}
	d.ringMsg(ring)
}
