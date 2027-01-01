package daemon

// A task whose words ask for a plan first is a planned one, whichever command hands it out (`mesh spawn`, `mesh send`,
// `mesh resume`) and with or without `--plan`: the flag is easy to forget, and words alone hold no edit back. It is
// decided here, before any adapter, so it is the same on every CLI.

import (
	"fmt"
	"regexp"
	"strings"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// planWordsHead is how much of a task is read for planWordsRe, in characters: what a task asks for first stands at its
// top, and further down the same words are more often about something else.
const planWordsHead = 300

var (
	// planWordsRe is how a lead writes that a task is planned before it is built. A go or an approval counts only in a
	// sentence about a plan: "don't merge until my go" is a build's.
	planWordsRe = regexp.MustCompile(`(?i)\bplan first\b|\bno code (?:before|until)\b|\bplan,? then wait\b|` +
		`\bplan\b[^.!?\n]{0,80}\b(?:wait for|before|until) my (?:go|approval|ok)\b`)
	// builtWordsRe marks such a sentence as about a build after all: "build the approved plan, don't merge until my go".
	builtWordsRe = regexp.MustCompile(`(?i)\b(?:approved|merge|push|deploy|publish|release)\b`)
	// planDoneRe is what stands before such words when the plan is there already and the task is to carry it out:
	// "implement the approved plan first, then …".
	planDoneRe = regexp.MustCompile(`(?i)\bapproved\b[^.!?:;\n]*$|\b(?:implement|execute|build|finish|follow)\s+(?:the|your|this|that)(?:\s+\w+)?\s*$`)
	// noPlanWordsRe is a "plan first" that is refused: "no need to plan first", "don't plan first".
	noPlanWordsRe = regexp.MustCompile(`(?i)\b(?:no|not|don['’]t|needn['’]t|without)(?: (?:need|have))?(?: to)?\s*$`)
)

// asksForPlan is whether a task's own words ask for a plan before anything is built. A task marked direct or read-only
// never does.
func asksForPlan(task string) bool {
	task = strings.TrimSpace(task)
	if isDirectTask(task) || isReadOnlyTask(task) {
		return false
	}
	if r := []rune(task); len(r) > planWordsHead {
		task = string(r[:planWordsHead])
	}
	for _, at := range planWordsRe.FindAllStringIndex(task, -1) {
		before := task[:at[0]]
		if !noPlanWordsRe.MatchString(before) && !planDoneRe.MatchString(before) && !builtWordsRe.MatchString(task[at[0]:at[1]]) {
			return true
		}
	}
	return false
}

// impliedPlanTier is the tier a follow-up plans on when its words ask for a plan and its sender named none: the one the
// worker last planned on, else `strong`. An explicit `--plan` still names its tier (replanTarget).
func impliedPlanTier(a *v1.Agent) string {
	switch a.Phase {
	case v1.AgentPhase_AGENT_PHASE_PLANNING, v1.AgentPhase_AGENT_PHASE_EXECUTING:
		if key := routeKey(a.Tier, a.Profile); key != "" {
			return key
		}
	}
	return "strong"
}

// plansUnderList is whether an agent plans, or comes back to plan, under the edit block.
func plansUnderList(a *v1.Agent) bool {
	_, _, deny := target(a)
	return a.Phase == v1.AgentPhase_AGENT_PHASE_PLANNING && deny
}

// sendPlans is whether a task sent without `--plan` sends its worker back to planning all the same: a lead's, to a
// worker of its own, whose words ask for a plan. A planner under the edit block takes it as more work for its plan, and
// an asker or reviewer it makes a worker plans anyway (takeChange).
func sendPlans(actor *v1.Actor, to *v1.Agent, m *v1.SendMessageRequest) bool {
	return !m.Plan && m.Type == v1.MessageType_MESSAGE_TYPE_TASK && IsAgent(actor.GetClass()) &&
		to.ParentId == actor.GetId() && to.Role == v1.AgentRole_AGENT_ROLE_WORKER && !plansUnderList(to) && asksForPlan(m.Body)
}

// resumePlans is whether a resume's task given without `plan` is planned all the same, and whether its words are why:
// else the agent is already on its way back to plan, which only a direct task ends. as is the agent with the parent it
// will have.
func (d *Daemon) resumePlans(r store.Reader, actor *v1.Actor, as *v1.Agent, task string) (plans, words bool) {
	if task == "" || isDirectTask(task) || isReadOnlyTask(task) ||
		adapter.ReadOnly(as.Role) && !d.becomesWorker(r, as, task) || as.Role == v1.AgentRole_AGENT_ROLE_ROOT {
		return false, false
	}
	if IsAgent(actor.GetClass()) && asksForPlan(task) {
		return true, true
	}
	return comingBack(as) && plansUnderList(as), false
}

// plannedNote tells the sender of a task that was planned for its words what it runs as.
func plannedNote(tier string) string {
	on := ""
	if tier != "" {
		on = fmt.Sprintf(" on `%s`", tier)
	}
	return "planned: the task asks for a plan first, so it plans" + on + " with edits blocked, as with `--plan`; `mesh approve` " +
		"starts the build. To build at once, start the task with `Direct task (no plan)`"
}
