package relay

import (
	"net"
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
	windowStart  time.Time
	blockedUntil time.Time
}

func newHandshakeLimiter(cfg ServerConfig, clock func() time.Time) *handshakeLimiter {
	return &handshakeLimiter{
		maxOpenPerSource: cfg.MaxHandshakesPerSource,
		failLimit:        cfg.FailLimit,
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
	ip := net.ParseIP(host)
	if ip == nil {
		return host
	}
	if v4 := ip.To4(); v4 != nil {
		return v4.String()
	}
	return ip.Mask(net.CIDRMask(64, 128)).String()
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

// release ends a handshake admitted for key; failed counts it against the source's failures.
func (l *handshakeLimiter) release(key string, failed bool) {
	now := l.clock()
	l.mu.Lock()
	defer l.mu.Unlock()
	s := l.byIP[key]
	if s == nil {
		return
	}
	s.open--
	if !failed {
		return
	}
	if s.fails == 0 || now.Sub(s.windowStart) > l.failWindow {
		s.fails, s.windowStart = 0, now
	}
	s.fails++
	if s.fails >= l.failLimit {
		s.blockedUntil = now.Add(l.blockFor)
		s.fails = 0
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
