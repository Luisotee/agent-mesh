package store

import (
	"strings"
	"time"

	"google.golang.org/protobuf/proto"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

// ConnectorRow is an account the user signed in to: its sealed sign-in and what may be shown of it.
type ConnectorRow struct {
	ID, Provider, Name, KeyID string
	Sealed                    []byte // empty once the user signed it out
	Account, Scopes           string
	Broken                    string
}

// PutConnector stores an account.
func (t *Tx) PutConnector(c ConnectorRow) error {
	if c.Sealed == nil {
		c.Sealed = []byte{}
	}
	_, err := t.tx.ExecContext(t.ctx, `INSERT INTO connector_accounts (id, provider, name, key_id, value, account, scopes, broken, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET name = excluded.name, key_id = excluded.key_id, value = excluded.value,
		account = excluded.account, scopes = excluded.scopes, broken = excluded.broken, updated_at = excluded.updated_at`,
		c.ID, c.Provider, c.Name, c.KeyID, c.Sealed, c.Account, c.Scopes, c.Broken, nanos(t.now))
	return err
}

// BreakConnector records why an account stopped working.
func (t *Tx) BreakConnector(id, why string) error {
	_, err := t.tx.ExecContext(t.ctx, `UPDATE connector_accounts SET broken = ? WHERE id = ?`, why, id)
	return err
}

// DeleteConnector forgets an account and every rule about it.
func (t *Tx) DeleteConnector(id string) error {
	if _, err := t.tx.ExecContext(t.ctx, `DELETE FROM connector_access WHERE account_id = ?`, id); err != nil {
		return err
	}
	if _, err := t.tx.ExecContext(t.ctx, `DELETE FROM connector_allowed WHERE account_id = ?`, id); err != nil {
		return err
	}
	_, err := t.tx.ExecContext(t.ctx, `DELETE FROM connector_accounts WHERE id = ?`, id)
	return err
}

// Connectors lists the accounts.
func (r Reader) Connectors() ([]ConnectorRow, error) {
	rows, err := r.q.QueryContext(r.ctx, `SELECT id, provider, name, key_id, value, account, scopes, broken FROM connector_accounts ORDER BY provider, name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ConnectorRow
	for rows.Next() {
		var c ConnectorRow
		if err := rows.Scan(&c.ID, &c.Provider, &c.Name, &c.KeyID, &c.Sealed, &c.Account, &c.Scopes, &c.Broken); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ConnectorRule is what one project's agents may do as one account.
type ConnectorRule struct {
	Project, AccountID string
	Host, Path         string // for people: Project says which one it is
	Services           []string
	ReadOnly, SendMail bool
}

// PutConnectorRule stores a rule in place of the one its project has for the account.
func (t *Tx) PutConnectorRule(c ConnectorRule) error {
	_, err := t.tx.ExecContext(t.ctx, `INSERT OR REPLACE INTO connector_access (project, account_id, host, path, services, read_only, send_mail)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, c.Project, c.AccountID, c.Host, c.Path, strings.Join(c.Services, " "), c.ReadOnly, c.SendMail)
	return err
}

// DeleteConnectorRule takes an account away from a project, reporting whether it had it.
func (t *Tx) DeleteConnectorRule(project, accountID string) (bool, error) {
	res, err := t.tx.ExecContext(t.ctx, `DELETE FROM connector_access WHERE project = ? AND account_id = ?`, project, accountID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ConnectorRules lists the rules.
func (r Reader) ConnectorRules() ([]ConnectorRule, error) {
	rows, err := r.q.QueryContext(r.ctx, `SELECT project, account_id, host, path, services, read_only, send_mail FROM connector_access ORDER BY project = '*', host, path, account_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ConnectorRule
	for rows.Next() {
		var c ConnectorRule
		var services string
		if err := rows.Scan(&c.Project, &c.AccountID, &c.Host, &c.Path, &services, &c.ReadOnly, &c.SendMail); err != nil {
			return nil, err
		}
		c.Services = strings.Fields(services)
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
func (t *Tx) LogConnectorCall(who, account, service, tool, outcome, approvedBy string, keep time.Duration) error {
	if _, err := t.tx.ExecContext(t.ctx, `DELETE FROM connector_calls WHERE at < ?`, nanos(t.now.Add(-keep))); err != nil {
		return err
	}
	_, err := t.tx.ExecContext(t.ctx, `INSERT INTO connector_calls (at, who, account, service, tool, outcome, approved_by) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		nanos(t.now), who, account, service, tool, outcome, approvedBy)
	return err
}

// HasConnectorCall reports whether any recorded connector call exists for who.
func (r Reader) HasConnectorCall(who string) (bool, error) {
	if who == "" {
		return false, nil
	}
	var n int
	err := r.q.QueryRowContext(r.ctx, `SELECT COUNT(1) FROM connector_calls WHERE who = ? LIMIT 1`, who).Scan(&n)
	if err != nil {
		return false, err
	}
	return n > 0, nil
}
