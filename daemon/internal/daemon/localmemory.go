package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/fsutil"
	"github.com/Luisotee/agent-mesh/daemon/internal/notice"
	"github.com/Luisotee/agent-mesh/daemon/internal/say"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
)

// Memory for local models (README, "Local models"). When a model does not load for lack of GPU memory on this host, the
// daemon makes room: agent-mesh's own things and what the person answered Always for are closed by itself, anything else
// is asked about while somebody is at a computer, and nothing is closed when it would not be enough. When a game runs, the
// local model is turned off after a warning. The desktop app on this computer is the hands (SyncLocalMemory): it lists
// what holds memory and carries out orders; what it can close and how is written in the app, never sent by anyone.
//
// The names of what a person runs are private: they stay in memory and in local-memory.json, reach only device calls,
// and never go into a log, a stored notice or anything an agent reads.

const (
	memoryAskFor    = 5 * time.Minute  // how long the question about room waits
	memoryAskAgain  = 4 * time.Hour    // the least time between two questions about one engine
	memoryWaitMost  = 30 * time.Minute // "Wait for it": how long room is watched for, its GPU's turn held meanwhile
	memoryAppLease  = 45 * time.Second // a desktop app is here this long after its last call
	memoryListFresh = 30 * time.Second
	memoryListWait  = 20 * time.Second // how long a list asked for is waited for
	memoryOrderWait = 30 * time.Second // how long an order's result is waited for
	memorySettle    = 2 * time.Second  // after a close, before the GPU is read again
	memoryLook      = 5 * time.Second
	// memorySelfReopen: a program seen running again this soon after it was closed started itself.
	memorySelfReopen = 30 * time.Second
	gameWarnFor      = time.Minute
	gameAfter        = 5 * time.Minute // how long after a game ends the model stays off
)

// memoryProgram is what is kept of a program or switch the person answered for, or that agent-mesh closed.
type memoryProgram struct {
	Name        string          `json:"name"`
	Instruction string          `json:"instruction,omitempty"`
	Answer      v1.MemoryAnswer `json:"answer,omitempty"`
	// ReturnedMiB is the GPU memory closing it really gave back the last time.
	ReturnedMiB int64 `json:"returned_mib,omitempty"`
	// ClosedAt is set while agent-mesh has it closed: written before the order, so a restart puts it back.
	ClosedAt time.Time `json:"closed_at,omitzero"`
}

type memoryFile struct {
	Programs map[string]*memoryProgram `json:"programs"`
	// Games the model is never turned off for.
	Games []string `json:"games,omitempty"`
}

type memoryRT struct {
	mu     sync.Mutex
	loaded bool
	saved  memoryFile

	appAt    time.Time // the desktop app's last call
	holders  []*v1.MemoryHolder
	listedAt time.Time
	want     bool // a fresh list is asked for
	orders   []*v1.MemoryOrder
	// reopening are the keys whose reopen order the app has and has not answered.
	reopening []string
	results   map[string]bool // by key
	changed   chan struct{}   // closed and replaced at each report, result and choice

	prompt *v1.MemoryPrompt
	choice v1.MemoryChoice
	asked  map[string]time.Time // engine → when the person was last asked about it

	game      string // the game running now ("" none)
	gameKept  bool   // the person kept the model on until it closes
	gameOff   bool   // the local engines are off for it
	gameEnded time.Time
	gameTimer *time.Timer
}

func (d *Daemon) memoryPath() string { return filepath.Join(d.cfg.StateDir, "local-memory.json") }

// memory locks the state, read from disk at first use; the caller unlocks.
func (d *Daemon) memory() *memoryRT {
	m := &d.rt.memory
	m.mu.Lock()
	if !m.loaded {
		m.loaded = true
		if b, err := os.ReadFile(d.memoryPath()); err == nil {
			_ = json.Unmarshal(b, &m.saved) // a file that does not parse is an empty one: everything is asked again
		}
		if m.saved.Programs == nil {
			m.saved.Programs = map[string]*memoryProgram{}
		}
		m.results, m.asked, m.changed = map[string]bool{}, map[string]time.Time{}, make(chan struct{})
	}
	return m
}

