package daemon

// Turns on the things only one agent of this host can use at a time (the `shared.things` setting: a phone, a board, a
// test account). Nobody has to remember to ask: an agent's first command that reaches a thing (its PreToolUse hook, or
// OpenCode's shared-guard) takes the turn, and another agent's command is refused with who has it, puts that agent in
// line and wakes it when its turn comes. A turn ends when the holder says so (`mesh free`), reports, stops, or has not
// used the thing for `idle_minutes`; once none of its commands runs any more the thing's `done` command does, and the
// next in line is told. Every failure here lets the command run.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/agy"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/codex"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/cursor"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/fsutil"
	"github.com/Luisotee/agent-mesh/daemon/internal/notice"
	"github.com/Luisotee/agent-mesh/daemon/internal/proc"
	"github.com/Luisotee/agent-mesh/daemon/internal/say"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/shellmatch"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

const (
	sharedEvery       = 20 * time.Second
	sharedIdleDefault = 10 * time.Minute
	// sharedOfferFor is how long a turn waits for an agent that was told it is its own, while others wait.
	sharedOfferFor = 5 * time.Minute
	// sharedBackgroundFor is how long a background command alone keeps a turn after the holder's last command.
	sharedBackgroundFor = time.Hour
	// sharedEndingFor is how long the next in line waits for the last holder's commands to end.
	sharedEndingFor = 10 * time.Minute
	sharedKeepMax   = 4 * time.Hour
	sharedPersonFor = 30 * time.Minute // a person keeps agents waiting this long: the user is told once
	sharedDoneFor   = time.Minute
	// sharedHandQuick is how long `busy` may take while a tool call waits (the hook gives up after hook.QuickTimeout).
	sharedHandQuick = 600 * time.Millisecond
	sharedHandFor   = 10 * time.Second
	// sharedHookAge is the oldest PreToolUse that takes a turn: an older one was spooled, and its command ran long ago.
	sharedHookAge = 2 * time.Second
)

// sharedRT is what the daemon keeps of the turns in memory; the turns and the lines are in the store.
type sharedRT struct {
	things atomic.Pointer[map[string]settings.SharedThing] // `shared.things` as last read
	poke   chan struct{}

	mu         sync.Mutex
	programs   string                        // what sharedPrograms last wrote for OpenCode's guard
	running    map[string][]string           // agent → the things its command in flight reaches, until its next hook
	notes      map[string]string             // agent → the line its next tool result carries
	tidying    map[string]context.CancelFunc // thing → what stops its running `done` command
	doneFailed map[string]bool               // thing → its last `done` failed, and the user was told
	byHand     map[string]bool               // thing → `busy` last said a person uses it
	person     map[string]time.Time          // thing → since when a person keeps agents waiting (zero once the user was told)
}

func newSharedRT() *sharedRT {
	return &sharedRT{poke: make(chan struct{}, 1), running: map[string][]string{}, notes: map[string]string{}, tidying: map[string]context.CancelFunc{},
		doneFailed: map[string]bool{}, byHand: map[string]bool{}, person: map[string]time.Time{}}
}

func (d *Daemon) sharedThings() map[string]settings.SharedThing {
	if m := d.rt.shared.things.Load(); m != nil {
		return *m
	}
	return nil
}

func (d *Daemon) pokeShared() {
	select {
	case d.rt.shared.poke <- struct{}{}:
	default:
	}
}

// sharedLoop reads the setting and moves the turns on, every sharedEvery and when poked.
func (d *Daemon) sharedLoop(ctx context.Context) {
	for {
		d.readShared(ctx)
		d.sharedPass(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(sharedEvery):
		case <-d.rt.shared.poke:
		}
	}
}

// readShared reads `shared.things`, and writes the programs it names where OpenCode's guard looks (share/opencode/
// shared-guard.js), so a command that names none of them costs that CLI no call. No things, no file.
func (d *Daemon) readShared(ctx context.Context) {
	v, err := d.Setting(d.store.Read(ctx), "shared.things")
	if err != nil {
		return
	}
	things := settings.ParseSharedThings(v)
	d.rt.shared.things.Store(&things)
	names := []string{}
	for _, t := range things {
		for _, c := range t.Commands {
			if f := strings.Fields(c); len(f) > 0 {
				names = append(names, shellmatch.CommandName(f[0]))
			}
		}
	}
	sort.Strings(names)
	b, _ := json.Marshal(slices.Compact(names))
	s := d.rt.shared
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.programs == string(b) {
		return
	}
	if len(names) == 0 {
		err = os.Remove(d.paths.SharedPrograms())
		if errors.Is(err, os.ErrNotExist) {
			err = nil
		}
	} else {
		err = fsutil.WriteAtomic(d.paths.SharedPrograms(), b, 0o600)
	}
	if err != nil {
		d.log.Warn("shared things: the programs file", "err", err)
		return
	}
	s.programs = string(b)
}

// ── the hooks ──

