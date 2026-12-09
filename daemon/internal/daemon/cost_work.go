package daemon

// Two cuts of `mesh cost` for the task-size question: what a task costs by how it began (a worker's first, a direct
// fix, a re-planned one, another follow-up), and what a root's turns cost by who woke it.

import (
	"sort"
	"strings"
	"time"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

const (
	taskFirst     = "first"
	taskDirect    = "direct"
	taskReplanned = "re-planned"
	taskFollowUp  = "follow-up"
	beforeAnyWake = "before any doorbell"
)

// workMark is when a task reached a worker, or a doorbell a root: what its calls from then on count under.
type workMark struct {
	at  time.Time
	id  string // the message
	key string // the task's class, or the doorbell's sender
}

type workBucket struct {
	ids    map[string]bool // the tasks or doorbells that had calls
	tokens int64
	usd    float64
}

type workTally struct {
	marks map[string][]workMark // by agent id, oldest first
	tasks map[string]*workBucket
	wakes map[string]*workBucket
}

// newWorkTally reads the tasks and doorbells of the runs measured. In one run a doorbell's sender is named; over many
// runs it is its role.
func newWorkTally(r store.Reader, segments map[string][]*costSegment, runID string, since time.Time) *workTally {
	w := &workTally{marks: map[string][]workMark{}, tasks: map[string]*workBucket{}, wakes: map[string]*workBucket{}}
	runs := map[string]bool{}
	for _, segs := range segments {
		for _, s := range segs {
			if (runID == "" && (since.IsZero() || s.end.After(since))) || s.run == runID {
				runs[s.run] = true
			}
		}
	}
	for run := range runs {
		msgs, err := r.RunMessages(run, "", -1)
		if err != nil {
			continue
		}
		agents, err := r.ListAgents(run)
		if err != nil {
			continue
		}
		byID := map[string]*v1.Agent{}
		for _, a := range agents {
			byID[a.Id] = a
		}
		for _, a := range agents {
			if a.Role == v1.AgentRole_AGENT_ROLE_ROOT {
				w.marks[a.Id] = wakeMarks(a, msgs, byID, runID != "")
			} else if a.Role == v1.AgentRole_AGENT_ROLE_WORKER { // an asker's or reviewer's questions are no tasks of the study
				w.marks[a.Id] = taskMarks(a, msgs)
			}
		}
	}
	return w
}

func taskMarks(a *v1.Agent, msgs []*v1.Message) []workMark {
	var out []workMark
	for _, m := range msgs {
		switch {
		case m.ToId == a.Id && m.Type == v1.MessageType_MESSAGE_TYPE_TASK:
			class := taskFollowUp
			switch {
			case len(out) == 0 && a.ResumedFromAgentId == "":
				class = taskFirst
			case isDirectTask(m.Body):
				class = taskDirect
			}
			out = append(out, workMark{at: m.CreatedAt.AsTime(), id: m.Id, key: class})
		case m.From.GetId() == a.Id && m.Type == v1.MessageType_MESSAGE_TYPE_PLAN && len(out) > 0:
			if last := &out[len(out)-1]; last.key != taskFirst {
				last.key = taskReplanned
			}
		}
	}
	return out
}

func wakeMarks(root *v1.Agent, msgs []*v1.Message, byID map[string]*v1.Agent, named bool) []workMark {
	var out []workMark
	for _, m := range msgs {
		if m.ToId != root.Id || m.DeliveredAt == nil {
			continue
		}
		var from string
		switch a := byID[m.From.GetId()]; {
		case m.From.GetId() == meshActor.Id:
			from = "mesh"
		case a != nil && named:
			from = a.Name
		case a != nil:
			from = strings.ToLower(strings.TrimPrefix(a.Role.String(), "AGENT_ROLE_"))
		case IsAgent(m.From.GetClass()):
			from = "an agent of another run"
		default:
			from = "user"
		}
		out = append(out, workMark{at: m.DeliveredAt.AsTime(), id: m.Id, key: from})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].at.Before(out[j].at) })
	return out
}

// add counts one call of a segment's agent under the task or doorbell it followed.
func (w *workTally) add(seg *costSegment, at time.Time, tokens int64, usd float64) {
	marks := w.marks[seg.agentID]
	i := sort.Search(len(marks), func(i int) bool { return marks[i].at.After(at) }) - 1
	into, key, id := w.tasks, "", ""
	switch {
	case seg.root:
		into, key, id = w.wakes, beforeAnyWake, seg.agentID
		if i >= 0 {
			key, id = marks[i].key, marks[i].id
		}
	case len(marks) == 0:
		return // not a worker, or no task of its own on record
	default:
		i = max(i, 0) // the first task's message can be stamped just after the first call
		key, id = marks[i].key, marks[i].id
	}
	b := into[key]
	if b == nil {
		b = &workBucket{ids: map[string]bool{}}
		into[key] = b
	}
	b.ids[id] = true
	b.tokens += tokens
	b.usd += usd
}

func (w *workTally) taskRows() []*v1.TaskCostSummary {
	var out []*v1.TaskCostSummary
	for _, class := range []string{taskFirst, taskDirect, taskReplanned, taskFollowUp} {
		if b := w.tasks[class]; b != nil {
			n := int64(len(b.ids))
			out = append(out, &v1.TaskCostSummary{Class: class, Tasks: n, Tokens: b.tokens, TokensPerTask: b.tokens / max(n, 1), Usd: round2(b.usd)})
		}
	}
	return out
}

func (w *workTally) wakeRows() []*v1.WakeCostSummary {
	var out []*v1.WakeCostSummary
	for from, b := range w.wakes {
		n := int64(len(b.ids))
		out = append(out, &v1.WakeCostSummary{Sender: from, Wakes: n, Tokens: b.tokens, TokensPerWake: b.tokens / max(n, 1), Usd: round2(b.usd)})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Tokens != out[j].Tokens {
			return out[i].Tokens > out[j].Tokens
		}
		return out[i].Sender < out[j].Sender
	})
	return out
}
