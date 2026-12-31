package daemon

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/proto"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// What an idle agent waits on, worked out once here for every client (`AgentWaitKind` has the order). An agent is idle
// only when nothing it started or asked for is still coming. Where that is in doubt it is idle: a lead with nothing to do
// that reads as waiting is overlooked, which costs the user more than the reverse. For display only: the nudges
// (accountability.go) and the retires keep rules of their own.

const (
	// continuingFor is how long a message on its way, or a reopen asked for, reads as "goes on in a moment".
	continuingFor = 2 * time.Minute
	// noReportFor is how long an agent that ended its turn or its wait with its task open reads as "no report yet": the
	// nudge and the word to its parent come within it (`accountability.nudge_after`).
	noReportFor = 5 * time.Minute
	// mirrorWaitsEvery is how often an agent's own host is asked what it waits on, and mirrorWaitsStale how long its last
	// answer still counts.
	mirrorWaitsEvery = 10 * time.Second
	mirrorWaitsStale = 45 * time.Second
	// subagentReadTTL is how old the last look for a running subagent may be: it reads the agent's conversation.
	subagentReadTTL = 15 * time.Second
)

// waitReader answers it for the agents of one call, which share what is read from the store.
type waitReader struct {
	d   *Daemon
	ctx context.Context
	r   store.Reader
	now time.Time
	// still: nothing is read from a terminal or a conversation, only what the last look at one left (the run overview).
	still bool

	msgs     map[string][]*v1.Message // by run
	children map[string][]*v1.Agent   // by parent
	loaded   map[string]bool          // the runs whose agents are in `children`
	led      map[string][]string      // the open runs an agent leads beside its own
	parents  parentFacts
	done     map[string]*v1.AgentWait // by agent; nil while it is being worked out
	asks     map[string]*v1.AgentWait // by caller: a collected ask still open, or one in the queue
	auto     string                   // `limits.auto`, once read
	promises []*v1.Promise            // open promises, read once; nil until loaded
}

func (d *Daemon) newWaitReader(ctx context.Context, r store.Reader) *waitReader {
	return &waitReader{d: d, ctx: ctx, r: r, now: d.now(), msgs: map[string][]*v1.Message{}, children: map[string][]*v1.Agent{},
		loaded: map[string]bool{}, parents: parentFacts{}, done: map[string]*v1.AgentWait{}}
}

func waitOf(kind v1.AgentWaitKind, detail string) *v1.AgentWait {
	return &v1.AgentWait{Kind: kind, Detail: statusLine(detail)}
}

// idleWait says whether an idle agent with this wait has nothing coming.
func idleWait(w *v1.AgentWait) bool {
	switch w.GetKind() {
	case v1.AgentWaitKind_AGENT_WAIT_KIND_UNSPECIFIED, v1.AgentWaitKind_AGENT_WAIT_KIND_REPORTED, v1.AgentWaitKind_AGENT_WAIT_KIND_MESSAGE:
		return true
	}
	return false
}

// of is what an idle agent waits on.
func (w *waitReader) of(a *v1.Agent) *v1.AgentWait {
	if got, ok := w.done[a.Id]; ok {
		return got // nil: two agents that wait on each other, and this is the second look at the first
	}
	w.done[a.Id] = nil
	out := w.work(a)
	w.done[a.Id] = out
	return out
}

func (w *waitReader) work(a *v1.Agent) *v1.AgentWait {
	d := w.d
	if a.RemoteId != "" {
		if there := d.mirrorWait(a, w.now); there != nil {
			return there
		}
	}
	said := d.messageWait(w.ctx, w.r, a, w.messages(a.RunId), w.parents)
	reported := said.Kind == v1.AgentWaitKind_AGENT_WAIT_KIND_REPORTED
	if cmd, ok := d.shownBackgroundCommand(w.ctx, a); ok {
		return &v1.AgentWait{Kind: v1.AgentWaitKind_AGENT_WAIT_KIND_BACKGROUND, Detail: cmd, Reported: reported}
	}
	if w.still && d.knownDialog(a) || !w.still && d.atDialog(w.ctx, a) {
		return &v1.AgentWait{Kind: v1.AgentWaitKind_AGENT_WAIT_KIND_DIALOG}
	}
	if w.continuing(a) {
		return &v1.AgentWait{Kind: v1.AgentWaitKind_AGENT_WAIT_KIND_CONTINUING}
	}
	if d.shownSubagent(w.ctx, a, w.still) {
		return &v1.AgentWait{Kind: v1.AgentWaitKind_AGENT_WAIT_KIND_SUBAGENT, Reported: reported}
	}
	switch said.Kind {
	case v1.AgentWaitKind_AGENT_WAIT_KIND_DECLARED, v1.AgentWaitKind_AGENT_WAIT_KIND_ANSWER:
		return said
	}
	if ask := w.ask(a); ask != nil {
		return ask
	}
	if agents := w.agents(a); agents != nil {
		return agents
	}
	if asked := w.asked(a); asked != nil {
		return asked
	}
	if p := w.promise(a); p != nil {
		return p
	}
	if held, err := w.r.HeldTasks(a.RunId); err == nil {
		for _, h := range held {
			if h.To == a.Id && !h.Paused {
				return waitOf(v1.AgentWaitKind_AGENT_WAIT_KIND_NEXT_TASK, h.Body)
			}
		}
	}
	if said.Kind == v1.AgentWaitKind_AGENT_WAIT_KIND_MESSAGE && w.noReport(a) {
		return &v1.AgentWait{Kind: v1.AgentWaitKind_AGENT_WAIT_KIND_NO_REPORT, From: said.From, FromId: said.FromId}
	}
	return said
}

