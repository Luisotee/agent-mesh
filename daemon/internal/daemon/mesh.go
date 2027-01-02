package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/agy"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/codex"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/copilot"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/cursor"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/events"
	"github.com/Luisotee/agent-mesh/daemon/internal/ids"
	"github.com/Luisotee/agent-mesh/daemon/internal/reviewclass"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
	"github.com/Luisotee/agent-mesh/daemon/internal/update"
)

// IsAgent reports whether an actor class is an agent's (not a device's).
func IsAgent(c v1.ActorClass) bool {
	switch c {
	case v1.ActorClass_ACTOR_CLASS_ROOT, v1.ActorClass_ACTOR_CLASS_WORKER,
		v1.ActorClass_ACTOR_CLASS_ASKER, v1.ActorClass_ACTOR_CLASS_REVIEWER,
		v1.ActorClass_ACTOR_CLASS_RESEARCHER:
		return true
	}
	return false
}

// ClassOf is the actor class an agent's token gets for its role.
func ClassOf(role v1.AgentRole) v1.ActorClass {
	switch role {
	case v1.AgentRole_AGENT_ROLE_ROOT:
		return v1.ActorClass_ACTOR_CLASS_ROOT
	case v1.AgentRole_AGENT_ROLE_WORKER:
		return v1.ActorClass_ACTOR_CLASS_WORKER
	case v1.AgentRole_AGENT_ROLE_ASKER:
		return v1.ActorClass_ACTOR_CLASS_ASKER
	case v1.AgentRole_AGENT_ROLE_REVIEWER:
		return v1.ActorClass_ACTOR_CLASS_REVIEWER
	case v1.AgentRole_AGENT_ROLE_RESEARCHER:
		return v1.ActorClass_ACTOR_CLASS_RESEARCHER
	}
	return v1.ActorClass_ACTOR_CLASS_UNSPECIFIED
}

// restrictedViewer is the agent id whose own text-bearing events are all an actor may read: an asker, a reviewer or
// a researcher (read-only, short-lived, and may run on a third-party model, so the run's other messages are not
// theirs to read: ListMessages withholds them from every agent but the root too), and a worker on a free model,
// whose provider may keep what it reads — unless `models.training` is `accept_all` and the worker is no guest or
// recording agent, when it is trusted like a paid worker (trustedAgentRow's widening; a row that can't be read
// widens nothing). A stream decides this when it starts. Empty: the actor sees the run's events whole.
func (d *Daemon) restrictedViewer(ctx context.Context, actor *v1.Actor) string {
	switch actor.GetClass() {
	case v1.ActorClass_ACTOR_CLASS_ASKER, v1.ActorClass_ACTOR_CLASS_REVIEWER, v1.ActorClass_ACTOR_CLASS_RESEARCHER:
		return actor.Id
	case v1.ActorClass_ACTOR_CLASS_WORKER:
		r := d.store.Read(ctx)
		a, err := r.GetAgent(actor.Id)
		if err != nil || a == nil {
			return actor.Id
		}
		if d.freeAgent(a) {
			mode, read := d.trainingModeRead(r)
			if !read || mode != "accept_all" || d.recordingRun(r, a.RunId) || d.guestBarred(r, a) {
				return actor.Id
			}
		}
	}
	return ""
}

// trustedAgentRow is the caller's own agent row when it is one of the user's own agents in the trusted tier: a
// root or worker (never an asker, reviewer or researcher, which read other people's text by design) on a model
// that is not a free (training-on-prompts) model, or on a free model when `models.training` is `accept_all` (the
// user accepted that a free model of their own agent may be told and trusted like a paid one; on a host that has
// not accepted, a free model keeps the old limits). The free-model widening mirrors knowledgeHolder: no agent of
// a guest run led by a host this host does not mark owned, and none opened on a recording. Fail-closed: no row
// loaded is not trusted, and an unreadable `models.training` accepts nothing.
func (d *Daemon) trustedAgentRowR(r store.Reader, actor *v1.Actor) (*v1.Agent, bool) {
	if actor == nil || (actor.Class != v1.ActorClass_ACTOR_CLASS_ROOT && actor.Class != v1.ActorClass_ACTOR_CLASS_WORKER) || d.store == nil {
		return nil, false
	}
	a, err := r.GetAgent(actor.Id)
	if err != nil || a == nil {
		return nil, false
	}
	// The bars come before the paid shortcut: a guest bridge root has no model at all (so it is never a "free
	// model"), and a paid model of a guest run led by a host this host does not own, or of a recording run, is
	// no more the user's own agent than a free one. guestBarred already bars the bridge row itself.
	if a.Bridge || d.guestBarred(r, a) || d.recordingRun(r, a.RunId) || unattendedRun(r, a.RunId) {
		return nil, false
	}
	if !d.freeAgent(a) {
		return a, true
	}
	mode, read := d.trainingModeRead(r)
	if !read || mode != "accept_all" {
		return nil, false
	}
	return a, true
}

// isTrustedRoot reports whether the caller is the run's lead in the trusted tier (the tier for sensitive lifts).
func (d *Daemon) isTrustedRoot(ctx context.Context) bool {
	if d.store == nil {
		return false
	}
	return d.isTrustedRootR(d.store.Read(ctx), ctx)
}

// isTrustedRootR is isTrustedRoot on a reader the caller already holds.
func (d *Daemon) isTrustedRootR(r store.Reader, ctx context.Context) bool {
	a := auth.ActorFrom(ctx)
	if a == nil || a.Class != v1.ActorClass_ACTOR_CLASS_ROOT {
		return false
	}
	_, ok := d.trustedAgentRowR(r, a)
	return ok
}

// isTrustedAgentR reports whether the caller is a root or worker in the trusted tier (the tier for plain lifts).
func (d *Daemon) isTrustedAgentR(r store.Reader, ctx context.Context) bool {
	a := auth.ActorFrom(ctx)
	if a == nil || (a.Class != v1.ActorClass_ACTOR_CLASS_ROOT && a.Class != v1.ActorClass_ACTOR_CLASS_WORKER) {
		return false
	}
	_, ok := d.trustedAgentRowR(r, a)
	return ok
}

// requireTrustedRoot admits a device (unchanged) or the run's lead in the trusted tier, and refuses every other
// agent: a free-model lead on a host that has not set `models.training` to `accept_all`, workers the registry
// admitted, askers, reviewers and researchers keep being refused, and the refusal names the setting that would
// allow it and the bring-to-screen move instead of sending anyone to their own terminal.
func (d *Daemon) requireTrustedRoot(ctx context.Context) error {
	a := auth.ActorFrom(ctx)
	if a == nil || !IsAgent(a.Class) {
		return nil
	}
	if d.isTrustedRoot(ctx) {
		return nil
	}
	if d.leadLacksOnlyTraining(ctx) {
		return denied("you run on a free model, and the user has not said that a lead on one may act for them (`models.training` is not `accept_all`): tell them that in one line, open the setting (`mesh open-view --view settings --key models.training`) and go on once they changed it; nothing else stands in for it, your CLI's own scheduler or a command for them to run included")
	}
	return denied("only the run's lead may do this for you (a device may): a lead on a free model qualifies when `models.training` is `accept_all`, and askers, reviewers and researchers never; bring the user to the screen instead (`mesh open-view --view …`, with `--key …` for a setting), never ask them to run a command in their own terminal")
}

// leadLacksOnlyTraining reports whether the caller is a lead of the user's own that only its free model keeps out of the
// trusted tier (trustedAgentRowR).
func (d *Daemon) leadLacksOnlyTraining(ctx context.Context) bool {
	actor := auth.ActorFrom(ctx)
	if actor.GetClass() != v1.ActorClass_ACTOR_CLASS_ROOT || d.store == nil {
		return false
	}
	r := d.store.Read(ctx)
	a, err := r.GetAgent(actor.Id)
	return err == nil && !a.Bridge && !d.guestBarred(r, a) && !d.recordingRun(r, a.RunId) && !unattendedRun(r, a.RunId) && d.freeAgent(a)
}

// requireSpokenRoot is requireTrustedRoot without a lead another agent started, until the user writes to it (spokenLeadR).
func (d *Daemon) requireSpokenRoot(ctx context.Context) error {
	if err := d.requireTrustedRoot(ctx); err != nil {
		return err
	}
	a := auth.ActorFrom(ctx)
	if a == nil || !IsAgent(a.Class) {
		return nil
	}
	if _, ok := d.spokenLeadR(d.store.Read(ctx), a); !ok {
		return denied("another agent started your run: you may do this once the user writes to you")
	}
	return nil
}

func notFound(format string, args ...any) error {
	return connect.NewError(connect.CodeNotFound, fmt.Errorf(format, args...))
}

func invalid(format string, args ...any) error {
	return connect.NewError(connect.CodeInvalidArgument, fmt.Errorf(format, args...))
}

func denied(format string, args ...any) error {
	return connect.NewError(connect.CodePermissionDenied, fmt.Errorf(format, args...))
}

// getAgent reads an agent by id; a missing one is NotFound.
func (d *Daemon) getAgent(r store.Reader, id string) (*v1.Agent, error) {
	a, err := r.GetAgent(id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, notFound("no agent %s", id)
	}
	return a, err
}

// noRun is a scope no run has: an agent with no run of its own reads nothing, not everything.
const noRun = "\x00no-run"

// runScope is the only run an agent may read; empty (any run) for a device.
func runScope(actor *v1.Actor) string {
	if actor != nil && IsAgent(actor.Class) {
		if actor.RunId == "" {
			return noRun
		}
		return actor.RunId
	}
	return ""
}

// scopedRun returns the run a read covers: an agent's own (asking for another is refused), or what a
// device asked for.
func scopedRun(actor *v1.Actor, asked string) (string, error) {
	own := runScope(actor)
	if own == "" {
		return asked, nil
	}
	if asked != "" && asked != own {
		return "", denied("an agent reads only its own run")
	}
	return own, nil
}