// The events OpenCode's shared-guard reports: a command about to run, and one that ran.
const (
	sharedBeforeEvent = "shared-before"
	sharedAfterEvent  = "shared-after"
)

// sharedCommand is the shell command a hook says is about to run ("" when it says none).
func sharedCommand(kind, event string, payload []byte) string {
	switch {
	case kind == opencode.Kind && event == sharedBeforeEvent:
		var p struct {
			Command string `json:"command"`
		}
		_ = json.Unmarshal(payload, &p)
		return p.Command
	case event != "PreToolUse":
		return ""
	case kind == claude.Kind || kind == codex.Kind:
		return claude.CommandOf(payload)
	case kind == agy.Kind:
		return agy.CommandOf(payload)
	case kind == cursor.Kind:
		if tool, cmd, ok := cursor.ParsePermission(event, payload); ok && tool == cursor.ToolBash {
			return cmd
		}
	}
	return ""
}

// sharedHook follows an agent's use of the shared things through its hooks. It returns why the command must not run
// ("" lets it run).
func (d *Daemon) sharedHook(ctx context.Context, a *v1.Agent, event string, payload []byte, fired time.Time) string {
	things := d.sharedThings()
	if len(things) == 0 {
		return ""
	}
	d.sharedCommandEnded(ctx, a.Id)
	if d.now().Sub(fired) > sharedHookAge {
		return ""
	}
	cmd := sharedCommand(a.Kind, event, payload)
	if cmd == "" {
		return ""
	}
	var reached []string
	for name, t := range things {
		if shellmatch.MatchCommand(cmd, t.Commands) {
			reached = append(reached, name)
		}
	}
	sort.Strings(reached)
	took := map[string]store.SharedTurn{} // what this command took, as it was before
	for _, name := range reached {
		before, _ := d.store.Read(ctx).SharedTurn(name)
		granted, text, err := d.takeShared(ctx, nil, nil, name, things[name], a, 0)
		if err != nil {
			d.log.Warn("shared thing: a turn", "thing", name, "agent", a.Name, "err", err)
			continue
		}
		if !granted {
			d.untakeShared(ctx, a.Id, took)
			return "agent-mesh: not run. " + text
		}
		if text != "" {
			took[name] = before
			s := d.rt.shared
			s.mu.Lock()
			s.notes[a.Id] = strings.TrimSpace(s.notes[a.Id] + "\n" + text)
			s.mu.Unlock()
		}
	}
	if len(reached) > 0 {
		s := d.rt.shared
		s.mu.Lock()
		s.running[a.Id] = reached
		s.mu.Unlock()
	}
	return ""
}

