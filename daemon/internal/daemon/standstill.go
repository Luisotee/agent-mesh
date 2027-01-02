package daemon

// Nothing stands still for the user without their being needed. A worker that waits on a person, and a lead that waits
// on the user, used to be left alone: a declared wait held the nudges for hours and rang nobody. Here such a wait is an
// open question to whoever can settle it (docs/design.md, "The request is the go").

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// What a wait to one's parent is on (`mesh send parent --type wait --on`), beside a pull request's merge or checks.
const (
	waitOnJob    = "job"
	waitOnPerson = "person"
)

// Why only the user can answer a lead's question (`mesh send user --type question --only`).
const (
	onlyHands   = "hands"
	onlyBrake   = "brake"
	onlyOutward = "outward"
	onlyRefusal = "refusal"
	onlyChoice  = "choice"
)

const onlyReasons = "`hands` (a login, a captcha, pairing, their device, a payment), `brake` (a held PR, `repos.user_merges`, " +
	"`repos.user_approves_plans`, `autonomy.ask_before`), `outward` (irreversible or public, and not covered by their request), " +
	"`refusal` (a person refused it), `choice` (a product, legal or taste choice with no safe answer)"

// askedMaxAge is how old a question to the user may be and still ring its lead: what is older was left on purpose, or
// the lead would be woken for it by an update.
const askedMaxAge = 24 * time.Hour

// standingSteps are when a standstill is told again after its first ring, in multiples of `accountability.standing_after`
// since the ring before: 15 minutes, an hour and 4 hours in all at its default. Then it stays quiet.
var standingSteps = []time.Duration{0, 1, 3, 12}

// standingDue reports whether a standstill told that many times, last at lastTold, is due to be told again.
func standingDue(told int, lastTold, now time.Time, after time.Duration) bool {
	return told < len(standingSteps) && (told == 0 || now.Sub(lastTold) >= standingSteps[told]*after)
}

// standingAfter is `accountability.standing_after`; 0 is off.
func (d *Daemon) standingAfter(r store.Reader) time.Duration {
	v, err := d.Setting(r, "accountability.standing_after")
	if err != nil {
		return 0
	}
	secs, _ := v.(float64)
	return time.Duration(secs * float64(time.Second))
}

// ── a worker that waits on a person ──

// toParentRecord is what the daemon knows of a person at an agent that sends its parent a question or a wait, and has
// the agent's hook look for a refusal nobody made. It refuses a wait that doesn't say what it is on where the daemon
// can't see a job of that CLI: taken for a wait on a person, it would ring the lead for a job that runs.
func (d *Daemon) toParentRecord(ctx context.Context, actor *v1.Actor, m *v1.SendMessageRequest) (record string, refused bool, err error) {
	wait := m.Type == v1.MessageType_MESSAGE_TYPE_WAIT
	if !IsAgent(actor.GetClass()) || !wait && m.Type != v1.MessageType_MESSAGE_TYPE_QUESTION {
		return "", false, nil
	}
	r := d.store.Read(ctx)
	self, err := r.GetAgent(actor.Id)
	if err != nil || self.ParentId == "" {
		return "", false, nil // the send itself says what is wrong
	}
	if m.To != "parent" && m.To != self.ParentId {
		if p, err := r.GetAgent(self.ParentId); err != nil || p.Name != m.To {
			return "", false, nil
		}
	}
	if wait && m.On == "" && m.OnPr == "" && (!hasBackgroundShape(self.Kind) || !d.visibleWork(ctx, self)) && !d.openOwnAsk(r, self, d.now()) && !d.helperRunning(ctx, self) {
		return "", false, invalid("say what you wait on (agent-mesh sees no running job of yours): " +
			"`mesh send parent --type wait --on job --until <duration> --body \"<what>\"` for something that runs and ends by itself, " +
			"`mesh send parent --type wait --on person --body \"<what>\"` for a word from your lead or the user (your lead is rung to settle it), " +
			"or `mesh send parent --type wait --on-pr <PR> --body \"<what>\"` for a pull request")
	}
	if wait && (m.On == waitOnJob || m.OnPr != "") {
		return "", false, nil
	}
	d.expectRefusal(self)
	record, ref := d.refusalRecord(ctx, self, m.On == waitOnPerson)
	return record, ref.verdict == refusalPerson, nil
}

