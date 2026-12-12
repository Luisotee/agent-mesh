package daemon_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/daemon"
	"github.com/Luisotee/agent-mesh/daemon/internal/pairing"
	"github.com/Luisotee/agent-mesh/daemon/internal/relay"
)

// pairedHosts starts A and B, has B mint a host link, and adds it on A: the state every host test starts from.
func pairedHosts(t *testing.T) (a, b *harness, host *v1.Host, uriDaemon string) {
	t.Helper()
	a = startWith(t, "", nil)
	b = startWith(t, "", func(c *daemon.Config) { c.Listen = "127.0.0.1:0" })
	cp, err := b.device.Mesh.CreatePairing(context.Background(), connect.NewRequest(&v1.CreatePairingRequest{
		Meta: meta("host-link"), Name: "b-host", ForHost: true,
	}))
	if err != nil {
		t.Fatalf("B CreatePairing --for-host: %v", err)
	}
	p, err := pairing.ParseURI(cp.Msg.Uri)
	if err != nil {
		t.Fatalf("parse host link: %v", err)
	}
	if !p.ForHost {
		t.Fatalf("host link does not say k=host: %q", cp.Msg.Uri)
	}
	add, err := a.device.Mesh.AddHost(context.Background(), connect.NewRequest(&v1.AddHostRequest{
		Meta: meta("host-add"), Uri: cp.Msg.Uri, Name: "b",
	}))
	if err != nil {
		t.Fatalf("A AddHost: %v", err)
	}
	return a, b, add.Msg.Host, b.state
}

func TestAddHostPingRemove(t *testing.T) {
	t.Parallel()
	a, b, host, _ := pairedHosts(t)
	info, err := daemon.ReadInfo(b.state)
	if err != nil {
		t.Fatal(err)
	}
	if host.HostId != info.DaemonID || host.Name != "b" || host.CertFingerprint != info.CertFingerprint {
		t.Fatalf("host = %+v, daemon info %+v", host, info)
	}
	// The link file is beside the state dir, 0600, and never listed.
	link := filepath.Join(a.state, "hosts", host.HostId+".json")
	st, err := os.Stat(link)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("link file mode = %v, want 0600", st.Mode().Perm())
	}
	list, err := a.device.Mesh.ListHosts(context.Background(), connect.NewRequest(&v1.ListHostsRequest{}))
	if err != nil || len(list.Msg.Hosts) != 1 {
		t.Fatalf("ListHosts = %v, %v", list, err)
	}
	ping, err := a.device.Mesh.PingHost(context.Background(), connect.NewRequest(&v1.PingHostRequest{
		Meta: meta("host-ping"), Host: "b",
	}))
	if err != nil {
		t.Fatalf("PingHost: %v", err)
	}
	if ping.Msg.Host.Unreachable || ping.Msg.Version == "" || ping.Msg.Host.LastSeenAt == nil {
		t.Fatalf("ping = %+v", ping.Msg)
	}
	if _, err := a.device.Mesh.RemoveHost(context.Background(), connect.NewRequest(&v1.RemoveHostRequest{
		Meta: meta("host-remove"), Host: host.Id,
	})); err != nil {
		t.Fatalf("RemoveHost: %v", err)
	}
	if _, err := os.Stat(link); !os.IsNotExist(err) {
		t.Fatalf("link file still there: %v", err)
	}
	list, err = a.device.Mesh.ListHosts(context.Background(), connect.NewRequest(&v1.ListHostsRequest{}))
	if err != nil || len(list.Msg.Hosts) != 0 {
		t.Fatalf("ListHosts after remove = %v, %v", list, err)
	}
}

// TestPingHostRecordsAFailure: a host that does not answer is listed unreachable with why, and a retry with the
// same mutation id dials again instead of replaying the failure.
func TestPingHostRecordsAFailure(t *testing.T) {
	t.Parallel()
	a, b, host, _ := pairedHosts(t)
	b.stop()
	for i := 0; i < 2; i++ {
		_, err := a.device.Mesh.PingHost(context.Background(), connect.NewRequest(&v1.PingHostRequest{
			Meta: meta("host-ping-down"), Host: host.Id,
		}))
		if connect.CodeOf(err) != connect.CodeFailedPrecondition {
			t.Fatalf("ping %d of a stopped host = %v, want failed precondition", i, err)
		}
	}
	list, err := a.device.Mesh.ListHosts(context.Background(), connect.NewRequest(&v1.ListHostsRequest{}))
	if err != nil || len(list.Msg.Hosts) != 1 {
		t.Fatalf("ListHosts = %v, %v", list, err)
	}
	if h := list.Msg.Hosts[0]; !h.Unreachable || h.LastError == "" {
		t.Fatalf("host after a failed ping = %+v, want unreachable with a reason", h)
	}
}

