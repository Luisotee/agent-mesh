package store

import (
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

// ── guidance (migration 0029): the user's guidance per scope, and its versions ──

// PutGuidance records a change of a scope's guidance: a new version with the whole text, and the scope's current text
// (removed when the body is empty). It returns the note with its version id.
func (t *Tx) PutGuidance(scope, body, by string, keep int) (*v1.GuidanceNote, error) {
	at := t.Now()
	res, err := t.tx.ExecContext(t.ctx, `INSERT INTO guidance_versions (scope, created_at, data) VALUES (?, ?, ?)`,
		scope, nanos(at), []byte{})
	if err != nil {
		return nil, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, err
	}
	ver := &v1.GuidanceVersion{Id: id, Scope: scope, Body: body, By: by, At: timestamppb.New(at)}
	b, err := proto.Marshal(ver)
	if err != nil {
		return nil, err
	}
	if _, err := t.tx.ExecContext(t.ctx, `UPDATE guidance_versions SET data = ? WHERE id = ?`, b, id); err != nil {
		return nil, err
	}
	if keep > 0 {
		if _, err := t.tx.ExecContext(t.ctx, `DELETE FROM guidance_versions WHERE scope = ? AND id NOT IN
			(SELECT id FROM guidance_versions WHERE scope = ? ORDER BY id DESC LIMIT ?)`, scope, scope, keep); err != nil {
			return nil, err
		}
	}
	n := &v1.GuidanceNote{Scope: scope, Body: body, UpdatedAt: timestamppb.New(at), UpdatedBy: by, Version: id}
	if body == "" {
		_, err = t.tx.ExecContext(t.ctx, `DELETE FROM guidance WHERE scope = ?`, scope)
		return n, err
	}
	nb, err := proto.Marshal(n)
	if err != nil {
		return nil, err
	}
	_, err = t.tx.ExecContext(t.ctx, `INSERT INTO guidance (scope, updated_at, data) VALUES (?, ?, ?)
		ON CONFLICT (scope) DO UPDATE SET updated_at = excluded.updated_at, data = excluded.data`, scope, nanos(at), nb)
	return n, err
}

// GetGuidance returns a scope's current guidance (ErrNotFound when it has none).
func (r Reader) GetGuidance(scope string) (*v1.GuidanceNote, error) {
	return scanOne(r, `SELECT data FROM guidance WHERE scope = ?`, []any{scope}, &v1.GuidanceNote{})
}

// ListGuidance returns every scope that has guidance, by scope.
func (r Reader) ListGuidance() ([]*v1.GuidanceNote, error) {
	return scanAll(r, `SELECT data FROM guidance ORDER BY scope`, nil, func() *v1.GuidanceNote { return &v1.GuidanceNote{} })
}

// GuidanceVersions returns a scope's versions, newest first; limit 0 is all of them.
func (r Reader) GuidanceVersions(scope string, limit int) ([]*v1.GuidanceVersion, error) {
	if limit <= 0 {
		limit = -1
	}
	return scanAll(r, `SELECT data FROM guidance_versions WHERE scope = ? ORDER BY id DESC LIMIT ?`,
		[]any{scope, limit}, func() *v1.GuidanceVersion { return &v1.GuidanceVersion{} })
}

// GuidanceVersion returns one version by id, and the one before it in its scope (nil for the first).
func (r Reader) GuidanceVersion(id int64) (cur, prev *v1.GuidanceVersion, err error) {
	cur, err = scanOne(r, `SELECT data FROM guidance_versions WHERE id = ?`, []any{id}, &v1.GuidanceVersion{})
	if err != nil {
		return nil, nil, err
	}
	prev, err = scanOne(r, `SELECT data FROM guidance_versions WHERE scope = ? AND id < ? ORDER BY id DESC LIMIT 1`,
		[]any{cur.Scope, id}, &v1.GuidanceVersion{})
	if err == ErrNotFound {
		return cur, nil, nil
	}
	return cur, prev, err
}
