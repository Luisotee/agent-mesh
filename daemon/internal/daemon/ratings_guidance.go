package daemon

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/routing"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// Guidance in the ratings: how much help a worker needed to get its job done, read from the event log beside the
// review results (ratings.go), and the lead's own notes on its workers (`mesh ratings-note`). Per worker cell:
//
//   - tasks: the tasks its workers got from their own lead or the user in the window (a follow-up after a merge is a
//     new task, a send-back is not), plus one each time a worker was moved onto the model mid-task, so the help a
//     model needed after taking a task over has a task to count against;
//   - guidance: their answers (not a plan's approval), infos and tasks sent mid-task (before the worker's `done`) to
//     its workers, and the prompts the user queued for them in the apps, during a task that began in the window;
//   - sent back, credited to the model that wrote the work: a plan replaced by another before it was approved (the
//     answer that sent it back is then not counted as guidance too), and a `task` after the worker's `done` while none
//     of its PRs had merged since its previous task began;
//   - notes: the lead's lines on the worker, under each model it ran in the window.
//
// guided is guidance plus sent-backs per task, shrunk toward the same job and level's other models like the review
// measure, because a hard task needs more help whatever the model. Advice for the user's weekly read: it sets no call
// and changes no rating. Idle time is left out: it measures the lead's own latency and queueing as much as the model.
const (
	// A merge seen up to this long after a task still makes that task a follow-up: the daemon reads a PR's state
	// every `prs.watch_every` (5 minutes by default), so the merge may be seen after the lead's next task. A send-back
	// fixed and merged within it reads as a follow-up.
	ratingsSendBackGrace = 10 * time.Minute
	maxWorkerNote        = 400 // characters of a lead's note on a worker
	// The answer `mesh approve` sends a worker that never sent a plan (reopen.go).
	approvalNoPlan = "approved: you had not sent a plan"
)

// guidanceWalk follows each worker through the event log for ratingCells.
type guidanceWalk struct {
	stint      map[string]ratingKey   // the cell a worker's task in the window counts under (none: began before it)
	taskAt     map[string]time.Time   // when the worker's current task began
	plan       map[string]ratingKey   // a worker's plan that waits for its approval, by the model that wrote it
	planAnswer map[string]ratingKey   // where an answer to that plan was counted as guidance
	done       map[string]doneMark    // a worker's last `done`, while no task has followed it
	mergedAt   map[string][]time.Time // when each of a worker's PRs was seen merged
	reTasks    []reTask               // tasks after a `done`, judged once every merge is known
	ran        map[string][]ratingKey // the cells of the models a worker ran in the window: a note goes under each
}

type doneMark struct {
	at  time.Time
	key ratingKey
}

type reTask struct {
	agent           string
	doneKey, newKey ratingKey // the model that reported, and the one that got the task
	since, taskedAt time.Time // the previous task's start, and this task's
	counted         bool      // already counted as a task (the worker's first one in the window)
	moved           bool      // the worker runs another model than its stint's: newKey takes this task over
}

func newGuidanceWalk() *guidanceWalk {
	return &guidanceWalk{stint: map[string]ratingKey{}, taskAt: map[string]time.Time{}, plan: map[string]ratingKey{},
		planAnswer: map[string]ratingKey{}, done: map[string]doneMark{}, mergedAt: map[string][]time.Time{},
		ran: map[string][]ratingKey{}}
}

// curModel is the model an agent ran at the event being read (its own, when the log holds no switch for it).
func curModel(cur map[string]string, a *v1.Agent) string {
	if m, ok := cur[a.Id]; ok {
		return m
	}
	return agentModel(a)
}

// saw remembers k as a cell of a model the worker ran in the window.
func (g *guidanceWalk) saw(id string, k ratingKey) {
	if !slices.Contains(g.ran[id], k) {
		g.ran[id] = append(g.ran[id], k)
	}
}

// help is the cell the help a worker gets now counts under: the model it runs, which takes the task as one of its own
// when it was moved onto it mid-task. nil when the worker's task began before the window.
func (g *guidanceWalk) help(w *ratingWalk, a *v1.Agent, k ratingKey) *v1.RatingCell {
	s, ok := g.stint[a.Id]
	if !ok {
		return nil
	}
	if s != k {
		w.acc(k).cell.Tasks++
		g.stint[a.Id] = k
	}
	g.saw(a.Id, k)
	return w.acc(k).cell
}

// isApproval is the answer a plan's approval sends (reopen.go), whatever the approver added to it: only while a plan
// waits, or the one sent to a worker that never sent one.
func (g *guidanceWalk) isApproval(id, body string) bool {
	if strings.HasPrefix(body, approvalNoPlan) {
		return true
	}
	_, open := g.plan[id]
	return open && (body == "approved" || strings.HasPrefix(body, "approved:") || strings.HasPrefix(body, "approved\n"))
}

// fromLead is a message or prompt to a worker of runID from its run's lead or the user (not the daemon, another
// run's lead, a peer or another worker).
func fromLead(a *v1.Actor, runID string) bool {
	switch a.GetClass() {
	case v1.ActorClass_ACTOR_CLASS_ROOT:
		return a.GetRunId() == runID
	case v1.ActorClass_ACTOR_CLASS_DEVICE:
		return true
	}
	return false
}