// personWait is an agent's wait that may be on a person: its newest one with no report, task or answer since, and how
// often its parent was told of the standstill since the agent's last finished work (a task sets the count back to one).
type personWait struct {
	wait     *v1.Message
	told     int
	lastTold time.Time
}

// personWaitOf reads it from the run's messages. An answer ends the wait but not the count: "stay paused" settles nothing,
// and the next wait goes on from there.
func personWaitOf(msgs []*v1.Message, a *v1.Agent) personWait {
	var w personWait
	head := alertHead("standing", a.Id)
	for _, m := range msgs {
		if foreignMsg(m) {
			continue
		}
		mine := m.From.GetId() == a.Id && m.ToId == a.ParentId
		switch {
		case m.ToId == a.Id && m.Type == v1.MessageType_MESSAGE_TYPE_TASK:
			// The next wait rings again, but at the first step's distance: a worker that answers every task with another wait
			// would else ring its lead without end.
			w.wait, w.told = nil, min(w.told, 1)
		case m.ToId == a.Id && m.Type == v1.MessageType_MESSAGE_TYPE_ANSWER:
			w.wait = nil
		case mine && m.Type == v1.MessageType_MESSAGE_TYPE_QUESTION:
			w.wait = nil // it rings the parent itself; one left unanswered is the lead's standstill (leadStill)
		case mine && isReport(m.Type):
			w = personWait{}
		case mine && m.Type == v1.MessageType_MESSAGE_TYPE_WAIT:
			w.wait = m
			if m.WaitOnPr != "" || m.WaitOn == waitOnJob {
				w.wait = nil
			}
		case m.ToId == a.ParentId && m.From.GetId() == meshActor.Id && strings.HasPrefix(m.Body, head):
			w.told++
			w.lastTold = m.CreatedAt.AsTime()
		}
	}
	if w.wait != nil && a.PersonAt != nil && a.PersonAt.AsTime().After(w.wait.CreatedAt.AsTime()) {
		w.wait = nil // a person came by: whatever it does now, that wait is over, and the nudge asks what holds
	}
	return w
}

// personWaits is the waits on a person of a run's idle workers: those that said so, and those their lead was rung about.
func personWaits(r store.Reader, runID string, agents []*v1.Agent) ([]*v1.Message, error) {
	var out, msgs []*v1.Message
	for _, a := range agents {
		if a.Role != v1.AgentRole_AGENT_ROLE_WORKER || a.State != v1.AgentState_AGENT_STATE_IDLE {
			continue
		}
		if msgs == nil {
			var err error
			if msgs, err = r.RunMessages(runID, "", -1); err != nil {
				return nil, err
			}
		}
		if w := personWaitOf(msgs, a); w.wait != nil && (w.wait.WaitOn == waitOnPerson || w.told > 0) {
			out = append(out, w.wait)
		}
	}
	return out, nil
}

