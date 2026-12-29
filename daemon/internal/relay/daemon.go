package relay

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	relayv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/relay/v1"
)

var (
	// ErrRefused means the relay refused the daemon's secret: the connector stops trying.
	ErrRefused         = errors.New("relay rejected daemon token")
	errControlReplaced = errors.New("relay control connection replaced by another session")
	errControlRefused  = errors.New("relay refused the registration: the host id is held by another session or bound to another key")
)

// ConnectorConfig configures a daemon's outbound connection to a relay Server.
type ConnectorConfig struct {
	RelayURL string
	Secret   string
	// Open connects to an open relay (mesh-relay --open), which has no secret: the daemon sends no bearer and proves
	// its key at registration. Secret must be empty with it.
	Open          bool
	HostID        string
	HostName      string
	DaemonVersion string
	Logger        *slog.Logger
	HTTPClient    *http.Client
	// HeartbeatInterval is how often Ping frames are sent on the control connection (default 25s).
	HeartbeatInterval time.Duration
	// HeartbeatTimeout is how long to wait for a Pong ack (default 10s).
	HeartbeatTimeout time.Duration
	// ClientTokens, when set, lists the client tokens the relay may accept for this host (by hash), read at
	// every registration and after every TokensChanged. The relay then accepts no other token, the host-wide
	// one included. Nil keeps the host-wide token (ClientToken). An error fails that registration (it is
	// retried) or delays that update (read again, 1 s doubling to 30 s): the relay never gets an empty set by
	// mistake.
	ClientTokens func() ([]*relayv1.ClientToken, error)
	// Signer is the private key of the daemon's TLS certificate (whose common name is HostID). When set, the daemon
	// proves it at registration to a relay that sends a nonce, and the relay binds HostID to it (docs/relay.md,
	// "Binding a host id to its daemon"). Nil registers without a proof, as an older daemon does.
	Signer crypto.Signer
}

// Connector maintains the daemon's outbound control connection to the relay and yields dialed-back
// streams on Listener() so the daemon's TLS http.Server can serve them directly.
type Connector struct {
	cfg      ConnectorConfig
	log      *slog.Logger
	hc       *http.Client
	wsBase   string
	listener *chanListener
	// tokensChanged holds one pending "send the relay the client tokens again".
	tokensChanged chan struct{}
	// tokenRetry is the first wait after a failed read of the client tokens; it doubles up to tokenRetryMax.
	tokenRetry time.Duration
	// quiet is set for the hosted relay: reachability failures are logged once, then at debug, so a host that is
	// offline (or has not been deployed to yet) does not write a warning every backoff.
	quiet bool

	online atomic.Bool
	// lastErr is why the last try failed, nil once registered.
	lastErr atomic.Pointer[error]

	// liveMu guards the registered control connection (live, liveWrite) that Drop writes on, and the acks Drop waits
	// for by drop id.
	liveMu    sync.Mutex
	live      *websocket.Conn
	liveWrite *sync.Mutex
	dropAcks  map[string]chan string
}

