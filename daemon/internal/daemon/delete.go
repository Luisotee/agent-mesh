package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/hook"
	"github.com/Luisotee/agent-mesh/daemon/internal/say"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// DeleteRun forgets an ended run: its agents, messages, events and the rest the store keeps of it, and its folders under
// the state dir. It is refused while an agent of the run has a process (stop the run first), and it never removes work
// from git: the worktrees go through StopRun's removal first, so a worktree with changes, or a branch with commits no
// remote has, stays on disk (listed in the answer) when the host no longer knows it.
//
// The run is checked twice: before the removal, so a live run is refused before anything is touched, and inside the
// write that deletes the rows, so an agent reopened in between is not deleted under its process.
func (d *Daemon) DeleteRun(ctx context.Context, req *connect.Request[v1.DeleteRunRequest]) (*connect.Response[v1.DeleteRunResponse], error) {
	runID := req.Msg.RunId
	out := &v1.DeleteRunResponse{}
	actor := auth.ActorFrom(ctx)
	// A retry of a call that finished gets its first answer, though the run is gone by now.
	if mid := req.Msg.Meta.GetMutationId(); mid != "" && actor != nil {
		if proc, resp, err := d.store.Read(ctx).Mutation(actor.Id, mid); err == nil {
			if proc != agentmeshv1connect.MeshServiceDeleteRunProcedure {
				return nil, reusedMutation(mid, proc) // before anything is removed
			}
			if err := proto.Unmarshal(resp, out); err != nil {
				return nil, err
			}
			return connect.NewResponse(out), nil
		}
	}
	// Before anything is removed, as the write's own check comes after StopRun's removal.
	if err := d.expired(ctx, req.Msg.Meta, d.now()); err != nil {
		return nil, err
	}
	lead, err := d.mayTrust(ctx, byWord)
	if err != nil {
		return nil, err
	}
	r := d.store.Read(ctx)
	if err := d.runEnded(ctx, r, runID); err != nil {
		return nil, err
	}
	title := ""
	if lead != nil {
		root, err := d.runRoot(r, runID)
		if err != nil || projectOf(root) == "" || projectOf(root) != projectOf(lead) {
			return nil, denied("a lead deletes only ended runs of its own project")
		}
		if run, err := r.GetRun(runID); err == nil {
			title = orDefault(plain(run.Title), runID)
		}
		if err := d.takeTrust(ctx, lead); err != nil {
			return nil, err
		}
	}
	// StopRun's removal on an ended run: the ended check is made again inside its locked write, so an agent resumed since
	// the first check refuses the delete before anything is retired or stopped.
	stopped, notStopped, err := d.stopRun(ctx, connect.NewRequest(&v1.StopRunRequest{RunId: runID}), true)
	if err != nil {
		return nil, err
	}
	for _, why := range notStopped {
		// The run is stopped and its clean worktrees are gone by now; its rows and files stay.
		return nil, failedPrecondition("the run was stopped but not deleted: an agent's process could not be stopped (%s)", firstLine(why))
	}
	out.Worktrees = stopped.Msg.Worktrees
	// What the run cost, measured before its rows go: `mesh cost` keeps one total row for it.
	total := d.deletedRunTotal(ctx, runID)
	var agents []string
	if _, err := d.write(ctx, req.Msg.Meta, agentmeshv1connect.MeshServiceDeleteRunProcedure, out, func(tx *store.Tx) error {
		if err := d.runEnded(ctx, tx, runID); err != nil {
			return err
		}
		if err := d.releaseLedTx(tx, runID); err != nil {
			return err
		}
		var err error
		if total != nil {
			total.DeletedAt = timestamppb.New(tx.Now())
			if err := tx.PutDeletedRun(total); err != nil {
				return err
			}
		}
		if err := d.schedulesOffWithRun(tx, runID); err != nil {
			return err
		}
		if agents, err = tx.DeleteRun(runID); err != nil {
			return err
		}
		// A peer that was last asked from this run, or runs in it, no longer has a run or an answers file to point at.
		peers, err := tx.ListPeers("")
		if err != nil {
			return err
		}
		for _, p := range peers {
			if p.LastRun != runID && p.RunningRun != runID {
				continue
			}
			if p.LastRun == runID {
				p.LastRun, p.LastAgent, p.LastAnswers = "", "", ""
			}
			if p.RunningRun == runID {
				p.RunningRun, p.RunningAgent = "", ""
			}
			if err := tx.PutPeer(p); err != nil {
				return err
			}
		}
		_, err = tx.AppendEvent(&v1.Event{RunId: runID, Payload: &v1.Event_RunDeleted{RunDeleted: &v1.RunDeleted{}}})
		return err
	}); err != nil {
		return nil, err
	}
	// The files go after the rows: the rows are the truth, and a folder that could not be removed is only disk to clean.
	d.removeDeletedRunFiles(runID, agents)
	if lead != nil {
		d.tellTrust(ctx, lead, say.Say("{agent} deleted the run {run}", lead.Name, title), say.Say("This can't be undone. Work in git was not touched."), true)
	}
	return connect.NewResponse(out), nil
}

