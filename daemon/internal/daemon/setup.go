package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/ids"
	"github.com/Luisotee/agent-mesh/daemon/internal/say"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// The first-run setup agent: a lead agent (role root) in a run flagged `setup`, started in a scratch repo of the
// host's own and instructed by `protocol/SETUP.md` of the share folder. It is an ordinary agent in every other
// way (chat view, doorbell, resume), so it needs no actor class of its own: the run's flag is what widens its
// rights, for three actions that only the host's own device may otherwise call (requireHostOrSetup).

const (
	setupRunTitle = "Setup"
	setupSlug     = "agent"
	// setupHello is the first task of a setup agent the user has written nothing to yet. It is the mesh's, never the user's.
	setupHello = "The user has just opened this chat and written nothing yet. Say hello in one short sentence, say they can ask you anything about agent-mesh or this computer, and end your turn."
	// setupFile is the instructions file, in the share folder's protocol/.
	setupFile = "SETUP.md"
)

func isHello(m *v1.Message) bool {
	return m.From.GetId() == meshActor.Id && m.Type == v1.MessageType_MESSAGE_TYPE_TASK && m.Body == setupHello
}

// dropHello marks the greeting task read once the user has written, and returns its id: a process that starts later (a
// model that takes over at a limit) would be told they wrote nothing, and leave what they asked unanswered.
func dropHello(tx *store.Tx, a *v1.Agent) (string, error) {
	unread, err := tx.Inbox(a.Id, false)
	if err != nil {
		return "", err
	}
	i := slices.IndexFunc(unread, isHello)
	if i < 0 {
		return "", nil
	}
	agents, err := tx.ListAgents(a.RunId) // a lead moved to another CLI is another agent
	if err != nil {
		return "", err
	}
	if !slices.ContainsFunc(agents, func(b *v1.Agent) bool {
		return len(sentOf(tx.Reader, b.Id)) > 0 || !lastWord(tx.Reader, b.Id).IsZero()
	}) {
		return "", nil
	}
	m := unread[i]
	m.ReadAt = tsOf(tx.Now())
	if m.DeliveredAt == nil {
		m.DeliveredAt = m.ReadAt
	}
	return m.Id, tx.PutMessage(m)
}

// meshTaskCtxKey marks a spawn whose task is the mesh's own, not the words of whoever asked for the agent.
type meshTaskCtxKey struct{}

// setupKinds is the order StartSetup picks a CLI in when none is named.
var setupKinds = []string{"claude", "agy", "opencode", "copilot", "codex", "cursor"}

// isSetupRun reports whether a run is the setup run.
func (d *Daemon) isSetupRun(r store.Reader, runID string) bool {
	if runID == "" {
		return false
	}
	run, err := r.GetRun(runID)
	return err == nil && run.Setup && run.Status == v1.RunStatus_RUN_STATUS_OPEN
}

// isSetupFolder reports whether a repo path is the setup agent's scratch repo (<state>/setup).
func (d *Daemon) isSetupFolder(repo string) bool {
	if strings.TrimSpace(repo) == "" {
		return false
	}
	want := filepath.Join(d.paths.Dir, "setup")
	if filepath.Clean(repo) == filepath.Clean(want) {
		return true
	}
	a, errA := filepath.EvalSymlinks(repo)
	b, errB := filepath.EvalSymlinks(want)
	return errA == nil && errB == nil && a == b
}

// requireHostOrSetup lets the host's own device through, and the root of the setup run: the setup agent pairs
// devices and reads the tailnet for the user, which no other agent may.
func (d *Daemon) requireHostOrSetup(ctx context.Context) error {
	actor := auth.ActorFrom(ctx)
	if actor != nil && actor.Id == localDeviceID {
		return nil
	}
	if actor != nil && actor.Class == v1.ActorClass_ACTOR_CLASS_ROOT && d.isSetupRun(d.store.Read(ctx), actor.RunId) {
		return nil
	}
	return denied("only the host's own device, or the setup agent, may manage paired devices")
}

