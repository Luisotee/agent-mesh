package relay

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/coder/websocket"
	"google.golang.org/protobuf/proto"

	relayv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/relay/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/ids"
)

// Typed WebSocket close codes on the relay's control endpoint.
const (
	CloseReplaced   websocket.StatusCode = 4001
	CloseHostInUse  websocket.StatusCode = 4002
	CloseBadRequest websocket.StatusCode = 4003
	CloseShutdown   websocket.StatusCode = 4006
)

// NonceHeader carries the relay's registration nonce in the control upgrade response; a daemon that sees it proves
// its key in Register (daemon_spki, proof).
const NonceHeader = "X-Agentmesh-Nonce"

// registerProofLabel prefixes what a daemon signs to prove its key at registration.
const registerProofLabel = "agentmesh-relay-register-v1\x00"

// relayFullMsg is what an open relay tells a daemon when its host caps are reached; the daemon retries with backoff.
const relayFullMsg = "relay is full: try again later"

// RegisterProofDigest is what a daemon signs (ECDSA, ASN.1) to prove its key when it registers hostID.
func RegisterProofDigest(hostID string, nonce []byte) []byte {
	h := sha256.New()
	h.Write([]byte(registerProofLabel + hostID + "\x00"))
	h.Write(nonce)
	return h.Sum(nil)
}

var (
	errDaemonOffline   = errors.New("daemon offline")
	errDialBackTimeout = errors.New("dial-back timed out")
	errRelayBusy       = errors.New("too many streams for host")
)

// ServerConfig configures a relay Server.
type ServerConfig struct {
	// Secret is the shared token that daemons authenticate with and client tokens derive from. Required unless Open.
	Secret string
	// Open runs the relay without a shared secret (mesh-relay --open): any daemon may register if it proves its
	// key and declares its client tokens. The open-mode limits below apply. A secret must not be set with it.
	Open   bool
	Logger *slog.Logger
	Now    func() time.Time
	// PreambleTimeout bounds the handshake on the raw TCP listener after its first line, the MESH2 answer (default 10s);
	// FirstLineTimeout bounds the first line.
	PreambleTimeout time.Duration
	// TicketTTL bounds how long a dial-back ticket remains valid (default 15s).
	TicketTTL time.Duration
	// DialBackTimeout bounds how long an app connection waits for the daemon to dial back (default 10s).
	DialBackTimeout time.Duration
	// MaxPendingPerHost caps simultaneous unresolved dial-back tickets per host (default 64).
	MaxPendingPerHost int
	// MaxStreamsPerHost caps a host's streams, pending dial-backs and spliced ones together, over both client
	// listeners (default 256, or 64 in open mode): a token holder can't open streams without bound.
	MaxStreamsPerHost int
	// MaxHosts caps live host sessions in open mode (default 1000).
	MaxHosts int
	// MaxHostsPerSource caps host registrations from one source per minute in open mode (default 30).
	MaxHostsPerSource int
	// MaxPins caps the host ids bound to a key in open mode (default MaxHosts), so the pin map is not a memory sink.
	MaxPins int
	// StreamIdleTimeout, in open mode, closes a spliced stream that sent no bytes in either direction for this long
	// (default 30m; 0 keeps it open).
	StreamIdleTimeout time.Duration
	// HostBandwidth, in open mode, is the sustained bytes per second one host's streams together may carry
	// (default 5 MiB/s; 0 removes the cap). A stream over budget waits (TCP backpressure), it is not killed.
	HostBandwidth int64
	// HostBurst is HostBandwidth's burst in bytes (default 32 MiB).
	HostBurst int64
	// PinGrace is how long a host id stays bound to the key of its last proven session after that session ends
	// (default 5m): while it holds, only that key registers the id ("Binding a host id to its daemon").
	PinGrace time.Duration
	// ReplacePingTimeout bounds the ping a registration sends the host's current session: only a session that
	// doesn't answer in time is replaced (default 5s).
	ReplacePingTimeout time.Duration
	// ControlIdleTimeout closes a daemon's control connection that sent no frame for this long (default 90s, over
	// three of the daemon's 25s pings), so a daemon whose link died silently is offline here instead of answering
	// every client with a dial-back timeout until the kernel gives up on the socket.
	ControlIdleTimeout time.Duration
	// DisableMESH1 refuses the old preamble (`MESH1 <host_id> <token>`, which sends the token in the clear). The
	// default keeps it, so an app or daemon from before MESH2 still connects (docs/relay.md, "MESH2").
	DisableMESH1 bool
	// MaxHandshakesPerSource caps the handshakes one source (an IPv4 address, an IPv6 /64) has open at once on the
	// raw TCP listener (default 32). There is no cap over all sources (limits.go).
	MaxHandshakesPerSource int
	// FirstLineTimeout is how long a new connection has to send its first line (default 3s); PreambleTimeout then
	// bounds the rest of the handshake. FailLimit failed handshakes (a wrong proof, a bad line, a stall, an offline
	// host) from one source within FailWindow hold it off for BlockFor (defaults 20, 1m, 1m).
	FirstLineTimeout time.Duration
	FailLimit        int
	FailWindow       time.Duration
	BlockFor         time.Duration
	// TrustedProxies are the peers on the HTTP listener whose X-Forwarded-For names the client for the per-source
	// limits (httpSourceKey): a reverse proxy in front of --listen. Empty trusts none, so every request is keyed by
	// its peer address.
	TrustedProxies []netip.Prefix
	// WebOrigins are the browser pages, besides one served from the relay's own host, that may use the browser
	// endpoints (`/v1/client/connect` and `/v1/pair/{id}`): host patterns (`web.example.com`, `*.example.com`) or
	// full origins (`https://web.example.com`), as `mesh-relay --web-origin` gives them. Empty allows no other page.
	WebOrigins []string
}

// hostPin is the key a host id is bound to. until is zero while a session with the key is registered; lastSeen is
// when that session registered or ended, the clock an open mode's stale pin is reclaimed on.
type hostPin struct {
	key      [sha256.Size]byte
	until    time.Time
	lastSeen time.Time
}

// openPinClaimAfter is how long an open relay keeps a host id bound to a key whose holder has no live registration.
// Pins stay memory-only (the relay stores nothing on disk), so a host id is reclaimable by a new proved key after
// this long, at the cost of a denial of service only: a claimant cannot admit clients without the device tokens.
const openPinClaimAfter = 10 * time.Minute

type pendingStream struct {
	conn net.Conn
	done chan struct{}
}