// messages is a run's messages, read once. One that can't be read has none: its agents are worded as waiting for a message.
func (w *waitReader) messages(run string) []*v1.Message {
	msgs, ok := w.msgs[run]
	if !ok {
		var err error
		if msgs, err = w.r.RunMessages(run, "", -1); err != nil {
			w.d.log.Debug("reading a run's messages for the agent waits", "run", run, "err", err)
		}
		if msgs == nil {
			msgs = []*v1.Message{}
		}
		w.msgs[run] = msgs
	}
	return msgs
}

func (w *waitReader) recent(at time.Time, within time.Duration) bool { return w.now.Sub(at) < within }

// continuing says whether the agent is about to go on: it is being reopened, or a message or a prompt is being typed in.
func (w *waitReader) continuing(a *v1.Agent) bool {
	if a.RemoteId != "" {
		return false
	}
	if w.reopening(a) {
		return true
	}
	if _, gaveUp := w.d.givenUpOf(a); gaveUp {
		return false
	}
	if unread, err := w.r.Inbox(a.Id, false); err == nil && slices.ContainsFunc(unread, func(m *v1.Message) bool {
		return !m.Quiet && m.DeliveredAt == nil && w.recent(m.CreatedAt.AsTime(), continuingFor)
	}) {
		return true
	}
	typed, err := w.r.QueuedPrompts(a.Id)
	return err == nil && slices.ContainsFunc(typed, func(p *v1.QueuedPrompt) bool { return w.recent(p.CreatedAt.AsTime(), continuingFor) })
}

// reopening says whether the agent was asked to be brought back a moment ago.
func (w *waitReader) reopening(a *v1.Agent) bool {
	p := a.PendingReopen
	return p != nil && p.RequestedAt != nil && w.recent(p.RequestedAt.AsTime(), continuingFor)
}

// ask is the wait on an ask of the agent's that the daemon collects (a round, peers, research) or keeps in a queue. One
// answered by a single agent is that agent's work (agents).
func (w *waitReader) ask(a *v1.Agent) *v1.AgentWait {
	if w.asks == nil {
		w.asks = map[string]*v1.AgentWait{}
		queued, _ := w.r.QueuedAsks()
		for _, k := range queued {
			w.asks[k.CallerId] = waitOf(v1.AgentWaitKind_AGENT_WAIT_KIND_QUEUED, askWhat(k))
		}
		web, _ := w.r.WebappQueued()
		for _, q := range web {
			caller := &v1.Actor{}
			if proto.Unmarshal(q.Actor, caller) == nil && w.now.Before(q.Deadline) {
				w.asks[caller.Id] = waitOf(v1.AgentWaitKind_AGENT_WAIT_KIND_QUEUED, q.Body)
			}
		}
		limit := w.d.askTimeoutOf(w.r)
		open, _ := w.r.OpenAsks()
		for _, k := range open {
			end := k.CreatedAt.AsTime().Add(limit)
			if k.Deadline != nil {
				end = k.Deadline.AsTime()
			}
			if k.Collected && len(k.QueuedRequest) == 0 && w.now.Before(end) {
				w.asks[k.CallerId] = waitOf(v1.AgentWaitKind_AGENT_WAIT_KIND_ASK, askWhat(k))
			}
		}
	}
	return w.asks[a.Id]
}

// askWhat is what an ask is about, for a line: the review, or the question's first words.
func askWhat(k *v1.Ask) string {
	if k.Kind == v1.AskKind_ASK_KIND_REVIEW {
		return queuedWhat(k)
	}
	return k.Body
}

