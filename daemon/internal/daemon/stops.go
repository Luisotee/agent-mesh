package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// An agent that can't answer: at a usage limit, or after a failed turn. agentStop is what an app says of it where the
// answer would be. The rest is a lead at its limit, which has no lead of its own to move it: one whose model nobody
// named goes on with another of its CLI, and any lead goes on with its own model once the limit ends (settleRoot).

// handsOff is a root the daemon never types to by itself: the user's own conversation, or another host's agent.
func handsOff(a *v1.Agent) bool {
	return a.Plain || a.Bridge || isAdopted(a) || a.RemoteId != ""
}

// rootLimit is what is kept of the limit a root is at (Meta, by its id).
type rootLimit struct {
	At time.Time `json:"at"`
	// Cut: the limit ended a turn, so there is something to go on with.
	Cut bool `json:"cut"`
	// Continued: the host has continued it and no turn has ended well since. Again: that turn met a limit that names no
	// end, so another try would most likely fail the same way.
	Continued bool `json:"continued,omitempty"`
	Again     bool `json:"again,omitempty"`
}

const rootLimitKey = "root-limit:"

func rootLimitOf(r store.Reader, agentID string) rootLimit {
	var l rootLimit
	if v, err := r.Meta(rootLimitKey + agentID); err == nil && v != "" {
		_ = json.Unmarshal([]byte(v), &l) // unreadable is unknown
	}
	return l
}

func putRootLimit(tx *store.Tx, agentID string, l rootLimit) error {
	b, err := json.Marshal(l)
	if err != nil {
		return err
	}
	return tx.PutMeta(rootLimitKey+agentID, string(b))
}

// noteRootLimit records that a root met a limit while in state `was`. A repeat at the limit it is already at says nothing new.
func noteRootLimit(tx *store.Tx, a *v1.Agent, was v1.AgentState, named bool) error {
	if a.Role != v1.AgentRole_AGENT_ROLE_ROOT || was == v1.AgentState_AGENT_STATE_LIMITED {
		return nil
	}
	had := rootLimitOf(tx.Reader, a.Id)
	return putRootLimit(tx, a.Id, rootLimit{At: tx.Now(), Again: had.Continued && !named,
		Cut: was != v1.AgentState_AGENT_STATE_IDLE})
}

// endRootLimit forgets a root's limit: a turn of its ended well.
func endRootLimit(tx *store.Tx, a *v1.Agent) error {
	if a.Role != v1.AgentRole_AGENT_ROLE_ROOT {
		return nil
	}
	if v, err := tx.Meta(rootLimitKey + a.Id); err != nil || v == "" {
		return nil // it was at none
	}
	return tx.PutMeta(rootLimitKey+a.Id, "")
}

// rootGoesOn is whether a root at its limit is continued once the limit ends: its turn was cut short or something waits
// for it, nobody stopped it since, and it was not continued to the same limit already.
func (d *Daemon) rootGoesOn(r store.Reader, a *v1.Agent) bool {
	l := rootLimitOf(r, a.Id)
	if handsOff(a) || a.SessionId == "" || l.At.IsZero() || l.Again {
		return false
	}
	// A person's act that is not a word to it: they stopped it, or refused it something. A word waits in its queue.
	if a.PersonAt != nil && a.PersonAt.AsTime().After(l.At) && a.PersonAt.AsTime().After(lastWord(r, a.Id).Add(time.Second)) {
		return false
	}
	if !l.Cut {
		unread, err := r.Inbox(a.Id, false)
		queued, qerr := r.QueuedPrompts(a.Id)
		if err != nil || qerr != nil || len(unread)+len(queued) == 0 {
			return false
		}
	}
	model, effort, _ := target(a)
	on, err := d.keepOrMove(r, a, model, effort)
	return err == nil && !on.moved() // on its own model only
}

// movesOffLimit is whether the daemon gives a root another model of its CLI by itself: while nobody named its model.
func (d *Daemon) movesOffLimit(a *v1.Agent) bool { return a.PinBy == "" && !handsOff(a) }

