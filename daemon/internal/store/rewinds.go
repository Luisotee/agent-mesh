package store

import (
	"strings"

	"google.golang.org/protobuf/proto"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

// Rewind is one time an agent was taken back, with what putting it back needs.
type Rewind struct {
	*v1.Rewind
	OldSession string // the conversation it left, "" when the conversation did not go back
	Saved      string // the snapshot of its files just before, "" when no file did
	Restored   string // and the one just after
	Note       string // what the agent is still to be told
}

// PutRewind inserts or replaces a rewind.
func (t *Tx) PutRewind(r Rewind) error {
	b, err := proto.Marshal(r.Rewind)
	if err != nil {
		return err
	}
	_, err = t.tx.ExecContext(t.ctx, `INSERT INTO rewinds (id, agent_id, time, old_session, saved, restored, note, data)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET restored = excluded.restored, note = excluded.note, data = excluded.data`,
		r.Id, r.AgentId, r.Time.AsTime().UnixNano(), r.OldSession, r.Saved, r.Restored, r.Note, b)
	return err
}

// TakeRewindNote is what an agent is still to be told of its rewinds, oldest first, which is then told.
func (t *Tx) TakeRewindNote(agentID string) (string, error) {
	rows, err := t.Rewinds(agentID)
	if err != nil {
		return "", err
	}
	var notes []string
	for _, r := range rows {
		if r.Note != "" {
			notes = append(notes, r.Note)
		}
	}
	if len(notes) == 0 {
		return "", nil
	}
	_, err = t.tx.ExecContext(t.ctx, `UPDATE rewinds SET note = '' WHERE agent_id = ?`, agentID)
	return strings.Join(notes, "\n"), err
}

// Rewinds is an agent's rewinds, oldest first.
func (r Reader) Rewinds(agentID string) ([]Rewind, error) {
	rows, err := r.q.QueryContext(r.ctx, `SELECT old_session, saved, restored, note, data FROM rewinds WHERE agent_id = ? ORDER BY time, id`, agentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Rewind
	for rows.Next() {
		rw := Rewind{Rewind: &v1.Rewind{}}
		var data []byte
		if err := rows.Scan(&rw.OldSession, &rw.Saved, &rw.Restored, &rw.Note, &data); err != nil {
			return nil, err
		}
		if err := proto.Unmarshal(data, rw.Rewind); err != nil {
			return nil, err
		}
		out = append(out, rw)
	}
	return out, rows.Err()
}