type pendingTicket struct {
	hostID    string
	expires   time.Time
	abandoned bool
	ch        chan pendingStream
}

type hostSession struct {
	id      string
	name    string
	ws      *websocket.Conn
	writeMu sync.Mutex
	closed  chan struct{}
	cancel  context.CancelFunc
	// key is the SHA-256 of the daemon's proven public key (Register.daemon_spki); zero when it proved none.
	key    [sha256.Size]byte
	proven bool

	// deviceTokens: the daemon gives its devices' tokens (Register.device_tokens), and tokens holds them by
	// hash, with the time each expires on the relay's clock (zero: never). Without it, the host-wide token is
	// checked.
	deviceTokens bool
	tokensMu     sync.Mutex
	tokens       map[[sha256.Size]byte]time.Time
}

// MaxClientTokens caps the client tokens a daemon may give the relay for one host.
const MaxClientTokens = 1000

func (h *hostSession) setTokens(list []*relayv1.ClientToken, now time.Time) {
	m := make(map[[sha256.Size]byte]time.Time, len(list))
	for i, t := range list {
		if i == MaxClientTokens {
			break
		}
		if len(t.GetSha256()) != sha256.Size {
			continue
		}
		var exp time.Time
		if ttl := t.GetTtlSeconds(); ttl > 0 {
			exp = now.Add(time.Duration(ttl) * time.Second)
		}
		m[[sha256.Size]byte(t.GetSha256())] = exp
	}
	h.tokensMu.Lock()
	h.tokens = m
	h.tokensMu.Unlock()
}

func (h *hostSession) acceptsToken(token string, now time.Time) bool {
	if token == "" {
		return false
	}
	sum := TokenHash(token)
	h.tokensMu.Lock()
	exp, ok := h.tokens[sum]
	h.tokensMu.Unlock()
	return ok && (exp.IsZero() || !now.After(exp))
}

// acceptsMAC reports whether mac answers the challenge for any token in the host's live set. It checks every entry
// (at most MaxClientTokens) with no early exit on a mismatch, and stops only at the first match.
func (h *hostSession) acceptsMAC(hostID string, nonce []byte, mac string, now time.Time) bool {
	h.tokensMu.Lock()
	keys := make([][sha256.Size]byte, 0, len(h.tokens))
	for k, exp := range h.tokens {
		if exp.IsZero() || !now.After(exp) {
			keys = append(keys, k)
		}
	}
	h.tokensMu.Unlock()
	for _, k := range keys {
		if validPreambleMAC(k, hostID, nonce, mac) {
			return true
		}
	}
	return false
}

func (h *hostSession) sendFrame(ctx context.Context, f *relayv1.ControlFrame) error {
	b, err := proto.Marshal(f)
	if err != nil {
		return err
	}
	h.writeMu.Lock()
	defer h.writeMu.Unlock()
	wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return h.ws.Write(wctx, websocket.MessageBinary, b)
}

// Server is the self-hosted relay server.
type Server struct {
	cfg ServerConfig
	log *slog.Logger
	now func() time.Time
	mux *http.ServeMux

	limits *handshakeLimiter
	// registers caps host registrations per source in open mode.
	registers *windowLimiter

	mu       sync.Mutex
	hosts    map[string]*hostSession
	tickets  map[string]*pendingTicket
	mesh1Log map[string]time.Time // when each host's last MESH1 client was logged (noteMESH1)
	// pins binds a host id to the key of its proven session, while it lives and PinGrace after (in open mode, for
	// the relay's lifetime).
	pins map[string]*hostPin
	// streams counts each host's spliced streams (a dial-back delivered and not yet ended).
	streams map[string]int
	// drops holds the sealed pairing links daemons leave for browsers (drops.go).
	drops *dropStore
	// buckets holds, in open mode, the bandwidth bucket each host's streams share.
	buckets  map[string]*bucketRef
	stopping chan struct{}
	stopOnce sync.Once
}

// NewServer creates a relay Server.
func NewServer(cfg ServerConfig) (*Server, error) {
	if cfg.Open {
		if strings.TrimSpace(cfg.Secret) != "" {
			return nil, errors.New("relay is open: a secret must not be set")
		}
	} else if strings.TrimSpace(cfg.Secret) == "" {
		return nil, errors.New("relay secret is required (or run the relay with --open)")
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.PreambleTimeout == 0 {
		cfg.PreambleTimeout = 10 * time.Second
	}
	if cfg.TicketTTL == 0 {
		cfg.TicketTTL = 15 * time.Second
	}
	if cfg.DialBackTimeout == 0 {
		cfg.DialBackTimeout = 10 * time.Second
	}
	if cfg.MaxPendingPerHost == 0 {
		cfg.MaxPendingPerHost = 64
	}
	if cfg.MaxStreamsPerHost == 0 {
		if cfg.Open {
			cfg.MaxStreamsPerHost = 64
		} else {
			cfg.MaxStreamsPerHost = 256
		}
	}
	if cfg.Open {
		if cfg.MaxHosts == 0 {
			cfg.MaxHosts = 1000
		}
		if cfg.MaxHostsPerSource == 0 {
			cfg.MaxHostsPerSource = 30
		}
		if cfg.MaxPins == 0 {
			cfg.MaxPins = cfg.MaxHosts
		}
		if cfg.StreamIdleTimeout == 0 {
			cfg.StreamIdleTimeout = 30 * time.Minute
		}
		if cfg.HostBandwidth == 0 {
			cfg.HostBandwidth = 5 << 20
		}
		if cfg.HostBurst == 0 {
			cfg.HostBurst = 32 << 20
		}
	}
	if cfg.PinGrace == 0 {
		cfg.PinGrace = 5 * time.Minute
	}
	if cfg.ReplacePingTimeout == 0 {
		cfg.ReplacePingTimeout = 5 * time.Second
	}
	if cfg.ControlIdleTimeout == 0 {
		cfg.ControlIdleTimeout = 90 * time.Second
	}
	if cfg.MaxHandshakesPerSource == 0 {
		cfg.MaxHandshakesPerSource = 32
	}
	if cfg.FirstLineTimeout == 0 {
		cfg.FirstLineTimeout = 3 * time.Second
	}
	if cfg.FailLimit == 0 {
		cfg.FailLimit = 20
	}
	if cfg.FailWindow == 0 {
		cfg.FailWindow = time.Minute
	}
	if cfg.BlockFor == 0 {
		cfg.BlockFor = time.Minute
	}
	s := &Server{
		cfg:       cfg,
		limits:    newHandshakeLimiter(cfg, cfg.Now),
		registers: newWindowLimiter(cfg.MaxHostsPerSource, time.Minute, cfg.Now),
		log:       cfg.Logger,
		now:       cfg.Now,
		mux:       http.NewServeMux(),
		hosts:     map[string]*hostSession{},
		tickets:   map[string]*pendingTicket{},
		pins:      map[string]*hostPin{},
		streams:   map[string]int{},
		drops:     newDropStore(),
		buckets:   map[string]*bucketRef{},
		stopping:  make(chan struct{}),
	}
	s.mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok\n"))
	})
	s.mux.HandleFunc("GET /v1/daemon/control", s.serveDaemonControl)
	s.mux.HandleFunc("GET /v1/daemon/stream", s.serveDaemonStream)
	s.mux.HandleFunc("GET /v1/client/connect", s.serveClientWS)
	s.mux.HandleFunc("GET /v1/pair/{id}", s.servePairDrop)
	go s.sweepDrops()
	return s, nil
}