// offLimit is the model a root moves to by itself. The operator, and a root on a free model, go on with whatever has
// quota; another lead only with a model of its own tier, so its work doesn't go to a lesser one unasked.
func (d *Daemon) offLimit(r store.Reader, a *v1.Agent) (pickOn, bool) {
	if !d.movesOffLimit(a) {
		return pickOn{}, false
	}
	next, at := d.nextModel(r, a, a.Kind, d.freeModel(a.Kind, a.Model) || d.isSetupRun(r, a.RunId))
	return next, next.Model != "" && at.IsZero()
}

// goesOnAlone is whether a root at its limit needs nobody: it moves to another model, or goes on at the reset.
func (d *Daemon) goesOnAlone(r store.Reader, a *v1.Agent) bool {
	if _, ok := d.offLimit(r, a); ok && d.limitsAuto(r) == "switch" {
		return true
	}
	return d.rootGoesOn(r, a)
}

// settleRoot moves a root whose model nobody named off its limit, or continues a root whose limit has ended, in the same conversation.
func (d *Daemon) settleRoot(ctx context.Context, agentID, auto string) error {
	mu := d.agentLock(agentID)
	mu.Lock()
	defer mu.Unlock()
	moved := false
	err := d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error {
		a, err := tx.GetAgent(agentID)
		if err != nil || a.State != v1.AgentState_AGENT_STATE_LIMITED || a.PendingReopen != nil || a.SessionId == "" {
			return err
		}
		now := tx.Now()
		held, allHeld, known, err := d.limitHolds(tx.Reader, a, now)
		if err != nil {
			return err
		}
		if held.IsZero() && allHeld.IsZero() && !known {
			return d.holdUnrecorded(tx, a, now) // the next pass goes by it
		}
		model, effort, deny := target(a)
		body, why, account := "", "limit reset", a.Account
		if held.IsZero() && allHeld.IsZero() {
			if !d.rootGoesOn(tx.Reader, a) {
				return nil
			}
			body = fmt.Sprintf("Your usage limit has reset; you are back on %s, in the same conversation. Continue exactly where you stopped.", orDefaultModel(model))
			l := rootLimitOf(tx.Reader, a.Id)
			l.Continued = true
			if err := putRootLimit(tx, a.Id, l); err != nil {
				return err
			}
		} else {
			next, ok := d.offLimit(tx.Reader, a)
			if auto != "switch" || !ok {
				return nil
			}
			mode, _ := d.modeFor(tx.Reader, a.RunId, a.Repo)
			effort = d.effortForAgent(ctx, tx.Reader, a, a.Kind, next.Model, effort, mode)
			body = movedOffLimit(model, next.Model)
			why, model, account = "quota", next.Model, next.Account
		}
		if _, err := storeMessage(tx, a, v1.MessageType_MESSAGE_TYPE_INFO, body); err != nil {
			return err
		}
		if _, err := requestReopenOn(tx, a, model, effort, deny, why, "automatic: "+limitDetail(a), account); err != nil {
			return err
		}
		moved = true
		return tx.PutAgent(a)
	})
	if err == nil && moved {
		d.deliverSoon(agentID)
	}
	return err
}

// movedOffLimit is what an agent is told that goes on with another model after its own met a limit.
func movedOffLimit(was, now string) string {
	return fmt.Sprintf("Your previous model (%s) hit its usage limit; you are now on %s, in the same conversation. "+
		"Continue exactly where you stopped.", orDefaultModel(was), now)
}

// nextModel is the model of a CLI that an agent at its limit could go on with, on the login that has quota, by the picks
// and rules a new agent gets: its own tier first, then the lighter ones, which may be free or on another allowance. at is
// set when none has quota now: it is then the one that is back first, and when. Without `lighter`, its own tier alone.
func (d *Daemon) nextModel(r store.Reader, a *v1.Agent, kind string, lighter bool) (next pickOn, at time.Time) {
	pin := ""
	if kind == a.Kind && a.AccountPinned {
		pin = a.Account
	}
	now := d.now()
	there := proto.CloneOf(a) // what keeps it off free models is asked of the CLI it would go to
	there.Kind = kind
	freeOff, recording := d.freeOffAgent(r, there), d.recordingRun(r, a.RunId)
	route := orDefault(phaseRoute(a), "strong")
	own := levelOfTier(orDefault(d.levelOfRoute(r, a.Kind, route), "strong")) // a profile's is its base tier's
	for _, tier := range dedupe([]string{route, "strong", "mid", "light"}) {
		if level := levelOfTier(tier); tier != route && (level > own || !lighter && level < own) {
			continue
		}
		model, _, account, err := d.pickInJobOn(r, a.Repo, freeOff, kind, tier, "", "", "", a.Name, isReviewer(a), a.Job, pin, lean{})
		if err != nil || model == "" || recording && d.recordingTrainsModel(r, kind, model) {
			continue
		}
		until, _ := d.entryHold(r, kind, account, model, now)
		if until.IsZero() && (kind != a.Kind || model != a.Model || account != a.Account) {
			return pickOn{model, account}, time.Time{}
		}
		if !until.IsZero() && (at.IsZero() || until.Before(at)) {
			next, at = pickOn{model, account}, until
		}
	}
	return next, at
}

