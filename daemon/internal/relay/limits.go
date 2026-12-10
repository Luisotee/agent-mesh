package relay

import (
	"math"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"
)

// handshakeLimiter bounds what one source address can do on the raw TCP listener before it is authenticated:
// how many handshakes it has open, and how many it may fail (a wrong proof, a bad line, a stall, a host that is
// offline) in a window before it is held off. A source is one IPv4 address or one IPv6 /64. There is deliberately no
// cap over all sources: a cap that idle connections can fill would let a few addresses lock every client out, and
// the per-source limits already hold each one to a few slots. Connections already spliced count against none of it.
type handshakeLimiter struct {
	maxOpenPerSource int
	failLimit        int
	offlineLimit     int
	failWindow       time.Duration
	blockFor         time.Duration

	mu    sync.Mutex
	byIP  map[string]*sourceState
	opsN  int
	clock func() time.Time
}

type sourceState struct {
	open         int
	fails        int
	offline      int // `ERR offline` answers in the window: probing for hosts that are online, or a retry for one that is not
	windowStart  time.Time
	blockedUntil time.Time
}

func newHandshakeLimiter(cfg ServerConfig, clock func() time.Time) *handshakeLimiter {
	return &handshakeLimiter{
		maxOpenPerSource: cfg.MaxHandshakesPerSource,
		failLimit:        cfg.FailLimit,
		offlineLimit:     cfg.FailLimit * 6,
		failWindow:       cfg.FailWindow,
		blockFor:         cfg.BlockFor,
		byIP:             map[string]*sourceState{},
		clock:            clock,
	}
}

// sourceKey is the limiter's key for a connection's remote address: the IP, with an IPv6 address cut to its /64.
func sourceKey(a net.Addr) string {
	host := a.String()
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return host
	}
	return addrKey(ip)
}

// addrKey is sourceKey for a parsed address: an IPv4 address (a v4-mapped IPv6 one included) as is, an IPv6 one cut
// to its /64.
func addrKey(ip netip.Addr) string {
	ip = ip.Unmap().WithZone("")
	if ip.Is4() {
		return ip.String()
	}
	p, _ := ip.Prefix(64)
	return p.Addr().String()
}

// httpSourceKey is the limiter's key for a request on the HTTP listener. A request from a trusted proxy (its peer
// address is in trusted) is keyed by the client the proxy names: the rightmost X-Forwarded-For entry that is not a
// trusted proxy itself, since a proxy appends the address it saw and a client can only forge the entries before it.
// Any other request, or one whose header names no usable address, is keyed by its peer address.
func httpSourceKey(r *http.Request, trusted []netip.Prefix) string {
	host := r.RemoteAddr
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	peer, err := netip.ParseAddr(host)
	if err != nil {
		return host
	}
	if !inPrefixes(peer, trusted) {
		return addrKey(peer)
	}
	var hops []string
	for _, v := range r.Header.Values("X-Forwarded-For") {
		hops = append(hops, strings.Split(v, ",")...)
	}
	for i := len(hops) - 1; i >= 0; i-- {
		a, ok := parseHop(strings.TrimSpace(hops[i]))
		if !ok {
			break // a malformed entry: what is left of it can't be trusted
		}
		if !inPrefixes(a, trusted) {
			return addrKey(a)
		}
	}
	return addrKey(peer)
}

// parseHop reads one X-Forwarded-For entry: an address, or one with a port (`1.2.3.4:5678`, `[2001:db8::1]:5678`),
// which some proxies send.
func parseHop(h string) (netip.Addr, bool) {
	if a, err := netip.ParseAddr(h); err == nil {
		return a, true
	}
	if ap, err := netip.ParseAddrPort(h); err == nil {
		return ap.Addr(), true
	}
	return netip.Addr{}, false
}

