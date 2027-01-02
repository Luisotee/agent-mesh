package daemon

// Resuming a run after a machine restart. The terminal host dies with the machine (a WSL restart, a reboot), so at
// boot `adopt` finds every running agent's terminal gone and records it `lost`; before this, the user resumed the root
// and each worker by hand, and a review round whose member was lost finished "0/2 answered" with nobody told.
//
// Now `adopt` picks the agents that were live (wantsBootResume) and, once the daemon serves, resumeAfterRestart brings
// them back in their own conversations, root first, then workers, then the members of open asks, a few seconds apart so
// ten launches (and the compactions a cold resume may start) do not begin at once. What a guard refuses (the host's cap,
// the memory floor, the quota reserve) is tried again for a while, since memory is tight just after a boot; what is
// still refused then goes into its parent's one summary of the pass (and a pending ask member settles `lost`).
//
// Only an agent with something unfinished comes back so, told what died, which costs a model turn. One that was finished
// falls asleep instead (atBoot, sleepLost): its row stays as it was, idle, but with no process and no terminal, and the
// next message, prompt or look at its terminal starts it again (wakeAsleep). What counts as unfinished is read from what
// the store holds (unfinished, and running.go for the commands that died with the machine); where that can't be read or
// says both, the agent is woken, because lost work is worse than a turn.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/notice"
	"github.com/Luisotee/agent-mesh/daemon/internal/say"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
	"github.com/Luisotee/agent-mesh/daemon/internal/termclient"
)

// restartTag starts the info a resumed agent is told.
const restartTag = "[mesh restart]"

// The defaults of AgentConfig's RestartGap, RestartRetry and RestartWindow.
const (
	restartGap    = 5 * time.Second
	restartRetry  = 30 * time.Second
	restartWindow = 10 * time.Minute
)

// wakeWait is how long a look at an asleep agent's terminal waits for it.
const wakeWait = 20 * time.Second

// unseenFor is how long before the end a command may have started without a look having seen it: a look a minute
// (restartAliveLoop), and its time.
const unseenFor = 90 * time.Second

// bootResumes is the agents recorded lost at this boot that a resume is wanted for, in the order they are brought back.
type bootResumes struct {
	ids     []string
	rank    map[string]int
	skip    map[string]bool // told the parent nothing yet: the exit alert waits for the resume's outcome
	quiet   map[string]bool // resumed with no prompt typed: no model turn spent (bootQuiet)
	asOf    time.Time       // when the daemon that had them went down (atBoot)
	running bool            // a resume pass owns the recorded ids (single-flight, restart.go)
}

// lastAliveKey is the meta stamp of when meshd was last alive, written about once a minute and once on a graceful
// close (stampLastAlive), so a boot can tell how idle an agent was when the daemon went down, not how long the
// machine was then off (`unfinished`).
const lastAliveKey = "restart.last_alive"

// stampLastAlive records that meshd is alive now. A failure only makes the next boot measure idleness from an older
// moment.
func (d *Daemon) stampLastAlive(ctx context.Context) {
	if d.store == nil {
		return
	}
	v := d.now().UTC().Format(time.RFC3339Nano)
	if err := d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error { return tx.PutMeta(lastAliveKey, v) }); err != nil {
		d.log.Debug("stamping the last-alive time", "err", err)
	}
}

// lastAliveAt is the last-alive stamp, or the boot time when there is none (a host upgraded before the stamp
// existed, for one boot), or it does not parse, or it is in the future.
func (d *Daemon) lastAliveAt(ctx context.Context) time.Time {
	now := d.now()
	if d.store == nil {
		return now
	}
	v, err := d.store.Read(ctx).Meta(lastAliveKey)
	if err != nil {
		return now
	}
	t, err := time.Parse(time.RFC3339Nano, v)
	if err != nil || t.After(now) {
		return now
	}
	return t
}

// restartAliveLoop records about once a minute what a restart would lose: that the daemon is alive, and what the agents
// have running (running.go).
func (d *Daemon) restartAliveLoop(ctx context.Context) {
	d.stampLastAlive(ctx) // adopt already read the previous boot's stamp
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			d.stampLastAlive(ctx)
			d.lookRunning(ctx)
		}
	}
}

// bootWay is how an agent a restart lost comes back.
type bootWay int

const (
	bootWoken  bootWay = iota // its process again, told what died: it had something unfinished, or nothing says it had not
	bootQuiet                 // its process again with no prompt typed: a courier whose collection the daemon goes on with
	bootAsleep                // no process until something is for it
)

