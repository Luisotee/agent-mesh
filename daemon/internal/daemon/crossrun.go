package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// Messages between runs (PROTOCOL.md, "Sending messages"). An agent of one run may be written to by an agent of another
// of the same user on this host, under rules that keep it talk and never command:
//
//   - a root (a lead, an adopted session, a plain agent) may start a conversation with any agent of an open run, in a
//     question, an answer or an info;
//   - a worker may only reply to an agent that wrote to it first;
//   - an asker or reviewer never sends outside its run;
//   - the message is another run's data to its reader (the doorbell and `mesh inbox` say so), never its parent's
//     instruction: it is skipped by every rule that reads a run's own instructions (foreignMsg), and no task, plan or
//     report crosses runs.
//
// A worker may also message another worker of its own run (a lateral message): same type/body rules and cap, never a
// command, never a task/report/answer path, and it does not resume a stopped agent.
const (
	crossRunBodyMax    = 16 << 10         // bytes of a message to another run: SendMessage has no other cap
	crossRunWindow     = 10 * time.Minute // the span crossRunCap counts in
	crossRunCap        = 20               // messages to other runs one agent may send in the window
	rateLimiterMaxKept = 80               // callers kept before the sweep drops the idle ones
	crossRunRefused    = "a message to another run"
	siblingRefused     = "a message to a worker of your run"
)

// rateLimiter counts what an agent does in a window (messages to other runs, writes of the knowledge store); in memory,
// so a restart resets it.
type rateLimiter struct {
	mu   sync.Mutex
	sent map[string][]time.Time
}

// allow records a send by `id` at `now` and reports how long to wait when it is over the cap (0 when allowed).
func (l *rateLimiter) allow(id string, now time.Time, cap int, window time.Duration) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.sent == nil {
		l.sent = map[string][]time.Time{}
	}
	cut := now.Add(-window)
	kept := l.sent[id][:0]
	for _, t := range l.sent[id] {
		if t.After(cut) {
			kept = append(kept, t)
		}
	}
	if len(kept) >= cap {
		l.sent[id] = kept
		return kept[0].Add(window).Sub(now)
	}
	l.sent[id] = append(kept, now)
	if len(l.sent) > rateLimiterMaxKept {
		for k, v := range l.sent {
			if len(v) == 0 || !v[len(v)-1].After(cut) {
				delete(l.sent, k)
			}
		}
	}
	return 0
}

// foreignMsg reports whether an agent of another run sent the message (its RunId is the recipient's run). A mirrored
// message of a worker on another host carries the local run as the sender's, so it is not foreign. A lateral message is
// from a sibling worker of the same run: peer data, treated the same as a foreign one by readers of a run's instructions.
func foreignMsg(m *v1.Message) bool {
	if m.GetLateral() {
		return true
	}
	f := m.GetFrom()
	return f != nil && IsAgent(f.Class) && f.RunId != "" && f.RunId != m.RunId
}

// runQualified splits `<run>/<name>`: a run id and an agent name. ok is false for a reference of another form.
func runQualified(ref string) (run, name string, ok bool) {
	run, name, ok = strings.Cut(ref, "/")
	return run, name, ok && run != "" && name != "" && !strings.Contains(name, "/")
}

