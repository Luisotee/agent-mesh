package daemon

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"connectrpc.com/connect"
	"github.com/robfig/cron/v3"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/ids"
	"github.com/Luisotee/agent-mesh/daemon/internal/say"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// scheduleTick is how often the loop looks for due cron slots and new events.
const scheduleTick = time.Second

// scheduleHistoryKeep is how many firings of one schedule are kept.
const scheduleHistoryKeep = 100

// cronParser reads five-field specs and descriptors; a spec may carry its own CRON_TZ prefix.
var cronParser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow | cron.Descriptor)

// scheduleSlug is a name in the form a branch and an agent take.
func scheduleSlug(name string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(name) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			dash = false
		default:
			if !dash && b.Len() > 0 {
				b.WriteByte('-')
				dash = true
			}
		}
	}
	s := strings.Trim(b.String(), "-")
	if s == "" {
		s = "schedule"
	}
	if len(s) > 40 {
		s = strings.Trim(s[:40], "-")
	}
	return s
}

// scheduleNextFire computes a cron schedule's next fire after t, or the zero time for an event schedule.
func scheduleNextFire(s *v1.Schedule, t time.Time) (time.Time, error) {
	c := s.GetTrigger().GetCron()
	if c == nil {
		return time.Time{}, nil
	}
	spec := c.Spec
	if tz := strings.TrimSpace(c.Timezone); tz != "" {
		if _, err := time.LoadLocation(tz); err != nil {
			return time.Time{}, invalid("timezone %q: not an IANA zone", tz)
		}
		spec = "CRON_TZ=" + tz + " " + spec
	}
	sched, err := cronParser.Parse(spec)
	if err != nil {
		return time.Time{}, invalid("cron %q: %v", c.Spec, err)
	}
	next := sched.Next(t)
	if next.IsZero() {
		return time.Time{}, invalid("cron %q never fires", c.Spec)
	}
	// A fire key is the slot's second: an @every under a minute would give two fires the same key (or spin).
	if spec := strings.TrimSpace(c.Spec); strings.HasPrefix(strings.ToLower(spec), "@every") {
		d, derr := time.ParseDuration(strings.TrimSpace(spec[len("@every"):]))
		if derr != nil || d < time.Minute {
			return time.Time{}, invalid("@every %s: a schedule fires at most once a second; give at least a minute", strings.TrimSpace(spec[len("@every"):]))
		}
	}
	return next, nil
}

// scheduleInput is the shape the create and update requests share.
type scheduleInput struct {
	name       string
	disabled   bool
	cron, tz   string
	event      v1.ScheduleEventKind
	eventRepo  string
	eventRun   string
	eventHost  string
	mode       v1.ScheduleMode
	title      string
	runID      string
	repo       string
	slug       string
	cli        string
	tier       string
	model      string
	effort     string
	task       string
	plan       bool
	execTier   string
	about      string
	mcp        []string
	reviews    string
	risk       string
	security   bool
	dailyLimit int32
	catchUp    bool
	quietDone  bool
}

// buildSchedule validates an input and returns the record, with its next fire set when it is an enabled cron.
// The caller gives the identity and times.
func (d *Daemon) buildSchedule(ctx context.Context, r store.Reader, in scheduleInput, now time.Time) (*v1.Schedule, error) {
	s := &v1.Schedule{Name: strings.TrimSpace(in.name), Enabled: !in.disabled, CatchUp: in.catchUp}
	if s.Name == "" {
		return nil, invalid("give the schedule a name (--name)")
	}
	if r := []rune(s.Name); len(r) > 200 {
		s.Name = string(r[:200])
	}
	if (strings.TrimSpace(in.cron) == "") == (in.event == v1.ScheduleEventKind_SCHEDULE_EVENT_KIND_UNSPECIFIED) {
		return nil, invalid("give one trigger: --cron or --event")
	}
	if in.event != v1.ScheduleEventKind_SCHEDULE_EVENT_KIND_UNSPECIFIED {
		s.Trigger = &v1.ScheduleTrigger{Trigger: &v1.ScheduleTrigger_Event{Event: &v1.ScheduleEvent{
			Kind: in.event, RunId: strings.TrimSpace(in.eventRun), Host: strings.TrimSpace(in.eventHost)}}}
		if h := s.Trigger.GetEvent().Host; h != "" {
			if in.event != v1.ScheduleEventKind_SCHEDULE_EVENT_KIND_DEPLOYED {
				return nil, invalid("--event-host is for a deployed event")
			}
			if !slugRE.MatchString(h) {
				return nil, invalid("--event-host %q: a host's name (lowercase letters, digits and dashes)", h)
			}
		}
		if repo := strings.TrimSpace(in.eventRepo); repo != "" {
			top, err := d.repoTopR(ctx, r, repo)
			if err != nil {
				return nil, err
			}
			if main := mainCheckout(top); main != "" {
				top = main // a deploy event names the main checkout, as the report of an agent in a worktree does
			}
			s.Trigger.GetEvent().Repo = top
		}
		if in.catchUp {
			return nil, invalid("--catch-up is for a cron schedule")
		}
	} else {
		if strings.TrimSpace(in.eventHost) != "" {
			return nil, invalid("--event-host is for an event schedule, not a cron one")
		}
		s.Trigger = &v1.ScheduleTrigger{Trigger: &v1.ScheduleTrigger_Cron{Cron: &v1.ScheduleCron{
			Spec: strings.TrimSpace(in.cron), Timezone: strings.TrimSpace(in.tz)}}}
	}
	switch in.mode {
	case v1.ScheduleMode_SCHEDULE_MODE_RUN, v1.ScheduleMode_SCHEDULE_MODE_WORKER:
	default:
		return nil, invalid("give the mode: --mode run or --mode worker")
	}
	t := &v1.ScheduleTarget{
		Mode: in.mode, Repo: strings.TrimSpace(in.repo), Slug: strings.TrimSpace(in.slug), Cli: strings.TrimSpace(in.cli),
		Tier: strings.TrimSpace(in.tier), Model: strings.TrimSpace(in.model), Effort: strings.TrimSpace(in.effort),
		Task: strings.TrimSpace(in.task), Plan: in.plan, ExecTier: strings.TrimSpace(in.execTier),
		About: strings.TrimSpace(in.about), Mcp: in.mcp, Reviews: strings.TrimSpace(in.reviews), Risk: strings.TrimSpace(in.risk), Security: in.security, QuietDone: in.quietDone,
	}
	if t.Repo == "" {
		return nil, invalid("give the repo the agent works in (--repo)")
	}
	top, err := d.repoTopR(ctx, r, t.Repo)
	if err != nil {
		return nil, err
	}
	t.Repo = top
	if t.Task == "" {
		return nil, invalid("give the task the agent gets (--task)")
	}
	if t.Slug != "" && !slugRE.MatchString(t.Slug) {
		return nil, invalid("slug %q: lowercase letters, digits and dashes, at most 40", t.Slug)
	}
	if err := checkReviewBy(t.Reviews); err != nil {
		return nil, err
	}
	if err := checkReviewRisk(t.Reviews, t.Risk); err != nil {
		return nil, err
	}
	if t.Security && in.mode != v1.ScheduleMode_SCHEDULE_MODE_WORKER {
		return nil, invalid("--security marks a worker's PR: use it with --mode worker")
	}
	if t.QuietDone && in.mode != v1.ScheduleMode_SCHEDULE_MODE_WORKER {
		return nil, invalid("--quiet-done is for a worker's report to its lead: use it with --mode worker")
	}
	if t.Effort != "" && !validEffort(t.Effort) {
		return nil, invalid("effort %q: one of %s", t.Effort, strings.Join(settings.Efforts, ", "))
	}
	switch in.mode {
	case v1.ScheduleMode_SCHEDULE_MODE_RUN:
		t.Title = strings.Join(strings.Fields(in.title), " ")
		if t.Title == "" {
			return nil, invalid("give the run a title (--title)")
		}
		if r := []rune(t.Title); len(r) > maxRunTitle {
			t.Title = string(r[:maxRunTitle])
		}
		if strings.TrimSpace(in.runID) != "" {
			return nil, invalid("a RUN schedule starts its own run: leave --run-id out")
		}
	case v1.ScheduleMode_SCHEDULE_MODE_WORKER:
		t.RunId = strings.TrimSpace(in.runID)
		if t.RunId == "" {
			return nil, invalid("a WORKER schedule joins an existing run: give --run-id")
		}
		if t.Slug != "" {
			return nil, invalid("a WORKER schedule names each fire's worker itself: leave --slug out")
		}
		if t.About == "" {
			return nil, invalid("say what the worker is for (--about \"<one line>\")")
		}
		if t.Tier == "" && t.Model == "" {
			return nil, invalid("give the worker a tier (--tier) or a model (--model)")
		}
		run, err := r.GetRun(t.RunId)
		if errors.Is(err, store.ErrNotFound) {
			return nil, notFound("no run %q", t.RunId)
		}
		if err != nil {
			return nil, err
		}
		if run.Status != v1.RunStatus_RUN_STATUS_OPEN {
			return nil, failedPrecondition("run %s is closed", t.RunId)
		}
	}
	if t.ExecTier != "" && !t.Plan {
		return nil, invalid("--exec-tier goes with --plan")
	}
	if t.ExecTier != "" {
		if _, _, err := d.tierChain(r, orClaude(t.Cli), t.ExecTier); err != nil {
			return nil, err
		}
	}
	if t.Plan && t.Model != "" {
		return nil, invalid("a named model runs the whole task: --model and --plan do not go together")
	}
	limit := in.dailyLimit
	if limit < -1 {
		return nil, invalid("--daily-limit: 0 is the default, -1 is none, or a positive cap")
	}
	if limit == 0 {
		if in.event != v1.ScheduleEventKind_SCHEDULE_EVENT_KIND_UNSPECIFIED {
			limit = 10
		} else {
			limit = -1
		}
	}
	s.DailyLimit = limit
	s.Target = t
	if next, err := scheduleNextFire(s, now); err != nil {
		return nil, err
	} else if !next.IsZero() && s.Enabled {
		s.NextFireAt = timestamppb.New(next)
	}
	return s, nil
}

