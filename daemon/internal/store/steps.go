package store

import (
	"errors"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

// Where a worker's task has got (`Agent.step`, the ring round its icon in the apps). The writes that show a step ask
// for it here, and it is applied as the transaction ends, over whatever else the transaction wrote of the agent.

// step asks that an agent's ring is at to or later; UNSPECIFIED starts it over, for a new task.
func (t *Tx) step(agentID string, to v1.AgentStep) {
	if t.steps == nil {
		t.steps = map[string]v1.AgentStep{}
	}
	if had, ok := t.steps[agentID]; !ok || to == v1.AgentStep_AGENT_STEP_UNSPECIFIED || to > had {
		t.steps[agentID] = to
	}
}

func (t *Tx) moveSteps() error {
	for id, to := range t.steps {
		a, err := t.GetAgent(id)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		if a.Role != v1.AgentRole_AGENT_ROLE_WORKER || a.Step == to || (to != v1.AgentStep_AGENT_STEP_UNSPECIFIED && a.Step > to) {
			continue
		}
		a.Step = to
		if err := t.PutAgent(a); err != nil {
			return err
		}
		if _, err := t.AppendEvent(&v1.Event{RunId: a.RunId, AgentId: a.Id, Payload: &v1.Event_AgentStepChanged{AgentStepChanged: &v1.AgentStepChanged{To: to}}}); err != nil {
			return err
		}
	}
	return nil
}
