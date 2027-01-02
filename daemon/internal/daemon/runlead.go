package daemon

// Handing a run to another lead (README, "Handing a run to another lead"). The run's agents never move: the run says
// who leads it (`Run.lead_id`), and the lead may be another run's. Its agents get that lead as their parent, and what was
// addressed to the old lead goes to the new one, in one write (moveLeadTx): a crash leaves the old lead or the new one,
// never half of each.
//
// A lead acts in a run it was given through actfor.go, which makes its call that run's.

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/notice"
	"github.com/Luisotee/agent-mesh/daemon/internal/say"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

const (
	// A live lead has this long at its prompt to accept a take-over the user asked for; then the run moves.
	leadAskIdle = 10 * time.Minute
	// And this long in all: one very long turn does not hold up what the user asked for.
	leadAskCap = 30 * time.Minute
	// A take-over nobody answered is dropped after this.
	leadAskExpiry = 24 * time.Hour
	// A lead that stopped by itself is first left to the daemon, which resumes it after a restart or moves it at a limit.
	leadDaemonGrace = 5 * time.Minute
	// A lead in a turn that has said nothing for this long counts as gone.
	leadSilentAfter = 30 * time.Minute
	// The old lead is retired once it has been at its prompt this long.
	leadStandDownIdle = 2 * time.Minute
	// A prompt of the user's this old did not start the turn that starts now.
	userWordFresh = 30 * time.Second
	// How long the user's word to a lead holds, should its turn's end be missed.
	userTurnMax = 2 * time.Hour

	// How long a daemon that just started waits for the price of a lead's model before it counts as unknown, so not paid.
	leadPriceGrace = 10 * time.Minute

	handOverTag = "[mesh hand-over]"
	// A project in Run.lead_projects that can't be said.
	unknownProject = "?"
)

// ── who leads a run ──

// runRoot is the agent that leads a run: the lead it was handed to, else its own root.
func (d *Daemon) runRoot(r store.Reader, runID string) (*v1.Agent, error) { return runRoot(r, runID) }

