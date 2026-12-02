package store

import (
	"database/sql"
	"errors"
	"time"
)

// ── bug reports (what this host's agents posted to agent-mesh's tracker) ──

// BugReport is one post to the tracker: a new issue (`filed`) or a comment (`commented`).
type BugReport struct {
	Signature string
	Action    string
	Issue     int
	URL       string
	AgentID   string
	At        time.Time
}

// AddBugReport records a post.
func (t *Tx) AddBugReport(b BugReport) error {
	_, err := t.tx.ExecContext(t.ctx, `INSERT INTO bug_reports (signature, action, issue, url, agent_id, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		b.Signature, b.Action, b.Issue, b.URL, b.AgentID, nanos(b.At))
	return err
}

// LastBugReport returns the latest post of a signature at or after since, or nil when there is none.
func (r Reader) LastBugReport(signature string, since time.Time) (*BugReport, error) {
	row := r.q.QueryRowContext(r.ctx, `SELECT signature, action, issue, url, agent_id, created_at FROM bug_reports
		WHERE signature = ? AND created_at >= ? ORDER BY id DESC LIMIT 1`, signature, nanos(since))
	var b BugReport
	var at int64
	if err := row.Scan(&b.Signature, &b.Action, &b.Issue, &b.URL, &b.AgentID, &at); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	b.At = time.Unix(0, at)
	return &b, nil
}

// CountBugReports counts the posts of an action (`filed` or `commented`) at or after since.
func (r Reader) CountBugReports(action string, since time.Time) (int, error) {
	var n int
	err := r.q.QueryRowContext(r.ctx, `SELECT COUNT(*) FROM bug_reports WHERE action = ? AND created_at >= ?`,
		action, nanos(since)).Scan(&n)
	return n, err
}