// Handler returns the relay's HTTP/WebSocket handler (for --listen, typically behind TLS / reverse proxy).
func (s *Server) Handler() http.Handler { return s.mux }

// Close signals active sessions to shut down.
func (s *Server) Close() {
	s.stopOnce.Do(func() { close(s.stopping) })
}

// HostOnline reports whether hostID currently has an active control session.
func (s *Server) HostOnline(hostID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.hosts[hostID]
	return ok
}

// ServeClientTCP accepts raw TCP connections on l, reads the MESH2 preamble (or the old MESH1 line), requests a dial-back from
// the daemon, answers OK\n, and splices raw bytes without inspecting inner TLS.
func (s *Server) ServeClientTCP(ctx context.Context, l net.Listener) error {
	nl := NoDelayListener(l)
	var tempDelay time.Duration
	for {
		c, err := nl.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			select {
			case <-s.stopping:
				return nil
			default:
			}
			if !temporaryAcceptError(err) {
				return err
			}
			if tempDelay == 0 {
				tempDelay = 5 * time.Millisecond
			} else {
				tempDelay = min(tempDelay*2, time.Second)
			}
			s.log.Warn("relay client TCP accept error; retrying", "err", err, "backoff", tempDelay)
			timer := time.NewTimer(tempDelay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil
			case <-s.stopping:
				timer.Stop()
				return nil
			case <-timer.C:
			}
			continue
		}
		tempDelay = 0
		go s.HandleClientConn(ctx, c)
	}
}

// temporaryAcceptError reports whether an Accept error is worth retrying: a timeout, or running out of file
// descriptors or a connection aborted before Accept returned it.
func temporaryAcceptError(err error) bool {
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return true
	}
	return errors.Is(err, syscall.EMFILE) || errors.Is(err, syscall.ENFILE) ||
		errors.Is(err, syscall.ECONNABORTED) || errors.Is(err, syscall.ENOBUFS) || errors.Is(err, syscall.ENOMEM)
}

// mesh1LogEvery is how often one host's MESH1 clients are logged.
const mesh1LogEvery = time.Hour

// noteMESH1 logs an accepted MESH1 client, at most once per host per mesh1LogEvery: an app or daemon older than MESH2
// still sends its token in the clear. The relay can run with --no-mesh1 once no such line shows for a week
// (docs/relay.md, "Deploying the MESH2 relay").
func (s *Server) noteMESH1(hostID, source string) {
	now := s.now()
	s.mu.Lock()
	if s.mesh1Log == nil {
		s.mesh1Log = map[string]time.Time{}
	}
	last, seen := s.mesh1Log[hostID]
	if seen && now.Sub(last) < mesh1LogEvery {
		s.mu.Unlock()
		return
	}
	if len(s.mesh1Log) >= 1024 {
		for h, t := range s.mesh1Log {
			if now.Sub(t) >= mesh1LogEvery {
				delete(s.mesh1Log, h)
			}
		}
	}
	s.mesh1Log[hostID] = now
	s.mu.Unlock()
	s.log.Warn("relay MESH1 client accepted: an app or daemon older than MESH2 sent its token in the clear (update it; --no-mesh1 once none is left)",
		"host", hostID, "source", source)
}

// HandleClientConn handles one raw TCP client connection.
func (s *Server) HandleClientConn(ctx context.Context, rawConn net.Conn) {
	setNoDelay(rawConn)
	defer rawConn.Close()

	key := sourceKey(rawConn.RemoteAddr())
	if ok, why := s.limits.admit(key); !ok {
		if why == "blocked" {
			s.log.Warn("relay source held off", "source", key)
			writeTCPAbort(rawConn, "busy", "too many failed attempts: wait a minute")
		} else {
			writeTCPAbort(rawConn, "busy", "too many connections")
		}
		return
	}
	released := false
	how := outcomeOK
	release := func() {
		if !released {
			released = true
			s.limits.release(key, how)
		}
	}
	defer release()
	// Every refusal counts against the source, a stall (no full line in time, or the client gone) and an offline host
	// included: a source that only holds slots, or only probes which hosts are online, is held off like one that
	// guesses.
	fail := func(code, msg string) {
		how = outcomeFailed
		if code == "offline" {
			how = outcomeOffline
		}
		s.log.Info("relay handshake refused", "source", key, "code", code)
		writeTCPAbort(rawConn, code, msg)
	}
	readFailed := func(err error) {
		// A connection closed before a full line (a TCP health check, a port probe, a client that died) holds its slot
		// only until it closes, so it counts for nothing; a stall (the deadline) and a line too long do.
		if !errors.Is(err, io.EOF) {
			how = outcomeFailed
		}
		s.log.Info("relay handshake refused", "source", key, "code", "bad_request", "err", err)
		writeTCPAbort(rawConn, "bad_request", err.Error())
	}

	// A first line comes at once from a real client; the rest of the handshake gets PreambleTimeout.
	first := min(s.cfg.FirstLineTimeout, s.cfg.PreambleTimeout)
	_ = rawConn.SetReadDeadline(time.Now().Add(first))
	line, extra, err := readPreambleLine(rawConn, 512)
	if err != nil {
		_ = rawConn.SetReadDeadline(time.Time{})
		readFailed(err)
		return
	}
	_ = rawConn.SetReadDeadline(time.Now().Add(s.cfg.PreambleTimeout))
	parts := strings.Fields(line)
	var hostID string
	switch {
	case len(parts) == 2 && parts[0] == "MESH2":
		hostID = parts[1]
		if len(extra) > 0 {
			_ = rawConn.SetReadDeadline(time.Time{})
			fail("bad_request", "nothing may follow the MESH2 line until the challenge")
			return
		}
		var err error
		extra, err = s.challenge(rawConn, hostID)
		_ = rawConn.SetReadDeadline(time.Time{})
		if err != nil {
			var ce *clientError
			if errors.As(err, &ce) {
				fail(ce.code, ce.msg)
			} else {
				how = outcomeFailed // the client went before it could be sent its challenge
			}
			return
		}
	case len(parts) == 3 && parts[0] == "MESH1" && !s.cfg.DisableMESH1:
		_ = rawConn.SetReadDeadline(time.Time{})
		hostID = parts[1]
		if err := s.authorizeClient(hostID, parts[2]); err != nil {
			if errors.Is(err, errDaemonOffline) {
				fail("offline", "daemon offline")
			} else {
				fail("auth", "invalid relay token")
			}
			return
		}
		s.noteMESH1(hostID, key)
	default:
		_ = rawConn.SetReadDeadline(time.Time{})
		msg := "expected MESH2 <host_id>"
		if !s.cfg.DisableMESH1 {
			msg = "expected MESH2 <host_id> or MESH1 <host_id> <token>"
		}
		fail("bad_request", msg)
		return
	}
	release() // the handshake is over: the dial-back wait and the splice count against no limit

	ps, err := s.openStream(ctx, hostID)
	if err != nil {
		switch {
		case errors.Is(err, errDaemonOffline):
			writeTCPAbort(rawConn, "offline", "daemon offline")
		case errors.Is(err, errRelayBusy):
			writeTCPAbort(rawConn, "busy", "too many streams for this host")
		case errors.Is(err, errDialBackTimeout):
			writeTCPAbort(rawConn, "timeout", "dial-back timed out")
		default:
			writeTCPAbort(rawConn, "unavailable", err.Error())
		}
		return
	}
	defer close(ps.done)

	_ = rawConn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	_, err = rawConn.Write([]byte("OK\n"))
	_ = rawConn.SetWriteDeadline(time.Time{})
	if err != nil {
		_ = ps.conn.Close()
		return
	}

	clientConn := rawConn
	if len(extra) > 0 {
		clientConn = &prefixConn{Conn: rawConn, extra: extra}
	}
	s.splice(ctx, clientConn, ps.conn, hostID)
}