// bootFate is an agent's way back, and why, for the log.
type bootFate struct {
	way bootWay
	why string
}

// atBoot is how each agent the daemon had comes back, as of `asOf` (when it went down). It is read before any exit is
// recorded, since recording one moves the agent's state and last activity.
func (d *Daemon) atBoot(r store.Reader, asOf time.Time) map[string]bootFate {
	d.rt.mu.Lock()
	d.rt.boot.asOf = asOf
	d.rt.mu.Unlock()
	r = r.WithMessageCache()
	agents, err := r.AgentsWithTerminals()
	if err != nil {
		d.log.Warn("reading the agents for a restart: all of them are woken", "err", err)
		return nil
	}
	pending := map[string]bool{} // members of an open ask: one that sleeps would leave its round waiting
	asks, err := r.OpenAsks()
	if err != nil {
		d.log.Warn("reading the open asks for a restart: all agents are woken", "err", err)
		return nil
	}
	for _, ask := range asks {
		for _, m := range ask.Members {
			if m.Status == v1.AskMemberStatus_ASK_MEMBER_STATUS_PENDING {
				pending[m.AgentId] = true
			}
		}
	}
	fates := map[string]bootFate{}
	for _, a := range agents {
		if stopped(a) {
			continue
		}
		if d.courierCollecting(r, a) {
			fates[a.Id] = bootFate{bootQuiet, "the daemon collects its answer"}
			continue
		}
		why := "its review round or ask is open"
		if !pending[a.Id] {
			why = d.unfinished(r, a, asOf)
		}
		if why == "" {
			fates[a.Id] = bootFate{way: bootAsleep}
		} else {
			fates[a.Id] = bootFate{bootWoken, why}
		}
	}
	return fates
}

// unfinished is what an agent still had to do when the daemon went down, in words for the log; "" when it was through.
// What the daemon itself keeps and brings (a question or plan that waits for its answer, a promise, a schedule, a wait on
// a PR, an ask of its own) is nothing of the agent's to go on with: its news wakes the agent. So is what the agents below
// it do: their reports wake it.
func (d *Daemon) unfinished(r store.Reader, a *v1.Agent, asOf time.Time) string {
	if a.State != v1.AgentState_AGENT_STATE_IDLE {
		return "state " + a.State.String()
	}
	if a.PendingReopen != nil || a.PendingCompaction != nil || a.PendingReset != nil {
		return "a reopen, compaction or reset was under way"
	}
	unread, err := r.Inbox(a.Id, false)
	if err != nil {
		return "its mail can't be read: " + err.Error()
	}
	if slices.ContainsFunc(unread, rings) {
		return "unread mail"
	}
	if prompts, err := r.QueuedPrompts(a.Id); err != nil || len(prompts) > 0 {
		return "a queued prompt"
	}
	reported := false
	if a.ParentId != "" {
		msgs, err := r.RunMessages(a.RunId, "", -1)
		if err != nil {
			return "its messages can't be read: " + err.Error()
		}
		report, wait := reportAndWait(msgs, a)
		switch {
		case wait != nil && !wakesByItself(wait):
			return "a wait it declared"
		case wait == nil && report == nil:
			return "no report yet"
		}
		reported = wait == nil && (report.Type == v1.MessageType_MESSAGE_TYPE_DONE || report.Type == v1.MessageType_MESSAGE_TYPE_FAILED) &&
			!toldSince(msgs, a, report.CreatedAt.AsTime())
	}
	if reported {
		return "" // nobody asked anything of it since: what still runs is a leftover
	}
	running, err := readRunning(r, a.Id)
	if err != nil {
		return "what it ran can't be read: " + err.Error()
	}
	if lines := running.lines(asOf); len(lines) > 0 {
		return "it had running: " + lines[0]
	}
	if a.LastActivity.AsTime().After(asOf.Add(-unseenFor)) {
		return "active since the last look at what runs"
	}
	idle := d.secondsLeaf(r, "restart.resume_idle")
	if idle == 0 {
		return "`restart.resume_idle` is 0"
	}
	if !seesAllWork(a.Kind) && !a.LastActivity.AsTime().Before(asOf.Add(-idle)) {
		return "active lately, and its CLI can run something the daemon does not see"
	}
	return ""
}

