package store

import (
	"google.golang.org/protobuf/proto"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

// Backlog (migration 0019): the work a run's lead holds for later instead of starting a fresh worker for it.

// PutBacklogItem stores a held item.
func (t *Tx) PutBacklogItem(b *v1.BacklogItem) error {
	raw, err := proto.Marshal(b)
	if err != nil {
		return err
	}
	_, err = t.tx.ExecContext(t.ctx, `INSERT INTO backlog (id, run_id, repo, area, created_at, data) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET data = excluded.data`,
		b.Id, b.RunId, b.Repo, b.Area, nanos(b.CreatedAt.AsTime()), raw)
	return err
}

// BacklogItems returns the work held in a run, or in every run when runID is empty, oldest first.
func (r Reader) BacklogItems(runID string) ([]*v1.BacklogItem, error) {
	if runID == "" {
		return scanAll(r, `SELECT data FROM backlog ORDER BY created_at, id`, nil, func() *v1.BacklogItem { return &v1.BacklogItem{} })
	}
	return scanAll(r, `SELECT data FROM backlog WHERE run_id = ? ORDER BY created_at, id`, []any{runID},
		func() *v1.BacklogItem { return &v1.BacklogItem{} })
}

// BacklogIn returns the work held in one repo and area of a run, oldest first.
func (r Reader) BacklogIn(runID, repo, area string) ([]*v1.BacklogItem, error) {
	return scanAll(r, `SELECT data FROM backlog WHERE run_id = ? AND repo = ? AND area = ? ORDER BY created_at, id`,
		[]any{runID, repo, area}, func() *v1.BacklogItem { return &v1.BacklogItem{} })
}

// GetBacklogItem returns one held item; ErrNotFound when it is not held (any more).
func (r Reader) GetBacklogItem(id string) (*v1.BacklogItem, error) {
	return scanOne(r, `SELECT data FROM backlog WHERE id = ?`, []any{id}, &v1.BacklogItem{})
}

// DeleteBacklogItem drops a held item; ErrNotFound when it is not held (a start or a removal got there first).
func (t *Tx) DeleteBacklogItem(id string) error {
	res, err := t.tx.ExecContext(t.ctx, `DELETE FROM backlog WHERE id = ?`, id)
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
