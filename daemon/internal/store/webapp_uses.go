package store

import "time"

// WebappUse is one courier of a web app, as recorded for `mesh webapps`.
type WebappUse struct {
	At                time.Time
	Site, Label, Kind string
	RunID, CallerID   string
	AgentID           string
	Rerouted          string
}

// webappUseKeep is how long a courier's row is kept.
const webappUseKeep = 30 * 24 * time.Hour

// PutWebappUse records a courier's start and drops the rows past webappUseKeep.
func (t *Tx) PutWebappUse(u WebappUse) error {
	if _, err := t.tx.ExecContext(t.ctx, `INSERT OR IGNORE INTO webapp_uses (at, site, label, kind, run_id, caller_id, agent_id)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, u.At.UnixNano(), u.Site, u.Label, u.Kind, u.RunID, u.CallerID, u.AgentID); err != nil {
		return err
	}
	_, err := t.tx.ExecContext(t.ctx, `DELETE FROM webapp_uses WHERE at < ?`, u.At.Add(-webappUseKeep).UnixNano())
	return err
}

// MarkWebappReroute records why a courier's question was re-run on a CLI (the first reason stands).
func (t *Tx) MarkWebappReroute(agentID, why string) error {
	_, err := t.tx.ExecContext(t.ctx, `UPDATE webapp_uses SET rerouted = ? WHERE agent_id = ? AND rerouted = ''`, why, agentID)
	return err
}

// WebappUses lists the couriers of a site started at or after since, oldest first.
func (r Reader) WebappUses(site string, since time.Time) ([]WebappUse, error) {
	rows, err := r.q.QueryContext(r.ctx, `SELECT at, label, kind, run_id, caller_id, agent_id, rerouted
		FROM webapp_uses WHERE site = ? AND at >= ? ORDER BY at, id`, site, since.UnixNano())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []WebappUse
	for rows.Next() {
		var u WebappUse
		var at int64
		u.Site = site
		if err := rows.Scan(&at, &u.Label, &u.Kind, &u.RunID, &u.CallerID, &u.AgentID, &u.Rerouted); err != nil {
			return nil, err
		}
		u.At = time.Unix(0, at)
		out = append(out, u)
	}
	return out, rows.Err()
}