// splice joins a client connection to its host's stream. In open mode it also cuts an idle tunnel and holds the
// host to its shared bandwidth budget.
func (s *Server) splice(ctx context.Context, a, b net.Conn, hostID string) {
	var opt SpliceOptions
	if s.cfg.Open {
		opt.IdleTimeout = s.cfg.StreamIdleTimeout
		opt.Bucket = s.hostBucket(hostID)
		defer s.releaseBucket(hostID)
	}
	SpliceWithOptions(ctx, a, b, opt)
}

// bucketRef is one host's shared bandwidth bucket and how many streams hold it. The map entry goes when the last
// stream ends, so host ids an open relay sees come and go do not accumulate.
type bucketRef struct {
	b    *tokenBucket
	refs int
}

// hostBucket returns the bandwidth bucket hostID's streams share, creating it on first use. Every call must be
// paired with releaseBucket when the stream ends.
func (s *Server) hostBucket(hostID string) *tokenBucket {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.buckets[hostID]
	if r == nil {
		r = &bucketRef{b: newTokenBucket(s.cfg.HostBandwidth, s.cfg.HostBurst, s.now)}
		s.buckets[hostID] = r
	}
	r.refs++
	return r.b
}

// releaseBucket drops one stream's hold on hostID's bucket, removing the bucket with its last stream.
func (s *Server) releaseBucket(hostID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.buckets[hostID]
	if r == nil {
		return
	}
	if r.refs--; r.refs <= 0 {
		delete(s.buckets, hostID)
	}
}

// clientError is a handshake refusal that is told to the client as `ERR <code> <msg>`.
type clientError struct{ code, msg string }

func (e *clientError) Error() string { return e.code + ": " + e.msg }

// challenge runs the rest of the MESH2 handshake on conn (docs/relay.md, "MESH2"): the relay sends a fresh nonce,
// the client answers with an HMAC of it keyed by its token's hash, and only then does the relay ask for a dial-back.
// It returns any bytes the client sent behind its answer. The read deadline is the caller's.
func (s *Server) challenge(conn net.Conn, hostID string) ([]byte, error) {
	s.mu.Lock()
	sess := s.hosts[hostID]
	s.mu.Unlock()
	if sess == nil {
		return nil, &clientError{"offline", "daemon offline"}
	}
	nonce := make([]byte, 32)
	if _, err := rand.Read(nonce); err != nil {
		return nil, &clientError{"unavailable", "no randomness"}
	}
	_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	_, err := fmt.Fprintf(conn, "CHAL %s\n", base64.RawURLEncoding.EncodeToString(nonce))
	_ = conn.SetWriteDeadline(time.Time{})
	if err != nil {
		return nil, err
	}
	line, extra, err := readPreambleLine(conn, 512)
	if err != nil {
		return nil, &clientError{"bad_request", err.Error()}
	}
	mac, ok := strings.CutPrefix(line, "AUTH ")
	if !ok || strings.ContainsAny(mac, " \t") {
		return nil, &clientError{"bad_request", "expected AUTH <mac>"}
	}
	if err := s.authorizeClientMAC(hostID, nonce, mac); err != nil {
		if errors.Is(err, errDaemonOffline) {
			return nil, &clientError{"offline", "daemon offline"}
		}
		return nil, &clientError{"auth", "invalid relay token"}
	}
	return extra, nil
}

var errBadClientToken = errors.New("invalid relay token")

// errPreambleTooLong is a handshake line past its limit.
var errPreambleTooLong = errors.New("preamble line too long")

// authorizeClient checks a client's relay token for hostID before any dial-back is asked for. A daemon that
// gives its devices' tokens is held to them; one that doesn't (an older daemon) to the host-wide token.
func (s *Server) authorizeClient(hostID, tok string) error {
	s.mu.Lock()
	sess := s.hosts[hostID]
	s.mu.Unlock()
	if sess == nil {
		// A device's token can't be judged without its host's list, so any token hears offline.
		return errDaemonOffline
	}
	if sess.deviceTokens {
		if sess.acceptsToken(tok, s.now()) {
			return nil
		}
		return errBadClientToken
	}
	if ValidClientToken(s.cfg.Secret, hostID, tok) {
		return nil
	}
	return errBadClientToken
}