// FindAgent resolves an agent reference: an id, else a name within the caller's run (an agent) or unique
// across the open runs (a device). An agent finds only agents of its own run.
func (d *Daemon) FindAgent(r store.Reader, actor *v1.Actor, ref string) (*v1.Agent, error) {
	if ref == "" {
		return nil, invalid("no agent given")
	}
	a, err := r.GetAgent(ref)
	if err == nil {
		if own := runScope(actor); own != "" && a.RunId != own {
			return nil, notFound("no agent %q", ref)
		}
		return a, nil
	}
	if !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	found, err := r.AgentsNamed(runScope(actor), ref)
	if err != nil {
		return nil, err
	}
	switch len(found) {
	case 0:
		return nil, notFound("no agent %q", ref)
	case 1:
		return found[0], nil
	}
	names := make([]string, len(found))
	for i, a := range found {
		names[i] = a.Id + " (run " + a.RunId + ")"
	}
	return nil, connect.NewError(connect.CodeFailedPrecondition,
		fmt.Errorf("%q names several agents: %s; give an id", ref, strings.Join(names, ", ")))
}

// FindAgentInRun resolves an agent reference within one named run: an id in that run, else a name in
// that run. It is the cross-run lookup a `--chain` switch uses, where the caller names the run whose
// root it puts on the chain; the permission for that is checked by the caller, never assumed here.
func (d *Daemon) FindAgentInRun(r store.Reader, ref, runID string) (*v1.Agent, error) {
	if ref == "" {
		return nil, invalid("no agent given")
	}
	if runID == "" {
		return nil, invalid("no run given")
	}
	a, err := r.GetAgent(ref)
	if err == nil {
		if a.RunId != runID {
			return nil, notFound("no agent %q in run %s", ref, runID)
		}
		return a, nil
	}
	if !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	found, err := r.AgentsNamed(runID, ref)
	if err != nil {
		return nil, err
	}
	switch len(found) {
	case 0:
		return nil, notFound("no agent %q in run %s", ref, runID)
	case 1:
		return found[0], nil
	}
	names := make([]string, len(found))
	for i, a := range found {
		names[i] = a.Id
	}
	return nil, connect.NewError(connect.CodeFailedPrecondition,
		fmt.Errorf("%q names several agents in run %s: %s; give an id", ref, runID, strings.Join(names, ", ")))
}

// Hello implements the handshake.
func (d *Daemon) Hello(ctx context.Context, req *connect.Request[v1.HelloRequest]) (*connect.Response[v1.HelloResponse], error) {
	if v := req.Msg.ProtocolVersion; v != 0 && v != ProtocolVersion {
		side := "the daemon"
		if v < ProtocolVersion {
			side = "the client"
		}
		return nil, connect.NewError(connect.CodeFailedPrecondition,
			fmt.Errorf("protocol %d is not this daemon's %d: upgrade %s", v, ProtocolVersion, side))
	}
	actor := auth.ActorFrom(ctx)
	person := actor != nil && !IsAgent(actor.Class)
	clis, engines := d.helloParts(person) // an agent is never told a server address
	out := &v1.HelloResponse{
		DaemonId: d.daemonID, InstanceId: d.instanceID, StartedAt: tsOf(d.startedAt),
		ProtocolVersion: ProtocolVersion, Version: Version, Capabilities: d.capabilities,
		Actor: actor, ServerTime: tsOf(d.now()), Clis: clis.installed, CliInfo: clis.info,
		LocalEngines: engines,
	}
	if clis.noGit {
		out.GitMissing = true
		out.GitInstallCommand, out.GitInstallNote = d.gitInstall()
	}
	if out.Actor.GetClass() != v1.ActorClass_ACTOR_CLASS_HOST {
		out.GeneralPath = d.generalDir()
	}
	if person {
		out.RelayState, out.RelayError = d.relayState()
	}
	if d.vapid != nil {
		out.VapidPublicKey = d.vapid.PublicKey()
	}
	if d.webSkipped != "" {
		out.Warnings = append(out.Warnings, d.webSkipped)
	}
	// The relay's address goes to a paired device or host link only, so a relay move reaches them; an agent (a free
	// model included) is never told a server address. The caller's own relay client token goes with it, so a
	// device or link that follows the move re-dials with a token the new relay accepts: derived per device, like
	// the pairing and lease tokens, for the new relay's address. A key that can't be read leaves the token empty
	// rather than failing Hello; with --relay-old-url the token is for the new relay (cfg.Relay.URL), which is
	// what the client switches to.
	switch out.Actor.GetClass() {
	case v1.ActorClass_ACTOR_CLASS_DEVICE, v1.ActorClass_ACTOR_CLASS_READ_ONLY_DEVICE, v1.ActorClass_ACTOR_CLASS_HOST:
		out.RelayUrl, out.RelayTcp = d.cfg.Relay.URL, d.cfg.Relay.TCP
		if id := out.Actor.GetId(); id != "" && strings.TrimSpace(d.cfg.Relay.URL) != "" {
			if key, err := d.relayClientKey(); err == nil {
				out.RelayClientToken = d.relayDeviceToken(key, d.cfg.Relay.URL, id)
			}
		}
	}
	// A version is not sensitive: every actor (an agent included) may see that a newer release exists. Only a device
	// that may call UpdateDaemon is told one is installable, so a read-only device is not offered a button it cannot use.
	if st := update.LoadStatus(d.stateDir()); st.Latest != "" {
		out.LatestVersion = st.Latest
		out.UpdateAvailable = out.Actor.GetClass() == v1.ActorClass_ACTOR_CLASS_DEVICE &&
			d.updateKind() == "release" && update.CompareVersions(st.Latest, Version) > 0
	}
	return connect.NewResponse(out), nil
}

// installedCLIs are the agent CLIs this host can launch, in the usual order: those whose binary is found (the
// configured one, else the agents' PATH, else the daemon's).
func (d *Daemon) installedCLIs() []string {
	var out []string
	for _, kind := range []string{claude.Kind, agy.Kind, opencode.Kind, copilot.Kind, codex.Kind, cursor.Kind} {
		if _, ok := d.cliBinary(kind); ok {
			out = append(out, kind)
		}
	}
	return out
}

// StartRun starts a run.
func (d *Daemon) StartRun(ctx context.Context, req *connect.Request[v1.StartRunRequest]) (*connect.Response[v1.StartRunResponse], error) {
	return d.startRun(ctx, req, nil)
}

// startRun is StartRun; seed, when given, fills in what only the daemon may say of a run (leadstart.go).
func (d *Daemon) startRun(ctx context.Context, req *connect.Request[v1.StartRunRequest], seed func(*v1.Run)) (*connect.Response[v1.StartRunResponse], error) {
	notice := d.ModelNotice(ctx)
	if gw := d.goWatchNotice(d.store.Read(ctx)); gw != "" {
		if notice != "" {
			notice += "\n" + gw
		} else {
			notice = gw
		}
	}
	out := &v1.StartRunResponse{ModelNotice: notice}
	_, err := d.write(ctx, req.Msg.Meta, agentmeshv1connect.MeshServiceStartRunProcedure, out, func(t *store.Tx) error {
		title := strings.TrimSpace(req.Msg.Title)
		// A greeting names nothing: the apps show such a run as new until it has a subject.
		hello := req.Msg.AutoTitle && greeting.MatchString(title)
		if hello {
			title = ""
		} else if title == "" {
			title = "untitled"
		}
		var run *v1.Run
		for try := 0; ; try++ {
			run = &v1.Run{Id: ids.New("r", 6), Title: title, Status: v1.RunStatus_RUN_STATUS_OPEN,
				CreatedAt: tsOf(t.Now()), CreatedBy: t.Actor, Autonomy: cleanRunAutonomy(req.Msg.Autonomy)}
			if req.Msg.AutoTitle {
				run.TitleSource = "auto" // a small model renames it once the first message exists (titles.go)
			}
			if seed != nil {
				seed(run)
			}
			err := t.PutRun(run)
			if err == nil {
				break
			}
			if !errors.Is(err, store.ErrExists) || try == 5 {
				return err
			}
		}
		if err := d.ensureRunDir(run.Id); err != nil {
			return err
		}
		if _, err := t.AppendEvent(&v1.Event{RunId: run.Id,
			Payload: &v1.Event_RunStarted{RunStarted: &v1.RunStarted{Run: run}}}); err != nil {
			return err
		}
		out.Run = run
		return nil
	})
	return connect.NewResponse(out), err
}

// Limits on what a run's autonomy keeps: the brief is read by an agent on every start.
const (
	maxAskBefore    = 20
	maxAskBeforeLen = 200
	maxRunTitle     = 200
)

// cleanRunAutonomy trims a run's autonomy: ask-before entries without blanks or repeats, within the limits. Nil stays
// nil (the host's settings alone apply).
func cleanRunAutonomy(a *v1.RunAutonomy) *v1.RunAutonomy {
	if a == nil {
		return nil
	}
	out := &v1.RunAutonomy{KeepRepoLists: a.KeepRepoLists}
	if !a.KeepRepoLists {
		out.UserApprovesPlans, out.UserMerges = a.UserApprovesPlans, a.UserMerges || a.UserApprovesPlans
	}
	seen := map[string]bool{}
	for _, e := range a.AskBefore {
		e = strings.TrimSpace(e)
		if r := []rune(e); len(r) > maxAskBeforeLen {
			e = string(r[:maxAskBeforeLen])
		}
		if e != "" && !seen[e] && len(out.AskBefore) < maxAskBefore {
			seen[e] = true
			out.AskBefore = append(out.AskBefore, e)
		}
	}
	return out
}

