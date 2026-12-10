// Package webpush sends a WebPush message (RFC 8030) encrypted for one subscription (RFC 8291, `aes128gcm`
// content coding of RFC 8188): what a UnifiedPush endpoint (ntfy, or any distributor) takes. Only the standard
// library's crypto is used; RFC 8291's own test vector pins it. VAPID (RFC 8292) is for a browser's push service only
// (vapid.go): ntfy doesn't require it and reads an Authorization header as its own login, so a UnifiedPush endpoint is
// sent none. A push not encrypted with the device's keys fails to decrypt on the phone, which drops it.
package webpush

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	// recordSize is the one record's size: the whole message is a single record.
	recordSize = 4096
	// MaxPlaintext is the largest payload Encrypt takes: one record (minus the delimiter and the GCM tag), well
	// under ntfy's 4,096-byte message limit with the 86-byte header.
	MaxPlaintext = 3000
	// MaxEndpoint is the longest endpoint URL accepted.
	MaxEndpoint = 2048
)

// DecodeKey decodes base64url (with or without padding), and standard base64 too, which some clients send.
func DecodeKey(s string) ([]byte, error) {
	s = strings.TrimRight(strings.TrimSpace(s), "=")
	if b, err := base64.RawURLEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	return base64.RawStdEncoding.DecodeString(s)
}

// ParseKeys checks a subscription's keys: p256dh an uncompressed P-256 point, auth 16 bytes.
func ParseKeys(p256dh, auth string) (pub, secret []byte, err error) {
	pub, err = DecodeKey(p256dh)
	if err != nil {
		return nil, nil, fmt.Errorf("p256dh is not base64url: %w", err)
	}
	if _, err := ecdh.P256().NewPublicKey(pub); err != nil || len(pub) != 65 {
		return nil, nil, errors.New("p256dh is not an uncompressed P-256 public key")
	}
	secret, err = DecodeKey(auth)
	if err != nil {
		return nil, nil, fmt.Errorf("auth is not base64url: %w", err)
	}
	if len(secret) != 16 {
		return nil, nil, fmt.Errorf("auth is %d bytes, not 16", len(secret))
	}
	return pub, secret, nil
}

// ValidEndpoint checks an endpoint URL: `https://`, or `http://` to a loopback host only (tests, a ntfy on the
// same machine), with no user info, at most MaxEndpoint bytes. meshd POSTs ciphertext there and nothing else.
func ValidEndpoint(raw string) (*url.URL, error) {
	if len(raw) > MaxEndpoint {
		return nil, fmt.Errorf("endpoint is longer than %d bytes", MaxEndpoint)
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("endpoint is not a URL: %w", err)
	}
	if u.Hostname() == "" || u.User != nil || u.Opaque != "" {
		return nil, errors.New("endpoint must be an absolute http(s) URL with a host and no user info")
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !loopback(u.Hostname()) {
			return nil, errors.New("endpoint must be https (plain http only to a loopback host)")
		}
	default:
		return nil, errors.New("endpoint must be https")
	}
	return u, nil
}

func loopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// Encrypt encrypts plaintext for a subscription (its p256dh public key and auth secret), as one aes128gcm record.
func Encrypt(plaintext, uaPublic, authSecret []byte) ([]byte, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	as, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	return encrypt(plaintext, uaPublic, authSecret, salt, as)
}

func encrypt(plaintext, uaPublic, authSecret, salt []byte, as *ecdh.PrivateKey) ([]byte, error) {
	if len(plaintext) > MaxPlaintext {
		return nil, fmt.Errorf("payload is %d bytes, more than %d", len(plaintext), MaxPlaintext)
	}
	ua, err := ecdh.P256().NewPublicKey(uaPublic)
	if err != nil {
		return nil, fmt.Errorf("p256dh: %w", err)
	}
	asPublic := as.PublicKey().Bytes()
	cek, nonce, err := keys(as, ua, uaPublic, asPublic, authSecret, salt)
	if err != nil {
		return nil, err
	}
	gcm, err := newGCM(cek)
	if err != nil {
		return nil, err
	}
	// The last (and only) record ends with the 0x02 delimiter; no padding.
	record := append(append([]byte{}, plaintext...), 2)
	var b bytes.Buffer
	b.Write(salt)
	_ = binary.Write(&b, binary.BigEndian, uint32(recordSize))
	b.WriteByte(byte(len(asPublic)))
	b.Write(asPublic)
	b.Write(gcm.Seal(nil, nonce, record, nil))
	return b.Bytes(), nil
}