// StartSetup starts the setup agent, or returns the one that runs (a retired or exited one is resumed). With `fresh` the
// one there is retired and a new conversation starts instead, always. The run and the scratch repo are made once; calling
// it again, from another app or the CLI, lands on the same agent. One whose chat can never come back (setupLost) gives way
// to a new one; any other refusal of the resume is returned, and nobody loses a chat over it. `message` is the user's
// first words: the task of a new one, a prompt to one that is there.
func (d *Daemon) StartSetup(ctx context.Context, req *connect.Request[v1.StartSetupRequest]) (*connect.Response[v1.StartSetupResponse], error) {
	if d.rt.cfg.Share == "" {
		return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("this daemon has no share folder, so the setup agent has no instructions (meshd --share)"))
	}
	if _, err := os.Stat(filepath.Join(d.rt.cfg.Share, "protocol", setupFile)); err != nil {
		return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("the share folder has no protocol/%s: reinstall the daemon", setupFile))
	}
	message := CleanPrompt(req.Msg.Message)
	if len(message) > maxPrompt {
		return nil, invalid("the message is longer than %d bytes", maxPrompt)
	}
	// One that is there gets the message as a prompt, under an id of its own: the request's may be the resume's.
	prompt := func(a *v1.Agent) error {
		if strings.TrimSpace(message) == "" {
			return nil
		}
		meta := &v1.RequestMeta{ExpiresAt: req.Msg.Meta.GetExpiresAt()}
		if mid := req.Msg.Meta.GetMutationId(); mid != "" {
			meta.MutationId = mid + ":message"
		}
		_, err := d.PromptAgent(ctx, connect.NewRequest(&v1.PromptAgentRequest{Meta: meta, Agent: a.Id, Text: message}))
		return err
	}
	requested := strings.TrimSpace(req.Msg.Kind)
	if requested != "" {
		if reason := d.cliUnavailableReason(requested); reason != "" {
			return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New(reason+": the setup agent was not started"))
		}
		if !d.installed(requested) {
			return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("%s: the setup agent was not started", notInstalled(requested)))
		}
	}
	// Without a tier asked for, a lighter one is better than a model at its limit: a CLI's mid models may all draw on a
	// plan that is spent, while its light ones are free.
	tiers := []string{req.Msg.Tier}
	if req.Msg.Tier == "" {
		tiers = []string{"mid", "light"}
	}
	// One at a time, so two apps (or a double click) can't make two setup runs.
	d.setupMu.Lock()
	defer d.setupMu.Unlock()

	if !d.hasGit() || !slices.ContainsFunc(setupKinds, d.usableCLI) {
		d.growPathFromShell(ctx, shellPathGap) // it may have been installed a moment ago
	}
	if !d.hasGit() {
		return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("%w: the setup agent was not started", errNoGit))
	}
	run, err := d.setupRun(ctx, req.Msg.Meta)
	if err != nil {
		return nil, err
	}
	r := d.store.Read(ctx)
	if mid := req.Msg.Meta.GetMutationId(); mid != "" && req.Msg.Fresh {
		// The same request again: its new agent is the answer, not one more to replace.
		if _, resp, err := r.Mutation(auth.ActorFrom(ctx).Id, mid); err == nil {
			done := &v1.SpawnAgentResponse{}
			if err := proto.Unmarshal(resp, done); err != nil {
				return nil, err
			}
			return connect.NewResponse(&v1.StartSetupResponse{Agent: done.Agent, Run: run}), nil
		}
	}
	agents, err := r.ListAgents(run.Id)
	if err != nil {
		return nil, err
	}
	// The run's live lead, not the first root a list gives: a setup agent the user switched to another CLI left its
	// predecessor retired behind it, and that one is not the agent to resume or compare kinds with.
	root, rootErr := ownRoot(r, run.Id)
	if rootErr != nil && len(agents) > 0 {
		return nil, rootErr
	}
	for _, a := range agents {
		if a.Role == v1.AgentRole_AGENT_ROLE_ROOT && !stopped(a) {
			root = a // the one that runs, whatever an exited one before it says
		}
	}
	first, note := requested, ""
	if root != nil && !req.Msg.Fresh && (requested == "" || root.Kind == requested) {
		if !stopped(root) {
			if err := d.retireStoppedSetup(ctx, run.Id); err != nil {
				return nil, err
			}
			return connect.NewResponse(&v1.StartSetupResponse{Agent: root, Run: run, AlreadyRunning: true}), prompt(root)
		}
		res, err := d.resumeSetup(ctx, req.Msg.Meta, root)
		if err == nil {
			note := ""
			if was, now := root.Model, res.Reopen.GetModel(); now != "" && now != was {
				note = backOn(was, now)
			}
			return connect.NewResponse(&v1.StartSetupResponse{Agent: res.Agent, Run: run, Note: note}), prompt(res.Agent)
		}
		now, gerr := d.store.Read(ctx).GetAgent(root.Id)
		if gerr != nil {
			return nil, err
		}
		if !stopped(now) { // a message brought it back meanwhile
			return connect.NewResponse(&v1.StartSetupResponse{Agent: now, Run: run, AlreadyRunning: true}), prompt(now)
		}
		// Its chat is the user's: only one that can never come back gives way. Anything else (its CLI logged out, its
		// engine down, a limit, no memory) passes, or is the user's to mend, and a new chat is one `fresh` away.
		if code := connect.CodeOf(err); ctx.Err() != nil || code == connect.CodeResourceExhausted || !setupLost(ctx, now) {
			return nil, err
		}
		root = now
		note = say.Say("The earlier chat with the operator could not be brought back ({reason}), so this is a new one.", errMessage(err))
	}
	if first == "" && root != nil {
		first = root.Kind // the CLI the user had it on, while it can run
	}
	agent, passed, err := d.newSetupAgent(ctx, req.Msg.Meta, run, root, d.setupOrder(first, requested != ""), tiers, message)
	if err != nil {
		return nil, err
	}
	if note == "" {
		note = passed
	}
	if note != "" {
		if err := d.store.Write(context.WithoutCancel(ctx), nil, "", func(tx *store.Tx) error {
			_, err := d.tellQuietTx(tx, agent, nil, note)
			return err
		}); err != nil {
			d.log.Warn("telling the new operator why it is new", "err", err)
		}
	}
	return connect.NewResponse(&v1.StartSetupResponse{Agent: agent, Run: run, Note: note}), nil
}