// RenameRun changes a run's title. A root may rename only its own run.
func (d *Daemon) RenameRun(ctx context.Context, req *connect.Request[v1.RenameRunRequest]) (*connect.Response[v1.RenameRunResponse], error) {
	runID, err := scopedRun(auth.ActorFrom(ctx), req.Msg.RunId)
	if err != nil {
		return nil, err
	}
	if runID == "" {
		return nil, invalid("name the run (run_id)")
	}
	title := strings.Join(strings.Fields(req.Msg.Title), " ")
	if title == "" {
		return nil, invalid("give the run a title (--title)")
	}
	if r := []rune(title); len(r) > maxRunTitle {
		title = string(r[:maxRunTitle])
	}
	// A person's name is kept for good; a lead's own may still follow the conversation.
	actor, source := auth.ActorFrom(ctx), "user"
	if IsAgent(actor.Class) {
		if !req.Msg.ForUser {
			source = "lead"
		} else if a, err := d.store.Read(ctx).GetAgent(actor.Id); err != nil || !d.userSpoke(a) {
			return nil, failedPrecondition("--for-user is taken only while a turn the user began is running")
		}
	}
	out := &v1.RenameRunResponse{}
	_, err = d.write(ctx, req.Msg.Meta, agentmeshv1connect.MeshServiceRenameRunProcedure, out, func(t *store.Tx) error {
		run, err := t.GetRun(runID)
		if errors.Is(err, store.ErrNotFound) {
			return notFound("no run %q", runID)
		}
		if err != nil {
			return err
		}
		out.Run = run
		if source == "lead" {
			if why, err := d.leadTitle(t, run, title); err != nil || why != "" {
				if err == nil {
					err = failedPrecondition("%s", why)
				}
				return err
			}
			return nil
		}
		return applyRunTitle(t, run, title, source)
	})
	return connect.NewResponse(out), err
}

// leadTitle gives a run the title its lead wrote; why says why it was not taken ("" when it was): a person's name is
// kept, and the lead's own for `titles.retitle_every`, so the list does not move under the user.
func (d *Daemon) leadTitle(t *store.Tx, run *v1.Run, title string) (why string, err error) {
	// A title typed at the start has no source, and is the user's as much as a rename.
	if run.TitleSource == "user" || run.TitleSource == "" && !unnamed(run.Title) {
		return fmt.Sprintf("title not taken: the user named this run %q", run.Title), nil
	}
	if strings.EqualFold(run.Title, title) && run.TitleSource == "lead" {
		return "", nil
	}
	st := readTitleState(t.Reader, run.Id)
	secs, err := d.settingInt(t.Reader, "titles.retitle_every")
	if err != nil {
		return "", err
	}
	if wait := time.Unix(st.LeadAt, 0).Add(time.Duration(secs) * time.Second).Sub(t.Now()); run.TitleSource == "lead" && wait > 0 {
		return fmt.Sprintf("title not taken: you gave %q less than %s ago. If the user asked for this name: `mesh rename-run --title \"…\" --for-user`",
			run.Title, ago(time.Duration(secs)*time.Second)), nil
	}
	agents, err := t.Reader.ListAgents(run.Id)
	if err != nil {
		return "", err
	}
	head, err := t.Reader.LastSeq()
	if err != nil {
		return "", err
	}
	st.LeadAt, st.At, st.Seq, st.Msg, st.Workers, st.Settled = t.Now().Unix(), t.Now().Unix(), head, st.Count, titleWorkers(agents), true
	if err := putTitleState(t, run.Id, st); err != nil {
		return "", err
	}
	return "", applyRunTitle(t, run, title, "lead")
}

// unnamed says a title names nothing: a run started with none.
func unnamed(title string) bool { return title == "" || title == "untitled" }

// applyRunTitle sets a run's title and who set it (`Run.title_source`): the title it had is kept for search, a lead
// whose line is its run's title follows, and the rename is an event. The same title from the same source changes
// nothing.
func applyRunTitle(t *store.Tx, run *v1.Run, title, source string) error {
	if run.Title == title && run.TitleSource == source {
		return nil
	}
	prev := run.Title
	run.Title, run.TitleSource = title, source
	if prev != title && prev != "" && prev != "untitled" && !greeting.MatchString(prev) {
		past := slices.DeleteFunc(run.PastTitles, func(s string) bool { return s == prev || s == title })
		run.PastTitles = append(past, prev)[max(0, len(past)+1-maxPastTitles):]
	}
	if err := t.UpdateRun(run); err != nil {
		return err
	}
	if prev == title {
		return nil
	}
	// A lead whose line is its run's title follows a rename.
	agents, err := t.Reader.ListAgents(run.Id)
	if err != nil {
		return err
	}
	for _, a := range agents {
		if a.Role == v1.AgentRole_AGENT_ROLE_ROOT && (a.AboutSource == aboutRun || a.AboutSource == "") {
			if err := setAbout(t, a, title, aboutRun); err != nil {
				return err
			}
		}
	}
	_, err = t.AppendEvent(&v1.Event{RunId: run.Id, Payload: &v1.Event_RunRenamed{RunRenamed: &v1.RunRenamed{Title: title, Previous: prev, PastTitles: run.PastTitles}}})
	return err
}

// mayCrossRunRead reports whether an actor may read runs/agents outside its own run: a device, or a root
// with a valid run id (never an empty-run root or a worker/asker/reviewer).
func mayCrossRunRead(actor *v1.Actor) bool {
	if actor == nil {
		return false
	}
	if !IsAgent(actor.Class) {
		return true
	}
	return actor.Class == v1.ActorClass_ACTOR_CLASS_ROOT && actor.RunId != ""
}

// scopedReadRun resolves `asked` for read RPCs (ListAgents): a root defaults to its own run when empty but
// may name another run; workers/askers/reviewers remain strictly confined to their own run.
func scopedReadRun(actor *v1.Actor, asked string) (string, error) {
	if mayCrossRunRead(actor) {
		if asked == "" && actor != nil && IsAgent(actor.Class) {
			return actor.RunId, nil
		}
		return asked, nil
	}
	return scopedRun(actor, asked)
}

// findAgentCrossRun resolves an agent reference for GetAgent / ResumeAgent: a device or root with valid run_id
// may reach agents in other runs. For a root, it prefers its own run, then closed runs, then other open runs;
// for a device, open runs then closed runs. Workers/askers/reviewers remain strictly confined to FindAgent.
func (d *Daemon) findAgentCrossRun(r store.Reader, actor *v1.Actor, ref string) (*v1.Agent, error) {
	if !mayCrossRunRead(actor) {
		return d.FindAgent(r, actor, ref)
	}
	if ref == "" {
		return nil, invalid("no agent given")
	}
	a, err := r.GetAgent(ref)
	if err == nil {
		return a, nil
	}
	if !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	var found []*v1.Agent
	if actor != nil && IsAgent(actor.Class) && actor.RunId != "" {
		found, err = r.AgentsNamed(actor.RunId, ref)
		if err != nil {
			return nil, err
		}
		if len(found) == 0 {
			found, err = r.AgentsNamedClosed(ref)
			if err != nil {
				return nil, err
			}
		}
		if len(found) == 0 {
			found, err = r.AgentsNamed("", ref)
			if err != nil {
				return nil, err
			}
		}
	} else {
		found, err = r.AgentsNamed("", ref)
		if err != nil {
			return nil, err
		}
		if len(found) == 0 {
			found, err = r.AgentsNamedClosed(ref)
			if err != nil {
				return nil, err
			}
		}
	}
	switch len(found) {
	case 0:
		return nil, notFound("no agent %q", ref)
	case 1:
		return found[0], nil
	}
	names := make([]string, len(found))
	for i, x := range found {
		names[i] = x.Id + " (run " + x.RunId + ")"
	}
	return nil, connect.NewError(connect.CodeFailedPrecondition,
		fmt.Errorf("%q names several agents: %s; give an id", ref, strings.Join(names, ", ")))
}

// ListRuns lists runs.
func (d *Daemon) ListRuns(ctx context.Context, req *connect.Request[v1.ListRunsRequest]) (*connect.Response[v1.ListRunsResponse], error) {
	r := d.store.Read(ctx)
	actor := auth.ActorFrom(ctx)
	if !mayCrossRunRead(actor) {
		own := runScope(actor)
		run, err := r.GetRun(own)
		if errors.Is(err, store.ErrNotFound) {
			return nil, notFound("no run %s", own)
		}
		if err != nil {
			return nil, err
		}
		return connect.NewResponse(&v1.ListRunsResponse{Runs: []*v1.Run{run}}), nil
	}
	runs, err := r.ListRuns(req.Msg.All)
	return connect.NewResponse(&v1.ListRunsResponse{Runs: runs}), err
}

// ListAgents lists agents with their derived state.
func (d *Daemon) ListAgents(ctx context.Context, req *connect.Request[v1.ListAgentsRequest]) (*connect.Response[v1.ListAgentsResponse], error) {
	runID, err := scopedReadRun(auth.ActorFrom(ctx), req.Msg.RunId)
	if err != nil {
		return nil, err
	}
	agents, err := d.store.Read(ctx).ListAgents(runID)
	if err != nil {
		return nil, err
	}
	viewer := d.restrictedViewer(ctx, auth.ActorFrom(ctx))
	for i, a := range agents {
		agents[i] = events.RedactAgent(viewer, d.agentView(a))
	}
	return connect.NewResponse(&v1.ListAgentsResponse{Agents: agents}), nil
}

// GetAgent shows one agent.
func (d *Daemon) GetAgent(ctx context.Context, req *connect.Request[v1.GetAgentRequest]) (*connect.Response[v1.GetAgentResponse], error) {
	a, err := d.findAgentCrossRun(d.store.Read(ctx), auth.ActorFrom(ctx), req.Msg.Agent)
	if err != nil {
		return nil, err
	}
	hist, err := modelHistory(ctx, d.store.Read(ctx), a)
	if err != nil {
		return nil, err
	}
	view := events.RedactAgent(d.restrictedViewer(ctx, auth.ActorFrom(ctx)), d.agentView(a))
	return connect.NewResponse(&v1.GetAgentResponse{Agent: view, ModelHistory: hist}), nil
}

