package claude

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"connectrpc.com/connect"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
	agentmeshv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

// Every Claude agent's file tools are kept off the daemon's secret key, the broker's scratch folders and the host
// links, a worker's as well as a read-only agent's.
func TestEveryLaunchDeniesTheFileToolsTheSecretPaths(t *testing.T) {
	t.Parallel()
	state := t.TempDir()
	real, err := filepath.EvalSymlinks(state)
	if err != nil {
		t.Fatal(err)
	}
	for _, role := range []agentmeshv1.AgentRole{agentmeshv1.AgentRole_AGENT_ROLE_WORKER, agentmeshv1.AgentRole_AGENT_ROLE_ROOT, agentmeshv1.AgentRole_AGENT_ROLE_ASKER} {
		res, err := New().PlanLaunch(context.Background(), connect.NewRequest(&adapterv1.PlanLaunchRequest{
			Role: role, Cwd: t.TempDir(), Repo: t.TempDir(), SkipPermissions: true, HookArgv: []string{"mesh", "hook"},
			Env: map[string]string{"AGENT_MESH_STATE": state}}))
		if err != nil {
			t.Fatal(err)
		}
		argv := strings.Join(res.Msg.Argv, "\x00")
		for _, want := range []string{"--disallowedTools", "Read(/" + state + "/secrets.key)", "Edit(/" + state + "/secrets.key)",
			"Read(/" + real + "/secrets.key)", "Read(/" + state + "/hosts/**)", "Read(/" + state + "/secrets-run/**)"} {
			if !strings.Contains(argv, want) {
				t.Errorf("%v: no %q in %q", role, want, argv)
			}
		}
	}
	// A launch with no state dir (a test, a standalone one) still keeps the file tools off every process's
	// environment, whose /proc/<pid>/environ carries brokered secrets: those two rules, and no state paths.
	if r := SecretReadRules(nil); len(r) != 2 || !strings.Contains(strings.Join(r, " "), "Read(//proc/*/environ)") || !strings.Contains(strings.Join(r, " "), "Edit(//proc/*/environ)") {
		t.Errorf("rules with no state dir: %v", r)
	}
}