func scheduleInputOfCreate(m *v1.CreateScheduleRequest) scheduleInput {
	return scheduleInput{
		name: m.Name, disabled: m.Disabled, cron: m.Cron, tz: m.Timezone, event: m.Event,
		eventRepo: m.EventRepo, eventRun: m.EventRunId, eventHost: m.EventHost, mode: m.Mode, title: m.Title, runID: m.RunId,
		repo: m.Repo, slug: m.Slug, cli: m.Cli, tier: m.Tier, model: m.Model, effort: m.Effort, task: m.Task,
		plan: m.Plan, execTier: m.ExecTier, about: m.About, mcp: m.Mcp, reviews: m.Reviews, risk: m.Risk, security: m.Security,
		dailyLimit: m.DailyLimit, catchUp: m.CatchUp, quietDone: m.QuietDone,
	}
}

func scheduleInputOfUpdate(m *v1.UpdateScheduleRequest) scheduleInput {
	return scheduleInput{
		name: m.Name, disabled: m.Disabled, cron: m.Cron, tz: m.Timezone, event: m.Event,
		eventRepo: m.EventRepo, eventRun: m.EventRunId, eventHost: m.EventHost, mode: m.Mode, title: m.Title, runID: m.RunId,
		repo: m.Repo, slug: m.Slug, cli: m.Cli, tier: m.Tier, model: m.Model, effort: m.Effort, task: m.Task,
		plan: m.Plan, execTier: m.ExecTier, about: m.About, mcp: m.Mcp, reviews: m.Reviews, risk: m.Risk, security: m.Security,
		dailyLimit: m.DailyLimit, catchUp: m.CatchUp, quietDone: m.QuietDone,
	}
}

// CreateSchedule stores a schedule.
func (d *Daemon) CreateSchedule(ctx context.Context, req *connect.Request[v1.CreateScheduleRequest]) (*connect.Response[v1.CreateScheduleResponse], error) {
	if err := d.requireTrustedRoot(ctx); err != nil {
		return nil, err
	}
	actor := auth.ActorFrom(ctx)
	me, err := scheduleLead(ctx, d.store.Read(ctx))
	if err != nil {
		return nil, err
	}
	out := &v1.CreateScheduleResponse{}
	replayed, err := d.write(ctx, req.Msg.Meta, agentmeshv1connect.MeshServiceCreateScheduleProcedure, out, func(t *store.Tx) error {
		s, err := d.buildSchedule(ctx, t.Reader, scheduleInputOfCreate(req.Msg), t.Now())
		if err != nil {
			return err
		}
		if me != nil {
			s.Target.Repo = projectPath(s.Target.Repo) // not the lead's own worktree, which goes with it
		}
		if err := d.scheduleMayRun(t.Reader, me, s); err != nil {
			return err
		}
		if err := d.scheduleAgain(t.Reader, me, s); err != nil {
			return err
		}
		d.waitForYes(t.Reader, me, s)
		s.Id, s.CreatedBy, s.CreatedAt, s.UpdatedAt = ids.New("s", 10), actor, timestamppb.New(t.Now()), timestamppb.New(t.Now())
		if err := t.PutSchedule(s); err != nil {
			return err
		}
		out.Schedule = s
		return nil
	})
	if err == nil && !replayed {
		d.tellSchedule(ctx, me, out.Schedule, func(agent, name string) string { return say.Say("{agent} set up a repeated run: {name}", agent, name) })
	}
	return connect.NewResponse(out), err
}

