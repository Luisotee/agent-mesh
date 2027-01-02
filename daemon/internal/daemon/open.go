package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"connectrpc.com/connect"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/agy"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/codex"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/cursor"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// OpenAgent prepares opening an agent for the user: attaching to a running agent's terminal in mesh-term, or
// reopening a stopped agent's conversation directly in the caller's terminal outside any run.
func (d *Daemon) OpenAgent(ctx context.Context, req *connect.Request[v1.OpenAgentRequest]) (*connect.Response[v1.OpenAgentResponse], error) {
	actor := auth.ActorFrom(ctx)
	m := req.Msg
	if strings.TrimSpace(m.Agent) == "" {
		return nil, invalid("no agent given")
	}
	if m.Effort != "" && !validEffort(m.Effort) {
		return nil, invalid("effort %q: one of %s", m.Effort, strings.Join(settings.Efforts, ", "))
	}

	r := d.store.Read(ctx)
	a, err := d.findAgentForOpen(r, m.Agent, m.RunId)
	if err != nil {
		return nil, err
	}

	if isAdopted(a) {
		return nil, failedPrecondition("%s is your own %s session (process %d): it is already in your terminal", a.Name, cliLabel(a.Kind), a.AdoptedPid)
	}
	if !stopped(a) {
		if m.Model != "" || m.Effort != "" || len(m.ExtraArgs) > 0 {
			return nil, invalid("%s is still running: omit --model, --effort and extra arguments to attach", a.Name)
		}
		if a.PendingReopen != nil && a.TerminalId == "" {
			return nil, connect.NewError(connect.CodeUnavailable, fmt.Errorf("%s is reopening; try again in a moment", a.Name))
		}
		if a, err = d.wakeToOpen(ctx, a); err != nil {
			return nil, err
		}
		if a.TerminalId == "" || d.rt.term == nil {
			return nil, failedPrecondition("%s has no terminal", a.Name)
		}
		path, _, _, _ := d.issueTerminalTicket(actor, a, true)
		return connect.NewResponse(&v1.OpenAgentResponse{
			Agent:        d.view(a),
			Mode:         v1.OpenMode_OPEN_MODE_ATTACH,
			TerminalPath: path,
		}), nil
	}

	if a.PendingReopen != nil {
		return nil, connect.NewError(connect.CodeUnavailable, fmt.Errorf("%s is reopening; try again in a moment", a.Name))
	}
	if a.SessionId == "" {
		d.learnSession(ctx, actor, a.Id, func(*v1.Agent) bool { return true })
		a, err = d.store.Read(ctx).GetAgent(a.Id)
		if err != nil {
			return nil, err
		}
		if a.SessionId == "" {
			return nil, failedPrecondition("%s never reported a conversation id, so there is nothing to open", a.Name)
		}
	}

	r = d.store.Read(ctx)
	if err := d.hasProcessOnSessionOrWorktree(r, a); err != nil {
		return nil, err
	}

	model, effort := a.Model, a.Effort
	if m.Model != "" {
		model = m.Model
		if m.Effort == "" {
			if me := d.rt.adapters.ModelEffort(ctx, a.Kind, m.Model); me != "" {
				effort = me
			} else if effort == "" {
				effort = namedEffort
			}
		}
	}
	if m.Effort != "" {
		effort = m.Effort
	}
	if !d.goAllowed(r, model) {
		return nil, d.goRefusal(model)
	}
	if a.Kind == claude.Kind && goModel(a.Kind, model) {
		return nil, failedPrecondition("%s runs on the OpenCode Go model %s: its Go key is the daemon's to inject, and a standalone open would have to hand it to your shell. Attach to it with `mesh open` while it runs, or open it on a Claude model", a.Name, model)
	}

	var notes []string
	recreated := false
	branch := a.Branch
	if a.Worktree != "" {
		wmu := d.worktreeLock(a.Worktree)
		wmu.Lock()
		var peer *v1.Peer
		if a.Peer {
			peer = peerOfAgent(r, a)
		}
		if peer != nil {
			branch = ""
			_, statErr := os.Stat(peer.Worktree)
			wasMissing := os.IsNotExist(statErr)
			if err := d.ensurePeerWorktree(ctx, peer); err != nil {
				wmu.Unlock()
				return nil, failedPrecondition("%v", err)
			}
			recreated = wasMissing
		} else {
			if a.Peer {
				branch = ""
			}
			var cerr error
			recreated, _, cerr = ensureWorktree(ctx, a.Repo, a.Worktree, branch, a.BaseCommit)
			if cerr != nil {
				wmu.Unlock()
				return nil, failedPrecondition("%v", cerr)
			}
			if recreated && branch != "" {
				d.includeInto(ctx, a.Repo, a.Worktree)
				notes = append(notes, fmt.Sprintf("the worktree was recreated; remove it with `git worktree remove %s` when done", a.Worktree))
			}
		}
		if filepath.Clean(a.Worktree) != filepath.Clean(a.Repo) {
			// What the daemon set aside for a read-only agent comes back before the user's own session starts.
			if cerr := restoreReadOnlyFences(ctx, d.paths.Agent(a.Id), a.Worktree); cerr != nil {
				d.log.Warn("restoring the worktree's fenced files before open", "agent", a.Name, "err", cerr)
			}
		}
		if a.Kind == agy.Kind {
			if cerr := clearAgyMeshHooks(ctx, a.Worktree); cerr != nil {
				d.log.Warn("clearing agy hooks before open", "agent", a.Name, "err", cerr)
			}
		}
		if a.Kind == codex.Kind {
			clearCodexMCPWorktree(ctx, a.Worktree)
		}
		if a.Kind == cursor.Kind {
			clearCursorMCPWorktree(ctx, a.Worktree)
		}
		wmu.Unlock()
	}

	ad, err := d.rt.adapters.Get(a.Kind)
	if err != nil {
		return nil, err
	}
	baseEnv := standaloneBaseEnv(a)
	// The TUI resumes this agent's conversation, which lives in its account's home: bind the account as a launch does
	// (shadow home, key, the credential variables it outranks), or the CLI would look in the user's own login and start
	// fresh. The delta below is computed against `baseEnv`, so the binding reaches the TUI's environment.
	launchEnv := make(map[string]string, len(baseEnv))
	for k, v := range baseEnv {
		launchEnv[k] = v
	}
	if err := d.accountEnv(ctx, a, launchEnv); err != nil {
		return nil, err
	}
	// An added OpenCode account loads a plugin of the share even here (`addAccountProvider`); the path is taken off the
	// answer below, so it doesn't reach the user's shell.
	if a.Kind == opencode.Kind && a.Account != "" {
		launchEnv["AGENT_MESH_SHARE"] = d.rt.cfg.Share
	}
	launchModel := model
	if isLocalModel(model) { // a local model's engine: started if it sleeps, and the CLI launched on its served id
		if err := d.wakeLocal(ctx, a, model); err != nil {
			return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("%s runs on %s: %w", a.Name, model, err))
		}
		launchModel = d.localBareModel(ctx, a, model)
	}
	if err := d.localLaunchEnv(d.store.Read(ctx), a, a.Kind, model, launchEnv, false); err != nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("%s runs on %s: %w", a.Name, model, err))
	}
	plan, err := ad.PlanLaunch(ctx, connect.NewRequest(&adapterv1.PlanLaunchRequest{
		AgentId:         a.Id,
		AgentName:       a.Name,
		RunId:           a.RunId,
		Role:            a.Role,
		Cwd:             a.Worktree,
		Repo:            a.Repo,
		Model:           launchModel,
		Effort:          effort,
		Binary:          d.rt.cfg.Binaries[a.Kind],
		Env:             launchEnv,
		ResumeSessionId: a.SessionId,
		Standalone:      true,
	}))
	if err != nil {
		return nil, failedPrecondition("planning open for %s: %v", a.Name, err)
	}
	delete(plan.Msg.Env, "AGENT_MESH_SHARE")
	// The TUI's own child reads the agent's database too: the mesh's when its conversation is there, nothing when it is
	// in the user's (OpenCode's default, so the key is left out). A conversation's own row decides, as at a launch, so
	// this holds even for an agent whose folder was trimmed (no marker, no record left). The base env carries no key,
	// so the delta below passes it on.
	if a.Kind == opencode.Kind && !isAdopted(a) {
		if d.explicitOpenCodeDBEnv() {
			// The user's own `OPENCODE_DB` wins and is never seeded or replaced; the TUI's child reads the same key,
			// as it is given (OpenCode resolves it itself), so it opens the database the agent's readers read.
			if plan.Msg.Env == nil {
				plan.Msg.Env = map[string]string{}
			}
			plan.Msg.Env[opencode.DBEnv] = d.rt.cfg.Env[opencode.DBEnv]
		} else {
			userDB := userOpenCodeDB(plan.Msg.Env)
			if _, own := d.openCodeDBFor(a, a.SessionId, userDB); own {
				meshDB := d.paths.OpenCodeDB()
				if d.prepareMeshOpenCodeDB(userDB) || (a.SessionId != "" && openCodeSessionIn(meshDB, a.SessionId)) {
					if plan.Msg.Env == nil {
						plan.Msg.Env = map[string]string{}
					}
					plan.Msg.Env[opencode.DBEnv] = meshDB
				} else { // nothing usable was made: this open runs on the user's database, and its readers must agree
					d.writeOpenCodeDBRecord(a, openCodeDBRecord{DB: openCodeDBRecordUser, Session: a.SessionId})
				}
			}
		}
	}
	if plan.Msg.ResumeMissing && a.HadTurn {
		notes = append(notes, "its conversation was not found where "+cliLabel(a.Kind)+" keeps it: this starts a fresh conversation, with no memory of the earlier one")
	}
	argv := append([]string{}, plan.Msg.Argv...)
	argv = append(argv, m.ExtraArgs...)

	envDelta := map[string]string{}
	for k, v := range plan.Msg.Env {
		if base, had := baseEnv[k]; !had || base != v {
			envDelta[k] = v
		}
	}
	// An added account's binding deletes the inherited credentials that would outrank it, and a map cannot carry a
	// deletion: the TUI starts from the user's terminal environment, where those variables may be set (a GH_TOKEN, an
	// ANTHROPIC_API_KEY). They are named here and removed by the CLI. One the plan sets again stays (it is the
	// account's own binding, an empty value included).
	var unsetEnv []string
	if a.Account != "" {
		for _, k := range accountCredentialEnv[a.Kind] {
			if _, set := envDelta[k]; !set {
				unsetEnv = append(unsetEnv, k)
			}
		}
	}

	return connect.NewResponse(&v1.OpenAgentResponse{
		Agent:             d.view(a),
		Mode:              v1.OpenMode_OPEN_MODE_EXEC,
		Argv:              argv,
		Env:               envDelta,
		UnsetEnv:          unsetEnv,
		Cwd:               a.Worktree,
		Branch:            branch,
		WorktreeRecreated: recreated,
		Notes:             notes,
	}), nil
}