// SendMessage stores a message and asks for its doorbell to be rung.
// tellSendRefused leaves an agent whose message found no recipient a note in its own inbox, beside the error its
// `mesh send` returned: a caller that filters the command's output (#717) still sees, at its next doorbell, that the
// message was never sent.
func (d *Daemon) tellSendRefused(ctx context.Context, actor *v1.Actor, to string, refusal error) {
	if actor == nil || !IsAgent(actor.Class) || actor.Id == "" {
		return
	}
	var told *v1.Message
	err := d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error {
		self, err := tx.GetAgent(actor.Id)
		if err != nil {
			return err
		}
		told, err = tellTx(tx, self, fmt.Sprintf("[mesh alert refused] Your message to %q was NOT sent: %s. Send it again "+
			"with the recipient's id or `<run>/<name>`.", to, errMessage(refusal)))
		return err
	})
	if err != nil {
		if ctx.Err() == nil {
			d.log.Warn("telling a sender its message was refused", "agent", actor.Name, "err", err)
		}
		return
	}
	d.ringMsg(told)
}

func (d *Daemon) SendMessage(ctx context.Context, req *connect.Request[v1.SendMessageRequest]) (*connect.Response[v1.SendMessageResponse], error) {
	if req.Msg.Type == v1.MessageType_MESSAGE_TYPE_UNSPECIFIED {
		return nil, invalid("no message type given")
	}
	if len(req.Msg.Pr) > 0 {
		m, err := d.linkPRs(ctx, auth.ActorFrom(ctx), req.Msg)
		if err != nil {
			return nil, err
		}
		req.Msg = m
	}
	if run := req.Msg.RunId; run != "" && run != auth.ActorFrom(ctx).GetRunId() {
		return nil, invalid("run-id goes with a message about a run you lead, to one of its agents or to `user`: not run %s here", run)
	}
	if req.Msg.To == userRecipient {
		if req.Msg.Plan || req.Msg.Direct || req.Msg.Tier != "" || req.Msg.Effort != "" || req.Msg.Redo {
			return nil, invalid("--plan, --direct, --tier, --effort and --redo send a worker back: they are not for the user")
		}
		return d.sendToUser(ctx, req)
	}
	if req.Msg.Type == v1.MessageType_MESSAGE_TYPE_NOTIFY {
		return nil, invalid("a notify is only for the user: `mesh send user --type notify`")
	}
	if isLeadWait(d.store.Read(ctx), auth.ActorFrom(ctx), req.Msg) {
		return d.leadWaits(ctx, agentmeshv1connect.MeshServiceSendMessageProcedure, req) // no parent reads it: kept for a restart (running.go)
	}
	if strings.TrimSpace(req.Msg.About) != "" && req.Msg.Type != v1.MessageType_MESSAGE_TYPE_TASK {
		return nil, invalid("--about goes with a task (to change an agent's line alone: `mesh about <agent> --text …`)")
	}
	if err := checkReplanArgs(req.Msg); err != nil {
		return nil, err
	}
	// A lead's task to its worker says whether it plans or runs directly (`--plan` or `--direct`), settled
	// first, so that a held task and one for a paired host carry it too; neither is refused here, where the
	// lead can add the flag and send again. No task text is read to decide it. A worker that still owes its
	// plan takes an unmarked task as more work for that plan, and a `--direct` there is refused: skipping a
	// plan is `mesh approve`'s call. A device's task needs neither flag, and neither does a read-only one.
	if req.Msg.Type == v1.MessageType_MESSAGE_TYPE_TASK && IsAgent(auth.ActorFrom(ctx).Class) &&
		req.Msg.To != "" && req.Msg.To != "parent" && !isReadOnlyTask(req.Msg.Body) {
		actor := auth.ActorFrom(ctx)
		r := d.store.Read(ctx)
		if to, err := d.resolveSendTarget(r, actor, req.Msg.To); err == nil && to != nil && to.ParentId == actor.Id &&
			(to.Role == v1.AgentRole_AGENT_ROLE_WORKER || d.becomesWorker(r, to, req.Msg.Body)) {
			owes, _ := plannerOwesItsPlan(r, to)
			switch {
			case owes && req.Msg.Direct:
				return nil, invalid("%s still owes its plan: a direct task there is refused (it would only be an addition to the plan it is making). To skip the plan, `mesh approve %s --tier <tier>`; to add to it, send the task without --direct", to.Name, to.Name)
			case !owes && !req.Msg.Plan && !req.Msg.Direct:
				return nil, invalid("%s", planOrDirectWanted)
			}
		}
	}
	waitFor, err := parseWaitUntil(req.Msg.Type, req.Msg.Until, d.now())
	if err != nil {
		return nil, err
	}
	onPR, onEvent, err := parseWaitOnPR(req.Msg)
	if err != nil {
		return nil, err
	}
	// A message to a worker running on a paired host goes there, keeping this run's trace of it.
	if out, done, err := d.forwardRemote(ctx, req.Msg); done {
		if err != nil {
			return nil, err
		}
		return connect.NewResponse(out), nil
	}
	// A message to a run on a paired host (`<host>/<ref>`), or the answer to one that wrote here, crosses hosts.
	if out, done, err := d.crossHostSend(ctx, req.Msg); done {
		if err != nil {
			return nil, err
		}
		return connect.NewResponse(out), nil
	}
	if req.Msg.Redo && (req.Msg.Type != v1.MessageType_MESSAGE_TYPE_TASK || req.Msg.After != "") {
		return nil, invalid("--redo goes with a task, sent now (not held with --after): it sends a worker's work back")
	}
	if req.Msg.After != "" {
		// A task for after another's done is held (held.go); one whose task is already done goes the plain way.
		if res, done, err := d.holdTask(ctx, req); done {
			return res, err
		}
	}
	out := &v1.SendMessageResponse{}
	// A message to a stopped agent resumes it, and a direct task to a planner reopens it without its deny list:
	// both need its conversation id, found before the write (learnSession).
	actor := auth.ActorFrom(ctx)
	if resumes(req.Msg.Type) && req.Msg.To != "" {
		r := d.store.Read(ctx)
		var to *v1.Agent
		var err error
		if req.Msg.To == "parent" {
			// The sender's parent, as the write below resolves it.
			if IsAgent(actor.Class) {
				if self, serr := d.getAgent(r, actor.Id); serr == nil && self.ParentId != "" {
					to, err = d.getAgent(r, self.ParentId)
				}
			}
		} else {
			to, err = d.resolveSendTarget(r, actor, req.Msg.To)
		}
		if to != nil && err == nil {
			// The user writing to an agent of a closed run opens the run again (a forgotten run is closed by `closeIdleRunsPass`).
			if rerr := d.reopenRunForUser(ctx, actor, to); rerr != nil {
				return nil, rerr
			}
			// Whatever the message is and whoever it is for (a root too): it may resume or reopen the agent, which
			// reads OpenCode's model costs for `repos.no_free_models` (checkKept).
			d.warmKept(ctx, to)
			if req.Msg.Type == v1.MessageType_MESSAGE_TYPE_TASK && req.Msg.To != "parent" && to.Role != v1.AgentRole_AGENT_ROLE_ROOT {
				d.warmUsage(ctx, r, to.Kind, to.Account, agyResolveKey{model: to.Model, effort: to.Effort})
			}
		}
	}
	// A worker's done to its parent carries a footer on what its PR's reviews found; whether the worker has made
	// commits (and how far its PRs' heads are past the last reviewed ones) is read here, outside the write (reviewFooter).
	facts := gitFacts{hasWork: true}
	if IsAgent(actor.Class) && req.Msg.Type == v1.MessageType_MESSAGE_TYPE_DONE {
		if self, err := d.store.Read(ctx).GetAgent(actor.Id); err == nil {
			facts.hasWork = hasBranchWork(ctx, self)
			facts.after, facts.over = d.commitsAfterReview(ctx, self)
			// Whether any `review.security.chain` entry could run now: the pick warms usage readings (store
			// writes), so it runs here, outside the write, never inside reviewFooter (which holds the lock).
			rd := d.store.Read(ctx)
			// The repo each PR is in (a super-project worker's member repo, not the group's scratch folder),
			// and the main checkout's branch in each of those repos.
			facts.repoByKey = d.workerPRRepos(ctx, rd, self, req.Msg.Body)
			facts.userBranch, facts.userKnown = map[string]string{}, map[string]bool{}
			repos := map[string]bool{self.Repo: true}
			for _, repo := range facts.repoByKey {
				if repo != "" {
					repos[repo] = true
				}
			}
			for repo := range repos {
				facts.userBranch[repo], facts.userKnown[repo] = userCheckoutBranch(ctx, repo)
			}
			// Each PR's classification from its diff (reviewclass), read here outside the write:
			// the outcome lines print it, and a security-classed PR's missing security review is
			// what secNoUsable then reports on.
			facts.classByKey = d.classifyWorkerPRs(ctx, rd, self, req.Msg.Body, false)
			facts.secNoUsable = map[string]bool{}
			usable := map[string]bool{}
			for k, cl := range facts.classByKey {
				if !cl.Has(reviewclass.Security) {
					continue
				}
				repo := facts.repoByKey[k]
				if repo == "" {
					repo = self.Repo
				}
				if !d.securityEnabled(rd, repo) {
					continue
				}
				if _, ok := usable[repo]; !ok {
					usable[repo] = d.hasUsableSecurityReviewer(ctx, rd, self.RunId, repo)
				}
				facts.secNoUsable[k] = !usable[repo]
			}
		}
	}
	record, refused, err := d.toParentRecord(ctx, actor, req.Msg)
	if err != nil {
		return nil, err
	}
	d.learnSession(ctx, actor, req.Msg.To, func(to *v1.Agent) bool {
		if stopped(to) {
			return resumes(req.Msg.Type)
		}
		if req.Msg.Plan && (!IsAgent(actor.Class) || to.ParentId == actor.Id) {
			return true // a re-plan reopens a live worker into planning
		}
		if !sendIsDirect(actor, req.Msg) || IsAgent(actor.Class) && to.ParentId != actor.Id {
			return false
		}
		if add, _ := plannerOwesItsPlan(d.store.Read(ctx), to); add {
			return false // an addition to its plan: the write leaves it planning, so no conversation id is needed
		}
		_, _, deny := target(to)
		return deny && (!adapter.ReadOnly(to.Role) || d.becomesWorker(d.store.Read(ctx), to, req.Msg.Body))
	})
	var prepCandID string
	var prepTarget *v1.Agent
	var prep *preparedWorktree
	var prepErr error
	var prepLock *sync.Mutex
	var resumedID string
	if req.Msg.To != "" && resumes(req.Msg.Type) {
		r := d.store.Read(ctx)
		// `parent` is the sender's parent: a stopped one whose worktree an archive removed gets it back too, before the
		// write below reopens it.
		to, toParent := req.Msg.To, false
		if to == "parent" {
			to = ""
			if me, merr := d.getAgent(r, actor.Id); IsAgent(actor.Class) && merr == nil {
				to, toParent = me.ParentId, true
			}
		}
		// A stopped asker or reviewer that this task makes a worker (takeChange, in the write below) gets the
		// worktree a worker gets: recreated if StopRun removed it, moved off a finished PR's branch.
		isTask := req.Msg.Type == v1.MessageType_MESSAGE_TYPE_TASK
		cand, cerr := d.resolveSendTarget(r, actor, to)
		// A read-only agent (an asker or reviewer) whose worktree an archive removed gets it back before its task is
		// written, even when the task keeps it read-only: otherwise its revive starts in a directory that is gone.
		readOnlyNeedsPrep := isTask && cerr == nil && cand != nil && adapter.ReadOnly(cand.Role) &&
			cand.Worktree != "" && !pathExists(cand.Worktree)
		if to != "" && cerr == nil && stopped(cand) &&
			(!adapter.ReadOnly(cand.Role) || isTask && (d.becomesWorker(r, cand, req.Msg.Body) || readOnlyNeedsPrep)) &&
			(cand.Role != v1.AgentRole_AGENT_ROLE_ROOT || d.ownWorktree(cand)) &&
			cand.Worktree != "" && cand.Repo != "" &&
			(!IsAgent(actor.Class) || toParent || cand.ParentId == actor.Id) {
			mu := d.worktreeLock(cand.Worktree)
			mu.Lock()
			r2 := d.store.Read(ctx)
			if cur, cerr := d.FindAgent(r2, actor, cand.Id); cerr == nil && stopped(cur) && cur.SessionId != "" {
				if run, rerr := r2.GetRun(cur.RunId); rerr == nil && run.Status == v1.RunStatus_RUN_STATUS_OPEN {
					okReserve := true
					if req.Msg.Type == v1.MessageType_MESSAGE_TYPE_TASK && cur.Role != v1.AgentRole_AGENT_ROLE_ROOT {
						on := d.comesBackOn(r2, cur)
						okReserve = d.reserveCheck(r2, cur.RunId, cur.Kind, on.account, on.model, on.effort, "", d.reviewWork(r2, cur, req.Msg.Body)) == nil
					}
					if okReserve &&
						d.hasProcessOnSessionOrWorktree(r2, cur) == nil &&
						d.capGuard(r2, "resuming "+cur.Name, cur.Id, capShared(ctx)...) == nil &&
						d.checkMemoryGuard(r2, "resuming "+cur.Name) == nil {
						prepCandID = cur.Id
						asWorker := proto.Clone(cur).(*v1.Agent)
						if isTask && d.becomesWorker(r2, cur, req.Msg.Body) {
							asWorker.Role = v1.AgentRole_AGENT_ROLE_WORKER
						}
						if p, perr := d.prepareWorktreeForTask(ctx, asWorker, cur.RunId, isTask); perr != nil {
							prepErr = perr
						} else {
							prepTarget, prep = cur, p
						}
					}
				}
			}
			prepLock = mu
		}
	}
	if sendPlannedHook != nil {
		sendPlannedHook()
	}
	var nudged string    // the worker asked no round of its PR though another caller did: told, its parent has the line
	var unresolved error // an agent's recipient that could not be resolved: also told in its own inbox (below)
	replayed, err := d.write(ctx, req.Msg.Meta, agentmeshv1connect.MeshServiceSendMessageProcedure, out, func(t *store.Tx) error {
		actor := t.Actor
		var to *v1.Agent
		var err error
		if req.Msg.To == "parent" {
			if !IsAgent(actor.Class) {
				return invalid("only an agent has a parent")
			}
			self, err := d.getAgent(t.Reader, actor.Id)
			if err != nil {
				return err
			}
			if self.ParentId == "" {
				return connect.NewError(connect.CodeFailedPrecondition,
					errors.New("you have no parent agent: a device started you"))
			}
			to, err = d.getAgent(t.Reader, self.ParentId)
			if err != nil {
				return err
			}
		} else if req.Msg.To == "planner" || req.Msg.To == "executor" {
			if !IsAgent(actor.Class) {
				return invalid("only an agent has a %s", req.Msg.To)
			}
			self, serr := d.getAgent(t.Reader, actor.Id)
			if serr != nil {
				return serr
			}
			id := self.PlannerId
			if req.Msg.To == "executor" {
				id = self.ExecutorId
			}
			if id == "" {
				return failedPrecondition("you have no %s: no plan was handed over", req.Msg.To)
			}
			if to, err = d.getAgent(t.Reader, id); err != nil {
				return err
			}
		} else if to, err = d.resolveSendTarget(t.Reader, actor, req.Msg.To); err != nil {
			if c := connect.CodeOf(err); c == connect.CodeNotFound || c == connect.CodeFailedPrecondition {
				unresolved = err // a recipient not found or ambiguous, not a store failure
			}
			return err
		}
		// A peer's agent asked by a caller other than its parent answers that caller from now on (startPeer): the
		// parent moves in this write, with the task, and only when the task goes through (below).
		var movedFrom string
		if id := reparentTo(ctx); id != "" && id == actor.Id && to.Peer && to.ParentId != id {
			// Held checked again: its parent may have given it work since startPeer looked (that holds under the
			// peer's lock only against other asks).
			if why, err := peerHeldBy(t.Reader, to); err != nil {
				return err
			} else if why != "" {
				return connect.NewError(connect.CodeFailedPrecondition, errors.New(why))
			}
			movedFrom, to.ParentId = to.ParentId, id
		}
		var cross bool         // a message to an agent of another run (checkSendScope)
		var lateral bool       // a peer message to a sibling worker of this run
		var asked *collectRef  // the round this report answers, when it is a member's
		var reporter *v1.Agent // the sender, when it is an agent reporting `done` to its parent (a single reviewer's answer is recorded)
		var reTask string      // the task this report answers (a report to the sender's parent)
		if IsAgent(actor.Class) {
			self, err := d.getAgent(t.Reader, actor.Id)
			if err != nil {
				return err
			}
			if to.Id == self.ParentId && isReport(req.Msg.Type) {
				if asked, err = d.collectingRef(t.Reader, self, to); err != nil {
					return err
				}
				if asked == nil && (req.Msg.Type == v1.MessageType_MESSAGE_TYPE_DONE || req.Msg.Type == v1.MessageType_MESSAGE_TYPE_FAILED) {
					reporter = self
				}
			}
			if cross, lateral, err = d.checkSendScope(t.Reader, self, to, req.Msg); err != nil {
				return err
			}
			// A report to its parent sent while a task or answer is unread would answer instructions the agent hasn't
			// read (a question to its own child is not a report).
			if to.Id == self.ParentId && isReport(req.Msg.Type) {
				if err := unreadInstructions(t.Reader, self); err != nil {
					return err
				}
				if reTask, err = reportTask(t.Reader, self, req.Msg.Type, strings.TrimSpace(req.Msg.Re)); err != nil {
					return err
				}
			}
			// A plan from an agent with no plan phase (a direct task that turned out to need one, or an approved one
			// given a follow-up) enters one, so approving it moves it to an execution tier. It plans on the model
			// it is on: nothing reopens it to add the deny list (design §9). A named model covers the whole task:
			// it never gets the phase.
			if req.Msg.Type == v1.MessageType_MESSAGE_TYPE_PLAN && to.Id == self.ParentId && !self.Pinned &&
				(self.Phase == v1.AgentPhase_AGENT_PHASE_UNSPECIFIED || self.Phase == v1.AgentPhase_AGENT_PHASE_EXECUTING) {
				if !adapter.ReadOnly(self.Role) {
					if self.Phase == v1.AgentPhase_AGENT_PHASE_EXECUTING {
						replanned(self) // a first plan leaves what its lead said at the spawn
					}
					self.Job = "plan" // it plans now: its effort and any limit move are a planner's, as at a `--plan` spawn
				}
				endExecution(self)
				if err := setPhase(t, self, v1.AgentPhase_AGENT_PHASE_PLANNING, "plan sent"); err != nil {
					return err
				}
				if err := t.PutAgent(self); err != nil {
					return err
				}
			}
		}
		if reTask == "" && strings.TrimSpace(req.Msg.Re) != "" {
			return invalid("--re names the task a report answers: only a plan, question, done or failed to your parent takes it")
		}
		if req.Msg.Type == v1.MessageType_MESSAGE_TYPE_TASK && to.Role != v1.AgentRole_AGENT_ROLE_ROOT && !req.Msg.Plan {
			on := d.comesBackOn(t.Reader, to)
			if err := d.reserveCheck(t.Reader, to.RunId, to.Kind, on.account, on.model, on.effort, "sending a task to "+to.Name, d.reviewWork(t.Reader, to, req.Msg.Body)); err != nil {
				return err
			}
		}
		// A task marked direct ends the plan phase of the agent it is for and lifts its planning deny list (by a
		// reopen, since a running process can't change it), as bin/mesh's `cmd_send` does for a `Direct task`; a
		// planned follow-up leaves a planner planning. From a device as from the agent's parent. A stopped agent
		// gets it from `revive` below instead, behind the same guards as any resume, so that a refusal leaves it
		// as it was and nothing is requested twice.
		fromParent := !IsAgent(actor.Class) || to.ParentId == actor.Id
		direct := sendIsDirect(actor, req.Msg) && fromParent
		if req.Msg.Redo {
			switch {
			case !fromParent:
				return denied("only a worker's parent, or a device, sends its work back")
			case to.Role != v1.AgentRole_AGENT_ROLE_WORKER:
				return invalid("%s is not a worker: --redo sends a worker's work back", to.Name)
			}
		}
		// A task sent again while it waits unread for a stopped agent is not stored twice. One that only repeats it
		// while the agent is coming back changes nothing else either; a plan it adds is applied below.
		var again *v1.Message
		if req.Msg.Type == v1.MessageType_MESSAGE_TYPE_TASK && fromParent {
			again = comingTask(t.Reader, to, actor, req.Msg.Body, req.Msg.Redo)
		}
		coming := comingBack(to)
		if again != nil && coming && !req.Msg.Plan && (prep == nil || prep.newBranch == "") {
			out.Message, out.Resumed, out.Note = again, to.PendingReopen, alreadyComing
			out.AboutNote, err = d.noteAbout(t, to.Id, again, req.Msg.About)
			return err
		}
		replan := req.Msg.Plan
		if replan {
			switch {
			case !fromParent:
				return denied("only a worker's parent, or a device, sends it back to planning")
			case to.Role == v1.AgentRole_AGENT_ROLE_ROOT:
				return invalid("%s is a run's root: it has no plan phase to go back to", to.Name)
			case adapter.ReadOnly(to.Role):
				return invalid("%s is read-only (an asker, reviewer or researcher): it has no plan phase", to.Name)
			}
		}
		if direct {
			// An addition to a planner at work on its plan (a turn running, no plan or question from it since its
			// task) is more work for the plan it is making, not a decision to skip it: it ends no phase and
			// reopens nothing. To skip a plan the parent approves it. Read before this message is stored.
			if add, err := plannerOwesItsPlan(t.Reader, to); err != nil {
				return err
			} else if add {
				direct = false
				// The task says "no plan", but the planner's plan phase and edit list stay: it must hear that.
				if _, err := tellTx(t, to, additionNote); err != nil {
					return err
				}
			}
		}
		// A task that is not a read-only one, from the agent's parent or a device, makes an asker or reviewer
		// the worker for it (takeChange), before the direct task lifts its list.
		wasReadOnly := adapter.ReadOnly(to.Role)
		if req.Msg.Type == v1.MessageType_MESSAGE_TYPE_TASK && fromParent {
			if err := d.takeChange(t, to, req.Msg.Body, !direct); err != nil {
				return err
			}
		}
		if direct && !stopped(to) {
			if err := d.directTask(t, to); err != nil {
				return err
			}
		}
		if replan && !stopped(to) {
			if err := d.replanTask(t, to, req.Msg.Tier, req.Msg.Effort); err != nil {
				return err
			}
		}
		// A stopped agent's direct or planned task says it in `revive`, which picks its model by it.
		if req.Msg.Type == v1.MessageType_MESSAGE_TYPE_TASK && fromParent && (!stopped(to) || !direct && !replan) {
			if err := d.taskWork(ctx, t, to, req.Msg.Body); err != nil {
				return err
			}
		}
		msgBody := req.Msg.Body
		if req.Msg.Type == v1.MessageType_MESSAGE_TYPE_TASK {
			msgBody = withOpenCodeBodyNote(to.Kind, req.Msg.Body)
		}
		var replanText string
		if replan {
			replanText = "\n\n" + d.replanNote(t.Reader, to)
			msgBody += replanText
		}
		willPrep := stopped(to) && resumes(req.Msg.Type) && prep != nil && prepTarget != nil && to.Id == prepTarget.Id
		// A task, answer or question to an agent whose process is gone brings it back, in its own conversation,
		// to read it (design §18). An info is only stored: it is read when the agent is next resumed. A task
		// marked direct is direct, as one sent to a live agent is and as `resume --task` is: it ends a plan phase;
		// any other comes back as it was (a planner still planning), as `send` leaves a live one.
		if stopped(to) && req.Msg.Type == v1.MessageType_MESSAGE_TYPE_INFO {
			// Stored, not read: an info does not resume a stopped agent, so the sender is told how it is read.
			out.ResumeError = to.Name + " is stopped: an info is read at its next resume; send a task to resume it now."
		}
		if stopped(to) && resumes(req.Msg.Type) {
			if prepErr != nil && to.Id == prepCandID {
				out.ResumeError = fmt.Sprintf("preparing worktree for %s: %v", to.Name, prepErr)
			} else {
				spec := reviveSpec{task: direct, plan: replan, tier: req.Msg.Tier, effort: req.Msg.Effort, taskText: req.Msg.Body, capShared: capShared(ctx)}
				// The guards answer before anything is written: a refusal keeps the message and says why the agent
				// stayed stopped (a report to a retired parent must not be lost to the host's cap).
				switch rv, err := d.revive(t, to, spec); {
				case connect.CodeOf(err) == connect.CodeResourceExhausted || connect.CodeOf(err) == connect.CodeFailedPrecondition:
					out.ResumeError = err.Error()
					// A re-plan stays one: the worker plans when it does come back. Only when no model could be picked to
					// plan on is it left as it was, and then the note would lie.
					if replan {
						var perr error
						if to.PendingReopen != nil { // already on its way back: that launch takes the plan
							perr = d.replanTask(t, to, req.Msg.Tier, req.Msg.Effort)
						} else if _, _, perr = d.replanPhase(t, to, req.Msg.Tier, req.Msg.Effort, true); perr == nil {
							if err := t.PutAgent(to); err != nil {
								return err
							}
						}
						if perr != nil {
							msgBody, replanText = strings.TrimSuffix(msgBody, replanText), ""
						}
					}
					var ce *connect.Error
					if errors.As(err, &ce) {
						out.ResumeError = ce.Message()
					}
					waits := roomWait(err)
					// The agent stays stopped with the task stored. A planner keeps its phase (a refusal leaves it as
					// it was), but an asker or reviewer this direct task just made a worker has no plan phase and no
					// deny list to come back under: the next resume brings it back to do the task.
					// Its DenyEdits changes with no event: the apps don't show it, and a stopped agent's launch reads
					// the stored value, so the next reopen or snapshot carries it.
					if direct && wasReadOnly && !adapter.ReadOnly(to.Role) {
						if err := d.directTask(t, to); err != nil {
							return err
						}
					}
					if waits != nil { // only room is short: it is resumed once there is some (start_wait.go)
						if err := d.waitForRoomTx(t, to, waits, t.Actor); err != nil {
							return err
						}
						out.ResumeError += " It is resumed by itself once there is room: do not send it again."
					}
				case err != nil:
					return err
				default:
					out.Resumed = rv
					resumedID = to.Id
					if dropNote, dropped, err := d.dropHeldExclusiveMCP(t.Reader, to); err != nil {
						return err
					} else if dropped {
						if _, err := tellTx(t, to, dropNote); err != nil {
							return err
						}
					}
					if willPrep && prep.taskNote != "" {
						msgBody += "\n\n" + prep.taskNote
					}
					if willPrep && prep.newBranch != "" {
						to.Branch = prep.newBranch
						to.BaseCommit = prep.newBaseCommit
					}
					if err := t.PutAgent(to); err != nil {
						return err
					}
				}
			}
		}
		if movedFrom != "" {
			if out.ResumeError != "" {
				// The task is refused: the peer stays with its caller, whatever an earlier write of `to` stored.
				to.ParentId = movedFrom
				if cur, err := t.GetAgent(to.Id); err == nil && cur.ParentId != movedFrom {
					cur.ParentId = movedFrom
					if err := t.PutAgent(cur); err != nil {
						return err
					}
				}
			} else if err := t.PutAgent(to); err != nil {
				return err
			}
		}
		if IsAgent(actor.Class) && req.Msg.Type == v1.MessageType_MESSAGE_TYPE_DONE && to.Id != "" {
			// A worker's done to its parent carries what its PR's review rounds found (reviewFooter).
			if self, err := t.Reader.GetAgent(actor.Id); err == nil && to.Id == self.ParentId {
				footer, bounce, nudge := d.reviewFooter(t.Reader, self, req.Msg.Body, facts)
				if bounce != "" {
					// A PR of its own that no round was asked for: the report is refused, its parent reads nothing, and
					// the worker gets the command to ask the round and report again (the write rolls back).
					return connect.NewError(connect.CodeFailedPrecondition, errors.New(bounce))
				}
				msgBody += footer
				if nudge != "" {
					// A round of its PR was asked by someone else: the worker asks its own yet, and is told too.
					if _, err := tellTx(t, self, nudge); err != nil {
						return err
					}
					nudged = self.Id
				}
			}
		}
		if !waitFor.IsZero() {
			// Only a wait to its own parent is read by the nudge: a deadline on any other would hold nothing.
			self, serr := t.Reader.GetAgent(actor.Id)
			if !IsAgent(actor.Class) || serr != nil || self.ParentId == "" || to.Id != self.ParentId {
				return invalid("until only applies to a wait to your own parent (mesh send parent --type wait --until 45m)")
			}
		}
		if cross || lateral {
			if err := d.takeCrossRunSlot(actor.Id, t.Now()); err != nil {
				return err
			}
		}
		// A message to one's parent stays in the sender's run: that is where its lead, maybe of another run, reads it.
		msgRun := to.RunId
		if self, err := t.Reader.GetAgent(actor.Id); err == nil && IsAgent(actor.Class) && self.ParentId == to.Id {
			msgRun = self.RunId
		}
		msg := &v1.Message{Id: ids.New("m", 10), RunId: msgRun, From: actor, ToId: to.Id, ToName: to.Name,
			Type: req.Msg.Type, Body: msgBody, CreatedAt: tsOf(t.Now()), Re: reTask, Lateral: lateral, Redo: req.Msg.Redo}
		if asked != nil && (req.Msg.Type == v1.MessageType_MESSAGE_TYPE_DONE || req.Msg.Type == v1.MessageType_MESSAGE_TYPE_FAILED) {
			// A round's answer is held for its file: stored, but never rung (and read, so the caller's inbox keeps
			// to what it has to act on); the caller gets one message when the round is in (collect.go).
			msg.DeliveredAt, msg.ReadAt = tsOf(t.Now()), tsOf(t.Now())
		}
		if req.Msg.Type == v1.MessageType_MESSAGE_TYPE_WAIT {
			// Not a report: it asks nothing of its parent, who reads it in the inbox, and rings no doorbell
			// (PROTOCOL.md, design "A declared wait"). Marked delivered so the doorbell loop never takes it. One on a
			// person rings the lead from the accountability pass (standstill.go).
			msg.DeliveredAt = tsOf(t.Now())
			msg.WaitOn = strings.TrimSpace(req.Msg.On)
			if onPR != "" {
				// An event wait (--on-pr): the daemon wakes the worker when the PR merges or its checks pass, and
				// `waitOnPRLimit` ends it. It is a stored record, so a worker retired on it is woken, not held.
				// Only to the sender's own parent, as `until` is: the nudge and the wake both read it there.
				self, serr := t.Reader.GetAgent(actor.Id)
				if !IsAgent(actor.Class) || serr != nil || self.ParentId == "" || to.Id != self.ParentId {
					return invalid("on_pr only applies to a wait to your own parent (mesh send parent --type wait --on-pr <url>)")
				}
				msg.WaitOnPr, msg.WaitOn = onPR, onEvent
				waitFor = t.Now().Add(waitOnPRLimit)
			}
			if !waitFor.IsZero() {
				// Capped at wait_max from now, as the pass caps it (reportOwed): the stored deadline is what holds.
				until := waitFor
				if maxHold, err := d.Setting(t.Reader, "accountability.wait_max"); err == nil {
					if limit := t.Now().Add(time.Duration(maxHold.(float64) * float64(time.Second))); until.After(limit) {
						until = limit
					}
				}
				msg.WaitUntil = tsOf(until)
			}
		}
		if req.Msg.Type == v1.MessageType_MESSAGE_TYPE_DONE && asked == nil {
			msg.Quiet = quietDone(t.Reader, actor, to)
		}
		if self, serr := t.GetAgent(actor.Id); record != "" && serr == nil && to.Id == self.ParentId {
			msg.PersonRecord, msg.PersonRefused, out.PersonRecord = record, refused, record
		}
		if !IsAgent(actor.Class) && isUser(t.Reader, actor) {
			if err := wordTx(t, to.Id, t.Now()); err != nil {
				return err
			}
		}
		if again != nil {
			msg, out.Note = again, repeatNote(coming)
			moved := ""
			if willPrep && out.Resumed != nil {
				moved = prep.taskNote
			}
			if err := tellMissingTx(t, to, again, replanText, moved); err != nil {
				return err
			}
		} else {
			if err := t.PutMessage(msg); err != nil {
				return err
			}
			if _, err := t.AppendEvent(&v1.Event{RunId: msgRun, AgentId: to.Id,
				Payload: &v1.Event_MessageSent{MessageSent: &v1.MessageSent{Message: msg}}}); err != nil {
				return err
			}
			if stopped(to) && msg.Type == v1.MessageType_MESSAGE_TYPE_TASK {
				if err := noteComingTask(t, to, msg, req.Msg.Body, req.Msg.Redo); err != nil {
					return err
				}
			}
		}
		out.Message = msg
		note, err := d.noteAbout(t, to.Id, msg, req.Msg.About)
		if err != nil {
			return err
		}
		out.AboutNote = note
		if asked != nil {
			if err := d.settleReport(t, asked, req.Msg.Type, req.Msg.Body); err != nil {
				return err
			}
		} else if reporter != nil {
			if err := recordSingleReport(t, reporter, to, req.Msg.Type, req.Msg.Body); err != nil {
				return err
			}
		}
		if cross && IsAgent(actor.Class) {
			// A cross-run send that asks for word: name the record, or how to make one, in the response.
			if ps, err := t.OpenPromisesFor(actor.Id); err == nil {
				for _, p := range ps {
					if (p.WaiterId == actor.Id && p.PromiserId == to.Id) || (p.PromiserId == actor.Id && p.WaiterId == to.Id) {
						if p.PromiserId == actor.Id {
							out.Note = "you owe them word: promise " + p.Id
						} else {
							out.Note = "they owe you word: promise " + p.Id
						}
						break
					}
				}
			}
			if out.Note == "" {
				out.Note = "if you wait on their word, record it: `mesh promise --from " + to.Name + " --body … --then …`"
			}
		}
		return nil
	})
	if err != nil || out.ResumeError != "" {
		if prep != nil && prepTarget != nil {
			prep.rollback(d, ctx, prepTarget.Repo, prepTarget.Worktree)
		}
	}
	if prepLock != nil {
		prepLock.Unlock()
	}
	if err != nil {
		if out.Resumed != nil && resumedID != "" {
			d.rt.guard.release(resumedID) // the write failed after the guard passed: nothing was requested
		}
		if unresolved != nil && errors.Is(err, unresolved) {
			d.tellSendRefused(ctx, actor, req.Msg.To, err)
		}
		return nil, err
	}
	if !replayed && out.Message != nil {
		d.noteCourierCollectMessage(ctx, actor, out.Message) // a courier's collect record follows its task and report (webapp_collect.go)
	}
	if !replayed && IsAgent(actor.Class) && (req.Msg.Type == v1.MessageType_MESSAGE_TYPE_DONE || req.Msg.Type == v1.MessageType_MESSAGE_TYPE_FAILED) {
		d.closeCourierTabsSoon(actor.Id) // a courier's answer is in: its group tab goes (browsetabs.go)
	}
	if out.Resumed != nil {
		if a, err := d.store.Read(ctx).GetAgent(out.Message.GetToId()); err == nil {
			out.Note = withNote(out.Note, d.compactsFirst(ctx, a))
		}
	}
	if !replayed && req.Msg.Type != v1.MessageType_MESSAGE_TYPE_WAIT {
		d.ringMsg(out.Message)
		if nudged != "" && d.notify != nil {
			d.notify(nudged)
		}
	}
	if !replayed && out.Message != nil && IsAgent(actor.Class) && out.Message.Type == v1.MessageType_MESSAGE_TYPE_QUESTION && actor.RunId != "" && out.Message.RunId != "" && actor.RunId != out.Message.RunId {
		d.noteCrossRunQuestionStart(ctx, actor, out.Message)
	}
	if out.Message != nil && out.Message.Re != "" && (req.Msg.Type == v1.MessageType_MESSAGE_TYPE_DONE ||
		req.Msg.Type == v1.MessageType_MESSAGE_TYPE_FAILED) {
		d.releaseHeldSoon(out.Message.RunId) // tasks held for the task this report answers
	}
	if !replayed && out.Message != nil && out.Message.Type == v1.MessageType_MESSAGE_TYPE_DONE && IsAgent(actor.Class) {
		d.backlogHintSoon(out.Message.RunId, actor.Id) // work held in the repo the worker just finished in
		d.checkServersSoon(actor.Id)                   // what it left on servers, while it can still remove it
	}
	return connect.NewResponse(out), nil
}