// UpdateSchedule replaces a schedule's fields. Trigger, target and name are all needed, as on create.
func (d *Daemon) UpdateSchedule(ctx context.Context, req *connect.Request[v1.UpdateScheduleRequest]) (*connect.Response[v1.UpdateScheduleResponse], error) {
	if err := d.requireTrustedRoot(ctx); err != nil {
		return nil, err
	}
	actor := auth.ActorFrom(ctx)
	me, err := scheduleLead(ctx, d.store.Read(ctx))
	if err != nil {
		return nil, err
	}
	out := &v1.UpdateScheduleResponse{}
	replayed, err := d.write(ctx, req.Msg.Meta, agentmeshv1connect.MeshServiceUpdateScheduleProcedure, out, func(t *store.Tx) error {
		old, err := t.GetSchedule(req.Msg.Id)
		if err != nil {
			return err
		}
		if err := d.scheduleWrite(t.Reader, me, old); err != nil {
			return err
		}
		s, err := d.buildSchedule(ctx, t.Reader, scheduleInputOfUpdate(req.Msg), t.Now())
		if err != nil {
			return err
		}
		s.Id = old.Id
		s.CreatedBy, s.CreatedAt = old.CreatedBy, old.CreatedAt
		if me != nil {
			s.CreatedBy = actor // it fires with no more rights than who last wrote it
			s.Target.Repo = projectPath(s.Target.Repo)
		}
		if err := d.scheduleMayRun(t.Reader, me, s); err != nil {
			return err
		}
		if !s.Enabled {
			if s.OffBy, s.OffReason = old.OffBy, old.OffReason; old.Enabled {
				s.OffBy, s.OffReason = actor, ""
			}
		}
		d.waitForYes(t.Reader, me, s)
		s.UpdatedAt = timestamppb.New(t.Now())
		if err := t.PutSchedule(s); err != nil {
			return err
		}
		out.Schedule = s
		return nil
	})
	if err == nil && !replayed {
		d.tellSchedule(ctx, me, out.Schedule, func(agent, name string) string { return say.Say("{agent} changed a repeated run: {name}", agent, name) })
	}
	return connect.NewResponse(out), err
}

// ListSchedules lists every schedule with its newest firing.
func (d *Daemon) ListSchedules(ctx context.Context, req *connect.Request[v1.ListSchedulesRequest]) (*connect.Response[v1.ListSchedulesResponse], error) {
	if err := d.requireTrustedRoot(ctx); err != nil {
		return nil, err
	}
	r := d.store.Read(ctx)
	all, err := r.ListSchedules()
	if err != nil {
		return nil, err
	}
	me, err := scheduleLead(ctx, r)
	if err != nil {
		return nil, err
	}
	own := all[:0]
	for _, s := range all {
		if d.scheduleSeenBy(r, me, s) {
			own = append(own, s)
		}
	}
	all = own
	for _, s := range all {
		if last, err := r.LastScheduleRun(s.Id); err == nil {
			s.LastRun = last
		}
	}
	return connect.NewResponse(&v1.ListSchedulesResponse{Schedules: all}), nil
}

// GetSchedule returns one schedule with its newest firing.
func (d *Daemon) GetSchedule(ctx context.Context, req *connect.Request[v1.GetScheduleRequest]) (*connect.Response[v1.GetScheduleResponse], error) {
	if err := d.requireTrustedRoot(ctx); err != nil {
		return nil, err
	}
	r := d.store.Read(ctx)
	s, err := r.GetSchedule(req.Msg.Id)
	if err != nil {
		return nil, err
	}
	if me, err := scheduleLead(ctx, r); err != nil {
		return nil, err
	} else if !d.scheduleSeenBy(r, me, s) {
		return nil, denied("a lead reads the schedules of its own project and its own run")
	}
	if last, err := r.LastScheduleRun(s.Id); err == nil {
		s.LastRun = last
	}
	return connect.NewResponse(&v1.GetScheduleResponse{Schedule: s}), nil
}

// setScheduleEnabled is the shared body of Enable and Disable.
func (d *Daemon) setScheduleEnabled(ctx context.Context, meta *v1.RequestMeta, procedure string, id string, enabled bool) (*v1.Schedule, error) {
	if strings.TrimSpace(id) == "" {
		return nil, invalid("name the schedule (--id)")
	}
	actor := auth.ActorFrom(ctx)
	me, err := scheduleLead(ctx, d.store.Read(ctx))
	if err != nil {
		return nil, err
	}
	out := &v1.Schedule{}
	changed := false
	replayed, err := d.write(ctx, meta, procedure, out, func(t *store.Tx) error {
		s, err := t.GetSchedule(id)
		if err != nil {
			return err
		}
		if enabled {
			if err := d.scheduleWrite(t.Reader, me, s); err != nil {
				return err
			}
			if err := d.scheduleMayRun(t.Reader, me, s); err != nil {
				return err
			}
		} else if !d.scheduleSeenBy(t.Reader, me, s) {
			return denied("this schedule is another project's: its own lead switches it off")
		}
		changed = s.Enabled != enabled
		said := d.spokeSince(me, s)
		s.Enabled = enabled
		s.UpdatedAt = timestamppb.New(t.Now())
		if enabled {
			s.OffBy, s.OffReason = nil, ""
			next, err := scheduleNextFire(s, t.Now())
			if err != nil {
				return err
			}
			if !next.IsZero() {
				s.NextFireAt = timestamppb.New(next)
			}
			if !said && d.waitForYes(t.Reader, me, s) { // the user saying it in the lead's chat is their yes
				changed = false
			}
		} else if changed || isUser(t.Reader, actor) { // the user's off is kept over an agent's
			switchOff(s, actor, "")
		}
		if err := t.PutSchedule(s); err != nil {
			return err
		}
		proto.Merge(out, s)
		return nil
	})
	if err == nil && !replayed && changed {
		d.tellSchedule(ctx, me, out, func(agent, name string) string {
			if enabled {
				return say.Say("{agent} switched on a repeated run: {name}", agent, name)
			}
			return say.Say("{agent} switched off a repeated run: {name}", agent, name)
		})
	}
	return out, err
}

// EnableSchedule turns a schedule on, with its next fire from now.
func (d *Daemon) EnableSchedule(ctx context.Context, req *connect.Request[v1.EnableScheduleRequest]) (*connect.Response[v1.EnableScheduleResponse], error) {
	if err := d.requireTrustedRoot(ctx); err != nil {
		return nil, err
	}
	s, err := d.setScheduleEnabled(ctx, req.Msg.Meta, agentmeshv1connect.MeshServiceEnableScheduleProcedure, req.Msg.Id, true)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&v1.EnableScheduleResponse{Schedule: s}), nil
}

