package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/ids"
	"github.com/Luisotee/agent-mesh/daemon/internal/routing"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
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
	// Bare: the conversation holds the user's first question and nothing else, no answer and no tool. Looked: it was read
	// and held more (lookBare).
	Bare   bool `json:"bare,omitempty"`
	Looked bool `json:"looked,omitempty"`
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
// quota, at last with a free model that no rating recommends (lastFree); another lead only with a model of its own tier,
// so its work doesn't go to a lesser one unasked.
func (d *Daemon) offLimit(r store.Reader, a *v1.Agent) (pickOn, bool) {
	if !d.movesOffLimit(a) {
		return pickOn{}, false
	}
	next, at := d.nextModel(r, a, a.Kind, d.freeModel(a.Kind, a.Model) || d.isSetupRun(r, a.RunId))
	if next.Model != "" && at.IsZero() {
		return next, true
	}
	return d.lastFree(r, a, true)
}

// lastFree is a free OpenCode model with quota for the operator, or a root on a free model, once every model its tiers
// rank is at its limit: a rank leaves out the ones rated unsuitable for a lead's work, and one of those can still answer
// a question. The best at looking things up first. All rules on what may see the conversation hold (nextModel's), and one
// that read the knowledge store, a secret or a key never comes here, whatever training the user accepts. With
// alone, nobody is asked: then a root that has begun its work keeps off them all, and the operator off one the catalog
// recommends for nothing or doesn't know, whose terms may bar what it was told since the first question.
func (d *Daemon) lastFree(r store.Reader, a *v1.Agent, alone bool) (pickOn, bool) {
	setup := d.isSetupRun(r, a.RunId)
	if a.Kind != opencode.Kind || !setup && !d.freeModel(a.Kind, a.Model) || d.freeOffAgent(r, a) != "" || d.readStore(r, a) {
		return pickOn{}, false
	}
	if off, _ := d.kindFiltered(r, a.Kind, "plan"); off {
		return pickOn{}, false
	}
	// A chain the user wrote, or a profile of theirs, is all they want tried.
	route := orDefault(phaseRoute(a), "strong")
	if strings.HasPrefix(route, "@") {
		return pickOn{}, false
	}
	if chain, err := d.Setting(r, "tiers."+a.Kind+"."+route+".model"); err != nil || len(chain.([]any)) > 0 {
		return pickOn{}, false
	}
	bare, recording, now := rootLimitOf(r, a.Id).Bare, d.recordingRun(r, a.RunId), d.now()
	rated := map[string]settings.CatalogModel{}
	for _, m := range d.catalog(r) {
		if rt, ok := m.Routes[a.Kind]; ok {
			rated[rt.ID] = m
		}
	}
	best, top := "", -1
	for _, model := range d.expandChain(a.Kind, []string{opencode.FreeFamily}) {
		m, known := rated[model]
		if model == a.Model || m.Routes[a.Kind].NamedOnly || d.skipForJob(r, a.Kind, model, a.Job) || recording && d.recordingTrainsModel(r, a.Kind, model) {
			continue
		}
		if ok, _ := d.pickAllowed(r, a.Kind, model); !ok {
			continue
		}
		if until, _ := d.entryHold(r, a.Kind, a.Account, model, now); !until.IsZero() {
			continue
		}
		score := 0
		if known {
			score = catalogBreadth(m)
		}
		if alone && !bare && (!setup || score == 0) {
			continue
		}
		if known {
			score += 100 * int(routing.LevelOf(m.Fit[string(routing.Lookup)].Rating))
		}
		if score > top {
			best, top = model, score
		}
	}
	return pickOn{best, a.Account}, best != ""
}

// lookBare reads the conversation of a root at its limit for rootLimit.Bare, again at each pass while it is bare: the user
// may have written more since. One it can't read is not bare, nor is one that goes on from another agent's.
func (d *Daemon) lookBare(ctx context.Context, agentID string) {
	r := d.store.Read(ctx)
	a, err := r.GetAgent(agentID)
	if err != nil || a.Kind != opencode.Kind || a.SessionId == "" || !d.movesOffLimit(a) {
		return
	}
	was := rootLimitOf(r, a.Id)
	if was.At.IsZero() || was.Looked {
		return
	}
	bare := d.isBare(ctx, r, a)
	if was.Bare == bare && bare {
		return
	}
	if err := d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error {
		l := rootLimitOf(tx.Reader, a.Id)
		if l.At.IsZero() {
			return nil // over by now
		}
		l.Bare, l.Looked = bare, !bare
		return putRootLimit(tx, a.Id, l)
	}); err != nil {
		d.log.Warn("noting what a lead at its limit was told", "agent", a.Name, "err", err)
	}
}

