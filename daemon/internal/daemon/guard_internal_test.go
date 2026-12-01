package daemon

import (
	"context"
	"path/filepath"
	"slices"
	"testing"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// A launch's shared agents are a copy: the round goes on appending to its own list after the context is made.
func TestWithCapSharedKeepsACopy(t *testing.T) {
	t.Parallel()
	ids := make([]string, 1, 4) // room to append in place
	ids[0] = "a1"
	ctx := withCapShared(context.Background(), ids)
	ids = append(ids, "a2")
	ids[0] = "changed"
	if got := capShared(ctx); !slices.Equal(got, []string{"a1"}) {
		t.Fatalf("the context's shared agents moved with the caller's list: %v", got)
	}
}

// A guest run's bridge root is a row on this host with no process behind it: a host with caps.agents at 1 and a
// guest run open must still start an agent here.
func TestBridgeRootsCarryNoProcess(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	for _, id := range []string{"guest-1", "guest-2", "run-1"} {
		if err := st.Write(ctx, nil, "", func(tx *store.Tx) error { return tx.PutRun(&v1.Run{Id: id, Status: v1.RunStatus_RUN_STATUS_OPEN}) }); err != nil {
			t.Fatal(err)
		}
	}
	put := func(a *v1.Agent) {
		t.Helper()
		if err := st.Write(ctx, nil, "", func(tx *store.Tx) error { return tx.PutAgent(a) }); err != nil {
			t.Fatal(err)
		}
	}
	put(&v1.Agent{Id: "bridge-1", RunId: "guest-1", Role: v1.AgentRole_AGENT_ROLE_ROOT,
		State: v1.AgentState_AGENT_STATE_IDLE, Bridge: true})
	put(&v1.Agent{Id: "bridge-2", RunId: "guest-2", Role: v1.AgentRole_AGENT_ROLE_ROOT,
		State: v1.AgentState_AGENT_STATE_IDLE, Bridge: true})
	if n, err := liveAgents(st.Read(ctx), ""); err != nil || n != 0 {
		t.Fatalf("liveAgents with two bridge roots = %d, %v, want 0", n, err)
	}
	put(&v1.Agent{Id: "worker-1", RunId: "run-1", Role: v1.AgentRole_AGENT_ROLE_WORKER,
		State: v1.AgentState_AGENT_STATE_IDLE})
	if n, err := liveAgents(st.Read(ctx), ""); err != nil || n != 1 {
		t.Fatalf("liveAgents with one idle worker = %d, %v, want 1", n, err)
	}
}