// untakeShared gives back the turns a command took before it was refused for another thing: it never ran.
func (d *Daemon) untakeShared(ctx context.Context, agentID string, took map[string]store.SharedTurn) {
	if len(took) == 0 {
		return
	}
	d.takeSharedNote(agentID)
	err := d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error {
		for name, before := range took {
			cur, err := tx.SharedTurn(name)
			if err != nil || cur.AgentID != agentID || cur.Phase != store.SharedHeld {
				continue
			}
			if before.AgentID == agentID && before.Phase == store.SharedEnding { // used before: `done` is still due
				err = tx.PutSharedTurn(before)
			} else {
				err = tx.DeleteSharedTurn(name)
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		d.log.Warn("shared things: giving back a turn", "err", err)
	}
	d.pokeShared()
}

// sharedCommandEnded says an agent's last command that reached a shared thing is over: another hook of it came.
func (d *Daemon) sharedCommandEnded(ctx context.Context, agentID string) {
	s := d.rt.shared
	s.mu.Lock()
	names := s.running[agentID]
	delete(s.running, agentID)
	s.mu.Unlock()
	for _, name := range names {
		d.touchShared(ctx, name, agentID)
	}
	if len(names) > 0 {
		d.pokeShared() // a turn that waited for this command to end goes on now
	}
}

// touchShared notes that the holder uses the thing now.
func (d *Daemon) touchShared(ctx context.Context, name, agentID string) {
	_ = d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error {
		t, err := tx.SharedTurn(name)
		if err != nil || t.AgentID != agentID || t.Phase != store.SharedHeld {
			return nil
		}
		t.UsedAt = tx.Now()
		return tx.PutSharedTurn(t)
	})
}

// takeSharedNote is the line an agent's tool result carries about the turn it just took.
func (d *Daemon) takeSharedNote(agentID string) string {
	s := d.rt.shared
	s.mu.Lock()
	defer s.mu.Unlock()
	note := s.notes[agentID]
	delete(s.notes, agentID)
	return note
}

// ── taking and ending a turn ──

func sharedIdle(t settings.SharedThing) time.Duration {
	if t.IdleMinutes > 0 {
		return time.Duration(t.IdleMinutes) * time.Minute
	}
	return sharedIdleDefault
}

// takeShared gives an agent the turn on a thing, or puts it in line: granted, and the text it is told ("" when it had
// the turn already). keep (0: none) holds the turn that long whether it is used or not. meta and out are the action's
// (nil for a hook).
func (d *Daemon) takeShared(ctx context.Context, meta *v1.RequestMeta, out *v1.TakeSharedResponse, name string, t settings.SharedThing, a *v1.Agent, keep time.Duration) (bool, string, error) {
	hand := false
	if _, err := d.store.Read(ctx).SharedTurn(name); errors.Is(err, store.ErrNotFound) {
		hand = d.sharedByHand(ctx, name, t, sharedHandQuick) // outside the write: it runs a program
	}
	if out == nil {
		out = &v1.TakeSharedResponse{}
	}
	waits := false // in line for a free thing: the pass gives it out now
	fn := func(tx *store.Tx) error {
		cur, err := tx.SharedTurn(name)
		free := errors.Is(err, store.ErrNotFound)
		if err != nil && !free {
			return err
		}
		line, err := d.sharedLine(tx.Reader, name)
		if err != nil {
			return err
		}
		next := slices.IndexFunc(line, func(w store.SharedWaiter) bool { return sharedCanWork(tx.Reader, w.AgentID) })
		others := next >= 0 && line[next].AgentID != a.Id // somebody who can work comes first
		now := tx.Now()
		mine := !free && cur.AgentID == a.Id && cur.Phase != store.SharedUser
		if mine && cur.Phase == store.SharedEnding && (others || d.sharedTidying(name)) {
			mine = false // it gave the turn up, and somebody waits for it
		}
		if !mine && (!free || hand || others) {
			if err := tx.AddSharedWaiter(store.SharedWaiter{Thing: name, AgentID: a.Id, Since: now}); err != nil {
				return err
			}
			if line, err = d.sharedLine(tx.Reader, name); err != nil {
				return err
			}
			place := 1 + slices.IndexFunc(line, func(w store.SharedWaiter) bool { return w.AgentID == a.Id })
			out.Granted = false
			out.Note = fmt.Sprintf("%s: %s. You are number %d in line: do other work or end your turn, you are woken when it is yours (`mesh free %s` leaves the line).",
				name, d.sharedWho(tx.Reader, cur, free, hand), place, name)
			if keep > 0 {
				out.Note += " --keep was not kept: give it again once it is yours."
			}
			waits = free && !hand
			return nil
		}
		fresh := !mine || cur.Phase != store.SharedHeld
		if !mine {
			cur = store.SharedTurn{Thing: name, AgentID: a.Id, Since: now}
		}
		cur.Phase, cur.CommandAt, cur.UsedAt, cur.EndingAt = store.SharedHeld, now, now, time.Time{}
		if keep > 0 {
			cur.KeepUntil = now.Add(keep)
		}
		if err := tx.PutSharedTurn(cur); err != nil {
			return err
		}
		out.Granted, out.Note = true, ""
		switch {
		case keep > 0:
			out.Note = fmt.Sprintf("%s is yours until %s; done sooner: `mesh free %s`.", name, cur.KeepUntil.Local().Format("15:04"), name)
		case fresh:
			out.Note = fmt.Sprintf("%s is yours; it passes on after %d min unused. Done sooner: `mesh free %s`. Longer: `mesh take %s --keep 1h`.",
				name, int(sharedIdle(t).Minutes()), name, name)
		}
		return tx.DropSharedWaiter(name, a.Id)
	}
	var err error
	if meta == nil {
		err = d.store.Write(ctx, meshdActor, "", fn)
	} else {
		_, err = d.write(ctx, meta, agentmeshv1connect.MeshServiceTakeSharedProcedure, out, fn)
	}
	if waits {
		d.pokeShared()
	}
	return out.Granted, out.Note, err
}

// sharedCanWork reports whether an agent can use a turn now; one that can't keeps its place in line.
func sharedCanWork(r store.Reader, agentID string) bool {
	a, err := r.GetAgent(agentID)
	return err == nil && !stopped(a) && a.State != v1.AgentState_AGENT_STATE_LIMITED
}

// sharedWho says who has a thing, for an agent that has to wait.
func (d *Daemon) sharedWho(r store.Reader, t store.SharedTurn, free, hand bool) string {
	switch {
	case hand:
		return "a person is using it by hand"
	case free:
		return "others wait for it"
	case t.Phase == store.SharedUser:
		return "the user has it"
	}
	who := "an agent"
	if a, err := r.GetAgent(t.AgentID); err == nil {
		who = sharedLabel(r, a)
	}
	switch t.Phase {
	case store.SharedEnding:
		return who + " is just done with it"
	case store.SharedOffered:
		return "it is the turn of " + who
	}
	return fmt.Sprintf("in use by %s since %s, last used %s ago", who, t.Since.Local().Format("15:04"), ago(d.now().Sub(t.UsedAt)))
}

func sharedLabel(r store.Reader, a *v1.Agent) string {
	if run, err := r.GetRun(a.RunId); err == nil && run.Title != "" {
		return fmt.Sprintf("%s (run %q)", a.Name, holdWhy(run.Title)) // one plain line: another run reads it
	}
	return a.Name + " (run " + a.RunId + ")"
}

// sharedLine is who waits for a thing, the next one first: the agent the user cut in on, then by `local.order` when it
// is set (the one place the user says which project comes first), then by arrival.
func (d *Daemon) sharedLine(r store.Reader, name string) ([]store.SharedWaiter, error) {
	line, err := r.SharedWaiters(name)
	if err != nil || len(line) < 2 {
		return line, err
	}
	snap := d.readOrder(r)
	if snap == nil {
		return line, nil
	}
	run := map[string]string{}
	for _, w := range line {
		if a, err := r.GetAgent(w.AgentID); err == nil {
			run[w.AgentID] = a.RunId
		}
	}
	slices.SortStableFunc(line, func(a, b store.SharedWaiter) int {
		switch {
		case a.Ahead != b.Ahead: // the store has them first already
			return 0
		case snap.below(run[b.AgentID], run[a.AgentID]):
			return -1
		case snap.below(run[a.AgentID], run[b.AgentID]):
			return 1
		}
		return 0
	})
	return line, nil
}

// sharedByHand runs a thing's `busy` command: exit 0 says a person uses it. No answer in time, or any failure, says no.
func (d *Daemon) sharedByHand(ctx context.Context, name string, t settings.SharedThing, limit time.Duration) bool {
	hand := len(t.Busy) > 0 && runSharedCommand(ctx, t.Busy, limit) == nil
	s := d.rt.shared
	s.mu.Lock()
	s.byHand[name] = hand
	s.mu.Unlock()
	return hand
}

// runSharedCommand runs one of the setting's commands with no shell, its whole process group ended at the limit.
func runSharedCommand(ctx context.Context, argv []string, limit time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) //nolint:gosec // G204: the host's own `shared.things` command (host-only setting), run with no shell
	g := proc.Isolate(cmd, false)
	defer g.Close()
	cmd.Cancel = g.Kill
	cmd.WaitDelay = time.Second // a child that keeps the pipes open (adb starts its server) does not hold us
	if err := cmd.Start(); err != nil {
		return err
	}
	g.Started()
	if err := cmd.Wait(); err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		return err
	}
	return nil
}

