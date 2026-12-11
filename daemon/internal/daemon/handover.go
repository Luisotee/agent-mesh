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
	slug, err := execSlug(r, planner)
	if err != nil {
		return nil, err
	}
	parentID := executorParent(r, planner)
	task := fmt.Sprintf("Direct task (no plan): execute the approved plan in `%s`. Follow its steps in order; a step you "+
		"can't carry out as written: `mesh send planner --type question --body …` (your planner wrote the plan and "+
		"answers; it can't edit). Report to your parent as usual.", path)
	if extra := strings.TrimSpace(m.Body); extra != "" {
		task += "\n\n" + extra
	}
	exec, err := d.spawnSuccessor(ctx, m.Meta, planner, slug, m.Kind, m.Tier, m.Model, m.Effort, planner.BaseCommit, task, "", m.Reviews, m.Security || planner.Security)
	if err != nil {
		return nil, err
	}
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

// execSlug is a successor's unique slug: the predecessor's own plus -exec (or -exec-2, … when taken).
func execSlug(r store.Reader, pred *v1.Agent) (string, error) {
	base := strings.TrimPrefix(pred.Name, filepath.Base(pred.Repo)+"-")
	slug := base + "-exec"
	for i := 2; ; i++ {
		name := filepath.Base(pred.Repo) + "-" + slug
		found, err := r.AgentsNamed(pred.RunId, name)
		if err != nil {
			return "", err
		}
		if len(found) == 0 {
			return slug, nil
		}
		slug = fmt.Sprintf("%s-exec-%d", base, i)
	}
}

// executorParent is who a successor reports to: its predecessor's parent, or the run's live root for a device's
// spawn (which has no parent).
func executorParent(r store.Reader, pred *v1.Agent) string {
	parentID := pred.ParentId
	if parentID == "" {
		if agents, err := r.ListAgents(pred.RunId); err == nil {
			for _, x := range agents {
				if x.Role == v1.AgentRole_AGENT_ROLE_ROOT && x.State != v1.AgentState_AGENT_STATE_RETIRED {
					parentID = x.Id
					break
				}
			}
		}
	}
	return parentID
}

// spawnSuccessor starts the linked successor worker both hand-over paths spawn: a new worker in the predecessor's
// run and repo, from base, with task as its first task. Which tier, model or effort it runs on is the spawn's own
// pick when none is named.
func (d *Daemon) spawnSuccessor(ctx context.Context, meta *v1.RequestMeta, pred *v1.Agent, slug, kind, tier, model, effort, base, task, why, reviews string, security bool) (*v1.Agent, error) {
	res, err := d.SpawnAgent(ctx, connect.NewRequest(&v1.SpawnAgentRequest{
		Meta: meta, RunId: pred.RunId, Repo: pred.Repo, Slug: slug, Role: v1.AgentRole_AGENT_ROLE_WORKER,
		Kind: kind, Tier: tier, Model: model, Effort: effort, Base: base, Task: task, Why: why,
		About: pred.About, Reviews: reviews, Security: security,
	}))
	if err != nil {
		return nil, err
	}
	return res.Msg.Agent, nil
}

// lastTaskBody is the newest task body an agent was given: what a successor taking its work over starts from.
func lastTaskBody(r store.Reader, a *v1.Agent) string {
	msgs, err := r.RunMessages(a.RunId, "", -1) // -1: no limit
	if err != nil {
		return ""
	}
	body := ""
	for _, m := range msgs {
		if m.ToId == a.Id && m.Type == v1.MessageType_MESSAGE_TYPE_TASK {
			body = m.Body
		}
	}
	return body
}