// DisableSchedule turns a schedule off. A fire under way is not cancelled.
func (d *Daemon) DisableSchedule(ctx context.Context, req *connect.Request[v1.DisableScheduleRequest]) (*connect.Response[v1.DisableScheduleResponse], error) {
	if err := d.requireTrustedRoot(ctx); err != nil && !d.endsOwnSchedule(ctx, req.Msg.Id) {
		return nil, err
	}
	s, err := d.setScheduleEnabled(ctx, req.Msg.Meta, agentmeshv1connect.MeshServiceDisableScheduleProcedure, req.Msg.Id, false)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&v1.DisableScheduleResponse{Schedule: s}), nil
}

// endsOwnSchedule reports whether the caller is the lead of a run this schedule started: it may stop it, once what it was
// looking for is found.
func (d *Daemon) endsOwnSchedule(ctx context.Context, id string) bool {
	a := auth.ActorFrom(ctx)
	if a.GetClass() != v1.ActorClass_ACTOR_CLASS_ROOT || id == "" {
		return false
	}
	run, err := d.store.Read(ctx).GetRun(a.RunId)
	return err == nil && run.ScheduleId == id
}

// DeleteSchedule removes a schedule and its history.
func (d *Daemon) DeleteSchedule(ctx context.Context, req *connect.Request[v1.DeleteScheduleRequest]) (*connect.Response[v1.DeleteScheduleResponse], error) {
	if err := d.requireTrustedRoot(ctx); err != nil {
		return nil, err
	}
	me, err := scheduleLead(ctx, d.store.Read(ctx))
	if err != nil {
		return nil, err
	}
	out := &v1.DeleteScheduleResponse{}
	var gone *v1.Schedule
	_, err = d.write(ctx, req.Msg.Meta, agentmeshv1connect.MeshServiceDeleteScheduleProcedure, out, func(t *store.Tx) error {
		s, err := t.GetSchedule(req.Msg.Id)
		if err != nil {
			return err
		}
		if err := d.scheduleWrite(t.Reader, me, s); err != nil {
			return err
		}
		gone = s
		return t.DeleteSchedule(req.Msg.Id)
	})
	if err == nil && me != nil && gone != nil {
		d.scheduleNotice(ctx, gone, say.Say("{agent} deleted a repeated run: {name}", me.Name, gone.Name), "")
	}
	return connect.NewResponse(out), err
}

// ListScheduleRuns lists a schedule's history, newest first.
func (d *Daemon) ListScheduleRuns(ctx context.Context, req *connect.Request[v1.ListScheduleRunsRequest]) (*connect.Response[v1.ListScheduleRunsResponse], error) {
	if err := d.requireTrustedRoot(ctx); err != nil {
		return nil, err
	}
	r := d.store.Read(ctx)
	if me, err := scheduleLead(ctx, r); err != nil {
		return nil, err
	} else if me != nil {
		s, err := r.GetSchedule(req.Msg.ScheduleId)
		if err != nil {
			return nil, err
		}
		if !d.scheduleSeenBy(r, me, s) {
			return nil, denied("a lead reads the schedules of its own project and its own run")
		}
	}
	runs, err := r.ScheduleRuns(req.Msg.ScheduleId, int(req.Msg.Limit))
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&v1.ListScheduleRunsResponse{Runs: runs}), nil
}

