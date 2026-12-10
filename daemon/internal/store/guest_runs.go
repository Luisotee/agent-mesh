package store

import (
	"database/sql"
	"errors"
	"time"
)

// GuestRun is a run this host made for a run of a paired host: the caller's run id is the key a retried create
// looks it up by, and the bridge agent is the root that host leads it through.
type GuestRun struct {
	HostID        string
	LocalRunID    string
	RunID         string
	BridgeAgentID string
	CreatedAt     time.Time
}

// PutGuestRun records a guest run under the caller's own run id (a retried create finds it again).
func (t *Tx) PutGuestRun(g GuestRun) error {
	_, err := t.tx.ExecContext(t.ctx, `INSERT INTO guest_runs (host_id, local_run_id, run_id, bridge_agent_id, created_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (host_id, local_run_id) DO UPDATE SET run_id = excluded.run_id,
			bridge_agent_id = excluded.bridge_agent_id`,
		g.HostID, g.LocalRunID, g.RunID, g.BridgeAgentID, nanos(g.CreatedAt))
	return err
}

// GuestRunByLocalRun returns the guest run a host created for its own run id here, if it has one.
func (r Reader) GuestRunByLocalRun(hostID, localRunID string) (GuestRun, error) {
	g := GuestRun{HostID: hostID, LocalRunID: localRunID}
	var created int64
	err := r.q.QueryRowContext(r.ctx, `SELECT run_id, bridge_agent_id, created_at FROM guest_runs
		WHERE host_id = ? AND local_run_id = ?`, hostID, localRunID).Scan(&g.RunID, &g.BridgeAgentID, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return GuestRun{}, ErrNotFound
	}
	if err != nil {
		return GuestRun{}, err
	}
	g.CreatedAt = time.Unix(0, created)
	return g, nil
}

// DeleteGuestRun forgets one guest run row.
func (t *Tx) DeleteGuestRun(hostID, localRunID string) error {
	_, err := t.tx.ExecContext(t.ctx, `DELETE FROM guest_runs WHERE host_id = ? AND local_run_id = ?`,
		hostID, localRunID)
	return err
}

// ListGuestRuns returns every guest run this host made, oldest first.
func (r Reader) ListGuestRuns() ([]GuestRun, error) {
	rows, err := r.q.QueryContext(r.ctx, `SELECT host_id, local_run_id, run_id, bridge_agent_id, created_at
		FROM guest_runs ORDER BY created_at, run_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []GuestRun
	for rows.Next() {
		var g GuestRun
		var created int64
		if err := rows.Scan(&g.HostID, &g.LocalRunID, &g.RunID, &g.BridgeAgentID, &created); err != nil {
			return nil, err
		}
		g.CreatedAt = time.Unix(0, created)
		out = append(out, g)
	}
	return out, rows.Err()
}
