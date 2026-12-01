package store

import (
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
