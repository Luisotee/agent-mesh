package daemon

import (
	"context"
	"errors"
	"strings"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/ids"
	"github.com/Luisotee/agent-mesh/daemon/internal/notice"
	"github.com/Luisotee/agent-mesh/daemon/internal/say"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// The daemon decides once what deserves telling the user (docs/apps.md, "Notifications"): `decide` turns a committed
// event into notices, each is stored as a UserNotice event, and the phones' pushes and the apps' notifications and
// Activity list all follow that event. A notice with ForUser false is for the Activity list only.

// needsInputGrace overrides `notify.stuck_after` when it is not zero (a variable for tests, which shorten it). A worker's
// prompt the daemon holds for its lead is the lead's to answer, and the user is told when the hold ends unanswered
// (`announcePermissionExpired`); one it never held waits `notify.stuck_after` (its lead has been told at
// `accountability.input_after` and unsticks what it can) before the user is told it is stuck.
var needsInputGrace time.Duration

// stuckAfter is how long a worker may sit at a prompt nobody holds before the user is told.
func (d *Daemon) stuckAfter(ctx context.Context) time.Duration {
	if needsInputGrace > 0 {
		return needsInputGrace
	}
	v, err := d.secondsSetting(ctx, "notify.stuck_after")
	if err != nil {
		d.log.Warn("notice: reading notify.stuck_after", "err", err)
		return 300 * time.Second
	}
	return v
}

// runState is what decide remembers of a run: the lead's finish, told once until the run gets work again.
type runState struct{ finished bool }

// decide returns the notices an event makes. lookup finds an agent (nil when unknown); r reads the store as of now.
func (p *pusher) decide(r store.Reader, e *v1.Event, lookup func(string) *v1.Agent) []*notice.Notice {
	d := p.d
	switch pl := e.Payload.(type) {
	case *v1.Event_AgentSpawned:
		p.runOf(e.RunId).finished = false
	case *v1.Event_AgentStateChanged:
		a := lookup(e.AgentId)
		ch := pl.AgentStateChanged
		if a == nil || ch.To == ch.From {
			return nil
		}
		body := notice.Brief(ch.Detail)
		// Only a lead's or a plain agent's stop is the user's: a worker's goes to its lead, which handles it (the daemon
		// tells it of an error or a limit), so the user's list gets it as Activity.
		mine := !owesParent(a)
		at := func(kind, title, def string) *notice.Notice {
			b := body
			if b == "" {
				b = def
			}
			return &notice.Notice{Kind: kind, Title: title, Body: b, AgentID: a.Id, Tab: notice.TabTerminal, ForUser: mine, Tag: a.Id}
		}
		switch ch.To {
		case v1.AgentState_AGENT_STATE_NEEDS_INPUT:
			n := at(notice.Input, say.Say("{agent} needs you", a.Name), say.Say("It is stopped at a prompt in its terminal."))
			asks := d.perms.asks(a.Id)
			if asks != "" {
				n.Body, n.Tab = asks, notice.TabChat // its card is there, answered with a tap
			}
			if !mine {
				// A worker's tool prompt is held for its lead for `permission.wait`: the lead's to answer. What is still
				// at a prompt after that, or one the daemon never held, is the user's.
				n.ForUser = false
				if d.perms.heldForParent(a.Id) {
					return []*notice.Notice{n}
				}
				id := a.Id
				d.goBG(func() {
					ctx, cancel := d.stopCtx()
					defer cancel()
					select {
					case <-time.After(d.stuckAfter(ctx)):
					case <-ctx.Done():
						return
					}
					cur := d.getAgentOrNil(id)
					if cur == nil || cur.State != v1.AgentState_AGENT_STATE_NEEDS_INPUT || d.perms.heldForParent(id) {
						return
					}
					n.ForUser = true
					if asks := d.perms.asks(id); asks != "" { // the card may have come after the state did
						n.Body, n.Tab = asks, notice.TabChat
					} else {
						p.noteTypedPrompt(id) // typed in the terminal; a card is answered from an app and must not tell one
					}
					p.announce(ctx, e, n)
				})
				return nil
			}
			// The user's own agent: the quote is the state's detail, and nothing reads the screen in decide (it runs in
			// the pusher, and a screen read waits for the terminal host). Without a detail it is read in the background.
			if asks != "" {
				// A card is answered from an app: that answer is told as one (a prompt typed in the terminal is not
				// this prompt).
				return []*notice.Notice{n}
			}
			if body != "" {
				p.noteTypedPrompt(a.Id)
				return []*notice.Notice{n}
			}
			id := a.Id
			d.goBG(func() {
				ctx, cancel := d.stopCtx()
				defer cancel()
				cur := d.getAgentOrNil(id)
				if cur == nil || cur.State != v1.AgentState_AGENT_STATE_NEEDS_INPUT {
					return
				}
				if asks := d.perms.asks(id); asks != "" { // the card may have come after the state did
					n.Body, n.Tab = asks, notice.TabChat
					p.announce(ctx, e, n)
					return
				}
				// Marked before the screen read, so a turn that takes the prompt meanwhile still ends with its notice
				// (a device answer wins at that end, and a state change clears the mark).
				p.noteTypedPrompt(id)
				if printed := d.screenPrinted(ctx, cur.TerminalId); printed != "" {
					n.Body = printed
				}
				p.announce(ctx, e, n)
			})
			return nil
		case v1.AgentState_AGENT_STATE_LIMITED:
			p.takeAnswerDue(a.Id) // the typed prompt's turn ended here, not in an answer
			p.takeTypedPrompt(a.Id)
			if isLocalModel(a.Model) {
				why := strings.TrimSuffix(lineOf(limitDetail(a)), ".")
				n := at(notice.Limited, say.Say("{agent} waits for its local model", a.Name),
					say.Say("{reason}. It goes on by itself once the model loads. To go on now, give it another model in its chat.", why))
				if mine && d.limitsAuto(r) != "off" && d.goesOnAlone(r, a) {
					n.Body = say.Say("{reason}. It goes on by itself once it can.", why)
					n.ForUser = false
				}
				return []*notice.Notice{n}
			}
			if mine && d.limitsAuto(r) != "off" && d.goesOnAlone(r, a) {
				// It goes on by itself, and its chat says when: nothing for the user to do.
				n := at(notice.Limited, say.Say("{agent} hit its usage limit", a.Name), say.Say("It goes on by itself once it can."))
				n.ForUser = false
				return []*notice.Notice{n}
			}
			return []*notice.Notice{at(notice.Limited, say.Say("{agent} hit its usage limit", a.Name), say.Say("Its terminal says more."))}
		case v1.AgentState_AGENT_STATE_ERROR:
			p.takeAnswerDue(a.Id)
			p.takeTypedPrompt(a.Id)
			return []*notice.Notice{at(notice.Error, say.Say("{agent} is in error", a.Name), say.Say("Its terminal says more."))}
		case v1.AgentState_AGENT_STATE_WORKING:
			if a.Role == v1.AgentRole_AGENT_ROLE_ROOT {
				p.runOf(a.RunId).finished = false // the lead has work again: its next finish is news
				if led, err := ledRuns(r, a.Id); err == nil {
					for _, run := range led {
						p.runOf(run.Id).finished = false
					}
				}
			}
		case v1.AgentState_AGENT_STATE_IDLE:
			// Only a turn that ended: an agent coming up to its first prompt (STARTING) or back from unknown is no finish.
			if ch.From != v1.AgentState_AGENT_STATE_WORKING {
				p.takeTypedPrompt(a.Id) // a prompt taken without a turn that went on: no answer to tell
				return nil
			}
			// The user's own prompt from an app ended its turn: this is the answer, whoever the agent is (a worker's turn
			// after the user typed to it too). Said once, then forgotten. A prompt the user was told of in the agent's
			// own terminal is the other answer: the turn that took it went on, so say so (a device prompt is marked in
			// the other map and wins here).
			var out []*notice.Notice
			answered, typed := p.takeAnswerDue(a.Id), p.takeTypedPrompt(a.Id)
			switch {
			case answered:
				out = append(out, &notice.Notice{Kind: notice.Answered, Title: say.Say("{agent} answered you", a.Name), AgentID: a.Id, Tab: notice.TabChat, ForUser: true, Tag: a.Id})
			case typed && !owesParent(a):
				out = append(out, &notice.Notice{Kind: notice.Answered, Title: say.Say("{agent} is going on", a.Name),
					Body: say.Say("The prompt it was at was answered; it went on with the work."), AgentID: a.Id, Tab: notice.TabTerminal, ForUser: true, Tag: a.Id})
			}
			switch {
			case a.Role == v1.AgentRole_AGENT_ROLE_ROOT:
				if _, down := stoodDown(r, a); !down {
					if n := d.runFinished(r, p.runOf(a.RunId), a.RunId, a); n != nil {
						out = append(out, n)
					}
				}
				if led, err := ledRuns(r, a.Id); err == nil {
					for _, run := range led {
						if n := d.runFinished(r, p.runOf(run.Id), run.Id, a); n != nil {
							out = append(out, n)
						}
					}
				}
			case a.ParentId == "" && len(out) == 0:
				// A plain agent (nobody to report to) ended a turn the user did not prompt.
				out = append(out, &notice.Notice{Kind: notice.Finished, Title: say.Say("{agent} finished", a.Name), AgentID: a.Id, Tab: notice.TabChat, ForUser: true, Tag: a.Id})
			}
			return out
		}
	case *v1.Event_MessageSent:
		m := pl.MessageSent.GetMessage()
		if m == nil || m.GetFrom().GetClass() == v1.ActorClass_ACTOR_CLASS_DEVICE {
			return nil
		}
		// The daemon's own word to the user (an agent's bug report of agent-mesh, `bugs.go`): an Activity entry and a
		// notification like any news, so the apps show it beyond the message in the run.
		if m.GetFrom().GetId() == meshActor.Id && m.ToId == userRecipient && strings.HasPrefix(m.Body, bugReportNotePrefix) {
			return []*notice.Notice{{Kind: notice.Report, Title: say.Say("agent-mesh bug report"), Body: notice.Brief(m.Body), AgentID: e.AgentId, Tab: notice.TabChat, ForUser: true, Tag: "bugreport:" + m.Id}}
		}
		if m.GetFrom().GetId() == meshActor.Id && m.ToId == userRecipient && strings.HasPrefix(m.Body, featureNotePrefix) {
			return []*notice.Notice{{Kind: notice.Report, Title: say.Say("agent-mesh feature request"), Body: notice.Brief(m.Body), AgentID: e.AgentId, Tab: notice.TabChat, ForUser: true, Tag: "featurerequest:" + m.Id}}
		}
		from := lookup(m.GetFrom().GetId())
		if from == nil {
			return nil
		}
		answered := false
		if m.ToId == userRecipient {
			// It told the user in the app: that is its answer, and its turn's end says nothing more.
			answered = p.takeAnswerDue(from.Id)
		}
		// A worker whose turn ends in a report to its lead answered its lead, whatever the user typed to it before.
		if owesParent(from) && (m.Type == v1.MessageType_MESSAGE_TYPE_DONE || m.Type == v1.MessageType_MESSAGE_TYPE_FAILED) {
			p.takeAnswerDue(from.Id)
			p.takeTypedPrompt(from.Id)
		}
		if m.Type == v1.MessageType_MESSAGE_TYPE_TASK {
			p.runOf(e.RunId).finished = false
		}
		base := notice.Notice{Body: notice.Brief(m.Body), AgentID: from.Id, Tab: notice.TabChat, Tag: from.Id}
		if m.ToId == userRecipient {
			// What an agent puts to the user (a lead's question, plan or info, or any agent's notify): always for them.
			n := base
			n.ForUser = true
			switch m.Type {
			case v1.MessageType_MESSAGE_TYPE_QUESTION:
				n.Kind, n.Title = notice.Question, say.Say("{agent} asks you", from.Name)
			case v1.MessageType_MESSAGE_TYPE_PLAN:
				n.Kind, n.Title = notice.Plan, say.Say("{agent} has a plan for you", from.Name)
			case v1.MessageType_MESSAGE_TYPE_NOTIFY:
				n.Kind, n.Title = notice.Notify, say.Say("{agent} says", from.Name)
				if answered {
					n.Kind, n.Title = notice.Answered, say.Say("{agent} answered you", from.Name)
				}
				n.Worker = !answered && owesParent(from) && leadLive(r, from.RunId)
			default:
				n.Kind, n.Title = notice.Report, say.Say("{agent} has news for you", from.Name)
				if answered {
					n.Kind, n.Title = notice.Answered, say.Say("{agent} answered you", from.Name) // it spoke to the user after their prompt
				}
			}
			return []*notice.Notice{&n}
		}
		to := lookup(m.ToId)
		// What reaches a run's lead is what the user may be waiting for; talk among workers isn't.
		if to == nil || to.Role != v1.AgentRole_AGENT_ROLE_ROOT {
			return nil
		}
		run, _ := r.GetRun(e.RunId)
		n := base
		switch m.Type {
		case v1.MessageType_MESSAGE_TYPE_PLAN:
			// A plan is the user's to approve only where the user approves plans: elsewhere the lead decides it.
			n.Kind, n.Title, n.ForUser = notice.Plan, say.Say("{agent} sent a plan", from.Name), d.userApprovesPlans(r, run, from.Repo)
		case v1.MessageType_MESSAGE_TYPE_QUESTION:
			n.Kind, n.Title = notice.Question, say.Say("{agent} has a question", from.Name)
		case v1.MessageType_MESSAGE_TYPE_DONE:
			n.Kind, n.Title = notice.Report, say.Say("{agent} reported done", from.Name)
		case v1.MessageType_MESSAGE_TYPE_FAILED:
			n.Kind, n.Title = notice.Failed, say.Say("{agent} failed", from.Name)
		default:
			return nil
		}
		return []*notice.Notice{&n}
	case *v1.Event_AgentExited:
		a := lookup(e.AgentId)
		x := pl.AgentExited
		if a != nil {
			p.takeAnswerDue(a.Id) // a turn that ends in an exit is no answer, and a later turn must not tell one
			p.takeTypedPrompt(a.Id)
		}
		// The user stopping an agent isn't news.
		if a == nil || x.Reason == "killed" {
			return nil
		}
		// Only a lead's or a plain agent's end is the user's: a worker's goes to its lead, which handles it.
		mine := a.Role == v1.AgentRole_AGENT_ROLE_ROOT || a.ParentId == ""
		n := &notice.Notice{AgentID: a.Id, Tab: notice.TabChat, ForUser: mine, Tag: a.Id}
		switch {
		case x.ExitCode == 0 && x.Reason != "lost":
			n.Kind, n.Title = notice.Exited, say.Say("{agent} finished", a.Name)
		case x.Reason == "lost":
			// A machine restart loses the agents; the daemon resumes the lead and the workers (restart.go). It is news
			// only if the resume fails (`lostAfterRestart`).
			if d.bootHeld(a.Id) || !stopped(a) {
				return nil
			}
			n.Kind, n.Title = notice.Failed, say.Say("{agent} was lost", a.Name)
		default:
			n.Kind, n.Title = notice.Failed, say.Say("{agent} exited with code {code}", a.Name, x.ExitCode)
		}
		if n.Kind == notice.Failed && a.Role == v1.AgentRole_AGENT_ROLE_ROOT {
			n.NewsOn = a.RunId // the apps keep its project in sight until the user has opened it
		}
		return []*notice.Notice{n}
	case *v1.Event_AgentAtisChanged:
		a := lookup(e.AgentId)
		ch := pl.AgentAtisChanged
		if a == nil || ch == nil || ch.To == "" || ch.To == ch.From {
			return nil
		}
		body := "atis " + ch.To
		if ch.From != "" {
			body += " (was " + ch.From + ")"
		} else {
			body += " (first seen)"
		}
		return []*notice.Notice{{
			Kind: notice.Experiments, Title: say.Say("{agent}'s Claude experiment", a.Name), Body: body,
			AgentID: a.Id, Tab: notice.TabChat, ForUser: true, Tag: "atis:" + a.Id,
		}}
	case *v1.Event_DevicePaired:
		// A new device can drive every agent here: the user hears of each one, wherever it was signed in from
		// (a browser a phone let in through the relay included).
		dev := pl.DevicePaired.GetDevice()
		return []*notice.Notice{{Kind: notice.Notify, Title: say.Say("A device was paired"), Body: notice.Line(say.Say("{device} can now reach {host}.", dev.GetName(), d.hostName)),
			Tab: notice.TabOverview, ForUser: true, Tag: "device-" + dev.GetId()}}
	case *v1.Event_PullRequestChanged:
		pr := pl.PullRequestChanged.GetPullRequest()
		if pr == nil {
			return nil
		}
		was := pl.PullRequestChanged
		// Ready now (open, not a draft, its checks pass, read fresh) and not before: the event's `from` fields say what
		// it was. A draft taken out of draft with passing checks is missed (the event has no earlier draft flag).
		if !readyToMerge(pr) || (was.FromState == "open" && was.FromChecks == "pass") {
			return nil
		}
		author := lookup(pr.AgentId)
		if author == nil {
			return nil
		}
		run, _ := r.GetRun(e.RunId)
		if !pr.Held && !d.userMerges(r, run, author.Repo) {
			return nil
		}
		return []*notice.Notice{{Kind: notice.Ready, Title: say.Say("PR #{number} is ready to merge", pr.Number), Body: say.Say("{agent}'s pull request: {url}", author.Name, pr.Url), AgentID: author.Id, Tab: notice.TabChat, ForUser: true, Tag: "pr:" + pr.Url}}
	}
	return nil
}

// quietNote tells a worker that its notify interrupted nobody (the rule `decide` applies), and what would.
func (d *Daemon) quietNote(ctx context.Context, m *v1.Message) string {
	if d.push == nil || m.GetType() != v1.MessageType_MESSAGE_TYPE_NOTIFY {
		return ""
	}
	r := d.store.Read(ctx)
	from, err := r.GetAgent(m.From.GetId())
	if err != nil || !owesParent(from) || !leadLive(r, from.RunId) || d.push.notifies(r, notice.Workers) {
		return ""
	}
	return "listed in the user's bell only: no card, sound or push, because your run has a lead. To reach the user now, ask your lead with a `question`."
}

// leadLive says whether a run has a lead that can tell the user something now.
func leadLive(r store.Reader, runID string) bool {
	lead, err := runRoot(r, runID)
	if err != nil || lead == nil {
		return false
	}
	switch lead.State {
	case v1.AgentState_AGENT_STATE_EXITED, v1.AgentState_AGENT_STATE_RETIRED, v1.AgentState_AGENT_STATE_ERROR, v1.AgentState_AGENT_STATE_LIMITED:
		return false
	}
	return true
}

// answerIsDue says whether the user typed to the agent since it last finished a turn, and leaves it so.
func (p *pusher) answerIsDue(agentID string) bool {
	p.answerMu.Lock()
	defer p.answerMu.Unlock()
	return p.answerDue[agentID]
}

// noteUserPrompt remembers that the user typed to an agent: if it is a lead, its next finished turn is an answer to tell.
func (p *pusher) noteUserPrompt(agentID string) {
	p.answerMu.Lock()
	defer p.answerMu.Unlock()
	if p.answerDue == nil {
		p.answerDue = map[string]bool{}
	}
	p.answerDue[agentID] = true
}

// takeAnswerDue says whether the user typed to the agent since it last finished a turn, and forgets it.
func (p *pusher) takeAnswerDue(agentID string) bool {
	p.answerMu.Lock()
	defer p.answerMu.Unlock()
	due := p.answerDue[agentID]
	delete(p.answerDue, agentID)
	return due
}

// noteTypedPrompt remembers that the user was told the agent stopped at a prompt in its own terminal: the turn that
// takes it is the answer, and its end of turn tells the user so (`takeTypedPrompt`).
func (p *pusher) noteTypedPrompt(agentID string) {
	p.answerMu.Lock()
	defer p.answerMu.Unlock()
	if p.typedDue == nil {
		p.typedDue = map[string]bool{}
	}
	p.typedDue[agentID] = true
}

// takeTypedPrompt says whether a prompt told from the agent's own terminal was taken since, and forgets it.
func (p *pusher) takeTypedPrompt(agentID string) bool {
	p.answerMu.Lock()
	defer p.answerMu.Unlock()
	due := p.typedDue[agentID]
	delete(p.typedDue, agentID)
	return due
}

// userRecipient is the recipient `user`: a message to the person, kept in the run, never delivered to an agent.
const userRecipient = "user"

func (p *pusher) runOf(id string) *runState {
	if p.runs == nil {
		p.runs = map[string]*runState{}
	}
	s := p.runs[id]
	if s == nil {
		s = &runState{}
		p.runs[id] = s
	}
	return s
}

// runQuiescent reports whether a run's lead ended a turn with the whole run done: every other agent is exited or
// retired, or idle having reported done or failed to its parent; nothing of it waits on the user; and no prompt or
// message to the lead is still to be taken. Shared by the run-finished notice and a RUN_FINISHED schedule trigger.
func runQuiescent(r store.Reader, runID string, lead *v1.Agent) ([]*v1.Agent, bool) {
	agents, err := r.ListAgents(runID)
	if err != nil {
		return nil, false
	}
	// An idle agent counts as done once it told its own parent so after the last task it was given: the lead for a
	// worker, the worker for the reviewer or asker it started. The lead may have been switched: a report sent to a
	// previous lead of the run still says the worker is done, so every root of the run is read, not only the parent.
	reported := map[string]bool{}
	roots := []string{lead.Id}
	for _, a := range agents {
		if a.Role == v1.AgentRole_AGENT_ROLE_ROOT {
			roots = append(roots, a.Id)
		}
	}
	for _, a := range agents {
		if a.Id == lead.Id || a.State != v1.AgentState_AGENT_STATE_IDLE || a.ParentId == "" {
			continue
		}
		done, err := hasReported(r, a, append([]string{a.ParentId}, roots...))
		if err != nil {
			return nil, false
		}
		reported[a.Id] = done
	}
	for _, a := range agents {
		if a.Id == lead.Id {
			continue
		}
		switch a.State {
		case v1.AgentState_AGENT_STATE_EXITED, v1.AgentState_AGENT_STATE_RETIRED:
		case v1.AgentState_AGENT_STATE_IDLE:
			if !reported[a.Id] {
				return nil, false
			}
		default:
			return nil, false
		}
	}
	// What the lead put to the user and nobody answered is still open.
	// (as `ListWaiting` lists it: not one from an agent that has exited).
	asked, err := r.Waiting(userRecipient)
	if err != nil {
		return nil, false
	}
	for _, m := range asked {
		for _, a := range agents {
			if m.RunId == runID && (a.Id == m.GetFrom().GetId() || lead.Id == m.GetFrom().GetId()) && a.State != v1.AgentState_AGENT_STATE_EXITED {
				return nil, false
			}
		}
	}
	// A plan or question to the lead still open, as `ListWaiting` lists it: not one from an agent that has exited.
	open, err := r.Waiting(lead.Id)
	if err != nil {
		return nil, false
	}
	for _, m := range open {
		for _, a := range agents {
			if a.Id == m.GetFrom().GetId() && a.State != v1.AgentState_AGENT_STATE_EXITED {
				return nil, false
			}
		}
	}
	if und, err := r.Undelivered(lead.Id); err != nil || len(ringable(und)) > 0 {
		return nil, false
	}
	if q, err := r.QueuedPrompts(lead.Id); err != nil || len(q) > 0 {
		return nil, false
	}
	return agents, true
}

// hasReported says whether an agent told one of these agents it was done, or failed, after the last task it was given.
func hasReported(r store.Reader, a *v1.Agent, to []string) (bool, error) {
	mine, err := r.Inbox(a.Id, true)
	if err != nil {
		return false, err
	}
	// The store's order: time to the nanosecond, then id.
	var lastTask *v1.Message
	for _, m := range mine {
		if m.Type == v1.MessageType_MESSAGE_TYPE_TASK && (lastTask == nil || laterThan(m, lastTask)) {
			lastTask = m
		}
	}
	for _, id := range dedupe(to) {
		inbox, err := r.Inbox(id, true)
		if err != nil {
			return false, err
		}
		for _, m := range inbox {
			if m.GetFrom().GetId() == a.Id && (m.Type == v1.MessageType_MESSAGE_TYPE_DONE || m.Type == v1.MessageType_MESSAGE_TYPE_FAILED) &&
				(lastTask == nil || laterThan(m, lastTask)) {
				return true, nil
			}
		}
	}
	return false, nil
}

// runFinished is the notice for a run whose lead just ended a turn, when the whole run is done (runQuiescent). It
// fires once, until the run gets work again.
func (d *Daemon) runFinished(r store.Reader, st *runState, runID string, lead *v1.Agent) *notice.Notice {
	if st.finished {
		return nil
	}
	agents, ok := runQuiescent(r, runID, lead)
	if !ok {
		return nil
	}
	st.finished = true
	run, _ := r.GetRun(runID)
	name := lead.Name
	if run != nil && run.Title != "" {
		name = run.Title
	}
	body := say.Say("Its lead is idle and nothing of the run is left to do.")
	// What the user comes back to: how many pull requests the run merged.
	mergedURLs := map[string]bool{} // one PR may be recorded for a worker and for the one resumed from it
	for _, a := range agents {
		if prs, err := r.AgentPRs(a.Id); err == nil {
			for _, p := range prs {
				if p.State == "merged" && p.Url != "" {
					mergedURLs[store.PRKey(p.Url)] = true
				}
			}
		}
	}
	merged := len(mergedURLs)
	if merged > 0 {
		body = say.N("{n} pull request merged. Its lead is idle and nothing of the run is left to do.",
			"{n} pull requests merged. Its lead is idle and nothing of the run is left to do.", merged)
	}
	n := &notice.Notice{Kind: notice.Finished, Title: say.Say("{run} finished", name), Body: body, AgentID: lead.Id, Tab: notice.TabChat, ForUser: true, Tag: "run:" + runID, NewsOn: lead.RunId}
	if run.GetScheduleId() != "" { // one of many: Activity has it, and its lead tells the user what is worth reading
		n.ForUser, n.NewsOn = false, ""
	}
	return n
}

// laterThan reports whether a came after b in the store's order: time to the nanosecond, then id.
func laterThan(a, b *v1.Message) bool {
	ta, tb := a.CreatedAt.AsTime(), b.CreatedAt.AsTime()
	if !ta.Equal(tb) {
		return ta.After(tb)
	}
	return a.Id > b.Id
}

// record stores a notice as a UserNotice event of the run and returns the event's number.
func (d *Daemon) record(ctx context.Context, runID string, n *notice.Notice) (int64, error) {
	var seq int64
	err := d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		kept := n.ForUser && !asksUser(n.Kind)
		ev, err := tx.AppendEvent(&v1.Event{RunId: runID, AgentId: n.AgentID, Payload: &v1.Event_UserNotice{UserNotice: &v1.UserNotice{
			Kind: n.Kind, Title: n.Title, Body: n.Body, AgentId: n.AgentID, Tab: n.Tab, ForUser: n.ForUser, Tag: n.Tag, Notify: n.Notify, Kept: kept}}})
		if ev != nil {
			seq = ev.Seq
		}
		if err == nil {
			err = keepUnread(tx, ev, n, kept)
		}
		// Only what notifies reaches a phone, so only that can be taken off one.
		if err == nil && n.Notify && n.AgentID != "" && (asksUser(n.Kind) || n.Kind == notice.Ready) {
			err = tx.PutAsked(n.AgentID, n.Kind == notice.Ready, ev.Seq)
		}
		if err != nil || n.NewsOn == "" {
			return err
		}
		return noteNews(tx, n.NewsOn, n.AgentID)
	})
	return seq, err
}