func runRoot(r store.Reader, runID string) (*v1.Agent, error) {
	run, err := r.GetRun(runID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	if id := run.GetLeadId(); id != "" {
		a, err := r.GetAgent(id)
		if !errors.Is(err, store.ErrNotFound) {
			return a, err
		}
	}
	return ownRoot(r, runID)
}

// ownRoot is the run's own root, whoever leads the run: the first one not retired (a root waiting to reopen counts), else
// the newest: a switch to another CLI leaves the old lead retired before its successor, and the last one to lead is the one
// to bring back. It is what says which project the run is of, and the row an adoption takes over.
func ownRoot(r store.Reader, runID string) (*v1.Agent, error) {
	agents, err := r.ListAgents(runID)
	if err != nil {
		return nil, err
	}
	var root *v1.Agent
	for _, a := range agents {
		if a.Role != v1.AgentRole_AGENT_ROLE_ROOT {
			continue
		}
		if root == nil || root.State == v1.AgentState_AGENT_STATE_RETIRED {
			root = a
		}
	}
	if root == nil {
		return nil, failedPrecondition("run %s has no root", runID)
	}
	return root, nil
}

// ledRuns are the open runs of others that an agent leads.
func ledRuns(r store.Reader, agentID string) ([]*v1.Run, error) {
	runs, err := r.ListRuns(false)
	if err != nil || agentID == "" {
		return nil, err
	}
	return slices.DeleteFunc(runs, func(run *v1.Run) bool { return run.LeadId != agentID }), nil
}

// stoodDown reports whether another lead leads this root's own run.
func stoodDown(r store.Reader, a *v1.Agent) (*v1.Run, bool) {
	if a == nil || a.Role != v1.AgentRole_AGENT_ROLE_ROOT {
		return nil, false
	}
	run, err := r.GetRun(a.RunId)
	return run, err == nil && run.LeadId != "" && run.LeadId != a.Id
}

// runLabel names a run for a person or an agent of another one.
func runLabel(run *v1.Run) string {
	if run.GetTitle() == "" {
		return "run " + run.GetId()
	}
	return fmt.Sprintf("run %s (%s)", run.GetId(), run.GetTitle())
}

// ── the user's word ──

// userSpoke reports whether the user wrote to this agent and the turn that followed still runs: what it does now, the user
// may have asked for. Every CLI has it (the daemon notes it itself), but an adopted session, whose turns it can't see.
func (d *Daemon) userSpoke(a *v1.Agent) bool {
	return a != nil && a.UserTurnAt != nil && !stopped(a) && !isAdopted(a) && d.now().Sub(a.UserTurnAt.AsTime()) < userTurnMax
}

// noteUserWrote marks a lead the user just wrote to (userSpoke). by is who sent it: only a person's device counts, since a
// lead may type into another agent too.
func (d *Daemon) noteUserWrote(ctx context.Context, by *v1.Actor, agentID string) {
	if !isUser(d.store.Read(ctx), by) {
		return
	}
	if err := d.store.Write(context.WithoutCancel(ctx), nil, "", func(tx *store.Tx) error {
		a, err := tx.GetAgent(agentID)
		if err != nil || a.Role != v1.AgentRole_AGENT_ROLE_ROOT {
			return err
		}
		return userWroteTx(tx, a)
	}); err != nil {
		d.log.Warn("noting the user's prompt", "agent", agentID, "err", err)
	}
}

// isUser reports whether an actor is a person's own device: a paired one. The daemon's passes and the schedules act under
// the same class with an id no device has.
func isUser(r store.Reader, a *v1.Actor) bool {
	if a.GetClass() != v1.ActorClass_ACTOR_CLASS_DEVICE {
		return false
	}
	_, err := r.GetDevice(a.Id)
	return err == nil
}

// typedTurn reports whether the turn a lead just started began with keys a person typed in its terminal.
func (d *Daemon) typedTurn(ctx context.Context, a *v1.Agent) bool {
	if a.Role != v1.AgentRole_AGENT_ROLE_ROOT || a.TerminalId == "" || d.rt.term == nil || d.hasRing(a.Id) {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	t, err := d.terminalInfo(ctx, a.TerminalId)
	return err == nil && t != nil && t.LastClientInput != nil && d.now().Sub(t.LastClientInput.AsTime()) < 10*time.Second
}

// noteTurn keeps Agent.user_turn_at true to the turn: gone when the turn ends, and when one starts that the user's word
// did not just start.
func noteTurn(a *v1.Agent, ev *adapterv1.AgentEvent, now time.Time) {
	switch {
	case a.UserTurnAt == nil:
	case ev.GetTurnEnded() != nil, ev.GetTurnFailed() != nil, ev.GetProcessExited() != nil,
		ev.GetTurnStarted() != nil && now.Sub(a.UserTurnAt.AsTime()) > userWordFresh:
		a.UserTurnAt = nil
	}
}

// ── who may ──

// mayBeLed refuses a run that never changes lead.
func (d *Daemon) mayBeLed(r store.Reader, run *v1.Run) error {
	switch {
	case run.Status != v1.RunStatus_RUN_STATUS_OPEN:
		return failedPrecondition("%s is closed: the user resuming its lead in an app opens it again", runLabel(run))
	case run.CreatedBy.GetClass() == v1.ActorClass_ACTOR_CLASS_HOST:
		return failedPrecondition("%s is led from another host: change its lead there", runLabel(run))
	case d.recordingRun(r, run.Id):
		return failedPrecondition("%s interprets a recording: it keeps its own agent", runLabel(run))
	}
	own, err := ownRoot(r, run.Id)
	if err != nil {
		return err
	}
	if own.Plain {
		return failedPrecondition("%s is a plain conversation of the user's, not a run with a lead", runLabel(run))
	}
	return nil
}

// mayLead refuses an agent that may not lead another's run: it would command that run's agents and read what they report.
func (d *Daemon) mayLead(r store.Reader, a *v1.Agent, run *v1.Run) error {
	switch {
	case a.Role != v1.AgentRole_AGENT_ROLE_ROOT || a.Plain:
		return failedPrecondition("%s is not a run's lead", a.Name)
	case a.RemoteId != "" || a.HostId != "":
		return failedPrecondition("%s runs on another host: a run is led from its own", a.Name)
	case stopped(a):
		return failedPrecondition("%s is stopped: resume it first", a.Name)
	}
	if a.RunId == run.Id {
		if own, err := ownRoot(r, run.Id); err != nil || own.Id != a.Id {
			return failedPrecondition("%s is not the lead of %s any more", a.Name, runLabel(run))
		}
		return nil // its own run, handed back
	}
	switch {
	case d.crossHostBarred(r, a) || d.recordingRun(r, a.RunId):
		return denied("only an ordinary run's lead of this host may lead another run")
	}
	if _, down := stoodDown(r, a); down {
		return failedPrecondition("%s handed its own run over: it leads no other", a.Name)
	}
	if err := d.mayRead(r, a, run); err != nil {
		return err
	}
	if home, err := r.GetRun(a.RunId); err != nil || home.Status != v1.RunStatus_RUN_STATUS_OPEN {
		return failedPrecondition("the run of %s is closed", a.Name)
	}
	return nil
}

// mayRead refuses a lead whose model may not get another run's work: a free one, unless the user accepts that those train on
// what they are told, and never for a repo kept off free models.
func (d *Daemon) mayRead(r store.Reader, a *v1.Agent, run *v1.Run) error {
	agents, err := r.ListAgents(run.Id)
	if err != nil {
		return err
	}
	return d.mayReadOf(r, a, agents...)
}

// mayReadOf is mayRead for some agents of the run: those it has, or one about to join it (joinsLed).
func (d *Daemon) mayReadOf(r store.Reader, a *v1.Agent, agents ...*v1.Agent) error {
	if d.freeAgent(a) {
		if !d.trainingAcceptAll(r) {
			return denied("%s runs on a free model, which may lead another run only when `models.training` is `accept_all`", a.Name)
		}
		for _, c := range agents {
			if d.freeModelsOff(r, c.Repo) != "" {
				return denied("%s runs on a free model, and %s works in a repo kept from those (`repos.no_free_models`)", a.Name, c.Name)
			}
		}
	}
	if !d.connectorHolder(r, a) {
		for _, c := range agents {
			if len(c.Connectors) > 0 && !stopped(c) {
				return denied("%s uses the user's connected services, which %s may not", c.Name, a.Name)
			}
		}
	}
	return nil
}

// joinsLed refuses an agent a place in a run led by another run's lead that may not read what it reports (mayRead).
func (d *Daemon) joinsLed(r store.Reader, runID string, a *v1.Agent) error {
	run, err := r.GetRun(runID)
	if err != nil || run.LeadId == "" {
		return err
	}
	lead, err := r.GetAgent(run.LeadId)
	if err != nil {
		return err
	}
	return d.mayReadOf(r, lead, a)
}

// freeOffLed is why a lead keeps off free models for the runs of others it leads ("": it may), whatever CLI it runs on: the
// reason stands in place of a `repos.no_free_models` entry, as freeOffAgent's do.
func (d *Daemon) freeOffLed(r store.Reader, a *v1.Agent) string {
	if a.Role != v1.AgentRole_AGENT_ROLE_ROOT {
		return ""
	}
	led, err := ledRuns(r, a.Id)
	if err != nil {
		return ledRunListed
	}
	for _, run := range led {
		if !d.trainingAcceptAll(r) {
			return ledRunListed
		}
		agents, err := r.ListAgents(run.Id)
		if err != nil || slices.ContainsFunc(agents, func(c *v1.Agent) bool { return d.freeModelsOff(r, c.Repo) != "" }) {
			return ledRunListed
		}
	}
	return ""
}

// ledRefusal refuses a lead a model that is free or runs on another machine while it leads a run that may not go to one. A
// change of model in its own conversation carries what it read of that run along.
func (d *Daemon) ledRefusal(r store.Reader, a *v1.Agent, model string) error {
	if !d.freeModel(a.Kind, model) || d.freeOffLed(r, a) == "" {
		return nil
	}
	return failedPrecondition("%s leads another run too, and that run's work may not go to %s, which is a free model, runs on another machine, or has no known price: name another model, or give the run back first (`mesh hand-over --run-id <run> --back`)",
		a.Name, orDefaultModel(model))
}

// keepLed is a chain without the models ledRefusal refuses.
func (d *Daemon) keepLed(r store.Reader, a *v1.Agent, chain []string) []string {
	if d.freeOffLed(r, a) == "" {
		return chain
	}
	return slices.DeleteFunc(slices.Clone(chain), func(m string) bool { return d.freeModel(a.Kind, m) })
}

// sameProject reports whether a lead works in the project of another, or in a super project that holds it.
func (d *Daemon) sameProject(r store.Reader, lead, own *v1.Agent) bool {
	return d.leadsProject(r, lead, projectOf(own))
}

// leadsProject reports whether a lead works in a project, or in a super project that holds it.
func (d *Daemon) leadsProject(r store.Reader, lead *v1.Agent, of string) bool {
	by := projectOf(lead)
	if of == "" || by == "" {
		return false
	}
	return of == by || slices.ContainsFunc(d.groupsOf(r, of), func(g string) bool { return projectPath(d.groupDir(g)) == by })
}

// stoppedByUser reports whether the last thing that stopped an agent was the user's own device.
func stoppedByUser(r store.Reader, a *v1.Agent) bool {
	evs, err := r.AgentEvents(a.Id)
	if err != nil {
		return true // unread: the user is asked
	}
	by := false
	for _, ev := range evs {
		if ev.AgentId != a.Id {
			continue
		}
		switch p := ev.Payload.(type) {
		case *v1.Event_AgentRetired:
			by = isUser(r, ev.Actor)
		case *v1.Event_AgentExited:
			by = p.AgentExited.Reason == "killed"
		}
	}
	return by
}

// leadWait is what a take-over waits for now; LEAD_WAIT_UNSPECIFIED: nothing, the run moves. The reason is for a person.
func (d *Daemon) leadWait(r store.Reader, run *v1.Run, cur, to *v1.Agent, req *v1.LeadRequest) (v1.LeadWait, string) {
	now := d.now()
	quiet := now.Sub(cur.LastActivity.AsTime())
	limited := cur.State == v1.AgentState_AGENT_STATE_LIMITED || cur.State == v1.AgentState_AGENT_STATE_ERROR
	silent := cur.State == v1.AgentState_AGENT_STATE_WORKING && quiet > leadSilentAfter
	if !stopped(cur) && !limited && !silent {
		asked := now.Sub(req.At.AsTime())
		if req.UserAsked && (asked > leadAskCap || asked > leadAskIdle && atPrompt(cur.State) && quiet > leadAskIdle) {
			return v1.LeadWait_LEAD_WAIT_UNSPECIFIED, "its lead did not answer"
		}
		return v1.LeadWait_LEAD_WAIT_LEAD, cur.Name + " leads it and is asked"
	}
	// What the daemon does by itself comes first: a resume under way, the ones after a restart, a chain lead's move at a limit.
	if cur.PendingReopen != nil || d.bootHeld(cur.Id) {
		return v1.LeadWait_LEAD_WAIT_DAEMON, "the daemon is bringing " + cur.Name + " back"
	}
	if req.UserAsked {
		return v1.LeadWait_LEAD_WAIT_UNSPECIFIED, "the user asked for it"
	}
	if stopped(cur) && stoppedByUser(r, cur) {
		return v1.LeadWait_LEAD_WAIT_USER, "the user stopped " + cur.Name
	}
	if quiet < leadDaemonGrace {
		return v1.LeadWait_LEAD_WAIT_DAEMON, cur.Name + " only just stopped, and the daemon may bring it back"
	}
	own, err := ownRoot(r, run.Id)
	if err != nil || !d.sameProject(r, to, own) {
		return v1.LeadWait_LEAD_WAIT_USER, "it is another project's"
	}
	return v1.LeadWait_LEAD_WAIT_UNSPECIFIED, cur.Name + " stopped"
}

// ── the move ──

// leftOver is what a lead leaves another to see to: its questions to the user, and what was still to be done in its name.
type leftOver struct {
	asked     []*v1.Message
	held      []*v1.HeldTask
	schedules []*v1.Schedule
}

// moveDutiesTx gives what a lead has in a run to another agent: its children there, the mail it had not read, the plans and
// questions that wait on it, the permission prompts held for it, the asks it made, and what it left
// (leftOver), which it returns. handOver is a move between two leads that both go on: what it was told of the take-over itself stays with it. No
// event carries a parent: the apps list the agents again.
func (d *Daemon) moveDutiesTx(tx *store.Tx, runID string, from, to *v1.Agent, handOver bool) (left leftOver, err error) {
	if k, stands := keptRefusalOf(tx.Reader, from.Id); stands { // what a person refused the old lead stands for the new one
		if err := keepRefusalTx(tx, to.Id, k); err != nil {
			return left, err
		}
		if _, err := tellTx(tx, inRun(to, runID), alertHead("refusal", from.Id)+" "+refusalPassedOn(from.Name, k)); err != nil {
			return left, err
		}
	}
	if !handOver { // the job it waits on is its own, and goes where its conversation's work goes
		if err := moveLeadJob(tx, from.Id, to.Id); err != nil {
			return left, err
		}
	}
	agents, err := tx.ListAgents(runID)
	if err != nil {
		return left, err
	}
	for _, c := range agents { // the retired ones too, so a resume or a revive works
		if c.ParentId != from.Id || c.Id == to.Id {
			continue
		}
		c.ParentId = to.Id
		if err := tx.PutAgent(c); err != nil {
			return left, err
		}
	}
	// `Waiting` covers the read ones too: a plan the old lead opened and left unanswered. No event: the log is not a second
	// source of message routing, and a client's cached copy says the old ToId until it refetches (daemon/README.md).
	mail, err := tx.Inbox(from.Id, false)
	if err != nil {
		return left, err
	}
	waiting, err := tx.Waiting(from.Id)
	if err != nil {
		return left, err
	}
	seen := map[string]bool{}
	for _, m := range append(mail, waiting...) {
		if seen[m.Id] || m.RunId != runID || m.From.GetId() == to.Id || handOver && strings.HasPrefix(m.Body, handOverTag) {
			continue
		}
		seen[m.Id] = true
		m.ToId, m.ToName = to.Id, to.Name
		if err := tx.ReaddressMessage(m); err != nil {
			return left, err
		}
	}
	// A round the old lead opened collects its members' answers by caller: without this its summary would go to an agent
	// that leads nothing.
	asks, err := tx.OpenAsks()
	if err != nil {
		return left, err
	}
	queued, err := tx.QueuedAsks()
	if err != nil {
		return left, err
	}
	for _, ask := range append(asks, queued...) {
		if ask.CallerId != from.Id || ask.RunId != runID {
			continue
		}
		ask.CallerId, ask.CallerName = to.Id, to.Name
		if err := tx.ReaddressAsk(ask); err != nil {
			return left, err
		}
	}
	// What is still to be done in its name is the new lead's: a held task and a schedule act as who made them. Between two leads
	// they wait for the new one's word: what the old one wrote does not run with rights it may have lost.
	actor := &v1.Actor{Class: v1.ActorClass_ACTOR_CLASS_ROOT, Id: to.Id, Name: to.Name, RunId: runID}
	held, err := tx.HeldTasks(runID)
	if err != nil {
		return left, err
	}
	for _, h := range held {
		if h.From.GetId() != from.Id {
			continue
		}
		h.From = actor
		h.Paused = h.Paused || handOver
		left.held = append(left.held, h)
		if err := tx.ReassignHeldTask(h); err != nil {
			return left, err
		}
	}
	schedules, err := tx.ListSchedules()
	if err != nil {
		return left, err
	}
	for _, s := range schedules {
		if s.CreatedBy.GetId() != from.Id || orDefault(s.GetTarget().GetRunId(), s.CreatedBy.GetRunId()) != runID {
			continue
		}
		if s.GetTarget().GetMode() == v1.ScheduleMode_SCHEDULE_MODE_RUN {
			if handOver {
				continue // it belongs to the project, not to this run: it goes on as the lead that made it
			}
			s.CreatedBy = actor
			if err := tx.PutSchedule(s); err != nil {
				return left, err
			}
			continue // nothing for the new lead to decide
		}
		s.CreatedBy = actor
		if handOver && s.Enabled { // one the user switched off stays theirs to switch on
			switchOff(s, meshActor, "its run changed lead")
		}
		left.schedules = append(left.schedules, s)
		if err := tx.PutSchedule(s); err != nil {
			return left, err
		}
	}
	asked, err := tx.Waiting(userRecipient)
	if err != nil {
		return left, err
	}
	for _, m := range asked {
		if m.RunId != runID || m.From.GetId() != from.Id {
			continue
		}
		// The user's answer goes to whoever leads now, so the question is theirs.
		m.From = actor
		if err := tx.ReassignAsked(m); err != nil {
			return left, err
		}
		left.asked = append(left.asked, m)
	}
	if _, err := d.movePromisePartyTx(tx, from, to, runID); err != nil {
		return left, err
	}
	tx.AfterCommit(func() { d.perms.moveParent(runID, from.Id, to.Id) })
	return left, nil
}

// movePromptsTx moves the prompts the user queued in one lead's chat to another's. The queue's own events say it left one
// chat and joined the other, which is what a client draws.
func movePromptsTx(tx *store.Tx, from, to *v1.Agent) error {
	queued, err := tx.MoveQueuedPrompts(from.Id, to.Id)
	if err != nil {
		return err
	}
	for _, q := range queued {
		if _, err := tx.AppendEvent(&v1.Event{RunId: from.RunId, AgentId: from.Id, Payload: &v1.Event_PromptWithdrawn{
			PromptWithdrawn: &v1.PromptWithdrawn{PromptId: q.Id}}}); err != nil {
			return err
		}
		if _, err := tx.AppendEvent(&v1.Event{RunId: to.RunId, AgentId: to.Id, Payload: &v1.Event_PromptQueued{
			PromptQueued: &v1.PromptQueued{Prompt: q}}}); err != nil {
			return err
		}
	}
	return nil
}

// putLeadTx stores who leads a run now, with its event; any take-over that waited is over.
func putLeadTx(tx *store.Tx, run *v1.Run, from, to *v1.Agent, why string) error {
	run.LeadId, run.LeadRequest = to.Id, nil
	if to.RunId == run.Id {
		run.LeadId = ""
	}
	return leadEventTx(tx, run, from, to, why)
}

// leadEventTx stores the run and says it changed: its lead, or the take-over that waits.
func leadEventTx(tx *store.Tx, run *v1.Run, from, to *v1.Agent, why string) error {
	if err := tx.UpdateRun(run); err != nil {
		return err
	}
	_, err := tx.AppendEvent(&v1.Event{RunId: run.Id, AgentId: to.Id, Payload: &v1.Event_RunLeadChanged{RunLeadChanged: &v1.RunLeadChanged{
		Run: run, FromId: from.Id, FromName: from.Name, ToId: to.Id, ToName: to.Name, Why: why}}})
	return err
}

// moveLeadTx makes `to` the lead of a run in place of `from`. why is told to both and the user; by is who asked.
func (d *Daemon) moveLeadTx(tx *store.Tx, run *v1.Run, from, to *v1.Agent, by, why string, lost []string) error {
	own, err := ownRoot(tx.Reader, run.Id)
	if err != nil {
		return err
	}
	left, err := d.moveDutiesTx(tx, run.Id, from, to, true)
	if err != nil {
		return err
	}
	if from.Id == own.Id {
		if err := movePromptsTx(tx, from, to); err != nil {
			return err
		}
	}
	if to.Id != own.Id {
		// Who else has led these agents: their right to send mail unasked follows every one of them (callerChain).
		project, above, known := d.callerChain(tx.Reader, to)
		add := append([]string{project}, above...)
		if !known {
			add = append(add, unknownProject)
		}
		for _, p := range add {
			if !slices.Contains(run.LeadProjects, p) {
				run.LeadProjects = append(run.LeadProjects, p)
			}
		}
	}
	if err := putLeadTx(tx, run, from, to, why); err != nil {
		return err
	}
	switch {
	case to.Id == own.Id:
		err = putBrowseHeirTx(tx, own.Id, "")
	case from.Id == own.Id && from.State == v1.AgentState_AGENT_STATE_EXITED:
		// Retired, or the daemon would take it for a lead to bring back.
		if err = d.retireStoppedTx(tx, from, "its run was handed to "+to.Name); err == nil {
			err = putBrowseHeirTx(tx, own.Id, to.Id)
		}
	case from.Id == own.Id && stopped(from):
		err = putBrowseHeirTx(tx, own.Id, to.Id)
	}
	if err != nil {
		return err
	}
	return d.tellMoveTx(tx, run, from, to, by, why, left, lost)
}

// usersChoice is the reason recorded for a move the user made without giving one.
const usersChoice = "the user's choice"

func askedBy(by, why string) string {
	if why == usersChoice {
		return "asked by the user"
	}
	return "asked by " + by + ": " + why
}

// tellMoveTx tells the new lead what it has now, the run's live agents who their parent is, and a live old lead that it is
// done. The user is told by the caller, once the write has landed.
func (d *Daemon) tellMoveTx(tx *store.Tx, run *v1.Run, from, to *v1.Agent, by, why string, left leftOver, lost []string) error {
	agents, err := tx.ListAgents(run.Id)
	if err != nil {
		return err
	}
	ring := func(m *v1.Message, err error) error {
		if err == nil && m != nil {
			tx.AfterCommit(func() { d.ringMsg(m) })
		}
		return err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s You lead %s now, in place of %s, %s.\n", handOverTag, runLabel(run), from.Name, strings.TrimSuffix(askedBy(by, why), "."))
	if to.RunId != run.Id {
		fmt.Fprintf(&b, "Its agents stay in it and answer to you. Read `mesh brief --run-id %s` and its notes, %s, then carry on. "+
			"Name the run (`--run-id %s`) or the agent's id in a command about it; `mesh hand-over --run-id %s --back --why \"…\"` gives it back.\n",
			run.Id, filepath.Join(d.paths.RunDir(run.Id), "notes.md"), run.Id, run.Id)
	} else {
		b.WriteString("Run `mesh brief` and carry on.\n")
	}
	for _, a := range agents {
		if a.ParentId != to.Id || stopped(a) {
			continue
		}
		fmt.Fprintf(&b, "- %s (%s), %s: %s\n", a.Name, a.Id, strings.ToLower(strings.TrimPrefix(a.State.String(), "AGENT_STATE_")), firstLineOf(a.About, 100))
		if err := ring(tellMsgTx(tx, a, fmt.Sprintf("%s Your parent is now %s, in place of %s. Go on with your task; `mesh send parent` reaches the new one.",
			handOverTag, to.Name, from.Name), true)); err != nil {
			return err
		}
	}
	b.WriteString(leftLines(tx.Reader, from, left))
	if ps, err := tx.OpenPromisesFor(to.Id); err == nil {
		for _, p := range ps {
			if p.PromiserRunId != run.Id && p.WaiterRunId != run.Id {
				continue
			}
			if p.WaiterId == to.Id {
				then := ""
				if s := promiseThenForReader(p, to.Id); s != "" {
					then = "; " + s
				}
				fmt.Fprintf(&b, "- promise %s: you wait on %s: %s (due %s; `mesh promises`)%s\n", p.Id, p.PromiserName, promiseQuoted(p.BodyBy, p.Body, 200), promiseDueText(p), then)
			} else {
				fmt.Fprintf(&b, "- promise %s: %s waits on your word: %s (due %s; `mesh promise-update --id %s --body …`)\n", p.Id, p.WaiterName, promiseQuoted(p.BodyBy, p.Body, 200), promiseDueText(p), p.Id)
			}
		}
	}
	for _, l := range lost {
		b.WriteString("- " + l + "\n")
	}
	if err := ring(tellTx(tx, inRun(to, run.Id), strings.TrimSpace(b.String()))); err != nil {
		return err
	}
	if stopped(from) {
		return nil
	}
	end := "You are done with it."
	if from.RunId == run.Id {
		end = "You lead nothing now: say so to the user if they are with you, and end your turn; you are retired when idle."
	}
	return ring(tellMsgTx(tx, inRun(from, run.Id), fmt.Sprintf("%s %s leads %s now, %s. Its agents and your unread mail about it went there. %s",
		handOverTag, to.Name, runLabel(run), strings.TrimSuffix(askedBy(by, why), "."), end), true))
}

// leftLines lists for a new lead what the old one left, with the command that decides each.
func leftLines(r store.Reader, from *v1.Agent, left leftOver) string {
	var b strings.Builder
	for _, m := range left.asked {
		fmt.Fprintf(&b, "- open with the user, asked by %s: %s\n", from.Name, firstLineOf(m.Body, 200))
	}
	for _, h := range left.held {
		to := h.To
		if a, err := r.GetAgent(h.To); err == nil {
			to = a.Name
		}
		fmt.Fprintf(&b, "- task %s held for %s, not sent until you say so: `mesh send-held --id %s` or `mesh cancel-held --id %s` (`mesh held --run-id %s` has it whole). It begins: %s\n",
			h.Id, to, h.Id, h.Id, h.RunId, firstLineOf(h.Body, 160))
	}
	for _, s := range left.schedules {
		fmt.Fprintf(&b, "- schedule %s (%s), switched off: `mesh schedule enable --id %s` or `mesh schedule remove --id %s` (`mesh schedule show --id %s` has it whole). It starts a worker on: %s\n",
			s.Name, s.Id, s.Id, s.Id, s.Id, firstLineOf(s.GetTarget().GetTask(), 160))
	}
	return b.String()
}

// tellUserMove tells the user a run changed lead; its row in the apps gives it back.
func (d *Daemon) tellUserMove(ctx context.Context, run *v1.Run, from, to *v1.Agent, by, why string, lost []string) {
	if d.push == nil {
		return
	}
	body := fmt.Sprintf("In place of %s, %s", from.Name, askedBy(by, why))
	if to.RunId != run.Id {
		body += " (undo: Give back, in the run's menu)"
	}
	if len(lost) > 0 {
		body = strings.Join(lost, " ") + " " + body
	}
	d.push.announce(context.WithoutCancel(ctx), &v1.Event{RunId: run.Id, AgentId: to.Id}, &notice.Notice{Kind: notice.Notify,
		Title: say.Say("{agent} leads {run}", to.Name, orDefault(run.Title, "run "+run.Id)), Body: notice.Brief(body), AgentID: to.Id, Tab: notice.TabChat,
		ForUser: true, Tag: "lead-change:" + run.Id})
}

// unaskedLost says which of a run's agents can no longer send mail without asking once `to` leads them (callerChain).
func (d *Daemon) unaskedLost(ctx context.Context, r store.Reader, run *v1.Run, to *v1.Agent) []string {
	if to.RunId == run.Id {
		return nil // its own lead was in the chain all along
	}
	snap, err := d.connectorsSoon(ctx, r)
	if err != nil || snap == nil {
		return nil
	}
	agents, err := r.ListAgents(run.Id)
	if err != nil {
		return nil
	}
	project, above, known := d.callerChain(r, to)
	var out []string
	for _, a := range agents {
		if a.Role == v1.AgentRole_AGENT_ROLE_ROOT || stopped(a) || len(a.Connectors) == 0 {
			continue
		}
		p, up, ok := d.callerChain(r, a)
		for _, acc := range snap.reach(p) {
			before := &v1.CallConnectorRequest{Project: p, Above: up, NeverUnasked: !ok}
			after := &v1.CallConnectorRequest{Project: p, Above: append(append(slices.Clone(up), project), above...), NeverUnasked: !ok || !known}
			if maySendUnasked(snap, before, acc) && !maySendUnasked(snap, after, acc) {
				out = append(out, fmt.Sprintf("%s now asks the user before it sends mail as %s: the project of %s may not send it unasked.", a.Name, acc.Name, to.Name))
			}
		}
	}
	return out
}

// ── the action ──

// HandOverRun takes, gives, returns or answers for a run's lead.
func (d *Daemon) HandOverRun(ctx context.Context, req *connect.Request[v1.HandOverRunRequest]) (*connect.Response[v1.HandOverRunResponse], error) {
	if err := d.requireTrustedRoot(ctx); err != nil {
		return nil, err
	}
	m, actor := req.Msg, auth.ActorFrom(ctx)
	agent := IsAgent(actor.Class)
	why := strings.TrimSpace(m.Why)
	switch {
	case m.Decision != "" && m.Decision != "accept" && m.Decision != "decline":
		return nil, invalid("decision %q: accept or decline", m.Decision)
	case m.Decision != "" && (m.Back || m.To != ""), m.Back && m.To != "":
		return nil, invalid("one of --to, --back and --decision")
	case agent && m.Decision == "" && why == "":
		return nil, invalid("say why (--why): both leads and the user read it")
	case len(why) > 500:
		return nil, invalid("--why is one line (at most 500 bytes)")
	}
	runID := m.RunId
	if runID == "" && agent {
		runID = actor.RunId
	}
	if runID == "" {
		return nil, invalid("name the run (--run-id)")
	}
	r := d.store.Read(ctx)
	run, err := r.GetRun(runID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, notFound("no run %q", runID)
	} else if err != nil {
		return nil, err
	}
	if why == "" {
		why = usersChoice
	}
	c := leadChange{run: run.Id, why: why, by: "the user", meta: m.Meta}
	if agent {
		c.by = actor.Name
	}
	switch {
	case m.Decision == "decline":
		return d.declineLead(ctx, m, run.Id)
	case m.Decision == "accept":
		if run.LeadRequest == nil {
			return nil, failedPrecondition("no take-over of %s waits for an answer", runLabel(run))
		}
		c.to, c.accept, c.why = run.LeadRequest.AgentId, true, run.LeadRequest.Why
		c.by = run.LeadRequest.AgentName
	case m.Back:
		own, err := ownRoot(r, run.Id)
		if err != nil {
			return nil, err
		}
		if run.LeadId == "" {
			return nil, failedPrecondition("%s is led by its own lead, %s", runLabel(run), own.Name)
		}
		c.to = own.Id
	case m.To != "":
		to, err := d.findLead(r, m.To)
		if err != nil {
			return nil, err
		}
		c.to = to.Id
	case agent:
		c.to = actor.Id
	default:
		return nil, invalid("name the lead that gets the run (--to), or give it back (--back)")
	}
	return d.changeLead(ctx, c)
}

// findLead finds a lead by its agent id, its run's id, or a name among the open runs' leads.
func (d *Daemon) findLead(r store.Reader, ref string) (*v1.Agent, error) {
	if a, err := r.GetAgent(ref); err == nil {
		if a.Role != v1.AgentRole_AGENT_ROLE_ROOT {
			return nil, failedPrecondition("%s is not a run's lead", a.Name)
		}
		return a, nil
	}
	runs, err := r.ListRuns(false)
	if err != nil {
		return nil, err
	}
	var found []*v1.Agent
	for _, run := range runs {
		own, err := ownRoot(r, run.Id)
		if err != nil {
			continue
		}
		if run.Id == ref || run.Id+"/"+own.Name == ref {
			return own, nil
		}
		if own.Name == ref && !stopped(own) {
			found = append(found, own)
		}
	}
	switch len(found) {
	case 1:
		return found[0], nil
	case 0:
		return nil, notFound("no lead %q in an open run", ref)
	}
	of := make([]string, len(found))
	for i, a := range found {
		of[i] = a.RunId
	}
	return nil, invalid("several leads are called %q: name its run (%s)", ref, strings.Join(of, ", "))
}

// leadChange is one change of a run's lead asked for.
type leadChange struct {
	run, to string
	by, why string
	accept  bool // the answer to the take-over that waits
	pass    bool // the daemon's own pass, for the take-over that waits
	meta    *v1.RequestMeta
}

// changeLead makes a change of lead, or stores the take-over that has to wait. Who may is decided inside the write: two
// leads after one run see each other there.
func (d *Daemon) changeLead(ctx context.Context, c leadChange) (*connect.Response[v1.HandOverRunResponse], error) {
	ctx = context.WithoutCancel(ctx) // a caller that hangs up midway leaves nothing half done
	r := d.store.Read(ctx)
	run, err := r.GetRun(c.run)
	if err != nil {
		return nil, err
	}
	target, err := r.GetAgent(c.to)
	if err != nil {
		return nil, err
	}
	lost := d.unaskedLost(ctx, r, run, target)
	if lead, err := d.runRoot(r, run.Id); err == nil && stopped(lead) {
		// It is retired in the write below: a reopen in flight finishes first, and none starts after.
		mu := d.agentLock(lead.Id)
		mu.Lock()
		defer mu.Unlock()
	}
	// Its own lead, given the run back, is resumed in the same write.
	woken := func(bool) {}
	own, err := ownRoot(r, run.Id)
	if err != nil {
		return nil, err
	}
	wake := target.Id == own.Id && stopped(target)
	if wake {
		if woken, err = d.prepareWake(ctx, target); err != nil {
			return nil, err
		}
	}
	out := &v1.HandOverRunResponse{}
	var from, to *v1.Agent
	var waitsWhy string
	var newWait bool
	change := func(tx *store.Tx) error {
		out.Reset()
		cur, err := tx.GetRun(c.run)
		if err != nil {
			return err
		}
		if err := d.mayBeLed(tx.Reader, cur); err != nil {
			return err
		}
		if from, err = d.runRoot(tx.Reader, cur.Id); err != nil {
			return err
		}
		if to, err = tx.GetAgent(c.to); err != nil {
			return err
		}
		if from.Id == to.Id {
			return failedPrecondition("%s already leads %s", to.Name, runLabel(cur))
		}
		own, err := ownRoot(tx.Reader, cur.Id)
		if err != nil {
			return err
		}
		back := to.Id == own.Id
		if !back || !stopped(to) {
			if err := d.mayLead(tx.Reader, to, cur); err != nil {
				return err
			}
		}
		now, err := d.leadConsent(tx, cur, from, to, c, out, &waitsWhy, &newWait)
		if err != nil || !now {
			return err
		}
		if err := d.moveLeadTx(tx, cur, from, to, c.by, c.why, lost); err != nil {
			return err
		}
		if back && stopped(to) {
			if to, err = tx.GetAgent(to.Id); err != nil {
				return err
			}
			if _, err := d.revive(tx, to, reviveSpec{why: "its run was given back"}); err != nil {
				return err
			}
			if err := tx.PutAgent(to); err != nil {
				return err
			}
		}
		out.Run, out.Lead, out.Moved, out.Notes = cur, d.view(to), true, lost
		return nil
	}
	if c.pass {
		err = d.store.Write(ctx, meshdActor, "", change)
	} else {
		var replayed bool
		replayed, err = d.write(ctx, c.meta, agentmeshv1connect.MeshServiceHandOverRunProcedure, out, change)
		if replayed {
			woken(false)
			return connect.NewResponse(out), err
		}
	}
	woken(err != nil)
	if err != nil {
		if wake {
			d.rt.guard.release(target.Id) // the write failed, maybe after the guard passed: nothing was requested
		}
		return nil, err
	}
	switch {
	case out.Moved:
		d.log.Info("a run changed lead", "run", c.run, "from", from.Name, "to", to.Name, "by", c.by, "why", c.why)
		d.tellUserMove(ctx, out.Run, from, to, c.by, c.why, lost)
		if from.State == v1.AgentState_AGENT_STATE_RETIRED {
			if err := d.finishRetire(ctx, from.Id); err != nil {
				d.log.Warn("ending a lead that handed its run over", "agent", from.Name, "err", err)
			}
		}
		d.deliverSoon(to.Id)
	case newWait && out.Run.LeadRequest.WaitsFor == v1.LeadWait_LEAD_WAIT_USER && d.push != nil:
		d.push.announce(ctx, &v1.Event{RunId: c.run, AgentId: to.Id}, &notice.Notice{Kind: notice.Question,
			Title: say.Say("{agent} asks to lead {run}", to.Name, orDefault(out.Run.Title, "run "+c.run)), Body: notice.Brief(say.Say("{why} (you are asked because {reason})", c.why, waitsWhy)),
			AgentID: from.Id, Tab: notice.TabChat, ForUser: true, Tag: "lead-change:" + c.run})
	}
	return connect.NewResponse(out), nil
}

// leadConsent says whether a change of lead goes ahead now. When it has to wait it is stored on the run and said in out.
func (d *Daemon) leadConsent(tx *store.Tx, run *v1.Run, from, to *v1.Agent, c leadChange, out *v1.HandOverRunResponse, why *string, fresh *bool) (bool, error) {
	req := run.LeadRequest
	waits := func(w v1.LeadWait, reason string) error {
		*why = reason
		*fresh = req.WaitsFor != w
		req.WaitsFor = w
		run.LeadRequest = req
		out.Run, out.Lead = run, d.view(from)
		switch w {
		case v1.LeadWait_LEAD_WAIT_LEAD:
			out.Notes = []string{"Asked " + from.Name + ", which leads the run. You are told when it answers; end your turn."}
			if req.UserAsked {
				out.Notes = []string{fmt.Sprintf("Asked %s to finish its notes and hand over. The run moves when it accepts, after %d minutes at its prompt, or %d minutes from now at most. End your turn.",
					from.Name, int(leadAskIdle.Minutes()), int(leadAskCap.Minutes()))}
			}
		case v1.LeadWait_LEAD_WAIT_USER:
			out.Notes = []string{"The user is asked, because " + reason + ". The run's agents work on meanwhile. You are told the answer; end your turn."}
		default:
			out.Notes = []string{"Not yet: " + reason + ". The daemon looks again by itself and tells you; end your turn."}
		}
		if !*fresh {
			return tx.UpdateRun(run)
		}
		if w == v1.LeadWait_LEAD_WAIT_LEAD {
			req.At = timestamppb.New(tx.Now()) // its time to answer runs from here
			text := fmt.Sprintf("%s %s (%s) asks to lead your run: %s\n", handOverTag, to.Name, to.RunId, req.Why)
			if req.UserAsked {
				text += fmt.Sprintf("The user asked for it. Write what your successor needs into the run's notes.md now, then `mesh hand-over --run-id %s --decision accept`. It moves anyway after %d minutes at your prompt, or %d in all.",
					run.Id, int(leadAskIdle.Minutes()), int(leadAskCap.Minutes()))
			} else {
				text += fmt.Sprintf("It is yours to decide: `mesh hand-over --run-id %s --decision accept` (write your notes.md first), or `--decision decline --why \"…\"`.", run.Id)
			}
			told, err := tellTx(tx, inRun(from, run.Id), text)
			if err != nil {
				return err
			}
			tx.AfterCommit(func() { d.ringMsg(told) })
		}
		return leadEventTx(tx, run, from, from, req.Why)
	}

	switch {
	case c.pass:
		if req == nil || req.AgentId != to.Id {
			return false, failedPrecondition("the take-over is over")
		}
		if req.LeadId != from.Id { // the run's lead was switched meanwhile: the new one is asked
			req.LeadId, req.LeadName, req.At, req.WaitsFor = from.Id, from.Name, timestamppb.New(tx.Now()), v1.LeadWait_LEAD_WAIT_UNSPECIFIED
		}
	case c.accept:
		if req == nil || req.AgentId != to.Id {
			return false, failedPrecondition("no take-over of %s waits for an answer", runLabel(run))
		}
		if isUser(tx.Reader, tx.Actor) || tx.Actor.Id == from.Id && !stopped(from) {
			return true, nil
		}
		return false, denied("only the user, or %s, which leads the run, may accept", from.Name)
	case isUser(tx.Reader, tx.Actor), tx.Actor.Id == from.Id:
		return true, nil // the user, or the lead giving its run away or back
	case tx.Actor.Id != to.Id:
		return false, denied("only %s, which leads %s, or the user may give it away", from.Name, runLabel(run))
	default:
		asked := d.userSpoke(to)
		if req != nil && req.AgentId != to.Id {
			if !asked || req.UserAsked {
				return false, failedPrecondition("%s asked to lead %s first, and that waits: ask it, or the user", req.AgentName, runLabel(run))
			}
			if err := d.tellAskerTx(tx, req, "The user asked "+to.Name+" to lead "+runLabel(run)+" instead: your take-over is dropped."); err != nil {
				return false, err
			}
			req = nil
		}
		if req == nil {
			req = &v1.LeadRequest{AgentId: to.Id, AgentName: to.Name, AgentRunId: to.RunId, LeadId: from.Id, LeadName: from.Name, At: timestamppb.New(tx.Now())}
		}
		if asked && !req.UserAsked {
			req.UserAsked, req.At, req.WaitsFor = true, timestamppb.New(tx.Now()), v1.LeadWait_LEAD_WAIT_UNSPECIFIED // asked again, with the user behind it
		}
		req.Why = c.why
	}
	w, reason := d.leadWait(tx.Reader, run, from, to, req)
	if w == v1.LeadWait_LEAD_WAIT_UNSPECIFIED {
		return true, nil
	}
	return false, waits(w, reason)
}

// tellAskerTx tells the lead that asked for a run what became of it.
func (d *Daemon) tellAskerTx(tx *store.Tx, req *v1.LeadRequest, text string) error {
	a, err := tx.GetAgent(req.AgentId)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil || stopped(a) {
		return err
	}
	m, err := tellTx(tx, a, handOverTag+" "+text)
	if err == nil {
		tx.AfterCommit(func() { d.ringMsg(m) })
	}
	return err
}

// declineLead ends a take-over that waits: the user, the run's lead (unless the user asked for it), or the lead that asked.
func (d *Daemon) declineLead(ctx context.Context, m *v1.HandOverRunRequest, runID string) (*connect.Response[v1.HandOverRunResponse], error) {
	out := &v1.HandOverRunResponse{}
	_, err := d.write(ctx, m.Meta, agentmeshv1connect.MeshServiceHandOverRunProcedure, out, func(tx *store.Tx) error {
		run, err := tx.GetRun(runID)
		if err != nil {
			return err
		}
		req := run.LeadRequest
		if req == nil {
			return failedPrecondition("no take-over of %s waits for an answer", runLabel(run))
		}
		lead, err := d.runRoot(tx.Reader, run.Id)
		if err != nil {
			return err
		}
		who := "The user"
		if !isUser(tx.Reader, tx.Actor) {
			who = tx.Actor.Name
			switch {
			case tx.Actor.Id == req.AgentId:
			case tx.Actor.Id != lead.Id:
				return denied("only the user, %s, which leads the run, or %s, which asked, may decline", lead.Name, req.AgentName)
			case req.UserAsked:
				return denied("the user asked for this one: tell them (`mesh send user`) if it should not happen")
			}
		}
		if tx.Actor.Id != req.AgentId {
			text := who + " declined: " + runLabel(run) + " stays with " + lead.Name + "."
			if w := strings.TrimSpace(m.Why); w != "" {
				text += " " + w
			}
			if err := d.tellAskerTx(tx, req, text); err != nil {
				return err
			}
		}
		run.LeadRequest = nil
		out.Run, out.Lead = run, d.view(lead)
		return leadEventTx(tx, run, lead, lead, "declined")
	})
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(out), nil
}

// ── the daemon's pass ──

// leadPass moves the take-overs that waited long enough, drops the dead ones, and retires the old leads that are idle. What
// it reads is stored, so a restart loses nothing.
func (d *Daemon) leadPass(ctx context.Context) {
	runs, err := d.store.Read(ctx).ListRuns(false)
	if err != nil {
		return
	}
	for _, run := range runs {
		if ctx.Err() != nil {
			return
		}
		if req := run.LeadRequest; req != nil {
			d.leadRequestDue(ctx, run, req)
		}
		if run.LeadId != "" {
			if err := d.releaseUnfit(ctx, run); err != nil {
				d.log.Warn("giving a run back whose lead may not have it", "run", run.Id, "err", err)
			}
			if err := d.retireStoodDown(ctx, run); err != nil {
				d.log.Warn("retiring a lead that handed its run over", "run", run.Id, "err", err)
			}
		}
	}
}

func (d *Daemon) leadRequestDue(ctx context.Context, run *v1.Run, req *v1.LeadRequest) {
	r := d.store.Read(ctx)
	to, err := r.GetAgent(req.AgentId)
	over := ""
	switch {
	case err != nil:
		over = "the lead that asked is gone"
	case to.PendingReopen != nil || d.bootHeld(to.Id):
		return // a restart is bringing it back
	case d.now().Sub(req.At.AsTime()) > leadAskExpiry:
		over = "nobody answered it in a day"
	default:
		if err := d.mayLead(r, to, run); err != nil {
			over = errMessage(err)
		}
	}
	if over == "" {
		cur, err := d.runRoot(r, run.Id)
		if err != nil {
			return
		}
		if req.WaitsFor == v1.LeadWait_LEAD_WAIT_USER && cur.Id == req.LeadId && stopped(cur) {
			return // the user's to answer, and why it stopped is a read of all the run's events
		}
		if w, _ := d.leadWait(r, run, cur, to, req); w == req.WaitsFor && cur.Id == req.LeadId {
			return // as it was
		}
		if _, err := d.changeLead(ctx, leadChange{run: run.Id, to: to.Id, by: req.AgentName, why: req.Why, pass: true}); err != nil {
			d.log.Warn("a take-over that waited", "run", run.Id, "to", to.Name, "err", err)
		}
		return
	}
	if err := d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error {
		cur, err := tx.GetRun(run.Id)
		if err != nil || cur.LeadRequest == nil || cur.LeadRequest.AgentId != req.AgentId {
			return err
		}
		lead, err := d.runRoot(tx.Reader, cur.Id)
		if err != nil {
			return err
		}
		if err := d.tellAskerTx(tx, req, "Your take-over of "+runLabel(cur)+" is dropped: "+over+"."); err != nil {
			return err
		}
		cur.LeadRequest = nil
		return leadEventTx(tx, cur, lead, lead, over)
	}); err != nil {
		d.log.Warn("dropping a take-over", "run", run.Id, "err", err)
	}
}

// retireStoodDown retires a run's own lead once another leads the run and it has nothing left: at its prompt for a while,
// no prompt queued, nobody typing, and no other run it leads. A session of the user's own (adopted) is left alone.
func (d *Daemon) retireStoodDown(ctx context.Context, run *v1.Run) error {
	due := func(r store.Reader) (*v1.Agent, bool, error) {
		own, err := ownRoot(r, run.Id)
		if err != nil || own.State == v1.AgentState_AGENT_STATE_RETIRED || isAdopted(own) || own.Bridge {
			return nil, false, err
		}
		if _, down := stoodDown(r, own); !down {
			return nil, false, nil
		}
		if stopped(own) {
			return own, true, nil
		}
		if !atPrompt(own.State) || d.now().Sub(own.LastActivity.AsTime()) < leadStandDownIdle || d.hasRing(own.Id) {
			return nil, false, nil
		}
		if qs, err := r.QueuedPrompts(own.Id); err != nil || len(qs) > 0 {
			return nil, false, err
		}
		led, err := ledRuns(r, own.Id)
		return own, err == nil && len(led) == 0, err
	}
	own, ok, err := due(d.store.Read(ctx))
	if err != nil || !ok {
		return err
	}
	if own.TerminalId != "" && d.rt.term != nil {
		if typing, err := d.userTyping(ctx, own.TerminalId); err != nil || typing {
			return err
		}
	}
	mu := d.agentLock(own.Id)
	mu.Lock()
	defer mu.Unlock()
	retired := false
	if err := d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error {
		cur, ok, err := due(tx.Reader)
		if err != nil || !ok || cur.Id != own.Id {
			return err
		}
		lead, err := d.runRoot(tx.Reader, run.Id)
		if err != nil {
			return err
		}
		retired = true
		reason := "it handed its run to " + lead.Name
		if stopped(cur) {
			err = d.retireStoppedTx(tx, cur, reason)
		} else {
			_, err = d.retireTx(tx, cur, reason)
		}
		if err != nil {
			return err
		}
		return putBrowseHeirTx(tx, cur.Id, lead.Id)
	}); err != nil || !retired {
		return err
	}
	return d.finishRetire(ctx, own.Id)
}

// ── the edges ──

// carryLedTx gives a lead that is switched to another CLI's successor the runs it leads beside its own, and its own
// take-over that waits.
func (d *Daemon) carryLedTx(tx *store.Tx, from, to *v1.Agent) error {
	runs, err := tx.ListRuns(true)
	if err != nil {
		return err
	}
	for _, run := range runs {
		asks := run.LeadRequest != nil && run.LeadRequest.AgentId == from.Id
		if asks {
			run.LeadRequest.AgentId, run.LeadRequest.AgentName = to.Id, to.Name
		}
		if run.LeadId != from.Id {
			if asks {
				if err := tx.UpdateRun(run); err != nil {
					return err
				}
			}
			continue
		}
		if err := d.mayRead(tx.Reader, to, run); err != nil {
			if err := d.releaseTx(tx, run, from, errMessage(err)); err != nil {
				return err
			}
			continue
		}
		if _, err := d.moveDutiesTx(tx, run.Id, from, to, false); err != nil {
			return err
		}
		run.LeadId = to.Id
		if err := leadEventTx(tx, run, from, to, "switched to another CLI"); err != nil {
			return err
		}
	}
	return nil
}

// releaseTx gives a run back to its own lead, stopped if it is, because the one that led it may not any more. The user is told:
// a run whose lead is stopped waits for them.
func (d *Daemon) releaseTx(tx *store.Tx, run *v1.Run, from *v1.Agent, why string) error {
	own, err := ownRoot(tx.Reader, run.Id)
	if err != nil {
		return err
	}
	if err := d.moveLeadTx(tx, run, from, own, "the daemon", why, nil); err != nil {
		return err
	}
	tx.AfterCommit(func() {
		if d.push == nil {
			return
		}
		title := say.Say("{agent} leads {run} again", own.Name, orDefault(run.Title, "run "+run.Id))
		if stopped(own) {
			title = say.Say("{run} has no lead", orDefault(run.Title, "run "+run.Id))
		}
		n := &notice.Notice{Kind: notice.Notify, Title: title,
			Body: notice.Brief(say.Say("{why}. Resume its own lead, or hand it over, in the run's menu.", why)), AgentID: own.Id, Tab: notice.TabChat,
			ForUser: true, Tag: "lead-change:" + run.Id}
		// Not here: a notice is recorded in the store, whose write lock this still holds.
		d.goBG(func() {
			ctx, cancel := d.stopCtx()
			defer cancel()
			d.push.announce(ctx, &v1.Event{RunId: run.Id, AgentId: own.Id}, n)
		})
	})
	return nil
}

// priceKnown reports whether a lead's model can be judged now. Only a model OpenCode prices may have to wait: a daemon that just
// started has not read the listing yet. It waits leadPriceGrace at most, and not at all where no OpenCode can give it.
func (d *Daemon) priceKnown(ctx context.Context, a *v1.Agent) bool {
	if isLocalModel(a.Model) || a.Kind != opencode.Kind && !goModel(a.Kind, a.Model) || strings.HasSuffix(a.Model, "-free") {
		return true
	}
	if _, known := d.openCodeCosts(); known {
		return true
	}
	d.warmOpenCodeModels(ctx, opencode.Kind)
	_, known := d.openCodeCosts()
	_, have := d.opencodeBinary()
	return known || !have || d.now().Sub(d.startedAt) > leadPriceGrace
}

// releaseUnfit gives back a run whose lead may not have it any more: its model or the user's rules changed.
func (d *Daemon) releaseUnfit(ctx context.Context, run *v1.Run) error {
	unfit := func(r store.Reader, run *v1.Run) (*v1.Agent, error) {
		lead, err := r.GetAgent(run.LeadId)
		if run.LeadId == "" || err != nil {
			return nil, nil
		}
		return lead, d.mayRead(r, lead, run)
	}
	if lead, err := unfit(d.store.Read(ctx), run); err == nil || !d.priceKnown(ctx, lead) {
		return nil
	}
	return d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error {
		cur, err := tx.GetRun(run.Id)
		if err != nil || cur.LeadId == "" {
			return err
		}
		lead, why := unfit(tx.Reader, cur)
		if why == nil {
			return nil
		}
		return d.releaseTx(tx, cur, lead, errMessage(why))
	})
}