// agents is the wait on what the agent started, as long as any of it goes on by itself.
func (w *waitReader) agents(a *v1.Agent) *v1.AgentWait {
	w.load(a)
	var on []*v1.Agent
	for _, c := range w.children[a.Id] {
		if c.Id != a.Id && w.goesOn(c, a.Id) {
			on = append(on, c)
		}
	}
	if len(on) == 0 {
		return nil
	}
	helpers := !slices.ContainsFunc(on, func(c *v1.Agent) bool {
		return c.Role != v1.AgentRole_AGENT_ROLE_ASKER && c.Role != v1.AgentRole_AGENT_ROLE_REVIEWER && c.Role != v1.AgentRole_AGENT_ROLE_RESEARCHER
	})
	if helpers && len(on) == 1 {
		out := waitOf(v1.AgentWaitKind_AGENT_WAIT_KIND_ASK, strings.TrimPrefix(strings.TrimPrefix(on[0].About, "Question: "), "Research: "))
		out.From, out.FromId = on[0].Name, on[0].Id
		return out
	}
	out := &v1.AgentWait{Kind: v1.AgentWaitKind_AGENT_WAIT_KIND_AGENTS, Count: int32(len(on))} //nolint:gosec // G115: agents of a run
	if len(on) == 1 {
		out.From, out.FromId = on[0].Name, on[0].Id
	}
	return out
}

// load reads the agents an agent may have started: its run's, and those of the runs it leads beside its own.
func (w *waitReader) load(a *v1.Agent) {
	runs := []string{a.RunId}
	if a.Role == v1.AgentRole_AGENT_ROLE_ROOT {
		if w.led == nil {
			w.led = map[string][]string{}
			open, _ := w.r.ListRuns(false)
			for _, run := range open {
				w.led[run.LeadId] = append(w.led[run.LeadId], run.Id)
			}
		}
		runs = append(runs, w.led[a.Id]...)
	}
	for _, run := range runs {
		if !w.loaded[run] {
			agents, _ := w.r.ListAgents(run)
			w.add(run, agents)
		}
	}
}

// add takes a run's agents, as they are shown.
func (w *waitReader) add(run string, agents []*v1.Agent) {
	if w.loaded[run] {
		return
	}
	w.loaded[run] = true
	for _, c := range agents {
		if !c.Archived && c.ParentId != "" {
			w.children[c.ParentId] = append(w.children[c.ParentId], w.d.agentView(c))
		}
	}
}

// goesOn says whether an agent gets on without its parent: it works, or what it waits for comes without anyone the parent
// would have to be, or to ask. One at a prompt, in error, gone quiet, or with a wait on a person or on a merge is not:
// its parent was told, or is the one to act.
func (w *waitReader) goesOn(c *v1.Agent, parent string) bool {
	if w.reopening(c) {
		return true
	}
	switch c.State {
	case v1.AgentState_AGENT_STATE_STARTING:
		return !w.d.knownDialog(c)
	case v1.AgentState_AGENT_STATE_WORKING:
		return true
	case v1.AgentState_AGENT_STATE_LIMITED:
		// The daemon brings it back, as long as it has a conversation to come back to (only its own host knows a mirror's).
		if w.auto == "" {
			w.auto = w.d.limitsAuto(w.r)
		}
		return w.auto != "off" && (c.SessionId != "" || c.RemoteId != "") && !policyRefusal(c.StateDetail)
	case v1.AgentState_AGENT_STATE_IDLE:
	default:
		return false
	}
	wait := w.of(c)
	switch wait.GetKind() {
	case v1.AgentWaitKind_AGENT_WAIT_KIND_DIALOG:
		return false
	case v1.AgentWaitKind_AGENT_WAIT_KIND_NEXT_TASK:
		return false // it comes after another agent's task: that one counts, unless it needs the parent
	case v1.AgentWaitKind_AGENT_WAIT_KIND_BACKGROUND, v1.AgentWaitKind_AGENT_WAIT_KIND_SUBAGENT:
		return !wait.Reported // a server left running after the report, say
	case v1.AgentWaitKind_AGENT_WAIT_KIND_DECLARED:
		if isCourier(c) {
			return true // the web app's answer, which the daemon collects
		}
		msgs := w.messages(c.RunId)
		if p := personWaitOf(msgs, c); p.wait != nil && (p.wait.WaitOn == waitOnPerson || p.told > 0) {
			return false
		}
		last := lastWaitOf(msgs, c)
		return last != nil && (last.WaitOnPr == "" || last.WaitOn == "checks")
	case v1.AgentWaitKind_AGENT_WAIT_KIND_ANSWER:
		if wait.FromId == "" || wait.FromId == parent {
			return false
		}
		asked, err := w.r.GetAgent(wait.FromId)
		return err == nil && w.d.agentView(asked).State == v1.AgentState_AGENT_STATE_WORKING
	}
	return !idleWait(wait)
}

