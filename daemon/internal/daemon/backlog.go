package daemon

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/ids"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// Held work (the backlog, migration 0020): the run's lead keeps a task it would start a fresh worker for in
// `$(mesh dir)/backlog.md` today (ORCHESTRATE, "Holding work for a group"); the daemon stores it so a restart, the
// brief, the run overview and the apps keep it. A row is a task's text with its repo and area, added by the lead or a
// device and shown in `mesh brief`/`mesh backlog`/the overview. The daemon never starts a worker for it: it tells the
// run's lead when an area reaches a worker's worth (`backlog.group_at`), when a worker of that repo reports done, and
// when the user asks for one to start now.

// AddBacklogItem stores a piece of work for later.
func (d *Daemon) AddBacklogItem(ctx context.Context, req *connect.Request[v1.AddBacklogItemRequest]) (*connect.Response[v1.AddBacklogItemResponse], error) {
	actor := auth.ActorFrom(ctx)
	m := req.Msg
	body := strings.TrimSpace(m.Body)
	if body == "" {
		return nil, invalid("no task text given (--body)")
	}
	if strings.TrimSpace(m.Repo) == "" {
		return nil, invalid("name the repo the work is for (--repo)")
	}
	top, err := d.repoTop(ctx, m.Repo)
	if err != nil {
		return nil, err
	}
	runID, err := scopedRun(actor, m.RunId)
	if err != nil {
		return nil, err
	}
	if runID == "" {
		return nil, invalid("name the run to hold it in (--run-id)")
	}
	r := d.store.Read(ctx)
	run, err := r.GetRun(runID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, notFound("no run %q", runID)
	}
	if err != nil {
		return nil, err
	}
	if run.Status != v1.RunStatus_RUN_STATUS_OPEN {
		return nil, failedPrecondition("run %s is closed: there is no worker to hold this for", runID)
	}
	area := strings.TrimSpace(m.Area)
	groupAt, err := d.settingInt(r, "backlog.group_at")
	if err != nil {
		return nil, err
	}
	out := &v1.AddBacklogItemResponse{}
	var ring string
	_, err = d.write(ctx, m.Meta, agentmeshv1connect.MeshServiceAddBacklogItemProcedure, out, func(t *store.Tx) error {
		// The run can close between the read above and this write: hold nothing on a closed run.
		cur, err := t.GetRun(runID)
		if err != nil {
			return err
		}
		if cur.Status != v1.RunStatus_RUN_STATUS_OPEN {
			return failedPrecondition("run %s is closed: there is no worker to hold this for", runID)
		}
		b := &v1.BacklogItem{Id: ids.New("b", 10), RunId: runID, Repo: top, Area: area, Body: body,
			Why: strings.TrimSpace(m.Why), From: t.Actor, CreatedAt: tsOf(t.Now())}
		if err := t.PutBacklogItem(b); err != nil {
			return err
		}
		out.Item = b
		if groupAt <= 0 {
			return nil
		}
		items, err := t.BacklogIn(runID, top, area)
		if err != nil {
			return err
		}
		if len(items) != groupAt {
			return nil // the first row that reaches the group's worth, not one on every row after it
		}
		root, err := d.runRoot(t.Reader, runID)
		if err != nil {
			return nil // no lead to tell; the row is stored
		}
		if _, err := tellTx(t, root, backlogGroupLine(root, top, area, len(items), b)); err != nil {
			return err
		}
		ring = root.Id
		return nil
	})
	if err != nil {
		return nil, err
	}
	if ring != "" {
		d.deliverSoon(ring)
	}
	return connect.NewResponse(out), nil
}

// backlogGroupLine is the hint a lead gets when an area reaches a worker's worth.
func backlogGroupLine(root *v1.Agent, repo, area string, n int, last *v1.BacklogItem) string {
	where := filepath.Base(repo)
	if area != "" {
		where += " / " + area
	}
	return fmt.Sprintf("[mesh backlog] %s has %d task(s) held for later (a worker's worth): %s. Start the group with one worker, "+
		"or send one as a follow-up (`mesh backlog` lists them).", where, n, firstLineOf(last.Body, 100))
}

// ListBacklog lists the work held in a run.
func (d *Daemon) ListBacklog(ctx context.Context, req *connect.Request[v1.ListBacklogRequest]) (*connect.Response[v1.ListBacklogResponse], error) {
	runID, err := scopedReadRun(auth.ActorFrom(ctx), req.Msg.RunId)
	if err != nil {
		return nil, err
	}
	items, err := d.store.Read(ctx).BacklogItems(runID)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&v1.ListBacklogResponse{Items: items}), nil
}