// NewConnector validates cfg and creates a Connector.
func NewConnector(cfg ConnectorConfig) (*Connector, error) {
	if strings.TrimSpace(cfg.RelayURL) == "" {
		return nil, errors.New("relay URL is required")
	}
	if cfg.Open {
		if strings.TrimSpace(cfg.Secret) != "" {
			return nil, errors.New("relay is open: a secret must not be set")
		}
	} else if strings.TrimSpace(cfg.Secret) == "" {
		return nil, errors.New("relay secret is required (or connect to an open relay)")
	}
	if strings.TrimSpace(cfg.HostID) == "" {
		return nil, errors.New("host_id is required")
	}
	wsBase, err := toWSBase(cfg.RelayURL)
	if err != nil {
		return nil, err
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	hc := cfg.HTTPClient
	if hc == nil {
		hc = &http.Client{
			Transport: &http.Transport{
				DialContext: DialTCPNoDelay,
			},
		}
	}
	if cfg.HeartbeatInterval == 0 {
		cfg.HeartbeatInterval = 25 * time.Second
	}
	if cfg.HeartbeatTimeout == 0 {
		cfg.HeartbeatTimeout = 10 * time.Second
	}
	return &Connector{
		cfg:           cfg,
		log:           cfg.Logger,
		hc:            hc,
		wsBase:        wsBase,
		listener:      newChanListener(wsAddr("relay:" + cfg.HostID)),
		tokensChanged: make(chan struct{}, 1),
		tokenRetry:    time.Second,
		dropAcks:      map[string]chan string{},
		quiet:         strings.TrimRight(cfg.RelayURL, "/") == HostedRelayURL,
	}, nil
}

// Listener returns the net.Listener that accepts dialed-back streams from the relay.
func (c *Connector) Listener() net.Listener { return c.listener }

// TokensChanged tells the connector the set of client tokens changed: the live control connection sends it again
// (a later registration reads it anyway). It never blocks.
func (c *Connector) TokensChanged() {
	select {
	case c.tokensChanged <- struct{}{}:
	default:
	}
}

func (c *Connector) clientTokens() ([]*relayv1.ClientToken, error) {
	list, err := c.cfg.ClientTokens()
	if err != nil {
		return nil, err
	}
	if len(list) > MaxClientTokens {
		c.log.Error("too many client relay tokens; the relay gets the first ones", "tokens", len(list), "max", MaxClientTokens)
		list = list[:MaxClientTokens]
	}
	return list, nil
}

// Online reports whether the control connection is registered and healthy.
func (c *Connector) Online() bool { return c.online.Load() }

// LastError is why the connector is not online: its last failed try's, nil when none has failed since it was.
func (c *Connector) LastError() error {
	if err := c.lastErr.Load(); err != nil {
		return *err
	}
	return nil
}

// Run keeps the control connection open with exponential backoff until ctx is canceled or authentication
// permanently fails (HTTP 401/403). A session the relay replaced (close code 4001) or a registration it refused
// (4002: the host id is held by a live session or bound to another key) is retried with the same backoff, so the
// host comes back once the other session is gone.
func (c *Connector) Run(ctx context.Context) error {
	defer c.listener.Close()
	backoff := 100 * time.Millisecond
	const maxBackoff = 30 * time.Second
	refused := false
	unreachable := 0 // consecutive attempts that never registered, for the hosted relay's quiet log

	for {
		acked, err := c.connectOnce(ctx)
		c.online.Store(false)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			c.lastErr.Store(&err)
		}
		if errors.Is(err, ErrRefused) {
			c.log.Error("relay authentication failed; stopping reconnect", "err", err)
			return err
		}
		// A healthy session resets the backoff, unless another session replaced it: two daemons with one host id on
		// an older relay (which evicts on every registration) would otherwise take turns every 100 ms, forever.
		if acked && !errors.Is(err, errControlReplaced) {
			backoff = 100 * time.Millisecond
			refused = false
		}
		if acked {
			unreachable = 0
		}
		switch {
		case errors.Is(err, errControlRefused) || errors.Is(err, errControlReplaced):
			// Said loudly once (another daemon or process registers this host id with the relay's secret), then
			// quietly until a registration holds again.
			if !refused {
				c.log.Error("relay registration lost to another session for this host id; retrying", "err", err, "backoff", backoff)
			} else {
				c.log.Warn("relay registration still refused; retrying", "err", err, "backoff", backoff)
			}
			refused = true
		default:
			switch {
			case !c.quiet:
				c.log.Warn("relay control disconnected; retrying", "err", err, "backoff", backoff)
			case !acked && unreachable == 0:
				c.log.Warn("hosted relay unreachable; retrying in the background", "err", err)
			case !acked:
				c.log.Debug("hosted relay still unreachable; retrying", "err", err, "backoff", backoff)
			default:
				c.log.Warn("relay control disconnected; retrying", "err", err, "backoff", backoff)
			}
		}
		if !acked {
			unreachable++
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(backoff):
		}
		if !acked || errors.Is(err, errControlReplaced) {
			backoff = min(backoff*2, maxBackoff)
		}
	}
}

