package daemon

import (
	"testing"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

func TestStageOf(t *testing.T) {
	working := &v1.Agent{State: v1.AgentState_AGENT_STATE_WORKING, StateDetail: "Edit a.go"}
	idle := &v1.Agent{State: v1.AgentState_AGENT_STATE_IDLE}
	planning := &v1.Agent{State: v1.AgentState_AGENT_STATE_WORKING, Phase: v1.AgentPhase_AGENT_PHASE_PLANNING}
	done := &v1.Message{Type: v1.MessageType_MESSAGE_TYPE_DONE, Body: "PR up"}
	failed := &v1.Message{Type: v1.MessageType_MESSAGE_TYPE_FAILED, Body: "the build broke\nmore"}
	declared := func(body string) *v1.AgentWait {
		return &v1.AgentWait{Kind: v1.AgentWaitKind_AGENT_WAIT_KIND_DECLARED, Detail: body}
	}
	reviewer := &v1.Agent{Role: v1.AgentRole_AGENT_ROLE_REVIEWER, About: "Review of #7"}
	cases := []struct {
		name   string
		a      *v1.Agent
		f      stageFacts
		stage  v1.AgentStage
		detail string
	}{
		{"working", working, stageFacts{}, v1.AgentStage_AGENT_STAGE_BUILDING, "Edit a.go"},
		{"planning", planning, stageFacts{}, v1.AgentStage_AGENT_STAGE_PLANNING, "writing its plan"},
		{"idle with nothing", idle, stageFacts{}, v1.AgentStage_AGENT_STAGE_UNSPECIFIED, ""},
		{"a plan waits on the user", planning, stageFacts{user: &v1.Waiting{Kind: v1.WaitingKind_WAITING_KIND_PLAN}}, v1.AgentStage_AGENT_STAGE_NEEDS_YOU, "plan sent, waiting for approval"},
		{"a prompt waits on the user", working, stageFacts{user: &v1.Waiting{Kind: v1.WaitingKind_WAITING_KIND_INPUT, Detail: "Allow rm?"}}, v1.AgentStage_AGENT_STAGE_NEEDS_YOU, "Allow rm?"},
		{"a reviewer works for it", idle, stageFacts{reviewers: []*v1.Agent{reviewer}}, v1.AgentStage_AGENT_STAGE_REVIEW, "Review of #7"},
		{"two reviewers", idle, stageFacts{reviewers: []*v1.Agent{reviewer, reviewer}}, v1.AgentStage_AGENT_STAGE_REVIEW, "2 reviewers working"},
		{"a gate slot wait", idle, stageFacts{wait: declared("desktop gate waiting for a gate slot (scripts/gate-slot.sh status)")}, v1.AgentStage_AGENT_STAGE_CHECKS, "waiting for a gate slot"},
		{"a wait on checks", idle, stageFacts{wait: declared("CI is running")}, v1.AgentStage_AGENT_STAGE_CHECKS, "checks pending"},
		{"a wait on something else", idle, stageFacts{wait: declared("the lead's answer")}, v1.AgentStage_AGENT_STAGE_UNSPECIFIED, ""},
		{"a background command", idle, stageFacts{wait: &v1.AgentWait{Kind: v1.AgentWaitKind_AGENT_WAIT_KIND_BACKGROUND, Detail: "go test ./..."}}, v1.AgentStage_AGENT_STAGE_CHECKS, "a background command runs"},
		{"reported done", idle, stageFacts{report: done}, v1.AgentStage_AGENT_STAGE_DONE, "reported done"},
		{"done, then working on a new task", working, stageFacts{report: done}, v1.AgentStage_AGENT_STAGE_BUILDING, "Edit a.go"},
		{"reported failed", idle, stageFacts{report: failed}, v1.AgentStage_AGENT_STAGE_FAILED, "the build broke"},
		{"an error", &v1.Agent{State: v1.AgentState_AGENT_STATE_ERROR}, stageFacts{}, v1.AgentStage_AGENT_STAGE_FAILED, "its last turn ended in an error"},
		{"the user outranks a review", idle, stageFacts{user: &v1.Waiting{Kind: v1.WaitingKind_WAITING_KIND_QUESTION}, reviewers: []*v1.Agent{reviewer}}, v1.AgentStage_AGENT_STAGE_NEEDS_YOU, "question waiting for you"},
		{"a review outranks checks", idle, stageFacts{reviewers: []*v1.Agent{reviewer}, wait: declared("gate")}, v1.AgentStage_AGENT_STAGE_REVIEW, "Review of #7"},
	}
	for _, c := range cases {
		stage, detail := stageOf(c.a, c.f)
		if stage != c.stage || detail != c.detail {
			t.Errorf("%s: got %v %q, want %v %q", c.name, stage, detail, c.stage, c.detail)
		}
	}
}
