package daemon

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"connectrpc.com/connect"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
	termv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/term/v1"
	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/inputbox"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// ── doorbells ──
//
// A message is stored first; the doorbell only tells the agent to read it (design §3). Delivery is a guarantee
// the daemon keeps by checking, not by typing once: a doorbell is "delivered" only when the agent is known to
// have taken it, and until then it is retried, never typed into a human's draft, and never typed at a dialog.
//
//   - The lane: a Claude agent that takes cross-session messages gets the doorbell written into its inbox socket
//     (adapter DeliverNative); anything else, or a socket whose frame wasn't taken, gets it typed.
//   - Confirmation: every doorbell carries a `(ref <token>)` and is confirmed by the agent's next sign of life
//     (a turn, any activity after the ring), by the agent reading the messages, or by its ref showing above the
//     input box. A typed doorbell is confirmed by activity only once the agent has left its prompt (a state
//     still at the prompt may be a late event of the last turn, so there the ref on the screen decides). Not confirmed within `delivery.confirm_after`,
//     it is rung again (up to `delivery.ring_tries`, the socket write and the typed ones together), then given
//     up with one DoorbellFailed event. A given-up doorbell is rung once more when the agent's state next changes,
//     when it is seen at its prompt with an empty box (if no try saw one), and after a growing backoff
//     (`delivery.ring_again_after`, doubled at each give-up): an agent that stays quiet is not left with unread mail.
//   - The draft: a typed doorbell first reads the input box (adapter ReadInputBox). Typed text that isn't one of
//     our doorbells holds it; anything unclear (even no box at all) types on a first try, as bin/mesh does, but a
//     retry types only into a box it can read as empty, so a second Enter never lands on a dialog.
//   - The Enter: every typed line (a doorbell, a prompt, a reset's /clear and bootstrap) is followed by a read of the
//     box (`confirmSubmitted`, chat.go), and while the box still holds that line Enter is pressed again, a few times
//     with growing waits: the Enter is lost when the CLI is slow or takes the burst as a paste. A reset is done only
//     after that; a line never submitted fails it with the reason.

// redeliverWindow is how long before its process went away a message's delivery still counts as the doorbell of a
// process that never read it: a turn can start on a doorbell (a hook fires, so it is "delivered via turn") and the
// process be killed before the agent runs `mesh inbox`. Older unread mail was taken and ignored by a process that
// lived on: it is not undelivered by the exit (a stopped agent is not rung anyway), but the process that replaces
// this one is rung for all of it (undeliverAllUnread).
const redeliverWindow = 2 * time.Minute

// ringAgainCap is the longest backoff before a given-up doorbell is rung once more.
const ringAgainCap = 4 * time.Hour

// undeliverLost makes the messages the agent's last process took a doorbell for, and never read, undelivered again, so
// the process that replaces it is rung for them (a resume, a start that reaches idle: `Undelivered`).
func undeliverLost(tx *store.Tx, agentID string) error {
	_, err := tx.UndeliverUnread(agentID, tx.Now().Add(-redeliverWindow))
	return err
}

// undeliverAllUnread makes every unread message of an agent undelivered, for a new process that was never rung for
// any of it (a reopen: a resume, a restart, a model switch). The mail it had been rung for by the process before is
// included, however long ago: that process is gone and the new one has read nothing.
func undeliverAllUnread(tx *store.Tx, agentID string) error {
	_, err := tx.UndeliverUnread(agentID, time.Unix(0, 0))
	return err
}

// ring is a doorbell in flight for one agent. Its fields are read and written only under the agent's lock.
type ring struct {
	terminalID string
	token      string
	at         time.Time       // taken before the text was typed or the frame written: activity after it is the doorbell's
	lastTry    time.Time       // the last try, counted or not: confirm_after runs from it
	msgIDs     []string        // the messages it announced
	quietIDs   map[string]bool // announced quiet messages: reading them is no sign the doorbell was taken
	lane       string          // "socket" or "pty"
	attempts   int             // doorbells typed or written, and tries that found the box unreadable
	typed      bool            // a doorbell has been typed into the terminal by this ring (a retry is stricter)
	first      bool            // it carried the protocol pointer
	carried    []string        // the messages it said in full (carried): read once the turn ends well

	failed         bool      // given up: nothing more is typed until the agent's activity moves, or it is rung once more (settle)
	failedActivity time.Time // its last activity when it was given up
	failedAt       time.Time // when it was last given up: the backoff runs from it
	givenUp        int       // how many times this ring was given up: each doubles the backoff
	sawEmpty       bool      // a try read the box as empty: the "seen at its prompt" trigger has had its turn
	probedAt       time.Time // when a given-up ring last read the box to look for an empty one (givenUpAgain)
}

// givenUpInfo is a copy of what the overview says of an agent whose doorbell was given up, kept under rt.mu (a ring
// is read only under the agent's lock, which a slow delivery holds for seconds).
type givenUpInfo struct {
	terminalID string
	messages   int
	tries      int
	again      time.Time // when the backoff rings it once more; zero when delivery.ring_again_after is 0
	onEmpty    bool      // it is also rung once more as soon as its box reads empty
}

// held is a doorbell kept back by a human's draft.
type held struct {
	since   time.Time
	alerted bool
}

// settled is what checking a ring found.
type settled int

const (
	stillWaiting settled = iota // not confirmed, not yet due: nothing to do now
	ringEnded                   // the doorbell got through (its messages are marked delivered), or was given up on: ring afresh for what is left
	retryDue                    // not confirmed in time: ring again from the same ring
)

// deliverSoon rings an agent's doorbell for its undelivered messages, once it is at its prompt (atPrompt). A run
// already queued for the agent covers a trigger that arrives meanwhile: a host that is slow to answer can't pile
// up a goroutine per tick.
func (d *Daemon) deliverSoon(agentID string) {
	noTerm := d.rt.term == nil
	if noTerm && d.store == nil {
		return
	}
	d.rt.mu.Lock()
	if d.rt.deliverQueued[agentID] {
		d.rt.mu.Unlock()
		return
	}
	d.rt.deliverQueued[agentID] = true
	d.rt.mu.Unlock()
	// In bgWG, and ended by the daemon's stop: close() closes the store only once it has returned.
	started := d.goBG(func() {
		ctx, cancel := d.stopCtx()
		defer cancel()
		if noTerm {
			// Adopted sessions deliver without a terminal host; every other agent needs d.rt.term.
			// The read waits for a store slot after any transaction this was called from returns.
			if a, err := d.store.Read(ctx).GetAgent(agentID); err != nil || !isAdopted(a) {
				d.rt.mu.Lock()
				delete(d.rt.deliverQueued, agentID)
				d.rt.mu.Unlock()
				return
			}
		}
		if err := d.deliver(ctx, agentID); err != nil && ctx.Err() == nil {
			d.log.Warn("doorbell", "agent", agentID, "err", err)
		}
	})
	if !started {
		d.rt.mu.Lock()
		delete(d.rt.deliverQueued, agentID)
		d.rt.mu.Unlock()
	}
}

