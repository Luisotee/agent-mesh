package daemon_test

import (
	"context"
	"testing"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// mesh usage carries OpenCode Go's windows and the free models' recent hits.
func TestUsageShowsGoWindowsAndFreeHits(t *testing.T) {
	t.Parallel()
	w := startReopen(t, fastPass)
	ctx := context.Background()
	writeGoMeter(t, w.state, 37)
	now := time.Now()
	if err := w.d.Store().Write(ctx, nil, "", func(tx *store.Tx) error {
		if err := tx.AddModelLimitHit(opencode.Kind, "opencode/deepseek-v4.1-flash-free", now.Add(-2*time.Hour), now.Add(4*time.Hour), 0); err != nil {
			return err
		}
		return tx.AddModelLimitHit(opencode.Kind, "opencode/deepseek-v4.1-flash-free", now.Add(-time.Hour), now.Add(5*time.Hour), 0)
	}); err != nil {
		t.Fatal(err)
	}
	u, err := w.device.Mesh.GetUsage(ctx, connect.NewRequest(&v1.GetUsageRequest{Refresh: true}))
	if err != nil {
		t.Fatal(err)
	}
	if len(u.Msg.Go) != 3 || u.Msg.Go[0].Key != "rolling" || u.Msg.Go[0].Used != 37 || u.Msg.Go[0].Label != "5h" {
		t.Fatalf("Go windows = %v", u.Msg.Go)
	}
	if u.Msg.GoSource == "" || u.Msg.GoFetchedAt == nil {
		t.Errorf("Go source/fetched = %q %v", u.Msg.GoSource, u.Msg.GoFetchedAt)
	}
	if len(u.Msg.FreeLimits) != 1 || u.Msg.FreeLimits[0].Model != "opencode/deepseek-v4.1-flash-free" || u.Msg.FreeLimits[0].Hits != 2 {
		t.Fatalf("free limits = %v", u.Msg.FreeLimits)
	}
}
