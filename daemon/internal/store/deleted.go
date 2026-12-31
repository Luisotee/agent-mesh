package store

import (
	"database/sql"
	"errors"
	"time"

	"google.golang.org/protobuf/proto"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

// Deleted runs (migration 0031): what a deleted run cost, kept as one total row.

// PutDeletedRun stores (or replaces) a deleted run's total row.
func (t *Tx) PutDeletedRun(d *v1.DeletedRunCost) error {
	b, err := proto.Marshal(d)
	if err != nil {
		return err
	}
	_, err = t.tx.ExecContext(t.ctx, `INSERT INTO deleted_runs (run_id, deleted_at, data) VALUES (?, ?, ?)
		ON CONFLICT(run_id) DO UPDATE SET deleted_at = excluded.deleted_at, data = excluded.data`,
		d.RunId, nanos(d.DeletedAt.AsTime()), b)
	return err
}

// DeletedRuns lists the deleted runs' total rows, newest deleted first.
func (r Reader) DeletedRuns() ([]*v1.DeletedRunCost, error) {
	return scanAll(r, `SELECT data FROM deleted_runs ORDER BY deleted_at DESC, run_id`, nil, func() *v1.DeletedRunCost { return &v1.DeletedRunCost{} })
}

// RunLastEventAt is when a run's newest event was stored: its last activity (the zero time when it has no event).
func (r Reader) RunLastEventAt(runID string) (time.Time, error) {
	var at int64
	err := r.q.QueryRowContext(r.ctx, `SELECT time FROM events WHERE run_id = ? ORDER BY seq DESC LIMIT 1`, runID).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	return time.Unix(0, at), nil
}

// DeleteAgents removes agents of a run and what the host keeps of them: their tokens, queued prompts, pull-request
// records and waiting rows, the messages they sent or were sent, the events of theirs, the asks they made, the tasks
// held for them or by them, and the rows themselves. The caller has checked that none has a process and removes their
// files. What other agents wrote about them (an ask they answered, a PR they opened) stays.
func (t *Tx) DeleteAgents(runID string, ids []string) error {
	t.deleted = true
	t.messages = append(t.messages, messageChange{}) // by recipient, whatever the run
	gone := make(map[string]bool, len(ids))
	for _, id := range ids {
		gone[id] = true
		for _, q := range []string{
			`DELETE FROM tokens WHERE subject_id = ?1`,
			`DELETE FROM prompts WHERE agent_id = ?1`,
			`DELETE FROM agent_prs WHERE agent_id = ?1`,
			`DELETE FROM waiting WHERE to_id = ?1 OR from_id = ?1`,
			`DELETE FROM messages WHERE to_id = ?1`,
			`DELETE FROM events WHERE agent_id = ?1`,
			`DELETE FROM unread_notices WHERE agent_id = ?1`,
			`DELETE FROM asked_notices WHERE agent_id = ?1`,
			`DELETE FROM asks WHERE caller_id = ?1`,
			`DELETE FROM permission_answers WHERE agent_id = ?1`,
		} {
			if _, err := t.tx.ExecContext(t.ctx, q, id); err != nil {
				return err
			}
		}
	}
	// A message's sender is inside its record, not a column.
	msgs, err := t.RunMessages(runID, "", -1)
	if err != nil {
		return err
	}
	for _, m := range msgs {
		if gone[m.From.GetId()] {
			if _, err := t.tx.ExecContext(t.ctx, `DELETE FROM messages WHERE id = ?`, m.Id); err != nil {
				return err
			}
		}
	}
	held, err := t.HeldTasks(runID)
	if err != nil {
		return err
	}
	for _, h := range held {
		if gone[h.To] || gone[h.From.GetId()] {
			if err := t.DeleteHeldTask(h.Id); err != nil && !errors.Is(err, ErrNotFound) {
				return err
			}
		}
	}
	for _, id := range ids {
		if _, err := t.tx.ExecContext(t.ctx, `DELETE FROM rewinds WHERE agent_id = ?`, id); err != nil {
			return err
		}
		if _, err := t.tx.ExecContext(t.ctx, `DELETE FROM compactions WHERE agent_id = ?`, id); err != nil {
			return err
		}
		if _, err := t.tx.ExecContext(t.ctx, `DELETE FROM agents WHERE id = ?`, id); err != nil {
			return err
		}
	}
	return nil
}
