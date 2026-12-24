package daemon

import (
	"context"
	"errors"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// What is new for the user on a lead, and what they have read (docs/apps.md, "New for you"). The host keeps both, so
// what is read on one device is read on all.

// noteNews says a run has something new for the user.
func noteNews(t *store.Tx, runID, agentID string) error {
	run, err := t.GetRun(runID)
	if err != nil {
		return err
	}
	ev, err := t.AppendEvent(&v1.Event{RunId: runID, AgentId: agentID, Payload: &v1.Event_RunNews{RunNews: &v1.RunNews{}}})
	if err != nil {
		return err
	}
	run.NewsSeq = ev.Seq
	return t.UpdateRun(run)
}

// MarkRead moves how far the user has read a run, or the notices of every run, forward.
func (d *Daemon) MarkRead(ctx context.Context, req *connect.Request[v1.MarkReadRequest]) (*connect.Response[v1.MarkReadResponse], error) {
	out := &v1.MarkReadResponse{}
	if _, err := d.write(ctx, req.Msg.Meta, agentmeshv1connect.MeshServiceMarkReadProcedure, out, func(t *store.Tx) error {
		last, err := t.LastSeq()
		if err != nil {
			return err
		}
		seq := min(req.Msg.Seq, last)
		var run *v1.Run
		var had int64
		if req.Msg.RunId == "" {
			had, err = t.ActivityRead()
		} else if run, err = t.GetRun(req.Msg.RunId); errors.Is(err, store.ErrNotFound) {
			return connect.NewError(connect.CodeNotFound, errors.New("no run "+req.Msg.RunId))
		} else if err == nil {
			had = run.ReadSeq
		}
		if err != nil {
			return err
		}
		out.ReadSeq = max(had, seq)
		if seq <= had {
			return nil
		}
		if run == nil {
			err = t.PutActivityRead(seq)
		} else {
			run.ReadSeq = seq
			err = t.UpdateRun(run)
		}
		if err != nil {
			return err
		}
		_, err = t.AppendEvent(&v1.Event{RunId: req.Msg.RunId, Payload: &v1.Event_ReadMarked{ReadMarked: &v1.ReadMarked{Seq: seq}}})
		return err
	}); err != nil {
		return nil, err
	}
	return connect.NewResponse(out), nil
}
