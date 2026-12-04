package store

import (
	"database/sql"
	"time"

	"google.golang.org/protobuf/proto"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

// ── knowledge store (the user's hosts and notes; nothing secret) ──

// PutKnowledgeHost inserts or replaces a host of the knowledge store.
func (t *Tx) PutKnowledgeHost(h *v1.KnowledgeHost) error {
	b, err := proto.Marshal(h)
	if err != nil {
		return err
	}
	_, err = t.tx.ExecContext(t.ctx, `INSERT INTO knowledge_hosts (name, updated_at, data) VALUES (?, ?, ?)
		ON CONFLICT (name) DO UPDATE SET updated_at = excluded.updated_at, data = excluded.data`,
		h.Name, nanos(t.now), b)
	return err
}

// DeleteKnowledgeHost removes a host of the knowledge store, reporting whether it was there.
func (t *Tx) DeleteKnowledgeHost(name string) (bool, error) {
	res, err := t.tx.ExecContext(t.ctx, `DELETE FROM knowledge_hosts WHERE name = ?`, name)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// GetKnowledgeHost returns one host of the knowledge store.
func (r Reader) GetKnowledgeHost(name string) (*v1.KnowledgeHost, error) {
	return scanOne(r, `SELECT data FROM knowledge_hosts WHERE name = ?`, []any{name}, &v1.KnowledgeHost{})
}

// ListKnowledgeHosts returns every host of the knowledge store by name.
func (r Reader) ListKnowledgeHosts() ([]*v1.KnowledgeHost, error) {
	return scanAll(r, `SELECT data FROM knowledge_hosts ORDER BY name`, nil, func() *v1.KnowledgeHost { return &v1.KnowledgeHost{} })
}

// PutKnowledgeNote inserts or replaces a note of the knowledge store.
func (t *Tx) PutKnowledgeNote(n *v1.KnowledgeNote) error {
	b, err := proto.Marshal(n)
	if err != nil {
		return err
	}
	_, err = t.tx.ExecContext(t.ctx, `INSERT INTO knowledge_notes (name, updated_at, data) VALUES (?, ?, ?)
		ON CONFLICT (name) DO UPDATE SET updated_at = excluded.updated_at, data = excluded.data`,
		n.Name, nanos(t.now), b)
	return err
}

// DeleteKnowledgeNote removes a note of the knowledge store, reporting whether it was there.
func (t *Tx) DeleteKnowledgeNote(name string) (bool, error) {
	res, err := t.tx.ExecContext(t.ctx, `DELETE FROM knowledge_notes WHERE name = ?`, name)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// GetKnowledgeNote returns one note of the knowledge store.
func (r Reader) GetKnowledgeNote(name string) (*v1.KnowledgeNote, error) {
	return scanOne(r, `SELECT data FROM knowledge_notes WHERE name = ?`, []any{name}, &v1.KnowledgeNote{})
}

// ListKnowledgeNotes returns every note of the knowledge store by name.
func (r Reader) ListKnowledgeNotes() ([]*v1.KnowledgeNote, error) {
	return scanAll(r, `SELECT data FROM knowledge_notes ORDER BY name`, nil, func() *v1.KnowledgeNote { return &v1.KnowledgeNote{} })
}

// ── knowledge versions (migration 0033) ──

// Kept versions: the newest few of an entry, and a cap over all entries so names made and deleted over and over leave
// no unbounded history.
const (
	knowledgeVersionsPerEntry = 20
	knowledgeVersionsTotal    = 1000
)

// KnowledgeVersionRow is one stored version: the entry's own message (a host or a note, marshalled) and whether the
// version is its deletion.
type KnowledgeVersionRow struct {
	Version int32
	At      time.Time
	Deleted bool
	Data    []byte
}

// NextKnowledgeVersion is the number the next version of an entry takes (1 for the first), counting deletions.
func (r Reader) NextKnowledgeVersion(entry, name string) (int32, error) {
	var n sql.NullInt64
	err := r.q.QueryRowContext(r.ctx, `SELECT MAX(version) FROM knowledge_versions WHERE entry = ? AND name = ?`, entry, name).Scan(&n)
	if err != nil {
		return 0, err
	}
	return int32(n.Int64) + 1, nil
}

// PutKnowledgeVersion records a version of an entry (data: the host or note message; agent: written by an agent), and
// drops the versions past the per-entry and the total caps. An entry's newest version that an agent did not write is
// never dropped, so an agent that edits an entry over and over cannot push the user's text out of its history.
func (t *Tx) PutKnowledgeVersion(entry, name string, version int32, deleted, agent bool, data []byte) error {
	del, ag := 0, 0
	if deleted {
		del = 1
	}
	if agent {
		ag = 1
	}
	if _, err := t.tx.ExecContext(t.ctx, `INSERT INTO knowledge_versions (entry, name, version, created_at, deleted, agent, data) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		entry, name, version, nanos(t.now), del, ag, data); err != nil {
		return err
	}
	const keptNewestOfUser = `(agent = 0 AND version = (SELECT MAX(k2.version) FROM knowledge_versions k2
		WHERE k2.entry = knowledge_versions.entry AND k2.name = knowledge_versions.name AND k2.agent = 0))`
	if _, err := t.tx.ExecContext(t.ctx, `DELETE FROM knowledge_versions WHERE entry = ? AND name = ? AND version <= ? AND NOT `+keptNewestOfUser,
		entry, name, version-knowledgeVersionsPerEntry); err != nil {
		return err
	}
	_, err := t.tx.ExecContext(t.ctx, `DELETE FROM knowledge_versions WHERE rowid IN
		(SELECT rowid FROM knowledge_versions WHERE NOT `+keptNewestOfUser+` ORDER BY created_at DESC, rowid DESC LIMIT -1 OFFSET ?)`, knowledgeVersionsTotal)
	return err
}

// KnowledgeVersions returns an entry's versions, newest first (limit 0 is all kept).
func (r Reader) KnowledgeVersions(entry, name string, limit int) ([]KnowledgeVersionRow, error) {
	if limit <= 0 {
		limit = -1
	}
	rows, err := r.q.QueryContext(r.ctx, `SELECT version, created_at, deleted, data FROM knowledge_versions
		WHERE entry = ? AND name = ? ORDER BY version DESC LIMIT ?`, entry, name, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []KnowledgeVersionRow
	for rows.Next() {
		var v KnowledgeVersionRow
		var at int64
		var del int
		if err := rows.Scan(&v.Version, &at, &del, &v.Data); err != nil {
			return nil, err
		}
		v.At, v.Deleted = time.Unix(0, at), del != 0
		out = append(out, v)
	}
	return out, rows.Err()
}
