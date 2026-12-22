package store

import (
	"time"

	"google.golang.org/protobuf/proto"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

// ConnectorRow is a connected account: its sealed sign-in and what may be shown of it.
type ConnectorRow struct {
	Provider, KeyID string
	Sealed          []byte
	Account, Scopes string
	Broken          string
}

// PutConnector stores an account's sign-in.
func (t *Tx) PutConnector(c ConnectorRow) error {
	_, err := t.tx.ExecContext(t.ctx, `INSERT OR REPLACE INTO connectors (provider, key_id, value, account, scopes, broken, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, c.Provider, c.KeyID, c.Sealed, c.Account, c.Scopes, c.Broken, nanos(t.now))
	return err
}

// BreakConnector records why an account stopped working.
func (t *Tx) BreakConnector(provider, why string) error {
	_, err := t.tx.ExecContext(t.ctx, `UPDATE connectors SET broken = ? WHERE provider = ?`, why, provider)
	return err
}

// DeleteConnector forgets an account.
func (t *Tx) DeleteConnector(provider string) error {
	_, err := t.tx.ExecContext(t.ctx, `DELETE FROM connectors WHERE provider = ?`, provider)
	return err
}

// Connectors lists the connected accounts.
func (r Reader) Connectors() ([]ConnectorRow, error) {
	rows, err := r.q.QueryContext(r.ctx, `SELECT provider, key_id, value, account, scopes, broken FROM connectors ORDER BY provider`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ConnectorRow
	for rows.Next() {
		var c ConnectorRow
		if err := rows.Scan(&c.Provider, &c.KeyID, &c.Sealed, &c.Account, &c.Scopes, &c.Broken); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// HeldCall is a connector call that waits for the user.
type HeldCall struct {
	Request     *v1.ConnectorRequest
	Args        string
	Fingerprint string
	Resource    string
	Running     bool
}

// PutHeldCall stores a call that waits.
func (t *Tx) PutHeldCall(h HeldCall) error {
	b, err := proto.Marshal(h.Request)
	if err != nil {
		return err
	}
	_, err = t.tx.ExecContext(t.ctx, `INSERT INTO connector_requests (id, created_at, args, fingerprint, resource, data) VALUES (?, ?, ?, ?, ?, ?)`,
		h.Request.Id, nanos(t.now), h.Args, h.Fingerprint, h.Resource, b)
	return err
}

// RunHeldCall claims a waiting call for its one run, reporting whether it was still there to claim.
func (t *Tx) RunHeldCall(id string) (bool, error) {
	res, err := t.tx.ExecContext(t.ctx, `UPDATE connector_requests SET running = 1 WHERE id = ? AND running = 0`, id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ReleaseHeldCall puts back a claimed call that did not run.
func (t *Tx) ReleaseHeldCall(id string) error {
	_, err := t.tx.ExecContext(t.ctx, `UPDATE connector_requests SET running = 0 WHERE id = ?`, id)
	return err
}

// DeleteHeldCall forgets a call and its text, reporting whether it was there. running says which one: the call being
// made, or the one that still waits.
func (t *Tx) DeleteHeldCall(id string, running bool) (bool, error) {
	res, err := t.tx.ExecContext(t.ctx, `DELETE FROM connector_requests WHERE id = ? AND running = ?`, id, running)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// HeldCalls lists the waiting calls, the oldest first.
func (r Reader) HeldCalls() ([]HeldCall, error) {
	rows, err := r.q.QueryContext(r.ctx, `SELECT args, fingerprint, resource, running, data FROM connector_requests ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []HeldCall
	for rows.Next() {
		h := HeldCall{Request: &v1.ConnectorRequest{}}
		var b []byte
		if err := rows.Scan(&h.Args, &h.Fingerprint, &h.Resource, &h.Running, &b); err != nil {
			return nil, err
		}
		if err := proto.Unmarshal(b, h.Request); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// LogConnectorCall records one call, without its content, and drops the lines older than keep.
func (t *Tx) LogConnectorCall(who, service, tool, outcome, approvedBy string, keep time.Duration) error {
	if _, err := t.tx.ExecContext(t.ctx, `DELETE FROM connector_calls WHERE at < ?`, nanos(t.now.Add(-keep))); err != nil {
		return err
	}
	_, err := t.tx.ExecContext(t.ctx, `INSERT INTO connector_calls (at, who, service, tool, outcome, approved_by) VALUES (?, ?, ?, ?, ?, ?)`,
		nanos(t.now), who, service, tool, outcome, approvedBy)
	return err
}