// agentLock is held by whatever types into an agent's terminal or replaces it: a doorbell, a reopen, a stop.
func (d *Daemon) agentLock(agentID string) *sync.Mutex {
	d.rt.mu.Lock()
	defer d.rt.mu.Unlock()
	mu := d.rt.delivering[agentID]
	if mu == nil {
		mu = &sync.Mutex{}
		d.rt.delivering[agentID] = mu
	}
	return mu
}

func (d *Daemon) worktreeLock(worktree string) *sync.Mutex {
	d.rt.mu.Lock()
	defer d.rt.mu.Unlock()
	if d.rt.worktrees == nil {
		d.rt.worktrees = map[string]*sync.Mutex{}
	}
	mu := d.rt.worktrees[worktree]
	if mu == nil {
		mu = &sync.Mutex{}
		d.rt.worktrees[worktree] = mu
	}
	return mu
}

// hasRing reports whether an agent has a doorbell in flight: a hook that reports its activity then checks it
// at once, instead of at the next tick.
func (d *Daemon) hasRing(agentID string) bool {
	d.rt.mu.Lock()
	defer d.rt.mu.Unlock()
	return d.rt.rings[agentID] != nil
}

// doorbellsInFlight are the agents with a doorbell not taken yet, those given up on left out.
func (d *Daemon) doorbellsInFlight() map[string]bool {
	d.rt.mu.Lock()
	defer d.rt.mu.Unlock()
	out := map[string]bool{}
	for id := range d.rt.rings {
		if _, gaveUp := d.rt.givenUp[id]; !gaveUp {
			out[id] = true
		}
	}
	return out
}

func (d *Daemon) ringOf(agentID string) *ring {
	d.rt.mu.Lock()
	defer d.rt.mu.Unlock()
	return d.rt.rings[agentID]
}

func (d *Daemon) setRing(agentID string, rg *ring) {
	d.rt.mu.Lock()
	defer d.rt.mu.Unlock()
	delete(d.rt.givenUp, agentID) // a new ring, or none, is not a given-up one (giveUp records it after)
	if rg == nil {
		delete(d.rt.rings, agentID)
		return
	}
	d.rt.rings[agentID] = rg
}

// deliver brings an agent up to date: a pending reopen first (the messages it was asked with are for the new
// process), then the doorbell in flight (confirmed, due again, or still waiting), else a doorbell for its
// undelivered messages once it is at its prompt (atPrompt).
func (d *Daemon) deliver(ctx context.Context, agentID string) error {
	mu := d.agentLock(agentID)
	mu.Lock()
	defer mu.Unlock()
	// A trigger from here on queues one more run: those waiting on the lock are covered by this one.
	d.rt.mu.Lock()
	delete(d.rt.deliverQueued, agentID)
	d.rt.mu.Unlock()

	r := d.store.Read(ctx)
	a, err := r.GetAgent(agentID)
	if err != nil {
		return err
	}
	if held, err := d.resetStep(ctx, a); held || err != nil {
		return err // a root's reset first: no doorbell is typed into a root that is being reset
	}
	if asleep(a) {
		return d.wakeAsleep(ctx, a) // finished before a restart: started again when something waits for it
	}
	if d.localWakeStep(ctx, a) {
		return nil // its local engine is starting: a compaction, the reopen and the doorbell wait for it (deliverLocal rings again)
	}
	// While another agent's turn has its local engine's slot, neither a compaction nor a doorbell starts a turn here
	// (retryDoorbells rings again). A prompt the user queued is still typed: they chose to send it.
	seat := true
	if d.ringOf(agentID) == nil {
		var release func()
		seat, release = d.claimLocalSeat(ctx, a)
		defer release()
	}
	if seat {
		if held, err := d.compactStep(ctx, a); held || err != nil {
			return err // a compaction first: the reopen and the doorbell wait for it
		}
	}
	if isAdopted(a) {
		return d.deliverAdopted(ctx, a) // a session of the user's own: one frame into its socket, no ring to follow
	}
	if a.PendingReopen != nil {
		return d.reopen(ctx, a)
	}
	if stopped(a) {
		// A stopped process takes no doorbell: its exit moved the activity, but no turn took it. The ring goes with
		// the process, and the messages stay undelivered, so a resume (or a start that reaches idle) rings them.
		d.setRing(agentID, nil)
		return nil
	}
	rg := d.ringOf(agentID)
	if rg != nil && rg.terminalID != a.TerminalId {
		d.setRing(agentID, nil) // a ring of a process that is gone: its doorbell was typed to nobody
		rg = nil
	}
	if a.TerminalId == "" || d.rt.term == nil {
		return nil
	}
	msgs, err := r.Undelivered(agentID)
	if err != nil {
		return err
	}
	var reading *adapterv1.ReadInputBoxResponse
	if rg != nil {
		var outcome settled
		outcome, msgs, reading, err = d.settle(ctx, a, rg, msgs)
		if err != nil {
			return err
		}
		switch outcome {
		case stillWaiting:
			d.tryBusyNoticeOpenCode(ctx, a, msgs, rg) // a new answer mid-ring still reaches a busy OpenCode agent (busynotice.go)
			return nil
		case ringEnded:
			rg = nil
		}
	}
	if rg == nil {
		if slices.ContainsFunc(msgs, isHello) {
			var dropped string
			if err := d.store.Write(ctx, nil, "", func(tx *store.Tx) (err error) {
				dropped, err = dropHello(tx, a)
				return err
			}); err != nil {
				return err
			}
			msgs = slices.DeleteFunc(msgs, func(m *v1.Message) bool { return m.Id == dropped })
		}
		msgs = ringable(msgs)
	}
	// The user's own queued prompts go before the doorbells, when no doorbell is in flight: the user is watching, and
	// a doorbell only says to read the inbox, which the turn after does as well.
	if d.promptInFlight(a) {
		return nil // a prompt just typed hasn't started its turn: nothing goes in after it until it does
	}
	if rg == nil && takesDoorbell(a.State) {
		if typed, err := d.typeQueuedPrompt(ctx, a); typed || err != nil {
			return err
		}
	}
	if len(msgs) == 0 {
		d.setRing(agentID, nil)
		d.clearHold(agentID)
		return nil
	}
	if !seat {
		return nil
	}
	if !takesDoorbell(a.State) {
		d.tryBusyNoticeOpenCode(ctx, a, msgs, rg) // OpenCode learns of it in its running turn; other CLIs at their next tool hook (busynotice.go)
		return nil
	}
	_, err = d.ringAgent(ctx, a, msgs, rg, reading)
	return err
}