// read takes one event, before ratingCells moves cur past it. State is kept from the lookback on; counts only from the
// window.
func (g *guidanceWalk) read(w *ratingWalk, ev *v1.Event, byID map[string]*v1.Agent, cur map[string]string, in func(time.Time) bool) {
	if ev.Time == nil {
		return
	}
	at := ev.Time.AsTime()
	counts := in(at)
	switch p := ev.Payload.(type) {
	case *v1.Event_MessageSent:
		m := p.MessageSent.GetMessage()
		if a := byID[m.GetFrom().GetId()]; a != nil && isWorker(a) {
			g.fromWorker(w, a, m.GetType(), agentRatingKey(a, curModel(cur, a)), at, counts)
			return
		}
		if a := byID[m.GetToId()]; a != nil && isWorker(a) && fromLead(m.GetFrom(), a.RunId) {
			g.toWorker(w, a, m, agentRatingKey(a, curModel(cur, a)), at, counts)
		}
	case *v1.Event_PromptQueued:
		q := p.PromptQueued.GetPrompt()
		if a := byID[q.GetAgentId()]; a != nil && isWorker(a) && fromLead(q.GetFrom(), a.RunId) && counts {
			if c := g.help(w, a, agentRatingKey(a, curModel(cur, a))); c != nil {
				c.Guidance++
			}
		}
	case *v1.Event_AgentReopenRequested:
		if a := byID[ev.AgentId]; a != nil && isWorker(a) && counts {
			g.saw(a.Id, agentRatingKey(a, curModel(cur, a))) // the model it leaves ran in the window too
		}
	case *v1.Event_PullRequestChanged:
		pr := p.PullRequestChanged.GetPullRequest()
		if pr.GetState() == "merged" && p.PullRequestChanged.GetFromState() != "merged" {
			g.mergedAt[pr.GetAgentId()] = append(g.mergedAt[pr.GetAgentId()], at)
		}
	case *v1.Event_WorkerNoted:
		if a := byID[ev.AgentId]; a != nil && isWorker(a) && counts {
			// Under every model the worker ran in the window: a worker switched up is noted under the model it
			// needed help on, not only the one that finished.
			g.saw(a.Id, agentRatingKey(a, curModel(cur, a)))
			note := at.Local().Format("2006-01-02") + " " + a.Name + ": " + p.WorkerNoted.GetText()
			for _, k := range g.ran[a.Id] {
				c := w.acc(k).cell
				c.Notes = append(c.Notes, note)
			}
		}
	}
}

// fromWorker reads a worker's own message: a plan that replaces one still waiting is the earlier one sent back, and
// a `done` may be followed by a task.
func (g *guidanceWalk) fromWorker(w *ratingWalk, a *v1.Agent, typ v1.MessageType, k ratingKey, at time.Time, counts bool) {
	if counts {
		g.saw(a.Id, k)
	}
	switch typ {
	case v1.MessageType_MESSAGE_TYPE_PLAN:
		if pk, open := g.plan[a.Id]; open && counts {
			w.acc(pk).cell.SentBack++
			if ak, ok := g.planAnswer[a.Id]; ok {
				w.acc(ak).cell.Guidance-- // the answer that sent it back is this send-back, not guidance as well
			}
		}
		g.plan[a.Id] = k
		delete(g.planAnswer, a.Id)
	case v1.MessageType_MESSAGE_TYPE_DONE:
		g.done[a.Id] = doneMark{at: at, key: k}
	}
}

// toWorker reads a message from the worker's lead or the user.
func (g *guidanceWalk) toWorker(w *ratingWalk, a *v1.Agent, m *v1.Message, k ratingKey, at time.Time, counts bool) {
	switch m.GetType() {
	case v1.MessageType_MESSAGE_TYPE_TASK:
		delete(g.plan, a.Id)
		delete(g.planAnswer, a.Id)
		since := g.taskAt[a.Id]
		g.taskAt[a.Id] = at
		if !counts {
			return
		}
		_, inStint := g.stint[a.Id]
		if !inStint {
			w.acc(k).cell.Tasks++
			g.stint[a.Id] = k
			g.saw(a.Id, k)
		}
		if d, ok := g.done[a.Id]; ok {
			delete(g.done, a.Id)
			rt := reTask{agent: a.Id, doneKey: d.key, newKey: k, since: since, taskedAt: at, counted: !inStint}
			if s := g.stint[a.Id]; inStint && s != k {
				rt.moved = true // settle counts the task on k once, follow-up or not; help must not count it again
				g.stint[a.Id] = k
				g.saw(a.Id, k)
			}
			g.reTasks = append(g.reTasks, rt)
		} else if inStint {
			g.help(w, a, k).Guidance++ // more work or a new direction mid-task: steering, not a task of its own
		}
	case v1.MessageType_MESSAGE_TYPE_ANSWER:
		if g.isApproval(a.Id, m.GetBody()) {
			delete(g.plan, a.Id)
			delete(g.planAnswer, a.Id)
			return
		}
		if c := g.helpIf(w, a, k, counts); c != nil {
			c.Guidance++
			if _, open := g.plan[a.Id]; open {
				g.planAnswer[a.Id] = k
			}
		}
	case v1.MessageType_MESSAGE_TYPE_INFO:
		if c := g.helpIf(w, a, k, counts); c != nil {
			c.Guidance++
		}
	}
}

