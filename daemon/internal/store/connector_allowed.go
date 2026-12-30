package store

import (
	"database/sql"
	"errors"
	"strings"

	"google.golang.org/protobuf/proto"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

// PutConnectorPermission stores a permission, in place of one for the same thing, account and holder, and returns the
// one kept: what an agent records never takes the place of what the user recorded themselves.
func (t *Tx) PutConnectorPermission(p *v1.ConnectorPermission) (*v1.ConnectorPermission, error) {
	if p.ByAgent != "" {
		all, err := t.ConnectorPermissions()
		if err != nil {
			return nil, err
		}
		for _, x := range all {
			if x.ByAgent == "" && x.AccountId == p.AccountId && x.Key == p.Key && x.ProjectId == p.ProjectId && x.AgentId == p.AgentId {
				return x, nil
			}
		}
	}
	// One recorded again keeps its id, which the agents' copies of it carry. A copy (its id has a ".") never takes the
	// place of one recorded for its agent alone, which stays when the project's is taken back.
	var old string
	switch err := t.tx.QueryRowContext(t.ctx, `SELECT id FROM connector_allowed WHERE account_id = ? AND key = ? AND project = ? AND agent_id = ?`,
		p.AccountId, p.Key, p.ProjectId, p.AgentId).Scan(&old); {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return nil, err
	case !strings.Contains(old, ".") && !strings.Contains(p.Id, "."):
		p.Id = old
	case !strings.Contains(old, "."):
		return p, nil
	}
	b, err := proto.Marshal(p)
	if err != nil {
		return nil, err
	}
	if _, err := t.tx.ExecContext(t.ctx, `DELETE FROM connector_allowed WHERE account_id = ? AND key = ? AND project = ? AND agent_id = ?`,
		p.AccountId, p.Key, p.ProjectId, p.AgentId); err != nil {
		return nil, err
	}
	_, err = t.tx.ExecContext(t.ctx, `INSERT INTO connector_allowed (id, account_id, key, project, agent_id, created_at, data) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		p.Id, p.AccountId, p.Key, p.ProjectId, p.AgentId, nanos(t.now), b)
	return p, err
}

// DeleteConnectorPermission takes a permission back, reporting whether it was there.
func (t *Tx) DeleteConnectorPermission(id string) (bool, error) {
	res, err := t.tx.ExecContext(t.ctx, `DELETE FROM connector_allowed WHERE id = ?`, id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ConnectorPermissions lists the permissions kept here, the oldest first.
func (r Reader) ConnectorPermissions() ([]*v1.ConnectorPermission, error) {
	rows, err := r.q.QueryContext(r.ctx, `SELECT id, account_id, key, project, agent_id, data FROM connector_allowed ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*v1.ConnectorPermission
	for rows.Next() {
		var id, account, key, project, agent string
		var b []byte
		if err := rows.Scan(&id, &account, &key, &project, &agent, &b); err != nil {
			return nil, err
		}
		p := &v1.ConnectorPermission{}
		if err := proto.Unmarshal(b, p); err != nil {
			return nil, err
		}
		p.Id, p.AccountId, p.Key, p.ProjectId, p.AgentId = id, account, key, project, agent
		if p.Service == "" && strings.HasPrefix(key, "drive:") { // one moved from the old meta keys: always a file
			p.Service = "google-drive"
		}
		out = append(out, p)
	}
	return out, rows.Err()
}
