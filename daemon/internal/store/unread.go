package store

import (
	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"google.golang.org/protobuf/proto"
)

// MaxUnread is the most notices kept unread: the oldest go first.
const MaxUnread = 500

// UnreadNotices lists the notices not read yet, oldest first; of one run's agents when runID is given.
func (r Reader) UnreadNotices(runID string) ([]*v1.Event, error) {
	return scanAll(r, `SELECT data FROM unread_notices WHERE ?1 = '' OR run_id = ?1 ORDER BY seq`, []any{runID}, func() *v1.Event { return &v1.Event{} })
}

// PutUnread keeps a notice's event as unread; runID is the run of the agent it is about.
func (t *Tx) PutUnread(ev *v1.Event, runID string) error {
	b, err := proto.Marshal(ev)
	if err != nil {
		return err
	}
	n := ev.GetUserNotice()
	if _, err := t.tx.ExecContext(t.ctx, `INSERT INTO unread_notices (seq, run_id, agent_id, tag, data) VALUES (?, ?, ?, ?, ?)`,
		ev.Seq, runID, n.GetAgentId(), n.GetTag(), b); err != nil {
		return err
	}
	_, err = t.tx.ExecContext(t.ctx, `DELETE FROM unread_notices WHERE seq <= (SELECT seq FROM unread_notices ORDER BY seq DESC LIMIT 1 OFFSET ?)`, MaxUnread)
	return err
}

// DropUnread removes the notices of these numbers and returns the agents they were about.
func (t *Tx) DropUnread(seqs []int64) ([]string, error) {
	var agents []string
	for _, seq := range seqs {
		got, err := t.dropUnread(`seq = ?`, seq)
		if err != nil {
			return nil, err
		}
		for _, d := range got {
			agents = append(agents, d.Agent)
		}
	}
	return agents, nil
}

// DropUnreadRun removes a run's notices up to seq: its lead's chat was read.
func (t *Tx) DropUnreadRun(runID string, seq int64) ([]string, error) {
	got, err := t.dropUnread(`run_id = ? AND seq <= ?`, runID, seq)
	var agents []string
	for _, d := range got {
		agents = append(agents, d.Agent)
	}
	return agents, err
}

// DropUnreadTag removes the notices of a tag and returns their numbers: what they told is over.
func (t *Tx) DropUnreadTag(tag string) ([]int64, error) {
	got, err := t.dropUnread(`tag = ?`, tag)
	var seqs []int64
	for _, d := range got {
		seqs = append(seqs, d.Seq)
	}
	return seqs, err
}

type droppedNotice struct {
	Seq   int64
	Agent string
}

// dropUnread removes what `where` (a fixed condition of this file) picks.
func (t *Tx) dropUnread(where string, args ...any) ([]droppedNotice, error) {
	rows, err := t.tx.QueryContext(t.ctx, `DELETE FROM unread_notices WHERE `+where+` RETURNING seq, agent_id`, args...) //nolint:gosec // G202: every `where` is a constant of this file, its values are bound
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []droppedNotice
	for rows.Next() {
		var d droppedNotice
		if err := rows.Scan(&d.Seq, &d.Agent); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// PutAsked keeps the number of the notice that last told the user of what an agent waits on them for: a pull request
// that is ready, else a question, plan or prompt.
func (t *Tx) PutAsked(agentID string, ready bool, seq int64) error {
	_, err := t.tx.ExecContext(t.ctx, `INSERT OR REPLACE INTO asked_notices (agent_id, ready, seq) VALUES (?, ?, ?)`, agentID, ready, seq)
	return err
}

// AskedNotices is each agent's latest such notice, of one of the two sorts.
func (r Reader) AskedNotices(ready bool) (map[string]int64, error) {
	rows, err := r.q.QueryContext(r.ctx, `SELECT agent_id, seq FROM asked_notices WHERE ready = ?`, ready)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var id string
		var seq int64
		if err := rows.Scan(&id, &seq); err != nil {
			return nil, err
		}
		out[id] = seq
	}
	return out, rows.Err()
}