// authorizeClientMAC is authorizeClient for a MESH2 answer: the MAC must match the hash of one token the host
// accepts (every live entry of a device-token host's set, else the host-wide token's hash).
func (s *Server) authorizeClientMAC(hostID string, nonce []byte, mac string) error {
	s.mu.Lock()
	sess := s.hosts[hostID]
	s.mu.Unlock()
	if sess == nil {
		return errDaemonOffline
	}
	if !sess.deviceTokens {
		if validPreambleMAC(PreambleMACKey(ClientToken(s.cfg.Secret, hostID)), hostID, nonce, mac) {
			return nil
		}
		return errBadClientToken
	}
	if sess.acceptsMAC(hostID, nonce, mac, s.now()) {
		return nil
	}
	return errBadClientToken
}

func writeTCPAbort(c net.Conn, code, msg string) {
	msg = strings.ReplaceAll(strings.ReplaceAll(msg, "\n", " "), "\r", " ")
	_ = c.SetWriteDeadline(time.Now().Add(5 * time.Second))
	_, _ = fmt.Fprintf(c, "ERR %s %s\n", code, msg)
}

// readPreambleLine reads one newline-terminated line up to maxBytes, returning any bytes that arrived after
// the newline in the same Read so pipelined bytes are preserved.
func readPreambleLine(r io.Reader, maxBytes int) (string, []byte, error) {
	buf := make([]byte, maxBytes)
	total := 0
	for total < maxBytes {
		n, err := r.Read(buf[total:])
		if n > 0 {
			searchStart := total
			total += n
			if idx := bytes.IndexByte(buf[searchStart:total], '\n'); idx >= 0 {
				nl := searchStart + idx
				line := strings.TrimRight(string(buf[:nl]), "\r")
				var extra []byte
				if nl+1 < total {
					extra = append([]byte(nil), buf[nl+1:total]...)
				}
				return line, extra, nil
			}
		}
		if err != nil {
			return "", nil, err
		}
	}
	return "", nil, errPreambleTooLong
}

// refuseHTTP answers a request the per-source limits or a bad credential refuse, and logs it with its source.
func (s *Server) refuseHTTP(w http.ResponseWriter, r *http.Request, key string, status int, msg string) {
	s.log.Info("relay request refused", "source", key, "path", r.URL.Path, "status", status)
	http.Error(w, msg, status)
}

// admitHTTP starts an unauthenticated request of key on the per-source limiter, as a raw TCP handshake is, and
// answers 429 when the source is held off or has too many open.
func (s *Server) admitHTTP(w http.ResponseWriter, r *http.Request, key string) bool {
	ok, why := s.limits.admit(key)
	switch {
	case ok:
		return true
	case why == "blocked":
		// Only a block has a known end; a source at its open cap may retry as soon as one of them closes.
		w.Header().Set("Retry-After", strconv.Itoa(int(s.cfg.BlockFor.Seconds())))
		s.refuseHTTP(w, r, key, http.StatusTooManyRequests, "too many failed attempts: wait a minute")
	default:
		s.refuseHTTP(w, r, key, http.StatusTooManyRequests, "too many connections")
	}
	return false
}

// refuseBadStream counts a stream request with a missing or spent ticket as a failed handshake of its source in
// open mode, where no bearer proves the caller. It reports true when it already answered the request.
func (s *Server) refuseBadStream(w http.ResponseWriter, r *http.Request) bool {
	if !s.cfg.Open {
		return false
	}
	key := httpSourceKey(r, s.cfg.TrustedProxies)
	if !s.admitHTTP(w, r, key) {
		return true
	}
	s.limits.release(key, outcomeFailed)
	return false
}

// checkDaemonSecret checks a daemon endpoint's bearer secret. A right secret always passes and counts against
// nothing, so a daemon behind an address it shares with a misbehaving client is never held off. A wrong one counts
// as a failed handshake of its source (shared with the raw TCP listener), and a source held off hears 429.
func (s *Server) checkDaemonSecret(w http.ResponseWriter, r *http.Request) bool {
	if s.cfg.Open {
		// An open relay has no bearer; the daemon still proves its key at registration and holds a ticket on a stream.
		return true
	}
	if ValidSecret(s.cfg.Secret, auth.BearerToken(r.Header)) {
		return true
	}
	key := httpSourceKey(r, s.cfg.TrustedProxies)
	if !s.admitHTTP(w, r, key) {
		return false
	}
	s.limits.release(key, outcomeFailed)
	s.refuseHTTP(w, r, key, http.StatusUnauthorized, "invalid relay token")
	return false
}