// Page sizes of ListMessages.
const (
	defaultMessagePage = 500
	maxMessagePage     = 2000
)

// ListMessages returns a run's stored messages, oldest first, a page at a time.
func (d *Daemon) ListMessages(ctx context.Context, req *connect.Request[v1.ListMessagesRequest]) (*connect.Response[v1.ListMessagesResponse], error) {
	runID, err := scopedReadRun(auth.ActorFrom(ctx), req.Msg.RunId)
	if err != nil {
		return nil, err
	}
	if runID == "" {
		return nil, invalid("no run given")
	}
	limit := int(req.Msg.Limit)
	switch {
	case limit < 0:
		return nil, invalid("limit can't be negative")
	case limit == 0:
		limit = defaultMessagePage
	case limit > maxMessagePage:
		limit = maxMessagePage
	}
	r := d.store.Read(ctx)
	if _, err := r.GetRun(runID); errors.Is(err, store.ErrNotFound) {
		return nil, notFound("no run %s", runID)
	} else if err != nil {
		return nil, err
	}
	// One more than asked tells whether another page follows.
	msgs, err := r.RunMessages(runID, req.Msg.AfterId, limit+1)
	if errors.Is(err, store.ErrNotFound) {
		return nil, notFound("no message %s in run %s", req.Msg.AfterId, runID)
	}
	if err != nil {
		return nil, err
	}
	more := len(msgs) > limit
	if more {
		msgs = msgs[:limit]
	}
	return connect.NewResponse(&v1.ListMessagesResponse{Messages: msgs, More: more}), nil
}