func TestHostLinkRejectsADeviceLink(t *testing.T) {
	t.Parallel()
	a := start(t, "")
	b := startWith(t, "", func(c *daemon.Config) { c.Listen = "127.0.0.1:0" })
	cp, err := b.device.Mesh.CreatePairing(context.Background(), connect.NewRequest(&v1.CreatePairingRequest{
		Meta: meta("device-link"), Name: "a-phone",
	}))
	if err != nil {
		t.Fatal(err)
	}
	_, err = a.device.Mesh.AddHost(context.Background(), connect.NewRequest(&v1.AddHostRequest{
		Meta: meta("host-add-device"), Uri: cp.Msg.Uri,
	}))
	if code(err) != connect.CodeInvalidArgument {
		t.Fatalf("AddHost with a device link = %v, want InvalidArgument", err)
	}
}

func TestGuestRunActsAsBridgeRootUnderItsScope(t *testing.T) {
	t.Parallel()
	a, b, host, _ := pairedHosts(t)
	info, err := daemon.ReadInfo(b.state)
	if err != nil {
		t.Fatal(err)
	}
	var link struct {
		Token string `json:"token"`
	}
	raw, err := os.ReadFile(filepath.Join(a.state, "hosts", host.HostId+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &link); err != nil {
		t.Fatal(err)
	}
	hc, err := relay.NewDirectHTTPClient(info.CertFingerprint, true)
	if err != nil {
		t.Fatal(err)
	}
	base := "https://" + info.Listen
	asHost := agentmeshv1connect.NewMeshServiceClient(hc, base,
		connect.WithInterceptors(auth.ClientToken(link.Token)))
	// A device token may not create a guest run on B.
	if _, err := b.device.Mesh.CreateGuestRun(context.Background(), connect.NewRequest(&v1.CreateGuestRunRequest{
		Meta: meta("guest-by-device"), Title: "no",
	})); code(err) != connect.CodePermissionDenied {
		t.Fatalf("CreateGuestRun as a device = %v, want PermissionDenied", err)
	}
	guest, err := asHost.CreateGuestRun(context.Background(), connect.NewRequest(&v1.CreateGuestRunRequest{
		Meta: meta("guest-run"), Title: "remote work", Name: "bridge", About: "from A",
	}))
	if err != nil {
		t.Fatalf("CreateGuestRun: %v", err)
	}
	if guest.Msg.Run.Status != v1.RunStatus_RUN_STATUS_OPEN || guest.Msg.Agent.Bridge == false ||
		guest.Msg.Agent.Role != v1.AgentRole_AGENT_ROLE_ROOT || guest.Msg.Token == "" {
		t.Fatalf("guest run = %+v", guest.Msg)
	}
	asBridge := agentmeshv1connect.NewMeshServiceClient(hc, base,
		connect.WithInterceptors(auth.ClientToken(guest.Msg.Token)))
	hello, err := asBridge.Hello(context.Background(), connect.NewRequest(&v1.HelloRequest{}))
	if err != nil {
		t.Fatalf("Hello as bridge root: %v", err)
	}
	if hello.Msg.Actor.GetClass() != v1.ActorClass_ACTOR_CLASS_ROOT || hello.Msg.Actor.GetId() != guest.Msg.Agent.Id ||
		hello.Msg.Actor.GetRunId() != guest.Msg.Run.Id {
		t.Fatalf("bridge actor = %+v", hello.Msg.Actor)
	}
	// Its scope is the guest run: another run here is out of reach.
	other, err := b.device.Mesh.StartRun(context.Background(), connect.NewRequest(&v1.StartRunRequest{
		Meta: meta("b-run"), Title: "not mine",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := asBridge.RenameRun(context.Background(), connect.NewRequest(&v1.RenameRunRequest{
		Meta: meta("bridge-rename-other"), RunId: other.Msg.Run.Id, Title: "hijack",
	})); code(err) != connect.CodePermissionDenied {
		t.Fatalf("RenameRun of another run as bridge root = %v, want PermissionDenied", err)
	}
	if _, err := asBridge.RenameRun(context.Background(), connect.NewRequest(&v1.RenameRunRequest{
		Meta: meta("bridge-rename-own"), RunId: guest.Msg.Run.Id, Title: "remote work (A)",
	})); err != nil {
		// RenameRun is a write: the CLI sends meta; a root may rename its own run.
		t.Fatalf("bridge root rename of its own run = %v, want nil", err)
	}
	// Roots may read across runs by design (a lead looks at another run); run work stays in the guest run. The
	// bridge root holds ROOT's host-wide rights on B too (a paired host is trusted like a paired device).
	if _, err := asBridge.ListAgents(context.Background(), connect.NewRequest(&v1.ListAgentsRequest{
		RunId: other.Msg.Run.Id,
	})); err != nil {
		t.Fatalf("cross-run read as a root: %v", err)
	}
	// The guest run shows in B's runs, and its agent is the bridge root.
	runs, err := b.device.Mesh.ListRuns(context.Background(), connect.NewRequest(&v1.ListRunsRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	listed := false
	for _, r := range runs.Msg.Runs {
		listed = listed || r.Id == guest.Msg.Run.Id
	}
	if !listed {
		t.Fatalf("guest run %s not in B's runs: %+v", guest.Msg.Run.Id, runs.Msg.Runs)
	}
	agents, err := b.device.Mesh.ListAgents(context.Background(), connect.NewRequest(&v1.ListAgentsRequest{
		RunId: guest.Msg.Run.Id,
	}))
	if err != nil || len(agents.Msg.Agents) != 1 || !agents.Msg.Agents[0].Bridge {
		t.Fatalf("guest run agents = %+v, %v", agents, err)
	}
	// A retry replays the stored response, whose token was scrubbed from the mutation record: the same run and
	// bridge agent come back with a fresh token (the previous one revoked), so a create the caller never saw
	// answered is not a dead end, and no second guest run is created (hosts.go).
	replay, err := asHost.CreateGuestRun(context.Background(), connect.NewRequest(&v1.CreateGuestRunRequest{
		Meta: meta("guest-run"), Title: "remote work", Name: "bridge", About: "from A",
	}))
	if err != nil {
		t.Fatalf("replayed CreateGuestRun = %v, want the same guest run with a fresh token", err)
	}
	if replay.Msg.Run.GetId() != guest.Msg.Run.Id || replay.Msg.Agent.GetId() != guest.Msg.Agent.Id ||
		replay.Msg.Token == "" || replay.Msg.Token == guest.Msg.Token {
		t.Fatalf("replayed CreateGuestRun = %+v, want run %s agent %s with a fresh token", replay.Msg, guest.Msg.Run.Id, guest.Msg.Agent.Id)
	}
	if _, err := asBridge.Hello(context.Background(), connect.NewRequest(&v1.HelloRequest{})); err == nil {
		t.Fatal("the bridge root's first token still works after the replay regranted it")
	}
	asBridge2 := agentmeshv1connect.NewMeshServiceClient(hc, base,
		connect.WithInterceptors(auth.ClientToken(replay.Msg.Token)))
	hello, err = asBridge2.Hello(context.Background(), connect.NewRequest(&v1.HelloRequest{}))
	if err != nil || hello.Msg.Actor.GetId() != guest.Msg.Agent.Id {
		t.Fatalf("Hello as the regranted bridge root = %v, %v", hello, err)
	}
	runsAgain, err := b.device.Mesh.ListRuns(context.Background(), connect.NewRequest(&v1.ListRunsRequest{}))
	if err != nil || len(runsAgain.Msg.Runs) != len(runs.Msg.Runs) {
		t.Fatalf("replay made a second guest run: %d, want %d (%v)", len(runsAgain.Msg.Runs), len(runs.Msg.Runs), err)
	}
}

// Revoking a paired host must also revoke the guest-run ROOT tokens it minted: otherwise the host keeps root
// rights on this machine after the user revoked it.
func TestRevokingAHostRevokesItsGuestRunTokens(t *testing.T) {
	t.Parallel()
	a, b, host, _ := pairedHosts(t)
	info, err := daemon.ReadInfo(b.state)
	if err != nil {
		t.Fatal(err)
	}
	var link struct {
		Token string `json:"token"`
	}
	raw, err := os.ReadFile(filepath.Join(a.state, "hosts", host.HostId+".json"))
	if err != nil || json.Unmarshal(raw, &link) != nil {
		t.Fatalf("read link: %v", err)
	}
	hc, err := relay.NewDirectHTTPClient(info.CertFingerprint, true)
	if err != nil {
		t.Fatal(err)
	}
	base := "https://" + info.Listen
	asHost := agentmeshv1connect.NewMeshServiceClient(hc, base,
		connect.WithInterceptors(auth.ClientToken(link.Token)))
	guest, err := asHost.CreateGuestRun(context.Background(), connect.NewRequest(&v1.CreateGuestRunRequest{
		Meta: meta("guest-before-revoke"), Title: "remote work", Name: "bridge",
	}))
	if err != nil {
		t.Fatalf("CreateGuestRun: %v", err)
	}
	asBridge := agentmeshv1connect.NewMeshServiceClient(hc, base,
		connect.WithInterceptors(auth.ClientToken(guest.Msg.Token)))
	if _, err := asBridge.Hello(context.Background(), connect.NewRequest(&v1.HelloRequest{})); err != nil {
		t.Fatalf("bridge before revoke: %v", err)
	}
	devices, err := b.device.Mesh.ListDevices(context.Background(), connect.NewRequest(&v1.ListDevicesRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	hostDevice := ""
	for _, dev := range devices.Msg.Devices {
		if dev.Class == v1.ActorClass_ACTOR_CLASS_HOST && dev.RevokedAt == nil {
			hostDevice = dev.Id
		}
	}
	if hostDevice == "" {
		t.Fatalf("no HOST device on B: %+v", devices.Msg.Devices)
	}
	if _, err := b.device.Mesh.RevokeDevice(context.Background(), connect.NewRequest(&v1.RevokeDeviceRequest{
		Meta: meta("revoke-host"), DeviceId: hostDevice,
	})); err != nil {
		t.Fatalf("RevokeDevice host: %v", err)
	}
	if _, err := asBridge.Hello(context.Background(), connect.NewRequest(&v1.HelloRequest{})); code(err) != connect.CodeUnauthenticated {
		t.Fatalf("bridge Hello after revoking its host = %v, want Unauthenticated", err)
	}
}
