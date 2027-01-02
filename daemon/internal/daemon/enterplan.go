package daemon

// EnterPlan (`mesh plan`) is how a direct worker puts itself into planning midway, when its task turns out to
// need a plan after all: the lead asked for direct execution, and the worker alone knows it should not edit yet.
// It tightens permissions only (PLANNING under the deny list, on a planner's pick at the tier named, `strong` by
// default) and never loosens them, so a worker may enter it on itself alone; a root or device may name its
// worker. On the worker's own CLI it reopens the same conversation (Case A). Only when that CLI cannot reach
// the host's top plan pick, the worktree is clean at its base and nothing of the worker's would be stranded
// does the planning hand over to a successor planner on the CLI that can (Case B); every other doubt stays
// in its own conversation. The pick, the limits and the edit block are the daemon's, before any adapter, so
// it is the same on every CLI.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/ids"
	"github.com/Luisotee/agent-mesh/daemon/internal/routing"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// plansUnderList is whether an agent plans, or comes back to plan, under the edit block.
func plansUnderList(a *v1.Agent) bool {
	_, _, deny := target(a)
	return a.Phase == v1.AgentPhase_AGENT_PHASE_PLANNING && deny
}

// spawnPlanNote tells a spawn's caller that the worker plans first. Empty for a direct start.
func spawnPlanNote(a *v1.Agent) string {
	if a == nil || a.Phase != v1.AgentPhase_AGENT_PHASE_PLANNING {
		return ""
	}
	return "planned: it plans first with edits blocked (as `--plan`); `mesh approve` starts the build"
}

// planModeSubmitHint is how a planner submits its plan, naming its CLI's own plan mode where the host has one
// on (`plan_mode.<kind>`), as `replanNote`'s task carries it.
func (d *Daemon) planModeSubmitHint(r store.Reader, a *v1.Agent) string {
	s := "Send the plan with `mesh send parent --type plan`, then end your turn and wait for the answer."
	if d.planModeFor(r, a.Kind) {
		switch a.Kind {
		case "claude":
			s += " In Claude Code's plan mode, calling ExitPlanMode with the plan sends it to your parent for you: end your turn after it."
		case "agy":
			s += " In agy's plan mode, calling `write_file` on the plan artifact with `ArtifactMetadata.RequestFeedback: true` sends it to your parent for you: end your turn after it."
		}
	}
	return s
}