// switchExecuting moves a worker that is not planning to another CLI: a successor on the new CLI starts from its
// branch head, and the predecessor is retired in the same write that links the two (its process stopped after, by
// finishRetire). Refused while its worktree is dirty (uncommitted work would not carry over) or while helpers it
// spawned are still running (they would strand on a retired parent).
func (d *Daemon) switchExecuting(ctx context.Context, actor *v1.Actor, pred *v1.Agent, target string, m *v1.SwitchAgentRequest) (*connect.Response[v1.SwitchAgentResponse], error) {
	if stopped(pred) {
		return nil, failedPrecondition("%s has stopped: resume it (same CLI) before moving it to another CLI", pred.Name)
	}
	r := d.store.Read(ctx)
	if hs, err := helpersOf(r, pred); err != nil {
		return nil, err
	} else if len(hs) > 0 {
		names := make([]string, 0, len(hs))
		for _, h := range hs {
			names = append(names, h.Name)
		}
		return nil, failedPrecondition("%s still has %s running: let them finish, then switch it (a successor cannot take over its reviewers or askers)", pred.Name, strings.Join(names, ", "))
	}
	head := pred.BaseCommit
	if pred.Worktree != "" {
		status, err := gitRO(ctx, pred.Worktree, "status", "--porcelain")
		if err != nil {
			return nil, err
		}
		if files := nonEmpty(strings.Split(status, "\n")); len(files) > 0 {
			shown := files
			suffix := ""
			if len(files) > 5 {
				shown = files[:5]
				suffix = fmt.Sprintf(", … and %d more", len(files)-5)
			}
			return nil, failedPrecondition("%s's worktree %s is dirty (%s%s): commit its work first, then switch it; uncommitted work would not carry to its successor",
				pred.Name, pred.Worktree, strings.Join(shown, ", "), suffix)
		}
		if h, herr := gitRO(ctx, pred.Worktree, "rev-parse", "HEAD"); herr == nil && h != "" {
			head = h
		}
	}
	if head == "" {
		return nil, failedPrecondition("%s has no commit to start its successor from: switch it same-CLI instead", pred.Name)
	}
	slug, err := execSlug(r, pred)
	if err != nil {
		return nil, err
	}
	parentID := executorParent(r, pred)
	task := fmt.Sprintf("Direct task (no plan): you take over from %s (%s/%s), which has been switched mid-conversation to "+
		"another CLI (%s) and retired. Start from its committed work at %s; its transcript and messages stay readable in "+
		"this run. Report to your parent as usual.", pred.Name, pred.Kind, orDefaultModel(pred.Model), target, head)
	if pred.About != "" {
		task += "\n\nWhat it was for: " + pred.About
	}
	if plan := filepath.Join(d.paths.RunDir(pred.RunId), "plans", pred.Name+".md"); fileExists(plan) {
		task += fmt.Sprintf("\n\nIts plan is in `%s`.", plan)
	}
	if body := lastTaskBody(r, pred); strings.TrimSpace(body) != "" {
		task += "\n\nIts last task was:\n\n" + body
	}
	exec, err := d.spawnSuccessor(ctx, m.Meta, pred, slug, target, m.Tier, m.Model, m.Effort, head, task, m.Why, pred.ReviewBy, pred.Security)
	if err != nil {
		return nil, err
	}
	out := &v1.SwitchAgentResponse{CacheLost: true}
	// Link the two and retire the predecessor in one write. A predecessor that itself executes a planner's plan
	// hands that link on: its planner now points at the successor.
	err = d.store.Write(ctx, actor, "", func(tx *store.Tx) error {
		p, err := tx.GetAgent(pred.Id)
		if err != nil {
			return err
		}
		e, err := tx.GetAgent(exec.Id)
		if err != nil {
			return err
		}
		p.ExecutorId = e.Id
		e.PlannerId = p.Id
		if e.ParentId == "" {
			if parentID != "" {
				e.ParentId = parentID
			} else {
				e.ParentId = p.ParentId
			}
		}
		if err := tx.PutAgent(e); err != nil {
			return err
		}
		changed, err := d.retireTx(tx, p, "switched to "+e.Name+" on "+e.Kind)
		if err != nil {
			return err
		}
		if !changed {
			if err := tx.PutAgent(p); err != nil { // already stopped: retireTx put nothing, the link still lands
				return err
			}
		}
		if p.PlannerId != "" {
			if pl, perr := tx.Reader.GetAgent(p.PlannerId); perr == nil {
				e.PlannerId = pl.Id
				pl.ExecutorId = e.Id
				if err := tx.PutAgent(pl); err != nil {
					return err
				}
				if err := tx.PutAgent(e); err != nil {
					return err
				}
			}
		}
		out.Agent = d.view(p)
		out.Executor = d.view(e)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if err := d.finishRetire(ctx, pred.Id); err != nil {
		return nil, err
	}
	return connect.NewResponse(out), nil
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