// scheduleLoop fires due cron slots and matches new events. It starts once the daemon is running, next to the other
// background passes.
func (d *Daemon) scheduleLoop(ctx context.Context) {
	d.reconcileSchedules(ctx)
	t := time.NewTicker(scheduleTick)
	defer t.Stop()
	for {
		d.schedulePass(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// schedulePass is one look at the due slots and the events since the last pass. Fires run one at a time, so a slow
// spawn never overlaps the next look.
func (d *Daemon) schedulePass(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	d.fireDueSchedules(ctx)
	d.fireScheduleEvents(ctx)
	if now := d.now(); now.Sub(d.schedClosed) >= time.Minute { // this loop alone reads and writes it
		d.schedClosed = now
		d.closeScheduledRunsPass(ctx)
	}
}

// fireDueSchedules fires every cron schedule whose slot is due. The slot is claimed before the spawn, so two passes
// (or a retry after a crash) cannot start the same fire twice.
func (d *Daemon) fireDueSchedules(ctx context.Context) {
	now := d.nowTime()
	due, err := d.store.Read(ctx).DueSchedules(now.UnixNano(), 100)
	if err != nil {
		d.log.Error("reading due schedules", "err", err)
		return
	}
	for _, s := range due {
		if ctx.Err() != nil {
			return
		}
		slot := s.NextFireAt.AsTime()
		fireKey := "cron-" + strconv.FormatInt(slot.Unix(), 10)
		next, err := scheduleNextFire(s, now)
		if err != nil {
			d.log.Error("next fire of a schedule", "schedule", s.Id, "err", err)
			continue
		}
		d.fireSchedule(ctx, s, fireKey, "cron "+slot.Format(time.RFC3339), next, nil)
	}
}

// fireScheduleEvents matches the events since the cursor against the enabled event schedules.
func (d *Daemon) fireScheduleEvents(ctx context.Context) {
	r := d.store.Read(ctx)
	cursorStr, err := r.Meta("schedules.event_seq")
	if errors.Is(err, store.ErrNotFound) {
		// A daemon that predates schedules has events it never triggered on: start from the newest.
		seq, _ := r.LastSeq()
		_ = d.store.Write(ctx, nil, "", func(t *store.Tx) error { return t.PutMeta("schedules.event_seq", strconv.FormatInt(seq, 10)) })
		return
	}
	if err != nil {
		return
	}
	cursor, _ := strconv.ParseInt(cursorStr, 10, 64)
	all, err := r.ListSchedules()
	if err != nil {
		return
	}
	var eventSchedules []*v1.Schedule
	for _, s := range all {
		if s.Enabled && s.GetTrigger().GetEvent() != nil {
			eventSchedules = append(eventSchedules, s)
		}
	}
	if len(eventSchedules) == 0 {
		if seq, err := r.LastSeq(); err == nil && seq > cursor {
			_ = d.store.Write(ctx, nil, "", func(t *store.Tx) error { return t.PutMeta("schedules.event_seq", strconv.FormatInt(seq, 10)) })
		}
		return
	}
	for {
		events, err := r.EventsAfter(cursor, "", 200)
		if err != nil || len(events) == 0 {
			return
		}
		for _, ev := range events {
			if ctx.Err() != nil {
				return
			}
			cursor = ev.Seq
			kind, detail, runID, repo := d.scheduleEventKind(r, ev)
			host := ev.GetDeployed().GetHost() // only a deploy names a host
			if kind == v1.ScheduleEventKind_SCHEDULE_EVENT_KIND_UNSPECIFIED {
				continue
			}
			scheduled := false // of a run a schedule started: a lead's schedule on it could start itself for ever
			if run, err := r.GetRun(runID); err == nil {
				scheduled = run.ScheduleId != ""
			}
			for _, s := range eventSchedules {
				if scheduled && leadMade(s) {
					continue
				}
				e := s.GetTrigger().GetEvent()
				if e.Kind != kind {
					continue
				}
				if e.RunId != "" && e.RunId != runID {
					continue
				}
				if e.Repo != "" && (repo == "" || filepath.Clean(e.Repo) != filepath.Clean(repo)) {
					continue
				}
				if e.Host != "" && e.Host != host {
					continue
				}
				d.fireSchedule(ctx, s, "event-"+strconv.FormatInt(ev.Seq, 10), detail, time.Time{}, ev)
			}
		}
		if len(events) < 200 {
			break
		}
	}
	_ = d.store.Write(ctx, nil, "", func(t *store.Tx) error { return t.PutMeta("schedules.event_seq", strconv.FormatInt(cursor, 10)) })
}

// scheduleEventKind reads what an event is for a schedule: its kind, a one-line detail, the run and the repo.
func (d *Daemon) scheduleEventKind(r store.Reader, ev *v1.Event) (v1.ScheduleEventKind, string, string, string) {
	switch p := ev.Payload.(type) {
	case *v1.Event_Deployed:
		return v1.ScheduleEventKind_SCHEDULE_EVENT_KIND_DEPLOYED, "deployed " + p.Deployed.Repo + " to " + p.Deployed.Host, ev.RunId, p.Deployed.Repo
	case *v1.Event_PullRequestChanged:
		pr := p.PullRequestChanged.GetPullRequest()
		if pr == nil {
			return v1.ScheduleEventKind_SCHEDULE_EVENT_KIND_UNSPECIFIED, "", "", ""
		}
		var repo string
		if a, err := r.GetAgent(ev.AgentId); err == nil {
			repo = a.Repo
		}
		if from := p.PullRequestChanged.GetFromState(); (from == "" || from == "unknown") && pr.State == "open" {
			return v1.ScheduleEventKind_SCHEDULE_EVENT_KIND_PR_OPENED, "pr_opened " + pr.Url, ev.RunId, repo
		}
		if p.PullRequestChanged.GetFromChecks() != "failing" && pr.Checks == "failing" {
			return v1.ScheduleEventKind_SCHEDULE_EVENT_KIND_CI_FAILED, "ci_failed " + pr.Url, ev.RunId, repo
		}
		return v1.ScheduleEventKind_SCHEDULE_EVENT_KIND_UNSPECIFIED, "", "", ""
	case *v1.Event_RunStopped:
		if _, idle := d.idleClosed.Load(ev.RunId); idle {
			return v1.ScheduleEventKind_SCHEDULE_EVENT_KIND_UNSPECIFIED, "", "", "" // closed for being forgotten, not finished
		}
		repo := ""
		if run, err := r.GetRun(ev.RunId); err == nil {
			if a, err := runLead(r, run.Id); err == nil && a != nil {
				repo = a.Repo
			}
		}
		return v1.ScheduleEventKind_SCHEDULE_EVENT_KIND_RUN_FINISHED, "run_finished " + ev.RunId, ev.RunId, repo
	case *v1.Event_MessageSent:
		m := p.MessageSent.GetMessage()
		if m == nil || m.Type != v1.MessageType_MESSAGE_TYPE_DONE || m.GetFrom().GetClass() != v1.ActorClass_ACTOR_CLASS_ROOT {
			return v1.ScheduleEventKind_SCHEDULE_EVENT_KIND_UNSPECIFIED, "", "", ""
		}
		lead, err := r.GetAgent(m.GetFrom().GetId())
		if err != nil || lead == nil {
			return v1.ScheduleEventKind_SCHEDULE_EVENT_KIND_UNSPECIFIED, "", "", ""
		}
		if _, ok := runQuiescent(r, lead.RunId, lead); !ok {
			return v1.ScheduleEventKind_SCHEDULE_EVENT_KIND_UNSPECIFIED, "", "", ""
		}
		return v1.ScheduleEventKind_SCHEDULE_EVENT_KIND_RUN_FINISHED, "run_finished " + lead.RunId, lead.RunId, lead.Repo
	}
	return v1.ScheduleEventKind_SCHEDULE_EVENT_KIND_UNSPECIFIED, "", "", ""
}

// runLead returns a run's lead (root) agent.
func runLead(r store.Reader, runID string) (*v1.Agent, error) {
	agents, err := r.ListAgents(runID)
	if err != nil {
		return nil, err
	}
	for _, a := range agents {
		if a.Role == v1.AgentRole_AGENT_ROLE_ROOT {
			return a, nil
		}
	}
	return nil, nil
}

// claimScheduleRun writes the DISPATCHING row and advances a cron schedule's next fire in one transaction. It returns
// the claimed row and the schedule as it was claimed, or nil when the fire is already claimed or refused and recorded.
// Every path prunes the history, and one that keeps the last 24 h (the rolling-day cap reads it).
func (d *Daemon) claimScheduleRun(ctx context.Context, s *v1.Schedule, fireKey, trigger string, next time.Time) (*v1.ScheduleRun, *v1.Schedule, error) {
	actor := s.CreatedBy
	if actor == nil {
		actor = &v1.Actor{Class: v1.ActorClass_ACTOR_CLASS_DEVICE, Id: "schedule-" + s.Id, Name: "schedule"}
	}
	run := &v1.ScheduleRun{Id: ids.New("sr", 10), ScheduleId: s.Id, FireKey: fireKey, Trigger: trigger,
		At: timestamppb.New(d.nowTime()), Status: v1.ScheduleRunStatus_SCHEDULE_RUN_STATUS_DISPATCHING}
	var claimed bool
	var fresh *v1.Schedule
	off := "" // why a lead's schedule was switched off here
	err := d.store.Write(ctx, actor, "", func(t *store.Tx) error {
		var err error
		fresh, err = t.GetSchedule(s.Id)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return nil // deleted meanwhile
			}
			return err
		}
		if !fresh.Enabled {
			return nil // disabled meanwhile
		}
		// skip records a refused fire, prunes the history and advances the slot.
		skip := func(status v1.ScheduleRunStatus, detail string) error {
			run.Status, run.Detail = status, detail
			if err := t.PutScheduleRun(run); err != nil && !errors.Is(err, store.ErrExists) {
				return err
			}
			if err := t.PruneScheduleRuns(fresh.Id, scheduleHistoryKeep, t.Now().Add(-24*time.Hour).UnixNano()); err != nil {
				return err
			}
			return d.advanceSchedule(t, fresh, next)
		}
		if leadMade(fresh) {
			if off = d.leadMayFire(t.Reader, fresh); off != "" {
				switchOff(fresh, meshActor, off)
				return skip(v1.ScheduleRunStatus_SCHEDULE_RUN_STATUS_SKIPPED, off+": the schedule is off")
			}
		}
		// A revoked creator device stops the schedule: record it once, turn it off, and do not fire again. A lead's run
		// schedule is the project's: it goes on when that lead is retired and has no token any more.
		if fresh.CreatedBy != nil && !(leadMade(fresh) && runMode(fresh)) {
			if ok, err := t.HasActiveToken(fresh.CreatedBy.Id); err == nil && !ok {
				switchOff(fresh, meshActor, fresh.CreatedBy.Name+", which set it up, is gone")
				return skip(v1.ScheduleRunStatus_SCHEDULE_RUN_STATUS_SKIPPED, "its creator device was revoked: the schedule is off")
			}
		}
		// A lead's schedule goes with the run it starts workers in (moveDutiesTx): one that no longer leads it starts none there.
		if by := fresh.CreatedBy; IsAgent(by.GetClass()) && fresh.GetTarget().GetMode() == v1.ScheduleMode_SCHEDULE_MODE_WORKER {
			if lead, err := d.runRoot(t.Reader, orDefault(fresh.Target.RunId, by.RunId)); err != nil || lead.Id != by.Id {
				switchOff(fresh, meshActor, by.Name+" does not lead the run any more")
				return skip(v1.ScheduleRunStatus_SCHEDULE_RUN_STATUS_SKIPPED, by.Name+" does not lead the run any more: the schedule is off")
			}
		}
		// The rolling-day cap.
		if fresh.DailyLimit >= 0 {
			n, err := t.CountScheduleStartsSince(fresh.Id, t.Now().Add(-24*time.Hour).UnixNano())
			if err != nil {
				return err
			}
			if n >= int(fresh.DailyLimit) {
				return skip(v1.ScheduleRunStatus_SCHEDULE_RUN_STATUS_SKIPPED_LIMIT,
					fmt.Sprintf("%d runs in the last 24 h (--daily-limit)", n))
			}
		}
		// One at a time: while the last fire is still at work, a slot is skipped. The check reads the newest row that
		// started something, not the newest row, which may be a skip.
		if busy := scheduleBusy(t.Reader, fresh); busy != "" {
			return skip(v1.ScheduleRunStatus_SCHEDULE_RUN_STATUS_SKIPPED_OVERLAP, busy)
		}
		if leadMade(fresh) { // last, so a slot that starts nothing isn't counted
			daily, err := d.settingInt(t.Reader, "schedules.leads_daily")
			if err != nil {
				return err
			}
			if n, ok, err := takeDaily(t, "schedules.lead_starts:"+projectPath(fresh.GetTarget().GetRepo()), daily); err != nil {
				return err
			} else if !ok {
				return skip(v1.ScheduleRunStatus_SCHEDULE_RUN_STATUS_SKIPPED_LIMIT,
					fmt.Sprintf("%d starts by leads' schedules in this project in the last 24 h (`schedules.leads_daily`)", n))
			}
		}
		if err := t.PutScheduleRun(run); err != nil {
			if errors.Is(err, store.ErrExists) {
				return nil // already claimed
			}
			return err
		}
		claimed = true
		if err := t.PruneScheduleRuns(fresh.Id, scheduleHistoryKeep, t.Now().Add(-24*time.Hour).UnixNano()); err != nil {
			return err
		}
		return d.advanceSchedule(t, fresh, next)
	})
	if err == nil && off != "" {
		d.tellSwitchedOff(ctx, fresh)
	}
	if err != nil || !claimed {
		return nil, nil, err
	}
	return run, fresh, nil
}

// advanceSchedule stores a cron schedule's next fire (the zero time, or a disabled schedule, leaves it unset).
func (d *Daemon) advanceSchedule(t *store.Tx, s *v1.Schedule, next time.Time) error {
	if next.IsZero() || !s.Enabled {
		s.NextFireAt = nil
	} else {
		s.NextFireAt = timestamppb.New(next)
	}
	return t.PutSchedule(s)
}

// scheduledPeak is the peak window a fire's spawn would be refused for, zero when it would not be. It makes the
// pick SpawnAgent will: the lead chain for a run that names no tier, else the tier's chain on the CLI it would use.
func (d *Daemon) scheduledPeak(ctx context.Context, r store.Reader, t *v1.ScheduleTarget) peakChoice {
	role := v1.AgentRole_AGENT_ROLE_WORKER
	if t.Mode == v1.ScheduleMode_SCHEDULE_MODE_RUN {
		role = v1.AgentRole_AGENT_ROLE_ROOT
		if t.Tier == "" {
			return d.leadChoice(ctx, r, "", t.Repo, t.GetCli(), t.Effort, nil, "", "", "").Peak
		}
	}
	if t.Tier == "" {
		return peakChoice{} // a worker with no tier or model is refused whatever the hour
	}
	ui := spawnWork(ctx, role, &v1.SpawnAgentRequest{Task: t.Task, Plan: t.Plan}).isUI()
	kind := t.GetCli()
	if kind == "" {
		var err error
		if kind, err = d.defaultKindForJob(r, t.RunId, t.Repo, "", spawnCLIJob(role, t.Plan, ui), t.Tier, t.ExecTier); err != nil {
			return peakChoice{}
		}
	}
	d.warmOpenCodeModels(ctx, kind)
	var freeOff, freeRepo string
	if kind == opencode.Kind {
		if top, err := d.repoTopR(ctx, r, t.Repo); err == nil {
			freeRepo, freeOff = top, d.freeModelsOff(r, top)
		}
	}
	ln := d.leanFor(r, t.RunId, freeRepo)
	model, _, _, _, err := d.pickInJobNote(r, freeRepo, freeOff, kind, t.Tier, "", t.Effort, "", "the scheduled agent", false,
		effortJobOf(roleEnvName(role), t.Plan, t.Tier, ui, ""), "", ln)
	if err != nil {
		return peakChoice{}
	}
	return d.peakOf(r, kind, model)
}

// fireSchedule claims a fire and starts what it says, recording the outcome. trigger is the history line; event is
// set for an event fire.
func (d *Daemon) fireSchedule(ctx context.Context, s *v1.Schedule, fireKey, trigger string, next time.Time, event *v1.Event) {
	// Peak-window deferral (cron only): an unnamed schedule whose pick is in a peak window because nothing else can
	// run it waits unclaimed, instead of starting at peak prices. The slot is remembered (`schedDeferred`) the first
	// time it is seen: later ticks recheck only that candidate's peak (no re-rank, no log line per second) and the
	// slot fires late, once, when the window ends — intermediate cron slots in between are passed by the usual advance
	// from now, as for a slot missed while the daemon was busy. A restart forgets the memory and logs once again.
	if event == nil {
		t := s.GetTarget()
		if t.GetModel() == "" {
			r := d.store.Read(ctx)
			key := s.Id + "|" + fireKey
			if v, ok := d.schedDeferred.Load(key); ok {
				if cli, model, cut := strings.Cut(v.(string), "/"); cut && d.peakNow(r, cli, model, d.nowTime()) {
					return
				}
				d.schedDeferred.Delete(key)
				d.log.Info("schedule peak deferral ended: firing the waited slot late", "schedule", s.Id, "trigger", trigger)
			} else {
				peak := d.scheduledPeak(ctx, r, t)
				if peak.ok() {
					d.schedDeferred.Store(key, peak.kind+"/"+peak.model)
					d.log.Info("schedule deferred: nothing but a model in a peak window can run it", "schedule", s.Id, "pick", peak.kind+"/"+peak.model)
					return
				}
			}
		}
	}
	// With no room for an agent a cron slot waits unclaimed, as in a peak window, and fires late.
	if m := s.GetTarget().GetMode(); event == nil && (m == v1.ScheduleMode_SCHEDULE_MODE_RUN || m == v1.ScheduleMode_SCHEDULE_MODE_WORKER) &&
		!d.roomFor(d.store.Read(ctx), "a scheduled agent", nil) {
		return
	}
	run, fresh, err := d.claimScheduleRun(ctx, s, fireKey, trigger, next)
	if err != nil || run == nil {
		if err != nil {
			d.log.Error("claiming a schedule fire", "schedule", s.Id, "err", err)
		}
		return
	}
	s = fresh // as the claim checked it: its creator may have changed since it was listed
	if event != nil {
		run.Detail = trigger
	}
	status, detail, runID, agentID := d.executeSchedule(ctx, s, fireKey)
	run.Status, run.Detail, run.RunId, run.AgentId = status, detail, runID, agentID
	off := false
	if err := d.store.Write(ctx, s.CreatedBy, "", func(t *store.Tx) error {
		if err := t.UpdateScheduleRun(run); err != nil {
			return err
		}
		if status == v1.ScheduleRunStatus_SCHEDULE_RUN_STATUS_FAILED && leadMade(s) && failedInARow(t.Reader, s) {
			cur, err := t.GetSchedule(s.Id)
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				return err
			}
			if err == nil && cur.Enabled {
				switchOff(cur, meshActor, fmt.Sprintf("it failed %d times in a row: %s", scheduleFailuresMax, firstLine(detail)))
				if err := t.PutSchedule(cur); err != nil {
					return err
				}
				s, off = cur, true
			}
		}
		return t.PruneScheduleRuns(s.Id, scheduleHistoryKeep, t.Now().Add(-24*time.Hour).UnixNano())
	}); err == nil && off {
		d.tellSwitchedOff(ctx, s)
	}
}