// releaseLedTx gives the runs led by agents about to be deleted back to their own leads, stopped as they are.
func (d *Daemon) releaseLedTx(tx *store.Tx, runID string) error {
	runs, err := tx.ListRuns(true)
	if err != nil {
		return err
	}
	for _, run := range runs {
		if run.LeadId == "" || run.Id == runID {
			continue
		}
		lead, err := tx.GetAgent(run.LeadId)
		if err != nil || lead.RunId != runID {
			continue
		}
		own, err := ownRoot(tx.Reader, run.Id)
		if err != nil {
			return err
		}
		moved, err := d.moveDutiesTx(tx, run.Id, lead, own, true)
		if err != nil {
			return err
		}
		// What is left is about the take-over itself: nobody is there to be rung for it.
		left, err := tx.Inbox(lead.Id, false)
		if err != nil {
			return err
		}
		for _, m := range left {
			if m.RunId != run.Id {
				continue
			}
			m.ReadAt = timestamppb.New(tx.Now())
			if m.DeliveredAt == nil {
				m.DeliveredAt = m.ReadAt
			}
			if err := tx.PutMessage(m); err != nil {
				return err
			}
		}
		if err := putLeadTx(tx, run, lead, own, "the run of "+lead.Name+" was deleted"); err != nil {
			return err
		}
		told, err := tellTx(tx, own, strings.TrimSpace(fmt.Sprintf("%s You lead your run again: the run of %s, which led it, was deleted. Run `mesh brief` and carry on.\n%s",
			handOverTag, lead.Name, leftLines(tx.Reader, lead, moved))))
		if err != nil {
			return err
		}
		tx.AfterCommit(func() { d.ringMsg(told) })
	}
	return nil
}