// EnterPlan puts a direct worker into planning, covered at the top of this file.
func (d *Daemon) EnterPlan(ctx context.Context, req *connect.Request[v1.EnterPlanRequest]) (*connect.Response[v1.EnterPlanResponse], error) {
	m := req.Msg
	actor := auth.ActorFrom(ctx)
	tier := strings.TrimSpace(m.Tier)
	if tier == "" {
		tier = "strong" // entering planning midway means the task grew: plan at the planning tier unless told otherwise
	}
	switch tier {
	case "light", "mid", "strong":
	case "top":
		if actor.GetClass() == v1.ActorClass_ACTOR_CLASS_WORKER {
			return nil, invalid("a worker cannot plan on `top`: name light, mid or strong (its lead can re-plan it on `top` with `mesh send --plan --tier top`)")
		}
	default:
		return nil, invalid("tier %q: light, mid, strong or top", m.Tier)
	}
	r0 := d.store.Read(ctx)
	a0, err := d.resolveTargetAgent(r0, actor, strings.TrimSpace(m.Agent))
	if err != nil {
		return nil, err
	}
	if err := canAccessTools(actor, a0, true); err != nil {
		return nil, err
	}
	switch {
	case a0.Role != v1.AgentRole_AGENT_ROLE_WORKER:
		return nil, invalid("%s is not a worker: only a worker enters planning with `mesh plan`", a0.Name)
	case a0.Plain:
		return nil, invalid("%s is a plain agent (your own conversation): it has no plan phase", a0.Name)
	case a0.Peer:
		return nil, failedPrecondition("%s is a peer's agent: it does not enter planning here", a0.Name)
	case a0.RemoteId != "":
		return nil, failedPrecondition("%s runs on another host: run `mesh plan` there, in its own terminal", a0.Name)
	case plansUnderList(a0):
		return nil, failedPrecondition("%s is already planning under the deny list: send its plan, or wait for the answer", a0.Name)
	}
	// A stopped worker has no turn to reopen: it enters planning stored, and comes back to plan at its next
	// resume (replanPhase away, as a re-plan a stopped worker could not take up yet does below).
	if stopped(a0) {
		out := &v1.EnterPlanResponse{}
		_, err := d.write(ctx, m.Meta, agentmeshv1connect.MeshServiceEnterPlanProcedure, out, func(tx *store.Tx) error {
			a, gerr := tx.GetAgent(a0.Id)
			if gerr != nil {
				return gerr
			}
			if plansUnderList(a) {
				return failedPrecondition("%s is already planning under the deny list", a.Name)
			}
			if !stopped(a) { // resumed since the snapshot above: the live path below is the one that fits it now
				return failedPrecondition("%s started again while its plan entry was being stored: call `mesh plan` again", a.Name)
			}
			model, eff, perr := d.replanPhase(tx, a, tier, "", true)
			if perr != nil {
				return perr
			}
			if a.PendingReopen != nil {
				// A resume already on its way would relaunch on the stale direct pick (`target` reads the
				// pending reopen first): rewrite it as the planning reopen, its account and reason kept.
				p := a.PendingReopen
				if _, perr := requestReopenOn(tx, a, model, eff, true, p.Why, p.Reason, p.Account); perr != nil {
					return perr
				}
			}
			if perr := tx.PutAgent(a); perr != nil {
				return perr
			}
			out.Agent, out.Note = d.view(a), enterPlanNote(a, m, "")
			return nil
		})
		if err != nil {
			return nil, err
		}
		return connect.NewResponse(out), nil
	}
	// Learn its conversation id before the write lock, as AddTools does: the reopen needs it.
	d.learnSession(ctx, actor, a0.Id, func(a *v1.Agent) bool { return a.Id == a0.Id && !stopped(a) })
	// Case B (another CLI's planner) only when this CLI cannot reach the host's top plan pick and nothing
	// would be stranded: a clean worktree still at its base, no helpers running, no account pin or launch
	// flags of its own. Any doubt stays in its own conversation (Case A).
	if planCLI, ok := d.planHandOverCLI(ctx, a0, tier); ok {
		if out, herr := d.enterPlanHandOver(ctx, actor, a0, planCLI, tier, m); herr == nil {
			return out, nil
		} else {
			d.log.Info("mesh plan hand-over fell back to its own CLI", "agent", a0.Name, "err", herr.Error())
		}
	}
	// Case A: reopen its own conversation into planning, as a re-plan does (replanTask), carrying the
	// findings it brought and telling it to stop and plan.
	mu := d.agentLock(a0.Id)
	mu.Lock()
	defer mu.Unlock()
	out := &v1.EnterPlanResponse{}
	_, err = d.write(ctx, m.Meta, agentmeshv1connect.MeshServiceEnterPlanProcedure, out, func(tx *store.Tx) error {
		a, gerr := tx.GetAgent(a0.Id)
		if gerr != nil {
			return gerr
		}
		if plansUnderList(a) {
			return failedPrecondition("%s is already planning under the deny list: send its plan, or wait for the answer", a.Name)
		}
		cm, ce, cd := target(a)
		model, eff, perr := d.replanPhase(tx, a, tier, "", false)
		if perr != nil {
			return perr
		}
		if model != cm || eff != ce || !cd {
			rv, rerr := requestReopen(tx, a, model, eff, true, "mesh plan", strings.TrimSpace(m.Why))
			if rerr != nil {
				return rerr
			}
			out.Reopen = rv
		}
		carry := "You called `mesh plan`: you are back in your plan phase now, and your worktree is read-only " +
			"until your parent approves. Stop here and end your turn without editing; when this conversation " +
			"reopens you will keep planning in it. Research the task, write the plan (PLAN_TEMPLATE.md), run " +
			"`check-plan`, change nothing before the answer is `approved`."
		if why := strings.TrimSpace(m.Why); why != "" {
			carry += " Why it needs a plan: " + why
		}
		if next := strings.TrimSpace(m.Next); next != "" {
			carry += " What to plan: " + next
		}
		carry += " " + d.planModeSubmitHint(tx.Reader, a)
		if _, terr := tellTx(tx, a, carry); terr != nil {
			return terr
		}
		// Its parent is told it is reopening into planning and its report is still owed, as AddTools tells
		// it: a `wait` that rings nobody, so the parent does not read the silence as a finished task.
		if tx.Actor.GetId() == a.Id && a.ParentId != "" {
			if parent, perr := tx.GetAgent(a.ParentId); perr == nil {
				wait := &v1.Message{Id: ids.New("m", 10), RunId: a.RunId, From: tx.Actor, ToId: parent.Id, ToName: parent.Name,
					Type: v1.MessageType_MESSAGE_TYPE_WAIT, WaitOn: waitOnJob,
					Body:      fmt.Sprintf("%s: entered planning by `mesh plan` on %s at tier %s; its plan report is still to come.", a.Name, routePickName(a.Kind, model), tier),
					CreatedAt: tsOf(tx.Now()), DeliveredAt: tsOf(tx.Now())}
				if perr := tx.PutMessage(wait); perr != nil {
					return perr
				}
				if _, perr := tx.AppendEvent(&v1.Event{RunId: a.RunId, AgentId: parent.Id,
					Payload: &v1.Event_MessageSent{MessageSent: &v1.MessageSent{Message: wait}}}); perr != nil {
					return perr
				}
			} else if !errors.Is(perr, store.ErrNotFound) {
				return perr
			}
		}
		if perr := tx.PutAgent(a); perr != nil {
			return perr
		}
		out.Agent, out.Note = d.view(a), enterPlanNote(a, m, model)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(out), nil
}

// enterPlanNote is the answer's line for a worker that entered planning in its own conversation (model set)
// or stored for its next resume (model empty), at the tier it plans on.
func enterPlanNote(a *v1.Agent, m *v1.EnterPlanRequest, model string) string {
	if model == "" {
		return fmt.Sprintf("%s is planning from its next resume: it comes back under the deny list on its planner's pick; `mesh approve` starts the build", a.Name)
	}
	return fmt.Sprintf("%s is planning now on %s with edits blocked until `mesh approve`: end your turn without editing, and plan when the conversation reopens", a.Name, routePickName(a.Kind, model))
}

// planHandOverCLI is the CLI a worker's planning hands over to, when it may: the CLI of the host's top plan
// pick at the tier, when that is not the worker's own CLI, its worktree is clean still at its base commit
// (nothing committed past it for a successor to lose), no helpers are running, and no pin of its own (an
// account, launch flags or a profile) would not carry. ok is false for every other case.
func (d *Daemon) planHandOverCLI(ctx context.Context, a *v1.Agent, tier string) (string, bool) {
	// An executor of an approved plan stays in its own conversation (case A): handing it over here would
	// orphan its planner, whose ExecutorId points at the retired executor with no link to the successor.
	// A worker on a hand-named model or effort (pinned) likewise stays where it was put.
	if a.Worktree == "" || a.BaseCommit == "" || a.AccountPinned || a.Pinned || a.PlannerId != "" || a.Profile != "" || a.ExecProfile != "" || launchPins(a.LaunchArgs) {
		return "", false
	}
	files, head, err := worktreeState(ctx, a.Worktree)
	if err != nil || len(files) > 0 || head != a.BaseCommit {
		return "", false
	}
	if hs, herr := helpersOf(d.store.Read(ctx), a); herr != nil || len(hs) > 0 {
		return "", false
	}
	r := d.store.Read(ctx)
	ln := d.leanFor(r, a.RunId, a.Repo)
	job := routing.Job{Kind: routing.Plan, Level: levelOfTier(tier), NamedOnly: tier == "top"}
	if job.Level != routing.Strong {
		job.Band = ln.band
	}
	d.warmOpenCodeModels(ctx, opencode.Kind)
	ranked, _ := d.rankedCandidates(ctx, r, job, "", a.Repo, ln)
	paidOnly := d.holdsPrivate(r, a)
	seen := map[string]bool{}
	top := ""
	for _, c := range ranked {
		if seen[c.CLI] {
			continue
		}
		seen[c.CLI] = true
		if paidOnly && c.CLI == opencode.Kind && c.Free {
			continue
		}
		if off, _ := d.kindFiltered(r, c.CLI, "plan"); off || !d.usableCLI(c.CLI) {
			continue
		}
		top = c.CLI
		break
	}
	if top == "" || top == a.Kind {
		return "", false
	}
	return top, true
}

// enterPlanHandOver is Case B: a successor planner on the CLI that plans best starts from the worker's base,
// the worker is retired in the same write that links the two, and its process stops after the answer (its
// own `mesh plan` call must return first), in the background.
func (d *Daemon) enterPlanHandOver(ctx context.Context, actor *v1.Actor, pred *v1.Agent, planCLI, tier string, m *v1.EnterPlanRequest) (*connect.Response[v1.EnterPlanResponse], error) {
	r := d.store.Read(ctx)
	slug, err := d.execSlug(r, pred)
	if err != nil {
		return nil, err
	}
	parentID := executorParent(r, pred)
	intro := fmt.Sprintf("You take over from %s (%s/%s) as its planner: it called `mesh plan` midway because its task turned out to need a plan, and planning on %s picks a better model than its own CLI (%s) can reach at tier %s, so it hands the planning to you and is retired. Its worktree is clean at its base: nothing of its work is past that commit. Plan its task below and report `plan` to your parent as usual; change no code before the answer is `approved`.",
		pred.Name, pred.Kind, orDefaultModel(pred.Model), planCLI, pred.Kind, tier)
	if why := strings.TrimSpace(m.Why); why != "" {
		intro += "\nWhy it needs a plan: " + why
	}
	if next := strings.TrimSpace(m.Next); next != "" {
		intro += "\nWhat to plan: " + next
	}
	task := d.takeoverTask(r, pred, intro)
	task += "\n\n" + d.planModeSubmitHint(r, &v1.Agent{Kind: planCLI})
	// The successor spawns in its parent's name (or the daemon's, as a takeover's does): the worker calling
	// `mesh plan` may not start a worker, and routing's pick records no hand pick (withDaemonPick).
	spawnActor := &v1.Actor{Id: meshdActor.Id, Name: meshdActor.Name, Class: v1.ActorClass_ACTOR_CLASS_DEVICE, RunId: pred.RunId}
	if p, perr := r.GetAgent(parentID); perr == nil && p != nil {
		spawnActor = &v1.Actor{Class: ClassOf(p.Role), Id: p.Id, Name: p.Name, RunId: pred.RunId}
	}
	sctx := withDaemonPick(auth.WithActor(ctx, spawnActor))
	if d.holdsPrivate(r, pred) {
		sctx = context.WithValue(sctx, paidOnlyCtxKey{}, true)
	}
	sctx = withCapReplacing(sctx, pred.Id)
	succ, err := d.spawnSuccessor(sctx, pred, &v1.SpawnAgentRequest{
		Slug: slug, Kind: planCLI, Tier: tier, ExecTier: backTier(pred), Base: pred.BaseCommit, Plan: true,
		Task: task, About: orDefault(pred.About, "plans the work "+pred.Name+" brought it"),
		Why:     fmt.Sprintf("entered planning by `mesh plan` from %s", pred.Name),
		Reviews: pred.ReviewBy, Risk: pred.ReviewRisk, Security: pred.Security,
	}, true)
	if err != nil {
		return nil, err
	}
	// Link the two and retire the predecessor in one write, holding its lock across it and the stop after,
	// as a switch does: the spawn took time, so the clean worktree is rechecked before anything retires.
	mu := d.agentLock(pred.Id)
	mu.Lock()
	defer mu.Unlock()
	out := &v1.EnterPlanResponse{}
	var toldParent string
	err = d.store.Write(ctx, actor, "", func(tx *store.Tx) error {
		p, gerr := tx.GetAgent(pred.Id)
		if gerr != nil {
			return gerr
		}
		e, gerr := tx.GetAgent(succ.Id)
		if gerr != nil {
			return gerr
		}
		// The spawn took time, and a second `mesh plan` for the same worker may have raced it: everything
		// the hand-over was allowed on is rechecked in this write, so exactly one successor links (the
		// other's write finds the worker retired or planning and aborts, retiring its successor below).
		switch {
		case stopped(p):
			return failedPrecondition("%s stopped while its planner was starting: not handed over; call `mesh plan` again on the agent that has its work now", p.Name)
		case plansUnderList(p):
			return failedPrecondition("%s already entered planning while its planner was starting: not handed over twice", p.Name)
		}
		if hs, herr := helpersOf(tx.Reader, p); herr != nil {
			return herr
		} else if len(hs) > 0 {
			names := make([]string, 0, len(hs))
			for _, h := range hs {
				names = append(names, h.Name)
			}
			return failedPrecondition("%s started %s while its planner was starting: not handed over; let them finish, then call `mesh plan` again", p.Name, strings.Join(names, ", "))
		}
		if files, head, werr := worktreeState(ctx, pred.Worktree); werr != nil {
			return werr
		} else if len(files) > 0 {
			return dirtyWorktreeRefusal(p.Name, pred.Worktree, files)
		} else if head != "" && head != pred.BaseCommit {
			return failedPrecondition("%s committed while its planner was starting: not handed over; call `mesh plan` again so the successor starts from its new head", p.Name)
		}
		if e.ParentId == "" {
			if parentID != "" {
				e.ParentId = parentID
			} else {
				e.ParentId = p.ParentId
			}
			if err := tx.PutAgent(e); err != nil {
				return err
			}
		}
		if _, err := d.movePromisePartyTx(tx, p, e, p.RunId); err != nil {
			return err
		}
		if err := putBrowseHeirTx(tx, p.Id, e.Id); err != nil {
			return err
		}
		if d.holdsPrivate(tx.Reader, p) {
			key := toldKey(e.Id)
			if d.readStore(tx.Reader, p) {
				key = storeReadKey(e.Id)
			}
			if err := tx.PutMeta(key, "1"); err != nil {
				return err
			}
		}
		// Its parent is told in the same write (case A tells it a `wait`): the successor's name, and that
		// mail held for the predecessor — unread in its inbox, a task held `--after` on its task — is not
		// carried to the successor and needs re-sending there.
		pid := parentID
		if pid == "" {
			pid = p.ParentId
		}
		if pid != "" {
			if parent, perr := tx.GetAgent(pid); perr == nil && parent != nil {
				line := fmt.Sprintf("%s entered planning by `mesh plan`: %s (%s) plans its work now, and %s is retired. Unread mail to %s stays in its inbox, and a task held on %s needs re-sending to %s.",
					p.Name, e.Name, routePickName(e.Kind, orDefaultModel(e.Model)), p.Name, p.Name, p.Name, e.Name)
				if _, terr := tellTx(tx, parent, line); terr != nil {
					return terr
				}
				toldParent = pid
			} else if perr != nil && !errors.Is(perr, store.ErrNotFound) {
				return perr
			}
		}
		if _, err := d.retireTx(tx, p, "entered planning by `mesh plan` on "+e.Name+" ("+e.Kind+")"); err != nil {
			return err
		}
		out.Agent = d.view(e)
		out.Note = fmt.Sprintf("%s handed its planning to %s (%s, tier %s): it is retired, and its report is still owed by the successor. End your turn without editing", p.Name, e.Name, routePickName(e.Kind, orDefaultModel(e.Model)), tier)
		return nil
	})
	if err != nil {
		// The link did not land, but the successor is already running unlinked: retire it (best effort) so
		// a retry starts clean instead of planning beside a second successor.
		_ = d.store.Write(ctx, actor, "", func(tx *store.Tx) error {
			e, gerr := tx.GetAgent(succ.Id)
			if gerr != nil {
				return gerr
			}
			_, rerr := d.retireTx(tx, e, "its planning hand-over from "+pred.Name+" did not complete")
			return rerr
		})
		_ = d.finishRetire(ctx, succ.Id)
		return nil, err
	}
	if toldParent != "" {
		d.deliverSoon(toldParent)
	}
	// The predecessor's own `mesh plan` call is still in flight on its terminal, and this answer has yet to
	// be written back to it: stop its process in the background a moment later (the write takes well under a
	// second once this handler returns), or the stop would kill the call that asked for it before it reads
	// its answer. A root or device that named the worker is unaffected either way.
	predID := pred.Id
	if !d.goBG(func() {
		bctx, cancel := d.stopCtx()
		defer cancel()
		select {
		case <-bctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
		_ = d.finishRetire(bctx, predID)
	}) {
		_ = d.finishRetire(ctx, pred.Id) // the daemon is closing: stop it here rather than leak the process
	}
	return connect.NewResponse(out), nil
}
