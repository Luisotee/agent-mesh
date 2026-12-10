package store

import (
	"database/sql"
	"errors"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

// Knowledge leases (migration 0041, lease.proto). On the home: the leases and their record. On the host that placed
// a worker on a host it does not own: the leases it renews. No token is ever stored here but its hash (`tokens`).

// leaseLogKeep is how many lines of the lease record are kept: the oldest go first.
const leaseLogKeep = 5000

// PutLease creates or updates a lease. `ended` marks one that was revoked, replaced or reached its cap.
func (t *Tx) PutLease(l *v1.Lease) error {
	b, err := proto.Marshal(l)
	if err != nil {
		return err
	}
	_, err = t.tx.ExecContext(t.ctx, `INSERT INTO knowledge_leases (id, minted_by, created_at, ended, data) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET ended = excluded.ended, data = excluded.data`,
		l.Id, l.MintedBy, nanos(l.CreatedAt.AsTime()), boolInt(l.RevokedAt != nil), b)
	return err
}

// GetLease returns one lease.
func (r Reader) GetLease(id string) (*v1.Lease, error) {
	return scanOne(r, `SELECT data FROM knowledge_leases WHERE id = ?`, []any{id}, &v1.Lease{})
}

// ListLeases returns the leases not ended, or with `all` every one, newest first (at most 200 then).
func (r Reader) ListLeases(all bool) ([]*v1.Lease, error) {
	if all {
		return scanAll(r, `SELECT data FROM knowledge_leases ORDER BY created_at DESC LIMIT 200`, nil, func() *v1.Lease { return &v1.Lease{} })
	}
	return scanAll(r, `SELECT data FROM knowledge_leases WHERE ended = 0 ORDER BY created_at DESC`, nil, func() *v1.Lease { return &v1.Lease{} })
}

// AppendLeaseLog adds a line to the lease record and keeps the newest leaseLogKeep.
func (t *Tx) AppendLeaseLog(leaseID, action, detail string) error {
	if _, err := t.tx.ExecContext(t.ctx, `INSERT INTO lease_log (at, lease_id, action, detail) VALUES (?, ?, ?, ?)`,
		nanos(t.now), leaseID, action, detail); err != nil {
		return err
	}
	_, err := t.tx.ExecContext(t.ctx, `DELETE FROM lease_log WHERE seq <= (SELECT MAX(seq) FROM lease_log) - ?`, leaseLogKeep)
	return err
}

// LeaseLog returns the record's lines, newest first: one lease's, or every lease's for an empty id.
func (r Reader) LeaseLog(leaseID string, limit int) ([]*v1.LeaseLogEntry, error) {
	q, args := `SELECT seq, at, lease_id, action, detail FROM lease_log ORDER BY seq DESC LIMIT ?`, []any{limit}
	if leaseID != "" {
		q, args = `SELECT seq, at, lease_id, action, detail FROM lease_log WHERE lease_id = ? ORDER BY seq DESC LIMIT ?`, []any{leaseID, limit}
	}
	rows, err := r.q.QueryContext(r.ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*v1.LeaseLogEntry
	for rows.Next() {
		e := &v1.LeaseLogEntry{}
		var at int64
		if err := rows.Scan(&e.Seq, &at, &e.LeaseId, &e.Action, &e.Detail); err != nil {
			return nil, err
		}
		e.At = timestamppb.New(time.Unix(0, at))
		out = append(out, e)
	}
	return out, rows.Err()
}

// RemoteLease is a lease this host renews for a worker it placed on a host it does not own.
type RemoteLease struct {
	LeaseID       string
	MirrorAgentID string
	HostID        string // the worker's host (a `hosts` row id)
	Home          string // the home's host row id; "" when this host is the home
	RemoteAgentID string
	RemoteRunID   string
	CapAt         time.Time
	CreatedAt     time.Time
}

// PutRemoteLease records a lease to renew.
func (t *Tx) PutRemoteLease(l RemoteLease) error {
	_, err := t.tx.ExecContext(t.ctx, `INSERT INTO remote_leases (lease_id, mirror_agent_id, host_id, home, remote_agent_id,
		remote_run_id, cap_at, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, l.LeaseID, l.MirrorAgentID, l.HostID, l.Home,
		l.RemoteAgentID, l.RemoteRunID, nanos(l.CapAt), nanos(t.now))
	return err
}

// DeleteRemoteLease forgets a lease this host renewed.
func (t *Tx) DeleteRemoteLease(leaseID string) error {
	_, err := t.tx.ExecContext(t.ctx, `DELETE FROM remote_leases WHERE lease_id = ?`, leaseID)
	return err
}

// ListRemoteLeases returns the leases this host renews, oldest first.
func (r Reader) ListRemoteLeases() ([]RemoteLease, error) {
	rows, err := r.q.QueryContext(r.ctx, `SELECT lease_id, mirror_agent_id, host_id, home, remote_agent_id, remote_run_id,
		cap_at, created_at FROM remote_leases ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RemoteLease
	for rows.Next() {
		var l RemoteLease
		var capAt, created int64
		if err := rows.Scan(&l.LeaseID, &l.MirrorAgentID, &l.HostID, &l.Home, &l.RemoteAgentID, &l.RemoteRunID, &capAt, &created); err != nil {
			return nil, err
		}
		l.CapAt, l.CreatedAt = time.Unix(0, capAt), time.Unix(0, created)
		out = append(out, l)
	}
	return out, rows.Err()
}

// RemoteLeaseOf returns the lease this host renews for a mirror agent.
func (r Reader) RemoteLeaseOf(mirrorAgentID string) (RemoteLease, error) {
	var l RemoteLease
	var capAt, created int64
	err := r.q.QueryRowContext(r.ctx, `SELECT lease_id, mirror_agent_id, host_id, home, remote_agent_id, remote_run_id, cap_at,
		created_at FROM remote_leases WHERE mirror_agent_id = ?`, mirrorAgentID).Scan(&l.LeaseID, &l.MirrorAgentID, &l.HostID,
		&l.Home, &l.RemoteAgentID, &l.RemoteRunID, &capAt, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return l, ErrNotFound
	}
	l.CapAt, l.CreatedAt = time.Unix(0, capAt), time.Unix(0, created)
	return l, err
}