func (d *Daemon) sharedTidying(name string) bool {
	s := d.rt.shared
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tidying[name] != nil
}

// sharedGone reports whether an agent is stopped for good (not between two processes of its own).
func sharedGone(a *v1.Agent, err error) bool {
	return errors.Is(err, store.ErrNotFound) || err == nil && stopped(a) && a.PendingReopen == nil
}

// sharedReported reports whether an agent said `done` or `failed` after at: it is through with what it used.
func sharedReported(r store.Reader, a *v1.Agent, at time.Time) bool {
	rep, err := lastReport(r, a)
	return err == nil && rep != nil && rep.CreatedAt.AsTime().After(at) &&
		(rep.Type == v1.MessageType_MESSAGE_TYPE_DONE || rep.Type == v1.MessageType_MESSAGE_TYPE_FAILED)
}

// sharedInUse reports whether a command of the agent that reaches the thing runs now: its call in flight, or a process
// of it that matches: under its CLI, or left in the background by a shell that ended (it has the agent's environment). A
// server the command left behind (adb's) leads a session of its own, and does not count.
func (d *Daemon) sharedInUse(ctx context.Context, a *v1.Agent, name string, t settings.SharedThing) bool {
	if a == nil || stopped(a) {
		return false
	}
	s := d.rt.shared
	s.mu.Lock()
	flying := slices.Contains(s.running[a.Id], name)
	s.mu.Unlock()
	if flying && !atPrompt(a.State) {
		return true
	}
	if a.TerminalId == "" || d.rt.term == nil {
		return false
	}
	snap, ok := d.readProcs(ctx)
	pid := snap.pids[a.TerminalId]
	if !ok || pid <= 0 {
		return false
	}
	under := map[int]bool{}
	for _, id := range proc.Tree(pid, snap.table) {
		under[id] = true
	}
	return slices.ContainsFunc(snap.table, func(p proc.Info) bool {
		if p.PID == pid || !shellmatch.MatchArgv(p.Argv, t.Commands) {
			return false
		}
		if under[p.PID] {
			return true
		}
		env, err := proc.Environ(p.PID)
		return err == nil && env["AGENT_MESH_AGENT"] == a.Id && !proc.LeadsSession(p.PID)
	})
}

// ── the pass ──

