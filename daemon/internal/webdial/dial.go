// Package webdial is the browser's way to a host (docs/relay.md, "Browser clients"): a WebSocket to the relay's
// /v1/client/connect, the MESH2 challenge as messages, then TLS pinned to the host's certificate fingerprint over the
// WebSocket, and HTTP/2 inside it. The relay splices bytes it can't read; the daemon sees an ordinary pinned client.
// It also reads a pairing drop and redeems the link in it. It builds for js/wasm (cmd/mesh-web, the hosted web
// client) and natively, where the same code runs a live check.
package webdial

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/Luisotee/agent-mesh/daemon/internal/relay/wire"
	"github.com/Luisotee/agent-mesh/daemon/internal/tlsutil/pin"
)

// BaseURL is the placeholder origin requests name: every connection goes where Dial takes it, never by this name.
const BaseURL = "https://meshd"

// Host is what a browser keeps of a host it signed in to.
type Host struct {
	HostID      string `json:"hostId"`
	HostName    string `json:"hostName"`
	Fingerprint string `json:"fingerprint"`
	RelayURL    string `json:"relayUrl"`
	RelayToken  string `json:"relayToken"`
	DeviceToken string `json:"deviceToken"`
}

func (h Host) key() string {
	return h.HostID + "\x00" + h.RelayURL + "\x00" + h.Fingerprint + "\x00" + h.RelayToken
}

// ErrRefused marks a failure that retrying won't fix: the relay refused the token, or the host's certificate is not
// the one pinned.
var ErrRefused = errors.New("refused")

func wsURL(relayURL, hostID string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(relayURL))
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("bad relay URL %q", relayURL)
	}
	if !relaySchemeOK(u) {
		return "", fmt.Errorf("bad relay URL %q: want https (plain http only on this machine)", relayURL)
	}
	if u.Scheme == "https" || u.Scheme == "wss" {
		u.Scheme = "wss"
	} else {
		u.Scheme = "ws"
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/v1/client/connect"
	u.RawQuery = url.Values{"host_id": {hostID}}.Encode()
	u.Fragment = ""
	return u.String(), nil
}

// relaySchemeOK reports whether u is a relay address to use: https (wss), or plain http (ws) only on a loopback host.
// Inside, everything is pinned TLS or sealed, but the relay's challenge answer and the relay token's use would cross a
// network in the clear, and an https page can't open a plain one anyway: a dev relay on this machine is the case left.
func relaySchemeOK(u *url.URL) bool {
	switch u.Scheme {
	case "https", "wss":
		return true
	case "http", "ws":
		h := u.Hostname()
		if strings.EqualFold(h, "localhost") {
			return true
		}
		ip := net.ParseIP(h)
		return ip != nil && ip.IsLoopback()
	}
	return false
}

// Dial opens a stream to the host through its relay and returns it inside TLS pinned to the host's fingerprint,
// offering protos by ALPN.
func Dial(ctx context.Context, h Host, protos ...string) (net.Conn, error) {
	cfg, err := pin.PinnedConfig(h.Fingerprint, protos...)
	if err != nil {
		return nil, err
	}
	u, err := wsURL(h.RelayURL, h.HostID)
	if err != nil {
		return nil, err
	}
	ws, _, err := websocket.Dial(ctx, u, nil)
	if err != nil {
		return nil, fmt.Errorf("can't reach the relay (down, a wrong address, or it doesn't let this page in: mesh-relay --web-origin): %w", err)
	}
	ok := false
	defer func() {
		if !ok {
			_ = ws.CloseNow()
		}
	}()
	ws.SetReadLimit(512)
	_, m, err := ws.Read(ctx)
	if err != nil {
		return nil, fmt.Errorf("relay handshake: %w", err)
	}
	nonceText, isChal := strings.CutPrefix(string(m), "CHAL ")
	if !isChal {
		return nil, relayErr(string(m))
	}
	nonce, err := base64.RawURLEncoding.DecodeString(nonceText)
	if err != nil || len(nonce) < 16 {
		return nil, errors.New("relay handshake: bad challenge")
	}
	if err := ws.Write(ctx, websocket.MessageText, []byte("AUTH "+wire.PreambleMAC(h.RelayToken, h.HostID, nonce))); err != nil {
		return nil, err
	}
	_, m, err = ws.Read(ctx)
	if err != nil {
		return nil, fmt.Errorf("relay handshake: %w", err)
	}
	if string(m) != "OK" {
		return nil, relayErr(string(m))
	}
	ws.SetReadLimit(4 << 20)
	tc := tls.Client(websocket.NetConn(context.Background(), ws, websocket.MessageBinary), cfg)
	if err := tc.HandshakeContext(ctx); err != nil {
		_ = tc.Close()
		if errors.Is(err, pin.ErrPinMismatch) {
			return nil, fmt.Errorf("%w: %w", ErrRefused, err)
		}
		return nil, err
	}
	ok = true
	return tc, nil
}

func relayErr(line string) error {
	err := wire.ParseError(line)
	if errors.Is(err, wire.ErrAuth) || errors.Is(err, wire.ErrRelayTooOld) {
		return fmt.Errorf("%w: %w", ErrRefused, err)
	}
	return err
}

var (
	clientsMu sync.Mutex
	clients   = map[string]*http.Client{}
)

// Client is the HTTP/2 client of a host: one relay stream that carries every call, dialed again when it ends. A
// connection that stops answering fails its calls within about 20 s (the HTTP/2 ping).
func Client(h Host) *http.Client {
	clientsMu.Lock()
	defer clientsMu.Unlock()
	if c := clients[h.key()]; c != nil {
		return c
	}
	c := &http.Client{
		Transport: &http.Transport{
			ForceAttemptHTTP2: true,
			DialTLSContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return Dial(ctx, h, "h2", "http/1.1")
			},
			MaxIdleConnsPerHost: 2,
			HTTP2:               &http.HTTP2Config{SendPingTimeout: 15 * time.Second, PingTimeout: 5 * time.Second, WriteByteTimeout: 10 * time.Second},
		},
		// A pinned host answers where it was asked: no redirect moves the call.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	clients[h.key()] = c
	return c
}

// Forget drops a host's client (signed out).
func Forget(h Host) {
	clientsMu.Lock()
	defer clientsMu.Unlock()
	if c := clients[h.key()]; c != nil {
		c.CloseIdleConnections()
		delete(clients, h.key())
	}
}