// rings reports whether a message is one that wakes its reader: not a quiet note, nor what is stored as delivered from the
// start (a wait, a silent note of the daemon's).
func rings(m *v1.Message) bool {
	return !m.Quiet && m.Type != v1.MessageType_MESSAGE_TYPE_WAIT &&
		(m.DeliveredAt == nil || !m.DeliveredAt.AsTime().Equal(m.CreatedAt.AsTime()))
}

// toldSince reports whether anyone wrote to an agent, or a person acted at it, after a moment.
func toldSince(msgs []*v1.Message, a *v1.Agent, at time.Time) bool {
	return a.PersonAt != nil && a.PersonAt.AsTime().After(at) ||
		slices.ContainsFunc(msgs, func(m *v1.Message) bool { return m.ToId == a.Id && rings(m) && m.CreatedAt.AsTime().After(at) })
}

// reportAndWait is an agent's newest report to its parent since its last task or answer, and the wait it declared after
// that; nil for none.
func reportAndWait(msgs []*v1.Message, a *v1.Agent) (report, wait *v1.Message) {
	for _, m := range msgs {
		switch {
		case foreignMsg(m):
		case m.ToId == a.Id && (m.Type == v1.MessageType_MESSAGE_TYPE_TASK || m.Type == v1.MessageType_MESSAGE_TYPE_ANSWER):
			report, wait = nil, nil
		case m.From.GetId() != a.Id || m.ToId != a.ParentId:
		case isReport(m.Type):
			report, wait = m, nil
		case m.Type == v1.MessageType_MESSAGE_TYPE_WAIT:
			wait = m
		}
	}
	return report, wait
}

// wakesByItself reports whether a declared wait ends in a message to the agent: on a pull request, which the daemon
// reads, or on a person, who answers.
func wakesByItself(wait *v1.Message) bool {
	return wait.WaitOnPr != "" && wait.WaitEnded == "" || wait.WaitOn == waitOnPerson
}

// ── asleep ──

// asleep reports whether an agent is finished and has had no process since a restart: idle, with no terminal and nothing
// bringing it back. It is shown as the idle agent it is, and wakes at the next thing for it.
func asleep(a *v1.Agent) bool {
	return a.State == v1.AgentState_AGENT_STATE_IDLE && a.TerminalId == "" && a.PendingReopen == nil && a.SessionId != "" &&
		!isAdopted(a) && !a.Bridge && a.RemoteId == "" && a.HostId == ""
}

// sleepLost lets a finished agent whose terminal is gone sleep: no exit is recorded, so nothing about it changes but that
// it has no terminal.
func (d *Daemon) sleepLost(ctx context.Context, a *v1.Agent) error {
	err := d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error {
		cur, err := tx.GetAgent(a.Id)
		if err != nil || cur.TerminalId != a.TerminalId {
			return err
		}
		if err := undeliverLost(tx, cur.Id); err != nil {
			return err
		}
		cur.TerminalId = ""
		if err := tx.PutAgent(cur); err != nil {
			return err
		}
		if _, err := tx.AppendEvent(&v1.Event{RunId: cur.RunId, AgentId: cur.Id,
			Payload: &v1.Event_AgentAdopted{AgentAdopted: &v1.AgentAdopted{}}}); err != nil {
			return err
		}
		return tx.RevokeTokens(cur.Id)
	})
	if err != nil {
		return err
	}
	d.rt.guard.release(a.Id)
	d.closeAgentTabs(ctx, a.Id)
	d.log.Info("asleep since the restart", "agent", a.Name)
	return nil
}

