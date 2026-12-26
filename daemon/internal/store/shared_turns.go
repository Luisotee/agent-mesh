package store

import (
	"database/sql"
	"errors"
	"time"
)

// The phases of a turn on a shared thing.
const (
	SharedOffered = "offered" // its turn came and it has not used the thing yet
	SharedHeld    = "held"
	SharedEnding  = "ending" // over: a command of the holder or the thing's `done` still runs
	SharedUser    = "user"   // the user took it
)

// SharedTurn is who has a thing of `shared.things` (`internal/daemon/shared.go`).
type SharedTurn struct {
	Thing, AgentID, Phase                         string
	Since, CommandAt, UsedAt, KeepUntil, EndingAt time.Time
}

// SharedWaiter is an agent in line for a thing.
type SharedWaiter struct {
	Thing, AgentID string
	Since          time.Time
	Ahead          bool
}

func unixOrZero(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixNano()
}

func timeOrZero(n int64) time.Time {
	if n == 0 {
		return time.Time{}
	}
	return time.Unix(0, n)
}

const sharedTurnCols = `thing, agent_id, phase, since, command_at, used_at, keep_until, ending_at`

func scanSharedTurn(s interface{ Scan(...any) error }) (SharedTurn, error) {
	var t SharedTurn
	var since, command, used, keep, ending int64
	err := s.Scan(&t.Thing, &t.AgentID, &t.Phase, &since, &command, &used, &keep, &ending)
	t.Since, t.CommandAt, t.UsedAt, t.KeepUntil, t.EndingAt = timeOrZero(since), timeOrZero(command), timeOrZero(used), timeOrZero(keep), timeOrZero(ending)
	return t, err
}

// SharedTurn is a thing's turn; ErrNotFound when nobody has it.
func (r Reader) SharedTurn(thing string) (SharedTurn, error) {
	t, err := scanSharedTurn(r.q.QueryRowContext(r.ctx, `SELECT `+sharedTurnCols+` FROM shared_turns WHERE thing = ?`, thing))
	if errors.Is(err, sql.ErrNoRows) {
		return t, ErrNotFound
	}
	return t, err
}

// SharedTurns are the turns of every thing.
func (r Reader) SharedTurns() ([]SharedTurn, error) {
	rows, err := r.q.QueryContext(r.ctx, `SELECT `+sharedTurnCols+` FROM shared_turns ORDER BY thing`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SharedTurn
	for rows.Next() {
		t, err := scanSharedTurn(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// PutSharedTurn writes a thing's turn.
func (t *Tx) PutSharedTurn(s SharedTurn) error {
	_, err := t.tx.ExecContext(t.ctx, `INSERT OR REPLACE INTO shared_turns (`+sharedTurnCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		s.Thing, s.AgentID, s.Phase, unixOrZero(s.Since), unixOrZero(s.CommandAt), unixOrZero(s.UsedAt), unixOrZero(s.KeepUntil), unixOrZero(s.EndingAt))
	return err
}

// DeleteSharedTurn leaves a thing with nobody.
func (t *Tx) DeleteSharedTurn(thing string) error {
	_, err := t.tx.ExecContext(t.ctx, `DELETE FROM shared_turns WHERE thing = ?`, thing)
	return err
}

// SharedWaiters are who waits for a thing ("" for every one), in order of arrival, the one the user cut in on first.
func (r Reader) SharedWaiters(thing string) ([]SharedWaiter, error) {
	rows, err := r.q.QueryContext(r.ctx, `SELECT thing, agent_id, since, ahead FROM shared_waiters WHERE ? = '' OR thing = ?
		ORDER BY thing, ahead DESC, since`, thing, thing)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SharedWaiter
	for rows.Next() {
		var w SharedWaiter
		var since int64
		if err := rows.Scan(&w.Thing, &w.AgentID, &since, &w.Ahead); err != nil {
			return nil, err
		}
		w.Since = timeOrZero(since)
		out = append(out, w)
	}
	return out, rows.Err()
}

// WaitsForShared reports whether an agent is in line for any thing.
func (r Reader) WaitsForShared(agentID string) bool {
	var n int
	err := r.q.QueryRowContext(r.ctx, `SELECT 1 FROM shared_waiters WHERE agent_id = ? LIMIT 1`, agentID).Scan(&n)
	return err == nil
}

// AddSharedWaiter puts an agent in line; one already there keeps its place.
func (t *Tx) AddSharedWaiter(w SharedWaiter) error {
	_, err := t.tx.ExecContext(t.ctx, `INSERT OR IGNORE INTO shared_waiters (thing, agent_id, since, ahead) VALUES (?, ?, ?, ?)`,
		w.Thing, w.AgentID, unixOrZero(w.Since), w.Ahead)
	return err
}

// DropSharedWaiter takes an agent out of a thing's line; an empty agent empties the line.
func (t *Tx) DropSharedWaiter(thing, agentID string) error {
	_, err := t.tx.ExecContext(t.ctx, `DELETE FROM shared_waiters WHERE thing = ? AND (? = '' OR agent_id = ?)`, thing, agentID, agentID)
	return err
}