// keys derives the content encryption key and nonce (RFC 8291 section 3.4, RFC 8188 section 2.2). priv is the
// local key of the ECDH (the sender's ephemeral key, or the device's own when decrypting), peer the other side.
func keys(priv *ecdh.PrivateKey, peer *ecdh.PublicKey, uaPublic, asPublic, authSecret, salt []byte) (cek, nonce []byte, err error) {
	shared, err := priv.ECDH(peer)
	if err != nil {
		return nil, nil, err
	}
	prkKey, err := hkdf.Extract(sha256.New, shared, authSecret)
	if err != nil {
		return nil, nil, err
	}
	keyInfo := "WebPush: info\x00" + string(uaPublic) + string(asPublic)
	ikm, err := hkdf.Expand(sha256.New, prkKey, keyInfo, 32)
	if err != nil {
		return nil, nil, err
	}
	prk, err := hkdf.Extract(sha256.New, ikm, salt)
	if err != nil {
		return nil, nil, err
	}
	if cek, err = hkdf.Expand(sha256.New, prk, "Content-Encoding: aes128gcm\x00", 16); err != nil {
		return nil, nil, err
	}
	nonce, err = hkdf.Expand(sha256.New, prk, "Content-Encoding: nonce\x00", 12)
	return cek, nonce, err
}

func newGCM(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// Decrypt reverses Encrypt with the device's private key and auth secret: what a phone does. meshd itself never
// decrypts; tests and fake push services do.
func Decrypt(body []byte, ua *ecdh.PrivateKey, authSecret []byte) ([]byte, error) {
	if len(body) < 21 {
		return nil, errors.New("too short for an aes128gcm header")
	}
	salt, idLen := body[:16], int(body[20])
	if len(body) < 21+idLen {
		return nil, errors.New("too short for its key id")
	}
	asPublic, ct := body[21:21+idLen], body[21+idLen:]
	as, err := ecdh.P256().NewPublicKey(asPublic)
	if err != nil {
		return nil, fmt.Errorf("key id: %w", err)
	}
	cek, nonce, err := keys(ua, as, ua.PublicKey().Bytes(), asPublic, authSecret, salt)
	if err != nil {
		return nil, err
	}
	gcm, err := newGCM(cek)
	if err != nil {
		return nil, err
	}
	pt, err := gcm.Open(nil, nonce, ct, nil)
	if err != nil {
		return nil, err
	}
	// Strip the padding and the delimiter of the last record.
	i := bytes.LastIndexByte(pt, 2)
	if i < 0 || len(bytes.Trim(pt[i+1:], "\x00")) != 0 {
		return nil, errors.New("no last-record delimiter")
	}
	return pt[:i], nil
}

// Outcome is what a push service's answer means for the sender.
type Outcome int

const (
	// Delivered: the push service took the message (2xx).
	Delivered Outcome = iota
	// Gone: the subscription no longer exists (404, 410): forget the endpoint.
	Gone
	// Rejected: this message will never be taken (other 4xx but 429): drop it, keep the endpoint.
	Rejected
	// Retry: try again later (429, 5xx, a network error), after RetryAfter when the service said.
	Retry
)

func (o Outcome) String() string {
	return [...]string{"delivered", "gone", "rejected", "retry"}[o]
}

// Result is one POST's outcome.
type Result struct {
	Outcome    Outcome
	Status     int
	RetryAfter time.Duration
	// Err says what went wrong: the status only, never the reply's body, since it reaches the device that named
	// the endpoint (meshd must not read some other service's reply back to a device).
	Err error
	// Detail is the start of the reply's body, for meshd's own log.
	Detail string
}

// Message is one push: the encrypted body and the RFC 8030 headers.
type Message struct {
	Body []byte
	// TTL is how long the push service keeps it for an offline device.
	TTL time.Duration
	// Urgency is "very-low", "low", "normal" or "high".
	Urgency string
	// Topic, when set, replaces a message with the same topic still waiting at the push service (at most 32
	// characters of the base64url alphabet).
	Topic string
	// Authorization is the VAPID header of a push to a browser's push service (`VAPID.Authorization`); empty for a
	// UnifiedPush endpoint, where ntfy reads that header as its own login.
	Authorization string
}

// NewClient is the HTTP client for pushes: a 15 s timeout, no redirects (a push goes only where the endpoint
// says) and no proxy. It refuses to connect to a loopback, private, link-local or unspecified address, checked on
// the address it dials (after DNS), unless allowPrivate (nil: never) says yes: a paired device names the endpoint,
// and meshd must not POST into the host's own network for it. A ntfy on the host or the LAN needs the setting.
func NewClient(allowPrivate func() bool) *http.Client {
	dialer := &net.Dialer{Timeout: 10 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
		if allowPrivate != nil && allowPrivate() {
			return nil
		}
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return err
		}
		ip, err := netip.ParseAddr(host)
		if err != nil {
			return err
		}
		if !Public(ip) {
			return fmt.Errorf("%w (%s)", ErrPrivate, ip)
		}
		return nil
	}}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	tr.DialContext = dialer.DialContext
	// Every push dials anew, so the address check (and the setting) applies to each: a kept connection opened while
	// the setting was on would outlive it. Pushes are few.
	tr.DisableKeepAlives = true
	return &http.Client{
		Timeout:   15 * time.Second,
		Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// ErrPrivate is a dial refused because the endpoint's address is not public.
var ErrPrivate = errors.New("the endpoint's address is not public (the setting push.allow_private_endpoints allows it)")

// Public reports whether ip is an address meshd may push to by default: not loopback, private, link-local,
// unspecified or multicast, nor a special-purpose range that is internal in practice (CGNAT, which Tailscale
// uses, among them), nor an IPv6 address that carries a private IPv4 one (NAT64, 6to4).
func Public(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsValid() || ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsUnspecified() || ip.IsMulticast() {
		return false
	}
	for _, p := range internal {
		if p.Contains(ip) {
			return false
		}
	}
	if ip.Is6() {
		b := ip.As16()
		switch {
		case nat64.Contains(ip):
			return Public(netip.AddrFrom4([4]byte(b[12:16])))
		case sixToFour.Contains(ip):
			return Public(netip.AddrFrom4([4]byte(b[2:6])))
		}
	}
	return true
}

var (
	internal = []netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/8"),
		netip.MustParsePrefix("100.64.0.0/10"), // CGNAT (Tailscale)
		netip.MustParsePrefix("192.0.0.0/24"),
		netip.MustParsePrefix("198.18.0.0/15"),
		netip.MustParsePrefix("240.0.0.0/4"), // reserved, and the broadcast address
		netip.MustParsePrefix("64:ff9b:1::/48"),
	}
	nat64     = netip.MustParsePrefix("64:ff9b::/96")
	sixToFour = netip.MustParsePrefix("2002::/16")
)

