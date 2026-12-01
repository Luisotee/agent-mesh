package daemon_test

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

func createSchedule(t *testing.T, w *reopenWorld, req *v1.CreateScheduleRequest) *v1.Schedule {
	t.Helper()
	res, err := w.device.Mesh.CreateSchedule(context.Background(), connect.NewRequest(req))
	if err != nil {
		t.Fatal(err)
	}
	return res.Msg.Schedule
}

func getSchedule(t *testing.T, w *reopenWorld, id string) *v1.Schedule {
	t.Helper()
	res, err := w.device.Mesh.GetSchedule(context.Background(), connect.NewRequest(&v1.GetScheduleRequest{Id: id}))
	if err != nil {
		t.Fatal(err)
	}
	return res.Msg.Schedule
}

// makeDue moves a cron schedule's next fire into the past, as a tick would find it.
func makeDue(t *testing.T, w *reopenWorld, id string) { makeDueBy(t, w, id, time.Minute) }

// makeDueBy is makeDue with the slot a given distance back, so two fires in one test are two distinct slots.
func makeDueBy(t *testing.T, w *reopenWorld, id string, back time.Duration) {
	t.Helper()
	err := w.d.Store().Write(context.Background(), nil, "", func(tx *store.Tx) error {
		s, err := tx.GetSchedule(id)
		if err != nil {
			return err
		}
		s.NextFireAt = timestamppb.New(time.Now().Add(-back))
		return tx.PutSchedule(s)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func scheduleRuns(t *testing.T, w *reopenWorld, id string) []*v1.ScheduleRun {
	t.Helper()
	res, err := w.device.Mesh.ListScheduleRuns(context.Background(), connect.NewRequest(&v1.ListScheduleRunsRequest{ScheduleId: id}))
	if err != nil {
		t.Fatal(err)
	}
	return res.Msg.Runs
}

func TestScheduleCronStartsARun(t *testing.T) {
	t.Parallel()
	w := startReopen(t)
	repo := gitRepo(t)
	s := createSchedule(t, w, &v1.CreateScheduleRequest{
		Name: "nightly", Cron: "* * * * *", Mode: v1.ScheduleMode_SCHEDULE_MODE_RUN,
		Title: "nightly check", Repo: repo, Task: "check the shop", Cli: "claude", Tier: "mid",
	})
	if s.NextFireAt == nil {
		t.Fatal("a cron schedule has no next fire")
	}
	makeDue(t, w, s.Id)
	w.d.SchedulePass(context.Background())

	s = getSchedule(t, w, s.Id)
	if s.LastRun == nil || s.LastRun.Status != v1.ScheduleRunStatus_SCHEDULE_RUN_STATUS_STARTED {
		t.Fatalf("last run = %v, want started", s.LastRun)
	}
	runID, agentID := s.LastRun.RunId, s.LastRun.AgentId
	if runID == "" || agentID == "" {
		t.Fatalf("started without a run and agent: %v", s.LastRun)
	}
	run, err := w.device.Mesh.ListRuns(context.Background(), connect.NewRequest(&v1.ListRunsRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range run.Msg.Runs {
		if r.Id == runID && r.Title == "nightly check" {
			found = true
		}
	}
	if !found {
		t.Fatalf("run %s (%q) is not in the list", runID, "nightly check")
	}
	agents, err := w.device.Mesh.ListAgents(context.Background(), connect.NewRequest(&v1.ListAgentsRequest{RunId: runID}))
	if err != nil {
		t.Fatal(err)
	}
	if len(agents.Msg.Agents) != 1 || agents.Msg.Agents[0].Id != agentID || agents.Msg.Agents[0].Role != v1.AgentRole_AGENT_ROLE_ROOT {
		t.Fatalf("agents of the scheduled run = %v", agents.Msg.Agents)
	}

	// A second slot while the run is still open is skipped, not stacked (a slot a minute further back, so it is
	// not the same claimed fire key).
	makeDueBy(t, w, s.Id, 2*time.Minute)
	w.d.SchedulePass(context.Background())
	s = getSchedule(t, w, s.Id)
	if s.LastRun.Status != v1.ScheduleRunStatus_SCHEDULE_RUN_STATUS_SKIPPED_OVERLAP {
		t.Fatalf("second slot = %v, want skipped_overlap", s.LastRun.Status)
	}
	// A third slot after a skip row must still see the open run (the skip row has no run id).
	makeDueBy(t, w, s.Id, 3*time.Minute)
	w.d.SchedulePass(context.Background())
	s = getSchedule(t, w, s.Id)
	if s.LastRun.Status != v1.ScheduleRunStatus_SCHEDULE_RUN_STATUS_SKIPPED_OVERLAP {
		t.Fatalf("third slot = %v, want skipped_overlap", s.LastRun.Status)
	}

	// Disabled: no fire at all.
	if _, err := w.device.Mesh.DisableSchedule(context.Background(), connect.NewRequest(&v1.DisableScheduleRequest{Id: s.Id})); err != nil {
		t.Fatal(err)
	}
	makeDue(t, w, s.Id)
	before := len(scheduleRuns(t, w, s.Id))
	w.d.SchedulePass(context.Background())
	if after := len(scheduleRuns(t, w, s.Id)); after != before {
		t.Fatalf("a disabled schedule fired: %d runs, want %d", after, before)
	}
}

func TestScheduleEventStartsARun(t *testing.T) {
	t.Parallel()
	w := startReopen(t)
	repo := gitRepo(t)
	// The event cursor starts at the newest event of a host that never had one.
	w.d.SchedulePass(context.Background())

	run := startRun(t, w.device.Mesh, "pr source")
	root, err := w.device.Mesh.SpawnAgent(context.Background(), connect.NewRequest(&v1.SpawnAgentRequest{
		RunId: run.Id, Repo: repo, Slug: "lead", Role: v1.AgentRole_AGENT_ROLE_ROOT, Tier: "strong", About: "test lead"}))
	if err != nil {
		t.Fatal(err)
	}
	lead := root.Msg.Agent
	w.waitState(lead.Id, v1.AgentState_AGENT_STATE_IDLE)
	s := createSchedule(t, w, &v1.CreateScheduleRequest{
		Name: "on-pr", Event: v1.ScheduleEventKind_SCHEDULE_EVENT_KIND_PR_OPENED, EventRepo: repo,
		Mode: v1.ScheduleMode_SCHEDULE_MODE_RUN, Title: "review the PR", Repo: repo,
		Task: "review it", Cli: "claude", Tier: "mid",
	})
	err = w.d.Store().Write(context.Background(), &v1.Actor{Class: v1.ActorClass_ACTOR_CLASS_DEVICE, Id: "test"},
		"", func(tx *store.Tx) error {
			_, err := tx.AppendEvent(&v1.Event{RunId: run.Id, AgentId: lead.Id,
				Payload: &v1.Event_PullRequestChanged{PullRequestChanged: &v1.PullRequestChanged{
					PullRequest: &v1.PullRequest{Url: "https://github.com/o/r/pull/7", Number: 7, State: "open", Checks: "pending"}}}})
			return err
		})
	if err != nil {
		t.Fatal(err)
	}
	w.d.SchedulePass(context.Background())
	s = getSchedule(t, w, s.Id)
	if s.LastRun == nil || s.LastRun.Status != v1.ScheduleRunStatus_SCHEDULE_RUN_STATUS_STARTED {
		t.Fatalf("event fire = %v, want started", s.LastRun)
	}

	// The same event is not fired twice on a retried pass.
	before := len(scheduleRuns(t, w, s.Id))
	w.d.SchedulePass(context.Background())
	if after := len(scheduleRuns(t, w, s.Id)); after != before {
		t.Fatalf("the event fired again: %d runs, want %d", after, before)
	}
}

func TestScheduleRevokedCreatorStops(t *testing.T) {
	t.Parallel()
	w := startReopen(t)
	repo := gitRepo(t)
	s := createSchedule(t, w, &v1.CreateScheduleRequest{
		Name: "revoked", Cron: "* * * * *", Mode: v1.ScheduleMode_SCHEDULE_MODE_RUN,
		Title: "never", Repo: repo, Task: "nothing", Cli: "claude", Tier: "mid",
	})
	err := w.d.Store().Write(context.Background(), nil, "", func(tx *store.Tx) error {
		fresh, err := tx.GetSchedule(s.Id)
		if err != nil {
			return err
		}
		fresh.CreatedBy = &v1.Actor{Class: v1.ActorClass_ACTOR_CLASS_DEVICE, Id: "dev-gone", Name: "gone"}
		fresh.NextFireAt = timestamppb.New(time.Now().Add(-time.Minute))
		return tx.PutSchedule(fresh)
	})
	if err != nil {
		t.Fatal(err)
	}
	w.d.SchedulePass(context.Background())
	s = getSchedule(t, w, s.Id)
	if s.LastRun == nil || s.LastRun.Status != v1.ScheduleRunStatus_SCHEDULE_RUN_STATUS_SKIPPED ||
		!strings.Contains(s.LastRun.Detail, "revoked") {
		t.Fatalf("revoked creator fire = %v, want skipped/revoked", s.LastRun)
	}
}

func TestScheduleReconcile(t *testing.T) {
	t.Parallel()
	w := startReopen(t)
	repo := gitRepo(t)
	s := createSchedule(t, w, &v1.CreateScheduleRequest{
		Name: "reconcile", Cron: "0 3 * * *", Mode: v1.ScheduleMode_SCHEDULE_MODE_RUN,
		Title: "later", Repo: repo, Task: "nothing", Cli: "claude", Tier: "mid",
	})
	// A fire the daemon died in, with no stored spawn response: interrupted.
	run := &v1.ScheduleRun{Id: "sr_interrupted", ScheduleId: s.Id, FireKey: "cron-1", Trigger: "cron",
		At: timestamppb.New(time.Now().Add(-time.Hour)), Status: v1.ScheduleRunStatus_SCHEDULE_RUN_STATUS_DISPATCHING}
	err := w.d.Store().Write(context.Background(), nil, "", func(tx *store.Tx) error { return tx.PutScheduleRun(run) })
	if err != nil {
		t.Fatal(err)
	}
	// A slot missed while the daemon was down (no catch_up): recorded once and moved on.
	err = w.d.Store().Write(context.Background(), nil, "", func(tx *store.Tx) error {
		fresh, err := tx.GetSchedule(s.Id)
		if err != nil {
			return err
		}
		fresh.NextFireAt = timestamppb.New(time.Now().Add(-2 * time.Hour))
		return tx.PutSchedule(fresh)
	})
	if err != nil {
		t.Fatal(err)
	}
	w.d.ScheduleReconcile(context.Background())
	runs := scheduleRuns(t, w, s.Id)
	statuses := map[v1.ScheduleRunStatus]int{}
	for _, r := range runs {
		statuses[r.Status]++
	}
	if statuses[v1.ScheduleRunStatus_SCHEDULE_RUN_STATUS_INTERRUPTED] != 1 {
		t.Fatalf("statuses = %v, want one interrupted", statuses)
	}
	if statuses[v1.ScheduleRunStatus_SCHEDULE_RUN_STATUS_SKIPPED_MISSED] != 1 {
		t.Fatalf("statuses = %v, want one skipped_missed", statuses)
	}
	s = getSchedule(t, w, s.Id)
	if s.NextFireAt == nil || !s.NextFireAt.AsTime().After(time.Now()) {
		t.Fatalf("next fire = %v, want in the future", s.NextFireAt)
	}
}

// The CLI's path resolution must leave a remote repo alone; the local one still resolves. This pins the documented
// exception `--host` makes to the (path) rule.
func TestScheduleRunListIsNewestFirst(t *testing.T) {
	t.Parallel()
	w := startReopen(t)
	repo := gitRepo(t)
	s := createSchedule(t, w, &v1.CreateScheduleRequest{
		Name: "history", Cron: "* * * * *", Mode: v1.ScheduleMode_SCHEDULE_MODE_RUN,
		Title: "h", Repo: repo, Task: "t", Cli: "claude", Tier: "mid",
	})
	for i := 0; i < 3; i++ {
		run := &v1.ScheduleRun{Id: "sr_" + strconv.Itoa(i), ScheduleId: s.Id, FireKey: "k" + strconv.Itoa(i),
			Trigger: "cron", At: timestamppb.New(time.Now().Add(time.Duration(i) * time.Minute)),
			Status: v1.ScheduleRunStatus_SCHEDULE_RUN_STATUS_SKIPPED}
		if err := w.d.Store().Write(context.Background(), nil, "", func(tx *store.Tx) error { return tx.PutScheduleRun(run) }); err != nil {
			t.Fatal(err)
		}
	}
	runs := scheduleRuns(t, w, s.Id)
	if len(runs) != 3 || runs[0].Id != "sr_2" || runs[2].Id != "sr_0" {
		t.Fatalf("history order = %v", runs)
	}
}

// A WORKER schedule joins the open run it names, and its rolling-day cap stops a second fire.
func TestScheduleWorkerAndDailyLimit(t *testing.T) {
	t.Parallel()
	w := startReopen(t)
	repo := gitRepo(t)
	run := startRun(t, w.device.Mesh, "worker home")
	limit := int32(1)
	s := createSchedule(t, w, &v1.CreateScheduleRequest{
		Name: "hourly audit", Cron: "* * * * *", Mode: v1.ScheduleMode_SCHEDULE_MODE_WORKER,
		RunId: run.Id, Repo: repo, Task: "audit it", Cli: "claude", Tier: "mid", About: "audit", DailyLimit: limit,
	})
	makeDue(t, w, s.Id)
	w.d.SchedulePass(context.Background())
	s = getSchedule(t, w, s.Id)
	if s.LastRun == nil || s.LastRun.Status != v1.ScheduleRunStatus_SCHEDULE_RUN_STATUS_STARTED || s.LastRun.RunId != run.Id {
		t.Fatalf("worker fire = %v, want started in %s", s.LastRun, run.Id)
	}
	agents, err := w.device.Mesh.ListAgents(context.Background(), connect.NewRequest(&v1.ListAgentsRequest{RunId: run.Id}))
	if err != nil {
		t.Fatal(err)
	}
	if len(agents.Msg.Agents) != 1 || agents.Msg.Agents[0].Id != s.LastRun.AgentId || agents.Msg.Agents[0].Role != v1.AgentRole_AGENT_ROLE_WORKER {
		t.Fatalf("agents of the run = %v", agents.Msg.Agents)
	}
	makeDueBy(t, w, s.Id, 2*time.Minute)
	w.d.SchedulePass(context.Background())
	s = getSchedule(t, w, s.Id)
	if s.LastRun.Status != v1.ScheduleRunStatus_SCHEDULE_RUN_STATUS_SKIPPED_LIMIT {
		t.Fatalf("second fire = %v, want skipped_limit", s.LastRun.Status)
	}
}

func TestScheduleCatchUp(t *testing.T) {
	t.Parallel()
	w := startReopen(t)
	repo := gitRepo(t)
	s := createSchedule(t, w, &v1.CreateScheduleRequest{
		Name: "catch up", Cron: "0 3 * * *", CatchUp: true, Mode: v1.ScheduleMode_SCHEDULE_MODE_RUN,
		Title: "late", Repo: repo, Task: "run late", Cli: "claude", Tier: "mid",
	})
	err := w.d.Store().Write(context.Background(), nil, "", func(tx *store.Tx) error {
		fresh, err := tx.GetSchedule(s.Id)
		if err != nil {
			return err
		}
		fresh.NextFireAt = timestamppb.New(time.Now().Add(-2 * time.Hour))
		return tx.PutSchedule(fresh)
	})
	if err != nil {
		t.Fatal(err)
	}
	w.d.ScheduleReconcile(context.Background())
	s = getSchedule(t, w, s.Id)
	if s.LastRun == nil || s.LastRun.Status != v1.ScheduleRunStatus_SCHEDULE_RUN_STATUS_STARTED ||
		!strings.Contains(s.LastRun.Trigger, "late") {
		t.Fatalf("catch-up fire = %v, want started late", s.LastRun)
	}
}

// A cap above the 100-row display history is still enforced: the prune keeps the last 24 h.
func TestScheduleDailyLimitAboveHistory(t *testing.T) {
	t.Parallel()
	w := startReopen(t)
	repo := gitRepo(t)
	limit := int32(120)
	s := createSchedule(t, w, &v1.CreateScheduleRequest{
		Name: "capped", Cron: "* * * * *", Mode: v1.ScheduleMode_SCHEDULE_MODE_RUN,
		Title: "capped", Repo: repo, Task: "t", Cli: "claude", Tier: "mid", DailyLimit: limit,
	})
	err := w.d.Store().Write(context.Background(), nil, "", func(tx *store.Tx) error {
		for i := 0; i < 120; i++ {
			run := &v1.ScheduleRun{Id: "sr_cap_" + strconv.Itoa(i), ScheduleId: s.Id, FireKey: "old" + strconv.Itoa(i),
				Trigger: "cron", At: timestamppb.New(time.Now().Add(-time.Duration(i) * time.Minute)),
				Status: v1.ScheduleRunStatus_SCHEDULE_RUN_STATUS_STARTED, RunId: "r_old"}
			if err := tx.PutScheduleRun(run); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	makeDue(t, w, s.Id)
	w.d.SchedulePass(context.Background())
	s = getSchedule(t, w, s.Id)
	if s.LastRun == nil || s.LastRun.Status != v1.ScheduleRunStatus_SCHEDULE_RUN_STATUS_SKIPPED_LIMIT {
		t.Fatalf("fire = %v, want skipped_limit above 100 rows", s.LastRun)
	}
}

// A crash between StartRun and SpawnAgent is reconciled: the empty run is stopped, not left open.
func TestScheduleReconcileStopsTheOrphanRun(t *testing.T) {
	t.Parallel()
	w := startReopen(t)
	repo := gitRepo(t)
	s := createSchedule(t, w, &v1.CreateScheduleRequest{
		Name: "orphan", Cron: "0 3 * * *", Mode: v1.ScheduleMode_SCHEDULE_MODE_RUN,
		Title: "orphan", Repo: repo, Task: "t", Cli: "claude", Tier: "mid",
	})
	fireKey := "cron-999"
	started, err := w.device.Mesh.StartRun(context.Background(), connect.NewRequest(&v1.StartRunRequest{
		Meta: &v1.RequestMeta{MutationId: "schedule-" + s.Id + "-" + fireKey + "-run"}, Title: "orphan"}))
	if err != nil {
		t.Fatal(err)
	}
	runID := started.Msg.Run.Id
	err = w.d.Store().Write(context.Background(), nil, "", func(tx *store.Tx) error {
		return tx.PutScheduleRun(&v1.ScheduleRun{Id: "sr_orphan", ScheduleId: s.Id, FireKey: fireKey, Trigger: "cron",
			At: timestamppb.New(time.Now()), Status: v1.ScheduleRunStatus_SCHEDULE_RUN_STATUS_DISPATCHING})
	})
	if err != nil {
		t.Fatal(err)
	}
	w.d.ScheduleReconcile(context.Background())
	runs, err := w.device.Mesh.ListRuns(context.Background(), connect.NewRequest(&v1.ListRunsRequest{All: true}))
	if err != nil {
		t.Fatal(err)
	}
	closed := false
	for _, r := range runs.Msg.Runs {
		if r.Id == runID {
			closed = r.Status == v1.RunStatus_RUN_STATUS_CLOSED
		}
	}
	if !closed {
		t.Fatalf("run %s was left open by the crash reconcile", runID)
	}
	history := scheduleRuns(t, w, s.Id)
	if len(history) == 0 || history[0].Status != v1.ScheduleRunStatus_SCHEDULE_RUN_STATUS_INTERRUPTED || history[0].RunId != runID {
		t.Fatalf("history after reconcile = %v", history)
	}
}

func TestScheduleEventsCIFailedAndRunFinished(t *testing.T) {
	t.Parallel()
	w := startReopen(t)
	repo := gitRepo(t)
	w.d.SchedulePass(context.Background()) // start the event cursor at now

	run := startRun(t, w.device.Mesh, "event source")
	root, err := w.device.Mesh.SpawnAgent(context.Background(), connect.NewRequest(&v1.SpawnAgentRequest{
		RunId: run.Id, Repo: repo, Slug: "lead", Role: v1.AgentRole_AGENT_ROLE_ROOT, Tier: "strong", About: "lead"}))
	if err != nil {
		t.Fatal(err)
	}
	lead := root.Msg.Agent
	w.waitState(lead.Id, v1.AgentState_AGENT_STATE_IDLE)

	ci := createSchedule(t, w, &v1.CreateScheduleRequest{
		Name: "on-ci", Event: v1.ScheduleEventKind_SCHEDULE_EVENT_KIND_CI_FAILED, EventRepo: repo,
		Mode: v1.ScheduleMode_SCHEDULE_MODE_RUN, Title: "fix ci", Repo: repo, Task: "fix it", Cli: "claude", Tier: "mid",
	})
	finished := createSchedule(t, w, &v1.CreateScheduleRequest{
		Name: "on-done", Event: v1.ScheduleEventKind_SCHEDULE_EVENT_KIND_RUN_FINISHED, EventRepo: repo,
		Mode: v1.ScheduleMode_SCHEDULE_MODE_RUN, Title: "follow up", Repo: repo, Task: "follow it", Cli: "claude", Tier: "mid",
	})
	appendEvent := func(ev *v1.Event) {
		t.Helper()
		if ev.RunId == "" {
			ev.RunId = run.Id
		}
		if ev.AgentId == "" {
			ev.AgentId = lead.Id
		}
		if err := w.d.Store().Write(context.Background(), &v1.Actor{Class: v1.ActorClass_ACTOR_CLASS_DEVICE, Id: "test"}, "", func(tx *store.Tx) error {
			_, err := tx.AppendEvent(ev)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	appendEvent(&v1.Event{Payload: &v1.Event_PullRequestChanged{PullRequestChanged: &v1.PullRequestChanged{
		PullRequest: &v1.PullRequest{Url: "https://github.com/o/r/pull/8", Number: 8, State: "open", Checks: "failing"},
		FromState:   "open", FromChecks: "pending"}}})
	w.d.SchedulePass(context.Background())
	if ci = getSchedule(t, w, ci.Id); ci.LastRun == nil || ci.LastRun.Status != v1.ScheduleRunStatus_SCHEDULE_RUN_STATUS_STARTED {
		t.Fatalf("ci_failed fire = %v, want started", ci.LastRun)
	}

	// A run stopped fires run_finished; a root's done with the run quiescent fires it too (the old run is closed
	// first, so the next event's repo still resolves from its lead).
	appendEvent(&v1.Event{Payload: &v1.Event_RunStopped{RunStopped: &v1.RunStopped{}}})
	w.d.SchedulePass(context.Background())
	if finished = getSchedule(t, w, finished.Id); finished.LastRun == nil || finished.LastRun.Status != v1.ScheduleRunStatus_SCHEDULE_RUN_STATUS_STARTED {
		t.Fatalf("run_finished (stopped) = %v, want started", finished.LastRun)
	}
	// A root's done: a fresh quiescent run, then its lead's done.
	run2 := startRun(t, w.device.Mesh, "done source")
	root2, err := w.device.Mesh.SpawnAgent(context.Background(), connect.NewRequest(&v1.SpawnAgentRequest{
		RunId: run2.Id, Repo: repo, Slug: "lead", Role: v1.AgentRole_AGENT_ROLE_ROOT, Tier: "strong", About: "lead"}))
	if err != nil {
		t.Fatal(err)
	}
	w.waitState(root2.Msg.Agent.Id, v1.AgentState_AGENT_STATE_IDLE)
	done := &v1.Message{Id: "m_done", RunId: run2.Id,
		From: &v1.Actor{Class: v1.ActorClass_ACTOR_CLASS_ROOT, Id: root2.Msg.Agent.Id, Name: root2.Msg.Agent.Name, RunId: run2.Id},
		ToId: "user", ToName: "user", Type: v1.MessageType_MESSAGE_TYPE_DONE, Body: "done", CreatedAt: timestamppb.Now()}
	appendEvent(&v1.Event{RunId: run2.Id, AgentId: root2.Msg.Agent.Id,
		Payload: &v1.Event_MessageSent{MessageSent: &v1.MessageSent{Message: done}}})
	w.d.SchedulePass(context.Background())
	if finished = getSchedule(t, w, finished.Id); len(scheduleRuns(t, w, finished.Id)) < 2 {
		t.Fatalf("run_finished (done) did not fire: %v", finished.LastRun)
	}
}

// A fire whose spawn mutation is stored is reconciled as started, not interrupted.
func TestScheduleReconcileSeesTheStartedSpawn(t *testing.T) {
	t.Parallel()
	w := startReopen(t)
	repo := gitRepo(t)
	run := startRun(t, w.device.Mesh, "reconcile")
	s := createSchedule(t, w, &v1.CreateScheduleRequest{
		Name: "spawned", Cron: "0 3 * * *", Mode: v1.ScheduleMode_SCHEDULE_MODE_RUN,
		Title: "spawned", Repo: repo, Task: "t", Cli: "claude", Tier: "mid",
	})
	fireKey := "cron-777"
	spawned, err := w.device.Mesh.SpawnAgent(context.Background(), connect.NewRequest(&v1.SpawnAgentRequest{
		Meta:  &v1.RequestMeta{MutationId: "schedule-" + s.Id + "-" + fireKey + "-agent"},
		RunId: run.Id, Repo: repo, Slug: "audit", Role: v1.AgentRole_AGENT_ROLE_WORKER, Tier: "mid", About: "audit"}))
	if err != nil {
		t.Fatal(err)
	}
	err = w.d.Store().Write(context.Background(), nil, "", func(tx *store.Tx) error {
		return tx.PutScheduleRun(&v1.ScheduleRun{Id: "sr_spawned", ScheduleId: s.Id, FireKey: fireKey, Trigger: "cron",
			At: timestamppb.New(time.Now()), Status: v1.ScheduleRunStatus_SCHEDULE_RUN_STATUS_DISPATCHING})
	})
	if err != nil {
		t.Fatal(err)
	}
	w.d.ScheduleReconcile(context.Background())
	history := scheduleRuns(t, w, s.Id)
	if len(history) == 0 || history[0].Status != v1.ScheduleRunStatus_SCHEDULE_RUN_STATUS_STARTED ||
		history[0].AgentId != spawned.Msg.Agent.Id || history[0].RunId != run.Id {
		t.Fatalf("history after reconcile = %v", history)
	}
}
