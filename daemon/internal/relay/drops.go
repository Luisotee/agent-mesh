package relay

import (
	"encoding/base64"
	"net"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	relayv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/relay/v1"
)

// Pairing drops (docs/relay.md, "Pairing drops"): a daemon leaves a sealed pairing link here for a browser that
// holds its code; the browser reads it once with GET /v1/pair/{id}. Only a registered daemon writes, nobody but
// the browser with the code can open what it wrote, and nothing is kept past a read, five minutes, or a restart.

const (
	// DropMaxTTL is the longest the relay keeps a drop.
	DropMaxTTL = 5 * time.Minute
	// DropMaxBytes bounds one sealed drop.
	DropMaxBytes = 4096
	// dropsPerHost caps the drops one host has waiting.
	dropsPerHost = 8
	// dropsMax caps the drops of every host together. dropWaitersMax caps the browsers waiting on one, and
	// dropWaitersPerSource those of one source (an IPv4 address or IPv6 /64): a browser waits on one code, so a
	// few sources can't fill the relay's waits and stop every other browser's sign-in. A waiter is a small struct
	// and a goroutine.
	dropsMax             = 10000
	dropWaitersMax       = 100000
	dropWaitersPerSource = 4
	// DropMaxWait is the longest a GET /v1/pair/{id} waits for its drop.
	DropMaxWait = 25 * time.Second
)

type drop struct {
	hostID  string
	sealed  []byte
	expires time.Time
}

type dropWait struct {
	ch    chan struct{}
	count int
}

type dropStore struct {
	mu      sync.Mutex
	drops   map[string]*drop
	perHost map[string]int
	waits   map[string]*dropWait
	waiters int
	// bySource counts the waiters of each source key.
	bySource map[string]int
}

func newDropStore() *dropStore {
	return &dropStore{drops: map[string]*drop{}, perHost: map[string]int{}, waits: map[string]*dropWait{}, bySource: map[string]int{}}
}

// validDropID reports whether id is the base64url of 16 bytes, the form pairing.DropID gives.
func validDropID(id string) bool {
	if len(id) != 22 {
		return false
	}
	b, err := base64.RawURLEncoding.DecodeString(id)
	return err == nil && len(b) == 16
}

func (d *dropStore) sweepLocked(now time.Time) {
	for id, dr := range d.drops {
		if now.After(dr.expires) {
			d.removeLocked(id, dr)
		}
	}
}

func (d *dropStore) removeLocked(id string, dr *drop) {
	delete(d.drops, id)
	if d.perHost[dr.hostID]--; d.perHost[dr.hostID] <= 0 {
		delete(d.perHost, dr.hostID)
	}
}

// sweep forgets the drops past their TTL.
func (d *dropStore) sweep(now time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.sweepLocked(now)
}

// sweepDrops forgets expired drops every 30 s, so a sealed link nobody read is gone soon after its TTL even when no
// other drop comes to trigger the sweep in put.
func (s *Server) sweepDrops() {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-s.stopping:
			return
		case <-t.C:
			s.drops.sweep(s.now())
		}
	}
}

// put keeps a host's drop. It returns why it refuses, or "".
func (d *dropStore) put(hostID string, f *relayv1.PairingDrop, now time.Time) string {
	id := f.GetId()
	if !validDropID(id) {
		return "bad drop id"
	}
	if n := len(f.GetSealed()); n == 0 || n > DropMaxBytes {
		return "a drop holds 1 to " + strconv.Itoa(DropMaxBytes) + " bytes"
	}
	ttl := time.Duration(f.GetTtlSeconds()) * time.Second
	if ttl <= 0 || ttl > DropMaxTTL {
		ttl = DropMaxTTL
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.sweepLocked(now)
	if _, ok := d.drops[id]; ok {
		return "a drop with this id is already waiting"
	}
	if d.perHost[hostID] >= dropsPerHost {
		return "too many drops waiting for this host"
	}
	if len(d.drops) >= dropsMax {
		return "the relay holds too many drops: retry later"
	}
	d.drops[id] = &drop{hostID: hostID, sealed: append([]byte(nil), f.GetSealed()...), expires: now.Add(ttl)}
	d.perHost[hostID]++
	if w := d.waits[id]; w != nil {
		close(w.ch)
		delete(d.waits, id)
	}
	return ""
}

// take hands out a drop and forgets it.
func (d *dropStore) take(id string, now time.Time) ([]byte, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	dr := d.drops[id]
	if dr == nil {
		return nil, false
	}
	d.removeLocked(id, dr)
	if now.After(dr.expires) {
		return nil, false
	}
	return dr.sealed, true
}

// wait returns a channel closed when a drop for id arrives, and its release; ok is false at the waiters' cap,
// the relay's or that of source (the caller's httpSourceKey).
func (d *dropStore) wait(id, source string) (<-chan struct{}, func(), bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.waiters >= dropWaitersMax || d.bySource[source] >= dropWaitersPerSource {
		return nil, nil, false
	}
	w := d.waits[id]
	if w == nil {
		w = &dropWait{ch: make(chan struct{})}
		d.waits[id] = w
	}
	w.count++
	d.waiters++
	d.bySource[source]++
	release := func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		d.waiters--
		if d.bySource[source]--; d.bySource[source] <= 0 {
			delete(d.bySource, source)
		}
		if w.count--; w.count == 0 && d.waits[id] == w {
			delete(d.waits, id)
		}
	}
	return w.ch, release, true
}