// tellSwitchedOff tells the user, and the lead that set it up, that the daemon switched a schedule off.
func (d *Daemon) tellSwitchedOff(ctx context.Context, s *v1.Schedule) {
	d.scheduleNotice(ctx, s, say.Say("A repeated run was switched off: {name}", s.Name), s.OffReason)
	if a, err := d.store.Read(ctx).GetAgent(s.CreatedBy.GetId()); err == nil {
		d.tellRoot(a, fmt.Sprintf("[mesh schedule] %s (%s) is switched off: %s. Put it right and switch it on: `mesh schedule enable --id %s`.", s.Name, s.Id, s.OffReason, s.Id))
	}
}

// executeSchedule starts the run or agent a schedule names, as its creator: a device, or the lead that last wrote it.
func (d *Daemon) executeSchedule(ctx context.Context, s *v1.Schedule, fireKey string) (v1.ScheduleRunStatus, string, string, string) {
	actor := s.CreatedBy
	if actor == nil {
		return v1.ScheduleRunStatus_SCHEDULE_RUN_STATUS_FAILED, "the schedule has no creator", "", ""
	}
	actx := auth.WithActor(ctx, actor)
	t := s.GetTarget()
	if IsAgent(actor.Class) && t.GetMode() == v1.ScheduleMode_SCHEDULE_MODE_WORKER {
		actx = context.WithValue(actx, asLeadCtxKey{}, asLead{run: orDefault(t.RunId, actor.RunId), lead: actor.Id}) // asked again in the spawn's write
	}
	slug := t.Slug
	if slug == "" {
		slug = scheduleSlug(s.Name)
		if t.Mode == v1.ScheduleMode_SCHEDULE_MODE_WORKER {
			// A worker schedule that fires again into the same run needs a new name each time.
			suffix := strconv.FormatInt(d.nowTime().Unix(), 36)
			if room := 40 - len(suffix) - 1; len(slug) > room {
				slug = slug[:room]
			}
			slug = strings.Trim(slug, "-") + "-" + suffix
		}
	}
	meta := func(kind string) *v1.RequestMeta {
		return &v1.RequestMeta{MutationId: "schedule-" + s.Id + "-" + fireKey + "-" + kind}
	}
	runID, task := t.RunId, t.Task
	if t.Mode == v1.ScheduleMode_SCHEDULE_MODE_RUN {
		var from *v1.Run // what the user set for the run it was set up in holds for what that run repeats
		if IsAgent(actor.Class) {
			var err error
			if from, err = d.store.Read(ctx).GetRun(actor.RunId); err != nil {
				return v1.ScheduleRunStatus_SCHEDULE_RUN_STATUS_FAILED, "the run it was set up in can't be read: " + err.Error(), "", ""
			}
		}
		res, err := d.startRun(actx, connect.NewRequest(&v1.StartRunRequest{Meta: meta("run"), Title: t.Title}), func(run *v1.Run) {
			run.ScheduleId = s.Id
			if from != nil {
				run.Unattended, run.ByAgent = true, true
				run.Autonomy, run.Mode, run.Pace, run.Language = from.Autonomy, from.Mode, from.Pace, from.Language
			}
		})
		if err != nil {
			return scheduleFireError(err)
		}
		runID = res.Msg.Run.Id
		if IsAgent(actor.Class) {
			actx = asStarter(ctx, actor, runID)
			task = leadsWords(fmt.Sprintf("The schedule %q (%s) started this run; nobody is watching it. Tell the user what is worth reading with `mesh send user --type notify`; when the schedule has nothing left to do, end it with `mesh schedule disable --id %s`.", s.Name, s.Id, s.Id), actor.Name, task)
		}
	}
	actx = context.WithValue(actx, scheduledCtxKey{}, s.Id)
	spawn := &v1.SpawnAgentRequest{
		Meta: meta("agent"), RunId: runID, Repo: t.Repo, Slug: slug, Role: v1.AgentRole_AGENT_ROLE_ROOT,
		Kind: t.Cli, Model: t.Model, Effort: t.Effort, Task: task, Tier: t.Tier, Plan: t.Plan,
		ExecTier: t.ExecTier, About: t.About, Mcp: t.Mcp, Reviews: t.Reviews, Risk: t.Risk, Security: t.Security,
	}
	if t.Mode == v1.ScheduleMode_SCHEDULE_MODE_WORKER {
		spawn.Role = v1.AgentRole_AGENT_ROLE_WORKER
	}
	res, err := d.SpawnAgent(withDaemonPick(actx), connect.NewRequest(spawn)) // a schedule's stored pick, named when it was made
	if err != nil {
		if t.Mode == v1.ScheduleMode_SCHEDULE_MODE_RUN {
			// The run has no agent: stop it rather than leave an empty one in the list.
			_, _, _ = d.stopRun(auth.WithActor(ctx, meshdActor), connect.NewRequest(&v1.StopRunRequest{Meta: &v1.RequestMeta{}, RunId: runID}), false)
		}
		status, detail, _, _ := scheduleFireError(err)
		return status, detail, runID, ""
	}
	return v1.ScheduleRunStatus_SCHEDULE_RUN_STATUS_STARTED, "", res.Msg.Agent.RunId, res.Msg.Agent.Id
}