// settle checks the doorbell in flight against what the agent did since. It returns the messages still to
// announce (the ring's own that were confirmed are marked delivered and left out), and for a retry the screen it
// read, so the retry doesn't read it twice.
func (d *Daemon) settle(ctx context.Context, a *v1.Agent, rg *ring, msgs []*v1.Message) (settled, []*v1.Message, *adapterv1.ReadInputBoxResponse, error) {
	announced := map[string]bool{}
	for _, id := range rg.msgIDs {
		announced[id] = true
	}
	unread := map[string]*v1.Message{}
	var rest, mine []*v1.Message
	for _, m := range msgs {
		unread[m.Id] = m
		if announced[m.Id] {
			mine = append(mine, m)
		} else {
			rest = append(rest, m)
		}
	}
	// The agent read what it was rung about, before or without any other sign (a given-up doorbell included): what
	// it read is delivered (via "read"), what it didn't is still to announce, with the rest. A quiet message
	// folded by a newer quiet alert is marked read without the agent reading it, so it proves nothing. A ring that
	// announced only quiet ids (a manual ring) ends when every announced id is gone from unread, without crediting
	// a quiet id as a read.
	var readIDs []*v1.Message
	allGone := len(rg.msgIDs) > 0
	for _, id := range rg.msgIDs {
		if unread[id] == nil {
			if !rg.quietIDs[id] {
				readIDs = append(readIDs, &v1.Message{Id: id, RunId: a.RunId, ToId: a.Id})
			}
		} else {
			allGone = false
		}
	}
	if len(readIDs) > 0 {
		if err := d.markDelivered(ctx, readIDs, "read", rg.attempts); err != nil {
			return stillWaiting, msgs, nil, err
		}
		d.endRing(a.Id, rg, false) // a read says nothing of the protocol pointer the doorbell carried
		return ringEnded, append(mine, rest...), nil, nil
	}
	if allGone {
		d.endRing(a.Id, rg, false)
		return ringEnded, append(mine, rest...), nil, nil
	}
	// A given-up doorbell waits for a sign the agent's state moved, or for a message it hasn't been rung about; and
	// meanwhile it is tried once more when the agent is seen at its prompt with an empty box, or after the backoff.
	if rg.failed {
		if len(ringable(rest)) == 0 && sameInstant(a.LastActivity, rg.failedActivity) {
			return d.givenUpAgain(ctx, a, rg, msgs)
		}
		d.setRing(a.Id, nil)
		return ringEnded, msgs, nil, nil
	}
	// Activity after the ring, never one from before it: a late event of the previous turn can't confirm it.
	// It needs more than that, for a frame as for a typed doorbell: the agent must also have left its prompt, as a
	// late or polled event can move the activity with the doorbell not taken. (Reading the screen decides the rest.)
	if a.LastActivity != nil && a.LastActivity.AsTime().After(rg.at) {
		if !atPrompt(a.State) {
			via := "turn"
			if rg.lane == "socket" {
				via = "socket"
			}
			return ringEnded, rest, nil, d.confirm(ctx, a, rg, mine, via)
		}
		// Back at the prompt (or never left it): the ref above the box says whether the doorbell was taken.
		if reading := d.readInputBox(ctx, a, rg.token); reading != nil && reading.TokenAbove > 0 {
			return ringEnded, rest, nil, d.confirm(ctx, a, rg, mine, "screen")
		}
	}
	confirmAfter, err := d.secondsSetting(ctx, "delivery.confirm_after")
	if err != nil {
		return stillWaiting, msgs, nil, err
	}
	if d.now().Sub(rg.lastTry) < confirmAfter {
		return stillWaiting, msgs, nil, nil
	}
	maxTries, err := d.intSetting(ctx, "delivery.ring_tries")
	if err != nil {
		return stillWaiting, msgs, nil, err
	}
	if rg.lane == "socket" {
		// A session that took the frame is busy with it, and a turn that calls no tool fires no hook until it
		// ends: while the terminal is drawing, wait longer before taking the frame for lost (typing a second
		// doorbell into a busy agent would cost it a turn on an empty inbox).
		if d.now().Sub(rg.at) < 3*confirmAfter && d.drawingSince(ctx, rg.terminalID, rg.at) {
			return stillWaiting, msgs, nil, nil
		}
		// The frame was written and nothing came of it: a policy the daemon can't read holds it, or the session
		// never took it. Type it from now on, for this terminal.
		d.rt.mu.Lock()
		d.rt.nativeOff[rg.terminalID] = d.now().Add(nativeOffFor)
		d.rt.mu.Unlock()
		d.log.Warn("doorbell written to the inbox socket and not taken; typing doorbells to this terminal for a while", "agent", a.Name, "for", nativeOffFor)
		rg.lane, rg.typed = "pty", false
		if rg.attempts >= maxTries {
			return stillWaiting, msgs, nil, d.giveUp(ctx, a, rg)
		}
		return retryDue, msgs, nil, nil
	}
	reading := d.readInputBox(ctx, a, rg.token)
	if reading != nil && reading.TokenAbove > 0 {
		return ringEnded, rest, nil, d.confirm(ctx, a, rg, mine, "screen")
	}
	if rg.attempts >= maxTries {
		return stillWaiting, msgs, nil, d.giveUp(ctx, a, rg)
	}
	return retryDue, msgs, reading, nil
}

