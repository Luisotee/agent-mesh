package relay

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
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
	CloseBadRequest websocket.StatusCode = 4003
	CloseShutdown   websocket.StatusCode = 4006
)

var (
	errDaemonOffline   = errors.New("daemon offline")
	errDialBackTimeout = errors.New("dial-back timed out")
	errRelayBusy       = errors.New("too many pending streams for host")
)

// ServerConfig configures a relay Server.
type ServerConfig struct {
	// Secret is the shared token that daemons authenticate with and client tokens derive from. Required.
	Secret string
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
}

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

	mu       sync.Mutex
	hosts    map[string]*hostSession
	tickets  map[string]*pendingTicket
	mesh1Log map[string]time.Time // when each host's last MESH1 client was logged (noteMESH1)
	stopping chan struct{}
	stopOnce sync.Once
}

// NewServer creates a relay Server.
func NewServer(cfg ServerConfig) (*Server, error) {
	if strings.TrimSpace(cfg.Secret) == "" {
		return nil, errors.New("relay secret is required")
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
		cfg:      cfg,
		limits:   newHandshakeLimiter(cfg, cfg.Now),
		log:      cfg.Logger,
		now:      cfg.Now,
		mux:      http.NewServeMux(),
		hosts:    map[string]*hostSession{},
		tickets:  map[string]*pendingTicket{},
		stopping: make(chan struct{}),
	}
	s.mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok\n"))
	})
	s.mux.HandleFunc("GET /v1/daemon/control", s.serveDaemonControl)
	s.mux.HandleFunc("GET /v1/daemon/stream", s.serveDaemonStream)
	s.mux.HandleFunc("GET /v1/client/connect", s.serveClientWS)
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
			writeTCPAbort(rawConn, "busy", "too many pending streams")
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
	Splice(ctx, clientConn, ps.conn)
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

// checkDaemonSecret checks a daemon endpoint's bearer secret. A right secret always passes and counts against
// nothing, so a daemon behind an address it shares with a misbehaving client is never held off. A wrong one counts
// as a failed handshake of its source (shared with the raw TCP listener), and a source held off hears 429.
func (s *Server) checkDaemonSecret(w http.ResponseWriter, r *http.Request) bool {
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

	s.mu.Lock()
	old := s.hosts[sess.id]
	s.hosts[sess.id] = sess
	s.mu.Unlock()
	if old != nil {
		s.log.Info("replacing daemon control connection", "host", sess.id)
		_ = old.ws.Close(CloseReplaced, "replaced")
		old.cancel()
	}

	defer func() {
		close(sess.closed)
		s.mu.Lock()
		if s.hosts[sess.id] == sess {
			delete(s.hosts, sess.id)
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
		}
	}
}

func (s *Server) serveDaemonStream(w http.ResponseWriter, r *http.Request) {
	if !s.checkDaemonSecret(w, r) {
		return
	}
	tk := r.URL.Query().Get("ticket")
	if tk == "" {
		http.Error(w, "missing ticket", http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	pt, ok := s.tickets[tk]
	if ok {
		delete(s.tickets, tk)
	}
	s.mu.Unlock()
	if !ok {
		http.Error(w, "invalid or already used ticket", http.StatusNotFound)
		return
	}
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

// serveClientWS is an optional WebSocket client endpoint (/v1/client/connect?host_id=...) for future browser
// clients; native clients use ServeClientTCP directly.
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
			http.Error(w, "too many pending streams", http.StatusTooManyRequests)
		case errors.Is(err, errDialBackTimeout):
			http.Error(w, "dial-back timed out", http.StatusGatewayTimeout)
		default:
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
		}
		return
	}
	defer close(ps.done)

	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		_ = ps.conn.Close()
		return
	}
	cc := NewWSConn(ws, nil, nil)
	Splice(r.Context(), cc, ps.conn)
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
	if pendingCount >= s.cfg.MaxPendingPerHost {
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
