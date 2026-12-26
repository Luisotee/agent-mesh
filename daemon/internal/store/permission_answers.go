package store

import (
	"slices"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"google.golang.org/protobuf/proto"
)

// Permission answers (migration 0074).

// PutPermissionAnswer stores how a held prompt was answered.
func (t *Tx) PutPermissionAnswer(a *v1.PermissionAnswer) error {
	b, err := proto.Marshal(a)
	if err != nil {
		return err
	}
	_, err = t.tx.ExecContext(t.ctx, `INSERT OR REPLACE INTO permission_answers (id, run_id, agent_id, created_at, data)
		VALUES (?, ?, ?, ?, ?)`, a.Id, a.RunId, a.AgentId, nanos(a.At.AsTime()), b)
	return err
}

// PermissionAnswers returns a run's newest answers, oldest first.
func (r Reader) PermissionAnswers(runID string, limit int) ([]*v1.PermissionAnswer, error) {
	out, err := scanAll(r, `SELECT data FROM permission_answers WHERE run_id = ? ORDER BY created_at DESC LIMIT ?`,
		[]any{runID, limit}, func() *v1.PermissionAnswer { return &v1.PermissionAnswer{} })
	slices.Reverse(out)
	return out, err
}