// checkStanding rings a worker's lead when the worker stands still on a person: at once, then again by standingSteps
// until a task or a report ends it.
func (d *Daemon) checkStanding(ctx context.Context, r store.Reader, a *v1.Agent, settle time.Duration) error {
	after := d.standingAfter(r)
	if after <= 0 || a.State != v1.AgentState_AGENT_STATE_IDLE || a.PendingReopen != nil {
		return nil
	}
	msgs, err := r.RunMessages(a.RunId, "", -1)
	if err != nil {
		return err
	}
	w := personWaitOf(msgs, a)
	now := d.now()
	worker := a.Role == v1.AgentRole_AGENT_ROLE_WORKER
	if w.wait == nil || !worker && w.wait.WaitOn != waitOnPerson || now.Sub(w.wait.CreatedAt.AsTime()) < settle || !standingDue(w.told, w.lastTold, now, after) {
		return nil
	}
	if unread, err := r.Inbox(a.Id, false); err != nil || slices.ContainsFunc(unread, func(m *v1.Message) bool {
		// (Nothing here reads a mirror's mail, so only what came after the wait counts there.)
		return m.From.GetId() != meshActor.Id && (a.RemoteId == "" || m.CreatedAt.AsTime().After(w.wait.CreatedAt.AsTime()))
	}) {
		return err // its lead's word is on its way
	}
	if a.RemoteId != "" && w.wait.WaitOn != waitOnPerson {
		return nil // its host sees its jobs, this one doesn't
	}
	if w.wait.WaitOn != waitOnPerson && (d.waits.woke(a, w.wait.CreatedAt.AsTime()) || d.openOwnAsk(r, a, now) || d.visibleWork(ctx, a)) {
		// (One that woke since has its job's end behind it: it owes a report, and the nudge asks for it.)
		return nil
	}
	if _, quiet := d.standQuiet.Load(w.wait.Id); quiet {
		return nil
	}
	record, ref := d.refusalRecord(ctx, a, true)
	if a.RemoteId != "" { // what its own host's daemon knew when it sent the wait
		record = orDefault(w.wait.PersonRecord, "its host sent none")
		if w.wait.PersonRefused {
			ref.verdict = refusalPerson
		}
	}
	if ref.verdict == refusalPerson && w.told > 0 {
		d.standQuiet.Store(w.wait.Id, true)
		return nil // a person's refusal stands: said once, it is theirs
	}
	text := standingText(a, w.wait.Body, record, ref.verdict, now.Sub(w.wait.CreatedAt.AsTime()))
	var ring *v1.Message
	if err := d.store.Write(ctx, meshActor, "", func(tx *store.Tx) error {
		cur, err := tx.GetAgent(a.Id)
		if err != nil || cur.State != v1.AgentState_AGENT_STATE_IDLE {
			return err
		}
		ring, err = d.alertParentTx(tx, cur, "standing", text, now, false)
		return err
	}); err != nil {
		return err
	}
	d.ringMsg(ring)
	return nil
}

func standingText(a *v1.Agent, wait, record string, v refusalVerdict, age time.Duration) string {
	text := fmt.Sprintf("%s stands still (%s), waiting on a person or on something agent-mesh can't see: %q. agent-mesh's record: %s. ",
		a.Name, ago(age), firstLineOf(wait, 300), strings.TrimRight(record, "."))
	if v == refusalPerson {
		return text + "Don't work around it. Put it to the user if they don't know (`mesh send user --type question --only refusal --meanwhile \"…\"`) and go on with the rest of the run."
	}
	text += fmt.Sprintf("It goes on only when you settle this. Unless it is one of the user's (`mesh protocol what-waits-for-the-user`), decide it now and say so in your own words, as its lead: "+
		"`mesh send %s --type task --body \"Go ahead: …\"`. Don't relay the user's words and don't tell it to stay paused. "+
		"If it is legitimately waiting on your own running work or something not ready yet, retire it while it waits (`mesh retire %s`; a later task resumes its conversation) or have it declare `--on job --until <duration>` (or `--on-pr <PR>`).", a.Name, a.Name)
	if a.RemoteId == "" && a.Role == v1.AgentRole_AGENT_ROLE_WORKER {
		text += fmt.Sprintf(" If it still won't go on: `mesh switch %s --fresh --why \"…\"` gives its work to a new conversation.", a.Name)
	}
	return text
}

// ── a turn a person stopped in the terminal ──

// escSettled is how long an agent must have been still before its screen is asked whether its turn was stopped.
const escSettled = 10 * time.Second