func (d *Daemon) isBare(ctx context.Context, r store.Reader, a *v1.Agent) bool {
	if a.ResumedFromAgentId != "" || d.recordingRun(r, a.RunId) {
		return false
	}
	ad, err := d.rt.adapters.Get(a.Kind)
	if err != nil {
		return false
	}
	res, err := ad.ReadTranscript(ctx, connect.NewRequest(&adapterv1.ReadTranscriptRequest{SessionId: a.SessionId, Cwd: d.agentCwd(a), Env: d.agentEnv(a, ""), Offset: -1, Backward: true})) // back from the end: AtStart is then all of it
	if err != nil || !res.Msg.AtStart {
		return false
	}
	queued, qerr := r.QueuedPrompts(a.Id)
	mail, err := r.Inbox(a.Id, true)
	if err != nil || qerr != nil {
		return false
	}
	asked := len(queued)
	// Pending is the turn the limit cut: what it read and said is in the conversation as well.
	for _, e := range slices.Concat(res.Msg.Entries, res.Msg.Pending) {
		switch e.Kind {
		case v1.TranscriptKind_TRANSCRIPT_KIND_MESH: // a doorbell: what it is about is read with a tool, or is the task
		case v1.TranscriptKind_TRANSCRIPT_KIND_USER:
			if holdsFile(e.Text) {
				return false
			}
			asked++
		default:
			return false
		}
	}
	for _, m := range mail {
		switch {
		case m.TookOver != "", m.From.GetId() == meshActor.Id && m.Body == setupHello:
		case m.Type == v1.MessageType_MESSAGE_TYPE_TASK:
			if holdsFile(m.Body) {
				return false
			}
			asked++
		default:
			return false
		}
	}
	return asked <= 1
}

// holdsFile is whether a prompt may carry a file: one attached in an app, or named with "@", whose text OpenCode adds to
// the prompt without showing it.
func holdsFile(text string) bool {
	return strings.Contains(text, "@") || strings.Contains(text, "[file: ") || strings.Contains(text, "[image: ")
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
	if auto == "switch" {
		d.lookBare(ctx, agentID)
	}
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
		was, why, account := model, "limit reset", a.Account
		if held.IsZero() && allHeld.IsZero() {
			if !d.rootGoesOn(tx.Reader, a) {
				return nil
			}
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
			why, model, account = "quota", next.Model, next.Account
		}
		if err := storeTookOver(tx, a, was, model); err != nil {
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
	return fmt.Sprintf("Your previous model (%s) %s; you are now on %s, in the same conversation. "+
		"Continue exactly where you stopped.", orDefaultModel(was), modelHit(was), now)
}

// storeTookOver tells a root that `now` goes on after `was` met its limit (the same model: the limit is over), and the user,
// whose app draws it as one line. Several limits before an answer are one line, about the last. While the user's own
// first words still wait unread it rings for nothing: the doorbell carries those (carried).
func storeTookOver(tx *store.Tx, a *v1.Agent, was, now string) error {
	body := fmt.Sprintf("%s is at its usage limit, so you are on %s now, in the same conversation.", orDefaultModel(was), orDefaultModel(now))
	if isLocalModel(was) {
		body = fmt.Sprintf("%s %s, so you are on %s now, in the same conversation.", was, modelHit(was), orDefaultModel(now))
	}
	if was == now {
		body = fmt.Sprintf("Your usage limit is over: you are on %s again, in the same conversation.", orDefaultModel(now))
		if isLocalModel(now) {
			body = fmt.Sprintf("%s: you are on %s, in the same conversation.", modelBack(now), now)
		}
	}
	body += " Answer what the user wrote last, or go on exactly where you stopped. Say nothing about this change or this line."
	if _, err := dropHello(tx, a); err != nil {
		return err
	}
	unread, err := tx.Inbox(a.Id, false)
	if err != nil {
		return err
	}
	m := &v1.Message{Id: ids.New("m", 10), RunId: a.RunId, From: meshActor, ToId: a.Id, ToName: a.Name,
		Type: v1.MessageType_MESSAGE_TYPE_INFO, CreatedAt: timestamppb.New(tx.Now())}
	quiet := false
	for _, u := range unread {
		if u.TookOver != "" {
			m = u
		} else if u.Type == v1.MessageType_MESSAGE_TYPE_TASK {
			quiet = true
		}
	}
	m.Body, m.LimitModel, m.TookOver, m.Quiet, m.DeliveredAt = body, orDefault(was, "default"), orDefault(now, "default"), quiet, nil
	if err := tx.PutMessage(m); err != nil {
		return err
	}
	_, err = tx.AppendEvent(&v1.Event{RunId: a.RunId, AgentId: a.Id, Payload: &v1.Event_MessageSent{MessageSent: &v1.MessageSent{Message: m}}})
	return err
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
	if isLocalModel(a.Model) {
		out.Until, out.UntilGuess = nil, false // no limit with an end: Detail says why, and it goes on once the model loads
	}
	auto := d.limitsAuto(r)
	if auto != "off" {
		out.GoesOn = led || a.PendingReopen != nil || d.rootGoesOn(r, a)
	}
	if !led && !a.Bridge && !isAdopted(a) {
		d.suggestNext(r, actor, a, out)
		if out.NextModel == "" || out.NextAt != nil {
			if last, ok := d.lastFree(r, a, false); ok {
				out.NextKind, out.NextModel, out.NextAccount, out.NextNote, out.NextAt = a.Kind, last.Model, "", "", nil
			}
		}
		if next, ok := d.offLimit(r, a); auto == "switch" && ok {
			// At the next pass, not at the reset.
			out.Switching = true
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