// givenUpAgain decides, at each pass over a given-up doorbell, whether to ring once more: at most once per
// `delivery.confirm_after`, and only at a prompt that takes a doorbell. It does when the box reads empty (looked at
// right after the give-up and then every quarter of the backoff) and no earlier try of this ring saw it empty (the
// tries went to a box that could not be read: an OpenCode agent still starting),
// or when the backoff has passed (`delivery.ring_again_after`, doubled at each give-up, up to ringAgainCap; 0 turns
// both off). It returns retryDue for one more try: the stored ring stays given up until ringAgent replaces it, so a
// pass that doesn't reach it (a prompt in flight, a draft, a typing user) leaves it as it was, and a ring a try
// misses is given up again after that one try.
func (d *Daemon) givenUpAgain(ctx context.Context, a *v1.Agent, rg *ring, msgs []*v1.Message) (settled, []*v1.Message, *adapterv1.ReadInputBoxResponse, error) {
	if !takesDoorbell(a.State) {
		return stillWaiting, msgs, nil, nil
	}
	base, err := d.secondsSetting(ctx, "delivery.ring_again_after")
	if err != nil || base <= 0 {
		return stillWaiting, msgs, nil, err
	}
	confirmAfter, err := d.secondsSetting(ctx, "delivery.confirm_after")
	if err != nil {
		return stillWaiting, msgs, nil, err
	}
	now := d.now()
	if now.Sub(rg.lastTry) < confirmAfter {
		return stillWaiting, msgs, nil, nil
	}
	rg.lastTry = now
	maxTries, err := d.intSetting(ctx, "delivery.ring_tries")
	if err != nil {
		return stillWaiting, msgs, nil, err
	}
	// The box is read when the backoff is due, and, while no try saw it empty, to look for an empty one: right after
	// the give-up, then every quarter of the backoff (a screen read is not free, and a given-up agent may sit for hours).
	again := ringAgainAt(rg, base)
	due := !now.Before(again)
	// Only a ring a typed try went to a box that could not be read: a socket-only ring never looked at the box, so
	// an empty box now is no new sign, and the typed fallback it would ring is past the tries the cap allowed.
	probe := rg.typed && !rg.sawEmpty && now.Sub(rg.probedAt) >= max(confirmAfter, again.Sub(rg.failedAt)/4)
	if !due && !probe {
		return stillWaiting, msgs, nil, nil
	}
	reading := d.readInputBox(ctx, a, rg.token)
	if probe {
		rg.probedAt = now
	}
	if !due && reading.GetBox() != adapterv1.InputBox_INPUT_BOX_EMPTY {
		return stillWaiting, msgs, nil, nil
	}
	if maxTries > 1 {
		rg.attempts = maxTries - 1 // one try: a miss gives up again, and the backoff doubles
	}
	d.log.Debug("ringing a given-up doorbell once more", "agent", a.Name, "givenUp", rg.givenUp)
	return retryDue, msgs, reading, nil
}

// ringAgainAt is when the backoff rings a given-up doorbell once more: base, doubled at each earlier give-up.
func ringAgainAt(rg *ring, base time.Duration) time.Time {
	wait := base
	for i := 1; i < rg.givenUp && wait < ringAgainCap; i++ {
		wait *= 2
	}
	return rg.failedAt.Add(min(wait, ringAgainCap))
}

// givenUpOf is what the overview says of an agent whose doorbell was given up, if it was.
func (d *Daemon) givenUpOf(a *v1.Agent) (givenUpInfo, bool) {
	d.rt.mu.Lock()
	defer d.rt.mu.Unlock()
	g, ok := d.rt.givenUp[a.Id]
	return g, ok && g.terminalID == a.TerminalId
}

// giveUp ends the tries: one DoorbellFailed event, and nothing more typed until the agent's activity moves or
// givenUpAgain rings it once more. The ring is marked given up only once the event is written, so a failed write is
// tried again on the next pass. When an agent that has not yet run a turn and is not a root or chat never took its
// first doorbell, the parent is alerted and the agent is relaunched once (a fresh conversation when it had none): a
// process whose CLI never came up is replaced once; a second miss on the relaunched process tells the parent once
// and leaves it alone.
func (d *Daemon) giveUp(ctx context.Context, a *v1.Agent, rg *ring) error {
	var alert *v1.Message
	relaunch := false
	nextMisses := 0
	if err := d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error {
		cur, err := tx.GetAgent(a.Id)
		if err != nil {
			return err
		}
		if _, err := tx.AppendEvent(&v1.Event{RunId: cur.RunId, AgentId: cur.Id, Payload: &v1.Event_DoorbellFailed{
			DoorbellFailed: &v1.DoorbellFailed{MessageIds: rg.msgIDs, Tries: int32(rg.attempts),
				Reason: "the agent never took the doorbell"}}}); err != nil {
			return err
		}
		if !rg.first || cur.HadTurn || cur.Plain || cur.Role == v1.AgentRole_AGENT_ROLE_ROOT ||
			cur.TerminalId != rg.terminalID || cur.PendingReopen != nil || stopped(cur) {
			return nil
		}
		d.rt.mu.Lock()
		misses := d.rt.relaunched[cur.Id]
		d.rt.mu.Unlock()
		if misses >= 2 {
			return nil
		}
		relaunch = misses == 0
		text := fmt.Sprintf("%s never took its first doorbell after %d tries (its CLI never came up); the daemon is relaunching it",
			cur.Name, rg.attempts)
		nextMisses = 1
		if !relaunch {
			text = fmt.Sprintf("%s never took its first doorbell after %d tries even after a relaunch (its CLI never came up); relaunched once already: retire it and spawn again, or `mesh switch` it",
				cur.Name, rg.attempts)
			nextMisses = 2
		}
		if alert, err = d.alertParentTx(tx, cur, "doorbell", text, rg.at, relaunch); err != nil {
			return err
		}
		if !relaunch {
			return nil
		}
		if _, err := requestReopenWith(tx, cur, cur.Model, cur.Effort, cur.DenyEdits, "relaunch",
			"its CLI never came up to take its first doorbell", cur.SessionId == ""); err != nil {
			return err
		}
		return tx.PutAgent(cur)
	}); err != nil {
		return err
	}
	if nextMisses > 0 {
		d.rt.mu.Lock()
		d.rt.relaunched[a.Id] = nextMisses
		d.rt.mu.Unlock()
	}
	rg.failed, rg.failedActivity, rg.failedAt = true, instant(a.LastActivity), d.now()
	rg.givenUp++
	info := givenUpInfo{terminalID: rg.terminalID, messages: len(rg.msgIDs), tries: rg.attempts, onEmpty: rg.typed && !rg.sawEmpty}
	if base, err := d.secondsSetting(ctx, "delivery.ring_again_after"); err == nil && base > 0 {
		info.again = ringAgainAt(rg, base)
	}
	d.rt.mu.Lock()
	d.rt.givenUp[a.Id] = info
	d.rt.mu.Unlock()
	d.ringMsg(alert)
	if relaunch {
		d.deliverSoon(a.Id)
	}
	return nil
}

func instant(t interface{ AsTime() time.Time }) time.Time {
	if t == nil {
		return time.Time{}
	}
	return t.AsTime()
}

func sameInstant(t interface{ AsTime() time.Time }, at time.Time) bool {
	return instant(t).Equal(at)
}