// deletedRunTotal measures what a run cost (its own `mesh cost`) and when it was last active, for the row a delete
// leaves behind. Nil when it can't be measured: the delete goes on without a row, as a cost that can't be read must not
// keep a run from being deleted.
func (d *Daemon) deletedRunTotal(ctx context.Context, runID string) *v1.DeletedRunCost {
	r := d.store.Read(ctx)
	run, err := r.GetRun(runID)
	if err != nil {
		return nil
	}
	res, err := d.GetCost(auth.WithActor(ctx, meshdActor), connect.NewRequest(&v1.GetCostRequest{RunId: runID}))
	if err != nil {
		d.log.Warn("measuring a run's cost before its delete", "run", runID, "err", err)
		return nil
	}
	ended, _ := r.RunLastEventAt(runID)
	t := &v1.DeletedRunCost{RunId: runID, Title: run.Title, CreatedAt: run.CreatedAt, TotalTokens: res.Msg.TotalTokens,
		TotalRead: res.Msg.TotalRead, Usd: res.Msg.Usd, Clis: res.Msg.Clis}
	if !ended.IsZero() {
		t.EndedAt = timestamppb.New(ended)
	}
	return t
}

// removeDeletedRunFiles removes a deleted run's folder and its agents' (token, MCP config), and the run's worktree
// folder when nothing stayed in it. Ids come from the store, but a name that is not one path element is never joined.
func (d *Daemon) removeDeletedRunFiles(runID string, agents []string) {
	one := func(id string) bool { return id != "" && id != "." && id != ".." && filepath.Base(id) == id }
	if !one(runID) {
		return
	}
	for _, p := range []string{d.paths.RunDir(runID)} {
		if err := os.RemoveAll(p); err != nil {
			d.log.Warn("removing a deleted run's folder", "run", runID, "path", p, "err", err)
		}
	}
	d.removeDeletedAgentFiles(agents)
	if err := os.Remove(filepath.Join(d.worktrees(), runID)); err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ENOTEMPTY) {
		d.log.Warn("removing a deleted run's worktree folder", "run", runID, "err", err)
	}
}

// removeDeletedAgentFiles removes deleted agents' folders (token, MCP config) and spools. An id that is not one path
// element is never joined.
func (d *Daemon) removeDeletedAgentFiles(agents []string) {
	for _, id := range agents {
		if id == "" || id == "." || id == ".." || filepath.Base(id) != id {
			continue
		}
		if err := os.RemoveAll(d.paths.Agent(id)); err != nil {
			d.log.Warn("removing a deleted agent's folder", "agent", id, "err", err)
		}
		d.removeShortTemp(context.Background(), id)
		if err := removeAllWritable(d.paths.AgentTemp(id)); err != nil {
			d.log.Warn("removing a deleted agent's temp dir", "agent", id, "err", err)
		}
		// Not while a drain of its spool runs: it would apply what is left to an agent that is gone.
		unlock, lerr := hook.LockSpool(d.paths, id)
		if err := os.RemoveAll(d.paths.Spool(id)); err != nil {
			d.log.Warn("removing a deleted agent's spool", "agent", id, "err", err)
		}
		if lerr == nil {
			unlock()
		}
	}
}

