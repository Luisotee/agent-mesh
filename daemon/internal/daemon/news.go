package daemon

import (
	"context"
	"errors"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/notice"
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

// keepUnread puts a notice in the unread list. A tag that is not its agent's own names one thing (a pull request, a
// device, a request), so what was told of it before goes, whoever the new word is for; an agent's other notices stay,
// each until it is read.
func keepUnread(t *store.Tx, ev *v1.Event, n *notice.Notice, kept bool) error {
	if n.Tag != "" && n.Tag != n.AgentID {
		if _, err := t.DropUnreadTag(n.Tag); err != nil {
			return err
		}
	}
	if !kept {
		return nil
	}
	runID := ""
	if n.AgentID != "" {
		a, err := t.GetAgent(n.AgentID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		runID = a.GetRunId()
	}
	return t.PutUnread(ev, runID)
}

// dropUnreadTag removes what was told under a tag once it is over, and tells the apps and the phones.
func (d *Daemon) dropUnreadTag(ctx context.Context, tag string) {
	var seqs []int64
	err := d.store.Write(ctx, nil, "", func(t *store.Tx) error {
		var err error
		seqs, err = t.DropUnreadTag(tag)
		if err != nil || len(seqs) == 0 {
			return err
		}
		_, err = t.AppendEvent(&v1.Event{Payload: &v1.Event_ReadMarked{ReadMarked: &v1.ReadMarked{Notices: seqs}}})
		return err
	})
	if err != nil && ctx.Err() == nil {
		d.log.Warn("dropping unread notices", "tag", tag, "err", err)
		return
	}
	if d.push != nil && len(seqs) > 0 {
		d.push.cancelGone(ctx, seqs)
	}
}

// MarkRead moves how far the user has read a run, or the notices of every run, forward.
func (d *Daemon) MarkRead(ctx context.Context, req *connect.Request[v1.MarkReadRequest]) (*connect.Response[v1.MarkReadResponse], error) {
	out := &v1.MarkReadResponse{}
	// The agents whose unread notices went: a phone's notification of theirs can go too.
	var read []string
	if _, err := d.write(ctx, req.Msg.Meta, agentmeshv1connect.MeshServiceMarkReadProcedure, out, func(t *store.Tx) error {
		if len(req.Msg.Seen) > 0 {
			if len(req.Msg.Seen) > store.MaxUnread {
				return invalid("more notices than the host keeps unread")
			}
			// Seen is not read: nothing is dropped.
			_, err := t.AppendEvent(&v1.Event{Payload: &v1.Event_ReadMarked{ReadMarked: &v1.ReadMarked{Seen: req.Msg.Seen}}})
			return err
		}
		if len(req.Msg.Notices) > 0 {
			if len(req.Msg.Notices) > store.MaxUnread {
				return invalid("more notices than the host keeps unread")
			}
			agents, err := t.DropUnread(req.Msg.Notices)
			if err != nil {
				return err
			}
			read = agents
			_, err = t.AppendEvent(&v1.Event{Payload: &v1.Event_ReadMarked{ReadMarked: &v1.ReadMarked{Notices: req.Msg.Notices}}})
			return err
		}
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
		// An app from before the unread list marks every run's notices on opening its bell: that is its own mark, and
		// leaves the list alone.
		if run != nil {
			if read, err = t.DropUnreadRun(run.Id, seq); err != nil {
				return err
			}
		}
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
	if d.push != nil && len(read) > 0 {
		d.push.cancelRead(context.WithoutCancel(ctx), read)
	}
	if d.push != nil && len(req.Msg.Seen) > 0 {
		var from string
		if actor := auth.ActorFrom(ctx); actor != nil {
			from = actor.Id
		}
		d.push.cancelSeen(context.WithoutCancel(ctx), req.Msg.Seen, from)
	}
	return connect.NewResponse(out), nil
}
