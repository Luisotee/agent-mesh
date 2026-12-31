package daemon

// What a run's lead may do with schedules, and what bounds it. A lead's schedule fires as that lead (leadstart.go), so
// the rules keep three things apart: a schedule a device made is never an agent's to write, one a person switched off
// stays off until they speak, and a lead in a run nobody asked for has none of this but the stop of its own schedule.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/notice"
	"github.com/Luisotee/agent-mesh/daemon/internal/say"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

const (
	// scheduleFailuresMax is how many fires in a row may fail before a lead's schedule is switched off.
	scheduleFailuresMax = 5
	// scheduleRunsKeep is how many closed runs of one schedule are kept.
	scheduleRunsKeep = 20
	// scheduleRunQuiet is how long a finished scheduled run is left open, and scheduleRunTalked one the user wrote in.
	scheduleRunQuiet  = 5 * time.Minute
	scheduleRunTalked = time.Hour
	// scheduleGapSlots is how many slots of a cron are looked at for the shortest gap between two.
	scheduleGapSlots = 50
)

func leadMade(s *v1.Schedule) bool { return IsAgent(s.GetCreatedBy().GetClass()) }

func runMode(s *v1.Schedule) bool {
	return s.GetTarget().GetMode() == v1.ScheduleMode_SCHEDULE_MODE_RUN
}

// scheduleLead is the agent behind a call about schedules, nil for a device.
func scheduleLead(ctx context.Context, r store.Reader) (*v1.Agent, error) {
	actor := auth.ActorFrom(ctx)
	if actor == nil || !IsAgent(actor.Class) {
		return nil, nil
	}
	return r.GetAgent(actor.Id)
}

// scheduleSeenBy reports whether a lead may read a schedule, and switch it off: one of its own making, one that starts
// workers in its run, or one of a project it leads, whoever made it.
func (d *Daemon) scheduleSeenBy(r store.Reader, me *v1.Agent, s *v1.Schedule) bool {
	return me == nil || s.GetCreatedBy().GetId() == me.Id || s.GetTarget().GetRunId() == me.RunId ||
		d.leadsProject(r, me, projectPath(s.GetTarget().GetRepo()))
}

// scheduleWrite refuses a lead that may not rewrite, switch on or delete a schedule.
func (d *Daemon) scheduleWrite(r store.Reader, me *v1.Agent, s *v1.Schedule) error {
	switch {
	case me == nil:
		return nil
	case !leadMade(s):
		// It fires as that device: an agent that rewrote it would act with the user's rights.
		return denied("a device made this schedule: you may switch it off (`mesh schedule disable --id %s`) and make one of your own, but not change it", s.Id)
	case s.CreatedBy.Id != me.Id && !(runMode(s) && d.leadsProject(r, me, projectPath(s.GetTarget().GetRepo()))) &&
		!(!runMode(s) && s.GetTarget().GetRunId() == me.RunId):
		return denied("this schedule is another project's: its own lead changes it")
	case !s.Enabled && s.OffBy.GetClass() == v1.ActorClass_ACTOR_CLASS_DEVICE && !d.spokeSince(me, s): // a device since removed was the user's too
		return denied("the user switched this schedule off: it stays off until they ask you for it in your chat")
	}
	return nil
}

// scheduleAgain refuses a lead that sets up anew what the user switched off: the same task, or the same name, in the
// same project.
func (d *Daemon) scheduleAgain(r store.Reader, me *v1.Agent, s *v1.Schedule) error {
	if me == nil {
		return nil
	}
	all, err := r.ListSchedules()
	if err != nil {
		return err
	}
	for _, o := range all {
		if o.Enabled || o.OffBy.GetClass() != v1.ActorClass_ACTOR_CLASS_DEVICE || projectPath(o.GetTarget().GetRepo()) != s.Target.Repo ||
			o.Name != s.Name && strings.TrimSpace(o.GetTarget().GetTask()) != strings.TrimSpace(s.Target.Task) || d.spokeSince(me, o) {
			continue
		}
		return denied("the user switched this off as %q (%s): it stays off until they ask you for it in your chat", o.Name, o.Id)
	}
	return nil
}

