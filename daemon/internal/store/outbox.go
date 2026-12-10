package store

import "time"

// Remote outbox (migration 0039): a message to an agent on a paired host that could not be delivered yet, kept
// with everything its replay needs. The row's id is the queued message's own id here.

// OutboxRow is one queued message.
type OutboxRow struct {
	ID        string
	RunID     string // the local run that leads the guest run (or holds the host link)
	HostID    string // the paired host's id here
	Kind      string // "mirror" (through the guest run) or "host-send" (through the host link)
	TargetID  string // the agent's id on the host
	Type      int32
	Body      string
	Until     string
	About     string
	Plan      bool
	Tier      string
	Effort    string
	Re        string // the local id of the message it answers; empty for none
	CreatedAt time.Time
	Attempts  int
	LastError string
}

// PutOutbox stores a queued message.
func (t *Tx) PutOutbox(o *OutboxRow) error {
	plan := 0
	if o.Plan {
		plan = 1
	}
	_, err := t.tx.ExecContext(t.ctx, `INSERT INTO remote_outbox (id, run_id, host_id, kind, target_id, type, body,
		until, about, plan, tier, effort, re, created_at, attempts, last_error)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET run_id = excluded.run_id, host_id = excluded.host_id, kind = excluded.kind,
			target_id = excluded.target_id, type = excluded.type, body = excluded.body, until = excluded.until,
			about = excluded.about, plan = excluded.plan, tier = excluded.tier, effort = excluded.effort,
			re = excluded.re, attempts = excluded.attempts, last_error = excluded.last_error`,
		o.ID, o.RunID, o.HostID, o.Kind, o.TargetID, o.Type, o.Body, o.Until, o.About, plan, o.Tier, o.Effort, o.Re,
		nanos(o.CreatedAt), o.Attempts, o.LastError)
	return err
}

func scanOutbox(r Reader, q string, args []any) ([]OutboxRow, error) {
	rows, err := r.q.QueryContext(r.ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OutboxRow
	for rows.Next() {
		var o OutboxRow
		var created int64
		var plan int
		if err := rows.Scan(&o.ID, &o.RunID, &o.HostID, &o.Kind, &o.TargetID, &o.Type, &o.Body, &o.Until,
			&o.About, &plan, &o.Tier, &o.Effort, &o.Re, &created, &o.Attempts, &o.LastError); err != nil {
			return nil, err
		}
		o.Plan = plan != 0
		o.CreatedAt = time.Unix(0, created)
		out = append(out, o)
	}
	return out, rows.Err()
}

// OutboxHosts lists the hosts with queued messages, oldest message first within each host.
func (r Reader) OutboxHosts() ([]string, error) {
	rows, err := r.q.QueryContext(r.ctx, `SELECT host_id FROM remote_outbox GROUP BY host_id
		ORDER BY MIN(created_at)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// OutboxRows returns a host's queued messages, oldest first.
func (r Reader) OutboxRows(hostID string) ([]OutboxRow, error) {
	return scanOutbox(r, `SELECT id, run_id, host_id, kind, target_id, type, body, until, about, plan, tier,
		effort, re, created_at, attempts, last_error FROM remote_outbox WHERE host_id = ?
		ORDER BY created_at, id`, []any{hostID})
}

// OutboxRowByID returns one queued message; ErrNotFound when it is not queued (any more).
func (r Reader) OutboxRowByID(id string) (OutboxRow, error) {
	rows, err := scanOutbox(r, `SELECT id, run_id, host_id, kind, target_id, type, body, until, about, plan, tier,
		effort, re, created_at, attempts, last_error FROM remote_outbox WHERE id = ?`, []any{id})
	if err != nil {
		return OutboxRow{}, err
	}
	if len(rows) == 0 {
		return OutboxRow{}, ErrNotFound
	}
	return rows[0], nil
}

// OutboxCount returns how many messages are queued for a host.
func (r Reader) OutboxCount(hostID string) (int, error) {
	var n int
	err := r.q.QueryRowContext(r.ctx, `SELECT COUNT(*) FROM remote_outbox WHERE host_id = ?`, hostID).Scan(&n)
	return n, err
}

// BumpOutbox records a failed replay attempt.
func (t *Tx) BumpOutbox(id, why string) error {
	_, err := t.tx.ExecContext(t.ctx, `UPDATE remote_outbox SET attempts = attempts + 1, last_error = ? WHERE id = ?`,
		why, id)
	return err
}

// DeleteOutbox drops a queued message; ErrNotFound when it is not queued (any more).
func (t *Tx) DeleteOutbox(id string) error {
	res, err := t.tx.ExecContext(t.ctx, `DELETE FROM remote_outbox WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return ErrNotFound
	}
	return nil
}

// PruneOutbox drops a host's oldest queued messages past max (0: no cap) and the ones older than before (zero:
// none), returning the ids it dropped. The caller marks their messages and says so.
func (t *Tx) PruneOutbox(hostID string, max int, before time.Time) ([]string, error) {
	rows, err := scanOutbox(t.Reader, `SELECT id, run_id, host_id, kind, target_id, type, body,
		until, about, plan, tier, effort, re, created_at, attempts, last_error FROM remote_outbox
		WHERE host_id = ? ORDER BY created_at, id`, []any{hostID})
	if err != nil {
		return nil, err
	}
	var drop []string
	for i, o := range rows {
		tooOld := !before.IsZero() && o.CreatedAt.Before(before)
		overCap := max > 0 && len(rows)-i > max
		if !tooOld && !overCap {
			continue
		}
		if _, err := t.tx.ExecContext(t.ctx, `DELETE FROM remote_outbox WHERE id = ?`, o.ID); err != nil {
			return nil, err
		}
		drop = append(drop, o.ID)
	}
	return drop, nil
}

// DeleteOutboxRun drops a run's queued messages (its stop or delete made them moot).
func (t *Tx) DeleteOutboxRun(runID string) error {
	_, err := t.tx.ExecContext(t.ctx, `DELETE FROM remote_outbox WHERE run_id = ?`, runID)
	return err
}

// DeleteOutboxHost drops everything queued for a host that is being removed.
func (t *Tx) DeleteOutboxHost(hostID string) error {
	_, err := t.tx.ExecContext(t.ctx, `DELETE FROM remote_outbox WHERE host_id = ?`, hostID)
	return err
}
