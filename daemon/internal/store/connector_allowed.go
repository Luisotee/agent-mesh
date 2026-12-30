package store

import (
	"strings"

	"google.golang.org/protobuf/proto"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

// PutConnectorPermission stores a permission, in place of one for the same thing, account and holder.
func (t *Tx) PutConnectorPermission(p *v1.ConnectorPermission) error {
	b, err := proto.Marshal(p)
	if err != nil {
		return err
	}
	if _, err := t.tx.ExecContext(t.ctx, `DELETE FROM connector_allowed WHERE account_id = ? AND key = ? AND project = ? AND agent_id = ?`,
		p.AccountId, p.Key, p.ProjectId, p.AgentId); err != nil {
		return err
	}
	_, err = t.tx.ExecContext(t.ctx, `INSERT INTO connector_allowed (id, account_id, key, project, agent_id, created_at, data) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		p.Id, p.AccountId, p.Key, p.ProjectId, p.AgentId, nanos(t.now), b)
	return err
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