func (d *Daemon) saveMemoryLocked(m *memoryRT) {
	b, err := json.Marshal(m.saved)
	if err == nil {
		err = fsutil.WriteAtomic(d.memoryPath(), b, 0o600)
	}
	if err != nil {
		d.log.Warn("saving what was answered about memory", "err", err)
	}
}

func (m *memoryRT) wake() {
	close(m.changed)
	m.changed = make(chan struct{})
}

func (m *memoryRT) appHere(now time.Time) bool { return now.Sub(m.appAt) < memoryAppLease }

func (m *memoryRT) program(key, name, instruction string) *memoryProgram {
	p := m.saved.Programs[key]
	if p == nil {
		p = &memoryProgram{}
		m.saved.Programs[key] = p
	}
	p.Name, p.Instruction = cmp.Or(name, p.Name), cmp.Or(instruction, p.Instruction)
	return p
}

// holder fills in what the daemon knows of a listed holder.
func (m *memoryRT) holder(h *v1.MemoryHolder) *v1.MemoryHolder {
	c, _ := proto.Clone(h).(*v1.MemoryHolder)
	c.Answer = v1.MemoryAnswer_MEMORY_ANSWER_ASK
	if p := m.saved.Programs[c.Key]; p != nil {
		if p.Answer != v1.MemoryAnswer_MEMORY_ANSWER_UNSPECIFIED {
			c.Answer = p.Answer
		}
		c.Closed, c.ReturnedMib = !p.ClosedAt.IsZero(), p.ReturnedMiB
	}
	return c
}

// memorySize is what closing a holder is expected to give back of the GPU; unknown for a switch never measured.
func memorySize(h *v1.MemoryHolder) (mib int64, unknown bool) {
	switch {
	case h.ReturnedMib > 0:
		return h.ReturnedMib, false
	case h.GpuMib > 0:
		return h.GpuMib, false
	}
	return 0, h.Instruction != ""
}

// memoryChoose splits what could be closed into what goes by itself and what is asked about, biggest first. `off` are
// the built-in instructions the maintainers' list switched off.
func memoryChoose(list []*v1.MemoryHolder, off []string) (auto, ask []*v1.MemoryHolder) {
	for _, h := range list {
		if h.Closed || h.Answer == v1.MemoryAnswer_MEMORY_ANSWER_NEVER || h.Instruction != "" && slices.Contains(off, h.Instruction) {
			continue
		}
		if mib, unknown := memorySize(h); mib == 0 && !unknown {
			continue
		}
		switch {
		case h.Class == v1.MemoryClass_MEMORY_CLASS_OWN:
			auto = append(auto, h)
		case h.Class != v1.MemoryClass_MEMORY_CLASS_PROGRAM:
		case h.Answer == v1.MemoryAnswer_MEMORY_ANSWER_ALWAYS && !h.Window && !h.Sound:
			auto = append(auto, h)
		default:
			ask = append(ask, h)
		}
	}
	bySize := func(a, b *v1.MemoryHolder) int {
		x, _ := memorySize(a)
		y, _ := memorySize(b)
		return cmp.Compare(y, x)
	}
	slices.SortStableFunc(auto, bySize)
	slices.SortStableFunc(ask, bySize)
	return auto, ask
}

func memoryTotal(list []*v1.MemoryHolder) (mib int64, unknown bool) {
	for _, h := range list {
		n, u := memorySize(h)
		mib, unknown = mib+n, unknown || u
	}
	return mib, unknown
}