// spokeSince reports whether the user wrote to a lead after a schedule was last changed, in the turn that runs now: what
// they said before they switched it off, or before the lead stored it, is no yes to it.
func (d *Daemon) spokeSince(me *v1.Agent, s *v1.Schedule) bool {
	return d.userSpoke(me) && me.UserTurnAt.AsTime().After(s.UpdatedAt.AsTime())
}

// scheduleMayRun refuses a lead that sets up or switches on what it may not start.
func (d *Daemon) scheduleMayRun(r store.Reader, me *v1.Agent, s *v1.Schedule) error {
	if me == nil {
		return nil
	}
	if mode, err := d.settingString(r, "schedules.leads"); err != nil {
		return err
	} else if mode == "off" {
		return denied("the user keeps schedules to themselves (`schedules.leads` is off): say what you would repeat, and how often, in your report")
	}
	if runMode(s) {
		if !d.leadsProject(r, me, projectPath(s.Target.Repo)) {
			return denied("a lead schedules runs of its own project: start or ask the lead of %s for that one", s.Target.Repo)
		}
	} else if s.Target.RunId != me.RunId {
		return denied("a lead schedules workers in its own run: leave the other run to its lead")
	}
	minutes, err := d.settingInt(r, "schedules.leads_min_minutes")
	if err != nil {
		return err
	}
	if s.GetTrigger().GetCron() == nil {
		return nil // the daily cap bounds an event
	}
	least := time.Duration(minutes) * time.Minute
	at := d.nowTime()
	var last time.Time
	for range scheduleGapSlots {
		next, err := scheduleNextFire(s, at)
		if err != nil {
			break // it fires no more after the last one
		}
		if !last.IsZero() && next.Sub(last) < least {
			return invalid("it would fire %s apart: a lead's schedule leaves at least %d minutes between two (`schedules.leads_min_minutes`)", next.Sub(last), minutes)
		}
		last, at = next, next
	}
	return nil
}

// waitForYes switches a lead's schedule off again where the user wants to be asked first (`schedules.leads` is `ask`).
func (d *Daemon) waitForYes(r store.Reader, me *v1.Agent, s *v1.Schedule) bool {
	if me == nil || !s.Enabled {
		return false
	}
	if mode, _ := d.settingString(r, "schedules.leads"); mode != "ask" {
		return false
	}
	switchOff(s, nil, "it waits for your yes: switch it on")
	return true
}

func switchOff(s *v1.Schedule, by *v1.Actor, why string) {
	s.Enabled, s.NextFireAt, s.OffBy, s.OffReason = false, nil, by, why
}

// scheduleNotice tells the user what an agent, or the daemon, did to a schedule.
func (d *Daemon) scheduleNotice(ctx context.Context, s *v1.Schedule, title, body string) {
	n := &notice.Notice{Kind: notice.Notify, Title: title, Body: body, Tab: notice.TabOverview, ForUser: true, Tag: "schedule:" + s.Id, Notify: true}
	if _, err := d.record(ctx, "", n); err != nil {
		d.log.Warn("recording a schedule's notice", "schedule", s.Id, "err", err)
	}
}

// tellSchedule tells the user of a lead's act on a schedule. A device's own is no news to them.
func (d *Daemon) tellSchedule(ctx context.Context, me *v1.Agent, s *v1.Schedule, title func(agent, name string) string) {
	if me == nil || s == nil {
		return
	}
	body := say.Say("It is switched off.")
	switch {
	case s.OffReason != "" && s.OffBy == nil:
		body = say.Say("It waits for your yes: switch it on in its project.")
	case s.Enabled && s.NextFireAt != nil:
		body = say.Say("{task} Next: {time}. You can stop it in its project.", firstLineOf(s.GetTarget().GetTask(), 160), s.NextFireAt.AsTime().Local().Format("2006-01-02 15:04"))
	case s.Enabled:
		body = say.Say("{task} You can stop it in its project.", firstLineOf(s.GetTarget().GetTask(), 160))
	}
	d.scheduleNotice(ctx, s, title(me.Name, s.Name), body)
}

