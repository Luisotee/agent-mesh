package daemon_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/daemon"
)

// hostLinkOn is the device row on home that a paired host's link made.
func hostLinkOn(t *testing.T, home *harness) *v1.Device {
	t.Helper()
	list, err := home.device.Mesh.ListDevices(context.Background(), connect.NewRequest(&v1.ListDevicesRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range list.Msg.Devices {
		if d.Class == v1.ActorClass_ACTOR_CLASS_HOST {
			return d
		}
	}
	t.Fatal("no host link on the home host")
	return nil
}

func setOwned(t *testing.T, home *harness, id string, owned bool) {
	t.Helper()
	res, err := home.device.Mesh.SetHostOwned(context.Background(), connect.NewRequest(&v1.SetHostOwnedRequest{Meta: meta("own-" + id + map[bool]string{true: "-on", false: "-off"}[owned]), Device: id, Owned: owned}))
	if err != nil {
		t.Fatal(err)
	}
	if res.Msg.Device.Owned != owned {
		t.Fatalf("device after SetHostOwned: %v", res.Msg.Device)
	}
}

// One home per user: host A keeps no store of its own, it reads and writes the home's over the host link, and the
// home serves it only while it marks A's link as owned. A host that is linked but not owned gets nothing.
func TestAnOwnedHostUsesTheHomesStoreAndANotOwnedOneGetsNothing(t *testing.T) {
	t.Parallel()
	a, home, _, _ := pairedHosts(t) // A holds B's link: B is the home
	ctx := context.Background()
	if _, err := a.device.Mesh.SetSetting(ctx, connect.NewRequest(&v1.SetSettingRequest{Meta: meta("kh"), Key: "knowledge.home", Value: val(t, "b")})); err != nil {
		t.Fatal(err)
	}
	addKnowledgeHost(t, home.device.Mesh, "vps")
	link := hostLinkOn(t, home)
	if link.Owned {
		t.Fatal("a new host link is owned: it must be off by default")
	}

	// Not owned: every call is refused, the status says why, and nothing was told.
	if _, err := a.device.Mesh.ListKnowledge(ctx, connect.NewRequest(&v1.ListKnowledgeRequest{})); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("a host not owned reads the store: %v", err)
	}
	if _, err := a.device.Mesh.SetKnowledgeNote(ctx, connect.NewRequest(&v1.SetKnowledgeNoteRequest{Meta: meta("n1"), Name: "x", Body: "y"})); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("a host not owned writes a note: %v", err)
	}
	st, err := a.device.Mesh.KnowledgeStatus(ctx, connect.NewRequest(&v1.KnowledgeStatusRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	if st.Msg.Status.HasStore || !strings.Contains(st.Msg.Status.Reason, "not marked as owned") {
		t.Fatalf("status of a host not owned: %+v", st.Msg.Status)
	}

	// Owned: it reads the home's entries and writes to the home, and keeps no copy.
	setOwned(t, home, link.Id, true)
	res, err := a.device.Mesh.ListKnowledge(ctx, connect.NewRequest(&v1.ListKnowledgeRequest{}))
	if err != nil {
		t.Fatalf("an owned host reads: %v", err)
	}
	if len(res.Msg.Hosts) != 1 || res.Msg.Hosts[0].Name != "vps" || !strings.Contains(res.Msg.Markdown, "ops@10.0.0.7") {
		t.Fatalf("an owned host reads %+v", res.Msg)
	}
	if _, err := a.device.Mesh.SetKnowledgeNote(ctx, connect.NewRequest(&v1.SetKnowledgeNoteRequest{Meta: meta("n2"), Name: "deploys", Body: "tag, then push"})); err != nil {
		t.Fatalf("an owned host writes: %v", err)
	}
	if n, _ := home.device.Mesh.ListKnowledge(ctx, connect.NewRequest(&v1.ListKnowledgeRequest{Name: "deploys"})); n == nil || len(n.Msg.Notes) != 1 {
		t.Fatalf("the note is not on the home host: %v", n)
	}
	if local, _ := a.d.Store().Read(ctx).ListKnowledgeNotes(); len(local) != 0 {
		t.Fatalf("host A kept a copy of a note: %v", local)
	}
	if st, _ := a.device.Mesh.KnowledgeStatus(ctx, connect.NewRequest(&v1.KnowledgeStatusRequest{})); !st.Msg.Status.HasStore || st.Msg.Status.IsHome {
		t.Fatalf("status of an owned host: %+v", st.Msg.Status)
	}

	// Un-owning cuts it off at its next call.
	setOwned(t, home, link.Id, false)
	if _, err := a.device.Mesh.ListKnowledge(ctx, connect.NewRequest(&v1.ListKnowledgeRequest{})); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("a host un-owned still reads: %v", err)
	}
	if st, _ := a.device.Mesh.KnowledgeStatus(ctx, connect.NewRequest(&v1.KnowledgeStatusRequest{})); st.Msg.Status.HasStore {
		t.Fatalf("status after un-owning: %+v", st.Msg.Status)
	}
}

// With the home stopped, a read the last copy saved can answer is served from it and says so; a read it cannot
// answer fails at once and says the home is unreachable; nothing else of the host is affected.
func TestAnUnreachableHomeIsSaidPlainly(t *testing.T) {
	t.Parallel()
	a, home, _, _ := pairedHosts(t)
	ctx := context.Background()
	if _, err := a.device.Mesh.SetSetting(ctx, connect.NewRequest(&v1.SetSettingRequest{Meta: meta("kh"), Key: "knowledge.home", Value: val(t, "b")})); err != nil {
		t.Fatal(err)
	}
	addKnowledgeHost(t, home.device.Mesh, "vps")
	setOwned(t, home, hostLinkOn(t, home).Id, true)
	if _, err := a.device.Mesh.ListKnowledge(ctx, connect.NewRequest(&v1.ListKnowledgeRequest{})); err != nil {
		t.Fatal(err)
	}
	home.cancel()
	home.done <- <-home.done // stopped; the harness cleanup waits for the same signal
	// The full read above saved a copy: with the home down it is served, marked as a copy, not a refusal.
	copyResp, err := a.device.Mesh.ListKnowledge(ctx, connect.NewRequest(&v1.ListKnowledgeRequest{}))
	if err != nil {
		t.Fatalf("with the home stopped, the saved copy: %v", err)
	}
	if copyResp.Msg.Status == nil || copyResp.Msg.Status.Reachable || !strings.Contains(copyResp.Msg.Status.Reason, "showing the last copy saved") {
		t.Fatalf("the copy's status: %+v", copyResp.Msg.Status)
	}
	found := false
	for _, h := range copyResp.Msg.Hosts {
		found = found || h.Name == "vps"
	}
	if !found {
		t.Fatalf("the saved copy lacks the host: %v", copyResp.Msg.Hosts)
	}
	// A name the copy does not hold may exist on the home, so it is still refused plainly.
	_, err = a.device.Mesh.ListKnowledge(ctx, connect.NewRequest(&v1.ListKnowledgeRequest{Name: "no-such-host"}))
	if err == nil || !strings.Contains(err.Error(), "home host b unreachable") || !strings.Contains(err.Error(), "knowledge and secrets need it") {
		t.Fatalf("with the home stopped, a name the copy does not hold: %v", err)
	}
	if _, err := a.device.Mesh.ListHosts(ctx, connect.NewRequest(&v1.ListHostsRequest{})); err != nil {
		t.Fatalf("an unrelated call failed with the home down: %v", err)
	}
}

// Only the host's own device says which links are owned: a root of a run may not, and `--owned` is for host links.
func TestOnlyTheHostsOwnDeviceMarksAHostOwned(t *testing.T) {
	t.Parallel()
	w := startReviews(t)
	ctx := context.Background()
	if _, err := w.asRoot.SetHostOwned(ctx, connect.NewRequest(&v1.SetHostOwnedRequest{Meta: meta("o1"), Device: "dev-x", Owned: true})); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("a root marks a host owned: %v", err)
	}
	if _, err := w.device.Mesh.CreatePairing(ctx, connect.NewRequest(&v1.CreatePairingRequest{Meta: meta("p1"), Name: "phone", Owned: true})); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("an owned pairing that is not for a host: %v", err)
	}
	if _, err := w.device.Mesh.SetHostOwned(ctx, connect.NewRequest(&v1.SetHostOwnedRequest{Meta: meta("o2"), Device: "dev-nope", Owned: true})); connect.CodeOf(err) != connect.CodeNotFound {
		t.Fatalf("an unknown device: %v", err)
	}
}

