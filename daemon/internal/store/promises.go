package store

import (
	"google.golang.org/protobuf/proto"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

// Promises (migration 0076): promised word between two agents, held so the daemon can ring, tell and hand it over.

func (t *Tx) PutPromise(p *v1.Promise) error {
	raw, err := proto.Marshal(p)
	if err != nil {
		return err
	}
	_, err = t.tx.ExecContext(t.ctx, `INSERT INTO promises (id, promiser_id, waiter_id, promiser_run_id, waiter_run_id, outcome, created_at, data) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET promiser_id = excluded.promiser_id, waiter_id = excluded.waiter_id, promiser_run_id = excluded.promiser_run_id, waiter_run_id = excluded.waiter_run_id, outcome = excluded.outcome, data = excluded.data`,
		p.Id, p.PromiserId, p.WaiterId, p.PromiserRunId, p.WaiterRunId, p.Outcome, nanos(p.CreatedAt.AsTime()), raw)
	return err
}

// Promises returns every promise, oldest first.
func (r Reader) Promises() ([]*v1.Promise, error) {
	return scanAll(r, `SELECT data FROM promises ORDER BY created_at, id`, nil, func() *v1.Promise { return &v1.Promise{} })
}

// PromisesFor returns the promises an agent waits on or owes, oldest first.
func (r Reader) PromisesFor(agentID string) ([]*v1.Promise, error) {
	return scanAll(r, `SELECT data FROM promises WHERE promiser_id = ? OR waiter_id = ? ORDER BY created_at, id`,
		[]any{agentID, agentID}, func() *v1.Promise { return &v1.Promise{} })
}

// OpenPromisesFor returns the open promises an agent waits on or owes, oldest first.
func (r Reader) OpenPromisesFor(agentID string) ([]*v1.Promise, error) {
	return scanAll(r, `SELECT data FROM promises WHERE (promiser_id = ? OR waiter_id = ?) AND outcome = '' ORDER BY created_at, id`,
		[]any{agentID, agentID}, func() *v1.Promise { return &v1.Promise{} })
}

// OpenPromises returns every open promise, oldest first.
func (r Reader) OpenPromises() ([]*v1.Promise, error) {
	return scanAll(r, `SELECT data FROM promises WHERE outcome = '' ORDER BY created_at, id`, nil, func() *v1.Promise { return &v1.Promise{} })
}

// GetPromise returns one promise; ErrNotFound when it is not held (any more).
func (r Reader) GetPromise(id string) (*v1.Promise, error) {
	return scanOne(r, `SELECT data FROM promises WHERE id = ?`, []any{id}, &v1.Promise{})
}