// resumes reports whether a message of this type reopens a stopped agent.
func resumes(t v1.MessageType) bool {
	return t == v1.MessageType_MESSAGE_TYPE_TASK || t == v1.MessageType_MESSAGE_TYPE_ANSWER ||
		t == v1.MessageType_MESSAGE_TYPE_QUESTION
}

// ReadInbox returns the calling agent's messages.
func (d *Daemon) ReadInbox(ctx context.Context, req *connect.Request[v1.ReadInboxRequest]) (*connect.Response[v1.ReadInboxResponse], error) {
	out := &v1.ReadInboxResponse{}
	_, err := d.write(ctx, req.Msg.Meta, agentmeshv1connect.MeshServiceReadInboxProcedure, out, func(t *store.Tx) error {
		var msgs []*v1.Message
		if id := req.Msg.Id; id != "" {
			m, err := t.Message(t.Actor.Id, id)
			if errors.Is(err, store.ErrNotFound) {
				return notFound("no message %q in your inbox", id)
			}
			if err != nil {
				return err
			}
			msgs = []*v1.Message{m}
		} else {
			var err error
			if msgs, err = t.Inbox(t.Actor.Id, req.Msg.All); err != nil {
				return err
			}
		}
		wrote := false // the user, in what is read now
		for _, m := range msgs {
			if m.ReadAt == nil && !req.Msg.Peek {
				wrote = wrote || isUser(t.Reader, m.From)
				m.ReadAt = tsOf(t.Now())
				if err := t.PutMessage(m); err != nil {
					return err
				}
			}
		}
		if wrote && t.Actor.Class == v1.ActorClass_ACTOR_CLASS_ROOT {
			a, err := t.GetAgent(t.Actor.Id)
			if err != nil {
				return err
			}
			if a.State == v1.AgentState_AGENT_STATE_WORKING { // the turn it reads it in is the user's (userSpoke)
				if err := userWroteTx(t, a); err != nil {
					return err
				}
			}
		}
		out.Messages = withRelaunchNote(t.Reader, t.Actor.Id, msgs)
		if t.Actor.Class == v1.ActorClass_ACTOR_CLASS_ROOT && !req.Msg.Full && req.Msg.Id == "" {
			over, err := d.Setting(t.Reader, "inbox.summary_over")
			if err != nil {
				return err
			}
			out.Messages = d.summarizeInbox(msgs, int(over.(float64)))
		}
		return nil
	})
	return connect.NewResponse(out), err
}

