package store

import (
	"database/sql"
	"errors"
	"time"
)

// ── feature requests (what this host's agents asked agent-mesh to add) ──
// The mirror of the bug reports above, in a table of its own: the two trails never answer each other.

// FeatureRequest is one post to the tracker: a new issue (`filed`) or a comment (`commented`).
type FeatureRequest struct {
	Signature string
	Action    string
	Issue     int
	URL       string
	AgentID   string
	At        time.Time
}

// AddFeatureRequest records a post.
func (t *Tx) AddFeatureRequest(f FeatureRequest) error {
	_, err := t.tx.ExecContext(t.ctx, `INSERT INTO feature_requests (signature, action, issue, url, agent_id, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		f.Signature, f.Action, f.Issue, f.URL, f.AgentID, nanos(f.At))
	return err
}

// LastFeatureRequest returns the latest post of a signature at or after since, or nil when there is none.
func (r Reader) LastFeatureRequest(signature string, since time.Time) (*FeatureRequest, error) {
	row := r.q.QueryRowContext(r.ctx, `SELECT signature, action, issue, url, agent_id, created_at FROM feature_requests
		WHERE signature = ? AND created_at >= ? ORDER BY id DESC LIMIT 1`, signature, nanos(since))
	var f FeatureRequest
	var at int64
	if err := row.Scan(&f.Signature, &f.Action, &f.Issue, &f.URL, &f.AgentID, &at); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	f.At = time.Unix(0, at)
	return &f, nil
}

// CountFeatureRequests counts the posts of an action (`filed` or `commented`) at or after since.
func (r Reader) CountFeatureRequests(action string, since time.Time) (int, error) {
	var n int
	err := r.q.QueryRowContext(r.ctx, `SELECT COUNT(*) FROM feature_requests WHERE action = ? AND created_at >= ?`,
		action, nanos(since)).Scan(&n)
	return n, err
}
