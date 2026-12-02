package opencode

import (
	"context"
	"encoding/json"
	"testing"

	"connectrpc.com/connect"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
	agentmeshv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

// An executing worker's launch denies `read` and `edit` of the daemon's secret paths too, with no `*` allow in front
// (which would lift OpenCode's own default of denying `.env`).
func TestEveryLaunchDeniesTheSecretPaths(t *testing.T) {
	t.Parallel()
	state := t.TempDir()
	res, err := New().PlanLaunch(context.Background(), connect.NewRequest(&adapterv1.PlanLaunchRequest{
		AgentId: "a1", Role: agentmeshv1.AgentRole_AGENT_ROLE_WORKER, Cwd: t.TempDir(), Repo: t.TempDir(), Binary: "/opt/opencode",
		Env: map[string]string{"HOME": state, "AGENT_MESH_STATE": state}}))
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Permission map[string]map[string]string `json:"permission"`
	}
	if err := json.Unmarshal([]byte(res.Msg.Env["OPENCODE_CONFIG_CONTENT"]), &cfg); err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"read", "edit"} {
		rules := cfg.Permission[tool]
		for _, p := range []string{state + "/secrets.key", state + "/hosts/**", state + "/secrets-run/**"} {
			if rules[p] != "deny" {
				t.Errorf("%s %s = %q, want deny (%v)", tool, p, rules[p], rules)
			}
		}
		if _, ok := rules["*"]; ok && tool == "read" {
			t.Errorf("read has a * rule: %v", rules)
		}
	}
}