// memoryList is what holds memory now, asked of the desktop app when the last list is old; nil when no app is here or it
// did not answer in time.
func (d *Daemon) memoryList(ctx context.Context, wait time.Duration) []*v1.MemoryHolder {
	m := d.memory()
	end := time.After(wait)
	for {
		now := d.now()
		if !m.appHere(now) || now.Sub(m.listedAt) < memoryListFresh {
			break
		}
		m.want = true
		ch := m.changed
		m.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			end = nil
		case <-end:
			end = nil
		}
		m.mu.Lock()
		if end == nil {
			break
		}
	}
	defer m.mu.Unlock()
	if !m.appHere(d.now()) || d.now().Sub(m.listedAt) >= memoryListFresh {
		return nil
	}
	out := make([]*v1.MemoryHolder, 0, len(m.holders))
	for _, h := range m.holders {
		out = append(out, m.holder(h))
	}
	return out
}

func (d *Daemon) freeGPUNow(ctx context.Context) int64 { return freeGPUMiB(readHostGPUs(ctx)) }

// memoryOrder has the app close or reopen one thing and waits for its word. `unknown`: the app took the order and has not
// said what came of it.
func (d *Daemon) memoryOrder(ctx context.Context, o *v1.MemoryOrder) (done, unknown bool) {
	m := d.memory()
	delete(m.results, o.Key)
	m.orders = append(m.orders, o)
	end := time.After(memoryOrderWait)
	for {
		if done, ok := m.results[o.Key]; ok {
			m.mu.Unlock()
			return done, false
		}
		ch := m.changed
		m.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			end = nil
		case <-end:
			end = nil
		}
		m.mu.Lock()
		if end == nil {
			n := len(m.orders)
			m.orders = slices.DeleteFunc(m.orders, func(q *v1.MemoryOrder) bool { return q == o })
			unknown = n == len(m.orders)
			m.mu.Unlock()
			return false, unknown
		}
	}
}

// memoryClose closes one holder, noted on disk before the order so a restart puts it back, and measures what it gave.
func (d *Daemon) memoryClose(ctx context.Context, h *v1.MemoryHolder) bool {
	before := d.freeGPUNow(ctx)
	m := d.memory()
	m.program(h.Key, h.Name, h.Instruction).ClosedAt = d.now()
	d.saveMemoryLocked(m)
	m.mu.Unlock()
	if done, unknown := d.memoryOrder(ctx, &v1.MemoryOrder{Key: h.Key, Instruction: h.Instruction}); !done {
		if unknown {
			return false // it may be closed: kept as closed, and the next list says whether it still runs
		}
		m = d.memory()
		m.program(h.Key, "", "").ClosedAt = time.Time{}
		d.saveMemoryLocked(m)
		m.mu.Unlock()
		return false
	}
	d.memorySwitchedOff(ctx, h.Instruction)
	select {
	case <-ctx.Done():
		return true
	case <-time.After(memorySettle):
	}
	if got := d.freeGPUNow(ctx) - before; got > 0 {
		m = d.memory()
		m.program(h.Key, "", "").ReturnedMiB = got
		d.saveMemoryLocked(m)
		m.mu.Unlock()
	}
	return true
}

// memorySwitches are the built-in switches by instruction id, under the names agent-mesh itself gives them.
var memorySwitches = map[string]string{"nvidia-instant-replay": "NVIDIA Instant Replay"}

// memorySwitchedOff tells the user that a switch of theirs was turned off. A program that was closed is never named.
func (d *Daemon) memorySwitchedOff(ctx context.Context, instruction string) {
	if name := memorySwitches[instruction]; name != "" {
		d.tellHostNotice(ctx, &notice.Notice{Kind: notice.Notify, Tag: "memory", Title: say.Say("{name} was turned off", name),
			Body: say.Say("agent-mesh needed the graphics memory for a local model. It comes back when the model stops.")})
	}
}