// noticeStopped ends the turn of an agent that a person stopped with Esc in its terminal. No CLI reports that, so the
// agent stayed at work for the daemon, and all that waits for its prompt (its lead's task, the user's own prompt from an
// app) waited for ever. Looked at only when a person's keys are the last thing that happened there.
func (d *Daemon) noticeStopped(ctx context.Context, a *v1.Agent) {
	if a.State != v1.AgentState_AGENT_STATE_WORKING || a.RemoteId != "" || isAdopted(a) || a.LastActivity == nil ||
		d.now().Sub(a.LastActivity.AsTime()) < escSettled || !d.canInterrupt(a.Kind) {
		return
	}
	if last, _ := d.personSeen(ctx, a, d.now()); last.Before(a.LastActivity.AsTime().Add(-personSame)) || d.now().Sub(last) < escSettled {
		return
	}
	mu := d.agentLock(a.Id)
	if !mu.TryLock() {
		return // something is being typed there: the next pass looks again
	}
	defer mu.Unlock()
	cur, err := d.store.Read(ctx).GetAgent(a.Id)
	if err != nil || cur.State != v1.AgentState_AGENT_STATE_WORKING || cur.LastActivity.AsTime().After(a.LastActivity.AsTime()) || !d.atIdleScreen(ctx, cur) {
		return
	}
	if err := d.recordInterrupted(ctx, a.Id); err != nil {
		d.log.Warn("recording a turn stopped in the terminal", "agent", a.Name, "err", err)
		return
	}
	last, _ := d.personSeen(ctx, a, d.now())
	d.keepRefusal(ctx, a.Id, keptRefusal{At: last.UnixMilli(), What: "they stopped its turn in the terminal"})
	d.log.Info("a person stopped the turn in the terminal", "agent", a.Name)
	d.deliverSoon(a.Id)
}

// ── a lead that waits on the user ──

// standstillEvery is how often at most the leads are looked at: what they are told of is minutes old, and each look reads
// a run's agents and asks.
const standstillEvery = 30 * time.Second

// leadsStandstill rings the idle lead of each open run that waits on the user, or on nothing.
func (d *Daemon) leadsStandstill(ctx context.Context, r store.Reader) {
	after := d.standingAfter(r)
	if after <= 0 || d.now().Sub(d.standstillAt) < min(standstillEvery, after/10) {
		return
	}
	d.standstillAt = d.now()
	runs, err := r.ListRuns(false)
	if err != nil {
		return
	}
	asked, err := r.Waiting(userRecipient)
	if err != nil {
		return
	}
	for _, run := range runs {
		if ctx.Err() != nil {
			return
		}
		lead, err := d.runRoot(r, run.Id)
		if err != nil || lead.Plain || lead.Bridge || lead.RemoteId != "" ||
			lead.PendingReopen != nil || lead.PendingReset != nil || d.view(lead).State != v1.AgentState_AGENT_STATE_IDLE {
			continue
		}
		if err := d.leadAsked(ctx, r, run, lead, asked, after); err != nil {
			d.log.Warn("a lead's question to the user", "agent", lead.Name, "err", err)
		}
		if err := d.leadStill(ctx, r, run, lead, after); err != nil {
			d.log.Warn("a run that stands still", "run", run.Id, "err", err)
		}
	}
}

// leadAsked rings the lead once about each question the user hasn't answered, when nothing shows they are there.
func (d *Daemon) leadAsked(ctx context.Context, r store.Reader, run *v1.Run, lead *v1.Agent, asked []*v1.Message, after time.Duration) error {
	now := d.now()
	for _, m := range asked {
		age := now.Sub(m.CreatedAt.AsTime())
		if m.RunId != run.Id || m.From.GetId() != lead.Id || age < after || age > askedMaxAge {
			continue
		}
		if m.Type != v1.MessageType_MESSAGE_TYPE_QUESTION {
			continue
		}
		head := alertHead("asked", m.Id)
		if due, err := leadTellDue(r, run, lead, head, 1, time.Time{}, now, after); err != nil || !due {
			if err != nil {
				return err
			}
			continue
		}
		if seen, _ := d.personSeen(ctx, lead, m.CreatedAt.AsTime()); seen.After(m.CreatedAt.AsTime()) {
			continue // they are here, and spoke to the lead since
		}
		text := fmt.Sprintf("the user hasn't answered your %s of %s ago (%q); %s. ", enumShort(m.Type.String(), "MESSAGE_TYPE_"), ago(age), firstLineOf(m.Body, 160), d.lastSign(ctx, lead))
		switch {
		case m.Only == onlyChoice && m.Default != "":
			text += "Take your default now and tell them (`mesh send user --type notify`): " + m.Default
		case m.Meanwhile != "":
			text += "Don't wait on it: go on with what you said goes on meanwhile (" + m.Meanwhile + ") and with everything else that doesn't need the answer."
		default:
			text += "Unless it is one of the user's (`mesh protocol what-waits-for-the-user`), decide it yourself now and tell them (`mesh send user --type notify`); if it is, go on with everything that doesn't need the answer."
		}
		if err := d.tellLeadOnce(ctx, run, lead, head, text, 1, time.Time{}, after); err != nil {
			return err
		}
	}
	return nil
}

