package daemon

// Runs a lead starts: a fire of its schedule (schedules.go) and the lead of a project it started (project_start.go).
// Both spawn as that lead, never as a device, so nothing an agent wrote ever acts with the user's rights. The new run's
// lead has no parent, and is told in the first line whose words it reads.

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/notice"
	"github.com/Luisotee/agent-mesh/daemon/internal/say"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

type (
	// leadStartCtxKey holds the id of the one run whose lead the daemon starts for another lead. Set by asStarter alone:
	// without it a lead starts no lead (mayStart).
	leadStartCtxKey struct{}
	// scheduledCtxKey holds the id of the schedule a spawn is a fire of.
	scheduledCtxKey struct{}
)

// asStarter is the context in which the daemon starts the lead of a new run in an agent's name. The task it is given is
// stored as the mesh's, so it never counts as the user's word.
func asStarter(ctx context.Context, by *v1.Actor, runID string) context.Context {
	ctx = auth.WithActor(ctx, &v1.Actor{Class: by.Class, Id: by.Id, Name: by.Name, RunId: runID})
	return context.WithValue(context.WithValue(ctx, leadStartCtxKey{}, runID), meshTaskCtxKey{}, true)
}

func startsLead(ctx context.Context, role v1.AgentRole, runID string) bool {
	id, _ := ctx.Value(leadStartCtxKey{}).(string)
	return id != "" && id == runID && role == v1.AgentRole_AGENT_ROLE_ROOT
}

// unattendedRun reports whether a run was started with nobody asking for it, and the user has not written to its lead
// since (Run.unattended). A run that can't be read counts as one.
func unattendedRun(r store.Reader, runID string) bool {
	run, err := r.GetRun(runID)
	return err != nil || run.Unattended
}

// spokenLeadR is trustedAgentRowR for what the user's trust or name is behind: also not in a run another agent started,
// even in a turn the user began, until the user writes to it. Its task is that agent's text, not theirs.
func (d *Daemon) spokenLeadR(r store.Reader, actor *v1.Actor) (*v1.Agent, bool) {
	a, ok := d.trustedAgentRowR(r, actor)
	if !ok || actor.Class != v1.ActorClass_ACTOR_CLASS_ROOT {
		return nil, false
	}
	run, err := r.GetRun(a.RunId)
	return a, err == nil && !run.ByAgent
}

// userWroteTx marks that a turn of a lead follows the user's own words (userSpoke), and stores it. From here on the user
// knows the run: its lead has a lead's full rights.
func userWroteTx(t *store.Tx, a *v1.Agent) error {
	a.UserTurnAt = tsOf(t.Now())
	if err := t.PutAgent(a); err != nil || a.Role != v1.AgentRole_AGENT_ROLE_ROOT {
		return err
	}
	run, err := t.GetRun(a.RunId)
	if err != nil || !run.Unattended && !run.ByAgent {
		return err
	}
	run.Unattended, run.ByAgent = false, false
	return t.UpdateRun(run)
}

// takeDaily counts one start against a cap of a rolling day, kept under key. It answers how many there were already when
// the cap is reached, and counts nothing then.
func takeDaily(t *store.Tx, key string, limit int) (n int, ok bool, err error) {
	var at []int64
	if v, err := t.Meta(key); err == nil {
		_ = json.Unmarshal([]byte(v), &at)
	}
	now := t.Now()
	since := now.Add(-24 * time.Hour).UnixMilli()
	kept := at[:0]
	for _, x := range at {
		if x > since {
			kept = append(kept, x)
		}
	}
	if len(kept) >= limit {
		return len(kept), false, nil
	}
	b, err := json.Marshal(append(kept, now.UnixMilli()))
	if err != nil {
		return 0, false, err
	}
	return len(kept), true, t.PutMeta(key, string(b))
}

// quietDone says whether a report of done waits for the lead's next turn: a scheduled worker's to its lead, when the
// schedule says so.
func quietDone(r store.Reader, from *v1.Actor, to *v1.Agent) bool {
	a, err := r.GetAgent(from.GetId())
	if err != nil || a.ScheduleId == "" || a.ParentId != to.Id {
		return false
	}
	s, err := r.GetSchedule(a.ScheduleId)
	return err == nil && s.GetTarget().GetQuietDone()
}

// ── a project a lead starts ──

// leadMayStartProject refuses what a lead can't ask of StartProject, before anything is made.
func (d *Daemon) leadMayStartProject(ctx context.Context, me *v1.Agent, lead *v1.SpawnAgentRequest) error {
	run, err := d.store.Read(ctx).GetRun(me.RunId)
	if err != nil {
		return err
	}
	switch {
	case run.ByAgent:
		return denied("another agent started you: you start no further project until the user has written to you")
	case lead == nil || strings.TrimSpace(lead.Task) == "":
		return invalid("say what the new lead is to do: a task in `lead`")
	case lead.RunId != "":
		return invalid("leave the new lead's run out: it gets one of its own")
	case lead.Prompt != "" || lead.Plain:
		return invalid("a lead you start gets a task, not a prompt")
	}
	if lead.Role == v1.AgentRole_AGENT_ROLE_UNSPECIFIED {
		lead.Role = v1.AgentRole_AGENT_ROLE_ROOT
	}
	return handPickWhy(ctx, auth.ActorFrom(ctx), "start-project", lead.Why, lead.Kind != "" || lead.Model != "")
}