// confirm marks the ring's messages delivered, once the doorbell is known to have got through, and ends the ring.
func (d *Daemon) confirm(ctx context.Context, a *v1.Agent, rg *ring, msgs []*v1.Message, via string) error {
	// Marked first: a write that fails keeps the ring, and the next pass confirms it again, not rings a duplicate.
	if err := d.markDelivered(ctx, msgs, via, rg.attempts); err != nil {
		return err
	}
	d.endRing(a.Id, rg, true)
	return nil
}

// endRing ends a ring. introduced says the agent took the doorbell (a turn, a frame, its ref on the screen), so the
// protocol it named is now known to that process; a read doesn't say so, and the pointer is sent again.
func (d *Daemon) endRing(agentID string, rg *ring, introduced bool) {
	d.setRing(agentID, nil)
	d.clearHold(agentID)
	d.rt.mu.Lock()
	delete(d.rt.relaunched, agentID) // it took or read a doorbell: it recovered
	if introduced && rg.first {
		d.rt.introduced[rg.terminalID] = true
	}
	if introduced && len(rg.carried) > 0 {
		d.rt.carried[agentID] = append(d.rt.carried[agentID], rg.carried...)
	}
	d.rt.mu.Unlock()
}

func (d *Daemon) markDelivered(ctx context.Context, msgs []*v1.Message, via string, tries int) error {
	if len(msgs) == 0 {
		return nil
	}
	return d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		for _, m := range msgs {
			// Only the delivery time is written, on the row as it is now: the agent may have read the message
			// since the snapshot above, and a stale copy would make it unread again.
			if err := tx.MarkDelivered(m.Id); err != nil {
				return err
			}
			if _, err := tx.AppendEvent(&v1.Event{RunId: m.RunId, AgentId: m.ToId, Payload: &v1.Event_MessageDelivered{
				MessageDelivered: &v1.MessageDelivered{MessageId: m.Id, Via: via, Tries: int32(tries)}}}); err != nil {
				return err
			}
		}
		return nil
	})
}

type ringOutcome struct {
	rung  bool
	via   string // "socket" or "pty"
	error string // "human_draft", "user_typing", "no_input_box", or ""
}

// ringAgent rings for msgs: into the agent's inbox socket where it takes one, else typed into its terminal,
// unless a user is typing or a draft is in its box. prev is the ring a retry continues, nil for a first try.
func (d *Daemon) ringAgent(ctx context.Context, a *v1.Agent, msgs []*v1.Message, prev *ring, reading *adapterv1.ReadInputBoxResponse) (ringOutcome, error) {
	rg := &ring{terminalID: a.TerminalId, token: ringToken(), lane: "pty"}
	if prev != nil {
		rg.attempts, rg.typed = prev.attempts, prev.typed
		rg.givenUp, rg.failedAt, rg.sawEmpty = prev.givenUp, prev.failedAt, prev.sawEmpty
	}
	for _, m := range msgs {
		rg.msgIDs = append(rg.msgIDs, m.Id)
		if m.Quiet {
			if rg.quietIDs == nil {
				rg.quietIDs = map[string]bool{}
			}
			rg.quietIDs[m.Id] = true
		}
	}
	d.rt.mu.Lock()
	rg.first = !d.rt.introduced[a.TerminalId]
	d.rt.mu.Unlock()
	forget, sent := func() {}, false
	if atPrompt(a.State) {
		forget = d.recordTurnStart(ctx, a) // before the doorbell's turn can change a file
	}
	// A held doorbell is tried again and again: a try that sends nothing keeps no snapshot.
	defer func() {
		if !sent {
			forget()
		}
	}()
	line := Doorbell(msgs, rg.token)
	said := d.carried(a, msgs)
	if said != nil {
		line = carriedLine(said, rg.token)
		for _, m := range msgs {
			if m.Id == said.Id || m.TookOver != "" {
				rg.carried = append(rg.carried, m.Id)
			}
		}
	}
	if rg.first {
		line += d.protocolPointer(a)
	}

	// A doorbell nothing has typed yet goes into the inbox socket where the agent takes one: it never touches the
	// input box, so a user typing or a draft don't hold it.
	if !rg.typed {
		at := d.now()
		if ok, reason := d.deliverNative(ctx, a, line); ok {
			rg.at, rg.lastTry, rg.lane = at, at, "socket"
			rg.attempts++
			d.setRing(a.Id, rg)
			d.clearHold(a.Id)
			sent = true
			d.noteUserWrote(ctx, said.GetFrom(), a.Id)
			return ringOutcome{rung: true, via: "socket"}, nil
		} else if reason != "" {
			d.log.Debug("doorbell not written to the inbox socket", "agent", a.Name, "reason", reason)
		}
	}

	// Never type into what a user is typing: while a client that can type has typed lately, the doorbell waits
	// (retryDoorbells rings it once they pause).
	if typing, err := d.userTyping(ctx, a.TerminalId); err != nil {
		return ringOutcome{}, err
	} else if typing {
		return ringOutcome{error: "user_typing"}, nil
	}
	if reading == nil {
		reading = d.readInputBox(ctx, a, rg.token)
	}
	text := strings.TrimSpace(reading.GetText())
	rg.sawEmpty = rg.sawEmpty || reading.GetBox() == adapterv1.InputBox_INPUT_BOX_EMPTY
	rg.at = d.now() // before anything is typed: activity after it is this doorbell's
	rg.lastTry = rg.at
	switch {
	case reading.GetBox() == adapterv1.InputBox_INPUT_BOX_TYPED && !strings.HasPrefix(text, inputbox.DoorbellPrefix):
		// A human's draft: positively seen, so the doorbell waits for it to go.
		d.noteHold(ctx, a, msgs, text)
		return ringOutcome{error: "human_draft"}, nil
	case reading.GetBox() == adapterv1.InputBox_INPUT_BOX_TYPED:
		// Our own doorbell, typed and not submitted: Enter submits it, typing another after it would fuse two.
		d.clearHold(a.Id)
		if err := d.pressEnter(ctx, a.TerminalId); err != nil {
			return ringOutcome{}, err
		}
		// The text submitted is an earlier try's (or an earlier daemon's): its token is the one to look for.
		if m := refInText.FindStringSubmatch(text); m != nil {
			rg.token = m[1]
		} else if prev != nil {
			rg.token = prev.token
		}
	case reading.GetBox() != adapterv1.InputBox_INPUT_BOX_EMPTY && rg.typed:
		// A retry into a screen that shows no readable box (a dialog, an alternate screen): count the try and
		// wait, so Enter never lands on a dialog.
		if prev.failed {
			// The one more try of a given-up doorbell: nothing was typed, so the ring is never un-failed (its old `at`
			// would let unrelated activity confirm mail nobody was rung for). It is given up again, and the backoff doubles.
			prev.attempts++
			return ringOutcome{error: "no_input_box"}, d.giveUp(ctx, a, prev)
		}
		rg.token, rg.first = prev.token, prev.first // the doorbell still to be found is the earlier one
		rg.at = prev.at                             // nothing was typed: activity after the doorbell typed still confirms it
		rg.attempts++
		d.setRing(a.Id, rg)
		return ringOutcome{error: "no_input_box"}, nil
	default:
		d.clearHold(a.Id)
		// The Enter that was swallowed is pressed again here; a doorbell still in the box after the tries is the
		// ring's to retry (it finds its own text in the box and presses Enter), so that is not an error.
		if err := d.typeLineConfirmed(ctx, a, line); err != nil && !errors.Is(err, errNotSubmitted) {
			return ringOutcome{}, err
		}
	}
	rg.attempts++
	rg.typed, sent = true, true
	d.setRing(a.Id, rg)
	d.noteUserWrote(ctx, said.GetFrom(), a.Id)
	return ringOutcome{rung: true, via: "pty"}, nil
}

