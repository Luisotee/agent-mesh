package daemon

import (
	"sync"
	"time"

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
	tasks    []*v1.Message          // the review tasks sent as plain messages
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
			if reviewTaskPRFromBody("repo", m.Body) != "" {
				run.tasks = append(run.tasks, m)
			}
		}
	case *v1.Event_AgentReopened:
		if ro := p.AgentReopened.GetReopen(); ro != nil && ro.Why == "reset" && ev.Time != nil {
			run.resets = append(run.resets, at)
		}
		run.agents[ev.AgentId] = append(run.agents[ev.AgentId], ev)
	case *v1.Event_AgentSpawned, *v1.Event_AgentPhaseChanged:
		run.agents[ev.AgentId] = append(run.agents[ev.AgentId], ev)
	}
}