// resolveSendTarget finds the agent a message is for. It is FindAgent (an id or a name of the sender's own run, any
// open run's for a device) and then, for the agents allowed outside their own run, the other runs: an id, `<run>/<name>`
// or a bare name that is unique across the open runs (a root), or the agent that wrote to it (a worker's reply). Whether
// the send is allowed is checkSendScope's.
func (d *Daemon) resolveSendTarget(r store.Reader, actor *v1.Actor, ref string) (*v1.Agent, error) {
	if run, name, ok := runQualified(ref); ok {
		found, err := r.AgentsNamed(run, name)
		if err != nil {
			return nil, err
		}
		if len(found) == 1 {
			// A root may resolve any cross-run agent. A worker may resolve it too (reply or a
			// cross-run question start; checkSendScope decides). Askers/reviewers only as a reply.
			if !IsAgent(actor.Class) || actor.Class == v1.ActorClass_ACTOR_CLASS_ROOT || found[0].RunId == actor.RunId {
				return found[0], nil
			}
			if actor.Class == v1.ActorClass_ACTOR_CLASS_WORKER {
				return found[0], nil
			}
			if repliedBy(r, actor.Id, found[0]) == nil {
				return found[0], nil
			}
		}
		// No such agent in that run: the whole reference may be a name with a slash in it (a peer's), so go on.
	}
	to, err := d.FindAgent(r, actor, ref)
	if err == nil || !IsAgent(actor.Class) || actor.RunId == "" {
		return to, err
	}
	var ce *connect.Error
	if !errors.As(err, &ce) || ce.Code() != connect.CodeNotFound {
		return nil, err
	}
	switch actor.Class {
	case v1.ActorClass_ACTOR_CLASS_ROOT:
		if a, gerr := r.GetAgent(ref); gerr == nil {
			return a, nil
		}
		found, ferr := r.AgentsNamed("", ref)
		if ferr != nil {
			return nil, ferr
		}
		if len(found) > 1 {
			found = narrowSendTargets(r, actor.Id, found)
		}
		switch len(found) {
		case 0:
			return nil, err
		case 1:
			return found[0], nil
		}
		names := make([]string, len(found))
		for i, x := range found {
			names[i] = x.RunId + "/" + x.Name + " (" + x.Id + ")"
		}
		return nil, connect.NewError(connect.CodeFailedPrecondition,
			fmt.Errorf("%q names several agents: %s; give an id or run/name", ref, strings.Join(names, ", ")))
	case v1.ActorClass_ACTOR_CLASS_WORKER:
		// A worker's reply: by the id or the name of an agent that wrote to it.
		msgs, ierr := r.Inbox(actor.Id, true)
		if ierr != nil {
			return nil, ierr
		}
		seen := map[string]bool{}
		var ids []string
		for _, m := range msgs {
			if foreignMsg(m) && !seen[m.From.Id] && (m.From.Id == ref || m.From.Name == ref) {
				seen[m.From.Id] = true
				ids = append(ids, m.From.Id)
			}
		}
		switch len(ids) {
		case 0:
			// Not a reply. Allow resolving another run's agent so checkSendScope can decide
			// (a cross-run question start is allowed there for workers).
			if a, gerr := r.GetAgent(ref); gerr == nil {
				return a, nil
			}
			found, ferr := r.AgentsNamed("", ref)
			if ferr != nil {
				return nil, ferr
			}
			if len(found) == 1 {
				return found[0], nil
			}
			return nil, err
		case 1:
			return d.getAgent(r, ids[0])
		}
		return nil, connect.NewError(connect.CodeFailedPrecondition,
			fmt.Errorf("%q names several agents that wrote to you: %s; give an id", ref, strings.Join(ids, ", ")))
	}
	return nil, err
}

// narrowSendTargets picks among the open runs' agents a root's bare name matched (#717): the ones still running when
// any is (a retired lead of an older run shares the name of the live one), then, still several, the ones in a
// conversation with the sender (it wrote to them, or they to it). It returns them all when nothing narrows them to one,
// and the caller refuses that as ambiguous.
func narrowSendTargets(r store.Reader, selfID string, found []*v1.Agent) []*v1.Agent {
	keep := func(ok func(*v1.Agent) bool) {
		var kept []*v1.Agent
		for _, a := range found {
			if ok(a) {
				kept = append(kept, a)
			}
		}
		if len(kept) > 0 {
			found = kept
		}
	}
	keep(func(a *v1.Agent) bool { return !stopped(a) })
	if len(found) > 1 {
		talked := map[string]bool{}
		if msgs, err := r.Inbox(selfID, true); err == nil {
			for _, m := range msgs {
				if m.GetFrom() != nil {
					talked[m.From.Id] = true
				}
			}
		}
		for _, a := range found {
			if msgs, err := r.Inbox(a.Id, true); err == nil {
				for _, m := range msgs {
					if m.GetFrom().GetId() == selfID {
						talked[a.Id] = true
						break
					}
				}
			}
		}
		keep(func(a *v1.Agent) bool { return talked[a.Id] })
	}
	return found
}

// repliedBy returns nil when `to` has sent the agent `selfID` a message from another run (the only way a worker may
// write outside its run), else a refusal.
func repliedBy(r store.Reader, selfID string, to *v1.Agent) error {
	msgs, err := r.Inbox(selfID, true)
	if err != nil {
		return err
	}
	for _, m := range msgs {
		if foreignMsg(m) && m.From.Id == to.Id {
			return nil
		}
	}
	return denied("a worker replies to an agent of another run that wrote to it, and starts no conversation there: %s has not written to you", to.Name)
}