// lastWaitOf is the newest wait an agent declared to its parent.
func lastWaitOf(msgs []*v1.Message, a *v1.Agent) *v1.Message {
	for _, m := range slices.Backward(msgs) {
		if m.Type == v1.MessageType_MESSAGE_TYPE_WAIT && m.From.GetId() == a.Id && m.ToId == a.ParentId {
			return m
		}
	}
	return nil
}

// asked is the wait on an answer from someone other than its parent: the user, another lead or a sibling. A question to
// an agent is over with any word from it, when it is gone, when it has a question to this one open too, and after askedMaxAge.
func (w *waitReader) asked(a *v1.Agent) *v1.AgentWait {
	open, err := w.r.WaitingFrom(a.Id)
	if err != nil {
		return nil
	}
	for _, m := range slices.Backward(open) {
		if m.ToId == a.ParentId && a.ParentId != "" {
			continue // messageWait has read it
		}
		out := waitOf(v1.AgentWaitKind_AGENT_WAIT_KIND_ANSWER, m.Body)
		if m.ToId == userRecipient {
			out.From = userRecipient
			return out
		}
		if m.ToId == "" || !w.recent(m.CreatedAt.AsTime(), askedMaxAge) {
			continue
		}
		if slices.ContainsFunc(w.messages(a.RunId), func(x *v1.Message) bool { return x.From.GetId() == m.ToId && x.ToId == a.Id && before(m, x) }) {
			continue
		}
		out.From = m.ToName
		if to, err := w.r.GetAgent(m.ToId); err == nil {
			theirs, _ := w.r.Waiting(a.Id)
			if stopped(to) || slices.ContainsFunc(theirs, func(x *v1.Message) bool { return x.From.GetId() == to.Id }) {
				continue
			}
			out.From, out.FromId = to.Name, to.Id
		}
		return out
	}
	return nil
}

// promise is the wait on promised word: an open promise where this agent waits. The detail carries when word is
// due and when the last news came, so the line is worth reading on its own.
func (w *waitReader) promise(a *v1.Agent) *v1.AgentWait {
	if w.promises == nil {
		w.promises, _ = w.r.OpenPromises()
	}
	for _, p := range w.promises {
		if p.WaiterId != a.Id {
			continue
		}
		detail := firstLineOf(p.Body, 140)
		if p.By != nil {
			if w.now.After(p.By.AsTime()) {
				detail += " — overdue, due " + p.By.AsTime().Format("15:04 Mon")
			} else {
				detail += " — due " + p.By.AsTime().Format("15:04 Mon")
			}
		}
		if p.LastNewsAt != nil {
			detail += "; last news " + ago(w.now.Sub(p.LastNewsAt.AsTime())) + " ago"
			if p.LastNews != "" {
				detail += ": " + firstLineOf(p.LastNews, 80)
			}
		}
		return &v1.AgentWait{Kind: v1.AgentWaitKind_AGENT_WAIT_KIND_PROMISE, Detail: detail, From: p.PromiserName, FromId: p.PromiserId, Until: p.By}
	}
	return nil
}

// noReport says whether the agent ended its turn, or its wait, a moment ago with its task not reported on.
func (w *waitReader) noReport(a *v1.Agent) bool {
	if !owesParent(a) || a.Peer || a.ExecutorId != "" {
		return false
	}
	var since time.Time
	owes := false
	for _, m := range w.messages(a.RunId) {
		switch {
		case foreignMsg(m):
		case m.ToId == a.Id && (m.Type == v1.MessageType_MESSAGE_TYPE_TASK || m.Type == v1.MessageType_MESSAGE_TYPE_ANSWER):
			owes, since = true, m.CreatedAt.AsTime()
		case m.From.GetId() != a.Id || m.ToId != a.ParentId:
		case isReport(m.Type):
			owes = false
		case m.Type == v1.MessageType_MESSAGE_TYPE_WAIT:
			since = m.CreatedAt.AsTime()
			if m.WaitUntil != nil {
				since = m.WaitUntil.AsTime()
			}
		}
	}
	if a.LastActivity != nil && a.LastActivity.AsTime().After(since) {
		since = a.LastActivity.AsTime()
	}
	return owes && !since.After(w.now) && w.recent(since, noReportFor)
}