// proveKey adds the proof of the daemon's key to reg when the relay's upgrade response carried a nonce and the
// connector has a Signer. An older relay sends none and gets none.
func (c *Connector) proveKey(reg *relayv1.Register, resp *http.Response) error {
	// The relay verifies ECDSA only (meshd's own certificate key, tlsutil): any other key registers without a proof,
	// as an older daemon does, rather than failing every registration.
	if _, ok := c.cfg.Signer.(*ecdsa.PrivateKey); !ok || resp == nil {
		return nil
	}
	enc := resp.Header.Get(NonceHeader)
	if enc == "" {
		return nil
	}
	nonce, err := base64.RawURLEncoding.DecodeString(enc)
	if err != nil || len(nonce) < 16 {
		return fmt.Errorf("relay sent a malformed registration nonce")
	}
	spki, err := x509.MarshalPKIXPublicKey(c.cfg.Signer.Public())
	if err != nil {
		return fmt.Errorf("encoding the daemon's public key: %w", err)
	}
	sig, err := c.cfg.Signer.Sign(rand.Reader, RegisterProofDigest(c.cfg.HostID, nonce), crypto.SHA256)
	if err != nil {
		return fmt.Errorf("signing the registration: %w", err)
	}
	reg.DaemonSpki, reg.Proof = spki, sig
	return nil
}

// tokenRetryMax caps the wait between reads of the client tokens after a failure.
const tokenRetryMax = 30 * time.Second

// pushClientTokens sends the relay the client token set on each TokensChanged, for as long as connCtx lasts. A
// failed read retries, 1 s doubling to 30 s, until it reads and sends (a new change restarts the wait at 1 s):
// a revoke or a redeemed pairing must not stay unsent on a healthy link. A change it took but didn't send rings
// again as it leaves, for the next connection.
func (c *Connector) pushClientTokens(connCtx context.Context, ws *websocket.Conn, writeMu *sync.Mutex, done chan<- struct{}) {
	defer close(done)
	pending := false
	defer func() {
		if pending {
			c.TokensChanged()
		}
	}()
	var retry <-chan time.Time
	wait := c.tokenRetry
	for {
		select {
		case <-connCtx.Done():
			return
		case <-c.tokensChanged:
			wait = c.tokenRetry
		case <-retry:
		}
		pending, retry = true, nil
		if connCtx.Err() != nil {
			return
		}
		list, err := c.clientTokens()
		if err != nil {
			c.log.Error("listing the client relay tokens; the relay keeps its last set until a retry reads them",
				"err", err, "retry", wait)
			retry = time.After(wait)
			wait = min(wait*2, tokenRetryMax)
			continue
		}
		writeMu.Lock()
		err = writeControlFrame(connCtx, ws, &relayv1.ControlFrame{
			Frame: &relayv1.ControlFrame_ClientTokens{ClientTokens: &relayv1.ClientTokens{Tokens: list}},
		})
		writeMu.Unlock()
		if err != nil {
			// The connection is going; the next registration carries the set (pending rings for it).
			return
		}
		pending = false
	}
}

// controlDialTimeout bounds the control connection's WebSocket handshake.
const controlDialTimeout = 15 * time.Second