// sharedPass ends the turns that are over, runs `done`, and tells the next in line.
func (d *Daemon) sharedPass(ctx context.Context) {
	r := d.store.Read(ctx)
	turns, err := r.SharedTurns()
	if err != nil {
		return
	}
	waiters, err := r.SharedWaiters("")
	if err != nil {
		return
	}
	turnOf, names := map[string]*store.SharedTurn{}, map[string]bool{}
	for i := range turns {
		turnOf[turns[i].Thing], names[turns[i].Thing] = &turns[i], true
	}
	for _, w := range waiters {
		names[w.Thing] = true
		a, err := r.GetAgent(w.AgentID)
		if sharedGone(a, err) || err == nil && sharedReported(r, a, w.Since) {
			_ = d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error { return tx.DropSharedWaiter(w.Thing, w.AgentID) })
		}
	}
	s := d.rt.shared
	s.mu.Lock()
	idle := func(name string) bool { return !names[name] } // nobody has it or waits, so nobody asks about a person
	maps.DeleteFunc(s.byHand, func(name string, _ bool) bool { return idle(name) })
	maps.DeleteFunc(s.person, func(name string, _ time.Time) bool { return idle(name) })
	s.mu.Unlock()
	things := d.sharedThings()
	for name := range names {
		if ctx.Err() != nil {
			return
		}
		if t, ok := things[name]; ok {
			d.sharedStep(ctx, name, t, turnOf[name])
		} else {
			d.dropShared(ctx, name)
		}
	}
}

// dropShared forgets a thing the setting names no more, and lets who waited go on.
func (d *Daemon) dropShared(ctx context.Context, name string) {
	d.tellShared(ctx, func(tx *store.Tx) ([]*v1.Message, error) {
		line, err := tx.SharedWaiters(name)
		if err != nil {
			return nil, err
		}
		var told []*v1.Message
		for _, w := range line {
			a, err := tx.GetAgent(w.AgentID)
			if err != nil || stopped(a) {
				continue
			}
			msg, err := tellTx(tx, a, "[mesh] "+name+" needs no turns any more: go on.")
			if err != nil {
				return nil, err
			}
			told = append(told, msg)
		}
		return told, errors.Join(tx.DropSharedWaiter(name, ""), tx.DeleteSharedTurn(name))
	})
}

func (d *Daemon) tellShared(ctx context.Context, fn func(tx *store.Tx) ([]*v1.Message, error)) {
	var told []*v1.Message
	if err := d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) (err error) { told, err = fn(tx); return err }); err != nil {
		d.log.Warn("shared things", "err", err)
		return
	}
	for _, m := range told {
		d.ringMsg(m)
	}
}

// sharedStep moves one thing on: turn is who has it (nil: nobody).
func (d *Daemon) sharedStep(ctx context.Context, name string, t settings.SharedThing, turn *store.SharedTurn) {
	if turn == nil {
		d.offerShared(ctx, name, t, nil)
		return
	}
	r, now := d.store.Read(ctx), d.now()
	line, _ := r.SharedWaiters(name)
	a, err := r.GetAgent(turn.AgentID)
	switch turn.Phase {
	case store.SharedUser:
		if !turn.KeepUntil.IsZero() && !now.Before(turn.KeepUntil) {
			d.offerShared(ctx, name, t, turn)
			return
		}
		d.sharedPersonWaits(ctx, name, len(line) > 0)
	case store.SharedOffered:
		waited := now.Sub(turn.Since)
		if sharedGone(a, err) || waited > sharedOfferFor && len(line) > 0 || waited > sharedIdle(t) {
			d.offerShared(ctx, name, t, turn)
		}
	case store.SharedHeld:
		over := sharedGone(a, err) || err == nil && sharedReported(r, a, turn.CommandAt)
		if !over && now.Sub(turn.UsedAt) > sharedIdle(t) && !now.Before(turn.KeepUntil) {
			if over = !d.sharedInUse(ctx, a, name, t) || now.Sub(turn.CommandAt) > sharedBackgroundFor && len(line) > 0; !over {
				d.touchShared(ctx, name, turn.AgentID)
			}
		}
		if over && d.endShared(ctx, turn) {
			d.settleShared(ctx, name, t, turn, len(line) > 0)
		}
	case store.SharedEnding:
		d.settleShared(ctx, name, t, turn, len(line) > 0)
	}
}

// endShared moves a held turn, as it was read, to its end; false when it changed since.
func (d *Daemon) endShared(ctx context.Context, turn *store.SharedTurn) bool {
	ended := false
	_ = d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error {
		cur, err := tx.SharedTurn(turn.Thing)
		if err != nil || cur != *turn {
			return nil
		}
		cur.Phase, cur.EndingAt, cur.KeepUntil = store.SharedEnding, tx.Now(), time.Time{}
		if err := tx.PutSharedTurn(cur); err != nil {
			return err
		}
		*turn, err = tx.SharedTurn(turn.Thing) // as stored: the next step compares it with what it reads
		ended = err == nil
		return err
	})
	return ended
}