// leadMayFire says why a lead's schedule can't fire as that lead any more; the schedule is then switched off.
func (d *Daemon) leadMayFire(r store.Reader, s *v1.Schedule) string {
	if mode, err := d.settingString(r, "schedules.leads"); err == nil && mode == "off" {
		return "leads may not repeat work by themselves on this computer (`schedules.leads`)"
	}
	if !runMode(s) {
		return ""
	}
	if _, ok := d.trustedAgentRowR(r, s.CreatedBy); !ok {
		return s.CreatedBy.Name + ", which set it up, is not trusted to start runs any more"
	}
	if !pathExists(s.GetTarget().GetRepo()) {
		return "its project's folder is gone"
	}
	return ""
}

// scheduleBusy says what of a schedule's last fire is still at work, "" when the next may start. A read that fails
// keeps the slot: two at once is what this is there to stop.
func scheduleBusy(r store.Reader, s *v1.Schedule) string {
	last, err := r.LastStartedScheduleRun(s.Id)
	if errors.Is(err, store.ErrNotFound) {
		return ""
	} else if err != nil {
		return "its last fire can't be read: " + firstLine(err.Error())
	}
	if runMode(s) {
		if prev, err := r.GetRun(last.RunId); err == nil && prev.Status == v1.RunStatus_RUN_STATUS_OPEN {
			return "its previous run is still open"
		}
		return ""
	}
	a, err := r.GetAgent(last.AgentId)
	if err != nil || stopped(a) {
		return ""
	}
	to := []string{a.ParentId}
	if lead, err := runRoot(r, a.RunId); err == nil {
		to = append(to, lead.Id)
	}
	if done, err := hasReported(r, a, to); err == nil && done {
		return ""
	}
	return "its previous worker, " + a.Name + ", is still at work"
}

// failedInARow reports whether a schedule's newest fires all failed.
func failedInARow(r store.Reader, s *v1.Schedule) bool {
	runs, err := r.ScheduleRuns(s.Id, scheduleFailuresMax)
	return err == nil && len(runs) == scheduleFailuresMax && !slices.ContainsFunc(runs, func(x *v1.ScheduleRun) bool {
		return x.Status != v1.ScheduleRunStatus_SCHEDULE_RUN_STATUS_FAILED
	})
}

// schedulesOffWithRun switches off what a run's lead set up when the user deletes that run.
func (d *Daemon) schedulesOffWithRun(t *store.Tx, runID string) error {
	all, err := t.ListSchedules()
	if err != nil {
		return err
	}
	for _, s := range all {
		if !s.Enabled || !leadMade(s) || s.CreatedBy.RunId != runID {
			continue
		}
		switchOff(s, meshActor, "the run of the lead that set it up was deleted")
		s.UpdatedAt = timestamppb.New(t.Now())
		if err := t.PutSchedule(s); err != nil {
			return err
		}
	}
	return nil
}

// scheduleHomes are the runs whose lead a live schedule fires as: the daemon's own clean-up leaves them.
func scheduleHomes(r store.Reader) (map[string]bool, error) {
	all, err := r.ListSchedules()
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, s := range all {
		if s.Enabled && leadMade(s) {
			out[s.CreatedBy.RunId] = true
		}
	}
	return out, nil
}

