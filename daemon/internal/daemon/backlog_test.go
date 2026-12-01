package daemon_test

import (
	"context"
	"strings"
	"testing"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
)

// addBacklog adds one row for the held world's worker repo.
func addBacklog(t *testing.T, h *heldWorld, area, body string) *v1.BacklogItem {
	t.Helper()
	res, err := h.asLead.AddBacklogItem(context.Background(), connect.NewRequest(&v1.AddBacklogItemRequest{
		Meta: meta(""), Repo: h.a.Repo, Area: area, Body: body}))
	if err != nil {
		t.Fatal(err)
	}
	return res.Msg.Item
}

func TestHeldWorkIsStoredListedAndShownInTheBriefAndOverview(t *testing.T) {
	t.Parallel()
	h := startHeld(t)
	ctx := context.Background()
	b := addBacklog(t, h, "relay", "Fix the retry loop")
	if b.Id == "" || b.Repo != h.a.Repo || b.Area != "relay" || b.Body != "Fix the retry loop" || b.RunId != h.run.Id {
		t.Fatalf("stored %v", b)
	}
	l, err := h.asLead.ListBacklog(ctx, connect.NewRequest(&v1.ListBacklogRequest{}))
	if err != nil || len(l.Msg.Items) != 1 || l.Msg.Items[0].Id != b.Id {
		t.Fatalf("ListBacklog: %v %v", l, err)
	}
	// A read-only device may see it; a device adds for a run it names.
	if ro, err := h.device.Mesh.ListBacklog(ctx, connect.NewRequest(&v1.ListBacklogRequest{})); err != nil || len(ro.Msg.Items) != 1 {
		t.Fatalf("a device lists: %v %v", ro, err)
	}
	if _, err := h.device.Mesh.AddBacklogItem(ctx, connect.NewRequest(&v1.AddBacklogItemRequest{
		Meta: meta(""), RunId: h.run.Id, Repo: h.a.Repo, Area: "relay", Body: "another"})); err != nil {
		t.Fatalf("a device adds: %v", err)
	}
	if _, err := h.device.Mesh.AddBacklogItem(ctx, connect.NewRequest(&v1.AddBacklogItemRequest{
		Meta: meta(""), Repo: h.a.Repo, Body: "no run"})); err == nil {
		t.Fatal("a device's add with no run was accepted")
	}
	// The lead's brief and the run overview show what it holds.
	brief, err := h.asLead.GetBrief(ctx, connect.NewRequest(&v1.GetBriefRequest{}))
	if err != nil || !strings.Contains(brief.Msg.Text, "held for later:") || !strings.Contains(brief.Msg.Text, b.Id) {
		t.Fatalf("the brief: %v %v", brief, err)
	}
	ov, err := h.device.Mesh.GetRunOverview(ctx, connect.NewRequest(&v1.GetRunOverviewRequest{RunId: h.run.Id}))
	if err != nil || len(ov.Msg.Overview.Backlog) != 2 {
		t.Fatalf("overview backlog: %v %v", ov, err)
	}
}

func TestHeldWorkCanBeRemovedAndItsStartRequested(t *testing.T) {
	t.Parallel()
	h := startHeld(t)
	ctx := context.Background()
	b := addBacklog(t, h, "relay", "Fix the retry loop")
	// The user's "start now" marks it and tells the lead.
	res, err := h.device.Mesh.RequestBacklogStart(ctx, connect.NewRequest(&v1.RequestBacklogStartRequest{Meta: meta(""), Id: b.Id}))
	if err != nil || res.Msg.Item.RequestedAt == nil {
		t.Fatalf("RequestBacklogStart: %v %v", res, err)
	}
	waitFor(t, "the lead told of the start request", func() bool { return hasBody(inbox(t, h.asLead), "the user asks to start") })
	// A root cannot see, remove or start another run's row.
	run2 := startRun(t, h.device.Mesh, "")
	other, err := h.device.Mesh.AddBacklogItem(ctx, connect.NewRequest(&v1.AddBacklogItemRequest{
		Meta: meta(""), RunId: run2.Id, Repo: h.a.Repo, Area: "relay", Body: "another run's work"}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.asLead.RemoveBacklogItem(ctx, connect.NewRequest(&v1.RemoveBacklogItemRequest{Meta: meta(""), Id: other.Msg.Item.Id})); code(err) != connect.CodeNotFound {
		t.Fatalf("removing another run's row: %v", err)
	}
	if _, err := h.asLead.RequestBacklogStart(ctx, connect.NewRequest(&v1.RequestBacklogStartRequest{Meta: meta(""), Id: other.Msg.Item.Id})); code(err) != connect.CodeNotFound {
		t.Fatalf("starting another run's row: %v", err)
	}
	if _, err := h.asLead.RemoveBacklogItem(ctx, connect.NewRequest(&v1.RemoveBacklogItemRequest{Meta: meta(""), Id: "b-nope"})); err == nil {
		t.Fatal("removing a row that is none")
	}
	if _, err := h.asLead.RemoveBacklogItem(ctx, connect.NewRequest(&v1.RemoveBacklogItemRequest{Meta: meta(""), Id: b.Id})); err != nil {
		t.Fatal(err)
	}
	if l, _ := h.asLead.ListBacklog(ctx, connect.NewRequest(&v1.ListBacklogRequest{})); len(l.Msg.Items) != 0 {
		t.Fatalf("after removing the row: %v", l.Msg.Items)
	}
}

// The daemon tells the lead when an area reaches backlog.group_at rows and when a worker of the repo reports done.
func TestHeldWorkHintsTheLead(t *testing.T) {
	t.Parallel()
	h := startHeld(t)
	h.set(t, "backlog.group_at", 2)
	addBacklog(t, h, "relay", "first")
	if hasBody(inbox(t, h.asLead), "a worker's worth") {
		t.Fatal("a hint for the first row of an area of two")
	}
	addBacklog(t, h, "relay", "second")
	waitFor(t, "the group hint", func() bool {
		return hasBody(inbox(t, h.asLead), "a worker's worth") && hasBody(inbox(t, h.asLead), "second")
	})
	addBacklog(t, h, "relay", "third")
	if n := countBody(inbox(t, h.asLead), "a worker's worth"); n != 1 {
		t.Fatalf("%d group hints after the third row", n)
	}
	// A worker of the repo reporting done hints the lead that work is held there.
	h.report(t, h.a, v1.MessageType_MESSAGE_TYPE_DONE)
	waitFor(t, "the done hint", func() bool { return hasBody(inbox(t, h.asLead), "reported done in") })
}

// countBody counts the messages whose body contains sub.
func countBody(msgs []*v1.Message, sub string) int {
	n := 0
	for _, m := range msgs {
		if strings.Contains(m.Body, sub) {
			n++
		}
	}
	return n
}