// settleShared finishes a turn that ended: once no command of its holder reaches the thing any more, `done` runs and the
// next in line has it. One whose command goes on for sharedEndingFor while others wait passes without `done`.
func (d *Daemon) settleShared(ctx context.Context, name string, t settings.SharedThing, turn *store.SharedTurn, waiting bool) {
	if d.sharedTidying(name) {
		return
	}
	a, err := d.store.Read(ctx).GetAgent(turn.AgentID)
	inUse := err == nil && d.sharedInUse(ctx, a, name, t)
	if inUse && (!waiting || d.now().Sub(turn.EndingAt) < sharedEndingFor) {
		return
	}
	if inUse || len(t.Done) == 0 {
		d.offerShared(ctx, name, t, turn)
		return
	}
	s := d.rt.shared
	s.mu.Lock()
	doneCtx, cancel := context.WithCancel(ctx)
	s.tidying[name] = cancel
	s.mu.Unlock()
	ended := *turn
	started := d.goBG(func() {
		defer cancel()
		// The user may have taken it, or its holder gone on, since the pass read it: then it is theirs as it is.
		cur, err := d.store.Read(ctx).SharedTurn(name)
		still := err == nil && cur == ended
		if still {
			err = runSharedCommand(doneCtx, t.Done, sharedDoneFor)
		}
		s.mu.Lock()
		delete(s.tidying, name)
		cut := doneCtx.Err() != nil // the user took it, or the daemon stops
		tell := still && err != nil && !s.doneFailed[name] && !cut
		if still && !cut {
			s.doneFailed[name] = err != nil
		}
		s.mu.Unlock()
		if !still || ctx.Err() != nil {
			return
		}
		if tell {
			d.log.Warn("a shared thing's done command", "thing", name, "err", err)
			d.tellHostNotice(ctx, &notice.Notice{Kind: notice.Error, Tag: "shared:" + name,
				Title: say.Say("{thing} may not be left tidy", name),
				Body:  say.Say("The command that runs after an agent used it failed: {error}.", firstLineOf(err.Error(), 200))})
		}
		d.offerShared(ctx, name, t, &ended)
	})
	if !started {
		cancel()
		s.mu.Lock()
		delete(s.tidying, name)
		s.mu.Unlock()
	}
}

// sharedMark starts the word that a turn has come; it reaches a working agent in its turn (wantsNow).
const sharedMark = "[mesh shared] "

// sharedUnheard reports whether an agent has not yet read that the thing is its own.
func sharedUnheard(r store.Reader, agentID, name string) bool {
	msgs, err := r.Inbox(agentID, false)
	return err == nil && slices.ContainsFunc(msgs, func(m *v1.Message) bool {
		return m.From.GetId() == meshActor.Id && strings.HasPrefix(m.Body, sharedMark+name+" is yours now")
	})
}

// offerShared ends the turn as it was read (nil: nobody has it) and gives the thing to the next in line that can work.
func (d *Daemon) offerShared(ctx context.Context, name string, t settings.SharedThing, turn *store.SharedTurn) {
	line, err := d.sharedLine(d.store.Read(ctx), name)
	if err != nil {
		return
	}
	hand := len(line) > 0 && d.sharedByHand(ctx, name, t, sharedHandFor)
	d.sharedPersonWaits(ctx, name, hand)
	d.tellShared(ctx, func(tx *store.Tx) ([]*v1.Message, error) {
		cur, err := tx.SharedTurn(name)
		switch {
		case errors.Is(err, store.ErrNotFound):
			if turn != nil {
				return nil, nil
			}
		case err != nil:
			return nil, err
		case turn == nil || cur != *turn:
			return nil, nil // it changed hands since the pass read it
		}
		if err := tx.DeleteSharedTurn(name); err != nil {
			return nil, err
		}
		lapsed := "" // offered while it was in the middle of something, so it never heard: back in line, after the others
		if turn != nil && turn.Phase == store.SharedOffered && sharedCanWork(tx.Reader, turn.AgentID) && sharedUnheard(tx.Reader, turn.AgentID, name) {
			lapsed = turn.AgentID
			if err := tx.AddSharedWaiter(store.SharedWaiter{Thing: name, AgentID: lapsed, Since: tx.Now()}); err != nil {
				return nil, err
			}
		}
		if hand {
			return nil, nil
		}
		if line, err = d.sharedLine(tx.Reader, name); err != nil {
			return nil, err
		}
		for _, w := range line {
			if w.AgentID == lapsed || !sharedCanWork(tx.Reader, w.AgentID) {
				continue // it keeps its place
			}
			a, err := tx.GetAgent(w.AgentID)
			if err != nil {
				return nil, err
			}
			if err := errors.Join(tx.DropSharedWaiter(name, a.Id),
				tx.PutSharedTurn(store.SharedTurn{Thing: name, AgentID: a.Id, Phase: store.SharedOffered, Since: tx.Now()})); err != nil {
				return nil, err
			}
			if sharedUnheard(tx.Reader, a.Id, name) {
				return nil, nil // the last word about it still waits in its inbox
			}
			msg, err := tellTx(tx, a, fmt.Sprintf(sharedMark+"%s is yours now: go on. Unused for %d min, it goes to the next in line.", name, int(sharedOfferFor.Minutes())))
			return []*v1.Message{msg}, err
		}
		return nil, nil
	})
}