// webOriginAllowed reports whether a browser page at origin may use the relay's browser endpoints: one served
// from the relay's own host, or one that ServerConfig.WebOrigins names (a host pattern such as
// `web.example.com` or `*.example.com`, or a full origin `https://web.example.com`). A host pattern admits https
// pages only, and plain http only on a loopback host, so a page anyone on the path can rewrite isn't admitted by
// the short form; a full origin pattern says its scheme itself.
func webOriginAllowed(origin, reqHost string, patterns []string) bool {
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	if strings.EqualFold(u.Host, reqHost) {
		return true
	}
	for _, p := range patterns {
		p = strings.ToLower(strings.TrimSpace(p))
		target := strings.ToLower(u.Host)
		if strings.Contains(p, "://") {
			target = strings.ToLower(u.Scheme + "://" + u.Host)
		} else if !strings.EqualFold(u.Scheme, "https") && !(strings.EqualFold(u.Scheme, "http") && loopbackHost(u.Hostname())) {
			continue
		}
		if ok, _ := path.Match(p, target); ok {
			return true
		}
	}
	return false
}

// corsBrowser answers a browser's cross-origin request: an allowed origin is named back (no credentials: the
// relay sets and reads no cookie), any other is refused. A request with no Origin (not a browser) passes.
func (s *Server) corsBrowser(w http.ResponseWriter, r *http.Request) bool {
	origin := r.Header.Get("Origin")
	w.Header().Add("Vary", "Origin")
	if origin == "" {
		return true
	}
	if !webOriginAllowed(origin, r.Host, s.cfg.WebOrigins) {
		http.Error(w, "this page's origin may not use the relay (mesh-relay --web-origin)", http.StatusForbidden)
		return false
	}
	w.Header().Set("Access-Control-Allow-Origin", origin)
	return true
}

// servePairDrop is GET /v1/pair/{id}: the sealed drop (200, read once), or 204 when none came within ?wait=
// seconds (at most 25). A miss is not a failure: a browser showing its own code waits here until a phone approves.
func (s *Server) servePairDrop(w http.ResponseWriter, r *http.Request) {
	if !s.corsBrowser(w, r) {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	id := r.PathValue("id")
	if !validDropID(id) {
		http.Error(w, "bad drop id", http.StatusBadRequest)
		return
	}
	key := httpSourceKey(r, s.cfg.TrustedProxies)
	if !s.admitHTTP(w, r, key) {
		return
	}
	defer s.limits.release(key, outcomeOK)
	wait := time.Duration(0)
	if v := r.URL.Query().Get("wait"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			wait = min(time.Duration(n)*time.Second, DropMaxWait)
		}
	}
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	for {
		if sealed, ok := s.drops.take(id, s.now()); ok {
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write(sealed)
			return
		}
		if wait == 0 {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		ch, release, ok := s.drops.wait(id, key)
		if !ok {
			w.Header().Set("Retry-After", "5")
			http.Error(w, "too many browsers waiting", http.StatusTooManyRequests)
			return
		}
		// A drop that came between take and wait closed no channel of ours: look once more before waiting.
		if sealed, ok := s.drops.take(id, s.now()); ok {
			release()
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write(sealed)
			return
		}
		select {
		case <-ch:
			release()
			continue
		case <-deadline.C:
			release()
			w.WriteHeader(http.StatusNoContent)
			return
		case <-r.Context().Done():
			release()
			return
		case <-s.stopping:
			release()
			w.WriteHeader(http.StatusNoContent)
			return
		}
	}
}

// loopbackHost reports whether host (no port) is localhost or a loopback address.
func loopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