// resumeSetup resumes the setup agent; a CLI that was removed or logged out is said now, not at a launch after the answer.
func (d *Daemon) resumeSetup(ctx context.Context, meta *v1.RequestMeta, a *v1.Agent) (*v1.ResumeAgentResponse, error) {
	if why := d.cliSkipReason(a.Kind); why != "" {
		return nil, failedPrecondition("the operator can't come back: %s is %s", cliLabel(a.Kind), why)
	}
	res, err := d.ResumeAgent(ctx, connect.NewRequest(&v1.ResumeAgentRequest{Meta: meta, Agent: a.Id, RunId: a.RunId}))
	if err != nil {
		return nil, err
	}
	return res.Msg, nil
}

// setupLost reports whether a setup agent's chat can never come back: it has none, or its worktree is gone and so is the
// branch it would be made from again.
func setupLost(ctx context.Context, a *v1.Agent) bool {
	if a.SessionId == "" {
		return true
	}
	if a.Worktree == "" || pathExists(a.Worktree) {
		return false
	}
	if !pathExists(a.Repo) {
		return true
	}
	out, err := git(ctx, a.Repo, "branch", "--list", a.Branch)
	return err == nil && strings.TrimSpace(out) == ""
}

// setupLaunchTime bounds the start of a new setup agent, which goes on when the app that asked goes away.
const setupLaunchTime = 5 * time.Minute

// setupOrder is the CLIs a new setup agent is tried on: `first` when it can run, then the others in setupKinds' order
// (installed and not known logged out), or `first` alone when the user named it.
func (d *Daemon) setupOrder(first string, only bool) []string {
	if only {
		return []string{first}
	}
	var out []string
	for _, k := range dedupe(append([]string{first}, setupKinds...)) {
		if k != "" && d.usableCLI(k) {
			out = append(out, k)
		}
	}
	return out
}

