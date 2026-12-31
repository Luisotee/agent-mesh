package daemon

import (
	"context"
	"errors"
	"fmt"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// write runs a write action in one transaction, idempotently: a mutation id the caller already used returns
// the stored response without running fn again (replayed is then true), even past the write's expiry, and a
// new write past its expiry is refused. fn fills out; the events it appends carry the actor and the mutation
// id.
func (d *Daemon) write(ctx context.Context, meta *v1.RequestMeta, procedure string, out proto.Message,
	fn func(t *store.Tx) error) (replayed bool, err error) {
	return d.writeRedacted(ctx, meta, procedure, out, fn, nil)
}

// writeRedacted is write, with redact returning the message to store in the mutation record: a response that
// carries a secret (a guest run's token) is stored without it, so a retry replays no secret from the database.
// out keeps its secret for the caller; redact must not modify it.
func (d *Daemon) writeRedacted(ctx context.Context, meta *v1.RequestMeta, procedure string, out proto.Message,
	fn func(t *store.Tx) error, redact func(proto.Message) proto.Message) (replayed bool, err error) {
	actor := auth.ActorFrom(ctx)
	if actor == nil {
		return false, connect.NewError(connect.CodeUnauthenticated, errors.New("no actor"))
	}
	mid := meta.GetMutationId()
	err = d.store.Write(ctx, actor, mid, func(t *store.Tx) error {
		if mid != "" {
			proc, resp, err := t.Mutation(actor.Id, mid)
			switch {
			case err == nil && proc != procedure:
				return reusedMutation(mid, proc)
			case err == nil:
				replayed = true
				return proto.Unmarshal(resp, out)
			case !errors.Is(err, store.ErrNotFound):
				return err
			}
		}
		// Checked here, after the lookup (a retry of an applied write gets its result, however late) and
		// inside the transaction (a write that waited for the lock past its expiry doesn't run late).
		if err := d.expired(ctx, meta, t.Now()); err != nil {
			return err
		}
		if err := stillLeads(ctx, t.Reader); err != nil {
			return err
		}
		if err := fn(t); err != nil {
			return err
		}
		if mid == "" {
			return nil
		}
		stored := out
		if redact != nil {
			stored = redact(out)
		}
		b, err := proto.Marshal(stored)
		if err != nil {
			return err
		}
		return t.PutMutation(actor.Id, mid, procedure, b)
	})
	return replayed, err
}

// reusedMutation refuses a mutation id the caller already used for another procedure.
func reusedMutation(mid, proc string) error {
	return connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("mutation id %s was already used for %s", mid, proc))
}

// replayOf reads into out the answer an actor's write with this mutation id already got, and reports whether there is one.
func (d *Daemon) replayOf(r store.Reader, actorID string, meta *v1.RequestMeta, procedure string, out proto.Message) bool {
	mid := meta.GetMutationId()
	if mid == "" {
		return false
	}
	proc, resp, err := r.Mutation(actorID, mid)
	return err == nil && proc == procedure && proto.Unmarshal(resp, out) == nil
}
