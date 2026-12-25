package store

import (
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

// LocalHold is a GPU hold on a local engine (`mesh local-hold`).
type LocalHold struct {
	ID, Engine, Why                 string
	ActorID, AgentID, Holder, RunID string
	Project                         string // a device hold's project for `local.order` ("" for the user's own, and for agents)
	PID                             int
	PIDStart                        uint64
	Command                         string
	Since, Until, EndedAt           time.Time
	EndReason                       string
	// KeepRunning: a reservation, which keeps the engine running for its owner instead of stopping it.
	KeepRunning bool
	// Peers are the engines sharing the held one's GPU when the hold was granted: held with it.
	Peers []string
}

// Active reports whether the hold has not ended.
func (h LocalHold) Active() bool { return h.EndedAt.IsZero() }

const localHoldCols = `id, engine, why, actor_id, agent_id, holder, run_id, pid, pid_start, command, since, until, ended_at, end_reason, project, keep_running, peers`

func scanLocalHold(s interface{ Scan(...any) error }) (LocalHold, error) {
	var h LocalHold
	var pidStart, since, until, ended int64
	var keep int
	var peers string
	if err := s.Scan(&h.ID, &h.Engine, &h.Why, &h.ActorID, &h.AgentID, &h.Holder, &h.RunID, &h.PID, &pidStart, &h.Command,
		&since, &until, &ended, &h.EndReason, &h.Project, &keep, &peers); err != nil {
		return h, err
	}
	h.KeepRunning = keep != 0
	if peers != "" {
		h.Peers = strings.Split(peers, ",")
	}
	h.PIDStart = uint64(pidStart) //nolint:gosec // G115: a start time stored from a uint64, read back as one
	h.Since, h.Until = time.Unix(0, since), time.Unix(0, until)
	if ended != 0 {
		h.EndedAt = time.Unix(0, ended)
	}
	return h, nil
}

// PutLocalHold writes a hold (a new one, or a renewed one's TTL).
func (t *Tx) PutLocalHold(h LocalHold) error {
	var ended int64
	if !h.EndedAt.IsZero() {
		ended = h.EndedAt.UnixNano()
	}
	keep := 0
	if h.KeepRunning {
		keep = 1
	}
	if h.PIDStart > math.MaxInt64 {
		return fmt.Errorf("process start time %d does not fit", h.PIDStart)
	}
	start := int64(h.PIDStart)
	_, err := t.tx.ExecContext(t.ctx, `INSERT OR REPLACE INTO local_holds (`+localHoldCols+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, h.ID, h.Engine, h.Why, h.ActorID, h.AgentID, h.Holder, h.RunID,
		h.PID, start, h.Command, h.Since.UnixNano(), h.Until.UnixNano(), ended, h.EndReason, h.Project, keep, strings.Join(h.Peers, ","))
	return err
}

// EndLocalHold ends an active hold; false when it had already ended (or never existed).
func (t *Tx) EndLocalHold(id, reason string, at time.Time) (bool, error) {
	res, err := t.tx.ExecContext(t.ctx, `UPDATE local_holds SET ended_at = ?, end_reason = ? WHERE id = ? AND ended_at = 0`,
		at.UnixNano(), reason, id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// LocalHold reads one hold by id.
func (r Reader) LocalHold(id string) (LocalHold, error) {
	h, err := scanLocalHold(r.q.QueryRowContext(r.ctx, `SELECT `+localHoldCols+` FROM local_holds WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return h, ErrNotFound
	}
	return h, err
}

// ActiveLocalHolds are the holds not ended, oldest first; engine "" lists every engine's.
func (r Reader) ActiveLocalHolds(engine string) ([]LocalHold, error) {
	rows, err := r.q.QueryContext(r.ctx, `SELECT `+localHoldCols+` FROM local_holds WHERE ended_at = 0 AND (? = '' OR engine = ?)
		ORDER BY since`, engine, engine)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LocalHold
	for rows.Next() {
		h, err := scanLocalHold(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// PruneLocalHolds drops the holds that ended before `before`.
func (t *Tx) PruneLocalHolds(before time.Time) error {
	_, err := t.tx.ExecContext(t.ctx, `DELETE FROM local_holds WHERE ended_at != 0 AND ended_at < ?`, before.UnixNano())
	return err
}

// AddLocalHoldWaiter records an agent to tell once an engine is free.
func (t *Tx) AddLocalHoldWaiter(engine, agentID string, at time.Time) error {
	_, err := t.tx.ExecContext(t.ctx, `INSERT OR IGNORE INTO local_hold_waiters (engine, agent_id, since) VALUES (?, ?, ?)`,
		engine, agentID, at.UnixNano())
	return err
}

// TakeLocalHoldWaiters returns an engine's waiters and drops them.
func (t *Tx) TakeLocalHoldWaiters(engine string) ([]string, error) {
	rows, err := t.tx.QueryContext(t.ctx, `SELECT agent_id FROM local_hold_waiters WHERE engine = ? ORDER BY since`, engine)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	_, err = t.tx.ExecContext(t.ctx, `DELETE FROM local_hold_waiters WHERE engine = ?`, engine)
	return ids, err
}

// LocalHoldWaiters are the agents waiting for any engine to be free, with when each began to wait.
func (r Reader) LocalHoldWaiters() (map[string]time.Time, error) {
	rows, err := r.q.QueryContext(r.ctx, `SELECT agent_id, since FROM local_hold_waiters`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]time.Time{}
	for rows.Next() {
		var id string
		var since int64
		if err := rows.Scan(&id, &since); err != nil {
			return nil, err
		}
		if t, ok := out[id]; !ok || time.Unix(0, since).Before(t) {
			out[id] = time.Unix(0, since)
		}
	}
	return out, rows.Err()
}

// DropLocalHoldWaiter removes an agent from every engine's waiting list.
func (t *Tx) DropLocalHoldWaiter(agentID string) error {
	_, err := t.tx.ExecContext(t.ctx, `DELETE FROM local_hold_waiters WHERE agent_id = ?`, agentID)
	return err
}