// sharedPersonWaits tells the user once when a person has kept agents waiting for a thing for sharedPersonFor.
func (d *Daemon) sharedPersonWaits(ctx context.Context, name string, waiting bool) {
	s := d.rt.shared
	s.mu.Lock()
	since, known := s.person[name]
	tell := waiting && known && !since.IsZero() && d.now().Sub(since) >= sharedPersonFor
	switch {
	case !waiting:
		delete(s.person, name)
	case tell:
		s.person[name] = time.Time{}
	case !known:
		s.person[name] = d.now()
	}
	s.mu.Unlock()
	if tell {
		d.tellHostNotice(ctx, &notice.Notice{Kind: notice.Notify, Tag: "shared:" + name,
			Title: say.Say("Agents wait for {thing}", name),
			Body:  say.Say("They wait because you are using it. When you are done, run {command}.", "`mesh free "+name+"`")})
	}
}

// ── the actions ──

func (d *Daemon) sharedThing(ctx context.Context, name string) (string, settings.SharedThing, error) {
	d.readShared(ctx)
	things := d.sharedThings()
	name = strings.TrimSpace(name)
	if t, ok := things[name]; ok {
		return name, t, nil
	}
	if len(things) == 0 {
		return "", settings.SharedThing{}, invalid("nothing is shared on this host (`shared.things` is empty)")
	}
	names := make([]string, 0, len(things))
	for n := range things {
		names = append(names, n)
	}
	sort.Strings(names)
	return "", settings.SharedThing{}, invalid("%q is not in `shared.things` (%s)", name, strings.Join(names, ", "))
}

// ListShared is `mesh shared`.
func (d *Daemon) ListShared(ctx context.Context, _ *connect.Request[v1.ListSharedRequest]) (*connect.Response[v1.ListSharedResponse], error) {
	d.readShared(ctx)
	r := d.store.Read(ctx)
	out := &v1.ListSharedResponse{}
	at := func(t time.Time) *timestamppb.Timestamp {
		if t.IsZero() {
			return nil
		}
		return timestamppb.New(t)
	}
	for name, t := range d.sharedThings() {
		p := &v1.SharedThing{Name: name, About: t.About, Commands: t.Commands, Phase: v1.SharedPhase_SHARED_PHASE_FREE}
		turn, err := r.SharedTurn(name)
		switch {
		case err == nil:
			p.Phase = map[string]v1.SharedPhase{store.SharedOffered: v1.SharedPhase_SHARED_PHASE_OFFERED, store.SharedHeld: v1.SharedPhase_SHARED_PHASE_HELD,
				store.SharedEnding: v1.SharedPhase_SHARED_PHASE_ENDING, store.SharedUser: v1.SharedPhase_SHARED_PHASE_USER}[turn.Phase]
			p.AgentId, p.Since, p.UsedAt, p.KeepUntil = turn.AgentID, at(turn.Since), at(turn.UsedAt), at(turn.KeepUntil)
			if a, err := r.GetAgent(turn.AgentID); err == nil {
				p.AgentName, p.RunId = a.Name, a.RunId
			}
		case errors.Is(err, store.ErrNotFound):
			d.rt.shared.mu.Lock()
			p.InUseByHand = d.rt.shared.byHand[name]
			d.rt.shared.mu.Unlock()
		default:
			return nil, err
		}
		line, err := d.sharedLine(r, name)
		if err != nil {
			return nil, err
		}
		for _, w := range line {
			sw := &v1.SharedWaiter{AgentId: w.AgentID, Since: at(w.Since)}
			if a, err := r.GetAgent(w.AgentID); err == nil {
				sw.AgentName, sw.RunId = a.Name, a.RunId
			}
			p.Waiters = append(p.Waiters, sw)
		}
		out.Things = append(out.Things, p)
	}
	sort.Slice(out.Things, func(i, j int) bool { return out.Things[i].Name < out.Things[j].Name })
	return connect.NewResponse(out), nil
}