// DeleteAgent forgets an ended agent and the agents it started (and theirs): their rows, messages, events, asks and files,
// after the same worktree removal as StopRun. A run's lead (its root) goes only with its run (DeleteRun). The agent and
// every one under it must have no process (retire them first); an agent locked here cannot be reopened until the delete
// is over, and the check is made again inside the write that deletes the rows.
func (d *Daemon) DeleteAgent(ctx context.Context, req *connect.Request[v1.DeleteAgentRequest]) (*connect.Response[v1.DeleteAgentResponse], error) {
	out := &v1.DeleteAgentResponse{}
	actor := auth.ActorFrom(ctx)
	if mid := req.Msg.Meta.GetMutationId(); mid != "" && actor != nil {
		if proc, resp, err := d.store.Read(ctx).Mutation(actor.Id, mid); err == nil {
			if proc != agentmeshv1connect.MeshServiceDeleteAgentProcedure {
				return nil, reusedMutation(mid, proc)
			}
			if err := proto.Unmarshal(resp, out); err != nil {
				return nil, err
			}
			return connect.NewResponse(out), nil
		}
	}
	if err := d.expired(ctx, req.Msg.Meta, d.now()); err != nil {
		return nil, err
	}
	lead, err := d.mayTrust(ctx, byWord)
	if err != nil {
		return nil, err
	}
	r := d.store.Read(ctx)
	a, err := d.FindAgent(r, actor, req.Msg.Agent)
	if err != nil {
		return nil, err
	}
	if a.Role == v1.AgentRole_AGENT_ROLE_ROOT || a.Bridge {
		return nil, invalid("%s leads its run: delete the run (`mesh delete-run`)", a.Name)
	}
	tree, err := d.agentTree(r, a)
	if err != nil {
		return nil, err
	}
	ids := make([]string, len(tree))
	for i, t := range tree {
		ids[i] = t.Id
	}
	sort.Strings(ids)
	for _, id := range ids { // in id order, as StopRun does, so two deletes cannot wait on each other
		mu := d.agentLock(id)
		mu.Lock()
		defer mu.Unlock()
	}
	// Read again under the locks: a resume or a spawn that landed before them is seen now, on the agent itself too.
	if a, err = d.store.Read(ctx).GetAgent(a.Id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, notFound("no agent %q", req.Msg.Agent)
		}
		return nil, err
	}
	if tree, err = d.agentTree(d.store.Read(ctx), a); err != nil { // an agent started meanwhile, or one that came back
		return nil, err
	}
	if err := d.treeEnded(tree, ids); err != nil {
		return nil, err
	}
	if err := d.takeTrust(ctx, lead); err != nil {
		return nil, err
	}
	for _, t := range tree {
		out.Deleted = append(out.Deleted, t.Name)
		if t.Worktree != "" {
			out.Worktrees = append(out.Worktrees, d.lockedRemoveWorktree(ctx, t.Id, t.Repo, t.Worktree, t.Branch, t.BaseCommit, t.Peer, t.Plain))
		}
	}
	if _, err := d.write(ctx, req.Msg.Meta, agentmeshv1connect.MeshServiceDeleteAgentProcedure, out, func(tx *store.Tx) error {
		self, err := tx.GetAgent(a.Id)
		if err != nil {
			return err
		}
		cur, err := d.agentTree(tx.Reader, self)
		if err != nil {
			return err
		}
		if err := d.treeEnded(cur, ids); err != nil {
			return err
		}
		if err := tx.DeleteAgents(a.RunId, ids); err != nil {
			return err
		}
		_, err = tx.AppendEvent(&v1.Event{RunId: a.RunId, Payload: &v1.Event_AgentsDeleted{AgentsDeleted: &v1.AgentsDeleted{AgentIds: ids}}})
		return err
	}); err != nil {
		return nil, err
	}
	d.removeDeletedAgentFiles(ids)
	if lead != nil {
		d.tellTrust(ctx, lead, say.Say("{agent} deleted the agent {deleted}", lead.Name, strings.Join(out.Deleted, ", ")), say.Say("This can't be undone. Work in git was not touched."), true)
	}
	return connect.NewResponse(out), nil
}