// ── a subagent in the agent's own conversation ──

// subagentRead is the last look for one: when, and at which activity of the agent.
type subagentRead struct {
	at, activity time.Time
	running      bool
}

// shownSubagent is taskToolRunning for what a client shows: a look is reused for subagentReadTTL, and none is taken when
// `still`. Past backgroundGrace from the agent's last activity it no longer counts: a call whose CLI died never ends.
func (d *Daemon) shownSubagent(ctx context.Context, a *v1.Agent, still bool) bool {
	if a.Kind != claude.Kind || a.RemoteId != "" || a.LastActivity == nil || d.now().Sub(a.LastActivity.AsTime()) >= backgroundGrace {
		return false
	}
	now, activity := d.now(), a.LastActivity.AsTime()
	v, _ := d.subagents.Load(a.Id)
	last, _ := v.(subagentRead)
	if still || last.activity.Equal(activity) && now.Sub(last.at) < subagentReadTTL {
		return last.running && last.activity.Equal(activity)
	}
	running, err := d.taskToolRunning(ctx, a)
	if err != nil {
		return last.running && last.activity.Equal(activity) // not known: the next look says
	}
	last = subagentRead{at: now, activity: activity, running: running}
	d.subagents.Store(a.Id, last)
	return last.running
}

// ── agents on another host ──

// mirrorWaits holds what the hosts of the agents that run elsewhere last said they wait on, by the mirror's id.
type mirrorWaits struct {
	mu    sync.Mutex
	next  map[string]time.Time // by guest run: when its host is asked again
	busy  map[string]bool      // by guest run: its host is being asked
	said  map[string]mirrorSaid
	moved map[string]time.Time // when a mirror's state last changed: an answer asked for before that is of an older turn
}

type mirrorSaid struct {
	wait *v1.AgentWait
	at   time.Time
}

// mirrorWait is what an agent's own host says it waits on, as far as only that host can know. What its messages say is
// read here, where its parent and the answers are.
func (d *Daemon) mirrorWait(a *v1.Agent, now time.Time) *v1.AgentWait {
	d.mirrored.mu.Lock()
	defer d.mirrored.mu.Unlock()
	s, ok := d.mirrored.said[a.Id]
	if !ok || now.Sub(s.at) > mirrorWaitsStale {
		return nil
	}
	switch s.wait.GetKind() {
	case v1.AgentWaitKind_AGENT_WAIT_KIND_DECLARED, v1.AgentWaitKind_AGENT_WAIT_KIND_ANSWER, v1.AgentWaitKind_AGENT_WAIT_KIND_NO_REPORT:
		return nil
	}
	if idleWait(s.wait) {
		return nil
	}
	return s.wait
}

// change forgets what a mirror was said to wait on, as its state has changed, and has its host asked again at once.
func (m *mirrorWaits) change(run, mirror string, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.moved == nil {
		m.moved = map[string]time.Time{}
	}
	m.moved[mirror] = now
	delete(m.said, mirror)
	delete(m.next, run)
}

// due says whether a guest run's host is to be asked now, and sets the next time. The caller calls `end` when it has.
func (m *mirrorWaits) due(run string, now time.Time) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.busy[run] || now.Before(m.next[run]) {
		return false
	}
	if m.next == nil {
		m.next, m.busy = map[string]time.Time{}, map[string]bool{}
	}
	m.next[run], m.busy[run] = now.Add(mirrorWaitsEvery), true
	return true
}

func (m *mirrorWaits) end(run string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.busy, run)
}

// take keeps a host's answer, asked for at `asked`, for the mirrors of a guest run; one it says nothing of has no wait.
func (m *mirrorWaits) take(rows []*v1.AgentWaitRow, byRemote map[string]*v1.Agent, asked, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.said == nil {
		m.said = map[string]mirrorSaid{}
	}
	for _, mirror := range byRemote {
		delete(m.said, mirror.Id)
	}
	for _, row := range rows {
		if mirror := byRemote[row.AgentId]; mirror != nil && row.Wait != nil && !m.moved[mirror.Id].After(asked) {
			wait := proto.Clone(row.Wait).(*v1.AgentWait)
			wait.FromId = ""
			if from := byRemote[row.Wait.FromId]; from != nil {
				wait.From, wait.FromId = from.Name, from.Id
			}
			m.said[mirror.Id] = mirrorSaid{wait: wait, at: now}
		}
	}
}