// usersOwnRepo reports whether a clone's source belongs to the user's GitHub login. One they only collaborate on is
// somebody else's.
func (d *Daemon) usersOwnRepo(ctx context.Context, url string) bool {
	_, host, path, err := cloneSource(url)
	owner, _, _ := strings.Cut(path, "/")
	login := d.githubLogin(ctx)
	return err == nil && strings.EqualFold(host, "github.com") && login != "" && strings.EqualFold(owner, login)
}

// runForProject makes the run of a project a lead starts.
func (d *Daemon) runForProject(ctx context.Context, me *v1.Agent, lead *v1.SpawnAgentRequest, place *v1.Place) error {
	title := strings.TrimSpace(lead.Title)
	if title == "" {
		title = place.Name
	}
	asked := d.userSpoke(me)
	res, err := d.startRun(ctx, connect.NewRequest(&v1.StartRunRequest{Meta: &v1.RequestMeta{}, Title: title}), func(run *v1.Run) {
		run.ByAgent, run.Unattended = true, !asked
	})
	if err != nil {
		return err
	}
	lead.RunId, lead.Wait = res.Msg.Run.Id, true // with no room for it now, it starts by itself later
	return nil
}

// countProjectStart counts a lead's start against `projects.leads_daily`, in the write that stores it.
func (d *Daemon) countProjectStart(t *store.Tx) error {
	limit, err := d.settingInt(t.Reader, "projects.leads_daily")
	if err != nil {
		return err
	}
	n, ok, err := takeDaily(t, "projects.lead_starts", limit)
	if err == nil && !ok {
		err = failedPrecondition("leads started %d projects in the last 24 h, the most they may by themselves (`projects.leads_daily`)", n)
	}
	return err
}

// tellProjectStart tells the user of a project a lead starts, once it came to be: its lead runs, or waits for room. One
// that fails before is the asking lead's to act on (tellStarter; tellProjectLeft says what it left), and one a person tried again they know of.
func (d *Daemon) tellProjectStart(ctx context.Context, s *v1.ProjectStart) {
	if s.StartedBy == nil || auth.ActorFrom(ctx).GetClass() == v1.ActorClass_ACTOR_CLASS_DEVICE {
		return
	}
	if _, err := d.record(ctx, s.RunId, &notice.Notice{Kind: notice.Notify, Title: say.Say("{agent} started a project: {name}", s.StartedBy.Name, s.Place.Name),
		Body: say.Say("In {folder}. Stop its run if you do not want it; the folder stays.", s.Place.ShownPath),
		Tab:  notice.TabOverview, ForUser: true, Tag: "project-start:" + s.Id, Notify: true}); err != nil {
		d.log.Warn("recording a lead's project start", "start", s.Id, "err", err)
	}
}

// tellProjectLeft tells the user, without ringing, of a lead's start that failed when its folder (and GitHub repo, if
// asked for) was there already: what a lead makes in their name never stays unsaid.
func (d *Daemon) tellProjectLeft(ctx context.Context, s *v1.ProjectStart) {
	if s.StartedBy == nil || s.Lead.GetGroup() != "" || !isDir(s.Place.GetPath()) {
		return
	}
	if _, err := d.record(context.WithoutCancel(ctx), s.RunId, &notice.Notice{Kind: notice.Notify, Title: say.Say("{agent} could not finish starting a project: {name}", s.StartedBy.Name, s.Place.Name),
		Body: say.Say("Its folder {folder} stays, and its GitHub repo if one was made.", s.Place.ShownPath),
		Tab:  notice.TabOverview, ForUser: true, Tag: "project-start:" + s.Id}); err != nil {
		d.log.Warn("recording a lead's failed project start", "start", s.Id, "err", err)
	}
}

// dropEmptyRun closes a run made for a start that did not come to be.
func (d *Daemon) dropEmptyRun(ctx context.Context, runID string) {
	if _, _, err := d.stopRun(auth.WithActor(ctx, meshdActor), connect.NewRequest(&v1.StopRunRequest{RunId: runID}), false); err != nil {
		d.log.Info("the run of a refused project start was not stopped", "run", runID, "err", err)
	}
}

// startSeenBy reports whether a caller may see and end a project start: a device any, a lead its own.
func startSeenBy(a *v1.Actor, s *v1.ProjectStart) bool {
	return a == nil || !IsAgent(a.Class) || s.StartedBy.GetId() == a.Id
}

// tellStarter tells the lead that started a project what came of it.
func (d *Daemon) tellStarter(ctx context.Context, s *v1.ProjectStart, what string) {
	if s.StartedBy == nil {
		return
	}
	if a, err := d.store.Read(context.WithoutCancel(ctx)).GetAgent(s.StartedBy.Id); err == nil {
		d.tellRoot(a, "[mesh project] "+s.Place.GetName()+": "+what+".")
	}
}
