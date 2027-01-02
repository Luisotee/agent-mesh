package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/say"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// General is the place for work that belongs to no project: each conversation there is an ordinary lead in a run of its
// own, with a lead's rights and nothing more. Its folder is a scratch repo of the daemon's (<state>/setup, the name it had
// as the setup agent's), because the worktree machinery needs a repo; `protocol/GENERAL.md` is its AGENTS.md and CLAUDE.md.
//
// `Run.setup` is left for the apps from before General: they show the one open run that has it as their Operator, which
// StartSetup answers for. It is a label: nothing in the daemon gives a run more, or less, for it.

const (
	// setupHello is the first task of a lead StartSetup starts for a user who has written nothing yet. It is the mesh's, never the user's.
	setupHello = "The user has just opened this chat and written nothing yet. Say hello in one short sentence, say they can ask you anything about agent-mesh or this computer, and end your turn."
	// generalFile is General's rules file, in the share folder's protocol/.
	generalFile = "GENERAL.md"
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

// setupKinds are the CLIs a lead can run on, in the order a first one is looked for.
var setupKinds = []string{"claude", "agy", "opencode", "copilot", "codex", "cursor"}

// generalDir is General's folder, as git names it for its agents (`Agent.repo`, by which the apps group them).
func (d *Daemon) generalDir() string {
	dir := d.paths.Dir
	if p, err := filepath.EvalSymlinks(dir); err == nil {
		dir = p
	}
	return nativePath(filepath.Join(dir, "setup"))
}

// isGeneral reports whether a repo path is General's folder.
func (d *Daemon) isGeneral(repo string) bool {
	return strings.TrimSpace(repo) != "" && sameDir(repo, d.generalDir())
}

// repoLabel is the name a repo's agents carry before their slug: its folder's base name, except General's,
// whose folder is setup (the name it had as the setup agent's) but whose agents read as general-*.
func (d *Daemon) repoLabel(repo string) string {
	if d.isGeneral(repo) {
		return "general"
	}
	return filepath.Base(repo)
}

// repoPrefixes are the name prefixes an agent of repo may carry, label first: repoLabel's, and for General
// also its folder's own, so an agent named before the label (setup-*) still strips to its slug.
func repoPrefixes(repo string) []string {
	base := filepath.Base(repo)
	if base == "setup" {
		return []string{"general-", "setup-"}
	}
	return []string{base + "-"}
}

// stripRepoPrefix is an agent's name without its repo's prefix (its slug), whichever prefix it was named with.
func stripRepoPrefix(name, repo string) string {
	for _, p := range repoPrefixes(repo) {
		if s, ok := strings.CutPrefix(name, p); ok {
			return s
		}
	}
	return name
}

// isGeneralLead reports whether an agent is the lead of a conversation in General (not a plain agent, a recording's included).
func (d *Daemon) isGeneralLead(a *v1.Agent) bool {
	return a.Role == v1.AgentRole_AGENT_ROLE_ROOT && !a.Plain && d.isGeneral(a.Repo)
}

func (d *Daemon) generalRules() (string, error) {
	if d.rt.cfg.Share == "" {
		return "", failedPrecondition("this daemon has no share folder, so General has no rules file (meshd --share)")
	}
	b, err := os.ReadFile(filepath.Join(d.rt.cfg.Share, "protocol", generalFile))
	if err != nil {
		return "", failedPrecondition("the share folder has no protocol/%s: reinstall the daemon", generalFile)
	}
	return string(b), nil
}

// generalRepo makes General's folder, or brings its rules file up to date.
func (d *Daemon) generalRepo(ctx context.Context) (string, error) {
	rules, err := d.generalRules()
	if err != nil {
		return "", err
	}
	d.generalMu.Lock() // two starts at once: one commit of the rules
	defer d.generalMu.Unlock()
	return d.rulesRepo(ctx, d.generalDir(), rules, "General's rules")
}

// withGeneralBrowser gives a lead in General the user's browser (`--chrome`, which browserLaunch translates), where its
// CLI has one and this host has the program it needs: nobody asked for it, so a missing one is not reported.
func (d *Daemon) withGeneralBrowser(r store.Reader, kind, model string, args []string) []string {
	if kind != claude.Kind && !injectedKind(kind) || slices.Contains(args, "--chrome") {
		return args
	}
	if browserInject(kind, model) {
		if _, ok := d.browseEntry(r, nil); !ok {
			return args
		}
	}
	return append(slices.Clone(args), "--chrome")
}

// renewGeneralRules gives the worktree of a lead in General today's rules, when its branch has older ones (the setup agent's,
// or an earlier release's). The branch moves to the folder's commit of them, its base with it: a commit of the branch's own
// would count as unpushed work, which keeps a worktree from being archived. Under the worktree's lock.
func (d *Daemon) renewGeneralRules(ctx context.Context, a *v1.Agent) {
	err := func() error {
		rules, err := d.generalRules()
		if err != nil {
			return err
		}
		if b, err := os.ReadFile(filepath.Join(a.Worktree, "AGENTS.md")); err == nil && string(b) == rules {
			return nil
		}
		repo, err := d.generalRepo(ctx)
		if err != nil {
			return err
		}
		head, err := git(ctx, repo, "rev-parse", "--verify", "HEAD^{commit}")
		if err != nil {
			return err
		}
		if _, err := git(ctx, a.Worktree, "-c", "core.hooksPath=/dev/null", "merge", "-q", "--ff-only", head); err != nil {
			_, err := d.rulesRepo(ctx, a.Worktree, rules, "General's rules") // the chat committed something here itself
			return err
		}
		return d.store.Write(ctx, meshdActor, "", func(t *store.Tx) error {
			cur, err := t.GetAgent(a.Id)
			if err != nil {
				return err
			}
			cur.BaseCommit = head
			return t.PutAgent(cur)
		})
	}()
	if err != nil {
		d.log.Warn("giving a chat General's rules", "agent", a.Name, "err", err)
	}
}

// adoptGeneral carries what the setup agent left into General, once: its run gets a title of its own as any conversation
// does, and the worktree of its lead gets General's rules in place of the setup agent's, which promised rights it has no more.
func (d *Daemon) adoptGeneral(ctx context.Context) {
	runs, err := d.store.Read(ctx).ListRuns(true)
	if err != nil {
		d.log.Warn("bringing the setup agent's chat into General", "err", err)
		return
	}
	for _, run := range runs {
		if !run.Setup {
			continue
		}
		if run.TitleSource == "" {
			if err := d.store.Write(ctx, meshdActor, "", func(t *store.Tx) error {
				cur, err := t.GetRun(run.Id)
				if err != nil || cur.TitleSource != "" {
					return err
				}
				cur.TitleSource = "auto"
				return t.UpdateRun(cur)
			}); err != nil {
				d.log.Warn("letting the setup agent's run be titled", "run", run.Id, "err", err)
			}
		}
		agents, err := d.store.Read(ctx).ListAgents(run.Id)
		if err != nil {
			continue
		}
		for _, a := range agents {
			if !d.isGeneralLead(a) || a.Worktree == "" {
				continue
			}
			mu := d.worktreeLock(a.Worktree)
			mu.Lock()
			if pathExists(a.Worktree) { // an archived one gets them when it is made again (prepareWorktreeForTask)
				d.renewGeneralRules(ctx, a)
			}
			mu.Unlock()
		}
	}
}

// StartSetup is how an app from before General opens its Operator, and `mesh setup`: it returns the conversation in General
// that is flagged for it (a stopped one is resumed), or starts one. With `fresh` a new conversation starts always, and the
// one before it stays in General as an ordinary one, ended unless agents of its still work. One whose chat can never come
// back (setupLost) gives way to a new one; any other refusal of the resume is returned. `message` is the user's first
// words: the task of a new one, a prompt to one that is there.
func (d *Daemon) StartSetup(ctx context.Context, req *connect.Request[v1.StartSetupRequest]) (*connect.Response[v1.StartSetupResponse], error) {
	m := req.Msg
	if _, err := d.generalRules(); err != nil {
		return nil, err
	}
	message := CleanPrompt(m.Message)
	if len(message) > maxPrompt {
		return nil, invalid("the message is longer than %d bytes", maxPrompt)
	}
	requested := strings.TrimSpace(m.Kind)
	if requested != "" {
		if reason := d.cliUnavailableReason(requested); reason != "" {
			return nil, failedPrecondition("%s", reason)
		}
		if !d.installed(requested) {
			return nil, failedPrecondition("%s", notInstalled(requested))
		}
	}
	// One at a time, so two apps (or a double click) can't start two.
	d.setupMu.Lock()
	defer d.setupMu.Unlock()

	if !d.hasGit() || !slices.ContainsFunc(setupKinds, d.usableCLI) {
		d.growPathFromShell(ctx, shellPathGap) // it may have been installed a moment ago
	}
	if !d.hasGit() {
		return nil, connect.NewError(connect.CodeFailedPrecondition, errNoGit)
	}
	if !slices.ContainsFunc(setupKinds, d.usableCLI) {
		return nil, d.setupNoCLI()
	}
	r := d.store.Read(ctx)
	if mid := m.Meta.GetMutationId(); mid != "" {
		// The same request again: the agent it started is the answer, not one more to start.
		if pr, resp, err := r.Mutation(auth.ActorFrom(ctx).Id, mid); err == nil && pr == agentmeshv1connect.MeshServiceSpawnAgentProcedure {
			done := &v1.SpawnAgentResponse{}
			if err := proto.Unmarshal(resp, done); err != nil {
				return nil, err
			}
			run, err := r.GetRun(done.Agent.GetRunId())
			if err != nil {
				return nil, err
			}
			return connect.NewResponse(&v1.StartSetupResponse{Agent: done.Agent, Run: run}), nil
		}
	}
	old, err := setupRuns(r)
	if err != nil {
		return nil, err
	}
	note := ""
	if len(old) > 0 && !m.Fresh {
		root, err := ownRoot(r, old[0].Id)
		if err == nil && (requested == "" || root.Kind == requested) {
			out, err := d.continueSetup(ctx, m, old[0], root, message)
			if err == nil {
				return connect.NewResponse(out), nil
			}
			// Its chat is the user's: only one that can never come back gives way. Anything else (its CLI logged out, its
			// engine down, a limit, no memory) passes, or is the user's to mend, and a new chat is one `fresh` away.
			if ctx.Err() != nil || connect.CodeOf(err) == connect.CodeResourceExhausted || !setupLost(ctx, root) {
				return nil, err
			}
			note = say.Say("The earlier chat with the operator could not be brought back ({reason}), so this is a new one.", errMessage(err))
		}
	}

	started, err := d.startRun(ctx, connect.NewRequest(&v1.StartRunRequest{Title: foldText(message, 60), AutoTitle: true}), func(run *v1.Run) { run.Setup = true })
	if err != nil {
		return nil, err
	}
	run := started.Msg.Run
	sctx, task := ctx, message
	if strings.TrimSpace(message) == "" {
		sctx, task = context.WithValue(ctx, meshTaskCtxKey{}, true), setupHello
	}
	res, err := d.SpawnAgent(sctx, connect.NewRequest(&v1.SpawnAgentRequest{Meta: m.Meta, RunId: run.Id, Repo: d.generalDir(), Slug: "lead",
		Role: v1.AgentRole_AGENT_ROLE_ROOT, Kind: requested, Tier: m.Tier, Task: task}))
	if err != nil {
		d.unflagSetup(ctx, run.Id)
		d.dropEmptyRun(context.WithoutCancel(ctx), run.Id)
		return nil, err
	}
	for _, was := range old {
		d.leaveSetup(ctx, was)
	}
	if i := strings.Index(res.Msg.Note, localPassedStart); i >= 0 { // a local model that did not load: the rest is a lead's to read
		note = strings.TrimSpace(note + " " + res.Msg.Note[i:])
	}
	return connect.NewResponse(&v1.StartSetupResponse{Agent: res.Msg.Agent, Run: run, Note: note}), nil
}

// setupRuns are the runs flagged for the older apps, the one to go on in first: an open one, then the newest.
func setupRuns(r store.Reader) ([]*v1.Run, error) {
	runs, err := r.ListRuns(true)
	if err != nil {
		return nil, err
	}
	runs = slices.DeleteFunc(runs, func(run *v1.Run) bool { return !run.Setup })
	open := func(run *v1.Run) int {
		if run.Status == v1.RunStatus_RUN_STATUS_OPEN {
			return 0
		}
		return 1
	}
	slices.SortStableFunc(runs, func(a, b *v1.Run) int {
		if c := open(a) - open(b); c != 0 {
			return c
		}
		return b.CreatedAt.AsTime().Compare(a.CreatedAt.AsTime())
	})
	return runs, nil
}

// continueSetup goes on in the conversation that is there, resumed when it is stopped, and gives it the message as a prompt.
func (d *Daemon) continueSetup(ctx context.Context, m *v1.StartSetupRequest, run *v1.Run, root *v1.Agent, message string) (*v1.StartSetupResponse, error) {
	out := &v1.StartSetupResponse{Agent: root, Run: run, AlreadyRunning: true}
	if stopped(root) {
		if why := d.cliSkipReason(root.Kind); why != "" { // said now, not at a launch after the answer
			return nil, failedPrecondition("this chat can't come back: %s is %s", cliLabel(root.Kind), why)
		}
		res, err := d.ResumeAgent(ctx, connect.NewRequest(&v1.ResumeAgentRequest{Meta: m.Meta, Agent: root.Id, RunId: root.RunId}))
		if err != nil {
			now, gerr := d.store.Read(ctx).GetAgent(root.Id)
			if gerr != nil || stopped(now) {
				return nil, err
			}
			out.Agent = now // a message brought it back meanwhile
		} else {
			out.Agent, out.AlreadyRunning = res.Msg.Agent, false
			if was, now := root.Model, res.Msg.Reopen.GetModel(); now != "" && now != was {
				out.Note = backOn(was, now)
			}
		}
		if cur, err := d.store.Read(ctx).GetRun(run.Id); err == nil {
			out.Run = cur // the resume opened it
		}
	}
	if strings.TrimSpace(message) == "" {
		return out, nil
	}
	// Under an id of its own: the request's may be the resume's.
	meta := &v1.RequestMeta{ExpiresAt: m.Meta.GetExpiresAt()}
	if mid := m.Meta.GetMutationId(); mid != "" {
		meta.MutationId = mid + ":message"
	}
	_, err := d.PromptAgent(ctx, connect.NewRequest(&v1.PromptAgentRequest{Meta: meta, Agent: out.Agent.Id, Text: message}))
	return out, err
}

// unflagSetup makes a flagged run an ordinary one for the older apps too.
func (d *Daemon) unflagSetup(ctx context.Context, runID string) {
	if err := d.store.Write(context.WithoutCancel(ctx), nil, "", func(t *store.Tx) error {
		run, err := t.GetRun(runID)
		if err != nil || !run.Setup {
			return err
		}
		run.Setup = false
		if err := t.UpdateRun(run); err != nil {
			return err
		}
		_, err = t.AppendEvent(&v1.Event{RunId: run.Id, Payload: &v1.Event_RunStarted{RunStarted: &v1.RunStarted{Run: run}}})
		return err
	}); err != nil {
		d.log.Warn("taking the older apps' mark off a run", "run", runID, "err", err)
	}
}

// leaveSetup makes the chat a new one took the place of an ordinary conversation, ended unless agents of its still work.
func (d *Daemon) leaveSetup(ctx context.Context, run *v1.Run) {
	d.unflagSetup(ctx, run.Id)
	r := d.store.Read(ctx)
	root, err := ownRoot(r, run.Id)
	if err != nil || stopped(root) {
		return
	}
	agents, err := r.ListAgents(run.Id)
	if err != nil || slices.ContainsFunc(agents, func(a *v1.Agent) bool { return a.Id != root.Id && !stopped(a) }) {
		return
	}
	if _, err := d.RetireAgent(context.WithoutCancel(ctx), connect.NewRequest(&v1.RetireAgentRequest{Agent: root.Id})); err != nil {
		d.log.Warn("ending the chat a new one took the place of", "agent", root.Name, "err", err)
	}
}

// setupLost reports whether a lead's chat can never come back: it has none, or its worktree is gone and so is the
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

// setupNoCLI is the refusal when no CLI can start a lead: none installed, or every installed one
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