func (s *Server) serveDaemonControl(w http.ResponseWriter, r *http.Request) {
	if !s.checkDaemonSecret(w, r) {
		return
	}
	key := httpSourceKey(r, s.cfg.TrustedProxies)
	if s.cfg.Open && !s.registers.allow(key) {
		// Counted before the upgrade, so a source cannot walk around its registration cap with refused sockets.
		s.refuseHTTP(w, r, key, http.StatusTooManyRequests, "too many host registrations: wait a minute")
		return
	}
	nonce := make([]byte, 32)
	if _, err := rand.Read(nonce); err != nil {
		http.Error(w, "nonce", http.StatusInternalServerError)
		return
	}
	w.Header().Set(NonceHeader, base64.RawURLEncoding.EncodeToString(nonce))
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	ws.SetReadLimit(64 * 1024)

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	hctx, hcancel := context.WithTimeout(ctx, 10*time.Second)
	regFrame, err := readControlFrame(hctx, ws)
	hcancel()
	if err != nil || regFrame.GetRegister() == nil || strings.TrimSpace(regFrame.GetRegister().HostId) == "" {
		_ = ws.Close(CloseBadRequest, "first frame must be Register with host_id")
		return
	}
	reg := regFrame.GetRegister()
	sess := &hostSession{
		id:           reg.HostId,
		name:         reg.HostName,
		ws:           ws,
		closed:       make(chan struct{}),
		cancel:       cancel,
		deviceTokens: reg.DeviceTokens,
	}
	if reg.DeviceTokens {
		sess.setTokens(reg.ClientTokens, s.now())
	}
	if s.cfg.Open {
		// An open relay has no secret to fall back to, so it accepts only a host that proves its key and declares
		// the client tokens its devices present. A daemon from before this mode does neither; without the token
		// declaration its clients would be checked against a host-wide token derived from the empty secret, which
		// anyone could compute, so it is refused before it is accepted, with a reason its log shows.
		switch {
		case !reg.DeviceTokens:
			s.log.Warn("daemon registration refused", "source", key, "why", "no client tokens")
			_ = ws.Close(CloseBadRequest, "open relay: the daemon must declare its client tokens (update it)")
			return
		case len(reg.DaemonSpki) == 0 || len(reg.Proof) == 0:
			s.log.Warn("daemon registration refused", "source", key, "why", "no key proof")
			_ = ws.Close(CloseBadRequest, "open relay: the daemon must prove its key")
			return
		}
	}
	if len(reg.DaemonSpki) > 0 || len(reg.Proof) > 0 {
		if err := verifyRegisterProof(reg, nonce); err != nil {
			if s.cfg.Open {
				s.log.Warn("daemon registration refused", "source", key, "why", "bad key proof")
			} else {
				s.log.Warn("daemon registration refused: bad key proof", "host", sess.id, "err", err)
			}
			_ = ws.Close(CloseBadRequest, "bad key proof")
			return
		}
		sess.key, sess.proven = sha256.Sum256(reg.DaemonSpki), true
	}

	if why := s.claimHost(ctx, sess); why != "" {
		if s.cfg.Open {
			s.log.Warn("daemon registration refused", "source", key, "why", why)
			if why == relayFullMsg {
				// Its own code, so the daemon's log says the relay is full rather than that another session holds
				// the host id.
				_ = ws.Close(websocket.StatusTryAgainLater, why)
				return
			}
		} else {
			s.log.Warn("daemon registration refused", "host", sess.id, "why", why, "proven", sess.proven)
		}
		_ = ws.Close(CloseHostInUse, why)
		return
	}

	defer func() {
		close(sess.closed)
		s.mu.Lock()
		if s.hosts[sess.id] == sess {
			delete(s.hosts, sess.id)
			// In open mode the pin stays as a first-come marker (reclaimed after openPinClaimAfter without a live
			// holder), so a stranger who reconnects with the same host id soon still must prove the same key. The
			// map is bounded by MaxPins.
			if p := s.pins[sess.id]; p != nil && sess.proven && p.key == sess.key {
				p.lastSeen = s.now()
				if !s.cfg.Open && p.until.IsZero() {
					p.until = s.now().Add(s.cfg.PinGrace)
				}
			}
		}
		s.mu.Unlock()
		s.log.Info("daemon control disconnected", "host", sess.id)
	}()

	if err := sess.sendFrame(ctx, &relayv1.ControlFrame{
		Frame: &relayv1.ControlFrame_Registered{Registered: &relayv1.Registered{HostId: sess.id}},
	}); err != nil {
		_ = ws.CloseNow()
		return
	}
	s.log.Info("daemon registered", "host", sess.id, "name", sess.name, "version", reg.DaemonVersion,
		"device_tokens", reg.DeviceTokens)

	go func() {
		select {
		case <-s.stopping:
			_ = ws.Close(CloseShutdown, "relay shutting down")
			cancel()
		case <-ctx.Done():
		}
	}()

	for {
		rctx, rcancel := context.WithTimeout(ctx, s.cfg.ControlIdleTimeout)
		f, err := readControlFrame(rctx, ws)
		idle := rctx.Err() != nil && ctx.Err() == nil
		rcancel()
		if err != nil {
			if idle {
				s.log.Warn("daemon control idle; closing", "host", sess.id, "idle", s.cfg.ControlIdleTimeout)
			}
			_ = ws.CloseNow()
			return
		}
		switch v := f.Frame.(type) {
		case *relayv1.ControlFrame_Ping:
			if err := sess.sendFrame(ctx, &relayv1.ControlFrame{
				Frame: &relayv1.ControlFrame_Pong{Pong: &relayv1.Pong{Seq: v.Ping.Seq}},
			}); err != nil {
				_ = ws.CloseNow()
				return
			}
		case *relayv1.ControlFrame_ClientTokens:
			if sess.deviceTokens {
				sess.setTokens(v.ClientTokens.GetTokens(), s.now())
			}
		case *relayv1.ControlFrame_PairingDrop:
			why := s.drops.put(sess.id, v.PairingDrop, s.now())
			if why != "" {
				s.log.Info("pairing drop refused", "host", sess.id, "why", why)
			}
			if err := sess.sendFrame(ctx, &relayv1.ControlFrame{Frame: &relayv1.ControlFrame_PairingDropAck{
				PairingDropAck: &relayv1.PairingDropAck{Id: v.PairingDrop.GetId(), Error: why},
			}}); err != nil {
				_ = ws.CloseNow()
				return
			}
		}
	}
}

// verifyRegisterProof checks that reg.Proof is the signature of the key in reg.DaemonSpki over the registration
// digest of reg.HostId and the relay's nonce.
func verifyRegisterProof(reg *relayv1.Register, nonce []byte) error {
	pub, err := x509.ParsePKIXPublicKey(reg.DaemonSpki)
	if err != nil {
		return fmt.Errorf("daemon_spki: %w", err)
	}
	ec, ok := pub.(*ecdsa.PublicKey)
	if !ok {
		return errors.New("daemon_spki is not an ECDSA key")
	}
	if !ecdsa.VerifyASN1(ec, RegisterProofDigest(reg.HostId, nonce), reg.Proof) {
		return errors.New("proof does not verify")
	}
	return nil
}

// claimHost makes sess the host's registered session, or says why not (docs/relay.md, "Binding a host id to its
// daemon"):
//   - a host id bound to a key (a proven session, live or ended within PinGrace) is registered only with that key;
//   - a session already registered for the id is replaced only when it doesn't answer a ping within
//     ReplacePingTimeout (a daemon reconnecting finds its old session dead, a second claimant finds it alive), or
//     when the newcomer proves a key and the session proved none: an unproven session can't show the id is its
//     own, so a secret holder registering without a proof can't keep a proving daemon out.
//
// A proven session binds the id to its key.
func (s *Server) claimHost(ctx context.Context, sess *hostSession) string {
	for {
		now := s.now()
		s.mu.Lock()
		for id, p := range s.pins {
			if !p.until.IsZero() && now.After(p.until) {
				delete(s.pins, id)
			}
		}
		if p := s.pins[sess.id]; p != nil && (!sess.proven || p.key != sess.key) {
			// In open mode a pin is only a first-come marker while its holder is around: once that holder has had
			// no live registration for openPinClaimAfter, a new proved key may claim the id (DoS only: without the
			// device tokens it cannot admit clients, and clients pin the host's certificate).
			stale := s.cfg.Open && sess.proven && s.hosts[sess.id] == nil && now.Sub(p.lastSeen) >= openPinClaimAfter
			if !stale {
				s.mu.Unlock()
				return "host id is bound to another daemon key"
			}
			delete(s.pins, sess.id)
		}
		old := s.hosts[sess.id]
		if old == nil {
			if s.cfg.Open && len(s.hosts) >= s.cfg.MaxHosts {
				s.mu.Unlock()
				return relayFullMsg
			}
			if !s.installLocked(sess) {
				s.mu.Unlock()
				return relayFullMsg
			}
			s.mu.Unlock()
			return ""
		}
		s.mu.Unlock()

		var err error
		if sess.proven && !old.proven {
			err = errors.New("the newcomer proved a key and the session did not")
		} else {
			pctx, cancel := context.WithTimeout(ctx, s.cfg.ReplacePingTimeout)
			err = old.ws.Ping(pctx)
			cancel()
			if ctx.Err() != nil {
				return "registration canceled"
			}
			if err == nil {
				return "host id is registered by a live session"
			}
		}

		s.mu.Lock()
		if s.hosts[sess.id] != old {
			// Another registration (or the old session's end) changed the slot during the ping: look again.
			s.mu.Unlock()
			continue
		}
		if !s.installLocked(sess) {
			s.mu.Unlock()
			return relayFullMsg
		}
		s.mu.Unlock()
		s.log.Info("replacing daemon control connection", "host", sess.id, "why", err)
		_ = old.ws.Close(CloseReplaced, "replaced")
		old.cancel()
		return ""
	}
}

