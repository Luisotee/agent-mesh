package daemon

import (
	"context"
	"strings"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// RecordDeploy appends a Deployed event: "this repository went to this host". Only an event schedule of kind
// DEPLOYED reads it (`fireScheduleEvents`), so it starts nothing by itself, and a schedule's own caps (the rolling-day
// limit, the quota reserve, the agent cap) bound what a spam of reports can start.
func (d *Daemon) RecordDeploy(ctx context.Context, req *connect.Request[v1.RecordDeployRequest]) (*connect.Response[v1.RecordDeployResponse], error) {
	m := req.Msg
	host := strings.TrimSpace(m.Host)
	if !slugRE.MatchString(host) {
		return nil, invalid("host %q: the host's name in the knowledge store (lowercase letters, digits and dashes)", m.Host)
	}
	if strings.TrimSpace(m.Repo) == "" {
		return nil, invalid("name the repository that was deployed (--repo)")
	}
	top, err := d.repoTop(ctx, strings.TrimSpace(m.Repo))
	if err != nil {
		return nil, err
	}
	if main := mainCheckout(top); main != "" {
		top = main // a worker reports from its own worktree: the schedule names the repo's main checkout
	}
	runID := ""
	if a := auth.ActorFrom(ctx); a != nil {
		runID = a.RunId // an agent's report carries its run, so a schedule may be narrowed to one
	}
	out := &v1.RecordDeployResponse{}
	_, err = d.write(ctx, m.Meta, agentmeshv1connect.MeshServiceRecordDeployProcedure, out, func(t *store.Tx) error {
		_, err := t.AppendEvent(&v1.Event{RunId: runID, Payload: &v1.Event_Deployed{Deployed: &v1.Deployed{Repo: top, Host: host}}})
		return err
	})
	return connect.NewResponse(out), err
}
