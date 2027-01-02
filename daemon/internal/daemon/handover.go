package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/routing"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// handOver approves a plan onto an executor of another CLI (ApproveAgent --kind): the planner is not reopened or
// retired; it stays in its plan phase (read-only) and answers the executor's questions. The executor is a new worker
// on its own worktree and branch from the planner's base commit, with the plan file named in its direct task.

func (d *Daemon) handOver(ctx context.Context, actor *v1.Actor, planner *v1.Agent, m *v1.ApproveAgentRequest) (*connect.Response[v1.ApproveAgentResponse], error) {
	// A move spawns a successor and then links and retires in one write: a caller that hangs up midway (a closed
	// browser tab) must not leave both agents running unlinked, so it runs to the end on a context the request's
	// cancellation does not reach.
	ctx = context.WithoutCancel(ctx)
	if m.KeepModel {
		return nil, invalid("--keep-model executes on the planning model: it goes with approving the planner itself, not --kind")
	}
	if m.Tier == "" && m.Model == "" {
		m.Tier = planner.ExecTier
	}
	if m.Reviews == "" {
		m.Reviews = planner.ReviewBy // as the planner's risk does: an executor keeps who reviews its PR
	}
	risk := strings.TrimSpace(m.Risk)
	if risk == "" {
		risk = strings.TrimSpace(planner.ReviewRisk) // the planner's stored risk carries to its executor
	}
	if err := checkReviewRisk(m.Reviews, risk); err != nil {
		return nil, err
	}
	// One hand-over of a planner at a time: the executor check below is not repeated by the write that links one.
	mu := d.agentLock("handover:" + planner.Id)
	mu.Lock()
	defer mu.Unlock()
	planner, err := d.store.Read(ctx).GetAgent(planner.Id)
	if err != nil {
		return nil, err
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
	if planner.ExecutorId != "" {
		if ex, err := r.GetAgent(planner.ExecutorId); err == nil && !stopped(ex) {
			return nil, failedPrecondition("%s already handed its plan to %s (%s/%s), which is still running: retire it or let it finish before handing the plan over again",
				planner.Name, ex.Name, ex.Kind, orDefaultModel(ex.Model))
		}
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
	slug, err := d.execSlug(r, planner)
	if err != nil {
		return nil, err
	}
	parentID := executorParent(r, planner)
	task := fmt.Sprintf("Execute the approved plan in `%s`. Follow its steps in order; a step you "+
		"can't carry out as written: `mesh send planner --type question --body …` (your planner wrote the plan and "+
		"answers; it can't edit). Report to your parent as usual.", path)
	if body := lastTaskBody(r, planner); strings.TrimSpace(body) != "" {
		task += "\n\nThe task the plan was written for (what it says about planning no longer applies):\n\n" + body
	}
	if extra := strings.TrimSpace(m.Body); extra != "" {
		task += "\n\n" + extra
	}
	work := d.workOf(ctx, r, planner, m.Ui)
	exec, err := d.spawnSuccessor(withWork(ctx, work), planner, &v1.SpawnAgentRequest{Meta: m.Meta, Slug: slug, Kind: m.Kind, Tier: m.Tier,
		Model: m.Model, Effort: m.Effort, Base: planner.BaseCommit, Task: task, Direct: true, Why: m.Why, Reviews: m.Reviews, Risk: risk,
		Security: m.Security || planner.Security}, false)
	if err != nil {
		return nil, err
	}
	out := &v1.ApproveAgentResponse{Executor: exec, Note: work.note(exec.Name)}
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
		// The executor holds the plan from here on: its later moves keep off free models as the planner's would.
		if ctx.Value(paidOnlyCtxKey{}) != nil {
			key := toldKey(e.Id)
			if d.readStore(tx.Reader, p) {
				key = storeReadKey(e.Id)
			}
			if err := tx.PutMeta(key, "1"); err != nil {
				return err
			}
		}
		if err := tx.PutAgent(p); err != nil {
			return err
		}
		if err := tx.PutAgent(e); err != nil {
			return err
		}
		// Promised word the planner held comes with the plan: the record moves to the executor in this
		// write, the other side is told who holds it now, and the executor is told what it holds.
		moved, merr := d.movePromisePartyTx(tx, p, e, p.RunId)
		if merr != nil {
			return merr
		}
		for _, mp := range moved {
			if mp.Outcome != "" {
				continue
			}
			role := "you owe them word"
			if mp.WaiterId == e.Id {
				role = "you wait on their word"
			}
			line := fmt.Sprintf("[mesh promise] promise %s came to you with the plan: %s (%s). %s",
				mp.Id, role, promiseDueText(mp), promiseQuoted(mp.BodyBy, mp.Body, 200))
			if s := promiseThenForReader(mp, e.Id); s != "" {
				line += " " + s + "."
			}
			if _, err := storeMessage(tx, e, v1.MessageType_MESSAGE_TYPE_INFO, line); err != nil {
				return err
			}
		}
		// The plan is handed over: it stops waiting on its recipient, as an approved one is closed by its answer.
		// Every plan row the planner sent to that recipient goes, not only the handed-over report's: a planner
		// that sent its plan twice (a plan mode's own report and its `mesh send`) would leave the earlier row
		// waiting for ever, and the standstill pass would ring its lead about a plan long handed over.
		open, err := tx.WaitingFrom(p.Id)
		if err != nil {
			return err
		}
		for _, m := range open {
			if m.Type == v1.MessageType_MESSAGE_TYPE_PLAN && m.ToId == rep.ToId {
				if err := tx.ClearWaiting(p.Id, m.Id); err != nil {
					return err
				}
			}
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

// patientHeldFreeWithinCap reports whether a held entry is a free model patient pace waits for: its hold ends
// within `pace.patient.max_wait` (the same test as `freeWithin` in `patientChain`).
func patientHeldFreeWithinCap(d *Daemon, r store.Reader, ln lean, kind, model string, until, now time.Time) bool {
	if ln.pace != routing.PacePatient || !d.costFreeRoute(r, kind, model) {
		return false
	}
	maxWait := d.secondsLeaf(r, "pace.patient.max_wait")
	return maxWait > 0 && until.Sub(now) <= maxWait
}

// execPick is the CLI an approval that names no kind or model executes on: the first CLI of the build ranking (the
// one `mesh route` shows) whose pick for the execution tier can run now. kind is the planner's own when it stays,
// and "" when the approval has no pick to make; why says which and why, for the approve answer. A patient approval
// waits for a free model held within the cap and refuses a local-slot wait instead of walking past to a paid CLI.
func (d *Daemon) execPick(ctx context.Context, a *v1.Agent, m *v1.ApproveAgentRequest) (kind, tier, why string, err error) {
	tier = orDefault(m.Tier, a.ExecTier)
	r := d.store.Read(ctx)
	if a.Phase != v1.AgentPhase_AGENT_PHASE_PLANNING || tier == "" || switchKindRefusal(a) != nil {
		return "", "", "", nil
	}
	if rep, err := lastReport(r, a); err != nil || rep == nil || rep.Type != v1.MessageType_MESSAGE_TYPE_PLAN {
		return "", "", "", nil
	}
	stay := func(reason string) (string, string, string, error) {
		return a.Kind, tier, "kept on " + a.Kind + ": " + reason, nil
	}
	// What would not carry to an executor keeps the plan on its planner.
	switch {
	case a.ExecProfile != "":
		return stay("its execution profile is " + a.Kind + "'s")
	case a.AccountPinned:
		return stay("it is pinned to an account")
	case launchPins(a.LaunchArgs):
		return stay("its launch arguments are " + a.Kind + " flags")
	case a.Worktree == "" || a.BaseCommit == "":
		return stay("it has no worktree of its own to hand over from")
	}
	files, head, err := worktreeState(ctx, a.Worktree)
	if err != nil {
		return stay("its worktree could not be read")
	}
	if len(files) > 0 || head != a.BaseCommit {
		return stay("its worktree holds work of its own (a re-plan), which an executor would not get")
	}
	ui := d.workOf(ctx, r, a, m.Ui).isUI()
	job := routing.Job{Kind: routing.Build, Level: levelOfTier(tier), NamedOnly: tier == "top"}
	effJob := effortJobOf("worker", false, tier, ui, "")
	if ui {
		job.Kind = routing.BuildUI
	}
	ln := d.leanFor(r, a.RunId, a.Repo)
	if job.Level != routing.Strong {
		job.Band = ln.band
	}
	d.warmOpenCodeModels(ctx, opencode.Kind)
	ranked, _ := d.rankedCandidates(ctx, r, job, "", a.Repo, ln)
	seen, skipped := map[string]bool{}, []string(nil)
	paidOnly := d.holdsPrivate(r, a)
	now := d.now()
	// settle is the approval's answer for the CLI that executes.
	settle := func(cli, why string) (string, string, string, error) {
		if paidOnly {
			why += "; free models left out, as this plan's author holds private knowledge"
		}
		if len(skipped) > 0 {
			why += "; skipped " + strings.Join(skipped, "; ")
		}
		if cli != a.Kind {
			// An executor is one more agent: with no room for it, the planner still executes.
			what := "an executor for " + a.Name
			if err := d.capGuard(r, what, ""); err != nil {
				return stay(err.Error())
			}
			if err := d.checkMemoryGuard(r, what); err != nil {
				return stay(err.Error())
			}
		}
		return cli, tier, why, nil
	}
	var waitKind, waitWhy string // the CLI whose held free model a patient approval waits for, if nothing free runs now
	var waitErr error            // or the refusal that names a local slot it waits for
	for _, c := range ranked {
		if seen[c.CLI] || (paidOnly && c.CLI == opencode.Kind && c.Free) {
			continue
		}
		// A model held on every account does not stand for its CLI: the walk takes the next CLI's top model before
		// this CLI's weaker fallback, and comes back to this CLI at its first free entry. Under patient pace a free
		// model held within the cap is the exception: it is waited for (below), not passed over for a paid CLI.
		if until := d.modelHeldOnAll(r, c.CLI, c.ID, now); !until.IsZero() && !patientHeldFreeWithinCap(d, r, ln, c.CLI, c.ID, until, now) {
			skipped = append(skipped, c.CLI+": "+heldPickNote(c.ID, until, now))
			continue
		}
		seen[c.CLI] = true
		skip := func(reason string) { skipped = append(skipped, c.CLI+": "+reason) }
		if off, reason := d.kindFiltered(r, c.CLI, "build"); off {
			skip(reason)
			continue
		}
		if !d.usableCLI(c.CLI) {
			skip("not usable on this host")
			continue
		}
		d.warmUsage(ctx, r, c.CLI, "") // the pick below reads it: a reading can lift or set a hold
		r = d.store.Read(ctx)
		freeOff := d.freeOffFor(r, c.CLI, a.Repo)
		if freeOff == "" && paidOnly && c.CLI == opencode.Kind {
			freeOff = privateHolderListed
		}
		model, effort, account, pickErr := d.pickInJobOn(r, a.Repo, freeOff, c.CLI, tier, "", m.Effort, "",
			"approving "+a.Name, false, effJob, "", ln)
		if pickErr != nil {
			if ln.pace == routing.PacePatient {
				var pw *patientWaitErr
				if errors.As(pickErr, &pw) {
					// A wait for this CLI's local slot or free model: kept as the answer unless another CLI has a
					// free or local model that runs now.
					if waitKind == "" && waitErr == nil {
						waitErr = pickErr
					}
					continue
				}
			}
			skip(pickErr.Error())
			continue
		}
		if pk := d.peakOf(r, c.CLI, model); pk.ok() {
			skip(d.peakWhy(pk))
			continue
		}
		// The pick takes a held or spent model when its whole chain is one: that falls to the next CLI here, on the
		// account it was picked on.
		d.warmUsage(ctx, r, c.CLI, account, agyResolveKey{model: model, effort: effort})
		r = d.store.Read(ctx)
		hold := d.modelHoldFor
		if goModel(c.CLI, model) {
			hold = d.goEntryHold
		}
		if until, _, err := hold(r, c.CLI, account, model, d.now()); err == nil && !until.IsZero() {
			if ln.pace == routing.PacePatient && d.costFreeRoute(r, c.CLI, model) && waitKind == "" && waitErr == nil {
				maxWait := d.secondsLeaf(r, "pace.patient.max_wait")
				if maxWait > 0 && until.Sub(d.now()) <= maxWait {
					// A patient free pick held within the cap is waited for, as a patient spawn does, instead of a
					// paid CLI: but only when no other CLI has a free or local model that runs now, so the walk goes on.
					waitKind = c.CLI
					waitWhy = fmt.Sprintf("first runnable CLI of the %s ranking at tier %s (%s mode)", job.Kind, tier, ln.mode)
					waitWhy += fmt.Sprintf("; patient pace: waits for a held free model (held until %s), as no other free or local model that fits runs now", holdWhen(until, d.now()))
					continue
				}
			}
			skip(heldPickNote(model, until, d.now()))
			continue
		}
		if !d.planFree(c.CLI, model) {
			if waitKind != "" || waitErr != nil {
				break // the first that runs now is paid: the free or local model above it is waited for
			}
			if err := d.reserveCheck(r, a.RunId, c.CLI, account, model, effort, "approving "+a.Name, false); err != nil {
				skip(err.Error())
				continue
			}
		}
		if waitKind != "" {
			skipped = append(skipped, waitKind+": its free model is held, and a free model of "+c.CLI+" runs now")
		} else if waitErr != nil {
			skipped = append(skipped, lineOf(waitErr.Error()))
		}
		return settle(c.CLI, fmt.Sprintf("first runnable CLI of the %s ranking at tier %s (%s mode)", job.Kind, tier, ln.mode))
	}
	if waitErr != nil {
		return "", "", "", waitErr
	}
	if waitKind != "" {
		return settle(waitKind, waitWhy)
	}
	return stay("no CLI of the ranking can run tier " + tier + " now (" + strings.Join(skipped, "; ") + ")")
}

// executesNote is an approve answer's line on the build pick it made.
func executesNote(kind, model, effort, why string) string {
	return fmt.Sprintf("executes on %s at %s: %s", routePickName(kind, model), effort, why)
}

// execSlug is a successor's unique slug: the predecessor's own plus -exec (or -exec-2, … when taken). A
// predecessor that is itself a successor counts from the original slug, as rootSlug counts: every trailing
// -exec (and -exec-<n>) comes off first, so repeated moves never grow the name, and one already carrying a
// long -exec-exec-… slug is moved back to the short form. The stem is cut only when the suffix itself would
// pass the 40-character slug limit.
func (d *Daemon) execSlug(r store.Reader, pred *v1.Agent) (string, error) {
	base := stripRepoPrefix(pred.Name, pred.Repo)
	for {
		if strings.HasSuffix(base, "-exec") {
			base = strings.TrimSuffix(base, "-exec")
			continue
		}
		if i := strings.LastIndexByte(base, '-'); i > 0 && strings.HasSuffix(base[:i], "-exec") {
			if _, err := strconv.Atoi(base[i+1:]); err == nil {
				base = base[:i]
				continue
			}
		}
		break
	}
	if base == "" {
		base = "agent"
	}
	slug := slugFit(base, "-exec")
	for i := 2; ; i++ {
		name := d.repoLabel(pred.Repo) + "-" + slug
		found, err := r.AgentsNamed(pred.RunId, name)
		if err != nil {
			return "", err
		}
		if len(found) == 0 {
			return slug, nil
		}
		slug = slugFit(base, fmt.Sprintf("-exec-%d", i))
	}
}

// rootSlug is a new root's unique slug: the predecessor's own plus -2 (or -3, … when the name is taken by an agent,
// retired ones included, or its branch by a standalone worktree).
func (d *Daemon) rootSlug(r store.Reader, pred *v1.Agent) (string, error) {
	base := stripRepoPrefix(pred.Name, pred.Repo)
	// A successor's own name ends in the number it took (`lead-2`): the next one counts from `lead`, so a second
	// switch gives `lead-3` rather than `lead-2-2`.
	if i := strings.LastIndexByte(base, '-'); i > 0 {
		if _, err := strconv.Atoi(base[i+1:]); err == nil {
			base = base[:i]
		}
	}
	for i := 2; ; i++ {
		slug := fmt.Sprintf("%s-%d", base, i)
		name := d.repoLabel(pred.Repo) + "-" + slug
		found, err := r.AgentsNamed(pred.RunId, name)
		if err != nil {
			return "", err
		}
		if len(found) > 0 {
			continue
		}
		// The branch is mesh/<run>/<slug>: a standalone worktree of that slug already has it.
		if _, err := r.GetWorktree(pred.RunId, slug); err == nil {
			continue
		} else if !errors.Is(err, store.ErrNotFound) {
			return "", err
		}
		return slug, nil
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

// successorCtxKey marks a successor's spawn (an executor, a takeover): its task carries its own phase (`plan`, or
// `direct`), so the `--plan`/`--direct` a lead owes is not asked of it.
type successorCtxKey struct{}

// spawnCheckCtxKey marks a spawn that is only checked: SpawnAgent runs every refusal it has and returns, with no agent,
// before it makes or stores anything. What is left to fail is the launch itself.
type spawnCheckCtxKey struct{}

// seatFromCtxKey carries the id of the running agent a checked successor replaces: its local slot goes to the successor.
type seatFromCtxKey struct{}

// spawnSuccessor starts the successor worker every hand-over path spawns: a new worker in the predecessor's run
// and repo, as req says (its base and first task). Which tier, model or effort it runs on is the spawn's own pick
// when none is named.
func (d *Daemon) spawnSuccessor(ctx context.Context, pred *v1.Agent, req *v1.SpawnAgentRequest, inheritTabs bool) (*v1.Agent, error) {
	req.RunId, req.Repo, req.Role, req.About = pred.RunId, pred.Repo, v1.AgentRole_AGENT_ROLE_WORKER, orDefault(pred.About, req.About)
	req.Title = successorTitle(pred, req.Title)
	if d.carryToSuccessor(ctx, d.store.Read(ctx), pred, req) && inheritTabs {
		req.Task += d.inheritedTabsNote(d.store.Read(ctx), pred)
	}
	if workFrom(ctx) == nil {
		ctx = withWork(ctx, builtWork(d.store.Read(ctx), pred))
	}
	req.Ui = workFrom(ctx).ui
	ctx, services := d.stillConnected(ctx, d.store.Read(ctx), pred)
	req.Mcp = append(req.Mcp, services...) // the user's services it was given
	d.lastRefusal(ctx, pred)               // keeps one nobody has read yet
	kept, stands := keptRefusalOf(d.store.Read(ctx), pred.Id)
	if stands {
		req.Task += "\n\n" + refusalPassedOn(pred.Name, kept)
	}
	res, err := d.SpawnAgent(context.WithValue(ctx, successorCtxKey{}, true), connect.NewRequest(req))
	if err != nil {
		return nil, err
	}
	if stands { // it stands at whoever has the work now, and its lead knows
		d.keepRefusal(ctx, res.Msg.Agent.Id, kept)
		d.tellRefusalStands(ctx, pred, kept, res.Msg.Agent.Name)
	}
	return res.Msg.Agent, nil
}

// carryToSuccessor gives a successor what its predecessor had and the new CLI can take: its named MCP servers that
// pass checkMCP, its claude.ai connectors (a Claude successor only), and the user's browser (the browse server, or
// --chrome kept on a Claude to Claude move). An exclusive server is carried only while nobody holds it, and the
// connectors go with it when one is left out (they load every server). It never refuses a move: what is left out
// is named in the successor's first task, with why and how to get it back (bringBackNote). It reports whether the
// successor got the browser.
func (d *Daemon) carryToSuccessor(ctx context.Context, r store.Reader, pred *v1.Agent, req *v1.SpawnAgentRequest) bool {
	if pred == nil || req.Kind == "" {
		return slices.Contains(req.Mcp, browserServer)
	}
	succ := &v1.Agent{Kind: req.Kind, Name: d.repoLabel(pred.Repo) + "-" + req.Slug}
	var carried, left []string
	add := func(n string) {
		if !slices.Contains(req.Mcp, n) && !slices.Contains(carried, n) {
			carried = append(carried, n)
		}
	}
	for _, n := range pred.Mcp {
		if n == browserServer {
			continue // the browser is the launch's own ask, below
		}
		if err := d.checkMCP(ctx, r, req.Kind, pred.Role, pred.Repo, []string{n}); err != nil {
			left = append(left, n+" ("+carryReason(err)+")")
			continue
		}
		add(n)
	}
	if slices.Contains(pred.Mcp, browserServer) || slices.Contains(pred.LaunchArgs, "--chrome") {
		if err := d.checkMCP(ctx, r, req.Kind, pred.Role, pred.Repo, []string{browserServer}); err == nil {
			add(browserServer)
		} else {
			left = append(left, "the browser ("+carryReason(err)+")")
		}
	}
	var conns []string
	if pred.McpAll {
		conns = []string{"claude.ai"}
	} else {
		conns = append(conns, pred.McpConnectors...)
	}
	// An exclusive server keeps one holder at a time: carried only when nobody has it, the predecessor included.
	// A connector loads every server, so it is left out while any is held, or the spawn itself would be refused.
	excl, _ := d.exclusiveSet(r)
	var holders map[string]*v1.Agent
	heldUnknown := false
	if len(carried) > 0 || len(conns) > 0 {
		var err error
		if holders, err = d.exclusiveHolders(r, ""); err != nil {
			heldUnknown = true
		}
	}
	var keep []string
	for _, n := range carried {
		h, held := holders[n]
		if !held || !excl[n] {
			keep = append(keep, n)
			continue
		}
		left = append(left, fmt.Sprintf("%s (held by %s: %s)", n, holderLabelOrElse(h, pred.RunId), bringBackNote(succ, n)))
	}
	carried = keep
	if len(conns) > 0 {
		switch {
		case req.Kind != claude.Kind:
			left = append(left, "claude.ai connectors (only a Claude agent loads them)")
		case heldUnknown:
			left = append(left, "claude.ai connectors (could not check which servers are held)")
		case len(holders) > 0:
			names := make([]string, 0, len(holders))
			for n := range holders {
				names = append(names, n)
			}
			slices.Sort(names)
			left = append(left, fmt.Sprintf("claude.ai connectors (they load every server, and %s holds %s)", holderLabelOrElse(holders[names[0]], pred.RunId), names[0]))
		default:
			for _, c := range conns {
				if !slices.Contains(req.Mcp, c) {
					req.Mcp = append(req.Mcp, c)
				}
			}
		}
	}
	req.Mcp = append(req.Mcp, carried...)
	// Claude's native --chrome is another browser connection: kept on a Claude to Claude move, beside its defaults.
	if req.Kind == claude.Kind && pred.Kind == claude.Kind && slices.Contains(pred.LaunchArgs, "--chrome") {
		if args, err := d.effectiveLaunch(r, req.Kind, pred.Repo, nil); err == nil && !slices.Contains(args, "--chrome") {
			req.Launch = &v1.LaunchArgs{Args: append(args, "--chrome")}
		}
	}
	if len(left) > 0 {
		req.Task = strings.TrimSpace(req.Task) + "\n\nLeft out of your setup, from your predecessor: " + strings.Join(left, "; ") + "."
	}
	return slices.Contains(req.Mcp, browserServer)
}

// carryReason shortens a checkMCP refusal to one clause for a successor's task.
func carryReason(err error) string {
	s := err.Error()
	if i := strings.Index(s, ": "); i >= 0 {
		s = s[i+2:]
	}
	if r := []rune(s); len(r) > 120 {
		s = string(r[:120]) + "…"
	}
	return s
}

// successorTitle is the card title a successor takes: the request's, else its predecessor's, else the words of the
// predecessor's name without its repo prefix ("agent-mesh-quiet-alerts" in agent-mesh is "Quiet alerts").
func successorTitle(pred *v1.Agent, title string) string {
	if title != "" {
		return title
	}
	if pred.Title != "" {
		return pred.Title
	}
	rest := pred.Name
	for _, prefix := range repoPrefixes(pred.Repo) {
		if len(rest) > len(prefix) && strings.HasPrefix(strings.ToLower(rest), strings.ToLower(prefix)) {
			rest = rest[len(prefix):]
			break
		}
	}
	words := strings.Join(strings.FieldsFunc(rest, func(r rune) bool { return r == '-' || r == '_' }), " ")
	if words == "" {
		return pred.Name
	}
	r := []rune(words)
	r[0] = unicode.ToUpper(r[0])
	return string(r)
}

// takeoverTask is a successor's first task: how it takes over (intro), what the predecessor was for, its plan and
// its last task.
func (d *Daemon) takeoverTask(r store.Reader, pred *v1.Agent, intro string) string {
	task := intro
	if pred.About != "" {
		task += "\n\nWhat it was for: " + pred.About
	}
	plan := filepath.Join(d.paths.RunDir(pred.RunId), "plans", pred.Name+".md")
	if !fileExists(plan) && pred.PlannerId != "" {
		// An executor's plan was written under its planner's name (handOver), not its own.
		if pl, perr := r.GetAgent(pred.PlannerId); perr == nil {
			if alt := filepath.Join(d.paths.RunDir(pred.RunId), "plans", pl.Name+".md"); fileExists(alt) {
				plan = alt
			}
		}
	}
	if fileExists(plan) {
		task += fmt.Sprintf("\n\nIts plan is in `%s`.", plan)
	}
	if body := lastTaskBody(r, pred); strings.TrimSpace(body) != "" {
		task += "\n\nIts last task was:\n\n" + body
	}
	return task
}

// linkSuccessorTx links a successor to its predecessor and retires the predecessor. A predecessor that itself
// executes a planner's plan hands that link on: its planner now points at the successor.
func (d *Daemon) linkSuccessorTx(tx *store.Tx, p, e *v1.Agent, parentID string) error {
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
			// The planner's plan goes on to the successor: its waiting rows stop waiting, as a hand-over's do.
			if open, werr := tx.WaitingFrom(pl.Id); werr == nil {
				for _, m := range open {
					if m.Type == v1.MessageType_MESSAGE_TYPE_PLAN {
						if err := tx.ClearWaiting(pl.Id, m.Id); err != nil {
							return err
						}
					}
				}
			}
			if err := tx.PutAgent(e); err != nil {
				return err
			}
		}
	}
	// Promised word the predecessor held moves to its successor in this write, and the other side is told.
	if _, err := d.movePromisePartyTx(tx, p, e, p.RunId); err != nil {
		return err
	}
	return nil
}

// lastTask is the newest task an agent was given, or nil.
func lastTask(r store.Reader, a *v1.Agent) *v1.Message {
	msgs, err := r.RunMessages(a.RunId, "", -1) // -1: no limit
	if err != nil {
		return nil
	}
	var task *v1.Message
	for _, m := range msgs {
		if m.ToId == a.Id && m.Type == v1.MessageType_MESSAGE_TYPE_TASK {
			task = m
		}
	}
	return task
}

// lastTaskBody is the newest task body an agent was given: what a successor taking its work over starts from.
func lastTaskBody(r store.Reader, a *v1.Agent) string { return lastTask(r, a).GetBody() }

// worktreeState is a worktree's uncommitted files (`git status --porcelain` lines) and its HEAD.
func worktreeState(ctx context.Context, wt string) ([]string, string, error) {
	status, err := gitRO(ctx, wt, "status", "--porcelain")
	if err != nil {
		return nil, "", err
	}
	head, herr := gitRO(ctx, wt, "rev-parse", "HEAD")
	if herr != nil {
		head = ""
	}
	return nonEmpty(strings.Split(status, "\n")), head, nil
}

// dirtyWorktreeRefusal refuses a hand-over leaving uncommitted files behind, naming them.
func dirtyWorktreeRefusal(name, wt string, files []string) error {
	shown := files
	suffix := ""
	if len(files) > 5 {
		shown = files[:5]
		suffix = fmt.Sprintf(", … and %d more", len(files)-5)
	}
	return failedPrecondition("%s's worktree %s is dirty (%s%s): commit its work first, then switch it; uncommitted work would not carry to its successor",
		name, wt, strings.Join(shown, ", "), suffix)
}

// switchExecuting moves a worker that is not planning to another CLI: a successor on the new CLI starts from its
// branch head, and the predecessor is retired in the same write that links the two (its process stopped after, by
// finishRetire). Refused while it is not at its prompt (a turn in progress can still move its branch head while the
// successor starts), while its worktree is dirty (uncommitted work would not carry over) or while helpers it
// spawned are still running (they would strand on a retired parent); the link write rechecks all three before
// retiring it, so work done during the spawn aborts the switch instead of stranding in the retired worktree.
func (d *Daemon) switchExecuting(ctx context.Context, actor *v1.Actor, pred *v1.Agent, target string, m *v1.SwitchAgentRequest) (*connect.Response[v1.SwitchAgentResponse], error) {
	// A move spawns a successor and then links and retires in one write: a caller that hangs up midway (a closed
	// browser tab) must not leave both agents running unlinked, so it runs to the end on a context the request's
	// cancellation does not reach.
	ctx = context.WithoutCancel(ctx)
	if stopped(pred) {
		return d.switchNow(ctx, actor, pred, target, m) // no turn to wait for, and nothing to stop
	}
	if !atPrompt(pred.State) {
		return nil, failedPrecondition("%s is not at its prompt: let it finish its turn, then switch it to another CLI (a successor starts from its branch head, which a turn in progress can still move)", pred.Name)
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
		files, h, err := worktreeState(ctx, pred.Worktree)
		if err != nil {
			return nil, err
		}
		if len(files) > 0 {
			return nil, dirtyWorktreeRefusal(pred.Name, pred.Worktree, files)
		}
		if h != "" {
			head = h
		}
	}
	if head == "" {
		return nil, failedPrecondition("%s has no commit to start its successor from: switch it same-CLI instead", pred.Name)
	}
	slug, err := d.execSlug(r, pred)
	if err != nil {
		return nil, err
	}
	parentID := executorParent(r, pred)
	task := d.takeoverTask(r, pred, fmt.Sprintf("You take over from %s (%s/%s), which has been switched "+
		"mid-conversation to another CLI (%s) and retired. Start from its committed work at %s; its transcript and messages "+
		"stay readable in this run. Report to your parent as usual.", pred.Name, pred.Kind, orDefaultModel(pred.Model), target, head))
	exec, err := d.spawnSuccessor(withCapReplacing(ctx, pred.Id), pred, &v1.SpawnAgentRequest{Meta: m.Meta, Slug: slug, Kind: target, Tier: m.Tier,
		Model: m.Model, Effort: m.Effort, Base: head, Task: task, Direct: true, Why: m.Why, Reviews: pred.ReviewBy, Risk: pred.ReviewRisk,
		Security: pred.Security}, true)
	if err != nil {
		return nil, err
	}
	// From here the predecessor is retired and its process stopped: hold its lock across the link write and
	// finishRetire, as RetireAgent does, so a delivery or reopen typing into its terminal cannot race the stop.
	mu := d.agentLock(pred.Id)
	mu.Lock()
	defer mu.Unlock()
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
		// The spawn took time: recheck before retiring anything, or work the predecessor did meanwhile
		// (a turn started, a commit, new helpers) would strand in its retired worktree behind the
		// successor's stale base. Aborting here rolls the link back; the caller retires the successor.
		if stopped(p) {
			return failedPrecondition("%s stopped while its successor was starting: not switched to another CLI", p.Name)
		}
		if !atPrompt(p.State) {
			return failedPrecondition("%s started a turn while its successor was starting: not switched; let it finish, then switch it again", p.Name)
		}
		if hs, herr := helpersOf(tx.Reader, p); herr != nil {
			return herr
		} else if len(hs) > 0 {
			return failedPrecondition("%s started helpers while its successor was starting: not switched; let them finish, then switch it again", p.Name)
		}
		if pred.Worktree != "" {
			files, h, werr := worktreeState(ctx, pred.Worktree)
			if werr != nil {
				return werr
			}
			if len(files) > 0 {
				return dirtyWorktreeRefusal(p.Name, pred.Worktree, files)
			}
			if h != "" && h != head {
				return failedPrecondition("%s committed while its successor was starting: not switched; switch it again so the successor starts from its new head", p.Name)
			}
		}
		if err := d.linkSuccessorTx(tx, p, e, parentID); err != nil {
			return err
		}
		// Its browser tabs are its successor's now (browsetabs.go).
		if err := putBrowseHeirTx(tx, p.Id, e.Id); err != nil {
			return err
		}
		out.Agent = d.view(p)
		out.Executor = d.view(e)
		return nil
	})
	if err != nil {
		// The link did not land, but the successor is already running unlinked: retire it (best effort)
		// so a retry starts clean instead of taking over alongside a second successor.
		_ = d.store.Write(ctx, actor, "", func(tx *store.Tx) error {
			e, gerr := tx.GetAgent(exec.Id)
			if gerr != nil {
				return gerr
			}
			_, rerr := d.retireTx(tx, e, "its switch from "+pred.Name+" did not complete")
			return rerr
		})
		_ = d.finishRetire(ctx, exec.Id)
		return nil, err
	}
	if err := d.finishRetire(ctx, pred.Id); err != nil {
		return nil, err
	}
	return connect.NewResponse(out), nil
}

// switchNow is `mesh switch --kind <other> --now`: a worker moves to another CLI though it is at work. A plain
// switchExecuting waits for its prompt, which a looping agent never reaches, and a successor that starts while it
// runs aborts when the agent starts a turn meanwhile; here it is retired first, as meshd's own loop move does
// (handOverStopped), so no turn can start between its stop and its successor. A worker that has stopped already moves the
// same way, from its branch.
func (d *Daemon) switchNow(ctx context.Context, actor *v1.Actor, pred *v1.Agent, target string, m *v1.SwitchAgentRequest) (*connect.Response[v1.SwitchAgentResponse], error) {
	// A move spawns a successor and then links and retires in one write: a caller that hangs up midway (a closed
	// browser tab) must not leave both agents running unlinked, so it runs to the end on a context the request's
	// cancellation does not reach.
	ctx = context.WithoutCancel(ctx)
	if pred.ExecutorId != "" && stopped(pred) {
		return nil, failedPrecondition("%s has handed its work over already (`mesh agents`): switch the agent that has it now", pred.Name)
	}
	if pred.ExecutorId != "" {
		return nil, failedPrecondition("%s has an executor running its plan, which asks it about the plan: let that finish, or retire the executor, before moving it", pred.Name)
	}
	if err := d.handedOver(d.store.Read(ctx), pred); err != nil {
		return nil, err // a planner meshd moved names no executor: asked here too, before anything is looked up for the move
	}
	who := orDefault(actor.Name, "its lead")
	report := "meshd stopped it at the request of " + who
	if stopped(pred) {
		report = "it had stopped, and was moved at the request of " + who
	}
	why := "switched now by " + who
	if m.Why != "" {
		report += ": " + m.Why
		why = m.Why
	}
	report += ". Don't redo what its commits and last words show it did: carry on from there."
	succ, err := d.handOverStopped(ctx, pred, stuckPick{kind: target, model: m.Model, effort: m.Effort, account: m.Account},
		stopMove{what: "moved by " + who, report: report, why: why, key: "switch-now", tier: m.Tier, manual: true})
	if err != nil {
		return nil, err
	}
	p, err := d.store.Read(ctx).GetAgent(pred.Id)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&v1.SwitchAgentResponse{Agent: d.view(p), Executor: d.view(succ), CacheLost: true}), nil
}

// switchFresh is `mesh switch --fresh`: a worker's work goes to a new conversation on its own CLI and model, as switchNow
// moves it to another CLI. It is for a worker that will not go on after a refusal nobody made. Its successor hears the
// daemon's record of that, since it is also handed the old conversation's last words ("waiting for the user").
func (d *Daemon) switchFresh(ctx context.Context, m *v1.SwitchAgentRequest) (*connect.Response[v1.SwitchAgentResponse], error) {
	actor := auth.ActorFrom(ctx)
	if IsAgent(actor.GetClass()) && strings.TrimSpace(m.Why) == "" {
		return nil, invalid("say why its conversation can't go on (--why)")
	}
	a, err := d.FindAgent(d.store.Read(ctx), actor, m.Agent)
	if err != nil {
		return nil, err
	}
	if err := mayMove(actor, a, "switch"); err != nil {
		return nil, err
	}
	switch {
	case a.RemoteId != "":
		return nil, failedPrecondition("%s runs on another host: give its work a fresh conversation in that host's own run", a.Name)
	case a.Plain || a.Peer || isAdopted(a) || a.Role != v1.AgentRole_AGENT_ROLE_WORKER:
		return nil, failedPrecondition("%s is not a worker of this run: only a worker's work moves to a fresh conversation", a.Name)
	}
	if a.Profile != "" || a.ExecProfile != "" || launchPins(a.LaunchArgs) {
		return nil, failedPrecondition("%s runs with a profile or launch arguments of its own, which a successor would not have: retire it and spawn its work again with them", a.Name)
	}
	if err := d.mayFresh(ctx, actor, a); err != nil {
		return nil, err
	}
	record, _ := d.refusalRecord(ctx, a, true)
	if a.PinBy != "" {
		ctx = withPinCarry(ctx, a.PinWhy, a.PinBy) // the same model: it stays named by whoever named it
	}
	return d.switchNow(ctx, actor, a, a.Kind, &v1.SwitchAgentRequest{Meta: m.Meta, Agent: m.Agent, Model: a.Model, Effort: a.Effort, Account: a.Account,
		Why: strings.TrimRight(orDefault(strings.TrimSpace(m.Why), "a fresh conversation"), ".") + ". agent-mesh's record: " + strings.TrimRight(record, ".")})
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// switchRoot moves a run's lead to another CLI. A root has no branch to continue: the successor is a new root in the
// same run, which rebuilds its picture from the root card, `mesh brief` and the run's notes (the task says so), and the
// old lead is retired in the write that hands it the run. Unlike a worker's switch, a stopped root may move (it has no
// turn to interrupt), its running helpers do not block it (they are re-parented, not swept), and a dirty worktree is
// named in the task instead of refused (a root's worktree is a working copy, not the deliverable). A bridge or adopted
// root is refused: neither has a successor the daemon can start.
func (d *Daemon) switchRoot(ctx context.Context, actor *v1.Actor, pred *v1.Agent, target string, m *v1.SwitchAgentRequest) (*connect.Response[v1.SwitchAgentResponse], error) {
	return d.switchRootFor(ctx, actor, ctx, pred, target, m, "", "")
}

// switchRootFor is switchRoot with the automatic-failover extras: `reason` ("" for a hand switch) is told
// to the successor in its takeover task, and `stamp` is the successor's `lead_entry` provenance, stamped
// on it as it starts so it can itself be auto-moved. The successor's spawn is marked so SpawnAgent does
// not re-walk the lead chain for it (its entry was already picked by switchLead).
// spawnCtx carries the actor allowed to spawn the successor (which may be the daemon itself for a
// widened `--chain` switch, whose caller may not start a root); ctx/actor stay the caller's, so the
// stamp, link and retire writes record who actually asked, not the daemon.
func (d *Daemon) switchRootFor(ctx context.Context, actor *v1.Actor, spawnCtxIn context.Context, pred *v1.Agent, target string, m *v1.SwitchAgentRequest, reason, stamp string) (*connect.Response[v1.SwitchAgentResponse], error) {
	// A move spawns a successor and then links and retires in one write: a caller that hangs up midway (a closed
	// browser tab) must not leave both agents running unlinked, so it runs to the end on a context the request's
	// cancellation does not reach.
	ctx = context.WithoutCancel(ctx)
	if pred.Bridge || isAdopted(pred) {
		return nil, failedPrecondition("the run's root is your own %s session: it cannot be switched to another CLI", cliLabel(pred.Kind))
	}
	if why := d.cliUnavailableReason(target); why != "" {
		return nil, failedPrecondition("%s", why)
	}
	if !d.installed(target) {
		return nil, failedPrecondition("%s", notInstalled(target))
	}
	wasStopped := stopped(pred)
	if !wasStopped && !atPrompt(pred.State) {
		return nil, failedPrecondition("%s is not at its prompt: let it finish its turn, then switch it to another CLI", pred.Name)
	}
	r := d.store.Read(ctx)
	if run, down := stoodDown(r, pred); down {
		return nil, failedPrecondition("%s handed its run over: give %s back to it first (`mesh hand-over --run-id %s --back`), or switch the lead it has now", pred.Name, runLabel(run), run.Id)
	}
	if d.recordingRun(r, pred.RunId) && d.recordingNoTraining(r) {
		if m.Model == "" {
			return nil, failedPrecondition("%s holds a recording's text, which no model that trains on prompts may read (`recordings.no_training_models`): name the model to switch it to", pred.Name)
		}
		if d.recordingTrainsModel(r, target, m.Model) {
			return nil, failedPrecondition("%s", recordingTrainsWhy(m.Model))
		}
	}
	slug, err := d.rootSlug(r, pred)
	if err != nil {
		return nil, err
	}
	tier := m.Tier
	if tier == "" {
		tier = pred.Tier
	}
	task := fmt.Sprintf("You are this run's lead now: you take over from %s (%s/%s), which was switched to %s and retired. "+
		"Run `mesh brief` and act by the root card it prints; the run's `notes.md` says what the run is doing. Its workers, "+
		"mail, plans and notes carried over unchanged, and anything %s had not read, or a prompt it had queued in its chat, "+
		"is yours now. The askers, reviewers "+
		"and researchers it had running now answer to you, so their questions and reports arrive here.",
		pred.Name, pred.Kind, orDefaultModel(pred.Model), target, pred.Name)
	if pred.Worktree != "" {
		task += fmt.Sprintf(" Its worktree and branch (`%s`, `%s`) stay for reference: its commits and any uncommitted "+
			"files did not carry into yours. Do not start it again.", pred.Worktree, pred.Branch)
	}
	if reason != "" {
		task += " meshd moved you here automatically because " + reason + "."
	}
	spawnCtx := spawnCtxIn
	if spawnCtx == nil {
		spawnCtx = ctx
	}
	if stamp == "" && d.holdsPrivate(r, pred) {
		spawnCtx = context.WithValue(spawnCtx, paidOnlyCtxKey{}, true) // its successor gets its notes and mail
	}
	spawnAccount := ""
	if stamp != "" {
		spawnCtx = context.WithValue(spawnCtx, leadChosenCtxKey{}, true)
		spawnAccount = m.Account // the account leadChoice picked: the successor must not re-pick onto the held/limited account the failover left (its pinned status is the predecessor's, restored at the stamp below — carrying an account alone does not pin it)
	}
	req := &v1.SpawnAgentRequest{
		Meta: m.Meta, RunId: pred.RunId, Repo: pred.Repo, Slug: slug, Role: v1.AgentRole_AGENT_ROLE_ROOT,
		Kind: target, Tier: tier, Model: m.Model, Effort: m.Effort, Account: spawnAccount, Task: task, Why: m.Why, About: pred.About,
	}
	d.carryToSuccessor(ctx, r, pred, req)
	if slices.Contains(req.Mcp, browserServer) {
		req.Task += d.inheritedTabsNote(r, pred)
	}
	if !wasStopped {
		spawnCtx = withCapReplacing(spawnCtx, pred.Id) // its predecessor retires as it takes over
	}
	res, err := d.SpawnAgent(spawnCtx, connect.NewRequest(req))
	if err != nil {
		return nil, err
	}
	succ := res.Msg.Agent
	if succ.RunId != pred.RunId || stopped(succ) {
		// A replayed spawn (a mutation id replayed under another actor) must never be linked into
		// this run: it belongs to another run, or is already gone. Refuse without touching it —
		// in its own run it may be that run's legitimate successor.
		return nil, failedPrecondition("%s is not a live successor in this run: not switched to another CLI", succ.Name)
	}
	if stamp != "" {
		// The successor replaces a chain lead, so it carries the provenance of the entry it was picked
		// from: a later limit moves it again, exactly as it would have moved its predecessor. Only a
		// failover stamps: a hand switch is the user's pick and is never auto-moved.
		if serr := d.store.Write(ctx, actor, "", func(tx *store.Tx) error {
			e, gerr := tx.GetAgent(succ.Id)
			if gerr != nil {
				return gerr
			}
			e.LeadEntry = stamp
			// On the same CLI the successor inherits the predecessor's pinning, not the spawn's: SpawnAgent pins any named
			// non-default account, so a merely picked account would otherwise become a permanent pin.
			e.AccountPinned = pred.AccountPinned && e.Kind == pred.Kind
			return tx.PutAgent(e)
		}); serr != nil {
			d.log.Warn("lead switch: stamping the successor's chain provenance", "agent", succ.Name, "err", serr)
		}
	}
	// From here the predecessor is retired and its process stopped: hold its lock across the link write and
	// finishRetire, as switchExecuting does, so a delivery or reopen typing into its terminal cannot race the stop.
	mu := d.agentLock(pred.Id)
	mu.Lock()
	defer mu.Unlock()
	out := &v1.SwitchAgentResponse{CacheLost: true}
	err = d.store.Write(ctx, actor, "", func(tx *store.Tx) error {
		p, err := tx.GetAgent(pred.Id)
		if err != nil {
			return err
		}
		e, err := tx.GetAgent(succ.Id)
		if err != nil {
			return err
		}
		// The spawn took time: recheck before retiring anything, or a turn started or a resume meanwhile would be
		// lost behind a successor that already exists. Aborting here rolls the link back; the caller retires the
		// successor.
		// runRoot resolves to the oldest live root, so during the spawn it is still the predecessor; the successor
		// itself is fine too, and any other root means a concurrent switch got there first.
		if cur, err := d.runRoot(tx.Reader, p.RunId); err != nil {
			return err
		} else if cur.Id != p.Id && cur.Id != e.Id {
			return failedPrecondition("%s is no longer the run's root: not switched to another CLI", p.Name)
		}
		if stopped(p) && !wasStopped {
			return failedPrecondition("%s stopped while its successor was starting: not switched to another CLI", p.Name)
		}
		if !stopped(p) && !atPrompt(p.State) {
			return failedPrecondition("%s started a turn while its successor was starting: not switched; let it finish, then switch it again", p.Name)
		}
		// The successor is a root: it inherits the predecessor's parent, not whoever spawned it (a lead
		// putting itself, or another run's lead, on the chain would otherwise become its own successor's
		// parent — and the re-parenting below would make it its own parent).
		if e.ParentId != p.ParentId {
			e.ParentId = p.ParentId
			if err := tx.PutAgent(e); err != nil {
				return err
			}
		}
		// Every child of the old lead reports to whoever leads the run, not to a retired agent: re-parented before the retire
		// sweeps nothing that answers to a live lead. Its mail, waits, asks and queued prompts go the same way, and the runs of
		// others it leads (runlead.go).
		if _, err := d.moveDutiesTx(tx, p.RunId, p, e, false); err != nil {
			return err
		}
		if err := movePromptsTx(tx, p, e); err != nil {
			return err
		}
		if err := d.carryLedTx(tx, p, e); err != nil {
			return err
		}
		retireReason := "switched to " + e.Name + " on " + e.Kind
		if stamp != "" && reason == "" && m.Why != "" {
			retireReason += ": " + m.Why // a hand `--chain` switch: the retire event names who asked, as its reason does
		}
		if stopped(p) {
			// An exited lead is not retired by retireTx, and it would keep winning `runRoot`: retire it anyway.
			if err := d.retireStoppedTx(tx, p, retireReason); err != nil {
				return err
			}
		} else if _, err := d.retireTx(tx, p, retireReason); err != nil {
			return err
		}
		// Its browser tabs are its successor's now (browsetabs.go).
		if err := putBrowseHeirTx(tx, p.Id, e.Id); err != nil {
			return err
		}
		out.Agent = d.view(p)
		out.Executor = d.view(e)
		return nil
	})
	if err != nil {
		// The link did not land, but the successor is already running unlinked: retire it (best effort) so a
		// retry starts clean instead of leaving two leads of one run.
		_ = d.store.Write(ctx, actor, "", func(tx *store.Tx) error {
			e, gerr := tx.GetAgent(succ.Id)
			if gerr != nil {
				return gerr
			}
			_, rerr := d.retireTx(tx, e, "its switch from "+pred.Name+" did not complete")
			return rerr
		})
		_ = d.finishRetire(ctx, succ.Id)
		return nil, err
	}
	if err := d.finishRetire(ctx, pred.Id); err != nil {
		return nil, err
	}
	return connect.NewResponse(out), nil
}