// newSetupAgent starts a new setup agent in the run, on the first CLI of kinds that has a model with quota in the first of
// tiers, then in the next, else on the first that starts at all.
// The old one, if any, is retired only once there is a CLI to try, and is brought back when
// nothing started and it was running. passed says why a local model that was to be its first did not take it, "" when none was.
func (d *Daemon) newSetupAgent(ctx context.Context, meta *v1.RequestMeta, run *v1.Run, old *v1.Agent, kinds, tiers []string, message string) (agent *v1.Agent, passed string, err error) {
	if len(kinds) == 0 {
		return nil, "", d.setupNoCLI()
	}
	// From here the old chat is on its way out: an app that disconnects must not leave the user between the two.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), setupLaunchTime)
	defer cancel()
	stopping, release := d.stopCtx()
	defer release()
	defer context.AfterFunc(stopping, cancel)()
	if old != nil {
		cur, err := d.store.Read(ctx).GetAgent(old.Id) // a message may have brought it back meanwhile
		if err != nil {
			return nil, "", err
		}
		old = cur
	}
	repo, err := d.setupRepo(ctx)
	if err != nil {
		return nil, "", err
	}
	slug, err := setupFreeSlug(d.store.Read(ctx), run.Id)
	if err != nil {
		return nil, "", err
	}
	ran := old != nil && !stopped(old)
	if old != nil && old.State != v1.AgentState_AGENT_STATE_RETIRED {
		// The setup path owns this root's retire-and-respawn (its task is the setup, not the run), so it does not go by
		// switchRoot.
		if _, err := d.RetireAgent(ctx, connect.NewRequest(&v1.RetireAgentRequest{Agent: old.Id})); err != nil {
			return nil, "", err
		}
	}
	if err := d.retireStoppedSetup(ctx, run.Id); err != nil {
		return nil, "", err
	}
	spawnCtx, task := withDaemonPick(ctx), message
	if strings.TrimSpace(message) == "" {
		spawnCtx, task = context.WithValue(spawnCtx, meshTaskCtxKey{}, true), setupHello
	}
	spawn := func(kind, tier string) (*v1.Agent, error) {
		res, err := d.SpawnAgent(spawnCtx, connect.NewRequest(&v1.SpawnAgentRequest{Meta: meta, RunId: run.Id, Repo: repo,
			Slug: slug, Role: v1.AgentRole_AGENT_ROLE_ROOT, Kind: kind, Tier: tier, Task: task}))
		if err != nil {
			return nil, err
		}
		if i := strings.Index(res.Msg.Note, localPassedStart); i >= 0 {
			passed = res.Msg.Note[i:]
		}
		return res.Msg.Agent, nil
	}
	var failed error
	tried := map[string]bool{}
	try := func(kind, tier string) *v1.Agent {
		if tried[kind+"/"+tier] {
			return nil
		}
		tried[kind+"/"+tier] = true
		agent, err := spawn(kind, tier)
		if err != nil && failed == nil {
			failed = err
		}
		return agent
	}
	for _, tier := range tiers {
		for _, k := range kinds {
			if d.setupHasQuota(ctx, k, tier) {
				if agent := try(k, tier); agent != nil {
					return agent, passed, nil
				}
			}
		}
	}
	for _, k := range kinds {
		if agent := try(k, tiers[0]); agent != nil {
			return agent, passed, nil
		}
	}
	if ran {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute) // its own time: the starts may have used theirs up
		defer cancel()
		if _, err := d.ResumeAgent(ctx, connect.NewRequest(&v1.ResumeAgentRequest{Agent: old.Id, RunId: run.Id})); err != nil {
			d.log.Warn("bringing the operator back after no new one started", "err", err)
		}
	}
	return nil, "", failed
}

// retireStoppedSetup retires the run's exited setup agents: RetireAgent leaves one exited, and it would count as the
// run's lead before the new one (ownRoot, and the apps).
func (d *Daemon) retireStoppedSetup(ctx context.Context, runID string) error {
	return d.store.Write(ctx, nil, "", func(tx *store.Tx) error {
		agents, err := tx.ListAgents(runID)
		if err != nil {
			return err
		}
		for _, a := range agents {
			if a.Role != v1.AgentRole_AGENT_ROLE_ROOT || a.State != v1.AgentState_AGENT_STATE_EXITED {
				continue
			}
			a.State, a.StateDetail = v1.AgentState_AGENT_STATE_RETIRED, ""
			if err := tx.PutAgent(a); err != nil {
				return err
			}
			if _, err := tx.AppendEvent(&v1.Event{RunId: a.RunId, AgentId: a.Id, Payload: &v1.Event_AgentRetired{
				AgentRetired: &v1.AgentRetired{Reason: "replaced by a new setup agent"}}}); err != nil {
				return err
			}
		}
		return nil
	})
}

