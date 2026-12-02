package store

import (
	"database/sql"
	"errors"

	"google.golang.org/protobuf/proto"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

// ── secrets (the user's keys and tokens: the value is encrypted by the caller, the metadata is a SecretInfo) ──

// PutSecret inserts or replaces a secret: its metadata and its already encrypted value.
func (t *Tx) PutSecret(info *v1.SecretInfo, keyID string, sealed []byte) error {
	b, err := proto.Marshal(info)
	if err != nil {
		return err
	}
	_, err = t.tx.ExecContext(t.ctx, `INSERT INTO secrets (name, key_id, value, updated_at, data) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (name) DO UPDATE SET key_id = excluded.key_id, value = excluded.value,
		updated_at = excluded.updated_at, data = excluded.data`, info.Name, keyID, sealed, nanos(t.now), b)
	return err
}

// PutSecretInfo replaces a secret's metadata and keeps its value.
func (t *Tx) PutSecretInfo(info *v1.SecretInfo) (bool, error) {
	b, err := proto.Marshal(info)
	if err != nil {
		return false, err
	}
	res, err := t.tx.ExecContext(t.ctx, `UPDATE secrets SET data = ? WHERE name = ?`, b, info.Name)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// DeleteSecret removes a secret, reporting whether it was there.
func (t *Tx) DeleteSecret(name string) (bool, error) {
	res, err := t.tx.ExecContext(t.ctx, `DELETE FROM secrets WHERE name = ?`, name)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// GetSecretInfo returns one secret's metadata.
func (r Reader) GetSecretInfo(name string) (*v1.SecretInfo, error) {
	return scanOne(r, `SELECT data FROM secrets WHERE name = ?`, []any{name}, &v1.SecretInfo{})
}

// ListSecretInfos returns every secret's metadata by name.
func (r Reader) ListSecretInfos() ([]*v1.SecretInfo, error) {
	return scanAll(r, `SELECT data FROM secrets ORDER BY name`, nil, func() *v1.SecretInfo { return &v1.SecretInfo{} })
}

// SecretSealed returns a secret's encrypted value and the id of the key that sealed it. Only the code that uses a
// secret (the broker, ssh signing) calls it.
func (r Reader) SecretSealed(name string) (keyID string, sealed []byte, err error) {
	err = r.q.QueryRowContext(r.ctx, `SELECT key_id, value FROM secrets WHERE name = ?`, name).Scan(&keyID, &sealed)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil, ErrNotFound
	}
	return keyID, sealed, err
}

// CountSecrets is how many secrets are stored.
func (r Reader) CountSecrets() (int, error) {
	var n int
	err := r.q.QueryRowContext(r.ctx, `SELECT COUNT(*) FROM secrets`).Scan(&n)
	return n, err
}