// helpIf is help in the window, nil outside it.
func (g *guidanceWalk) helpIf(w *ratingWalk, a *v1.Agent, k ratingKey, counts bool) *v1.RatingCell {
	if !counts {
		return nil
	}
	return g.help(w, a, k)
}

// settle judges each task after a `done`: a follow-up (a new task) when one of the worker's PRs merged since its
// previous task began, else the reported work sent back, credited to the model that reported it.
func (g *guidanceWalk) settle(w *ratingWalk) {
	for _, t := range g.reTasks {
		followUp := false
		for _, m := range g.mergedAt[t.agent] {
			if m.After(t.since) && !m.After(t.taskedAt.Add(ratingsSendBackGrace)) {
				followUp = true
				break
			}
		}
		if !followUp {
			w.acc(t.doneKey).cell.SentBack++
		}
		// A follow-up is a new task; a send-back taken over by another model is one for that model.
		if !t.counted && (followUp || t.moved) {
			w.acc(t.newKey).cell.Tasks++
		}
	}
}

// guidedMeasure is a worker cell's guidance and sent-backs per task.
func guidedMeasure(c *v1.RatingCell) (value float64, n int64, ok bool) {
	if c.Job == string(routing.Review) || c.Tasks == 0 {
		return 0, c.Tasks, false
	}
	return float64(c.Guidance+c.SentBack) / float64(c.Tasks), c.Tasks, true
}

// rateGuided sets each worker cell's guided value and its peers' median (the same job and level's other models with
// at least ratingsMinPeer tasks), shrunk toward that median by its tasks as rateCells does the review measure.
func rateGuided(cells []*v1.RatingCell) {
	type group struct{ job, level string }
	peers := map[group][]*v1.RatingCell{}
	for _, c := range cells {
		peers[group{c.Job, c.Level}] = append(peers[group{c.Job, c.Level}], c)
	}
	for _, c := range cells {
		value, n, ok := guidedMeasure(c)
		if !ok {
			continue
		}
		var others []float64
		for _, p := range peers[group{c.Job, c.Level}] {
			if pv, pn, pok := guidedMeasure(p); p != c && pok && pn >= ratingsMinPeer {
				others = append(others, pv)
			}
		}
		c.Guided = value
		if len(others) > 0 {
			c.GuidedPeer, c.HasGuidedPeer = median(others), true
			c.Guided = (float64(n)*value + ratingsShrink*c.GuidedPeer) / (float64(n) + ratingsShrink)
		}
	}
}

// guidedStandsOut is a worker cell that needed markedly more help per task than its peers, by the same ratio and
// margin a blocking-findings call takes: worth showing without --all.
func guidedStandsOut(c *v1.RatingCell) bool {
	return c.HasGuidedPeer && c.Tasks >= ratingsMinN && c.Guided >= c.GuidedPeer*ratingsBlockRatio &&
		c.Guided-c.GuidedPeer >= ratingsBlockMargin
}

// NoteWorker keeps the lead's note on how much help a worker needed (`mesh ratings-note`), shown beside the cell of
// the model the worker ran. It changes no rating or call.
func (d *Daemon) NoteWorker(ctx context.Context, req *connect.Request[v1.NoteWorkerRequest]) (*connect.Response[v1.NoteWorkerResponse], error) {
	r := d.store.Read(ctx)
	if err := d.ratingsCaller(ctx, r); err != nil {
		return nil, err
	}
	a, err := d.FindAgent(r, auth.ActorFrom(ctx), req.Msg.Agent)
	if err != nil {
		return nil, err
	}
	if !isWorker(a) {
		return nil, invalid("%s is not a change worker of this host: a note is about a worker's work", a.Name)
	}
	text := cutLines(strings.Join(strings.Fields(req.Msg.Text), " "), 1, maxWorkerNote) // one line
	if text == "" {
		return nil, invalid("write the note: what the worker needed help with, and how it did")
	}
	out := &v1.NoteWorkerResponse{}
	_, err = d.write(ctx, req.Msg.Meta, agentmeshv1connect.MeshServiceNoteWorkerProcedure, out, func(t *store.Tx) error {
		cur, err := t.GetAgent(a.Id)
		if errors.Is(err, store.ErrNotFound) {
			return notFound("no agent %q", req.Msg.Agent)
		} else if err != nil {
			return err
		}
		out.Agent = cur
		_, err = t.AppendEvent(&v1.Event{RunId: cur.RunId, AgentId: cur.Id,
			Payload: &v1.Event_WorkerNoted{WorkerNoted: &v1.WorkerNoted{Text: text}}})
		return err
	})
	return connect.NewResponse(out), err
}
