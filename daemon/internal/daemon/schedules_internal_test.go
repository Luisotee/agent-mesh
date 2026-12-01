package daemon

import (
	"errors"
	"testing"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

func cronSchedule(spec, tz string) *v1.Schedule {
	return &v1.Schedule{Enabled: true, Trigger: &v1.ScheduleTrigger{Trigger: &v1.ScheduleTrigger_Cron{
		Cron: &v1.ScheduleCron{Spec: spec, Timezone: tz}}}}
}

func TestScheduleNextCron(t *testing.T) {
	t.Parallel()
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	at := func(s string) time.Time {
		t.Helper()
		v, err := time.ParseInLocation("2006-01-02T15:04:05", s, ny)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	cases := []struct {
		name, spec, from, want string
	}{
		{"step is a range step, not an hourly slot", "0/15 * * * *", "2026-11-30T10:07:00", "2026-11-30T10:15:00"},
		{"day-of-month or day-of-week", "0 9 1 * 1", "2026-11-30T10:00:00", "2026-12-01T09:00:00"},
		{"spring forward skips the missing hour", "30 2 * * *", "2026-03-08T00:00:00", "2026-03-09T02:30:00"},
		{"fall back keeps the wall time", "30 2 * * *", "2026-11-01T00:00:00", "2026-11-01T02:30:00"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := scheduleNextFire(cronSchedule(c.spec, "America/New_York"), at(c.from))
			if err != nil {
				t.Fatal(err)
			}
			if want := at(c.want); !got.Equal(want) {
				t.Fatalf("next = %s, want %s", got.In(ny).Format(time.RFC3339), want.Format(time.RFC3339))
			}
		})
	}
	if _, err := scheduleNextFire(cronSchedule("not a cron", ""), time.Now()); err == nil {
		t.Fatal("a bad spec was accepted")
	}
	if _, err := scheduleNextFire(cronSchedule("* * * * *", "Not/AZone"), time.Now()); err == nil {
		t.Fatal("a bad zone was accepted")
	}
	if _, err := scheduleNextFire(cronSchedule("@every 30s", ""), time.Now()); err == nil {
		t.Fatal("a sub-minute @every was accepted")
	}
	now := time.Now()
	if next, err := scheduleNextFire(cronSchedule("@every 1m", ""), now); err != nil || !next.After(now) {
		t.Fatalf("@every 1m = %v, %v", next, err)
	}
}

func TestScheduleSlug(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]string{
		"Nightly shop-api fixes!": "nightly-shop-api-fixes",
		"  ":                      "schedule",
		"a_very_long_name_that_keeps_going_and_going_past_forty": "a-very-long-name-that-keeps-going-and-go",
	} {
		if got := scheduleSlug(name); got != want {
			t.Errorf("scheduleSlug(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestScheduleFireError(t *testing.T) {
	t.Parallel()
	cases := []struct {
		err  error
		want v1.ScheduleRunStatus
	}{
		{connect.NewError(connect.CodeResourceExhausted, errors.New("an agent in /r: claude weekly is at 95% (quota_stop_weekly 90%); wait for reset")),
			v1.ScheduleRunStatus_SCHEDULE_RUN_STATUS_SKIPPED_RESERVE},
		{connect.NewError(connect.CodeResourceExhausted, errors.New("no room: 16 agents fit and 16 are live")),
			v1.ScheduleRunStatus_SCHEDULE_RUN_STATUS_SKIPPED_CAP},
		{connect.NewError(connect.CodeFailedPrecondition, errors.New("run r2 is closed")),
			v1.ScheduleRunStatus_SCHEDULE_RUN_STATUS_SKIPPED},
		{connect.NewError(connect.CodeInternal, errors.New("boom")),
			v1.ScheduleRunStatus_SCHEDULE_RUN_STATUS_FAILED},
	}
	for _, c := range cases {
		if got, _, _, _ := scheduleFireError(c.err); got != c.want {
			t.Errorf("scheduleFireError(%v) = %v, want %v", c.err, got, c.want)
		}
	}
}
