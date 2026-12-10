package daemon

import (
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

// What counts as trouble for a reviewer the round waits on, and what must not: a long tool call (a build, a test
// suite) draws its spinner, so a reviewer inside one is not idle however long the hooks are quiet.
func TestMemberTroubleSeparatesAQuietReviewerFromOneInALongToolCall(t *testing.T) {
	t.Parallel()
	now := time.Now()
	ts := func(ago time.Duration) *timestamppb.Timestamp { return timestamppb.New(now.Add(-ago)) }
	ask := &v1.Ask{CreatedAt: ts(time.Hour)}
	member := &v1.AskMember{How: "fresh"}
	cfg := troubleCfg{stuck: 2 * time.Minute, idle: 3 * time.Minute}
	agent := func(state v1.AgentState, activityAgo time.Duration) *v1.Agent {
		return &v1.Agent{State: state, HadTurn: true, CreatedAt: ts(time.Hour), LastActivity: ts(activityAgo)}
	}
	for _, tc := range []struct {
		name    string
		a       *v1.Agent
		outAgo  time.Duration // when its terminal last drew
		want    string
		message string
	}{
		{"working, hooks quiet 10 min, spinner drawing", agent(v1.AgentState_AGENT_STATE_WORKING, 10*time.Minute), time.Second, "", ""},
		{"working, hooks quiet 10 min, nothing drawn for 10 min", agent(v1.AgentState_AGENT_STATE_WORKING, 10*time.Minute), 10 * time.Minute, "idle", "review.idle_after"},
		{"working, quiet only a minute", agent(v1.AgentState_AGENT_STATE_WORKING, time.Minute), time.Minute, "", ""},
		{"at a prompt for 10 min", agent(v1.AgentState_AGENT_STATE_NEEDS_INPUT, 10*time.Minute), 10 * time.Minute, "prompt", "review.stuck_after"},
		{"turn failed a minute ago", agent(v1.AgentState_AGENT_STATE_ERROR, time.Minute), time.Minute, "errored", "its turn failed"},
		{"turn failed just now", agent(v1.AgentState_AGENT_STATE_ERROR, 2*time.Second), 2 * time.Second, "", ""},
		{"idle at its prompt with its work done", agent(v1.AgentState_AGENT_STATE_IDLE, 10*time.Minute), 10 * time.Minute, "", ""},
		{"stopped", agent(v1.AgentState_AGENT_STATE_RETIRED, 10*time.Minute), 10 * time.Minute, "", ""},
	} {
		why, reason := memberTrouble(tc.a, member, ask, cfg, now, now.Add(-tc.outAgo), time.Time{}, false)
		if why != tc.want || (tc.message != "" && !strings.Contains(strings.ToLower(reason), tc.message)) {
			t.Errorf("%s: why=%q reason=%q, want %q (%q)", tc.name, why, reason, tc.want, tc.message)
		}
	}
	// A reviewer that never began is stuck, whatever it draws.
	never := &v1.Agent{State: v1.AgentState_AGENT_STATE_IDLE, CreatedAt: ts(time.Hour), LastActivity: ts(10 * time.Minute)}
	if why, _ := memberTrouble(never, member, ask, cfg, now, now, time.Time{}, false); why != "stuck" {
		t.Errorf("a reviewer with no turn: %q, want stuck", why)
	}
	// With both windows 0 the checks are off.
	if why, _ := memberTrouble(never, member, ask, troubleCfg{}, now, now, time.Time{}, false); why != "" {
		t.Errorf("checks off: %q", why)
	}
}

// A strong-tier review never walks to a free model while a paid one is in its chain; with no paid one it keeps the
// chain as it is.
func TestAStrongReviewsChainDropsFreeModelsWhileAPaidOneIsLeft(t *testing.T) {
	t.Parallel()
	d := &Daemon{rt: &runtime{}}
	d.rt.openCode.freeModels = []string{"opencode/big-pickle"}
	got := d.dropFreeKeepPaid([]string{"opencode/iceman-free", "opencode-go/deepseek-v4.1-flash", "opencode/big-pickle", "opencode/flint-40b-free"}, nil)
	if len(got) != 1 || got[0] != "opencode-go/deepseek-v4.1-flash" {
		t.Errorf("paid kept: %v", got)
	}
	only := []string{"opencode/iceman-free", "opencode/big-pickle"}
	if got := d.dropFreeKeepPaid(only, nil); len(got) != 2 {
		t.Errorf("only free models: %v, want the chain unchanged", got)
	}
	// A paid model the host does not allow is not "a paid one left": the free models stay.
	if got := d.dropFreeKeepPaid([]string{"opencode/iceman-free", "opencode-go/deepseek-v4.1-flash"}, func(string) bool { return false }); len(got) != 2 {
		t.Errorf("no usable paid model: %v, want the chain unchanged", got)
	}
}