// The knowledge store's notes and hosts are written by the user, the setup agent and any agent that is told the store (as
// an agent, with its author kept); what is the user's alone (an owner, secrets) is refused; a note's name and size are checked.
func TestKnowledgeWritesAreTheUsersAndTheSetupAgentsAndAreChecked(t *testing.T) {
	t.Parallel()
	w := startReviews(t)
	ctx := context.Background()
	// A root outside the setup run writes as an agent: the note carries its author and reads as data. Who owns a host stays
	// the user's.
	if res, err := w.asRoot.SetKnowledgeNote(ctx, connect.NewRequest(&v1.SetKnowledgeNoteRequest{Meta: meta("w1"), Name: "x", Body: "y"})); err != nil || !res.Msg.Note.UpdatedBy.GetAgent() || res.Msg.Note.Version != 1 {
		t.Fatalf("a root outside the setup run writes a note: %v %v", res, err)
	}
	if _, err := w.asRoot.SetKnowledgeHostOwner(ctx, connect.NewRequest(&v1.SetKnowledgeHostOwnerRequest{Meta: meta("w2"), Name: "x"})); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("a root outside the setup run sets an owner: %v", err)
	}
	if _, err := w.asRoot.DeleteKnowledgeNote(ctx, connect.NewRequest(&v1.DeleteKnowledgeNoteRequest{Meta: meta("w3"), Name: "x"})); err != nil {
		t.Fatalf("a root deletes its note: %v", err)
	}
	for _, bad := range []string{"Has Space", "UPPER", "", "-lead"} {
		if _, err := w.device.Mesh.SetKnowledgeNote(ctx, connect.NewRequest(&v1.SetKnowledgeNoteRequest{Meta: meta("b" + bad), Name: bad, Body: "y"})); connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("note name %q: %v", bad, err)
		}
	}
	if _, err := w.device.Mesh.SetKnowledgeNote(ctx, connect.NewRequest(&v1.SetKnowledgeNoteRequest{Meta: meta("big"), Name: "big", Body: strings.Repeat("x", 17<<10)})); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("a note over the limit: %v", err)
	}
	if _, err := w.device.Mesh.SetKnowledgeNote(ctx, connect.NewRequest(&v1.SetKnowledgeNoteRequest{Meta: meta("k"), Name: "k", Body: "y", Kinds: []string{"vim"}})); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Errorf("an unknown CLI kind: %v", err)
	}
	// An entry that names only copilot is not shown to a Claude worker.
	if _, err := w.device.Mesh.SetKnowledgeNote(ctx, connect.NewRequest(&v1.SetKnowledgeNoteRequest{Meta: meta("cp"), Name: "cp-only", Body: "y", Kinds: []string{"copilot"}})); err != nil {
		t.Fatal(err)
	}
	if res, err := w.asRoot.ListKnowledge(ctx, connect.NewRequest(&v1.ListKnowledgeRequest{})); err != nil || len(res.Msg.Notes) != 0 {
		t.Fatalf("a claude root reads a copilot-only note: %v %v", res, err)
	}
	if res, err := w.device.Mesh.ListKnowledge(ctx, connect.NewRequest(&v1.ListKnowledgeRequest{})); err != nil || len(res.Msg.Notes) != 1 {
		t.Fatalf("the user sees every entry: %v %v", res, err)
	}
}

