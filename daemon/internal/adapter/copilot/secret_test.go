package copilot

import (
	"slices"
	"testing"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
	agentmeshv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

func TestEveryLaunchDeniesReadAndWriteOfTheSecretPaths(t *testing.T) {
	t.Parallel()
	state := t.TempDir()
	for _, role := range []agentmeshv1.AgentRole{agentmeshv1.AgentRole_AGENT_ROLE_WORKER, agentmeshv1.AgentRole_AGENT_ROLE_ASKER} {
		argv := plan(t, &adapterv1.PlanLaunchRequest{Role: role, Model: "auto", SkipPermissions: true,
			Env: map[string]string{"AGENT_MESH_STATE": state}}).Argv
		for _, want := range []string{"--deny-tool=read(" + state + "/secrets.key)", "--deny-tool=write(" + state + "/secrets.key)",
			"--deny-tool=read(" + state + "/hosts/**)"} {
			if !slices.Contains(argv, want) {
				t.Errorf("%v: no %s in %v", role, want, argv)
			}
		}
		if i, j := slices.Index(argv, "--yolo"), slices.Index(argv, "--deny-tool=read("+state+"/secrets.key)"); i >= 0 && j > i {
			t.Errorf("%v: --yolo before the deny rules: %v", role, argv)
		}
	}
}