// setupHasQuota reports whether a CLI's tier has a model that may run and is held at no limit now.
func (d *Daemon) setupHasQuota(ctx context.Context, kind, tier string) bool {
	d.warmForPick(ctx, kind, tier, "", "") // a new host has read no meter yet
	r := d.store.Read(ctx)
	model, _, account, err := d.pickInJobOn(r, "", "", kind, tier, "", "", "", "the operator", false, "", "", lean{})
	if err != nil {
		return false
	}
	until, _ := d.entryHold(r, kind, account, model, d.now())
	return until.IsZero()
}

// setupFreeSlug is the slug of a new setup agent: a retired one keeps its name and worktree, so the next free one.
func setupFreeSlug(r store.Reader, runID string) (string, error) {
	name, err := uniqueAgentName(r, runID, "setup-"+setupSlug) // the scratch repo's folder, then the slug
	return strings.TrimPrefix(name, "setup-"), err
}

// setupNoCLI is the refusal when no CLI can start the setup agent: none installed, or every installed one
// proven logged out (the message names the login that unblocks it, rather than starting one that cannot run).
func (d *Daemon) setupNoCLI() error {
	var out []string
	for _, k := range setupKinds {
		if d.installed(k) {
			out = append(out, fmt.Sprintf("%s (`%s`)", cliName(k), loginCommand(k)))
		}
	}
	if len(out) > 0 {
		return connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf(
			"every agent CLI on %s is logged out: sign in to one there, or from the app's list of CLIs, then try again: %s",
			d.hostName, strings.Join(out, ", ")))
	}
	return connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf(
		"no agent CLI is installed on %s: install Claude Code, Antigravity, OpenCode, Copilot, Codex or Grok Build there, or from the app's list of CLIs, then try again", d.hostName))
}

// setupRun finds the open setup run or makes it.
func (d *Daemon) setupRun(ctx context.Context, meta *v1.RequestMeta) (*v1.Run, error) {
	runs, err := d.store.Read(ctx).ListRuns(false)
	if err != nil {
		return nil, err
	}
	for _, run := range runs {
		if run.Setup && run.Status == v1.RunStatus_RUN_STATUS_OPEN {
			return run, nil
		}
	}
	out := &v1.StartRunResponse{}
	// The run is not written under the request's mutation id: SpawnAgent below is, and one id can't serve both.
	_, err = d.write(ctx, nil, agentmeshv1connect.MeshServiceStartSetupProcedure, out, func(t *store.Tx) error {
		run := &v1.Run{Id: ids.New("r", 6), Title: setupRunTitle, Status: v1.RunStatus_RUN_STATUS_OPEN,
			CreatedAt: tsOf(t.Now()), CreatedBy: t.Actor, Setup: true}
		if err := t.PutRun(run); err != nil {
			return err
		}
		if err := d.ensureRunDir(run.Id); err != nil {
			return err
		}
		if _, err := t.AppendEvent(&v1.Event{RunId: run.Id, Payload: &v1.Event_RunStarted{RunStarted: &v1.RunStarted{Run: run}}}); err != nil {
			return err
		}
		out.Run = run
		return nil
	})
	return out.Run, err
}

// setupRepo makes the scratch git repo the setup agent's worktree comes from (<state>/setup): the worktree machinery needs a
// repo, and the agent has no project of its own. It holds SETUP.md as the rules every CLI loads by itself, so the first
// thing a model does is answer, not read a file.
func (d *Daemon) setupRepo(ctx context.Context) (string, error) {
	rules, err := os.ReadFile(filepath.Join(d.rt.cfg.Share, "protocol", setupFile))
	if err != nil {
		return "", err
	}
	return d.rulesRepo(ctx, filepath.Join(d.paths.Dir, "setup"), string(rules), "setup agent's instructions")
}