// closeUntil closes holders, one at a time, until `target` MiB of GPU memory is free.
func (d *Daemon) closeUntil(ctx context.Context, list []*v1.MemoryHolder, target int64) (n int, enough bool) {
	for _, h := range list {
		if d.freeGPUNow(ctx) >= target {
			return n, true
		}
		if d.memoryClose(ctx, h) {
			n++
		}
	}
	return n, d.freeGPUNow(ctx) >= target
}

// stopIdleEngines stops the other engines of this host that nobody uses and that meshd started: agent-mesh's own things.
func (d *Daemon) stopIdleEngines(ctx context.Context, but string) {
	r := d.store.Read(ctx)
	for _, v := range d.localViews() {
		if v.name != but && v.resident() && v.startedByMesh && !v.reserved && v.spec.OnHost() && len(v.spec.Stop) > 0 && len(d.localActiveUsers(r, v, "")) == 0 {
			if err := d.stopEngineSync(ctx, v.name, "making room for "+but); err != nil {
				d.log.Warn("stopping an idle local engine to make room", "engine", v.name, "err", err)
			}
		}
	}
}

// playing says whether a game runs that the model gives way to.
func (d *Daemon) playing() bool {
	m := d.memory()
	defer m.mu.Unlock()
	return m.game != "" && !m.gameKept && !slices.Contains(m.saved.Games, m.game)
}

// makeRoom tries to free the GPU memory a load was short of; true when the load is worth another try. It runs while the
// engine counts as starting, so the work waiting for it waits here too.
func (d *Daemon) makeRoom(ctx context.Context, engine string, le *loadErr) bool {
	v, ok := d.engineView(engine)
	if !ok || !v.spec.OnHost() || !shortOfGPU(le.why) || le.freeMiB <= 0 || d.playing() {
		return false
	}
	short := shortBy(le.why)
	target := le.freeMiB + short
	d.stopIdleEngines(ctx, engine)
	if d.freeGPUNow(ctx) >= target {
		return true
	}
	auto, ask := memoryChoose(d.memoryList(ctx, memoryListWait), d.memoryOff())
	free := d.freeGPUNow(ctx)
	got, unknown := memoryTotal(auto)
	if free+got >= target || unknown {
		n, enough := d.closeUntil(ctx, auto, target)
		if enough {
			d.memoryClosedNotice(ctx, v, n)
			return true
		}
		free = d.freeGPUNow(ctx)
		got = 0
		auto = nil
	}
	// Only what somebody answers for could be enough, and only if they are there to answer.
	i := slices.IndexFunc(ask, func(h *v1.MemoryHolder) bool {
		n, u := memorySize(h)
		return u || free+got+n >= target
	})
	if i < 0 {
		return false // closing would not be enough: nothing is closed
	}
	for j := len(ask) - 1; j > i; j-- { // the smallest that is enough
		if n, _ := memorySize(ask[j]); free+got+n >= target {
			i = j
			break
		}
	}
	return d.askRoom(ctx, v, short, target, auto, ask[i])
}

func (d *Daemon) memoryModel(v localView) string {
	if len(v.models) == 0 {
		return v.name
	}
	return slices.Min(slices.Collect(maps.Keys(v.models)))
}

func (d *Daemon) somebodyHere() bool {
	if d.push == nil {
		return false
	}
	d.push.holdMu.Lock()
	defer d.push.holdMu.Unlock()
	return d.push.elsewhere("")
}