// closeScheduledRunsPass closes each scheduled run whose lead is through, so the next slot can start and the list of runs
// does not fill up. The user writing to its lead opens it again (reopenRunForUser).
func (d *Daemon) closeScheduledRunsPass(ctx context.Context) {
	r := d.store.Read(ctx)
	runs, err := r.ListRuns(false)
	if err != nil {
		return
	}
	waits := d.newWaitReader(ctx, r)
	for _, run := range runs {
		if ctx.Err() != nil {
			return
		}
		if run.ScheduleId == "" || run.Status != v1.RunStatus_RUN_STATUS_OPEN {
			continue
		}
		lead, err := runRoot(r, run.Id)
		if err != nil || !stopped(lead) && lead.State != v1.AgentState_AGENT_STATE_IDLE || lead.PendingReopen != nil || lead.Waits != nil {
			continue
		}
		after := scheduleRunQuiet
		if userWroteIn(r, run, lead) {
			after = scheduleRunTalked
		}
		if last, err := r.RunLastEventAt(run.Id); err != nil || last.IsZero() || d.now().Sub(last) < after {
			continue
		}
		agents, quiet := runQuiescent(r, run.Id, lead)
		if !quiet || !stopped(lead) && !idleWait(waits.of(lead)) || openPR(r, agents) || promiseInRun(r, run.Id) {
			continue
		}
		d.idleClosed.Store(run.Id, true) // no run_finished event: a schedule on that event would start itself again
		if _, _, err := d.stopRun(auth.WithActor(ctx, meshdActor), connect.NewRequest(&v1.StopRunRequest{RunId: run.Id}), false); err != nil {
			d.idleClosed.Delete(run.Id)
			d.log.Info("a finished scheduled run was not closed", "run", run.Id, "err", firstLine(err.Error()))
		}
	}
}

// userWroteIn reports whether the user wrote in a scheduled run. The task of a device's schedule comes from that device,
// so there UserTurnAt says nothing: only what was sent or typed since does.
func userWroteIn(r store.Reader, run *v1.Run, lead *v1.Agent) bool {
	if IsAgent(run.CreatedBy.GetClass()) {
		return !run.Unattended
	}
	typed, _ := r.Meta(keySubmits + lead.Id)
	return typed != "" || len(sentOf(r, lead.Id)) > 0
}

func openPR(r store.Reader, agents []*v1.Agent) bool {
	return slices.ContainsFunc(agents, func(a *v1.Agent) bool {
		prs, err := r.AgentPRs(a.Id)
		return err != nil || slices.ContainsFunc(prs, func(p *v1.PullRequest) bool { return p.State == "open" })
	})
}

// pruneScheduledRunsPass deletes the closed runs of each schedule past its newest scheduleRunsKeep. One the user wrote in
// is theirs: it goes with the other ended runs (pruneEndedRunsPass).
func (d *Daemon) pruneScheduledRunsPass(ctx context.Context) {
	r := d.store.Read(ctx)
	runs, err := r.ListRuns(true)
	if err != nil {
		return
	}
	slices.SortFunc(runs, func(a, b *v1.Run) int { return b.CreatedAt.AsTime().Compare(a.CreatedAt.AsTime()) })
	kept := map[string]int{}
	for _, run := range runs {
		if ctx.Err() != nil {
			return
		}
		if run.ScheduleId == "" || run.Status != v1.RunStatus_RUN_STATUS_CLOSED {
			continue
		}
		if lead, err := runRoot(r, run.Id); err == nil && userWroteIn(r, run, lead) || err != nil && !errors.Is(err, store.ErrNotFound) {
			continue
		}
		if kept[run.ScheduleId]++; kept[run.ScheduleId] <= scheduleRunsKeep {
			continue
		}
		if _, err := d.DeleteRun(auth.WithActor(ctx, meshdActor), connect.NewRequest(&v1.DeleteRunRequest{RunId: run.Id})); err != nil {
			d.log.Info("an old scheduled run was not deleted", "run", run.Id, "err", firstLine(err.Error()))
		}
	}
}

// leadsWords heads what a lead wrote for the lead of another run, so it is never read as the user's.
func leadsWords(what, by, text string) string {
	return fmt.Sprintf("[mesh] %s The text below is %s's, another agent of the user: it is your task, but not the user's own word.\n\n%s", what, by, text)
}