// wakeAsleep brings an asleep agent back when a message or a prompt waits for it. Its caller, deliver, holds the agent's
// lock. Short of room it waits for some, as any start does (start_wait.go). Another refusal may pass too (a local engine that
// comes up after the machine): it is tried again for restartWindow, then the agent is recorded stopped, with the reason,
// and its parent told, so that what waits for it is not held in silence.
func (d *Daemon) wakeAsleep(ctx context.Context, a *v1.Agent) error {
	if a.Waits != nil {
		return nil // startWaiting brings it back
	}
	r := d.store.Read(ctx)
	prompts, err := r.QueuedPrompts(a.Id)
	if err != nil {
		return err
	}
	if len(prompts) == 0 {
		msgs, err := r.Undelivered(a.Id)
		if err != nil {
			return err
		}
		if len(ringable(msgs)) == 0 {
			d.wakeTried.Delete(a.Id) // what it was refused for was taken back
			return nil
		}
	}
	by := meshdActor
	if len(prompts) > 0 {
		by = prompts[0].From // a person's prompt waits for room as a person's start
	}
	d.warmKept(ctx, a)
	var alert *v1.Message
	gaveUp := false
	err = d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error {
		cur, err := tx.GetAgent(a.Id)
		if err != nil || !asleep(cur) {
			return err
		}
		_, err = d.revive(tx, cur, reviveSpec{why: "something for it, asleep since a restart"})
		if err == nil {
			// Another agent may have taken its shared server while it slept.
			if note, dropped, err := d.dropHeldExclusiveMCP(tx.Reader, cur); err != nil {
				return err
			} else if dropped {
				if _, err := tellTx(tx, cur, note); err != nil {
					return err
				}
			}
			return tx.PutAgent(cur)
		}
		if w := roomWait(err); w != nil {
			d.wakeTried.Delete(cur.Id)
			return d.waitForRoomTx(tx, cur, w, by)
		}
		if c := connect.CodeOf(err); c != connect.CodeFailedPrecondition && c != connect.CodeResourceExhausted {
			return err // tried again at the next look (retryDoorbells)
		}
		if since, _ := d.wakeTried.LoadOrStore(cur.Id, d.now()); d.now().Sub(since.(time.Time)) < restartWindow {
			return err
		}
		d.wakeTried.Delete(cur.Id)
		reason := "could not be woken: " + errReason(err)
		d.log.Warn("an asleep agent could not be woken", "agent", cur.Name, "reason", reason)
		gaveUp = true
		if alert, err = d.recordStopped(tx, cur, ""); err != nil {
			return err
		}
		if alert == nil { // it had reported, so its exit alone is no news to its parent; what waits for it is
			if alert, err = d.noteParentTx(tx, cur, "exited", cur.Name+" "+reason+". What was sent to it stays in its inbox.", false); err != nil {
				return err
			}
		}
		return setExitDetail(tx, cur, reason)
	})
	if err != nil {
		return err
	}
	d.ringMsg(alert)
	if !gaveUp {
		d.deliverSoon(a.Id) // the reopen it now has
	}
	return nil
}

// wakeToOpen is an agent with its terminal, for someone about to look at it: an asleep one is woken first, with no
// prompt typed, and waited for.
func (d *Daemon) wakeToOpen(ctx context.Context, a *v1.Agent) (*v1.Agent, error) {
	waking := a.PendingReopen != nil && a.TerminalId == "" && !stopped(a)
	if !asleep(a) && !waking || d.rt.term == nil {
		return a, nil
	}
	if !waking && !d.reg.Has("terminal.input", auth.ActorFrom(ctx).GetClass()) {
		return nil, failedPrecondition("%s is asleep since the computer restarted: a message wakes it", a.Name)
	}
	if !waking {
		if _, err := d.resumeAgent(auth.WithActor(ctx, meshdActor), connect.NewRequest(&v1.ResumeAgentRequest{Agent: a.Id, Compact: "no"}), false); err != nil {
			// Two looks at once: the first one's reopen is under way.
			if cur, gerr := d.store.Read(ctx).GetAgent(a.Id); gerr != nil || asleep(cur) {
				return nil, err
			}
		}
	}
	for end := time.Now().Add(wakeWait); time.Now().Before(end); {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
		cur, err := d.store.Read(ctx).GetAgent(a.Id)
		if err != nil {
			return nil, err
		}
		if cur.TerminalId != "" || stopped(cur) {
			return cur, nil
		}
	}
	return nil, connect.NewError(connect.CodeUnavailable, fmt.Errorf("%s is waking up; try again in a moment", a.Name))
}

// comesQuietly reports whether an agent lost at this boot comes back quietly (no prompt typed).
func (d *Daemon) comesQuietly(id string) bool {
	d.rt.mu.Lock()
	defer d.rt.mu.Unlock()
	return d.rt.boot.quiet[id]
}

// wantsBootResume reports whether an agent whose terminal is gone at boot should be brought back, and its place in the
// order (0 the root, 1 a worker, 2 a member of an open ask). How it comes back, or that it sleeps, is
// atBoot's to say. Nothing is brought back that the daemon may not resume: an adopted session of the user's, a closed
// run, an agent with no conversation.
func (d *Daemon) wantsBootResume(r store.Reader, a *v1.Agent) (bool, int) {
	if on, err := d.Setting(r, "restart.resume"); err != nil || on != true {
		return false, 0
	}
	if isAdopted(a) || a.Bridge || a.RemoteId != "" || a.SessionId == "" || a.State == v1.AgentState_AGENT_STATE_RETIRED {
		return false, 0
	}
	if run, err := r.GetRun(a.RunId); err != nil || run.Status != v1.RunStatus_RUN_STATUS_OPEN {
		return false, 0
	}
	if a.Role == v1.AgentRole_AGENT_ROLE_ROOT {
		return true, 0
	}
	if asks, err := r.OpenAsks(); err == nil {
		for _, ask := range asks {
			for _, m := range ask.Members {
				if m.AgentId == a.Id && m.Status == v1.AskMemberStatus_ASK_MEMBER_STATUS_PENDING {
					return true, 2
				}
			}
		}
	}
	return true, 1
}