// maxCarried bounds what a doorbell carries itself: with its pointer it stays one line an input box and agy's inbox take.
const maxCarried = 600

// carried is the one message among msgs that a lead's doorbell says in full instead of sending it to its inbox: what the
// user wrote as it started, or that another model took over. A weak model that has to fetch the user's question with a
// command answers about the command. nil when there is more to read, or the text doesn't fit on a typed line.
func (d *Daemon) carried(a *v1.Agent, msgs []*v1.Message) *v1.Message {
	if a.Role != v1.AgentRole_AGENT_ROLE_ROOT || handsOff(a) {
		return nil
	}
	r := d.store.Read(context.Background())
	var task, note *v1.Message
	for _, m := range msgs {
		switch {
		case m.TookOver != "":
			note = m
		case m.Type == v1.MessageType_MESSAGE_TYPE_TASK && task == nil && (isUser(r, m.From) || m.From.GetId() == meshActor.Id):
			task = m
		case m.Quiet:
		default:
			return nil
		}
	}
	if task == nil {
		return note
	}
	// "@" opens a CLI's file list as it is typed.
	if len(task.Body) > maxCarried || strings.ContainsFunc(task.Body, func(c rune) bool { return unicode.IsControl(c) || c == '@' }) ||
		strings.Contains(strings.ToLower(task.Body), "system_message") {
		return nil
	}
	return task
}

// carriedLine is the doorbell that says m itself. It opens as every doorbell does: the apps know one by that.
func carriedLine(m *v1.Message, token string) string {
	if m.From.GetId() == meshActor.Id {
		return "📬 [mesh] " + strings.ToLower(strings.TrimPrefix(m.Type.String(), "MESSAGE_TYPE_")) + " from mesh (ref " + token + "): " + m.Body
	}
	return "📬 [mesh] task from user (ref " + token + "): the user wrote to you: \"" + strings.TrimSpace(m.Body) + "\" Answer that, or do it. Say nothing about this line."
}

// readCarried marks read what a doorbell said in full, once the turn it started ended well: a turn cut by a limit leaves
// it unread, so the model that takes over is told it again.
func (d *Daemon) readCarried(tx *store.Tx, agentID string, ended time.Time) error {
	d.rt.mu.Lock()
	ids := slices.Clone(d.rt.carried[agentID])
	if rg := d.rt.rings[agentID]; rg != nil && ended.After(rg.at) {
		ids = append(ids, rg.carried...) // a turn that was over before the doorbell was confirmed
	}
	d.rt.mu.Unlock()
	for _, id := range ids {
		m, err := tx.Message(agentID, id)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		if m.ReadAt == nil {
			m.ReadAt = tsOf(tx.Now())
			if m.DeliveredAt == nil {
				m.DeliveredAt = m.ReadAt
			}
			if err := tx.PutMessage(m); err != nil {
				return err
			}
		}
	}
	if len(ids) > 0 {
		tx.AfterCommit(func() {
			d.rt.mu.Lock()
			delete(d.rt.carried, agentID)
			d.rt.mu.Unlock()
		})
	}
	return nil
}

var refInText = regexp.MustCompile(`\(ref ([0-9a-f]{6})\b`)

// ringToken is the fresh `ref` of one doorbell: only that token counts on the screen, so an earlier doorbell of
// the same sender can't confirm a new one still sitting in the input box.
func ringToken() string {
	var b [3]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%06x", time.Now().UnixNano()&0xffffff)
	}
	return hex.EncodeToString(b[:])
}

// noteHold records a doorbell kept back by a draft, and says so once it has waited `delivery.draft_hold_alert`.
func (d *Daemon) noteHold(ctx context.Context, a *v1.Agent, msgs []*v1.Message, draft string) {
	d.rt.mu.Lock()
	h := d.rt.held[a.Id]
	if h == nil {
		h = &held{since: d.now()}
		d.rt.held[a.Id] = h
	}
	alert := !h.alerted
	since := h.since
	d.rt.mu.Unlock()
	if !alert {
		return
	}
	after, err := d.secondsSetting(ctx, "delivery.draft_hold_alert")
	if err != nil || after <= 0 || d.now().Sub(since) < after {
		return
	}
	ids := make([]string, len(msgs))
	for i, m := range msgs {
		ids[i] = m.Id
	}
	if r := []rune(draft); len(r) > 80 {
		draft = string(r[:80]) // on a character boundary: an event's strings must be valid UTF-8
	}
	if err := d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		_, err := tx.AppendEvent(&v1.Event{RunId: a.RunId, AgentId: a.Id, Payload: &v1.Event_DoorbellHeld{
			DoorbellHeld: &v1.DoorbellHeld{MessageIds: ids, Reason: "a draft in the input box", Draft: draft}}})
		return err
	}); err != nil {
		d.log.Warn("doorbell held event", "agent", a.Name, "err", err)
		return
	}
	d.rt.mu.Lock()
	h.alerted = true
	d.rt.mu.Unlock()
}

func (d *Daemon) clearHold(agentID string) {
	d.rt.mu.Lock()
	delete(d.rt.held, agentID)
	d.rt.mu.Unlock()
}

