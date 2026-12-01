package daemon_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/daemon"
)

// envOf reads the environment a fake Claude launched with, by agent id.
func envOf(t *testing.T, log, agent string) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	var found map[string]string
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var kv []string
		if json.Unmarshal([]byte(line), &kv) != nil {
			continue
		}
		env := map[string]string{}
		for _, pair := range kv {
			if k, v, ok := strings.Cut(pair, "="); ok {
				env[k] = v
			}
		}
		if env["AGENT_MESH_AGENT"] == agent {
			found = env
		}
	}
	if found == nil {
		t.Fatalf("no launch of %s in %s", agent, log)
	}
	return found
}

// Claude's own auto-compaction is capped where the CLI runs: workers and the root carry the window, reviewers (a
// read-only snapshot) don't, and 0 leaves Claude's default.
func TestClaudeWorkersAndTheRootCarryTheAutoCompactWindow(t *testing.T) {
	t.Parallel()
	envLog := filepath.Join(t.TempDir(), "env.jsonl")
	w := startReopen(t, func(c *daemon.AgentConfig) { c.Env["FAKECLAUDE_ENV_LOG"] = envLog })
	run := startRun(t, w.device.Mesh, "")
	root, asRoot := w.root(t, run.Id)
	worker := w.spawnUnder(t, asRoot, "newcomer", &v1.SpawnAgentRequest{About: "test worker", Task: "do the thing"})

	if got := envOf(t, envLog, worker.Id)["CLAUDE_CODE_AUTO_COMPACT_WINDOW"]; got != "200000" {
		t.Errorf("a worker's window = %q, want 200000", got)
	}
	if got := envOf(t, envLog, root.Id)["CLAUDE_CODE_AUTO_COMPACT_WINDOW"]; got != "200000" {
		t.Errorf("the root's window = %q, want 200000", got)
	}

	reviewer := w.spawnUnder(t, asRoot, "review", &v1.SpawnAgentRequest{About: "test reviewer",
		Role: v1.AgentRole_AGENT_ROLE_REVIEWER, Kind: "claude", Tier: "mid"})
	if _, ok := envOf(t, envLog, reviewer.Id)["CLAUDE_CODE_AUTO_COMPACT_WINDOW"]; ok {
		t.Errorf("a reviewer got the window")
	}

	plainRun := startRun(t, w.device.Mesh, "")
	res, err := w.device.Mesh.SpawnAgent(context.Background(), connect.NewRequest(&v1.SpawnAgentRequest{
		RunId: plainRun.Id, Repo: gitRepo(t), Slug: "chat", Role: v1.AgentRole_AGENT_ROLE_ROOT, Kind: "claude", Plain: true}))
	if err != nil {
		t.Fatal(err)
	}
	plainAgent := w.waitState(res.Msg.Agent.Id, v1.AgentState_AGENT_STATE_IDLE)
	if _, ok := envOf(t, envLog, plainAgent.Id)["CLAUDE_CODE_AUTO_COMPACT_WINDOW"]; ok {
		t.Errorf("a plain agent got the window")
	}

	w.set(t, "compact.claude_window", 0)
	plain := w.spawnUnder(t, asRoot, "plain", &v1.SpawnAgentRequest{About: "test worker", Task: "do the other thing"})
	if _, ok := envOf(t, envLog, plain.Id)["CLAUDE_CODE_AUTO_COMPACT_WINDOW"]; ok {
		t.Errorf("a worker got the window with the setting at 0")
	}
}