func (c *Connector) connectOnce(ctx context.Context) (heartbeatAcked bool, err error) {
	var hdr http.Header
	if !c.cfg.Open {
		hdr = http.Header{"Authorization": {"Bearer " + c.cfg.Secret}}
	}
	// The handshake gets its own deadline: on the daemon's ctx alone, a relay that took the TCP connection and never
	// answered the upgrade would hold the reconnect forever (the dial only bounds the TCP connect).
	dctx, dcancel := context.WithTimeout(ctx, controlDialTimeout)
	ws, resp, err := websocket.Dial(dctx, c.wsBase+"/v1/daemon/control", &websocket.DialOptions{
		HTTPClient: c.hc,
		HTTPHeader: hdr,
	})
	dcancel()
	if err != nil {
		if resp != nil && (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden) {
			return false, ErrRefused
		}
		return false, err
	}
	ws.SetReadLimit(64 * 1024)
	defer ws.CloseNow()

	reg := &relayv1.Register{
		HostId:        c.cfg.HostID,
		HostName:      c.cfg.HostName,
		DaemonVersion: c.cfg.DaemonVersion,
	}
	if err := c.proveKey(reg, resp); err != nil {
		return false, err
	}
	if c.cfg.ClientTokens != nil {
		// Drain first: a change after this read rings again and is sent once registered.
		select {
		case <-c.tokensChanged:
		default:
		}
		list, err := c.clientTokens()
		if err != nil {
			return false, fmt.Errorf("listing the client relay tokens: %w", err)
		}
		reg.DeviceTokens = true
		reg.ClientTokens = list
	}
	if err := writeControlFrame(ctx, ws, &relayv1.ControlFrame{
		Frame: &relayv1.ControlFrame_Register{Register: reg},
	}); err != nil {
		return false, err
	}

	hctx, hcancel := context.WithTimeout(ctx, 10*time.Second)
	ack, err := readControlFrame(hctx, ws)
	hcancel()
	if err != nil {
		switch websocket.CloseStatus(err) {
		case CloseReplaced:
			return false, errControlReplaced
		case CloseHostInUse:
			return false, errControlRefused
		}
		return false, err
	}
	if ack.GetRegistered() == nil {
		return false, errors.New("expected Registered frame from relay")
	}

	c.lastErr.Store(nil)
	c.online.Store(true)
	c.log.Info("connected to relay", "url", c.cfg.RelayURL, "host", c.cfg.HostID)

	connCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var writeMu sync.Mutex
	c.liveMu.Lock()
	c.live, c.liveWrite = ws, &writeMu
	c.liveMu.Unlock()
	defer func() {
		c.liveMu.Lock()
		if c.live == ws {
			c.live, c.liveWrite = nil, nil
		}
		c.liveMu.Unlock()
	}()
	sendPing := func(seq int64) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		return writeControlFrame(connCtx, ws, &relayv1.ControlFrame{
			Frame: &relayv1.ControlFrame_Ping{Ping: &relayv1.Ping{Seq: seq}},
		})
	}

	if c.cfg.ClientTokens != nil {
		tokensDone := make(chan struct{})
		go c.pushClientTokens(connCtx, ws, &writeMu, tokensDone)
		// The pusher is gone before the next connection drains the signal, so it can't take one meant for it.
		defer func() { cancel(); <-tokensDone }()
	}

	pongCh := make(chan int64, 8)
	hbErr := make(chan error, 1)
	go func() {
		var seq int64 = 1
		sendAndAwait := func() error {
			s := seq
			seq++
			if err := sendPing(s); err != nil {
				return err
			}
			t := time.NewTimer(c.cfg.HeartbeatTimeout)
			defer t.Stop()
			for {
				select {
				case got := <-pongCh:
					if got == s {
						return nil
					}
				case <-t.C:
					return errors.New("relay heartbeat timed out")
				case <-connCtx.Done():
					return connCtx.Err()
				}
			}
		}
		// Immediate first heartbeat verifies bidirectional health and resets backoff.
		if err := sendAndAwait(); err != nil {
			hbErr <- err
			cancel()
			return
		}
		tick := time.NewTicker(c.cfg.HeartbeatInterval)
		defer tick.Stop()
		for {
			select {
			case <-connCtx.Done():
				return
			case <-tick.C:
				if err := sendAndAwait(); err != nil {
					hbErr <- err
					cancel()
					return
				}
			}
		}
	}()

	for {
		f, err := readControlFrame(connCtx, ws)
		if err != nil {
			select {
			case herr := <-hbErr:
				return heartbeatAcked, herr
			default:
			}
			if websocket.CloseStatus(err) == CloseReplaced {
				return heartbeatAcked, errControlReplaced
			}
			return heartbeatAcked, err
		}
		switch v := f.Frame.(type) {
		case *relayv1.ControlFrame_Pong:
			heartbeatAcked = true
			select {
			case pongCh <- v.Pong.Seq:
			default:
			}
		case *relayv1.ControlFrame_DialBack:
			ticket := v.DialBack.Ticket
			go c.handleDialBack(connCtx, ticket)
		case *relayv1.ControlFrame_PairingDropAck:
			c.liveMu.Lock()
			ch := c.dropAcks[v.PairingDropAck.GetId()]
			c.liveMu.Unlock()
			if ch != nil {
				select {
				case ch <- v.PairingDropAck.GetError():
				default:
				}
			}
		}
	}
}

// ErrDropUnanswered means the relay took a pairing drop and never answered: it is older than this daemon (it
// doesn't know drops), or the link went down.
var ErrDropUnanswered = errors.New("the relay did not answer the pairing drop: update mesh-relay, or retry")

