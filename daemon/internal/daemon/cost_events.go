package daemon

import (
	"context"
	"fmt"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/proto"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// costEvents is what `mesh cost` needs of the event log, kept between its calls: the apps ask after every change of a run
// they show, and the log holds everything that ever happened on the host. Each call adds the events written since the last.
type costEvents struct {
	mu      sync.Mutex
	seq     int64 // the last event folded in
	deletes int64 // the store's EventDeletes it was built at
	runs    map[string]*costRunEvents
}

// costRunEvents is one run's share. Its lists are only appended to and its events never changed, so a copy of the struct
// can be read without the lock.
type costRunEvents struct {
	last     time.Time // of any event
	stop     time.Time
	resets   []time.Time
	outcomes []outcomeRecord
	tasks    []*v1.Message          // the review tasks sent as plain messages, cut to what names the PR
	agents   map[string][]*v1.Event // spawned, reopened, moved to a phase
}

const costEventsPage = 5000

// read brings the kept events up to date and returns them by run.
func (c *costEvents) read(s *store.Store, r store.Reader) (map[string]costRunEvents, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if n := s.EventDeletes(); c.runs == nil || n != c.deletes {
		c.seq, c.deletes, c.runs = 0, n, map[string]*costRunEvents{}
	}
	for {
		evs, err := r.EventsAfter(c.seq, "", costEventsPage)
		if err != nil {
			return nil, err
		}
		for _, ev := range evs {
			c.add(ev)
			c.seq = ev.Seq
		}
		if len(evs) < costEventsPage {
			break
		}
	}
	out := make(map[string]costRunEvents, len(c.runs))
	for id, run := range c.runs {
		kept := *run
		kept.agents = make(map[string][]*v1.Event, len(run.agents))
		for a, evs := range run.agents {
			kept.agents[a] = evs
		}
		out[id] = kept
	}
	return out, nil
}

func (c *costEvents) add(ev *v1.Event) {
	if ev.RunId == "" {
		return
	}
	run := c.runs[ev.RunId]
	if run == nil {
		run = &costRunEvents{agents: map[string][]*v1.Event{}}
		c.runs[ev.RunId] = run
	}
	at := ev.Time.AsTime()
	if ev.Time != nil && at.After(run.last) {
		run.last = at
	}
	switch p := ev.Payload.(type) {
	case *v1.Event_RunStopped:
		if ev.Time != nil && at.After(run.stop) {
			run.stop = at
		}
	case *v1.Event_MessageSent:
		m := p.MessageSent.GetMessage()
		switch m.GetType() {
		case v1.MessageType_MESSAGE_TYPE_DONE:
			run.outcomes = append(run.outcomes, outcomeLines(m, at)...)
		case v1.MessageType_MESSAGE_TYPE_TASK:
			// Only the words that name the PR, as a copy: with the tasks' whole texts this took half of the daemon's memory.
			if head := reviewPRRE.FindString(strings.TrimSpace(m.Body)); reviewTaskPRFromBody("repo", head) != "" {
				run.tasks = append(run.tasks, &v1.Message{ToId: m.ToId, CreatedAt: m.CreatedAt, Body: strings.Clone(head)})
			}
		}
	case *v1.Event_AgentReopened:
		if ro := p.AgentReopened.GetReopen(); ro != nil && ro.Why == "reset" && ev.Time != nil {
			run.resets = append(run.resets, at)
		}
		ro := p.AgentReopened.GetReopen()
		run.keep(ev, &v1.Event{Payload: &v1.Event_AgentReopened{AgentReopened: &v1.AgentReopened{SessionId: p.AgentReopened.SessionId,
			Reopen: &v1.Reopen{Model: ro.GetModel(), Effort: ro.GetEffort()}}}})
	case *v1.Event_AgentSpawned:
		a := p.AgentSpawned.GetAgent()
		run.keep(ev, &v1.Event{Payload: &v1.Event_AgentSpawned{AgentSpawned: &v1.AgentSpawned{
			Agent: &v1.Agent{Model: a.GetModel(), Effort: a.GetEffort(), SessionId: a.GetSessionId()}}}})
	case *v1.Event_AgentPhaseChanged:
		run.keep(ev, &v1.Event{Payload: p})
	}
}

// keep adds an agent's event with only what buildCostSegments reads of it: these stay for as long as the daemon runs.
func (run *costRunEvents) keep(ev, part *v1.Event) {
	part.Time = ev.Time
	run.agents[ev.AgentId] = append(run.agents[ev.AgentId], part)
}

// costFlightKey identifies a GetCost computation whose answer concurrent identical callers can share. commits pins the
// flight to the store's commit count when the call arrived, so a caller after a write (such as `mesh verdict` followed
// by `mesh cost`) never joins an earlier flight that read stale store state.
type costFlightKey struct {
	runID       string
	since       string
	until       string
	wantDeleted bool
	commits     int64
}

type costFlight struct {
	done chan struct{}
	res  *v1.GetCostResponse
	err  error

	waiters int           // callers still waiting for it
	started bool          // it has its slot
	gone    chan struct{} // closed when its last caller left before it started
}

// costFlights deduplicates identical GetCost calls in flight so multiple clients asking for the same run or window
// together pay for one computation.
type costFlights struct {
	mu     sync.Mutex
	active map[costFlightKey]*costFlight
	slots  chan struct{} // costAtOnce computations: an app that opens asks for every open run at the same moment
}

// costAtOnce is how many cost reports are computed at a time: each holds the calls of every transcript it reads. finish
// runs without a slot, because it may ask for a report itself: two that waited for a third slot would wait forever.
const costAtOnce = 2

func (f *costFlights) do(d *Daemon, ctx context.Context, key costFlightKey, compute func(context.Context) (*v1.GetCostResponse, error),
	finish func(context.Context, *v1.GetCostResponse)) (*v1.GetCostResponse, error) {
	f.mu.Lock()
	if c, ok := f.active[key]; ok {
		c.waiters++
		f.mu.Unlock()
		return f.wait(ctx, key, c)
	}
	c := &costFlight{done: make(chan struct{}), gone: make(chan struct{}), waiters: 1}
	if f.active == nil {
		f.active = map[costFlightKey]*costFlight{}
		f.slots = make(chan struct{}, costAtOnce)
	}
	f.active[key] = c
	f.mu.Unlock()

	run := func(rctx context.Context) {
		defer func() {
			if rec := recover(); rec != nil {
				d.log.Error("cost computation panicked", "panic", rec, "stack", string(debug.Stack()))
				c.res, c.err = nil, fmt.Errorf("computing cost: panic: %v", rec)
			}
			f.mu.Lock()
			if f.active[key] == c {
				delete(f.active, key)
			}
			f.mu.Unlock()
			close(c.done)
		}()
		if c.res, c.err = f.inSlot(rctx, c, compute); c.err == nil {
			finish(rctx, c.res)
		}
	}
	if !d.goBG(func() {
		rctx, cancel := d.stopCtx() // not the first caller's: its cancel must not abort the answer for other waiters
		defer cancel()
		run(rctx)
	}) {
		run(ctx)
	}
	return f.wait(ctx, key, c)
}

// inSlot runs compute once a slot is free, unless every caller left first.
func (f *costFlights) inSlot(ctx context.Context, c *costFlight, compute func(context.Context) (*v1.GetCostResponse, error)) (*v1.GetCostResponse, error) {
	select {
	case f.slots <- struct{}{}:
		defer func() { <-f.slots }()
	case <-c.gone:
		return nil, context.Canceled
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	f.mu.Lock()
	c.started = c.waiters > 0
	started := c.started
	f.mu.Unlock()
	if !started {
		return nil, context.Canceled
	}
	return compute(ctx)
}

// wait is a caller's wait for a flight. The last one to leave a flight that has no slot yet takes it out of the queue; one
// under way goes on, for what it reads is kept for the next call.
func (f *costFlights) wait(ctx context.Context, key costFlightKey, c *costFlight) (*v1.GetCostResponse, error) {
	defer func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		if c.waiters--; c.waiters == 0 && !c.started && f.active[key] == c {
			delete(f.active, key)
			close(c.gone)
		}
	}()
	select {
	case <-c.done:
		if c.err != nil {
			return nil, c.err
		}
		return proto.Clone(c.res).(*v1.GetCostResponse), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
