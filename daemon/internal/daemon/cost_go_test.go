package daemon_test

import (
	"context"
	"testing"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/daemon"
)

// mesh cost carries an OpenCode row's provider dollars: the reported cost, or an estimate from the listed prices when
// OpenCode reports 0. Its `usd` stays Claude's (0 here).
func TestCostCarriesOpenCodeProviderDollars(t *testing.T) {
	t.Parallel()
	w := startReopen(t, fastPass, func(c *daemon.AgentConfig) {
		c.Env["FAKEOPENCODE_TOKENS"] = "1000000,100000"
		c.Env["FAKEOPENCODE_COST"] = "0" // OpenCode 2.2+: priced from the listing
	})
	ctx := context.Background()
	run := startRun(t, w.device.Mesh, "")
	res, err := w.device.Mesh.SpawnAgent(ctx, connect.NewRequest(&v1.SpawnAgentRequest{About: "test worker",
		RunId: run.Id, Repo: gitRepo(t), Slug: "go-cost", Role: v1.AgentRole_AGENT_ROLE_WORKER, Kind: opencode.Kind, Model: goDeepseek}))
	if err != nil {
		t.Fatal(err)
	}
	a := w.opencodeTurn(t, w.waitState(res.Msg.Agent.Id, v1.AgentState_AGENT_STATE_IDLE), "hello")
	if a.Model != goDeepseek {
		t.Fatalf("started on %q", a.Model)
	}
	// The row appears once the daemon's poll has read the turn's tokens: wait for it, not a fixed time.
	var rows []*v1.ModelPhaseCost
	waitFor(t, "the "+goDeepseek+" cost row", func() bool {
		cost, err := w.device.Mesh.GetCost(ctx, connect.NewRequest(&v1.GetCostRequest{RunId: run.Id}))
		if err != nil {
			t.Fatal(err)
		}
		rows = cost.Msg.ByModel
		for _, m := range rows {
			if m.Model == goDeepseek {
				return true
			}
		}
		return false
	})
	found := false
	for _, m := range rows {
		if m.Model == goDeepseek {
			found = true
			// 1M input at $0.15 + 100k output at $0.60 = $0.15 + $0.06.
			if m.ProviderUsd < 0.20 || m.ProviderUsd > 0.22 || m.Usd != 0 {
				t.Errorf("row %+v: want provider_usd ≈ 0.21 and usd 0", m)
			}
		}
	}
	if !found {
		t.Fatalf("no %s row in %v", goDeepseek, rows)
	}
}
