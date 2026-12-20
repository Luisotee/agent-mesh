package store

import "time"

// QueuedAsk is a routed ask waiting for a free courier slot of a web app (`webappQueue`).
type QueuedAsk struct {
	ID, Site, Label, Body, CBody, Top, Job string
	Research                               bool
	Request, Actor                         []byte // the marshalled AskRequest and Actor
	Deadline                               time.Time
}

// PutQueuedAsk stores a queued ask.
func (t *Tx) PutQueuedAsk(q QueuedAsk) error {
	research := 0
	if q.Research {
		research = 1
	}
	_, err := t.tx.ExecContext(t.ctx, `INSERT OR REPLACE INTO webapp_queue (id, site, label, body, cbody, top, research, job, request, actor, deadline)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, q.ID, q.Site, q.Label, q.Body, q.CBody, q.Top, research, q.Job, q.Request, q.Actor, q.Deadline.UnixNano())
	return err
}

// DeleteQueuedAsk drops a queued ask once its courier started or a CLI took it.
func (t *Tx) DeleteQueuedAsk(id string) error {
	_, err := t.tx.ExecContext(t.ctx, `DELETE FROM webapp_queue WHERE id = ?`, id)
	return err
}

// WebappQueued lists the web app asks still waiting, the earliest deadline first.
func (r Reader) WebappQueued() ([]QueuedAsk, error) {
	rows, err := r.q.QueryContext(r.ctx, `SELECT id, site, label, body, cbody, top, research, job, request, actor, deadline FROM webapp_queue ORDER BY deadline`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []QueuedAsk
	for rows.Next() {
		var q QueuedAsk
		var research int
		var deadline int64
		if err := rows.Scan(&q.ID, &q.Site, &q.Label, &q.Body, &q.CBody, &q.Top, &research, &q.Job, &q.Request, &q.Actor, &deadline); err != nil {
			return nil, err
		}
		q.Research = research != 0
		q.Deadline = time.Unix(0, deadline)
		out = append(out, q)
	}
	return out, rows.Err()
}
