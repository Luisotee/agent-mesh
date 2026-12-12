package daemon_test

import (
	"context"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/client"
	"github.com/Luisotee/agent-mesh/daemon/internal/daemon"
	"github.com/Luisotee/agent-mesh/daemon/internal/pairing"
	"github.com/Luisotee/agent-mesh/daemon/internal/relay"
	"github.com/Luisotee/agent-mesh/daemon/internal/statedir"
	"github.com/Luisotee/agent-mesh/daemon/internal/testutil/shortdir"
	"github.com/Luisotee/agent-mesh/daemon/internal/tlsutil"
)

func startWithConfig(t *testing.T, cfg daemon.Config) *harness {
	t.Helper()
	if cfg.StateDir == "" {
		cfg.StateDir = shortdir.State(t)
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	d, err := daemon.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	h := &harness{t: t, d: d, state: cfg.StateDir, cancel: cancel, done: make(chan error, 1)}
	go func() { h.done <- d.Serve(ctx) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := daemon.ReadInfo(cfg.StateDir); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("daemon never wrote meshd.json")
		}
		time.Sleep(10 * time.Millisecond)
	}
	tok, err := client.Token(cfg.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	h.device, _ = client.Dial(cfg.StateDir, tok, client.Options{})
	t.Cleanup(h.stop)
	return h
}

func TestDirectTLSListenerWithPinnedCert(t *testing.T) {
	t.Parallel()
	h := startWithConfig(t, daemon.Config{
		TCP:    "127.0.0.1:0",
		Listen: "127.0.0.1:0",
	})
	info, err := daemon.ReadInfo(h.state)
	if err != nil {
		t.Fatal(err)
	}
	if info.Listen == "" || info.CertFingerprint == "" || info.TCP == "" {
		t.Fatalf("unexpected info: %+v", info)
	}

	// Loopback --tcp remains plain HTTP.
	plainMesh := agentmeshv1connect.NewMeshServiceClient(http.DefaultClient, "http://"+info.TCP,
		connect.WithInterceptors(auth.ClientToken(h.device.Token)))
	if _, err := plainMesh.Hello(context.Background(), connect.NewRequest(&v1.HelloRequest{})); err != nil {
		t.Fatalf("plain loopback --tcp failed: %v", err)
	}

	// --listen serves TLS with the daemon's pinned cert.
	tlsHC, err := relay.NewDirectHTTPClient(info.CertFingerprint, true)
	if err != nil {
		t.Fatal(err)
	}
	directBase := "https://" + info.Listen
	cp, err := h.device.Mesh.CreatePairing(context.Background(), connect.NewRequest(&v1.CreatePairingRequest{
		Meta: meta("direct-pair"),
		Name: "lan-phone",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if cp.Msg.DirectUrl != directBase {
		t.Fatalf("DirectUrl = %q, want %q", cp.Msg.DirectUrl, directBase)
	}
	pc := agentmeshv1connect.NewPairingServiceClient(tlsHC, directBase)
	red, err := pc.RedeemPairing(context.Background(), connect.NewRequest(&v1.RedeemPairingRequest{Token: cp.Msg.Token}))
	if err != nil {
		t.Fatalf("direct TLS RedeemPairing: %v", err)
	}
	directMesh := agentmeshv1connect.NewMeshServiceClient(tlsHC, directBase,
		connect.WithInterceptors(auth.ClientToken(red.Msg.DeviceToken)))
	res, err := directMesh.Hello(context.Background(), connect.NewRequest(&v1.HelloRequest{}))
	if err != nil || res.Msg.DaemonId != info.DaemonID {
		t.Fatalf("direct TLS Hello = %v, %v", res, err)
	}

	// Pin mismatch is refused.
	otherDir := t.TempDir()
	_, wrongFP, err := tlsutil.LoadOrCreate(filepath.Join(otherDir, "tls.crt"), filepath.Join(otherDir, "tls.key"), "wrong")
	if err != nil {
		t.Fatal(err)
	}
	badHC, err := relay.NewDirectHTTPClient(wrongFP, true)
	if err != nil {
		t.Fatal(err)
	}
	badMesh := agentmeshv1connect.NewMeshServiceClient(badHC, directBase,
		connect.WithInterceptors(auth.ClientToken(red.Msg.DeviceToken)))
	if _, err := badMesh.Hello(context.Background(), connect.NewRequest(&v1.HelloRequest{})); !errors.Is(err, tlsutil.ErrPinMismatch) {
		t.Fatalf("wrong pin Hello = %v, want ErrPinMismatch", err)
	}
}

func TestDaemonThroughRelayPairingAndRevocation(t *testing.T) {
	t.Parallel()
	secret := relay.NewSecret()
	rsrv, err := relay.NewServer(relay.ServerConfig{Secret: secret})
	if err != nil {
		t.Fatal(err)
	}
	rhs := httptest.NewServer(rsrv.Handler())
	t.Cleanup(func() {
		rsrv.Close()
		rhs.Close()
	})
	tcpLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	rctx, rcancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		rcancel()
		tcpLn.Close()
	})
	go func() { _ = rsrv.ServeClientTCP(rctx, tcpLn) }()

	h := startWithConfig(t, daemon.Config{
		Relay: daemon.RelayConfig{
			URL:      rhs.URL,
			TCP:      tcpLn.Addr().String(),
			Token:    secret,
			HostName: "home-box",
		},
	})
	info, _ := daemon.ReadInfo(h.state)

	deadline := time.Now().Add(5 * time.Second)
	for !h.d.RelayOnline() || !rsrv.HostOnline(info.DaemonID) {
		if time.Now().After(deadline) {
			t.Fatal("daemon never registered with relay")
		}
		time.Sleep(10 * time.Millisecond)
	}

	ctx := context.Background()
	cp, err := h.device.Mesh.CreatePairing(ctx, connect.NewRequest(&v1.CreatePairingRequest{
		Meta: meta("relay-pair"),
		Name: "remote-phone",
	}))
	if err != nil {
		t.Fatal(err)
	}
	p, err := pairing.ParseURI(cp.Msg.Uri)
	if err != nil {
		t.Fatal(err)
	}
	if p.RelayURL != rhs.URL || p.RelayTCP != tcpLn.Addr().String() || p.RelayClientToken == "" {
		t.Fatalf("unexpected pairing URI fields: %+v", p)
	}

	// The relay learns the pairing's token from the daemon's push after CreatePairing: wait until it opens.
	deadline = time.Now().Add(5 * time.Second)
	for {
		c, err := relay.DialRelayTCP(ctx, p.RelayTCP, p.HostID, p.RelayClientToken, p.CertFingerprint, "h2")
		if err == nil {
			c.Close()
			break
		}
		if !errors.Is(err, relay.ErrAuth) || time.Now().After(deadline) {
			t.Fatalf("the pairing's relay token = %v, want it accepted", err)
		}
		time.Sleep(10 * time.Millisecond)
	}

	relayHC, err := relay.NewTCPHTTPClient(p.RelayTCP, p.HostID, p.RelayClientToken, p.CertFingerprint, true)
	if err != nil {
		t.Fatal(err)
	}
	defer relayHC.CloseIdleConnections()

	// Pair over the relay with pinned end-to-end TLS.
	pc := agentmeshv1connect.NewPairingServiceClient(relayHC, relay.BaseURL)
	red, err := pc.RedeemPairing(ctx, connect.NewRequest(&v1.RedeemPairingRequest{Token: p.Token}))
	if err != nil {
		t.Fatalf("RedeemPairing over relay: %v", err)
	}
	// The link's relay token is the redeemed device's own, derived from this host's key scoped to this relay
	// (pairing.go relayDeviceToken), and the host-wide one no longer opens the relay.
	key, err := os.ReadFile(statedir.Paths{Dir: h.state}.RelayClientKey())
	if err != nil {
		t.Fatal(err)
	}
	scope := strings.TrimRight(strings.ToLower(strings.TrimSpace(p.RelayURL)), "/")
	if want := relay.DeviceToken(hex.EncodeToString(key)+"@"+scope, info.DaemonID, red.Msg.DeviceId); p.RelayClientToken != want {
		t.Fatalf("link relay token = %q, want the device's %q", p.RelayClientToken, want)
	}
	if _, err := relay.DialRelayTCP(ctx, p.RelayTCP, p.HostID, relay.ClientToken(secret, info.DaemonID), p.CertFingerprint, "h2"); !errors.Is(err, relay.ErrAuth) {
		t.Fatalf("host-wide relay token = %v, want ErrAuth", err)
	}

	// Call ConnectRPC and SubscribeEvents over the relay.
	rm := agentmeshv1connect.NewMeshServiceClient(relayHC, relay.BaseURL,
		connect.WithInterceptors(auth.ClientToken(red.Msg.DeviceToken)))
	hello, err := rm.Hello(ctx, connect.NewRequest(&v1.HelloRequest{}))
	if err != nil || hello.Msg.DaemonId != info.DaemonID {
		t.Fatalf("relay Hello = %v, %v", hello, err)
	}
	stream, err := rm.SubscribeEvents(ctx, connect.NewRequest(&v1.SubscribeEventsRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	if snap := recv(t, stream).GetSnapshot(); snap == nil {
		t.Fatal("expected Snapshot over relay")
	}

	// Start a run locally and see the live event arrive through the relay.
	run := startRun(t, h.device.Mesh, "r-relay")
	if ev := recv(t, stream).GetEvent(); ev.GetRunStarted().GetRun().GetId() != run.Id {
		t.Fatalf("expected RunStarted event over relay, got %v", ev)
	}

	// Revoking the device immediately drops its relayed event stream and future relayed calls fail Unauthenticated.
	if _, err := h.device.Mesh.RevokeDevice(ctx, connect.NewRequest(&v1.RevokeDeviceRequest{
		Meta:     meta("rev-relay"),
		DeviceId: red.Msg.DeviceId,
	})); err != nil {
		t.Fatal(err)
	}
	closed := make(chan error, 1)
	go func() {
		for stream.Receive() {
		}
		closed <- stream.Err()
	}()
	select {
	case err := <-closed:
		if err == nil {
			t.Fatal("relayed stream closed without error")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("relayed stream was not closed on revocation")
	}
	if _, err := rm.Hello(ctx, connect.NewRequest(&v1.HelloRequest{})); code(err) != connect.CodeUnauthenticated {
		t.Fatalf("revoked device over relay = %v, want Unauthenticated", err)
	}
	// A new connection of the revoked device is refused at the relay's preamble, before any dial-back.
	deadline = time.Now().Add(5 * time.Second)
	for {
		_, err := relay.DialRelayTCP(ctx, p.RelayTCP, p.HostID, p.RelayClientToken, p.CertFingerprint, "h2")
		if errors.Is(err, relay.ErrAuth) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("revoked device's relay token = %v, want ErrAuth", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// fakeTailnet stands in for the host's Tailscale node: a loopback listener and a canned status, so no test
// joins a tailnet.
type fakeTailnet struct {
	listenErr error
	// listenGate, when set, holds Listen until it is closed, as tsnet's Start can wait.
	listenGate chan struct{}
	mu         sync.Mutex
	ln         net.Listener
	status     *v1.TailnetStatusResponse
	closed     chan struct{}
	listening  bool // inside Listen
	closedMid  bool // Close ran while Listen was inside
}

func (f *fakeTailnet) Listen(network, _ string) (net.Listener, error) {
	f.mu.Lock()
	f.listening = true
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		f.listening = false
		f.mu.Unlock()
	}()
	if f.listenGate != nil {
		<-f.listenGate
	}
	if f.listenErr != nil {
		return nil, f.listenErr
	}
	l, err := net.Listen(network, "127.0.0.1:0")
	f.mu.Lock()
	f.ln = l
	f.mu.Unlock()
	return l, err
}
func (f *fakeTailnet) Port() uint16 { return 8443 }
func (f *fakeTailnet) Status(context.Context) (*v1.TailnetStatusResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return proto.Clone(f.status).(*v1.TailnetStatusResponse), nil
}
func (f *fakeTailnet) listener() net.Listener {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ln
}
func (f *fakeTailnet) setStatus(st *v1.TailnetStatusResponse) {
	f.mu.Lock()
	f.status = st
	f.mu.Unlock()
}
func (f *fakeTailnet) inListen() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.listening
}
func (f *fakeTailnet) Close() error {
	f.mu.Lock()
	f.closedMid = f.listening
	f.mu.Unlock()
	close(f.closed)
	return nil
}

// Shutting down while Listen still starts the node: meshd waits for Listen before it closes the node, and a Listen
// cut short by the shutdown isn't reported as a failure.
func TestTailnetCloseWaitsForListen(t *testing.T) {
	t.Parallel()
	tn := &fakeTailnet{closed: make(chan struct{}), listenGate: make(chan struct{}),
		listenErr: errors.New("tsnet: server closed")}
	h := startWithConfig(t, daemon.Config{Tailnet: tn})
	deadline := time.Now().Add(5 * time.Second)
	for !tn.inListen() {
		if time.Now().After(deadline) {
			t.Fatal("meshd never called Listen")
		}
		time.Sleep(10 * time.Millisecond)
	}
	h.cancel()
	select {
	case <-tn.closed:
		t.Fatal("meshd closed the node while Listen was still starting it")
	case <-time.After(200 * time.Millisecond):
	}
	close(tn.listenGate)
	h.stop()
	select {
	case <-tn.closed:
	default:
		t.Fatal("meshd never closed the node")
	}
	tn.mu.Lock()
	mid := tn.closedMid
	tn.mu.Unlock()
	if mid {
		t.Fatal("Close ran inside Listen")
	}
}

func TestTailnetURLPrefersIPv4(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		addrs []string
		port  uint16
		want  string
	}{
		{[]string{"fd7a:115c:a1e0::1", "100.64.0.7"}, 443, "https://100.64.0.7"},
		{[]string{"100.64.0.7"}, 8443, "https://100.64.0.7:8443"},
		{[]string{"fd7a:115c:a1e0::1"}, 443, "https://[fd7a:115c:a1e0::1]"},
		{[]string{"bad", "fd7a:115c:a1e0::1"}, 8443, "https://[fd7a:115c:a1e0::1]:8443"},
		{nil, 443, ""},
	} {
		if got := daemon.TailnetURL(c.addrs, c.port); got != c.want {
			t.Errorf("TailnetURL(%v, %d) = %q, want %q", c.addrs, c.port, got, c.want)
		}
	}
}

func TestTailnetServesPinnedTLSAndPairsOverIt(t *testing.T) {
	t.Parallel()
	tn := &fakeTailnet{closed: make(chan struct{}), status: &v1.TailnetStatusResponse{
		State: "Running", Hostname: "mesh-box", DnsName: "mesh-box.tail-scale.ts.net.",
		Addresses: []string{"fd7a:115c:a1e0::1", "100.64.0.7"},
	}}
	h := startWithConfig(t, daemon.Config{Tailnet: tn})
	info, _ := daemon.ReadInfo(h.state)
	ctx := context.Background()

	hello, err := h.device.Mesh.Hello(ctx, connect.NewRequest(&v1.HelloRequest{}))
	if err != nil || !slices.Contains(hello.Msg.Capabilities, "tailscale") {
		t.Fatalf("Hello capabilities = %v, %v", hello.Msg.GetCapabilities(), err)
	}
	st, err := h.device.Mesh.TailnetStatus(ctx, connect.NewRequest(&v1.TailnetStatusRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	if !st.Msg.Enabled || st.Msg.DirectUrl != "https://100.64.0.7:8443" || st.Msg.Hostname != "mesh-box" {
		t.Fatalf("TailnetStatus = %v", st.Msg)
	}
	cp, err := h.device.Mesh.CreatePairing(ctx, connect.NewRequest(&v1.CreatePairingRequest{Meta: meta("tn-pair"), Name: "phone"}))
	if err != nil {
		t.Fatal(err)
	}
	if cp.Msg.DirectUrl != "https://100.64.0.7:8443" {
		t.Fatalf("pairing DirectUrl = %q, want the tailnet address", cp.Msg.DirectUrl)
	}

	// The tailnet listener is the pinned TLS API: pair over it, then a device token is needed for the rest.
	deadline := time.Now().Add(5 * time.Second)
	for tn.listener() == nil {
		if time.Now().After(deadline) {
			t.Fatal("meshd never listened on the tailnet")
		}
		time.Sleep(10 * time.Millisecond)
	}
	base := "https://" + tn.listener().Addr().String()
	hc, err := relay.NewDirectHTTPClient(info.CertFingerprint, true)
	if err != nil {
		t.Fatal(err)
	}
	anon := agentmeshv1connect.NewMeshServiceClient(hc, base)
	if _, err := anon.Hello(ctx, connect.NewRequest(&v1.HelloRequest{})); code(err) != connect.CodeUnauthenticated {
		t.Fatalf("Hello on the tailnet without a token = %v, want Unauthenticated", err)
	}
	red, err := agentmeshv1connect.NewPairingServiceClient(hc, base).RedeemPairing(ctx,
		connect.NewRequest(&v1.RedeemPairingRequest{Token: cp.Msg.Token}))
	if err != nil {
		t.Fatalf("RedeemPairing on the tailnet: %v", err)
	}
	dev := agentmeshv1connect.NewMeshServiceClient(hc, base, connect.WithInterceptors(auth.ClientToken(red.Msg.DeviceToken)))
	if _, err := dev.Hello(ctx, connect.NewRequest(&v1.HelloRequest{})); err != nil {
		t.Fatalf("Hello on the tailnet with the device token: %v", err)
	}
	// A paired device may not read the login URL.
	if _, err := dev.TailnetStatus(ctx, connect.NewRequest(&v1.TailnetStatusRequest{})); code(err) != connect.CodePermissionDenied {
		t.Fatalf("TailnetStatus from a paired device = %v, want PermissionDenied", err)
	}

	// A node that needs login: no tailnet address in links, and the URL for the host's device.
	tn.setStatus(&v1.TailnetStatusResponse{State: "NeedsLogin", AuthUrl: "https://login.example/a/1"})
	st, err = h.device.Mesh.TailnetStatus(ctx, connect.NewRequest(&v1.TailnetStatusRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	if st.Msg.AuthUrl != "https://login.example/a/1" || st.Msg.DirectUrl != "" {
		t.Fatalf("TailnetStatus needing login = %v", st.Msg)
	}
	// With no other route the link has nothing to carry: refused with the cause, not made.
	if _, err = h.device.Mesh.CreatePairing(ctx, connect.NewRequest(&v1.CreatePairingRequest{Meta: meta("tn-pair-2")})); code(err) != connect.CodeFailedPrecondition || !strings.Contains(err.Error(), "node isn't connected yet") {
		t.Fatalf("pairing while the node needs login = %v, want the refusal", err)
	}

	h.stop()
	select {
	case <-tn.closed:
	case <-time.After(5 * time.Second):
		t.Fatal("meshd didn't close the tailnet node when it stopped")
	}
}

// A node meshd can't serve on says why, and links don't send devices to it.
func TestTailnetListenFailureIsReported(t *testing.T) {
	t.Parallel()
	tn := &fakeTailnet{closed: make(chan struct{}), listenErr: errors.New("port in use"),
		status: &v1.TailnetStatusResponse{State: "Running", Addresses: []string{"100.64.0.9"}}}
	h := startWithConfig(t, daemon.Config{Tailnet: tn})
	ctx := context.Background()
	deadline := time.Now().Add(5 * time.Second)
	for {
		st, err := h.device.Mesh.TailnetStatus(ctx, connect.NewRequest(&v1.TailnetStatusRequest{}))
		if err != nil {
			t.Fatal(err)
		}
		if len(st.Msg.Problems) > 0 {
			if !strings.Contains(st.Msg.Problems[0], "port in use") || st.Msg.DirectUrl != "" {
				t.Fatalf("TailnetStatus = %v", st.Msg)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the Listen failure never showed in TailnetStatus")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := h.device.Mesh.CreatePairing(ctx, connect.NewRequest(&v1.CreatePairingRequest{Meta: meta("tn-fail")})); code(err) != connect.CodeFailedPrecondition {
		t.Fatalf("pairing with no tailnet listener = %v, want the refusal", err)
	}
}

func TestTailnetStatusWithoutTailnet(t *testing.T) {
	t.Parallel()
	h := startWithConfig(t, daemon.Config{})
	st, err := h.device.Mesh.TailnetStatus(context.Background(), connect.NewRequest(&v1.TailnetStatusRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	if st.Msg.Enabled {
		t.Fatalf("TailnetStatus = %v", st.Msg)
	}
}