// agentStop is why an agent at a limit or after a failed turn can't answer, and what gets it going.
func (d *Daemon) agentStop(r store.Reader, actor *v1.Actor, a *v1.Agent) *v1.AgentStop {
	out := &v1.AgentStop{AgentId: a.Id, Detail: a.StateDetail}
	led := owesParent(a) // its lead is told of it, and settles it
	if a.State == v1.AgentState_AGENT_STATE_ERROR {
		out.SignIn, out.NeedsUser = authError(a.StateDetail) && a.RemoteId == "", !led
		return out
	}
	if a.RemoteId != "" {
		return out // its own host knows its limits, and settles them
	}
	now := d.now()
	if until, err := d.limitEnd(r, a, now); err == nil && !until.IsZero() {
		out.Until, out.UntilGuess = timestamppb.New(until), assumedHold(r, a, until)
	}
	auto := d.limitsAuto(r)
	if auto != "off" {
		out.GoesOn = led || a.PendingReopen != nil || d.rootGoesOn(r, a)
	}
	if !led && !a.Bridge && !isAdopted(a) {
		d.suggestNext(r, actor, a, out)
		if next, ok := d.offLimit(r, a); auto == "switch" && ok {
			// At the next pass, not at the reset.
			out.GoesOn, out.Until, out.NextKind, out.NextModel, out.NextAccount, out.NextNote, out.NextAt = true, nil, a.Kind, next.Model, next.Account, "", nil
		}
	}
	out.NeedsUser = !led && !out.GoesOn
	return out
}

// suggestNext fills in what an agent at its limit could go on with: its own CLI first, which keeps the conversation, then
// the others that can start here and that it may move to; when none has quota, the one that is back first.
func (d *Daemon) suggestNext(r store.Reader, actor *v1.Actor, a *v1.Agent, out *v1.AgentStop) {
	var soonest time.Time
	for _, kind := range dedupe(append([]string{a.Kind}, setupKinds...)) {
		note := ""
		if kind != a.Kind {
			if off, _ := d.kindFiltered(r, kind, "plan"); off || !d.usableCLI(kind) {
				continue
			}
			move, why, _ := d.choiceMove(r, actor, a, kind)
			if move == v1.ModelMove_MODEL_MOVE_REFUSED {
				continue
			}
			note = why
		}
		next, at := d.nextModel(r, a, kind, true)
		if next.Model == "" || (!at.IsZero() && !soonest.IsZero() && !at.Before(soonest)) {
			continue
		}
		out.NextKind, out.NextModel, out.NextNote, out.NextAccount, out.NextAt = kind, next.Model, note, "", nil
		if next.Account != a.Account || kind != a.Kind {
			out.NextAccount = next.Account
		}
		if at.IsZero() {
			return
		}
		soonest, out.NextAt = at, timestamppb.New(at)
	}
}

// assumedHold is whether the hold that ends at until is the daemon's own estimate: the CLI named no reset.
func assumedHold(r store.Reader, a *v1.Agent, until time.Time) bool {
	return slices.ContainsFunc([]string{a.Model, holdAll, holdFreeAll}, func(model string) bool {
		if model == holdFreeAll && a.Kind != opencode.Kind {
			return false
		}
		row, known, err := r.ModelHoldRow(a.Kind, a.Account, model)
		return err == nil && known && row.Assumed > 0 && row.Until.Equal(until)
	})
}