// standaloneBaseEnv is the non-mesh environment passed to PlanLaunch when planning a standalone open (e.g.
// so agy/opencode model lookups find HOME/PATH without leaking AGENT_MESH_* into the returned env).
func standaloneBaseEnv(a *v1.Agent) map[string]string {
	env := map[string]string{}
	for _, k := range inheritedEnv {
		if v, ok := os.LookupEnv(k); ok {
			env[k] = v
		}
	}
	if a.Kind == agy.Kind {
		for _, k := range agy.SessionVars {
			delete(env, k)
		}
	}
	return env
}

// findAgentForOpen resolves ref by id, name (scoped to runID when set; else open runs then closed runs),
// or branch (newest match).
func (d *Daemon) findAgentForOpen(r store.Reader, ref, runID string) (*v1.Agent, error) {
	if a, err := r.GetAgent(ref); err == nil {
		if runID != "" && a.RunId != runID {
			return nil, notFound("no agent %q in run %s", ref, runID)
		}
		return a, nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}

	var found []*v1.Agent
	var err error
	if runID != "" {
		found, err = r.AgentsNamed(runID, ref)
	} else {
		found, err = r.AgentsNamed("", ref)
		if err == nil && len(found) == 0 {
			found, err = r.AgentsNamedClosed(ref)
		}
	}
	if err != nil {
		return nil, err
	}
	if len(found) == 1 {
		return found[0], nil
	}
	if len(found) > 1 {
		names := make([]string, len(found))
		for i, x := range found {
			names[i] = x.Id + " (run " + x.RunId + ")"
		}
		return nil, failedPrecondition("%q names several agents: %s; give an id or --run-id", ref, strings.Join(names, ", "))
	}

	all, err := r.AllAgents()
	if err != nil {
		return nil, err
	}
	for i := len(all) - 1; i >= 0; i-- {
		a := all[i]
		if runID != "" && a.RunId != runID {
			continue
		}
		if a.Branch != "" && a.Branch == ref {
			return a, nil
		}
	}
	if runID != "" {
		return nil, notFound("no agent %q in run %s", ref, runID)
	}
	return nil, notFound("no agent %q", ref)
}