// noteBootResume records an agent lost at this boot that will be resumed: its exit alert is held (alertExitTx).
func (d *Daemon) noteBootResume(a *v1.Agent, rank int, quiet bool) {
	d.rt.mu.Lock()
	defer d.rt.mu.Unlock()
	if d.rt.boot.rank == nil {
		d.rt.boot.rank, d.rt.boot.skip = map[string]int{}, map[string]bool{}
	}
	d.rt.boot.ids = append(d.rt.boot.ids, a.Id)
	d.rt.boot.rank[a.Id] = rank
	d.rt.boot.skip[a.Id] = true
	if quiet {
		if d.rt.boot.quiet == nil {
			d.rt.boot.quiet = map[string]bool{}
		}
		d.rt.boot.quiet[a.Id] = true
	}
}

// bootHeld reports whether an agent's exit alert is held for a resume that has not ended.
func (d *Daemon) bootHeld(id string) bool {
	d.rt.mu.Lock()
	defer d.rt.mu.Unlock()
	return d.rt.boot.skip[id]
}

func (d *Daemon) bootRelease(id string) {
	d.rt.mu.Lock()
	defer d.rt.mu.Unlock()
	delete(d.rt.boot.skip, id)
	delete(d.rt.boot.quiet, id)
}

// resumeResult is one agent's outcome in a resume pass, for its parent's one summary.
type resumeResult struct {
	kind   string // "woken", "quiet" or "failed"
	reason string // the refusal, when failed
}

// resumeAfterRestart brings back the agents `adopt` recorded: once each, spaced, then the refused ones again until the
// window ends. It runs in the background after the daemon serves, and again when a replaced terminal host loses
// agents at runtime (watchTerminals). One pass at a time (boot.running); a pass drains ids recorded while it ran.
func (d *Daemon) resumeAfterRestart(ctx context.Context) {
	for {
		d.rt.mu.Lock()
		if d.rt.boot.running {
			d.rt.mu.Unlock()
			return // the running pass drains whatever adopt records meanwhile
		}
		d.rt.boot.running = true
		ids := append([]string(nil), d.rt.boot.ids...)
		rank := d.rt.boot.rank
		d.rt.boot.ids = nil
		d.rt.mu.Unlock()
		if len(ids) == 0 {
			d.rt.mu.Lock()
			d.rt.boot.running = false
			d.rt.mu.Unlock()
			return
		}
		d.resumePass(ctx, ids, rank)
		d.rt.mu.Lock()
		more := len(d.rt.boot.ids) > 0
		if !more {
			d.rt.boot.running = false
		}
		d.rt.mu.Unlock()
		if !more {
			return
		}
	}
}