func (d *Daemon) askRoom(ctx context.Context, v localView, short, target int64, auto []*v1.MemoryHolder, offer *v1.MemoryHolder) bool {
	if !d.somebodyHere() {
		return false
	}
	now := d.now()
	m := d.memory()
	if m.prompt != nil || now.Sub(m.asked[v.name]) < memoryAskAgain {
		m.mu.Unlock()
		return false
	}
	m.asked[v.name] = now
	model := d.memoryModel(v)
	p := &v1.MemoryPrompt{Id: strconv.FormatInt(now.UnixNano(), 36), Kind: v1.MemoryPromptKind_MEMORY_PROMPT_KIND_ROOM, Engine: v.name, Model: model,
		ShortMib: short, HolderKey: offer.Key, HolderName: offer.Name, Deadline: timestamppb.New(now.Add(memoryAskFor))}
	m.prompt, m.choice = p, v1.MemoryChoice_MEMORY_CHOICE_UNSPECIFIED
	m.wake()
	m.mu.Unlock()
	defer d.endPrompt(p.Id)
	d.tellHostNotice(ctx, &notice.Notice{Kind: notice.Memory, Tag: "memory", Title: say.Say("{model} needs {mib} MB more", model, short),
		Body: say.Say("Open agent-mesh to choose what to close. Otherwise the work waiting for it goes on without it in 5 minutes.")})

	end := time.After(memoryAskFor)
	look := time.NewTicker(memoryLook)
	defer look.Stop()
	for {
		m = d.memory()
		replaced, choice, ch := m.prompt.GetId() != p.Id, m.choice, m.changed
		m.choice = v1.MemoryChoice_MEMORY_CHOICE_UNSPECIFIED
		m.mu.Unlock()
		if replaced {
			return false // a game started: its warning is up instead
		}
		switch choice {
		case v1.MemoryChoice_MEMORY_CHOICE_CLOSE:
			n, enough := d.closeUntil(ctx, append(slices.Clone(auto), offer), target)
			if enough {
				d.memoryClosedNotice(ctx, v, n)
			}
			return enough
		case v1.MemoryChoice_MEMORY_CHOICE_MOVE:
			return false
		case v1.MemoryChoice_MEMORY_CHOICE_WAIT:
			end = time.After(memoryWaitMost)
			m = d.memory()
			p.Deadline = nil
			m.mu.Unlock()
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return false
		case <-end:
			return false
		case <-look.C:
			if d.engineOff(v.name) {
				return false
			}
			if d.freeGPUNow(ctx) >= target {
				return true // the person closed something themselves
			}
		}
	}
}

func (d *Daemon) endPrompt(id string) {
	m := d.memory()
	defer m.mu.Unlock()
	if m.prompt != nil && m.prompt.Id == id {
		m.prompt = nil
		m.wake()
	}
}

// memoryQuiet records a notice that only the Activity list shows.
func (d *Daemon) memoryQuiet(ctx context.Context, title, body string) {
	if _, err := d.record(ctx, "", &notice.Notice{Kind: notice.Finished, Tab: notice.TabOverview, Tag: "memory", Title: title, Body: body}); err != nil && ctx.Err() == nil {
		d.log.Warn("notice: storing", "err", err)
	}
}

func (d *Daemon) memoryClosedNotice(ctx context.Context, v localView, n int) {
	d.log.Info("made room for a local model", "engine", v.name, "closed", n)
	if n > 0 {
		d.memoryQuiet(ctx, say.Say("Made room for {model}", d.memoryModel(v)),
			say.Say("agent-mesh closed something on this computer to load it. It comes back when the model stops."))
	}
}

// memoryOff are the built-in instructions the maintainers' signed list switched off, by id.
func (d *Daemon) memoryOff() []string {
	d.feedMu.RLock()
	defer d.feedMu.RUnlock()
	if d.feedFollow && d.feedSerial > settings.EmbeddedSerial() {
		return d.feedMemoryOff
	}
	return settings.EmbeddedMemoryOff()
}