// agentTree is an agent and every agent under it (the ones it started, and theirs) in its run.
func (d *Daemon) agentTree(r store.Reader, a *v1.Agent) ([]*v1.Agent, error) {
	all, err := r.ListAgents(a.RunId)
	if err != nil {
		return nil, err
	}
	in := map[string]bool{a.Id: true}
	tree := []*v1.Agent{a}
	for grew := true; grew; { // children, then theirs, until nothing more joins
		grew = false
		for _, c := range all {
			if !in[c.Id] && in[c.ParentId] {
				in[c.Id] = true
				tree = append(tree, c)
				grew = true
			}
		}
	}
	return tree, nil
}

// treeEnded refuses a delete of agents with a process (or a mirror still running on another host), and of ones not in
// the set that was locked (an agent started under it meanwhile).
func (d *Daemon) treeEnded(tree []*v1.Agent, locked []string) error {
	held := map[string]bool{}
	for _, id := range locked {
		held[id] = true
	}
	for _, t := range tree {
		if hasProcess(t) || t.RemoteId != "" && t.State != v1.AgentState_AGENT_STATE_RETIRED {
			return failedPrecondition("%s is still running: retire it first", t.Name)
		}
		if !held[t.Id] {
			return failedPrecondition("%s was started meanwhile: try again", t.Name)
		}
	}
	return nil
}

// runEnded checks that a run exists and none of its agents has a process, or is to get one (a reopen pending).
func (d *Daemon) runEnded(_ context.Context, r interface {
	GetRun(string) (*v1.Run, error)
	ListAgents(string) ([]*v1.Agent, error)
}, runID string) error {
	if _, err := r.GetRun(runID); errors.Is(err, store.ErrNotFound) {
		return notFound("no run %q", runID)
	} else if err != nil {
		return err
	}
	agents, err := r.ListAgents(runID)
	if err != nil {
		return err
	}
	for _, a := range agents {
		if hasProcess(a) {
			return failedPrecondition("%s is still running: stop the run first", a.Name)
		}
	}
	return nil
}

// pruneEndedRunsPass deletes the closed runs whose newest event is older than `housekeeping.prune_ended_runs_days`, one
// after another, through DeleteRun (so a run with a process, or a worktree to keep, is handled as a delete by hand is).
// A run the delete refuses is left and tried at the next pass.
func (d *Daemon) pruneEndedRunsPass(ctx context.Context) {
	days, err := d.settingInt(d.store.Read(ctx), "housekeeping.prune_ended_runs_days")
	if err != nil || days <= 0 {
		return
	}
	cutoff := d.now().Add(-time.Duration(days) * 24 * time.Hour)
	r := d.store.Read(ctx)
	runs, err := r.ListRuns(true)
	if err != nil {
		return
	}
	keep, err := scheduleHomes(r)
	if err != nil {
		return
	}
	for _, run := range runs {
		if ctx.Err() != nil {
			return
		}
		if run.Status != v1.RunStatus_RUN_STATUS_CLOSED || run.Setup || keep[run.Id] {
			continue // the chat an app from before General calls its Operator was promised to stay
		}
		last, err := r.RunLastEventAt(run.Id)
		if err != nil || last.IsZero() || last.After(cutoff) {
			continue
		}
		if _, err := d.DeleteRun(auth.WithActor(ctx, meshdActor), connect.NewRequest(&v1.DeleteRunRequest{RunId: run.Id})); err != nil {
			d.log.Info("an ended run was not deleted", "run", run.Id, "err", firstLine(err.Error()))
			continue
		}
		d.log.Info("deleted an ended run", "run", run.Id, "title", run.Title, "older_than_days", days)
	}
}