// resumePass is one drain of the recorded boot resumes. It ends with one summary info per parent.
func (d *Daemon) resumePass(ctx context.Context, ids []string, rank map[string]int) {
	sort.SliceStable(ids, func(i, j int) bool { return rank[ids[i]] < rank[ids[j]] })
	defer func() { // whatever way the pass ends, nothing stays held (a hold is for the pass's own time)
		for _, id := range ids {
			d.bootRelease(id)
		}
	}()
	gap, retry, window := orDuration(d.rt.cfg.RestartGap, restartGap), orDuration(d.rt.cfg.RestartRetry, restartRetry),
		orDuration(d.rt.cfg.RestartWindow, restartWindow)
	sleep := func(t time.Duration) bool {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(t):
			return true
		}
	}
	// What is not resumed when the daemon stops is told as lost now: the hold on its alert lives in memory, and a daemon
	// started again finds it stopped, with nobody left to tell the parent.
	left := map[string]bool{}
	for _, id := range ids {
		left[id] = true
	}
	defer func() {
		if ctx.Err() == nil {
			return
		}
		for _, id := range ids {
			if left[id] {
				d.lostAfterRestart(ctx, id, errors.New("meshd stopped before it could be resumed"))
			}
		}
	}()
	refused := map[string]error{}
	results := map[string]resumeResult{}
	var order []string
	try := func(id string) error {
		quiet := d.comesQuietly(id) // captured before revive releases the hold (and its quiet mark)
		kind, err := d.resumeLost(ctx, id, quiet)
		if err == nil && kind != "" {
			results[id] = resumeResult{kind: kind}
		}
		return err
	}
	for i, id := range ids {
		if i > 0 && !sleep(gap) {
			return
		}
		if err := try(id); err != nil {
			d.log.Info("resume after a restart refused", "agent", id, "err", err)
			refused[id] = err
			order = append(order, id)
			continue
		}
		left[id] = false
		d.bootRelease(id)
	}
	for end := d.now().Add(window); len(refused) > 0 && d.now().Before(end); {
		if !sleep(retry) {
			return
		}
		for _, id := range order {
			if _, ok := refused[id]; !ok {
				continue
			}
			if err := try(id); err != nil {
				refused[id] = err
				continue
			}
			delete(refused, id)
			left[id] = false
			d.bootRelease(id)
		}
	}
	for _, id := range order {
		if err, ok := refused[id]; ok {
			left[id] = false
			if d.lostAfterRestartTell(ctx, id, err, false) {
				continue // a pending ask member: its asker hears it in the round's result, not again in the summary
			}
			results[id] = resumeResult{kind: "failed", reason: errReason(err)}
		}
	}
	d.resumeSummary(ctx, results)
}

// reconcileTerminals runs when the terminal watch loses its stream. It asks the host (on the existing client, which
// dials the socket per request) who it is: the same instance needs nothing. A different instance means the host was
// replaced at runtime and lost every terminal: adopt records the missing ones for a resume pass, as at boot. No host
// answering at all: Ensure starts one as startTerminals would, and that new instance is then adopted the same way.
func (d *Daemon) reconcileTerminals(ctx context.Context) {
	d.rt.mu.Lock()
	term, prev := d.rt.term, d.rt.hello
	d.rt.mu.Unlock()
	if term == nil || prev == nil {
		return
	}
	hello, err := term.Hello(ctx)
	if err != nil {
		if d.rt.cfg.TermLaunch == "" {
			return
		}
		c, h, e := termclient.Ensure(ctx, d.paths.Term(), termclient.Options{Launch: d.rt.cfg.TermLaunch,
			Binary: d.rt.cfg.TermBinary, Args: d.rt.cfg.TermArgs, Unit: d.rt.cfg.TermUnit})
		if e != nil {
			d.log.Warn("starting a replacement terminal host", "err", e)
			return
		}
		if d.rt.cfg.WrapTermAPI != nil {
			c.API = d.rt.cfg.WrapTermAPI(c.API)
		}
		d.rt.mu.Lock()
		d.rt.term, d.rt.hello = c, h
		d.rt.mu.Unlock()
		hello = h
	}
	if hello.InstanceId == prev.InstanceId {
		return
	}
	d.rt.mu.Lock()
	d.rt.hello = hello
	d.rt.mu.Unlock()
	d.log.Info("terminal host replaced", "instance", hello.InstanceId, "pid", hello.Pid)
	if err := d.adopt(ctx); err != nil {
		d.log.Warn("adopting after a terminal host replacement", "err", err)
		return
	}
	d.goBG(func() { d.resumeAfterRestart(ctx) })
}

// errReason is a resume refusal as a parent reads it: a connect error's message, else the error itself.
func errReason(err error) string {
	var ce *connect.Error
	if errors.As(err, &ce) {
		return ce.Message()
	}
	return err.Error()
}

