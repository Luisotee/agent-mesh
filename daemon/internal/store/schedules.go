package store

import (
	"google.golang.org/protobuf/proto"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

// ── schedules ──

// PutSchedule inserts or replaces a schedule.
func (t *Tx) PutSchedule(s *v1.Schedule) error {
	b, err := proto.Marshal(s)
	if err != nil {
		return err
	}
	next := int64(0)
	if s.NextFireAt != nil {
		next = s.NextFireAt.AsTime().UnixNano()
	}
	enabled := 0
	if s.Enabled {
		enabled = 1
	}
	_, err = t.tx.ExecContext(t.ctx, `INSERT INTO schedules (id, enabled, next_fire_at, created_at, data)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET enabled = excluded.enabled, next_fire_at = excluded.next_fire_at,
			data = excluded.data`, s.Id, enabled, next, s.CreatedAt.AsTime().UnixNano(), b)
	return err
}

// DeleteSchedule removes a schedule and its history.
func (t *Tx) DeleteSchedule(id string) error {
	if _, err := t.tx.ExecContext(t.ctx, `DELETE FROM schedule_runs WHERE schedule_id = ?`, id); err != nil {
		return err
	}
	_, err := t.tx.ExecContext(t.ctx, `DELETE FROM schedules WHERE id = ?`, id)
	return err
}

// GetSchedule returns one schedule by id.
func (r Reader) GetSchedule(id string) (*v1.Schedule, error) {
	return scanOne(r, `SELECT data FROM schedules WHERE id = ?`, []any{id}, &v1.Schedule{})
}

// ListSchedules returns every schedule, newest first.
func (r Reader) ListSchedules() ([]*v1.Schedule, error) {
	return scanAll(r, `SELECT data FROM schedules ORDER BY created_at DESC`, nil, func() *v1.Schedule { return &v1.Schedule{} })
}

// DueSchedules returns the enabled schedules whose next fire is at or before now, oldest first.
func (r Reader) DueSchedules(now int64, limit int) ([]*v1.Schedule, error) {
	if limit <= 0 {
		limit = 100
	}
	return scanAll(r, `SELECT data FROM schedules WHERE enabled = 1 AND next_fire_at > 0 AND next_fire_at <= ?
		ORDER BY next_fire_at LIMIT ?`, []any{now, limit}, func() *v1.Schedule { return &v1.Schedule{} })
}

// PutScheduleRun inserts one firing; a duplicate (schedule_id, fire_key) returns ErrExists and starts nothing.
func (t *Tx) PutScheduleRun(run *v1.ScheduleRun) error {
	b, err := proto.Marshal(run)
	if err != nil {
		return err
	}
	res, err := t.tx.ExecContext(t.ctx, `INSERT INTO schedule_runs
		(id, schedule_id, fire_key, at, status, run_id, agent_id, detail, data) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT DO NOTHING`, run.Id, run.ScheduleId, run.FireKey, run.At.AsTime().UnixNano(),
		int32(run.Status), run.RunId, run.AgentId, run.Detail, b)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return ErrExists
	}
	return err
}

// UpdateScheduleRun replaces a firing's status and detail.
func (t *Tx) UpdateScheduleRun(run *v1.ScheduleRun) error {
	b, err := proto.Marshal(run)
	if err != nil {
		return err
	}
	res, err := t.tx.ExecContext(t.ctx, `UPDATE schedule_runs SET status = ?, run_id = ?, agent_id = ?, detail = ?, data = ?
		WHERE id = ?`, int32(run.Status), run.RunId, run.AgentId, run.Detail, b, run.Id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return ErrNotFound
	}
	return err
}

// GetScheduleRun returns one firing by id.
func (r Reader) GetScheduleRun(id string) (*v1.ScheduleRun, error) {
	return scanOne(r, `SELECT data FROM schedule_runs WHERE id = ?`, []any{id}, &v1.ScheduleRun{})
}

// ScheduleRuns returns a schedule's history, newest first.
func (r Reader) ScheduleRuns(scheduleID string, limit int) ([]*v1.ScheduleRun, error) {
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	return scanAll(r, `SELECT data FROM schedule_runs WHERE schedule_id = ? ORDER BY at DESC, id DESC LIMIT ?`,
		[]any{scheduleID, limit}, func() *v1.ScheduleRun { return &v1.ScheduleRun{} })
}

// DispatchingScheduleRuns returns every firing still waiting for its outcome (a daemon that stopped mid-fire).
func (r Reader) DispatchingScheduleRuns() ([]*v1.ScheduleRun, error) {
	return scanAll(r, `SELECT data FROM schedule_runs WHERE status = ? ORDER BY at`,
		[]any{int32(v1.ScheduleRunStatus_SCHEDULE_RUN_STATUS_DISPATCHING)},
		func() *v1.ScheduleRun { return &v1.ScheduleRun{} })
}

// LastStartedScheduleRun returns a schedule's newest firing that started a run or an agent, or ErrNotFound: a
// skip row (overlap, limit, revoked creator) has no run id and never hides the run it skipped for.
func (r Reader) LastStartedScheduleRun(scheduleID string) (*v1.ScheduleRun, error) {
	return scanOne(r, `SELECT data FROM schedule_runs WHERE schedule_id = ? AND status = ? AND run_id <> ''
		ORDER BY at DESC, id DESC LIMIT 1`,
		[]any{scheduleID, int32(v1.ScheduleRunStatus_SCHEDULE_RUN_STATUS_STARTED)}, &v1.ScheduleRun{})
}

// LastScheduleRun returns a schedule's newest firing, or ErrNotFound.
func (r Reader) LastScheduleRun(scheduleID string) (*v1.ScheduleRun, error) {
	return scanOne(r, `SELECT data FROM schedule_runs WHERE schedule_id = ? ORDER BY at DESC, id DESC LIMIT 1`,
		[]any{scheduleID}, &v1.ScheduleRun{})
}

// CountScheduleStartsSince counts a schedule's started fires since a time (nanos), for its rolling-day cap.
func (r Reader) CountScheduleStartsSince(scheduleID string, since int64) (int, error) {
	var n int
	err := r.q.QueryRowContext(r.ctx, `SELECT COUNT(*) FROM schedule_runs
		WHERE schedule_id = ? AND status = ? AND at >= ?`,
		scheduleID, int32(v1.ScheduleRunStatus_SCHEDULE_RUN_STATUS_STARTED), since).Scan(&n)
	return n, err
}

// PruneScheduleRuns keeps a schedule's newest `keep` firings and every firing at or after `since` (the rolling-day
// cap reads the last 24 h, so those rows must outlive the display history), and removes the rest.
func (t *Tx) PruneScheduleRuns(scheduleID string, keep int, since int64) error {
	if keep <= 0 {
		return nil
	}
	_, err := t.tx.ExecContext(t.ctx, `DELETE FROM schedule_runs WHERE schedule_id = ? AND at < ? AND id NOT IN (
		SELECT id FROM schedule_runs WHERE schedule_id = ? ORDER BY at DESC, id DESC LIMIT ?)`,
		scheduleID, since, scheduleID, keep)
	return err
}