// memoryPass runs with the engines' probe: it ends a game whose app went away, and puts back what was closed once no
// model of this host is loaded or loading.
func (d *Daemon) memoryPass(ctx context.Context) {
	views := d.localViews()
	busy := slices.ContainsFunc(views, func(v localView) bool { return v.spec.OnHost() && (v.waking || v.stopping || v.resident()) })
	now := d.now()
	m := d.memory()
	app := m.appHere(now)
	var back []*v1.MemoryOrder
	if !busy && m.prompt == nil && app {
		for key, p := range m.saved.Programs {
			queued := slices.Contains(m.reopening, key) || slices.ContainsFunc(m.orders, func(o *v1.MemoryOrder) bool { return o.Key == key && o.Reopen })
			if !p.ClosedAt.IsZero() && !queued {
				back = append(back, &v1.MemoryOrder{Key: key, Reopen: true, Instruction: p.Instruction})
			}
		}
	}
	m.orders = append(m.orders, back...)
	if !app {
		m.reopening = nil // its app went: asked again once one is back
	}
	gone := m.game != "" && !app
	m.mu.Unlock()
	if gone {
		d.noteGame(ctx, "")
	}
}

// memoryGame is the line that keeps this host's engines off for a game; "" when none does.
func (d *Daemon) memoryGame() string {
	m := d.memory()
	defer m.mu.Unlock()
	if m.gameOff {
		return "a game is running on this computer (or ended less than 5 minutes ago)"
	}
	return ""
}

// noteGame takes the desktop app's word on the game in front, "" for none.
func (d *Daemon) noteGame(ctx context.Context, game string) {
	// The model the warning is about: one loaded or loading that can be stopped.
	model := ""
	for _, v := range d.localViews() {
		if v.spec.OnHost() && len(v.spec.Stop) > 0 && (v.waking || v.resident()) {
			model = d.memoryModel(v)
			break
		}
	}
	now := d.now()
	m := d.memory()
	asking := m.prompt.GetKind() == v1.MemoryPromptKind_MEMORY_PROMPT_KIND_GAME
	changed, warn, ended := false, "", false
	switch {
	case game != "":
		if game != m.game && !m.gameOff {
			m.gameKept = false
		}
		m.game, m.gameEnded = game, time.Time{}
		switch {
		case m.gameOff || m.gameKept || asking || slices.Contains(m.saved.Games, game):
		case model == "":
			m.gameOff, changed = true, true // nothing to warn about: it is just not started while the game runs
		default: // a question about room gives way to it
			warn = strconv.FormatInt(now.UnixNano(), 36)
			m.prompt = &v1.MemoryPrompt{Id: warn, Kind: v1.MemoryPromptKind_MEMORY_PROMPT_KIND_GAME, Game: game, Model: model, Deadline: timestamppb.New(now.Add(gameWarnFor))}
			m.gameTimer = time.AfterFunc(gameWarnFor, func() { d.gameDue(warn) })
			m.wake()
		}
	case m.game != "":
		if asking {
			m.prompt = nil
			m.gameTimer.Stop()
			m.wake()
		}
		if m.gameOff && m.gameEnded.IsZero() {
			m.gameEnded = now
		}
		if !m.gameOff || now.Sub(m.gameEnded) >= gameAfter {
			changed, ended = m.gameOff, true
			m.game, m.gameKept, m.gameOff = "", false, false
		}
	}
	m.mu.Unlock()
	if changed {
		if ended {
			d.log.Info("the game ended: the local models may run again")
		}
		d.pokeLocal()
	}
	if warn != "" {
		d.tellHostNotice(ctx, &notice.Notice{Kind: notice.Game, Tag: "memory", Title: say.Say("A game started"),
			Body: say.Say("{model} is turned off in 1 minute to free the graphics card.", model)})
	}
}

// gameDue turns the local engines off when the warning's minute passed unanswered.
func (d *Daemon) gameDue(id string) {
	m := d.memory()
	if m.prompt.GetId() != id {
		m.mu.Unlock()
		return
	}
	m.prompt, m.gameOff = nil, true
	m.wake()
	m.mu.Unlock()
	d.log.Info("turning the local models off for a game")
	d.pokeLocal()
	d.goBG(func() {
		ctx, cancel := d.stopCtx()
		defer cancel()
		d.memoryQuiet(ctx, say.Say("The local model is off while you play"), say.Say("It can start again 5 minutes after you finish."))
	})
}