// resumeSummary tells each parent, once, how the agents it owns came back from the restart: resumed (woken, or
// quietly with no prompt typed), or not resumed and why. A root has no parent: its own failure was already pushed
// to the user by lostAfterRestart, and its workers' summary is the one it receives as a parent.
func (d *Daemon) resumeSummary(ctx context.Context, results map[string]resumeResult) {
	if len(results) == 0 {
		return
	}
	ctx = context.WithoutCancel(ctx)
	var told []*v1.Message
	err := d.store.Write(ctx, meshActor, "", func(tx *store.Tx) error {
		byParent := map[string][]string{}
		allBack := map[string]bool{}
		var parents []string
		for id, res := range results {
			a, err := tx.GetAgent(id)
			if err != nil || !owesParent(a) {
				continue
			}
			if _, ok := byParent[a.ParentId]; !ok {
				parents = append(parents, a.ParentId)
				allBack[a.ParentId] = true
			}
			var line string
			switch res.kind {
			case "quiet":
				line = a.Name + " is back, quietly (no prompt typed)"
			case "failed":
				line = fmt.Sprintf("%s could not be resumed (%s): `mesh resume %s` or reassign the work", a.Name, res.reason, a.Name)
				allBack[a.ParentId] = false
			default:
				line = a.Name + " is back in its own conversation; it was told what died with the machine"
			}
			byParent[a.ParentId] = append(byParent[a.ParentId], line)
		}
		sort.Strings(parents)
		for _, pid := range parents {
			parent, err := tx.GetAgent(pid)
			if err != nil {
				continue
			}
			lines := byParent[pid]
			sort.Strings(lines)
			body := restartTag + " the machine (or the terminal host) restarted; your agents: " + strings.Join(lines, "; ") + "."
			var m *v1.Message
			if allBack[pid] {
				m, err = d.tellQuietTx(tx, parent, nil, body)
			} else {
				m, err = tellTx(tx, parent, body)
			}
			if err != nil {
				return err
			}
			told = append(told, m)
		}
		return nil
	})
	if err != nil {
		d.log.Warn("summarising the restart resumes", "err", err)
		return
	}
	for _, m := range told {
		d.ringMsg(m)
	}
}

// restartShown is how many of the things an agent had running its restart note names.
const restartShown = 5

// restartInfo is what a resumed agent is told: what died with the machine, as far as the daemon recorded it.
func restartInfo(running []string, ask *v1.Ask) string {
	text := restartTag + " The machine (or meshd's terminal host) restarted and your process died; your conversation is resumed. " +
		"Anything you had running on it is gone: a gate, a build, a test run, a background job, a command you were waiting on. "
	if len(running) > 0 {
		text += "What agent-mesh saw of yours:\n"
		for _, cmd := range running[:min(len(running), restartShown)] {
			text += "- " + codeSpan(cmd) + "\n"
		}
		if more := len(running) - restartShown; more > 0 {
			text += fmt.Sprintf("- and %d more\n", more)
		}
	}
	text += "Set up again what you still need, watches too, and treat any wait you had declared as over. A job on another machine may " +
		"still be running: check before you start it again. Your CLI may have restored its own timers."
	if ask != nil {
		text += " Your review round (ask " + ask.Id + ") is still open: finish it and send your `done`."
	}
	return text
}

// resumeLost requests the resume of one agent lost at boot. The kind returned is "woken" (told what died, a model
// turn), "quiet" (its CLI reopened on its conversation with no prompt typed: no turn spent) or "" when it needed
// none (resumed by hand, retired meanwhile, gone, or its parent was retired). An error: a guard refused, and it is
// tried again. quiet is the caller's comesQuietly capture, taken before revive releases the hold.
func (d *Daemon) resumeLost(ctx context.Context, id string, quiet bool) (string, error) {
	var rings []*v1.Message
	kind := ""
	d.rt.mu.Lock()
	asOf := d.rt.boot.asOf
	d.rt.mu.Unlock()
	if a, err := d.store.Read(ctx).GetAgent(id); err == nil {
		d.warmKept(ctx, a)
	}
	err := d.store.Write(ctx, meshActor, "", func(tx *store.Tx) error {
		cur, err := tx.GetAgent(id)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if !stopped(cur) || cur.State == v1.AgentState_AGENT_STATE_RETIRED || cur.PendingReopen != nil {
			return nil
		}
		if _, gone, err := parentRetired(tx.Reader, cur); err != nil {
			return err
		} else if gone {
			return nil // an asker or reviewer whose parent was retired has nobody to answer: nothing to revive
		}
		if cur.Role != v1.AgentRole_AGENT_ROLE_ROOT {
			on := d.comesBackOn(tx.Reader, cur)
			if err := d.reserveCheck(tx.Reader, cur.RunId, cur.Kind, on.account, on.model, on.effort, "resuming "+cur.Name, isReviewer(cur)); err != nil {
				return err
			}
		}
		spec := reviveSpec{why: "machine restart"}
		if quiet {
			spec.compact = "no" // quiet means no prompt typed; a resume compaction would still spend a model turn
		}
		if _, err := d.revive(tx, cur, spec); err != nil {
			return err
		}
		if err := tx.PutAgent(cur); err != nil {
			return err
		}
		if quiet {
			kind = "quiet" // back, with nothing typed: its next message wakes it as usual
			return nil
		}
		var member *v1.Ask
		if asks, err := tx.OpenAsks(); err == nil {
			for _, ask := range asks {
				for _, m := range ask.Members {
					if m.AgentId == cur.Id && m.Status == v1.AskMemberStatus_ASK_MEMBER_STATUS_PENDING {
						member = ask
					}
				}
			}
		}
		running, err := readRunning(tx.Reader, cur.Id)
		if err != nil {
			d.log.Warn("reading what an agent had running", "agent", cur.Name, "err", err)
		}
		told, err := tellTx(tx, cur, restartInfo(running.lines(asOf), member))
		if err != nil {
			return err
		}
		rings = append(rings, told)
		kind = "woken"
		return nil
	})
	if err != nil {
		return "", err
	}
	if kind == "woken" {
		d.deliverSoon(id)
	}
	for _, m := range rings {
		d.ringMsg(m)
	}
	return kind, nil
}