// Drop leaves a sealed pairing link on the relay for a browser that holds its code (docs/relay.md, "Pairing
// drops") and waits for the relay to say it holds it.
func (c *Connector) Drop(ctx context.Context, id string, sealed []byte, ttl time.Duration) error {
	ch := make(chan string, 1)
	c.liveMu.Lock()
	ws, writeMu := c.live, c.liveWrite
	if ws == nil {
		c.liveMu.Unlock()
		return errors.New("this host is not connected to its relay")
	}
	if _, busy := c.dropAcks[id]; busy {
		c.liveMu.Unlock()
		return errors.New("a pairing drop with this id is on its way")
	}
	c.dropAcks[id] = ch
	c.liveMu.Unlock()
	defer func() {
		c.liveMu.Lock()
		delete(c.dropAcks, id)
		c.liveMu.Unlock()
	}()
	actx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	// The client tokens go first, on the same connection: the relay reads frames in order, so it accepts the new
	// device's token (minted with the pairing in the drop) before any browser can have read the drop.
	var tokens []*relayv1.ClientToken
	if c.cfg.ClientTokens != nil {
		var err error
		if tokens, err = c.clientTokens(); err != nil {
			return fmt.Errorf("listing the client relay tokens: %w", err)
		}
	}
	writeMu.Lock()
	var err error
	if c.cfg.ClientTokens != nil {
		err = writeControlFrame(actx, ws, &relayv1.ControlFrame{
			Frame: &relayv1.ControlFrame_ClientTokens{ClientTokens: &relayv1.ClientTokens{Tokens: tokens}},
		})
	}
	if err == nil {
		err = writeControlFrame(actx, ws, &relayv1.ControlFrame{Frame: &relayv1.ControlFrame_PairingDrop{
			PairingDrop: &relayv1.PairingDrop{Id: id, Sealed: sealed, TtlSeconds: int64(ttl / time.Second)},
		}})
	}
	writeMu.Unlock()
	if err != nil {
		return fmt.Errorf("sending the pairing drop to the relay: %w", err)
	}
	select {
	case why := <-ch:
		if why != "" {
			return fmt.Errorf("the relay refused the pairing drop: %s", why)
		}
		return nil
	case <-actx.Done():
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return ErrDropUnanswered
	}
}

func (c *Connector) handleDialBack(ctx context.Context, ticket string) {
	dctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var hdr http.Header
	if !c.cfg.Open {
		hdr = http.Header{"Authorization": {"Bearer " + c.cfg.Secret}}
	}
	u := c.wsBase + "/v1/daemon/stream?ticket=" + url.QueryEscape(ticket)
	ws, _, err := websocket.Dial(dctx, u, &websocket.DialOptions{
		HTTPClient: c.hc,
		HTTPHeader: hdr,
	})
	if err != nil {
		c.log.Warn("dial-back failed", "err", err)
		return
	}
	sc := NewWSConn(ws, wsAddr("relay-daemon"), wsAddr("relay-client"))
	if !c.listener.enqueue(sc) {
		_ = sc.Close()
	}
}

func toWSBase(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", err
	}
	switch u.Scheme {
	case "http":
		u.Scheme = "ws"
	case "https":
		u.Scheme = "wss"
	case "ws", "wss":
	default:
		return "", errors.New("relay URL scheme must be http, https, ws, or wss")
	}
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawQuery = ""
	u.Fragment = ""
	return u.String(), nil
}

// chanListener is a net.Listener fed by dialed-back relay connections.
type chanListener struct {
	addr      net.Addr
	conns     chan net.Conn
	closed    chan struct{}
	closeOnce sync.Once
}

func newChanListener(addr net.Addr) *chanListener {
	return &chanListener{
		addr:   addr,
		conns:  make(chan net.Conn, 32),
		closed: make(chan struct{}),
	}
}

func (l *chanListener) enqueue(c net.Conn) bool {
	select {
	case <-l.closed:
		return false
	case l.conns <- c:
		return true
	}
}

func (l *chanListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *chanListener) Close() error {
	l.closeOnce.Do(func() {
		close(l.closed)
		for {
			select {
			case c := <-l.conns:
				_ = c.Close()
			default:
				return
			}
		}
	})
	return nil
}

func (l *chanListener) Addr() net.Addr { return l.addr }