// relaunchNote is told to a session that reads the answer or task lifting its deny list before it is relaunched: its
// own turn still runs under the list. It is added when the message is read, never stored, because the relaunched
// session reads the same message (its reminder quotes it) and must not be told its edits are still denied (#698).
const relaunchNote = "Your current turn still denies edits: end your turn now; you relaunch with edits allowed and your plan back."

// withRelaunchNote adds relaunchNote to the reader's task and answer messages sent since the reopen that lifts its
// deny list, while that reopen is still pending (the reading process is the old one). The stored messages are not
// changed: a copy carries the note.
func withRelaunchNote(r store.Reader, agentID string, msgs []*v1.Message) []*v1.Message {
	a, err := r.GetAgent(agentID)
	// STARTING: the relaunched process may read before finishReopen clears the reopen (mayEdit reads it the same way).
	if err != nil || a.State == v1.AgentState_AGENT_STATE_STARTING || a.PendingReopen == nil || !a.DenyEdits ||
		a.PendingReopen.DenyEdits || a.PendingReopen.RequestedAt == nil {
		return msgs
	}
	since := a.PendingReopen.RequestedAt.AsTime()
	out := make([]*v1.Message, len(msgs))
	for i, m := range msgs {
		out[i] = m
		if (m.Type == v1.MessageType_MESSAGE_TYPE_ANSWER || m.Type == v1.MessageType_MESSAGE_TYPE_TASK) &&
			m.CreatedAt != nil && !m.CreatedAt.AsTime().Before(since) {
			c := proto.Clone(m).(*v1.Message)
			c.Body += "\n\n" + relaunchNote
			out[i] = c
		}
	}
	return out
}