// An agent of a host the home owns is told of the store and the host's rules file gets the block; un-owning the link
// takes both away at the host's next check. A host the home does not own tells its agents nothing.
func TestAnOwnedHostsAgentsAreToldAndAnUnownedHostsAreNot(t *testing.T) {
	t.Parallel()
	w := startReviews(t)
	home := startWith(t, "", func(c *daemon.Config) { c.Listen = "127.0.0.1:0" })
	ctx := context.Background()
	cp, err := home.device.Mesh.CreatePairing(ctx, connect.NewRequest(&v1.CreatePairingRequest{Meta: meta("link"), Name: "pc", ForHost: true}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.device.Mesh.AddHost(ctx, connect.NewRequest(&v1.AddHostRequest{Meta: meta("add"), Uri: cp.Msg.Uri, Name: "vps"})); err != nil {
		t.Fatal(err)
	}
	addKnowledgeHost(t, home.device.Mesh, "web")
	claudeMD := filepath.Join(w.home, ".claude", "CLAUDE.md")
	if err := os.MkdirAll(filepath.Dir(claudeMD), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(claudeMD, []byte("# mine\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := w.device.Mesh.SetSetting(ctx, connect.NewRequest(&v1.SetSettingRequest{Meta: meta("kh"), Key: "knowledge.home", Value: val(t, "vps")})); err != nil {
		t.Fatal(err)
	}
	brief := func() string {
		t.Helper()
		res, err := w.asRoot.GetBrief(ctx, connect.NewRequest(&v1.GetBriefRequest{RunId: w.run.Id}))
		if err != nil {
			t.Fatal(err)
		}
		return res.Msg.Text
	}
	check := func(what string, told bool) {
		t.Helper()
		waitFor(t, what, func() bool {
			b, _ := os.ReadFile(claudeMD)
			return strings.Contains(string(b), "agent-mesh:knowledge:begin") == told && strings.Contains(brief(), "mesh knowledge") == told
		})
	}
	// Not owned: the home refuses the host, so nothing is told and nothing is written.
	if _, err := w.device.Mesh.KnowledgeStatus(ctx, connect.NewRequest(&v1.KnowledgeStatusRequest{})); err != nil {
		t.Fatal(err)
	}
	check("a host not owned tells nothing", false)

	link := hostLinkOn(t, home)
	setOwned(t, home, link.Id, true)
	if _, err := w.device.Mesh.KnowledgeStatus(ctx, connect.NewRequest(&v1.KnowledgeStatusRequest{})); err != nil {
		t.Fatal(err)
	}
	check("an owned host tells its agents and writes the block", true)
	if b, _ := os.ReadFile(claudeMD); strings.Contains(string(b), "10.0.0.7") || strings.Contains(brief(), "10.0.0.7") {
		t.Error("the store's contents reached a rules file or a brief")
	}

	setOwned(t, home, link.Id, false)
	if _, err := w.device.Mesh.KnowledgeStatus(ctx, connect.NewRequest(&v1.KnowledgeStatusRequest{})); err != nil {
		t.Fatal(err)
	}
	check("un-owning removes the block and the pointer", false)
	if b, _ := os.ReadFile(claudeMD); string(b) != "# mine\n" {
		t.Errorf("the user's rules file after un-owning: %q", b)
	}
}

// A scan reads a file of the host without its secrets, only for the user and the setup agent, and never the daemon's
// own state.
func TestScanKnowledgeFileHidesSecretsAndRefusesOtherCallersAndTheStateDir(t *testing.T) {
	t.Parallel()
	w := startReviews(t)
	ctx := context.Background()
	notes := filepath.Join(w.home, "notes.md")
	if err := os.WriteFile(notes, []byte("web on 10.0.0.7\npassword: hunter2hunter2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := w.device.Mesh.ScanKnowledgeFile(ctx, connect.NewRequest(&v1.ScanKnowledgeFileRequest{Meta: meta("sc"), Path: notes}))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(res.Msg.Text, "hunter2") || !strings.Contains(res.Msg.Text, "web on 10.0.0.7") || len(res.Msg.Candidates) != 1 {
		t.Fatalf("scan: %+v", res.Msg)
	}
	if _, err := w.asRoot.ScanKnowledgeFile(ctx, connect.NewRequest(&v1.ScanKnowledgeFileRequest{Meta: meta("sc2"), Path: notes})); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("a root outside the setup run scans: %v", err)
	}
	if _, err := w.device.Mesh.ScanKnowledgeFile(ctx, connect.NewRequest(&v1.ScanKnowledgeFileRequest{Meta: meta("sc3"), Path: filepath.Join(w.state, "device.token")})); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("a scan of the state dir: %v", err)
	}
	if _, err := w.device.Mesh.ScanKnowledgeFile(ctx, connect.NewRequest(&v1.ScanKnowledgeFileRequest{Meta: meta("sc4"), Path: "relative.md"})); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("a relative path: %v", err)
	}
}
