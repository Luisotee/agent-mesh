package store

import (
	"database/sql"
	"errors"
)

// Compaction is the last compaction of an agent's conversation.
type Compaction struct {
	Session string // the conversation it was in
	Due     bool   // the agent is still to be told what it lost
	Step    int64  // the compaction's step in the CLI's own record, 0 where a hook told of it
}

// GetCompaction is an agent's last compaction, the zero value when it had none.
func (r Reader) GetCompaction(agentID string) (Compaction, error) {
	var c Compaction
	err := r.q.QueryRowContext(r.ctx, `SELECT session, due, step FROM compactions WHERE agent_id = ?`, agentID).Scan(&c.Session, &c.Due, &c.Step)
	if errors.Is(err, sql.ErrNoRows) {
		return Compaction{}, nil
	}
	return c, err
}

// PutCompaction records an agent's last compaction.
func (t *Tx) PutCompaction(agentID string, c Compaction) error {
	_, err := t.tx.ExecContext(t.ctx, `INSERT INTO compactions (agent_id, session, due, step) VALUES (?, ?, ?, ?)
		ON CONFLICT (agent_id) DO UPDATE SET session = excluded.session, due = excluded.due, step = excluded.step`,
		agentID, c.Session, c.Due, c.Step)
	return err
}