// failure is a POST that got no answer, said without the endpoint: its URL is a capability (whoever has it can push
// to the phone), and the error reaches the log, last_error and the device. A *url.Error holds the whole URL; what
// it wraps (a dial, TLS or timeout error) names the address at most.
func failure(endpoint string, err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	u, perr := url.Parse(endpoint)
	if perr != nil {
		return errors.New("push failed")
	}
	msg := err.Error()
	if p := u.EscapedPath(); strings.Contains(msg, endpoint) || (len(p) > 1 && strings.Contains(msg, p)) || (u.RawQuery != "" && strings.Contains(msg, u.RawQuery)) {
		return fmt.Errorf("push to %s: the request failed", u.Host)
	}
	return fmt.Errorf("push to %s: %w", u.Host, err)
}

// Post sends one message to an endpoint.
func Post(ctx context.Context, client *http.Client, endpoint string, m Message) Result {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(m.Body))
	if err != nil {
		// Its text quotes the URL.
		return Result{Outcome: Rejected, Err: errors.New("the endpoint is not a valid URL")}
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("Content-Encoding", "aes128gcm")
	req.Header.Set("TTL", strconv.Itoa(int(m.TTL/time.Second)))
	if m.Urgency != "" {
		req.Header.Set("Urgency", m.Urgency)
	}
	if m.Topic != "" {
		req.Header.Set("Topic", m.Topic)
	}
	if m.Authorization != "" {
		req.Header.Set("Authorization", m.Authorization)
	}
	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(err, ErrPrivate) {
			// It won't work until the setting changes: no retries, and the endpoint isn't counted as failing.
			return Result{Outcome: Rejected, Err: failure(endpoint, err)}
		}
		return Result{Outcome: Retry, Err: failure(endpoint, err)}
	}
	defer resp.Body.Close()
	snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
	r := Result{Status: resp.StatusCode}
	switch c := resp.StatusCode; {
	case c >= 200 && c < 300:
		r.Outcome = Delivered
		return r
	case c == http.StatusNotFound || c == http.StatusGone:
		r.Outcome = Gone
	case c == http.StatusTooManyRequests || c >= 500:
		r.Outcome = Retry
		r.RetryAfter = retryAfter(resp.Header.Get("Retry-After"), time.Now())
	default:
		r.Outcome = Rejected
	}
	r.Detail = strings.TrimSpace(string(snippet))
	r.Err = fmt.Errorf("push service answered %s", resp.Status)
	return r
}

// retryAfter reads a Retry-After header: seconds, or an HTTP date.
func retryAfter(v string, now time.Time) time.Duration {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0
	}
	if s, err := strconv.Atoi(v); err == nil && s > 0 {
		return time.Duration(s) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil && t.After(now) {
		return t.Sub(now)
	}
	return 0
}
