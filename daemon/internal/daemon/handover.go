package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// handOver approves a plan onto an executor of another CLI (ApproveAgent --kind): the planner is not reopened or
// retired; it stays in its plan phase (read-only) and answers the executor's questions. The executor is a new worker
// on its own worktree and branch from the planner's base commit, with the plan file named in its direct task.

func (d *Daemon) handOver(ctx context.Context, actor *v1.Actor, planner *v1.Agent, m *v1.ApproveAgentRequest) (*connect.Response[v1.ApproveAgentResponse], error) {
	if m.KeepModel {
		return nil, invalid("--keep-model executes on the planning model: it goes with approving the planner itself, not --kind")
	}
	// A planner the idle pass retired while its plan waited stays retired: its executor's question wakes it.
	if stopped(planner) && !d.retiredAwaitingPlan(d.store.Read(ctx), planner) {
		return nil, failedPrecondition("%s has stopped: resume it, then approve its plan", planner.Name)
	}
	if planner.Phase != v1.AgentPhase_AGENT_PHASE_PLANNING {
		return nil, failedPrecondition("%s is not planning (phase %s): a hand-over approves a plan in its plan phase",
			planner.Name, strings.ToLower(strings.TrimPrefix(planner.Phase.String(), "AGENT_PHASE_")))
	}
	r := d.store.Read(ctx)
	rep, err := lastReport(r, planner)
	if err != nil {
		return nil, err
	}
	if rep == nil || rep.Type != v1.MessageType_MESSAGE_TYPE_PLAN {
		return nil, failedPrecondition("%s has no plan to hand over: it has sent no plan since its last task or answer", planner.Name)
	}
	// The plan file the executor reads: the planner's own if it wrote one, else the plan report's body.
	dir := filepath.Join(d.paths.RunDir(planner.RunId), "plans")
	path := filepath.Join(dir, planner.Name+".md")
	if _, err := os.Stat(path); err != nil {
		if merr := os.MkdirAll(dir, 0o755); merr != nil {
			return nil, failedPrecondition("writing the plan file %s: %v", path, merr)
		}
		if werr := os.WriteFile(path, []byte(rep.Body), 0o644); werr != nil {
			return nil, failedPrecondition("writing the plan file %s: %v", path, werr)
		}
	}
	// A unique slug: the planner's own plus -exec (or -exec-2, … when that name is taken).
	base := strings.TrimPrefix(planner.Name, filepath.Base(planner.Repo)+"-")
	slug := base + "-exec"
	for i := 2; ; i++ {
		name := filepath.Base(planner.Repo) + "-" + slug
		found, ferr := r.AgentsNamed(planner.RunId, name)
		if ferr != nil {
			return nil, ferr
		}
		if len(found) == 0 {
			break
		}
		slug = fmt.Sprintf("%s-exec-%d", base, i)
	}
	parentID := planner.ParentId
	if parentID == "" {
		if agents, lerr := r.ListAgents(planner.RunId); lerr == nil {
			for _, x := range agents {
				if x.Role == v1.AgentRole_AGENT_ROLE_ROOT && x.State != v1.AgentState_AGENT_STATE_RETIRED {
					parentID = x.Id
					break
				}
			}
		}
	}
	task := fmt.Sprintf("Direct task (no plan): execute the approved plan in `%s`. Follow its steps in order; a step you "+
		"can't carry out as written: `mesh send planner --type question --body …` (your planner wrote the plan and "+
		"answers; it can't edit). Report to your parent as usual.", path)
	if extra := strings.TrimSpace(m.Body); extra != "" {
		task += "\n\n" + extra
	}
	res, err := d.SpawnAgent(ctx, connect.NewRequest(&v1.SpawnAgentRequest{
		Meta: m.Meta, RunId: planner.RunId, Repo: planner.Repo, Slug: slug, Role: v1.AgentRole_AGENT_ROLE_WORKER,
		Kind: m.Kind, Tier: m.Tier, Model: m.Model, Effort: m.Effort, Base: planner.BaseCommit, Task: task,
		About: planner.About, Reviews: m.Reviews, Security: m.Security || planner.Security,
	}))
	if err != nil {
		return nil, err
	}
	exec := res.Msg.Agent
	out := &v1.ApproveAgentResponse{Executor: exec}
	// Link the two and tell the planner, in one write. A device's spawn has no parent: the executor reports to the
	// planner's parent, as the plan says.
	err = d.store.Write(ctx, actor, "", func(tx *store.Tx) error {
		p, err := tx.GetAgent(planner.Id)
		if err != nil {
			return err
		}
		e, err := tx.GetAgent(exec.Id)
		if err != nil {
			return err
		}
		already := p.ExecutorId == e.Id
		p.ExecutorId = e.Id
		e.PlannerId = p.Id
		if e.ParentId == "" {
			if parentID != "" {
				e.ParentId = parentID
			} else {
				e.ParentId = p.ParentId
			}
		}
		if err := tx.PutAgent(p); err != nil {
			return err
		}
		if err := tx.PutAgent(e); err != nil {
			return err
		}
		if !already {
			info := fmt.Sprintf("Your plan was handed to %s (%s/%s). Stay read-only. Answer its questions with "+
				"`mesh send %s --type answer`; nothing else is needed from you.", e.Name, e.Kind, orDefaultModel(e.Model), e.Name)
			if out.Message, err = storeMessage(tx, p, v1.MessageType_MESSAGE_TYPE_INFO, info); err != nil {
				return err
			}
		}
		out.Agent = d.view(p)
		out.Executor = d.view(e) // the linked record (the spawn's response predates the link)
		return err
	})
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(out), nil
}
