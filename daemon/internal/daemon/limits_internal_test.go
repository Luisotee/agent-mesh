package daemon

import (
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

// An agent at its limit with no conversation id is taken to have none only after the grace: a fresh OpenCode agent
// gets its id from the poll a moment later, and meshd then moves it in that conversation instead of settling it.
func TestALimitedAgentHasNoConversationOnlyAfterTheGrace(t *testing.T) {
	t.Parallel()
	now := time.Now()
	at := func(ago time.Duration) *timestamppb.Timestamp { return timestamppb.New(now.Add(-ago)) }
	for _, tc := range []struct {
		name string
		a    *v1.Agent
		want bool
	}{
		{"no id, limit just now", &v1.Agent{LastActivity: at(2 * time.Second)}, false},
		{"no id, limit a minute ago", &v1.Agent{LastActivity: at(noSessionGrace + time.Second)}, true},
		{"no id and no activity at all", &v1.Agent{}, false},
		{"an id, long ago", &v1.Agent{SessionId: "ses_1", LastActivity: at(time.Hour)}, false},
	} {
		if got := noConversation(tc.a, now); got != tc.want {
			t.Errorf("%s: noConversation = %v, want %v", tc.name, got, tc.want)
		}
	}
}