// leadStill rings the lead when something of its run waits on it alone: a worker's question or plan it left unanswered,
// or, with nothing else of the run moving, a pull request it may merge.
func (d *Daemon) leadStill(ctx context.Context, r store.Reader, run *v1.Run, lead *v1.Agent, after time.Duration) error {
	now := d.now()
	if lead.LastActivity == nil || now.Sub(lead.LastActivity.AsTime()) < after {
		return nil
	}
	agents, err := r.ListAgents(run.Id)
	if err != nil {
		return err
	}
	byID := map[string]*v1.Agent{}
	moving := false
	for _, a := range agents {
		byID[a.Id] = a
		if a.Id != lead.Id && !stopped(a) && a.State != v1.AgentState_AGENT_STATE_IDLE {
			moving = true
		}
	}
	head := alertHead("still", run.Id)
	msgs, err := r.RunMessages(run.Id, "", -1)
	if err != nil {
		return err
	}
	var what []string
	open, err := r.Waiting(lead.Id)
	if err != nil {
		return err
	}
	for _, m := range open {
		author := byID[m.From.GetId()]
		age := now.Sub(m.CreatedAt.AsTime())
		if author == nil || author.State == v1.AgentState_AGENT_STATE_EXITED || age < after || age > askedMaxAge {
			continue
		}
		if m.Type == v1.MessageType_MESSAGE_TYPE_PLAN && d.userApprovesPlans(r, run, author.Repo) {
			continue
		}
		if m.Type == v1.MessageType_MESSAGE_TYPE_PLAN && author.ExecutorId != "" {
			// A plan handed to an executor needs no answer from the lead, and its waiting row may outlive the
			// hand-over (sent again while the executor was spawning). Skip plans sent up to the hand-over --
			// the executor's start, or the "handed to" word that followed it -- but not a new plan the planner
			// sends after it, which does need an answer.
			if ex, herr := r.GetAgent(author.ExecutorId); herr == nil && ex != nil && ex.CreatedAt != nil {
				handover := ex.CreatedAt.AsTime()
				for _, x := range msgs {
					if x.ToId == author.Id && strings.HasPrefix(x.Body, "Your plan was handed to") && x.CreatedAt.AsTime().After(handover) {
						handover = x.CreatedAt.AsTime()
					}
				}
				if !m.CreatedAt.AsTime().After(handover) {
					continue
				}
			}
		}
		if slices.ContainsFunc(msgs, func(x *v1.Message) bool { // answered by a task, or the author went on by itself
			return x.CreatedAt.AsTime().After(m.CreatedAt.AsTime()) && (x.ToId == author.Id && x.Type == v1.MessageType_MESSAGE_TYPE_TASK ||
				x.From.GetId() == author.Id && x.ToId == lead.Id && isReport(x.Type))
		}) {
			continue
		}
		what = append(what, fmt.Sprintf("%s's %s of %s ago has no answer", author.Name, enumShort(m.Type.String(), "MESSAGE_TYPE_"), ago(age)))
	}
	if !moving && !d.openOwnAsk(r, lead, now) {
		for _, a := range agents {
			if stopped(a) || d.userMerges(r, run, a.Repo) {
				continue
			}
			prs, err := r.AgentPRs(a.Id)
			if err != nil {
				return err
			}
			if rep := lastReportOf(msgs, a); rep == nil || rep.Type != v1.MessageType_MESSAGE_TYPE_DONE {
				continue // not finished by its own word
			}
			for _, pr := range prs {
				if !readyToMerge(pr) || pr.Held {
					continue
				}
				if open, err := roundOpen(r, pr.Url); err != nil {
					return err
				} else if !open {
					what = append(what, fmt.Sprintf("%s reported its PR #%d done and its checks pass: check it, and merge it only if the user's request covers merging", a.Name, pr.Number))
				}
			}
		}
	}
	if len(what) == 0 {
		return nil
	}
	// Counted from the last thing the lead did for the run, or a person's word to it.
	since, _ := d.personSeen(ctx, lead, now)
	for _, m := range msgs {
		if m.From.GetId() == lead.Id && m.ToId != userRecipient && m.CreatedAt.AsTime().After(since) {
			since = m.CreatedAt.AsTime()
		}
	}
	if now.Sub(since) < after {
		return nil
	}
	if due, err := leadTellDue(r, run, lead, head, len(standingSteps), since, now, after); err != nil || !due || d.visibleWork(ctx, lead) {
		return err
	}
	stalled := "Nothing in the run goes on until you look"
	if moving {
		stalled = "That work waits on you"
	}
	return d.tellLeadOnce(ctx, run, lead, head, strings.Join(what, "; ")+". "+stalled+" ("+d.lastSign(ctx, lead)+
		"): settle what is yours now; for what only the user can, `mesh send user --type question --only …`. This is no leave to do what their request doesn't cover.", len(standingSteps), since, after)
}