// TakeShared is `mesh take`: an agent's turn by hand, or the user's, who has the thing at once.
func (d *Daemon) TakeShared(ctx context.Context, req *connect.Request[v1.TakeSharedRequest]) (*connect.Response[v1.TakeSharedResponse], error) {
	m, actor := req.Msg, auth.ActorFrom(ctx)
	if actor == nil {
		return nil, connect.NewError(connect.CodeUnauthenticated, errors.New("no actor"))
	}
	name, t, err := d.sharedThing(ctx, m.Thing)
	if err != nil {
		return nil, err
	}
	var keep time.Duration
	if k := strings.TrimSpace(m.Keep); k != "" {
		if keep, err = time.ParseDuration(k); err != nil || keep <= 0 {
			return nil, invalid("--keep %q: a duration such as 30m or 2h", k)
		}
	}
	out := &v1.TakeSharedResponse{}
	if IsAgent(actor.Class) {
		if keep > sharedKeepMax {
			return nil, invalid("--keep: at most %d hours", int(sharedKeepMax.Hours()))
		}
		a, err := d.store.Read(ctx).GetAgent(actor.Id)
		if err != nil {
			return nil, err
		}
		if _, _, err := d.takeShared(ctx, m.Meta, out, name, t, a, keep); err != nil {
			return nil, err
		}
		if out.Granted && out.Note == "" {
			out.Note = name + " is yours already."
		}
		return connect.NewResponse(out), nil
	}
	_, err = d.write(ctx, m.Meta, agentmeshv1connect.MeshServiceTakeSharedProcedure, out, func(tx *store.Tx) error {
		cur, err := tx.SharedTurn(name)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		now := tx.Now()
		out.Granted, out.Note = true, name+" is yours: agents wait until `mesh free "+name+"`"
		if cur.AgentID != "" && (cur.Phase == store.SharedHeld || cur.Phase == store.SharedOffered) {
			if err := tx.AddSharedWaiter(store.SharedWaiter{Thing: name, AgentID: cur.AgentID, Since: now, Ahead: true}); err != nil {
				return err
			}
			if a, err := tx.GetAgent(cur.AgentID); err == nil {
				out.Note += "; " + sharedLabel(tx.Reader, a) + " had it and goes on first after you (a command it is running now is not stopped)"
			}
		}
		next := store.SharedTurn{Thing: name, Phase: store.SharedUser, Since: now, UsedAt: now}
		if keep > 0 {
			next.KeepUntil = now.Add(keep)
			out.Note += ", or until " + next.KeepUntil.Local().Format("15:04")
		}
		return tx.PutSharedTurn(next)
	})
	if err != nil {
		return nil, err
	}
	d.rt.shared.mu.Lock()
	if stop := d.rt.shared.tidying[name]; stop != nil {
		stop() // `done` must not go on under the user's hands
	}
	d.rt.shared.mu.Unlock()
	return connect.NewResponse(out), nil
}

// FreeShared is `mesh free`: the end of a turn (the holder's, its run's lead's or the user's word), or of a wait.
func (d *Daemon) FreeShared(ctx context.Context, req *connect.Request[v1.FreeSharedRequest]) (*connect.Response[v1.FreeSharedResponse], error) {
	m, actor := req.Msg, auth.ActorFrom(ctx)
	if actor == nil {
		return nil, connect.NewError(connect.CodeUnauthenticated, errors.New("no actor"))
	}
	name, _, err := d.sharedThing(ctx, m.Thing)
	if err != nil {
		return nil, err
	}
	agent := IsAgent(actor.Class)
	out := &v1.FreeSharedResponse{}
	_, err = d.write(ctx, m.Meta, agentmeshv1connect.MeshServiceFreeSharedProcedure, out, func(tx *store.Tx) error {
		cur, err := tx.SharedTurn(name)
		free := errors.Is(err, store.ErrNotFound)
		if err != nil && !free {
			return err
		}
		if agent && cur.AgentID != actor.Id {
			line, err := tx.SharedWaiters(name)
			if err != nil {
				return err
			}
			if slices.ContainsFunc(line, func(w store.SharedWaiter) bool { return w.AgentID == actor.Id }) {
				out.Note = "you left the line for " + name
				return tx.DropSharedWaiter(name, actor.Id)
			}
		}
		if free {
			out.Note = name + " is free already"
			return nil
		}
		if cur.Phase == store.SharedUser {
			if agent {
				return denied("the user has %s: only they end it", name)
			}
			cur.KeepUntil = tx.Now() // over: the pass gives it to the next in line
			out.Note = name + " is free for the agents again"
			return tx.PutSharedTurn(cur)
		}
		if agent && cur.AgentID != actor.Id {
			holder, err := tx.GetAgent(cur.AgentID)
			if err != nil {
				return err
			}
			if lead, err := d.runRoot(tx.Reader, holder.RunId); err != nil || lead.Id != actor.Id {
				return denied("%s is %s's: it, its lead or the user ends the turn", name, sharedLabel(tx.Reader, holder))
			}
		}
		out.Note = "the turn on " + name + " is over"
		if cur.Phase == store.SharedEnding {
			return nil
		}
		cur.Phase, cur.EndingAt, cur.KeepUntil = store.SharedEnding, tx.Now(), time.Time{}
		return tx.PutSharedTurn(cur)
	})
	if err != nil {
		return nil, err
	}
	d.pokeShared()
	return connect.NewResponse(out), nil
}

// sharedLines is a lead's brief on the shared things in use (none when none is).
func (d *Daemon) sharedLines(r store.Reader) []string {
	turns, err := r.SharedTurns()
	if err != nil || len(turns) == 0 {
		return nil
	}
	parts := make([]string, 0, len(turns))
	for _, t := range turns {
		parts = append(parts, t.Thing+": "+d.sharedWho(r, t, false, false))
	}
	return []string{"shared things in use (`mesh shared`): " + strings.Join(parts, "; ")}
}
