package store

import (
	"google.golang.org/protobuf/proto"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

// ── hosts ──

// PutHost inserts or replaces a paired host.
func (t *Tx) PutHost(h *v1.Host) error {
	b, err := proto.Marshal(h)
	if err != nil {
		return err
	}
	lastSeen := int64(0)
	if h.LastSeenAt != nil {
		lastSeen = h.LastSeenAt.AsTime().UnixNano()
	}
	unreachable := 0
	if h.Unreachable {
		unreachable = 1
	}
	_, err = t.tx.ExecContext(t.ctx, `INSERT INTO hosts (id, host_id, name, added_at, last_seen_at, unreachable, data)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET host_id = excluded.host_id, name = excluded.name,
			added_at = excluded.added_at, last_seen_at = excluded.last_seen_at,
			unreachable = excluded.unreachable, data = excluded.data`,
		h.Id, h.HostId, h.Name, h.AddedAt.AsTime().UnixNano(), lastSeen, unreachable, b)
	return err
}

// DeleteHost removes a paired host, the guest runs this daemon led on it, and what waited to reach it.
func (t *Tx) DeleteHost(id string) error {
	if _, err := t.tx.ExecContext(t.ctx, `DELETE FROM remote_runs WHERE host_id = ?`, id); err != nil {
		return err
	}
	if err := t.DeleteOutboxHost(id); err != nil {
		return err
	}
	_, err := t.tx.ExecContext(t.ctx, `DELETE FROM hosts WHERE id = ?`, id)
	return err
}

// GetHost returns one paired host by id.
func (r Reader) GetHost(id string) (*v1.Host, error) {
	return scanOne(r, `SELECT data FROM hosts WHERE id = ?`, []any{id}, &v1.Host{})
}

// GetHostByHostID returns one paired host by the other daemon's id.
func (r Reader) GetHostByHostID(hostID string) (*v1.Host, error) {
	return scanOne(r, `SELECT data FROM hosts WHERE host_id = ?`, []any{hostID}, &v1.Host{})
}

// HostsNamed returns the paired hosts with this name.
func (r Reader) HostsNamed(name string) ([]*v1.Host, error) {
	return scanAll(r, `SELECT data FROM hosts WHERE name = ? ORDER BY added_at DESC`, []any{name},
		func() *v1.Host { return &v1.Host{} })
}

// ListHosts returns every paired host, newest first.
func (r Reader) ListHosts() ([]*v1.Host, error) {
	return scanAll(r, `SELECT data FROM hosts ORDER BY added_at DESC`, nil, func() *v1.Host { return &v1.Host{} })
}

// ── remote runs ──

// PutRemoteRun inserts or replaces a run on a paired host that this one leads.
func (t *Tx) PutRemoteRun(rr *v1.RemoteRun) error {
	b, err := proto.Marshal(rr)
	if err != nil {
		return err
	}
	_, err = t.tx.ExecContext(t.ctx, `INSERT INTO remote_runs (id, host_id, run_id, local_run_id, created_at, data)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET host_id = excluded.host_id, run_id = excluded.run_id,
			local_run_id = excluded.local_run_id, data = excluded.data`,
		rr.Id, rr.HostId, rr.RunId, rr.LocalRunId, rr.CreatedAt.AsTime().UnixNano(), b)
	return err
}

// GetRemoteRun returns one remote run by its id here.
func (r Reader) GetRemoteRun(id string) (*v1.RemoteRun, error) {
	return scanOne(r, `SELECT data FROM remote_runs WHERE id = ?`, []any{id}, &v1.RemoteRun{})
}

// GetRemoteRunByRunID returns the remote run for a run id on this host and a paired host.
func (r Reader) GetRemoteRunByRunID(hostID, runID string) (*v1.RemoteRun, error) {
	return scanOne(r, `SELECT data FROM remote_runs WHERE host_id = ? AND run_id = ?`, []any{hostID, runID},
		&v1.RemoteRun{})
}

// GetRemoteRunByLocalRun returns the remote run a local run leads on a paired host, if it leads one there.
func (r Reader) GetRemoteRunByLocalRun(hostID, localRunID string) (*v1.RemoteRun, error) {
	return scanOne(r, `SELECT data FROM remote_runs WHERE host_id = ? AND local_run_id = ?`,
		[]any{hostID, localRunID}, &v1.RemoteRun{})
}

// ListRemoteRuns returns every remote run, newest first.
func (r Reader) ListRemoteRuns() ([]*v1.RemoteRun, error) {
	return scanAll(r, `SELECT data FROM remote_runs ORDER BY created_at DESC`, nil,
		func() *v1.RemoteRun { return &v1.RemoteRun{} })
}

// ListRemoteRunsByLocalRun returns the guest runs this host leads for a local run, newest first.
func (r Reader) ListRemoteRunsByLocalRun(localRunID string) ([]*v1.RemoteRun, error) {
	return scanAll(r, `SELECT data FROM remote_runs WHERE local_run_id = ? ORDER BY created_at DESC`,
		[]any{localRunID}, func() *v1.RemoteRun { return &v1.RemoteRun{} })
}
