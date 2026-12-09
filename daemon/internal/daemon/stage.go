package daemon

import (
	"fmt"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

// stageFacts is what a stage is read from besides the agent: what it waits on, its newest report, the reviewers and
// askers that work for it, and the wait the user owes it.
type stageFacts struct {
	wait      *v1.AgentWait
	report    *v1.Message // its report to its parent since its last task (done or failed), else nil
	reviewers []*v1.Agent // the live reviewers and askers whose parent it is
	user      *v1.Waiting // what waits on the user for it: a plan, a question, a prompt; nil with none
	pr        bool        // it has an open pull request: only then is a background command its checks
}

// stageOf is where an agent is in its work, and a short phrase beside it (see `AgentStage`). First match wins, as the
// enum says; the apps derive the same stage from what they already hold (`desktop/src/stage.ts`, `android/.../derive/Stage.kt`).
func stageOf(a *v1.Agent, f stageFacts) (v1.AgentStage, string) {
	switch {
	case f.user != nil:
		switch f.user.Kind {
		case v1.WaitingKind_WAITING_KIND_PLAN:
			return v1.AgentStage_AGENT_STAGE_NEEDS_YOU, "plan sent, waiting for approval"
		case v1.WaitingKind_WAITING_KIND_QUESTION:
			return v1.AgentStage_AGENT_STAGE_NEEDS_YOU, "question waiting for you"
		}
		return v1.AgentStage_AGENT_STAGE_NEEDS_YOU, orDefault(f.user.Detail, "stopped at a prompt")
	case f.wait.GetKind() == v1.AgentWaitKind_AGENT_WAIT_KIND_DIALOG:
		return v1.AgentStage_AGENT_STAGE_NEEDS_YOU, "at a dialog in its terminal"
	case a.State == v1.AgentState_AGENT_STATE_ERROR, f.report != nil && f.report.Type == v1.MessageType_MESSAGE_TYPE_FAILED:
		if f.report != nil && f.report.Type == v1.MessageType_MESSAGE_TYPE_FAILED {
			return v1.AgentStage_AGENT_STAGE_FAILED, firstLineOf(f.report.Body, 80)
		}
		return v1.AgentStage_AGENT_STAGE_FAILED, "its last turn ended in an error"
	case f.report != nil && f.report.Type == v1.MessageType_MESSAGE_TYPE_DONE && a.State != v1.AgentState_AGENT_STATE_WORKING && a.State != v1.AgentState_AGENT_STATE_STARTING:
		return v1.AgentStage_AGENT_STAGE_DONE, "reported done"
	case len(f.reviewers) > 0:
		if len(f.reviewers) == 1 {
			return v1.AgentStage_AGENT_STAGE_REVIEW, orDefault(f.reviewers[0].About, "a reviewer is working")
		}
		return v1.AgentStage_AGENT_STAGE_REVIEW, fmt.Sprintf("%d reviewers working", len(f.reviewers))
	case f.wait != nil && f.pr && (f.wait.Kind == v1.AgentWaitKind_AGENT_WAIT_KIND_BACKGROUND || f.wait.Kind == v1.AgentWaitKind_AGENT_WAIT_KIND_DECLARED):
		return v1.AgentStage_AGENT_STAGE_CHECKS, orDefault(firstLineOf(f.wait.Detail, 80), "checks pending")
	case a.Phase == v1.AgentPhase_AGENT_PHASE_PLANNING && a.State != v1.AgentState_AGENT_STATE_EXITED && a.State != v1.AgentState_AGENT_STATE_RETIRED:
		return v1.AgentStage_AGENT_STAGE_PLANNING, "writing its plan"
	case f.wait != nil && (f.wait.Kind == v1.AgentWaitKind_AGENT_WAIT_KIND_BACKGROUND || f.wait.Kind == v1.AgentWaitKind_AGENT_WAIT_KIND_DECLARED):
		// A command it started runs before there is a pull request: still building (a gate run mid-build is no review step).
		if f.wait.Kind == v1.AgentWaitKind_AGENT_WAIT_KIND_BACKGROUND {
			return v1.AgentStage_AGENT_STAGE_BUILDING, "running checks"
		}
		return v1.AgentStage_AGENT_STAGE_BUILDING, orDefault(firstLineOf(f.wait.Detail, 80), "running checks")
	case a.State == v1.AgentState_AGENT_STATE_WORKING:
		return v1.AgentStage_AGENT_STAGE_BUILDING, a.StateDetail
	}
	return v1.AgentStage_AGENT_STAGE_UNSPECIFIED, ""
}