// readInputBox reads what an agent's input box holds. nil when the screen or the adapter can't say: the callers
// then treat the box as unclear.
func (d *Daemon) readInputBox(ctx context.Context, a *v1.Agent, token string) *adapterv1.ReadInputBoxResponse {
	ad, err := d.rt.adapters.Get(a.Kind)
	if err != nil {
		return nil
	}
	raw, err := d.readScreen(ctx, a.TerminalId)
	if err != nil || len(raw) == 0 {
		return nil
	}
	res, err := ad.ReadInputBox(ctx, connect.NewRequest(&adapterv1.ReadInputBoxRequest{Screen: raw, Token: token}))
	if err != nil {
		return nil
	}
	return res.Msg
}

// nativeOffFor is how long a terminal whose frame wasn't taken is typed to before the socket is tried again: a
// session that held one frame (a setting changed since, a turn that took long) isn't typed to for its whole life.
const nativeOffFor = 10 * time.Minute

// deliverNative writes the doorbell into the agent's inbox, for an adapter that has one, where `delivery.socket`
// is on and an earlier frame to this terminal wasn't taken. false is not an error: the doorbell is typed.
func (d *Daemon) deliverNative(ctx context.Context, a *v1.Agent, text string) (bool, string) {
	if !d.rt.adapters.HasCapability(a.Kind, claude.CapInboxSocket) {
		return false, ""
	}
	d.rt.mu.Lock()
	until := d.rt.nativeOff[a.TerminalId]
	d.rt.mu.Unlock()
	if d.now().Before(until) {
		return false, ""
	}
	on, err := d.Setting(d.store.Read(ctx), "delivery.socket")
	if err != nil || on != true {
		return false, ""
	}
	term, err := d.terminalInfo(ctx, a.TerminalId)
	if err != nil || term == nil || term.Exited || term.Pid <= 0 {
		return false, "terminal not running"
	}
	ad, err := d.rt.adapters.Get(a.Kind)
	if err != nil {
		return false, ""
	}
	d.noteTyped(ctx, a.Id, text)
	res, err := ad.DeliverNative(ctx, connect.NewRequest(&adapterv1.DeliverNativeRequest{AgentId: a.Id, Pid: term.Pid,
		PidStartTicks: term.PidStartTicks, Cwd: a.Worktree, Env: d.agentEnv(a, ""), Text: text}))
	if err != nil {
		return false, err.Error()
	}
	return res.Msg.Delivered, res.Msg.Reason
}

func (d *Daemon) secondsSetting(ctx context.Context, key string) (time.Duration, error) {
	v, err := d.Setting(d.store.Read(ctx), key)
	if err != nil {
		return 0, err
	}
	return time.Duration(v.(float64) * float64(time.Second)), nil
}

func (d *Daemon) intSetting(ctx context.Context, key string) (int, error) {
	v, err := d.Setting(d.store.Read(ctx), key)
	if err != nil {
		return 0, err
	}
	return int(v.(float64)), nil
}

// protocolPointer is what the first doorbell of a process adds: where the protocol is, as an absolute path (the
// agent's CLI doesn't expand variables in what is typed to it). A root's names its card, which names the rest. Nothing
// when the daemon has no share folder.
func (d *Daemon) protocolPointer(a *v1.Agent) string {
	share := d.rt.cfg.Share
	if !filepath.IsAbs(share) {
		return ""
	}
	return d.protocolPointerOf(a, share) + d.knowledgePointer(a)
}

func (d *Daemon) protocolPointerOf(a *v1.Agent, share string) string {
	protocol := filepath.Join(share, "protocol")
	// A plain agent is the user's own conversation: a mesh message brought to it is read by the messaging rules, never the root's card.
	if a.Role == v1.AgentRole_AGENT_ROLE_ROOT && !a.Plain {
		if d.isGeneral(a.Repo) {
			if pathExists(filepath.Join(a.Worktree, "AGENTS.md")) {
				return "" // its CLI loaded General's rules, which say when to read the card
			}
			return " (first one here: read " + filepath.Join(protocol, generalFile) + " and follow it)"
		}
		return " (first one here: a plain question you know the answer to, with nothing to change, look up in the code or research, you answer now and read nothing more; for anything else first read " + filepath.Join(protocol, "ROOT_CARD.md") + " and follow it)"
	}
	if a.Role == v1.AgentRole_AGENT_ROLE_REVIEWER && !a.Plain {
		return " (first one here: read " + filepath.Join(protocol, "REVIEWER.md") + " and follow it)"
	}
	if isCourier(a) && !a.Plain {
		return " (first one here: read " + filepath.Join(protocol, "COURIER.md") + " and follow it)"
	}
	if a.Role == v1.AgentRole_AGENT_ROLE_RESEARCHER && !a.Plain {
		return " (first one here: read " + filepath.Join(protocol, "RESEARCHER.md") + " and follow it)"
	}
	if a.Role == v1.AgentRole_AGENT_ROLE_WORKER && !a.Plain {
		return " (first one here: read " + filepath.Join(protocol, "WORKER.md") + " and follow it)"
	}
	return " (first one here: read " + filepath.Join(protocol, "PROTOCOL.md") + " once, and follow it)"
}

// terminalInfo is the terminal host's record of a terminal, nil when it has none.
func (d *Daemon) terminalInfo(ctx context.Context, terminalID string) (*termv1.Terminal, error) {
	res, err := d.rt.term.API.ListTerminals(ctx, connect.NewRequest(&termv1.ListTerminalsRequest{}))
	if err != nil {
		return nil, err
	}
	for _, t := range res.Msg.Terminals {
		if t.Id == terminalID {
			return t, nil
		}
	}
	return nil, nil
}

// drawingSince reports whether a terminal drew something after `since` and again within the last two seconds: a
// session working on a prompt (a spinner) rather than one sitting idle.
func (d *Daemon) drawingSince(ctx context.Context, terminalID string, since time.Time) bool {
	t, err := d.terminalInfo(ctx, terminalID)
	if err != nil || t == nil || t.LastOutput == nil {
		return false
	}
	last := t.LastOutput.AsTime()
	return last.After(since) && d.now().Sub(last) < 2*time.Second
}

// userTyping reports whether a client that can type is attached to a terminal and typed within TypingQuiet.
func (d *Daemon) userTyping(ctx context.Context, terminalID string) (bool, error) {
	t, err := d.terminalInfo(ctx, terminalID)
	if err != nil || t == nil {
		return false, err
	}
	return t.InputClients > 0 && t.LastClientInput != nil && d.now().Sub(t.LastClientInput.AsTime()) < d.rt.cfg.TypingQuiet, nil
}

