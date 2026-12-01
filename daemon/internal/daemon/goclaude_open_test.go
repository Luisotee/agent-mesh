package daemon_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

// A Claude worker on a Go model cannot be opened standalone: its Go key is the daemon's to inject, never a shell's.
func TestOpeningAStoppedClaudeWorkerOnAGoModelIsRefused(t *testing.T) {
	t.Parallel()
	const model = "opencode-go/deepseek-v4.1-flash"
	w := startReviews(t)
	if err := os.MkdirAll(filepath.Join(w.home, ".local", "share", "opencode"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(w.home, ".local", "share", "opencode", "auth.json"),
		[]byte(`{"opencode-go":{"key":"test-go-key"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	meter := fmt.Sprintf(`{"windows":[{"key":"rolling","status":"ok","percent":1}],"fetched_at":%q}`, time.Now().UTC().Format(time.RFC3339Nano))
	if err := os.WriteFile(filepath.Join(w.state, "go-usage.json"), []byte(meter), 0o600); err != nil {
		t.Fatal(err)
	}
	w.set(t, "tiers.claude.mid.model", []any{model})
	res, err := w.asRoot.SpawnAgent(context.Background(), connect.NewRequest(&v1.SpawnAgentRequest{About: "test worker",
		RunId: w.run.Id, Repo: gitRepo(t), Slug: "goclaude", Role: v1.AgentRole_AGENT_ROLE_WORKER, Kind: "claude", Tier: "mid"}))
	if err != nil {
		t.Fatal(err)
	}
	w.waitState(res.Msg.Agent.Id, v1.AgentState_AGENT_STATE_IDLE)
	if _, err := w.asRoot.StopAgent(context.Background(), connect.NewRequest(&v1.StopAgentRequest{Meta: meta(""), Agent: res.Msg.Agent.Id})); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the stop", func() bool { return w.agent(res.Msg.Agent.Id).State == v1.AgentState_AGENT_STATE_EXITED })

	_, err = w.device.Mesh.OpenAgent(context.Background(), connect.NewRequest(&v1.OpenAgentRequest{Agent: res.Msg.Agent.Id}))
	if err == nil || connect.CodeOf(err) != connect.CodeFailedPrecondition || !strings.Contains(err.Error(), "Go key") {
		t.Fatalf("want FailedPrecondition naming the Go key, got %v", err)
	}
}