func inPrefixes(a netip.Addr, ps []netip.Prefix) bool {
	a = a.Unmap().WithZone("")
	for _, p := range ps {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// admit reports whether a new handshake from key may start, and counts it open when it may. The reason is one of
// "" (admitted), "blocked" (too many failures lately) or "busy" (too many open from this source).
func (l *handshakeLimiter) admit(key string) (ok bool, reason string) {
	now := l.clock()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.prune(now)
	s := l.byIP[key]
	if s != nil && now.Before(s.blockedUntil) {
		return false, "blocked"
	}
	if s != nil && s.open >= l.maxOpenPerSource {
		return false, "busy"
	}
	if s == nil {
		if len(l.byIP) >= maxSources && !l.evictIdle(now) {
			return false, "busy"
		}
		s = &sourceState{}
		l.byIP[key] = s
	}
	s.open++
	return true, ""
}

// outcome is how a handshake ended, for the limiter.
type outcome int

const (
	outcomeOK      outcome = iota // spliced, or a refusal that is not the client's doing
	outcomeFailed                 // a wrong proof, a bad line, a stall
	outcomeOffline                // the host asked for is not connected
)

// release ends a handshake admitted for key and counts how it ended against the source. An offline answer has a
// budget of its own, six times the failures': a client retrying a host that is switched off is not an attacker, but
// a source probing which hosts are online is still held off.
func (l *handshakeLimiter) release(key string, how outcome) {
	now := l.clock()
	l.mu.Lock()
	defer l.mu.Unlock()
	s := l.byIP[key]
	if s == nil {
		return
	}
	s.open--
	if how == outcomeOK {
		return
	}
	if now.Sub(s.windowStart) > l.failWindow {
		s.fails, s.offline, s.windowStart = 0, 0, now
	}
	if s.fails == 0 && s.offline == 0 {
		s.windowStart = now
	}
	if how == outcomeFailed {
		s.fails++
	} else {
		s.offline++
	}
	if s.fails >= l.failLimit || s.offline >= l.offlineLimit {
		s.blockedUntil = now.Add(l.blockFor)
		s.fails, s.offline = 0, 0
	}
}

// maxSources caps how many sources the limiter tracks: past it, a new source evicts an idle one.
const maxSources = 65536

// prune drops the sources with nothing open, no live block and no recent failure, so the map stays small. It scans
// only once per thousand connections, however large the map is.
func (l *handshakeLimiter) prune(now time.Time) {
	l.opsN++
	if l.opsN < 1000 {
		return
	}
	l.opsN = 0
	for k, s := range l.byIP {
		if s.open == 0 && !now.Before(s.blockedUntil) && now.Sub(s.windowStart) > l.failWindow {
			delete(l.byIP, k)
		}
	}
}

// evictIdle makes room for one more source by dropping an arbitrary one with nothing open and no live block (a map
// walk starts anywhere, so this is cheap). It reports whether it found one.
func (l *handshakeLimiter) evictIdle(now time.Time) bool {
	for k, s := range l.byIP {
		if s.open == 0 && !now.Before(s.blockedUntil) {
			delete(l.byIP, k)
			return true
		}
	}
	return false
}

// windowLimiter allows limit actions per key in each window (open mode's registrations per source). A window starts
// at the key's first action and does not slide: one burst per window, which is what a reconnect loop hits.
type windowLimiter struct {
	limit  int
	window time.Duration
	clock  func() time.Time

	mu   sync.Mutex
	seen map[string]*windowState
}

type windowState struct {
	start time.Time
	n     int
}

func newWindowLimiter(limit int, window time.Duration, clock func() time.Time) *windowLimiter {
	return &windowLimiter{limit: limit, window: window, clock: clock, seen: map[string]*windowState{}}
}

// allow reports whether key may start one more action now, and counts it when it may.
func (l *windowLimiter) allow(key string) bool {
	if l.limit <= 0 {
		return true
	}
	now := l.clock()
	l.mu.Lock()
	defer l.mu.Unlock()
	s := l.seen[key]
	if s == nil || now.Sub(s.start) >= l.window {
		if s == nil && len(l.seen) >= maxSources && !l.evict(now) {
			return false
		}
		s = &windowState{start: now}
		l.seen[key] = s
	}
	if s.n >= l.limit {
		return false
	}
	s.n++
	return true
}

// evict drops one key whose window is over, to make room for a new one. It reports whether it found one.
func (l *windowLimiter) evict(now time.Time) bool {
	for k, s := range l.seen {
		if now.Sub(s.start) >= l.window {
			delete(l.seen, k)
			return true
		}
	}
	return false
}

// tokenBucket is a byte budget refilled at rate bytes per second, with a burst. One host's streams share one, so the
// cap is on the host, not on a stream: a host with three tunnels gets a third of the rate each on average, and a
// stream that is over budget waits (TCP backpressure) rather than being cut.
type tokenBucket struct {
	rate  float64
	burst float64
	clock func() time.Time

	mu     sync.Mutex
	tokens float64
	last   time.Time
}

func newTokenBucket(rate, burst int64, clock func() time.Time) *tokenBucket {
	return &tokenBucket{rate: float64(rate), burst: float64(burst), clock: clock, tokens: float64(burst)}
}

// reserve takes n bytes from the bucket and returns how long the caller must wait before sending them.
func (b *tokenBucket) reserve(n int) time.Duration {
	if b.rate <= 0 || n <= 0 {
		return 0
	}
	now := b.clock()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.last.IsZero() {
		b.last = now
	} else if now.After(b.last) {
		b.tokens = math.Min(b.burst, b.tokens+now.Sub(b.last).Seconds()*b.rate)
		b.last = now
	}
	base := now
	if b.last.After(base) {
		base = b.last // a wait already queued ahead of this call
	}
	b.tokens -= float64(n)
	if b.tokens >= 0 {
		return 0
	}
	wait := time.Duration(-b.tokens / b.rate * float64(time.Second))
	b.tokens = 0
	// The debt is carried by moving the refill origin past the wait, so callers arriving meanwhile queue behind it.
	b.last = base.Add(wait)
	return wait
}