// installLocked registers sess for its host id and binds the id to its key when it proved one. s.mu is held. It
// returns false when open mode's pin cap is full and the session would add a pin, so the caller refuses it.
func (s *Server) installLocked(sess *hostSession) bool {
	if sess.proven && s.cfg.Open {
		if _, ok := s.pins[sess.id]; !ok && len(s.pins) >= s.cfg.MaxPins {
			return false
		}
	}
	s.hosts[sess.id] = sess
	if sess.proven {
		s.pins[sess.id] = &hostPin{key: sess.key, lastSeen: s.now()}
	}
	return true
}

func (s *Server) serveDaemonStream(w http.ResponseWriter, r *http.Request) {
	if !s.checkDaemonSecret(w, r) {
		return
	}
	tk := r.URL.Query().Get("ticket")
	if tk == "" {
		if s.refuseBadStream(w, r) {
			return
		}
		http.Error(w, "missing ticket", http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	pt, ok := s.tickets[tk]
	if ok {
		delete(s.tickets, tk)
		// Counted from the claim on, so a stream between its ticket and its splice still counts against the cap.
		s.streams[pt.hostID]++
	}
	s.mu.Unlock()
	if !ok {
		if s.refuseBadStream(w, r) {
			return
		}
		http.Error(w, "invalid or already used ticket", http.StatusNotFound)
		return
	}
	defer func() {
		s.mu.Lock()
		if s.streams[pt.hostID]--; s.streams[pt.hostID] <= 0 {
			delete(s.streams, pt.hostID)
		}
		s.mu.Unlock()
	}()
	if s.now().After(pt.expires) {
		http.Error(w, "ticket expired", http.StatusGone)
		return
	}

	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	dc := newWSConn(ws, nil, nil)
	done := make(chan struct{})
	s.mu.Lock()
	if pt.abandoned {
		s.mu.Unlock()
		_ = dc.Close()
		return
	}
	pt.ch <- pendingStream{conn: dc, done: done}
	s.mu.Unlock()

	select {
	case <-done:
	case <-dc.done():
	case <-s.stopping:
		_ = dc.Close()
	case <-r.Context().Done():
		_ = dc.Close()
	}
}

// serveClientWS is the WebSocket client endpoint (/v1/client/connect?host_id=...), for browsers (the web client's
// WebAssembly dialer); native clients use ServeClientTCP. A request with no Authorization header (a browser can't
// set one on a WebSocket) runs the MESH2 challenge as WebSocket messages instead (serveClientWSChallenge), so its
// token never crosses the wire either; one with a bearer token is checked before the upgrade, as before.
//
// Until its token is checked a request counts against its source like a raw TCP handshake, on the same limiter
// (docs/relay.md, "Per-source limits"): a source held off there is held off here, and the other way round.
func (s *Server) serveClientWS(w http.ResponseWriter, r *http.Request) {
	key := httpSourceKey(r, s.cfg.TrustedProxies)
	if !s.admitHTTP(w, r, key) {
		return
	}
	hostID := r.URL.Query().Get("host_id")
	if hostID == "" {
		s.limits.release(key, outcomeFailed)
		s.refuseHTTP(w, r, key, http.StatusBadRequest, "missing host_id")
		return
	}
	if r.Header.Get("Origin") != "" && !webOriginAllowed(r.Header.Get("Origin"), r.Host, s.cfg.WebOrigins) {
		s.limits.release(key, outcomeFailed)
		s.refuseHTTP(w, r, key, http.StatusForbidden, "this page's origin may not use the relay (mesh-relay --web-origin)")
		return
	}
	accept := &websocket.AcceptOptions{InsecureSkipVerify: true} // the Origin was checked just above
	if auth.BearerToken(r.Header) == "" {
		s.serveClientWSChallenge(w, r, key, hostID, accept)
		return
	}
	if err := s.authorizeClient(hostID, auth.BearerToken(r.Header)); err != nil {
		if errors.Is(err, errDaemonOffline) {
			s.limits.release(key, outcomeOffline)
			s.refuseHTTP(w, r, key, http.StatusServiceUnavailable, "daemon offline")
		} else {
			s.limits.release(key, outcomeFailed)
			s.refuseHTTP(w, r, key, http.StatusUnauthorized, "invalid relay token")
		}
		return
	}
	s.limits.release(key, outcomeOK) // authorized: the dial-back wait and the splice count against no limit
	ps, err := s.openStream(r.Context(), hostID)
	if err != nil {
		switch {
		case errors.Is(err, errDaemonOffline):
			http.Error(w, "daemon offline", http.StatusServiceUnavailable)
		case errors.Is(err, errRelayBusy):
			http.Error(w, "too many streams for this host", http.StatusTooManyRequests)
		case errors.Is(err, errDialBackTimeout):
			http.Error(w, "dial-back timed out", http.StatusGatewayTimeout)
		default:
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
		}
		return
	}
	defer close(ps.done)

	ws, err := websocket.Accept(w, r, accept)
	if err != nil {
		_ = ps.conn.Close()
		return
	}
	cc := NewWSConn(ws, nil, nil)
	s.splice(r.Context(), cc, ps.conn, hostID)
}

// serveClientWSChallenge runs MESH2 over an accepted WebSocket (docs/relay.md, "Browser clients"): the relay sends
// the text message `CHAL <nonce>`, the client answers `AUTH <mac>` (wire.PreambleMAC), and the relay answers `OK`
// once the daemon dialed back, or `ERR <code> <message>` and closes. After OK the WebSocket's binary messages carry
// the client's end-to-end TLS, which the relay splices to the daemon unread.
func (s *Server) serveClientWSChallenge(w http.ResponseWriter, r *http.Request, key, hostID string, accept *websocket.AcceptOptions) {
	ws, err := websocket.Accept(w, r, accept)
	if err != nil {
		s.limits.release(key, outcomeFailed)
		return
	}
	ws.SetReadLimit(512)
	how := outcomeOK
	released := false
	release := func() {
		if !released {
			released = true
			s.limits.release(key, how)
		}
	}
	defer release()
	ctx, cancel := context.WithTimeout(r.Context(), s.cfg.PreambleTimeout)
	defer cancel()
	// A reply gets its own few seconds: the handshake's may be spent by a slow dial-back.
	reply := func(text string) error {
		wctx, wcancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer wcancel()
		return ws.Write(wctx, websocket.MessageText, []byte(text))
	}
	refuse := func(code, msg string) {
		_ = reply("ERR " + code + " " + strings.ReplaceAll(msg, "\n", " "))
		_ = ws.Close(websocket.StatusPolicyViolation, code)
	}
	nonce := make([]byte, 32)
	if _, err := rand.Read(nonce); err != nil {
		refuse("unavailable", "no randomness")
		return
	}
	s.mu.Lock()
	online := s.hosts[hostID] != nil
	s.mu.Unlock()
	if !online {
		how = outcomeOffline
		refuse("offline", "daemon offline")
		return
	}
	if err := ws.Write(ctx, websocket.MessageText, []byte("CHAL "+base64.RawURLEncoding.EncodeToString(nonce))); err != nil {
		how = outcomeFailed
		_ = ws.CloseNow()
		return
	}
	typ, msg, err := ws.Read(ctx)
	if err != nil {
		how = outcomeFailed
		_ = ws.CloseNow()
		return
	}
	mac, ok := strings.CutPrefix(string(msg), "AUTH ")
	if typ != websocket.MessageText || !ok || strings.ContainsAny(mac, " \t\r\n") {
		how = outcomeFailed
		refuse("bad_request", "expected AUTH <mac>")
		return
	}
	if err := s.authorizeClientMAC(hostID, nonce, mac); err != nil {
		if errors.Is(err, errDaemonOffline) {
			how = outcomeOffline
			refuse("offline", "daemon offline")
		} else {
			how = outcomeFailed
			refuse("auth", "invalid relay token")
		}
		return
	}
	release() // authorized: the dial-back wait and the splice count against no limit
	ps, err := s.openStream(r.Context(), hostID)
	if err != nil {
		switch {
		case errors.Is(err, errDaemonOffline):
			refuse("offline", "daemon offline")
		case errors.Is(err, errRelayBusy):
			refuse("busy", "too many streams for this host")
		case errors.Is(err, errDialBackTimeout):
			refuse("timeout", "dial-back timed out")
		default:
			refuse("unavailable", err.Error())
		}
		return
	}
	defer close(ps.done)
	if err := reply("OK"); err != nil {
		_ = ps.conn.Close()
		_ = ws.CloseNow()
		return
	}
	cc := NewWSConn(ws, nil, nil)
	s.splice(r.Context(), cc, ps.conn, hostID)
}

func (s *Server) openStream(ctx context.Context, hostID string) (pendingStream, error) {
	s.mu.Lock()
	sess := s.hosts[hostID]
	if sess == nil {
		s.mu.Unlock()
		return pendingStream{}, errDaemonOffline
	}
	now := s.now()
	pendingCount := 0
	for k, pt := range s.tickets {
		if now.After(pt.expires) {
			delete(s.tickets, k)
			continue
		}
		if pt.hostID == hostID {
			pendingCount++
		}
	}
	if pendingCount >= s.cfg.MaxPendingPerHost || pendingCount+s.streams[hostID] >= s.cfg.MaxStreamsPerHost {
		s.mu.Unlock()
		return pendingStream{}, errRelayBusy
	}
	tk := ids.Secret("rtk_")
	streamID := ids.New("s", 10)
	pt := &pendingTicket{
		hostID:  hostID,
		expires: now.Add(s.cfg.TicketTTL),
		ch:      make(chan pendingStream, 1),
	}
	s.tickets[tk] = pt
	s.mu.Unlock()

	abandon := func() {
		s.mu.Lock()
		delete(s.tickets, tk)
		pt.abandoned = true
		s.mu.Unlock()
		// Drain if serveDaemonStream delivered just before pt.abandoned was set.
		select {
		case ps := <-pt.ch:
			_ = ps.conn.Close()
			close(ps.done)
		default:
		}
	}

	if err := sess.sendFrame(ctx, &relayv1.ControlFrame{
		Frame: &relayv1.ControlFrame_DialBack{
			DialBack: &relayv1.DialBack{Ticket: tk, StreamId: streamID},
		},
	}); err != nil {
		abandon()
		return pendingStream{}, errDaemonOffline
	}

	timer := time.NewTimer(s.cfg.DialBackTimeout)
	defer timer.Stop()

	select {
	case ps := <-pt.ch:
		return ps, nil
	case <-sess.closed:
		abandon()
		return pendingStream{}, errDaemonOffline
	case <-s.stopping:
		abandon()
		return pendingStream{}, errors.New("relay shutting down")
	case <-ctx.Done():
		abandon()
		return pendingStream{}, ctx.Err()
	case <-timer.C:
		abandon()
		return pendingStream{}, errDialBackTimeout
	}
}

func readControlFrame(ctx context.Context, ws *websocket.Conn) (*relayv1.ControlFrame, error) {
	typ, data, err := ws.Read(ctx)
	if err != nil {
		return nil, err
	}
	if typ != websocket.MessageBinary {
		return nil, errors.New("text frame on binary control stream")
	}
	f := &relayv1.ControlFrame{}
	if err := proto.Unmarshal(data, f); err != nil {
		return nil, err
	}
	return f, nil
}

func writeControlFrame(ctx context.Context, ws *websocket.Conn, f *relayv1.ControlFrame) error {
	b, err := proto.Marshal(f)
	if err != nil {
		return err
	}
	wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return ws.Write(wctx, websocket.MessageBinary, b)
}