// getAgentOrNil is an agent as the store has it, or nil.
func (d *Daemon) getAgentOrNil(id string) *v1.Agent {
	if id == "" {
		return nil
	}
	a, err := d.store.Read(context.Background()).GetAgent(id)
	if err != nil {
		return nil
	}
	return a
}

// sendToUser stores a message of an agent to the person (`mesh send user --type question|info|notify`): in the
// run's messages, never rung to an agent. A question waits (ListWaiting) until the user answers the lead, as
// for any lead's inbox; a plan is in the lead's chat reply, and only the question whether to go on comes here; a notify asks nothing and never waits. Only a lead may put a question or info to the
// user: a worker may send only a notify, directly.
func (d *Daemon) sendToUser(ctx context.Context, req *connect.Request[v1.SendMessageRequest]) (*connect.Response[v1.SendMessageResponse], error) {
	switch req.Msg.Type {
	case v1.MessageType_MESSAGE_TYPE_QUESTION, v1.MessageType_MESSAGE_TYPE_INFO, v1.MessageType_MESSAGE_TYPE_NOTIFY:
	case v1.MessageType_MESSAGE_TYPE_PLAN:
		return nil, invalid("write the plan in your chat reply, which is what the user reads, then ask for their go in a sentence: `mesh send user --type question --only brake --meanwhile \"<what goes on while this waits>\" --body \"<the ask>\"`")
	default:
		return nil, invalid("a message to the user is a question, an info or a notify")
	}
	if strings.TrimSpace(req.Msg.Body) == "" {
		return nil, invalid("a message to the user needs a body")
	}
	if req.Msg.Until != "" || req.Msg.Re != "" {
		return nil, invalid("a message to the user takes no --until or --re")
	}
	if actor := auth.ActorFrom(ctx); IsAgent(actor.GetClass()) {
		if err := d.checkAskUser(ctx, req.Msg); err != nil {
			return nil, err
		}
	}
	out := &v1.SendMessageResponse{}
	// Read before the message is stored: telling the user of it takes the mark.
	answering := d.push != nil && d.push.answerIsDue(auth.ActorFrom(ctx).GetId())
	if _, err := d.write(ctx, req.Msg.Meta, agentmeshv1connect.MeshServiceSendMessageProcedure, out, func(t *store.Tx) error {
		if !IsAgent(t.Actor.Class) {
			return invalid("the user is who a device is: only an agent sends to `user`")
		}
		self, err := d.getAgent(t.Reader, t.Actor.Id)
		if err != nil {
			return err
		}
		if self.Role != v1.AgentRole_AGENT_ROLE_ROOT && req.Msg.Type != v1.MessageType_MESSAGE_TYPE_NOTIFY {
			return connect.NewError(connect.CodePermissionDenied, errors.New("only a run's lead sends a question or info to the user; a worker may send a notify: send to your parent, and it decides what the user sees"))
		}
		msg := &v1.Message{Id: ids.New("m", 10), RunId: t.Actor.RunId, From: t.Actor, ToId: userRecipient, ToName: userRecipient,
			Type: req.Msg.Type, Body: req.Msg.Body, CreatedAt: tsOf(t.Now()), DeliveredAt: tsOf(t.Now()),
			Only: req.Msg.Only, Default: req.Msg.Default, Meanwhile: req.Msg.Meanwhile}
		if err := t.PutMessage(msg); err != nil {
			return err
		}
		if _, err := t.AppendEvent(&v1.Event{RunId: msg.RunId, AgentId: self.Id,
			Payload: &v1.Event_MessageSent{MessageSent: &v1.MessageSent{Message: msg}}}); err != nil {
			return err
		}
		out.Message = msg
		return noteNews(t, msg.RunId, self.Id)
	}); err != nil {
		return nil, err
	}
	if !answering {
		out.Note = d.quietNote(ctx, out.Message)
	}
	return connect.NewResponse(out), nil
}