// lostAfterRestart is lostAfterRestartTell with the per-agent exit alert: the daemon-stopping path, where no
// summary pass follows.
func (d *Daemon) lostAfterRestart(ctx context.Context, id string, why error) {
	d.lostAfterRestartTell(ctx, id, why, true)
}

// lostAfterRestartTell records that an agent lost in a restart could not be brought back, and reports whether it
// settled as a pending ask member (the caller then leaves it out of the pass's summary: its asker hears it in the
// round's result). A pending member still settles through the usual member path (lost, or marked for replacement),
// and its asker is told when the round finishes. Otherwise, with tell false, the parent hears of it only in the pass's
// one summary (resumeSummary); with tell true it gets the exit alert this function sent before summaries existed. A
// root (no parent) is pushed to the user either way: its summary is nobody's to receive.
func (d *Daemon) lostAfterRestartTell(ctx context.Context, id string, why error, tell bool) bool {
	defer d.bootRelease(id)          // after the write: until then the round's pass leaves the member to it
	ctx = context.WithoutCancel(ctx) // a daemon that is stopping still tells (the store is open until this ends)
	reason := why.Error()
	var ce *connect.Error
	if errors.As(why, &ce) {
		reason = ce.Message()
	}
	var ring *v1.Message
	var tellUser *v1.Agent
	member := false // a pending ask member: alertParentTx settles it instead of ringing its parent now
	err := d.store.Write(ctx, meshActor, "", func(tx *store.Tx) error {
		cur, err := tx.GetAgent(id)
		if errors.Is(err, store.ErrNotFound) || err == nil && !stopped(cur) {
			return nil
		}
		if err != nil {
			return err
		}
		if !owesParent(cur) {
			// A root has no parent to tell: it stays stopped, and `mesh resume` brings it back. The user is told, since
			// the "lost" notice was held for this resume (`decide`).
			tellUser = cur
			return nil
		}
		text := fmt.Sprintf("%s lost its terminal in a machine restart and could not be resumed (%s). Resume it (`mesh resume %s`) or reassign the work.",
			cur.Name, reason, cur.Name)
		if !tell {
			// Summary-only failure news (resumeSummary tells the parent once for the pass): settle a pending ask
			// member as usual, or the round waits for a member that is never coming back.
			if ask, _, cerr := collecting(tx.Reader, cur.Id, cur.ParentId); cerr != nil {
				return cerr
			} else if ask == nil {
				return nil
			}
			member = true
		}
		// Since this boot: an exit alert told earlier in the run (the agent was resumed by hand since) does not tell this one.
		ring, err = d.alertParentTx(tx, cur, "exited", text, d.startedAt, false)
		return err
	})
	if err != nil {
		d.log.Warn("telling a lost agent's parent", "agent", id, "err", err)
		return false
	}
	d.ringMsg(ring)
	if tellUser != nil && d.push != nil {
		n := &notice.Notice{Kind: notice.Failed,
			Title: say.Say("{agent} was lost and could not be resumed", tellUser.Name), Body: notice.Brief(reason), AgentID: tellUser.Id,
			Tab: notice.TabTerminal, ForUser: true, Tag: tellUser.Id}
		if tellUser.Role == v1.AgentRole_AGENT_ROLE_ROOT {
			n.NewsOn = tellUser.RunId
		}
		d.push.announce(ctx, &v1.Event{RunId: tellUser.RunId, AgentId: tellUser.Id}, n)
	}
	return member
}
