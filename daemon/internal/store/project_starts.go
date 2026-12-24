package store

import (
	"google.golang.org/protobuf/proto"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

// PutProjectStart inserts or replaces a project start.
func (t *Tx) PutProjectStart(s *v1.ProjectStart) error {
	b, err := proto.Marshal(s)
	if err != nil {
		return err
	}
	_, err = t.tx.ExecContext(t.ctx, `INSERT INTO project_starts (id, created_at, data) VALUES (?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET data = excluded.data`, s.Id, s.CreatedAt.AsTime().UnixNano(), b)
	return err
}

// DeleteProjectStart removes a project start; one that is not there is no error.
func (t *Tx) DeleteProjectStart(id string) error {
	_, err := t.tx.ExecContext(t.ctx, `DELETE FROM project_starts WHERE id = ?`, id)
	return err
}

// GetProjectStart returns one project start by id.
func (r Reader) GetProjectStart(id string) (*v1.ProjectStart, error) {
	return scanOne(r, `SELECT data FROM project_starts WHERE id = ?`, []any{id}, &v1.ProjectStart{})
}

// ListProjectStarts returns every project start, newest first.
func (r Reader) ListProjectStarts() ([]*v1.ProjectStart, error) {
	return scanAll(r, `SELECT data FROM project_starts ORDER BY created_at DESC, id`, nil, func() *v1.ProjectStart { return &v1.ProjectStart{} })
}