// SyncLocalMemory is the desktop app's call: its game, its list when asked for, and what came of its orders.
func (d *Daemon) SyncLocalMemory(ctx context.Context, req *connect.Request[v1.SyncLocalMemoryRequest]) (*connect.Response[v1.SyncLocalMemoryResponse], error) {
	msg := req.Msg
	now := d.now()
	m := d.memory()
	m.appAt = now
	reopenedItself := false
	if msg.Listed {
		m.holders, m.listedAt, m.want = msg.Holders, now, false
		// What was closed and runs again stays running: the person's doing, or, right away, the program's own.
		for _, h := range msg.Holders {
			p := m.saved.Programs[h.Key]
			if p == nil || p.ClosedAt.IsZero() || slices.Contains(m.reopening, h.Key) || slices.ContainsFunc(m.orders, func(o *v1.MemoryOrder) bool { return o.Key == h.Key }) {
				continue
			}
			if now.Sub(p.ClosedAt) < memorySelfReopen {
				p.Answer, reopenedItself = v1.MemoryAnswer_MEMORY_ANSWER_ASK, true
			}
			p.ClosedAt = time.Time{}
			d.saveMemoryLocked(m)
		}
	}
	for _, res := range msg.Results {
		m.results[res.Key] = res.Done
		// A program's reopen is over either way: one that failed (it moved) would fail again. A switch that did not take
		// (a locked screen) is pressed again at the next pass.
		if p := m.saved.Programs[res.Key]; p != nil && slices.Contains(m.reopening, res.Key) {
			if res.Done || p.Instruction == "" {
				p.ClosedAt = time.Time{}
			}
			m.reopening = slices.DeleteFunc(m.reopening, func(k string) bool { return k == res.Key })
			d.saveMemoryLocked(m)
		}
	}
	orders := m.orders
	m.orders = nil
	for _, o := range orders {
		if o.Reopen && !slices.Contains(m.reopening, o.Key) {
			m.reopening = append(m.reopening, o.Key)
		}
	}
	out := &v1.SyncLocalMemoryResponse{WantHolders: m.want, Orders: orders}
	if msg.Listed || len(msg.Results) > 0 {
		m.wake()
	}
	m.mu.Unlock()
	d.noteGame(ctx, msg.Game)
	if reopenedItself {
		d.memoryQuiet(ctx, say.Say("Something agent-mesh closed opened again by itself"), say.Say("It is asked about from now on, not closed by itself."))
	}
	return connect.NewResponse(out), nil
}

// GetLocalMemory is the list the apps show: what holds memory, with the answers, what is closed now and the question up.
func (d *Daemon) GetLocalMemory(ctx context.Context, _ *connect.Request[v1.GetLocalMemoryRequest]) (*connect.Response[v1.GetLocalMemoryResponse], error) {
	list := d.memoryList(ctx, memoryLook)
	var engines []*v1.MemoryHolder
	for _, v := range d.localViews() {
		if v.spec.OnHost() && v.resident() {
			engines = append(engines, &v1.MemoryHolder{Key: "engine:" + v.name, Name: d.memoryModel(v), GpuMib: v.vramMiB,
				Class: v1.MemoryClass_MEMORY_CLASS_OWN, Answer: v1.MemoryAnswer_MEMORY_ANSWER_ALWAYS})
		}
	}
	now := d.now()
	m := d.memory()
	defer m.mu.Unlock()
	if list == nil { // no fresh list: the last one, as far as it goes
		for _, h := range m.holders {
			list = append(list, m.holder(h))
		}
	}
	listed := map[string]bool{}
	for _, h := range list {
		listed[h.Key] = true
	}
	for key, p := range m.saved.Programs {
		if !listed[key] && (!p.ClosedAt.IsZero() || p.Answer > v1.MemoryAnswer_MEMORY_ANSWER_ASK) {
			list = append(list, m.holder(&v1.MemoryHolder{Key: key, Name: p.Name, Instruction: p.Instruction, Class: v1.MemoryClass_MEMORY_CLASS_PROGRAM}))
		}
	}
	res := &v1.GetLocalMemoryResponse{Holders: append(engines, list...), AppHere: m.appHere(now), GamesKept: slices.Clone(m.saved.Games)}
	if m.prompt != nil {
		res.Prompt, _ = proto.Clone(m.prompt).(*v1.MemoryPrompt)
	}
	if m.gameOff {
		res.OffForGame = m.game
	}
	return connect.NewResponse(res), nil
}