// scheduleFireError maps a spawn refusal to the history status.
func scheduleFireError(err error) (v1.ScheduleRunStatus, string, string, string) {
	detail := err.Error()
	switch connect.CodeOf(err) {
	case connect.CodeResourceExhausted:
		// The reserve guard names its setting ("quota_stop", "quota_reviews_only") or says "reserve"; the cap and
		// the memory floor do not (and the memory guard's message always carries a percentage).
		if strings.Contains(detail, "quota") || strings.Contains(detail, "reserve") {
			return v1.ScheduleRunStatus_SCHEDULE_RUN_STATUS_SKIPPED_RESERVE, detail, "", ""
		}
		return v1.ScheduleRunStatus_SCHEDULE_RUN_STATUS_SKIPPED_CAP, detail, "", ""
	case connect.CodeFailedPrecondition:
		if strings.Contains(detail, "closed") || strings.Contains(detail, "stopped") {
			return v1.ScheduleRunStatus_SCHEDULE_RUN_STATUS_SKIPPED, detail, "", ""
		}
	}
	return v1.ScheduleRunStatus_SCHEDULE_RUN_STATUS_FAILED, detail, "", ""
}

// reconcileSchedules settles a fire the daemon died in and repairs every enabled cron's next fire on start.
func (d *Daemon) reconcileSchedules(ctx context.Context) {
	r := d.store.Read(ctx)
	open, err := r.DispatchingScheduleRuns()
	if err != nil {
		d.log.Error("reading unfinished schedule fires", "err", err)
	}
	for _, run := range open {
		s, err := r.GetSchedule(run.ScheduleId)
		if err != nil {
			continue
		}
		creator := s.CreatedBy
		mutationID := "schedule-" + s.Id + "-" + run.FireKey + "-agent"
		if creator != nil {
			if _, resp, err := r.Mutation(creator.Id, mutationID); err == nil {
				out := &v1.SpawnAgentResponse{}
				if proto.Unmarshal(resp, out) == nil {
					run.Status, run.RunId, run.AgentId = v1.ScheduleRunStatus_SCHEDULE_RUN_STATUS_STARTED, out.Agent.GetRunId(), out.Agent.GetId()
					_ = d.store.Write(ctx, creator, "", func(t *store.Tx) error { return t.UpdateScheduleRun(run) })
					continue
				}
			}
			// The run was created and its agent never was: the daemon stopped between the two writes. Stop the
			// empty run it left open, then mark the fire interrupted.
			if _, resp, err := r.Mutation(creator.Id, "schedule-"+s.Id+"-"+run.FireKey+"-run"); err == nil {
				out := &v1.StartRunResponse{}
				if proto.Unmarshal(resp, out) == nil && out.Run != nil {
					if agents, err := r.ListAgents(out.Run.Id); err == nil && len(agents) == 0 {
						_, _, _ = d.stopRun(auth.WithActor(ctx, meshdActor), connect.NewRequest(&v1.StopRunRequest{Meta: &v1.RequestMeta{}, RunId: out.Run.Id}), false)
					}
					run.RunId = out.Run.Id
				}
			}
		}
		run.Status, run.Detail = v1.ScheduleRunStatus_SCHEDULE_RUN_STATUS_INTERRUPTED, "the daemon stopped before the outcome was recorded"
		_ = d.store.Write(ctx, creator, "", func(t *store.Tx) error { return t.UpdateScheduleRun(run) })
	}
	all, err := r.ListSchedules()
	if err != nil {
		return
	}
	now := d.nowTime()
	for _, s := range all {
		if !s.Enabled || s.GetTrigger().GetCron() == nil {
			continue
		}
		next := s.NextFireAt.AsTime()
		if s.NextFireAt == nil || next.IsZero() {
			n, err := scheduleNextFire(s, now)
			if err != nil {
				continue
			}
			_ = d.store.Write(ctx, s.CreatedBy, "", func(t *store.Tx) error { return d.advanceSchedule(t, s, n) })
			continue
		}
		if !next.After(now) {
			// A slot passed while the daemon was down: fired once late only when the schedule asked for it,
			// otherwise recorded as missed once and moved on.
			if s.CatchUp {
				n, _ := scheduleNextFire(s, now)
				d.fireSchedule(ctx, s, "cron-"+strconv.FormatInt(next.Unix(), 10), "cron "+next.Format(time.RFC3339)+" (late)", n, nil)
				continue
			}
			n, err := scheduleNextFire(s, now)
			if err != nil {
				continue
			}
			run := &v1.ScheduleRun{Id: ids.New("sr", 10), ScheduleId: s.Id, FireKey: "cron-" + strconv.FormatInt(next.Unix(), 10),
				Trigger: "cron " + next.Format(time.RFC3339) + " (missed)", At: timestamppb.New(now),
				Status: v1.ScheduleRunStatus_SCHEDULE_RUN_STATUS_SKIPPED_MISSED, Detail: "the daemon was down"}
			_ = d.store.Write(ctx, s.CreatedBy, "", func(t *store.Tx) error {
				if err := t.PutScheduleRun(run); err != nil && !errors.Is(err, store.ErrExists) {
					return err
				}
				return d.advanceSchedule(t, s, n)
			})
		}
	}
}
