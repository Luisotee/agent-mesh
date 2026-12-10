package agy

import (
	"encoding/json"
	"strings"
)

// ToolPlanExit is the synthetic tool name the PlanExit PreToolUse hook sends to RequestPermission when an agy worker
// in plan mode calls write_file (or edit_file) with ArtifactMetadata.RequestFeedback == true.
const ToolPlanExit = "plan_exit"

// ParsePlanExit inspects the JSON arguments of an agy write_file or edit_file PreToolUse call and reports whether it
// is submitting a plan for feedback (ArtifactMetadata.RequestFeedback == true). For write_file, plan is Content and
// planFile is Path. For edit_file (no Content field), ok is true with empty plan so the hook can tell the caller how
// to submit.
func ParsePlanExit(args []byte) (plan, planFile string, ok bool) {
	var in struct {
		Path             string `json:"Path"`
		Content          string `json:"Content"`
		ArtifactMetadata *struct {
			RequestFeedback bool `json:"RequestFeedback"`
		} `json:"ArtifactMetadata"`
	}
	if json.Unmarshal(args, &in) != nil || in.ArtifactMetadata == nil || !in.ArtifactMetadata.RequestFeedback {
		return "", "", false
	}
	return strings.TrimSpace(in.Content), strings.TrimSpace(in.Path), true
}

// PlanExitInput encodes the plan text and path in the JSON shape readForm expects for PERMISSION_KIND_PLAN.
func PlanExitInput(plan, planFile string) string {
	b, _ := json.Marshal(struct {
		Plan     string `json:"plan"`
		PlanFile string `json:"planFilePath,omitempty"`
	}{Plan: plan, PlanFile: planFile})
	return string(b)
}