// SetLocalMemory takes the person's answer.
func (d *Daemon) SetLocalMemory(ctx context.Context, req *connect.Request[v1.SetLocalMemoryRequest]) (*connect.Response[v1.SetLocalMemoryResponse], error) {
	out := connect.NewResponse(&v1.SetLocalMemoryResponse{})
	poke := false
	defer func() { // after the unlock below
		if poke {
			d.pokeLocal()
		}
	}()
	m := d.memory()
	defer m.mu.Unlock()
	switch set := req.Msg.Set.(type) {
	case *v1.SetLocalMemoryRequest_Answer:
		i := slices.IndexFunc(m.holders, func(h *v1.MemoryHolder) bool { return h.Key == set.Answer.Key })
		var p *memoryProgram
		switch {
		case i >= 0:
			p = m.program(set.Answer.Key, m.holders[i].Name, m.holders[i].Instruction)
		case m.saved.Programs[set.Answer.Key] != nil:
			p = m.saved.Programs[set.Answer.Key]
		default:
			return nil, notFound("nothing %q holds memory here", set.Answer.Key)
		}
		p.Answer = set.Answer.Answer
		d.saveMemoryLocked(m)
	case *v1.SetLocalMemoryRequest_Choice:
		if m.prompt.GetId() != set.Choice.PromptId {
			return out, nil // answered or gone already
		}
		if m.prompt.Kind == v1.MemoryPromptKind_MEMORY_PROMPT_KIND_GAME {
			if set.Choice.Choice == v1.MemoryChoice_MEMORY_CHOICE_KEEP {
				m.prompt, m.gameKept = nil, true
				m.gameTimer.Stop()
			}
		} else {
			m.choice = set.Choice.Choice
		}
		m.wake()
	case *v1.SetLocalMemoryRequest_Reopen:
		p := m.saved.Programs[set.Reopen]
		if p == nil || p.ClosedAt.IsZero() {
			return out, nil
		}
		// Turned back on by hand: it is asked about from now on.
		p.Answer = v1.MemoryAnswer_MEMORY_ANSWER_ASK
		m.orders = append(m.orders, &v1.MemoryOrder{Key: set.Reopen, Reopen: true, Instruction: p.Instruction})
		d.saveMemoryLocked(m)
	case *v1.SetLocalMemoryRequest_KeepGame:
		if set.KeepGame != "" && !slices.Contains(m.saved.Games, set.KeepGame) {
			m.saved.Games = append(m.saved.Games, set.KeepGame)
			d.saveMemoryLocked(m)
		}
		// Said of the game that runs: its warning is over, and what it turned off is back at once.
		if set.KeepGame != "" && set.KeepGame == m.game {
			if m.prompt.GetKind() == v1.MemoryPromptKind_MEMORY_PROMPT_KIND_GAME {
				m.prompt = nil
				m.gameTimer.Stop()
				m.wake()
			}
			if m.gameOff {
				m.gameOff, m.gameEnded, poke = false, time.Time{}, true
			}
		}
	case *v1.SetLocalMemoryRequest_ForgetGame:
		m.saved.Games = slices.DeleteFunc(m.saved.Games, func(g string) bool { return g == set.ForgetGame })
		d.saveMemoryLocked(m)
	}
	return out, nil
}