// toRing is the agents with a loud message whose doorbell hasn't rung. A stopped one takes no doorbell (a resume rings what
// waits for it, and a reopen asked for is found on its own), and a long run leaves hundreds of those with unread mail. One
// with a reset or a compaction under way stays: deliver is what carries those on.
func (d *Daemon) toRing(ctx context.Context) ([]string, error) {
	r := d.store.Read(ctx)
	agents, err := r.AgentsWithUndelivered()
	if err != nil {
		return nil, err
	}
	var out []string
	for _, a := range agents {
		if stopped(a) && !isAdopted(a) && a.PendingReset == nil && a.PendingCompaction == nil {
			continue
		}
		if msgs, err := r.Undelivered(a.Id); err != nil || len(ringable(msgs)) > 0 {
			out = append(out, a.Id)
		}
	}
	return out, nil
}

// retryDoorbells rings again for messages whose doorbell couldn't ring (the agent was busy, a user was
// typing, a trigger was missed), checks the doorbells in flight, and tries the reopens still pending.
func (d *Daemon) retryDoorbells(ctx context.Context) {
	if d.rt.term == nil {
		if d.store == nil {
			return
		}
		// Adopted sessions deliver without a terminal host; deliverSoon skips non-adopted agents when term is nil.
		if ids, err := d.toRing(ctx); err == nil {
			for _, id := range ids {
				d.deliverSoon(id)
			}
		}
		return
	}
	ids, err := d.toRing(ctx)
	if err != nil {
		return
	}
	pending, err := d.store.Read(ctx).AgentsWithPendingReopen()
	if err != nil {
		return
	}
	prompts, err := d.store.Read(ctx).AgentsWithQueuedPrompts()
	if err != nil {
		return
	}
	ids = append(ids, prompts...)
	seen := map[string]bool{}
	for _, a := range pending {
		seen[a.Id] = true
		d.deliverSoon(a.Id)
	}
	// A doorbell in flight is checked on every tick too: the agent may have read its messages, which leaves
	// them out of the undelivered ones above.
	d.rt.mu.Lock()
	for id := range d.rt.rings {
		ids = append(ids, id)
	}
	d.rt.mu.Unlock()
	var todo []string
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			todo = append(todo, id)
		}
	}
	// When 2+ local engines exist, ring agents on a currently-loaded local model before idle agents whose model
	// would trigger a GPU swap, so same-model work drains before swapping.
	if len(todo) > 1 && len(d.localViews()) > 1 {
		r := d.store.Read(ctx)
		rank := make(map[string]int, len(todo))
		for _, id := range todo {
			if a, err := r.GetAgent(id); err == nil && d.isLocal(a.Kind, a.Model) {
				if d.isModelHot(a.Model) {
					rank[id] = 0
				} else {
					rank[id] = 2
				}
			} else {
				rank[id] = 1
			}
		}
		sort.SliceStable(todo, func(i, j int) bool { return rank[todo[i]] < rank[todo[j]] })
	}
	for _, id := range todo {
		d.deliverSoon(id)
	}
}

// typeLine types a line into a terminal, then Enter after a pause, so the TUI doesn't read it as a paste.
func (d *Daemon) typeLine(ctx context.Context, terminalID, line string) error {
	if _, err := d.rt.term.API.WriteTerminal(ctx, connect.NewRequest(&termv1.WriteTerminalRequest{Id: terminalID,
		Data: []byte(line)})); err != nil {
		return err
	}
	time.Sleep(d.rt.cfg.DeliveryDelay)
	// The text is in the input box. If Enter did not get through (the host was unreachable or didn't answer in
	// time: the write didn't happen), try again, and when it still can't be sent take the text back out (Ctrl-U)
	// so the retry doesn't type the line a second time. Any other error leaves it unknown whether the Enter went
	// in: stop, and send nothing more.
	err := d.pressEnter(ctx, terminalID)
	if err == nil {
		return nil
	}
	if !writeDidNotHappen(err) {
		return err
	}
	_, _ = d.rt.term.API.WriteTerminal(context.WithoutCancel(ctx), connect.NewRequest(&termv1.WriteTerminalRequest{Id: terminalID,
		Data: []byte("\x15")}))
	return err
}

// typeLineConfirmed is typeLine followed by confirmSubmitted: the line's Enter counts only when the box no longer holds
// the line, and is pressed again while it does (errNotSubmitted when it never goes).
func (d *Daemon) typeLineConfirmed(ctx context.Context, a *v1.Agent, line string) error {
	d.noteTyped(ctx, a.Id, line)
	if err := d.typeLine(ctx, a.TerminalId, line); err != nil {
		return err
	}
	return d.confirmSubmitted(ctx, a, line)
}

// pressEnter sends Enter, trying again while the host didn't get it.
func (d *Daemon) pressEnter(ctx context.Context, terminalID string) error {
	var err error
	for try := 0; try < 3; try++ {
		if _, err = d.rt.term.API.WriteTerminal(ctx, connect.NewRequest(&termv1.WriteTerminalRequest{Id: terminalID,
			Data: []byte("\r")})); err == nil {
			return nil
		}
		if !writeDidNotHappen(err) {
			return err
		}
		time.Sleep(d.rt.cfg.DeliveryDelay)
	}
	return err
}

// writeDidNotHappen reports whether a failed terminal write certainly did not reach the terminal.
func writeDidNotHappen(err error) bool {
	switch connect.CodeOf(err) {
	case connect.CodeUnavailable, connect.CodeDeadlineExceeded, connect.CodeCanceled:
		return true
	}
	return false
}

// ringable returns msgs when at least one is not quiet, else nil: a quiet alert never rings a doorbell by itself.
func ringable(msgs []*v1.Message) []*v1.Message {
	for _, m := range msgs {
		if !m.Quiet {
			return msgs
		}
	}
	return nil
}

// Doorbell is the one line typed into an agent's terminal for its new messages; the messages themselves are
// read with `mesh inbox`. Its ref token goes early, after the sender, where a CLI that shortens a long queued
// prompt keeps it.
func Doorbell(msgs []*v1.Message, token string) string {
	kind := func(m *v1.Message) string {
		s := strings.ToLower(strings.TrimPrefix(m.Type.String(), "MESSAGE_TYPE_")) + " from " + m.From.GetName()
		switch {
		case m.GetLateral():
			s += " (a sibling worker of your run)"
		case foreignMsg(m):
			s += " (another run, " + m.From.GetRunId() + ")" // names repeat across runs
		}
		return s
	}
	if len(msgs) == 1 {
		return "📬 [mesh] " + kind(msgs[0]) + " (ref " + token + "): run `mesh inbox`"
	}
	parts := make([]string, len(msgs))
	for i, m := range msgs {
		parts[i] = kind(m)
	}
	return fmt.Sprintf("📬 [mesh] %d messages (ref %s: %s): run `mesh inbox`", len(msgs), token, strings.Join(parts, ", "))
}