// roundOpen reports whether a review round of a pull request is asked or queued and not over.
func roundOpen(r store.Reader, url string) (bool, error) {
	asks, err := r.PRAsks(url)
	return slices.ContainsFunc(asks, func(a *v1.Ask) bool {
		return a.Status == v1.AskStatus_ASK_STATUS_OPEN || a.Status == v1.AskStatus_ASK_STATUS_QUEUED
	}), err
}

// leadTellDue reports whether a lead may be told something under head now: fewer than limit times since that time, spaced
// by standingSteps.
func leadTellDue(r store.Reader, run *v1.Run, lead *v1.Agent, head string, limit int, since, now time.Time, after time.Duration) (bool, error) {
	msgs, err := r.RunMessages(run.Id, "", -1)
	if err != nil {
		return false, err
	}
	told, last := 0, time.Time{}
	for _, m := range msgs {
		if m.ToId == lead.Id && m.From.GetId() == meshActor.Id && strings.HasPrefix(m.Body, head) && !m.CreatedAt.AsTime().Before(since) {
			told, last = told+1, m.CreatedAt.AsTime()
		}
	}
	return told < limit && standingDue(told, last, now, after), nil
}

// tellLeadOnce tells a lead something under head, at most limit times since that time, spaced by standingSteps.
func (d *Daemon) tellLeadOnce(ctx context.Context, run *v1.Run, lead *v1.Agent, head, text string, limit int, since time.Time, after time.Duration) error {
	var ring *v1.Message
	if err := d.store.Write(ctx, meshActor, "", func(tx *store.Tx) error {
		due, err := leadTellDue(tx.Reader, run, lead, head, limit, since, tx.Now(), after)
		if err != nil || !due {
			return err
		}
		ring, err = tellTx(tx, inRun(lead, run.Id), head+" "+text)
		return err
	}); err != nil {
		return err
	}
	d.ringMsg(ring)
	return nil
}

// ── what a lead may ask the user ──

// maxAskUser is the longest question to the user, in characters: it is the line of their notification, which cuts there
// (notice.Brief), and of the chat. What they read and answer is the lead's reply.
const maxAskUser = 200