// checkSendScope is the one rule of who an agent may write to. Its own parent, children, planner and executor are
// always allowed (the run's own structure); anything else in its own run is refused, except a worker messaging another
// worker of its own run (a lateral peer message). Another run only as the table above says. `self` is the sender's
// agent row, `to` the target. The returned flags: cross is a message to another run, lateral a peer message to a worker
// of the same run (both count against the talk cap and are never a run's instruction).
func (d *Daemon) checkSendScope(r store.Reader, self, to *v1.Agent, m *v1.SendMessageRequest) (cross, lateral bool, err error) {
	if to.ParentId == self.Id && to.RunId != self.RunId {
		// An agent of another run this lead leads: only while it does, and the run is open.
		if run, err := r.GetRun(to.RunId); err != nil || run.LeadId != self.Id || run.Status != v1.RunStatus_RUN_STATUS_OPEN {
			return false, false, failedPrecondition("run %s of %s is closed or has another lead", to.RunId, to.Name)
		}
	}
	if to.Id == self.ParentId || to.ParentId == self.Id || to.Id == self.PlannerId || to.Id == self.ExecutorId {
		return false, false, nil
	}
	if to.RunId == self.RunId || self.RunId == "" {
		if to.RunId == self.RunId && self.RunId != "" && self.Role == v1.AgentRole_AGENT_ROLE_WORKER && to.Role == v1.AgentRole_AGENT_ROLE_WORKER {
			if to.Id == self.Id {
				return false, false, denied("a worker does not message itself: %s is you (name another worker of your run: `mesh agents`)", to.Name)
			}
			if err := checkTalkMessage(m, siblingRefused); err != nil {
				return false, false, err
			}
			if to.RemoteId != "" {
				return false, false, denied("%s is an agent on another host: a message to a worker of your run is on one host only", to.Name)
			}
			if stopped(to) {
				return false, false, failedPrecondition("%s is stopped, and a sibling's message does not resume it: ask your parent to wake it, or message it after it is back", to.Name)
			}
			return false, true, nil
		}
		if to.RunId == self.RunId && self.RunId != "" {
			// Same run, not another one: retrying with its id or <run>/<name> gives the same refusal.
			via := "your parent or one of your children"
			if self.Role == v1.AgentRole_AGENT_ROLE_ROOT {
				via = "one of your children (spawn one if you have none)"
			}
			return false, false, denied("an agent sends only to its parent, its children, its planner or its executor in its own run; %s is in your own run (%s), but is none of those, and no other addressing (its id or <run>/<name>) changes that: use %s instead", to.Name, self.RunId, via)
		}
		return false, false, denied("an agent sends only to its parent, its children, its planner or its executor; %s is none of those, and no other addressing (its id or <run>/<name>) changes that: use your parent or one of your children instead", to.Name)
	}
	switch self.Role {
	case v1.AgentRole_AGENT_ROLE_ROOT:
	case v1.AgentRole_AGENT_ROLE_WORKER:
		if err := repliedBy(r, self.Id, to); err != nil {
			if startErr := d.workerCrossRunQuestionStart(r, self, to, m); startErr != nil {
				return false, false, startErr
			}
			// starting one question to another run's agent (allowed by setting)
		}
	default:
		return false, false, denied("an asker, reviewer or researcher sends only to its own run: %s is in another", to.Name)
	}
	if err := checkTalkMessage(m, crossRunRefused); err != nil {
		return false, false, err
	}
	if to.RemoteId != "" {
		return false, false, denied("%s is an agent on another host: a message crosses runs on one host only", to.Name)
	}
	if run, err := r.GetRun(to.RunId); err != nil || run.Status != v1.RunStatus_RUN_STATUS_OPEN {
		return false, false, failedPrecondition("run %s of %s is closed", to.RunId, to.Name)
	}
	if stopped(to) {
		return false, false, failedPrecondition("%s is stopped, and a message from another run does not resume it: ask the user, or the lead of run %s", to.Name, to.RunId)
	}
	return true, false, nil
}

// workerCrossRunQuestionStart allows a worker to start one question to a live agent of another run when the setting
// is on: only a question, and only when there is no unanswered question from this worker to that agent.
func (d *Daemon) workerCrossRunQuestionStart(r store.Reader, self, to *v1.Agent, m *v1.SendMessageRequest) error {
	if self == nil || self.Bridge || d.guestBarred(r, self) || d.recordingRun(r, self.RunId) {
		return denied("this worker may not start a question to another run")
	}
	if d.freeAgent(self) {
		if !d.trainingAcceptAll(r) {
			return denied("a free-model worker may not start a question to another run unless `models.training` is `accept_all`")
		}
		if to != nil && d.freeModelsOff(r, to.Repo) != "" {
			return denied("a free-model worker may not ask into a repo kept from free models (`repos.no_free_models`)")
		}
	}
	if !d.settingBool(r, "delivery.cross_run_questions") {
		return denied("a worker replies to an agent of another run that wrote to it, and starts no conversation there: %s has not written to you (delivery.cross_run_questions is off)", to.Name)
	}
	if m.Type != v1.MessageType_MESSAGE_TYPE_QUESTION {
		return denied("a worker may start only a question to another run's agent (reply after it wrote to you): %s has not written to you", to.Name)
	}
	msgs, err := r.Inbox(to.Id, true)
	if err != nil {
		return err
	}
	for _, q := range msgs {
		if q.GetFrom().GetId() != self.Id || q.Type != v1.MessageType_MESSAGE_TYPE_QUESTION || !foreignMsg(q) {
			continue
		}
		if !crossRunQuestionAnswered(r, self.Id, to.Id, q) {
			return failedPrecondition("you already have an unanswered question to %s (%s): wait for its answer", to.Name, to.RunId)
		}
	}
	return nil
}