// RemoveBacklogItem drops a held piece of work: it will not be started.
func (d *Daemon) RemoveBacklogItem(ctx context.Context, req *connect.Request[v1.RemoveBacklogItemRequest]) (*connect.Response[v1.RemoveBacklogItemResponse], error) {
	actor := auth.ActorFrom(ctx)
	r := d.store.Read(ctx)
	b, err := r.GetBacklogItem(req.Msg.Id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, notFound("no held work %q (`mesh backlog`)", req.Msg.Id)
	}
	if err != nil {
		return nil, err
	}
	if own := runScope(actor); own != "" && own != b.RunId {
		return nil, notFound("no held work %q", req.Msg.Id)
	}
	out := &v1.RemoveBacklogItemResponse{}
	_, err = d.write(ctx, req.Msg.Meta, agentmeshv1connect.MeshServiceRemoveBacklogItemProcedure, out, func(t *store.Tx) error {
		return t.DeleteBacklogItem(req.Msg.Id)
	})
	if errors.Is(err, store.ErrNotFound) {
		return nil, notFound("no held work %q", req.Msg.Id) // removed meanwhile
	}
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(out), nil
}

// RequestBacklogStart marks a held piece of work as asked for now (the user's "start now") and tells the run's lead,
// which starts it (or says why not): the daemon never spawns a worker for a lead's held work.
func (d *Daemon) RequestBacklogStart(ctx context.Context, req *connect.Request[v1.RequestBacklogStartRequest]) (*connect.Response[v1.RequestBacklogStartResponse], error) {
	actor := auth.ActorFrom(ctx)
	r := d.store.Read(ctx)
	b, err := r.GetBacklogItem(req.Msg.Id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, notFound("no held work %q (`mesh backlog`)", req.Msg.Id)
	}
	if err != nil {
		return nil, err
	}
	if own := runScope(actor); own != "" && own != b.RunId {
		return nil, notFound("no held work %q", req.Msg.Id)
	}
	out := &v1.RequestBacklogStartResponse{}
	var ring string
	_, err = d.write(ctx, req.Msg.Meta, agentmeshv1connect.MeshServiceRequestBacklogStartProcedure, out, func(t *store.Tx) error {
		cur, err := t.GetBacklogItem(req.Msg.Id)
		if errors.Is(err, store.ErrNotFound) {
			return notFound("no held work %q", req.Msg.Id)
		}
		if err != nil {
			return err
		}
		if run, err := t.GetRun(cur.RunId); err != nil {
			return err
		} else if run.Status != v1.RunStatus_RUN_STATUS_OPEN {
			return failedPrecondition("run %s is closed: nothing will start it", cur.RunId)
		}
		out.Item = cur
		if cur.RequestedAt != nil {
			return nil // already asked: the mark stands and the lead is not told again
		}
		cur.RequestedAt = tsOf(t.Now())
		if err := t.PutBacklogItem(cur); err != nil {
			return err
		}
		root, err := d.runRoot(t.Reader, cur.RunId)
		if err != nil {
			return nil // no lead to tell; the mark is stored
		}
		where := filepath.Base(cur.Repo)
		if cur.Area != "" {
			where += " / " + cur.Area
		}
		if _, err := tellTx(t, root, fmt.Sprintf("[mesh backlog] the user asks to start %s (%s): %s. Start it now, or tell them why not.",
			cur.Id, where, firstLineOf(cur.Body, 120))); err != nil {
			return err
		}
		ring = root.Id
		return nil
	})
	if err != nil {
		return nil, err
	}
	if ring != "" {
		d.deliverSoon(ring)
	}
	return connect.NewResponse(out), nil
}

// backlogHintSoon tells the run's lead, after a worker of the repo reported done, that work is held there: it can
// take one as a follow-up or start the area. One hint per done.
func (d *Daemon) backlogHintSoon(runID, agentID string) {
	d.goBG(func() {
		ctx, cancel := d.stopCtx()
		defer cancel()
		r := d.store.Read(ctx)
		a, err := r.GetAgent(agentID)
		if err != nil || a.Role != v1.AgentRole_AGENT_ROLE_WORKER || a.Repo == "" {
			return
		}
		items, err := r.BacklogItems(runID)
		if err != nil {
			return
		}
		var held []*v1.BacklogItem
		areas := map[string]bool{}
		for _, b := range items {
			if sameDir(b.Repo, a.Repo) {
				held = append(held, b)
				areas[b.Area] = true
			}
		}
		if len(held) == 0 {
			return
		}
		root, err := d.runRoot(r, runID)
		if err != nil || root.Id == a.Id {
			return
		}
		names := make([]string, 0, len(areas))
		for area := range areas {
			if area == "" {
				area = "no area"
			}
			names = append(names, area)
		}
		line := fmt.Sprintf("[mesh backlog] %s reported done in %s; %d task(s) are held there for later (%s). "+
			"Send one as a follow-up, or start the area (`mesh backlog`).", a.Name, filepath.Base(a.Repo), len(held), strings.Join(names, ", "))
		var ring string
		if err := d.store.Write(ctx, nil, "", func(t *store.Tx) error {
			if _, err := tellTx(t, root, line); err != nil {
				return err
			}
			ring = root.Id
			return nil
		}); err != nil {
			d.log.Warn("backlog hint", "agent", a.Name, "err", err)
			return
		}
		if ring != "" {
			d.deliverSoon(ring)
		}
	})
}