// SubscribeEvents streams the event log.
func (d *Daemon) SubscribeEvents(ctx context.Context, req *connect.Request[v1.SubscribeEventsRequest],
	stream *connect.ServerStream[v1.SubscribeEventsResponse]) error {
	actor := auth.ActorFrom(ctx)
	runID, err := scopedRun(actor, req.Msg.RunId)
	if err != nil {
		return err
	}
	msg := proto.Clone(req.Msg).(*v1.SubscribeEventsRequest)
	msg.RunId = runID
	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if actor != nil {
		defer d.trackStream(actor.Id, cancel)()
		// Re-check after trackStream so a RevokeDevice racing between auth and registration is not missed.
		active, err := d.store.Read(ctx).HasActiveToken(actor.Id)
		if err != nil {
			return err
		}
		if !active {
			return connect.NewError(connect.CodeUnauthenticated, auth.ErrUnknownToken)
		}
	}
	// Device pairing/revocation events go only to the host's own device, the one that may manage devices
	// (requireHostDevice).
	deviceEvents := actor != nil && actor.Id == localDeviceID
	var device string
	if actor != nil && !IsAgent(actor.Class) {
		device = actor.Id
	}
	return d.bus.ServeFor(sctx, msg, deviceEvents, device, d.restrictedViewer(ctx, actor), d.stopping, stream.Send)
}

// waitOnPRLimit ends an event wait (`--on-pr`) that nothing ended: the parent is told it expired.
const waitOnPRLimit = 7 * 24 * time.Hour

// parseWaitOnPR reads a wait's `--on-pr` and `--on`: the PR's URL and "merge" (default) or "checks". Only a wait to the
// sender's own parent may name a PR, the same as `until`; any other message with either field is refused.
func parseWaitOnPR(m *v1.SendMessageRequest) (string, string, error) {
	pr, on := strings.TrimSpace(m.OnPr), strings.TrimSpace(m.On)
	if pr == "" && on == "" {
		return "", "", nil
	}
	if pr != "" && strings.TrimSpace(m.Until) != "" {
		return "", "", invalid("until and on_pr are two ends of one wait: give one (--until for a time, --on-pr for a PR)")
	}
	if m.Type != v1.MessageType_MESSAGE_TYPE_WAIT {
		return "", "", invalid("on_pr and on only apply to a wait (--type wait --on-pr <url>)")
	}
	if pr == "" {
		if on != waitOnJob && on != waitOnPerson {
			return "", "", invalid("on %s: a wait is on a `job` or a `person`, or on a pull request (--on-pr <url> [--on merge|checks])", strconv.Quote(on))
		}
		return "", "", nil
	}
	if !isPRURL(pr) {
		return "", "", invalid("on_pr %s is not a pull request URL", strconv.Quote(pr))
	}
	switch on {
	case "":
		on = "merge"
	case "merge", "checks":
	default:
		return "", "", invalid("on %s: use merge or checks", strconv.Quote(on))
	}
	return pr, on, nil
}

// parseWaitUntil reads a wait's `until`: a duration from now (`45m`) or an RFC 3339 time, in the future. It is
// refused on any other message type; empty is no deadline (the zero time).
func parseWaitUntil(typ v1.MessageType, until string, now time.Time) (time.Time, error) {
	until = strings.TrimSpace(until)
	if until == "" {
		return time.Time{}, nil
	}
	if typ != v1.MessageType_MESSAGE_TYPE_WAIT {
		return time.Time{}, invalid("until only applies to a wait (--type wait)")
	}
	if dur, err := time.ParseDuration(until); err == nil {
		if dur <= 0 {
			return time.Time{}, invalid("until %s is not in the future: give a positive duration such as 45m, or a time", strconv.Quote(until))
		}
		return now.Add(dur), nil
	}
	at, err := time.Parse(time.RFC3339, until)
	if err != nil {
		return time.Time{}, invalid("until %s is neither a duration (45m, 2h) nor an RFC 3339 time (2026-11-27T09:00:00Z)", strconv.Quote(until))
	}
	if !at.After(now) {
		return time.Time{}, invalid("until %s is not in the future", strconv.Quote(until))
	}
	return at, nil
}

// sendIsDirect is whether a send's task runs directly: `--direct` from whoever sent it, or a device's own
// `Direct task` text (the user's words at a terminal or in an app, where no flag is owed). An agent lead's
// task text alone never decides it: the lead owes `--plan` or `--direct` (SendMessage, above).
func sendIsDirect(actor *v1.Actor, m *v1.SendMessageRequest) bool {
	return m.Type == v1.MessageType_MESSAGE_TYPE_TASK && !m.Plan &&
		(m.Direct || !IsAgent(actor.GetClass()) && isDirectTask(m.Body))
}

// checkReplanArgs refuses a send that gives both flags, names a plan tier or effort without `--plan`, or a
// re-plan that cannot be one: not a task, or to the sender's parent.
func checkReplanArgs(m *v1.SendMessageRequest) error {
	if m.Plan && m.Direct {
		return invalid("give one of --plan or --direct, not both")
	}
	if !m.Plan {
		if m.Tier != "" || m.Effort != "" {
			return invalid("--tier and --effort on a send name the plan tier of a re-plan: add --plan (to move a worker without a plan, `mesh switch`)")
		}
		if m.Direct && m.Type != v1.MessageType_MESSAGE_TYPE_TASK {
			return invalid("--direct goes with a task (--type task)")
		}
		return nil
	}
	switch {
	case m.Type != v1.MessageType_MESSAGE_TYPE_TASK:
		return invalid("--plan goes with a task (--type task)")
	case m.To == "" || m.To == "parent":
		return invalid("--plan sends a worker back to planning: name the worker (--to <agent>)")
	case m.Effort != "" && !validEffort(m.Effort):
		return invalid("effort %q: one of %s", m.Effort, strings.Join(settings.Efforts, ", "))
	case m.Tier == "":
		return invalid("a re-plan names the tier to plan on: add --tier <tier>")
	}
	return nil
}

// replanNote is what a task that sends a worker back to planning adds to its body.
func (d *Daemon) replanNote(r store.Reader, a *v1.Agent) string {
	s := "This task is a re-plan: you are back in your plan phase (your worktree is read-only until your parent approves). " +
		"Research it, write the plan (PLAN_TEMPLATE.md), run `check-plan`; change nothing before the answer is `approved`. "
	return s + d.planModeSubmitHint(r, a)
}