// ledUndone names the other runs a lead leaves without one when it stops.
func ledUndone(r store.Reader, a *v1.Agent) []string {
	led, err := ledRuns(r, a.Id)
	if err != nil {
		return nil
	}
	out := make([]string, 0, len(led))
	for _, run := range led {
		live := 0
		if agents, err := r.ListAgents(run.Id); err == nil {
			for _, c := range agents {
				if c.Role != v1.AgentRole_AGENT_ROLE_ROOT && !stopped(c) {
					live++
				}
			}
		}
		out = append(out, fmt.Sprintf("it also leads %s, with %d running agents, which has no lead until it is resumed or another takes it", runLabel(run), live))
	}
	return out
}

// revivesLead reports whether a resume is another lead bringing a run's stopped lead back as it was, in its own run, which it
// may when the user has just asked for it. Anything more (a task, a model) would be a command across runs.
func (d *Daemon) revivesLead(r store.Reader, actor *v1.Actor, a *v1.Agent, m *v1.ResumeAgentRequest) (bool, error) {
	if actor.GetClass() != v1.ActorClass_ACTOR_CLASS_ROOT || a.Role != v1.AgentRole_AGENT_ROLE_ROOT || a.Id == actor.Id ||
		a.RunId == actor.RunId || m.RunId != "" && m.RunId != a.RunId {
		return false, nil
	}
	me, ok := d.trustedAgentRowR(r, actor)
	if !ok || me.Plain || d.crossHostBarred(r, me) {
		return false, denied("only an ordinary run's lead may bring another run's lead back")
	}
	run, err := r.GetRun(a.RunId)
	if err != nil {
		return false, err
	}
	if err := d.mayBeLed(r, run); err != nil {
		return false, err
	}
	if strings.TrimSpace(m.Task) != "" || m.Plan || m.Tier != "" || m.Model != "" || m.Effort != "" || m.Launch != nil || len(m.Mcp) > 0 || m.Focus != "" {
		return false, denied("another run's lead comes back as it was: no task, model or launch arguments. `mesh hand-over --run-id %s` takes the run instead", a.RunId)
	}
	if !d.userSpoke(me) {
		return false, denied("bringing another run's lead back is the user's to ask for: `mesh send user --type question --only outward --meanwhile \"…\"`, and do it once they answer. `mesh hand-over --run-id %s --why \"…\"` takes the run", a.RunId)
	}
	return true, nil
}

// leadBack is what a lead that is resumed with no task is told, so it does not sit at an idle prompt: one the user retired
// and resumes, or one another lead brings back. "" for any other resume.
func (d *Daemon) leadBack(tx *store.Tx, a *v1.Agent, byLead, task bool) string {
	switch {
	case byLead:
		return handOverTag + " You were brought back at the user's request by " + tx.Actor.Name + " (run " + tx.Actor.RunId + "). Run `mesh brief` and carry on."
	case task || a.State != v1.AgentState_AGENT_STATE_RETIRED || !isLead(a) || !isUser(tx.Reader, tx.Actor):
		return ""
	}
	return handOverTag + " The user brought you back. Run `mesh brief` and carry on."
}