// checkAskUser refuses a lead's question to the user that is longer than a notification, names no reason only they can
// answer it, or a refusal the daemon's record shows nobody made. A notify needs none, so a lead can always reach the user.
func (d *Daemon) checkAskUser(ctx context.Context, m *v1.SendMessageRequest) error {
	m.Only, m.Default, m.Meanwhile = strings.ToLower(strings.TrimSpace(m.Only)), strings.TrimSpace(m.Default), strings.TrimSpace(m.Meanwhile)
	if m.Type != v1.MessageType_MESSAGE_TYPE_QUESTION {
		if m.Only+m.Default+m.Meanwhile != "" {
			return invalid("--only, --default and --meanwhile go with a question to the user (--type question)")
		}
		return nil
	}
	if n := utf8.RuneCountInString(strings.TrimSpace(m.Body)); n > maxAskUser {
		return invalid("this is only the line for their phone: it has %d characters, %d at most. Write the whole thing in your chat reply, which is what they read, and send the ask here in a sentence", n, maxAskUser)
	}
	if m.Default != "" && m.Only != "" && m.Only != onlyChoice {
		return invalid("--default goes with --only choice alone: what is refused, held, irreversible or needs their hands is never done because they didn't answer")
	}
	switch m.Only {
	case onlyChoice:
		if m.Default == "" {
			return invalid("a `choice` needs --default \"<what you do if they don't answer>\": you take it when they don't")
		}
		return nil
	case onlyHands, onlyBrake, onlyOutward, onlyRefusal:
		if m.Meanwhile == "" {
			return invalid("say with --meanwhile \"<what goes on while this waits>\" how the run goes on without the answer")
		}
	case "":
		return invalid("say why only the user can answer this, --only <reason>: %s. If none fits, it is yours: decide it, act, and tell them with `mesh send user --type notify`", onlyReasons)
	default:
		return invalid("--only %q is none of the reasons: %s", m.Only, onlyReasons)
	}
	if m.Only != onlyRefusal {
		return nil
	}
	// Only for the agents the question names, and only where each one's record says nobody: a "no" may have been said rather
	// than pressed, or to an agent whose CLI keeps no record, so anything less certain goes to the user.
	agents, err := d.store.Read(ctx).ListAgents(auth.ActorFrom(ctx).GetRunId())
	if err != nil {
		return err
	}
	var nobody []string
	for _, a := range agents {
		if !names(m.Body, a.Name) && !names(m.Body, a.Id) {
			continue
		}
		ref := d.lastRefusal(ctx, a)
		if last, _ := d.personSeen(ctx, a, d.now()); ref.verdict != refusalNobody || last.After(ref.at) {
			return nil
		}
		nobody = append(nobody, fmt.Sprintf("%s's call at %s was cancelled by a line agent-mesh typed", a.Name, ref.at.Local().Format("15:04:05")))
	}
	if len(nobody) > 0 {
		return failedPrecondition("no person refused anything: %s. Release it yourself, in your own words: `mesh send <agent> --type task --body \"Go ahead: …\"`; "+
			"if it won't go on, `mesh switch <agent> --fresh --why \"…\"`", strings.Join(nobody, "; "))
	}
	return nil
}

// names reports whether a text holds name as a word of its own: `web-fix` is not in `web-fix-2`.
func names(text, name string) bool {
	return slices.Contains(strings.FieldsFunc(text, func(r rune) bool {
		return r != '-' && r != '_' && !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}), name)
}

// ── a fresh conversation ──

// mayMoveOn refuses an agent's move of a worker's work to a new conversation where a person refused the worker something:
// the successor would not know it. A device is the user, who may.
func (d *Daemon) mayMoveOn(ctx context.Context, actor *v1.Actor, a *v1.Agent) error {
	if !IsAgent(actor.GetClass()) {
		return nil
	}
	if ref := d.lastRefusal(ctx, a); ref.verdict == refusalPerson {
		return failedPrecondition("a person refused %s's call at %s, and that stands until they write to it: a new conversation would not know it. "+
			"Ask them (`mesh send user --type question --only refusal --meanwhile \"…\"`) and go on with the rest", a.Name, d.clockAgo(ref.at))
	}
	return nil
}

// mayFresh is mayMoveOn for `mesh switch --fresh`, which nothing but the conversation itself is a reason for: refused too
// when a person did anything at the worker after its last task.
func (d *Daemon) mayFresh(ctx context.Context, actor *v1.Actor, a *v1.Agent) error {
	if err := d.mayMoveOn(ctx, actor, a); err != nil || !IsAgent(actor.GetClass()) {
		return err
	}
	var since time.Time
	if m := lastTask(d.store.Read(ctx), a); m != nil {
		since = m.CreatedAt.AsTime()
	}
	if last, _ := d.personSeen(ctx, a, since); last.After(since) {
		return failedPrecondition("a person acted at %s at %s, after its last task, and a new conversation would not know what they said there: send it a task instead", a.Name, d.clockAgo(last))
	}
	return nil
}
