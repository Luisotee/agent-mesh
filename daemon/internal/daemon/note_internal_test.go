package daemon

import (
	"strings"
	"testing"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

// The note that tells an agent how to get an exclusive server back must fit what the daemon accepts: `mesh tools add`
// is a Claude agent's own action, while an OpenCode agent's launch config changes only on a restart, and a running
// agent cannot resume itself — so it asks its parent.
func TestBringBackNoteFitsTheKind(t *testing.T) {
	t.Parallel()
	claude := &v1.Agent{Name: "shop-api-fix", Kind: "claude"}
	if got := bringBackNote(claude, "playwright"); !strings.Contains(got, "mesh tools add playwright") {
		t.Errorf("a claude agent's note = %q", got)
	}
	for _, kind := range []string{"opencode"} {
		a := &v1.Agent{Name: "shop-api-ui", Kind: kind}
		got := bringBackNote(a, "playwright")
		if !strings.Contains(got, "mesh resume shop-api-ui --mcp playwright") || !strings.Contains(got, "parent") {
			t.Errorf("a %s agent's note = %q", kind, got)
		}
		if strings.Contains(got, "mesh tools add") {
			t.Errorf("a %s agent is told to run `mesh tools add`, which is Claude's: %q", kind, got)
		}
	}
}