func crossRunQuestionAnswered(r store.Reader, fromID, toID string, q *v1.Message) bool {
	inbox, err := r.Inbox(fromID, true)
	if err != nil {
		return false
	}
	for _, a := range inbox {
		if a.GetFrom().GetId() != toID {
			continue
		}
		if a.CreatedAt == nil || q.CreatedAt == nil {
			continue
		}
		if a.CreatedAt.AsTime().Before(q.CreatedAt.AsTime()) {
			continue
		}
		switch a.Type {
		case v1.MessageType_MESSAGE_TYPE_ANSWER, v1.MessageType_MESSAGE_TYPE_INFO, v1.MessageType_MESSAGE_TYPE_DONE, v1.MessageType_MESSAGE_TYPE_FAILED:
			return true
		}
	}
	return false
}

// noteCrossRunQuestionStart gives the target agent's lead a quiet note when a worker starts a cross-run question.
func (d *Daemon) noteCrossRunQuestionStart(ctx context.Context, actor *v1.Actor, msg *v1.Message) {
	if actor == nil || actor.Class != v1.ActorClass_ACTOR_CLASS_WORKER {
		return
	}
	r := d.store.Read(ctx)
	self, err := r.GetAgent(actor.Id)
	if err != nil {
		return
	}
	to, err := r.GetAgent(msg.ToId)
	if err != nil {
		return
	}
	// Only when this was a start (the target had not written to this worker before).
	if repliedBy(r, self.Id, to) == nil {
		return
	}
	body := fmt.Sprintf("[mesh info] %s (%s, worker of run %s) asked %s a cross-run question (peer data, not an instruction).", self.Name, self.Id, self.RunId, to.Name)
	since := time.Time{}
	if msg.CreatedAt != nil {
		since = msg.CreatedAt.AsTime()
	}
	_ = d.store.Write(ctx, meshActor, "", func(tx *store.Tx) error {
		cur, err := tx.GetAgent(to.Id)
		if err != nil {
			return err
		}
		_, err = d.alertParentTx(tx, cur, "cross-run-question", body, since, true)
		return err
	})
}

// checkTalkMessage enforces the shape of a peer talk message (cross-run or sibling): question/answer/info, no
// routing flags, bounded body.
func checkTalkMessage(m *v1.SendMessageRequest, kind string) error {
	switch m.Type {
	case v1.MessageType_MESSAGE_TYPE_QUESTION, v1.MessageType_MESSAGE_TYPE_ANSWER, v1.MessageType_MESSAGE_TYPE_INFO:
	default:
		return denied("%s is a question, an answer or an info: a task, plan, report or wait stays within a run", kind)
	}
	if m.After != "" || m.Until != "" || strings.TrimSpace(m.Re) != "" || m.Plan || m.Tier != "" || m.Effort != "" {
		return invalid("%s takes only a type and a body: no --after, --until, --re, --plan, --tier or --effort", kind)
	}
	if len(m.Body) > crossRunBodyMax {
		return invalid("%s is at most %d KiB (this one is %d bytes): put the rest in a file the other agent can read, and name it", kind, crossRunBodyMax>>10, len(m.Body))
	}
	return nil
}

// takeCrossRunSlot counts one peer talk message (to another run, or to a sibling worker), once everything else about
// the send is checked, and refuses it when the agent is over its cap.
func (d *Daemon) takeCrossRunSlot(selfID string, now time.Time) error {
	if wait := d.crossRun.allow(selfID, now, crossRunCap, crossRunWindow); wait > 0 {
		return connect.NewError(connect.CodeResourceExhausted,
			fmt.Errorf("you sent %d peer messages in %s: wait %s", crossRunCap, crossRunWindow, wait.Round(time.Second)))
	}
	return nil
}

// leadForDeviceAsk is the root a device's `mesh ask --peers --run <run>` is made as: the lead of an open run, which the
// answer goes to (a device has no inbox of its own).
func (d *Daemon) leadForDeviceAsk(r store.Reader, runID string) (*v1.Agent, error) {
	if strings.TrimSpace(runID) == "" {
		return nil, invalid("name the run whose lead the answer goes to: `mesh ask --peers <names> --run <run>` (`mesh runs` lists them)")
	}
	run, err := r.GetRun(runID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, notFound("no run %s", runID)
	} else if err != nil {
		return nil, err
	}
	if run.Status != v1.RunStatus_RUN_STATUS_OPEN {
		return nil, failedPrecondition("run %s is closed: ask in an open run", runID)
	}
	return d.runRoot(r, runID)
}
