package webpush

import (
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/asn1"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/url"
	"os"
	"time"

	"github.com/Luisotee/agent-mesh/daemon/internal/fsutil"
)

// VAPID (RFC 8292) is how a push service is told who sends: a browser's push service (Google's, Apple's, Mozilla's)
// takes a push for a subscription only from the application server whose public key the browser subscribed with
// (`applicationServerKey`), proved by an ES256 JWT in the `Authorization` header. The key is the host's own, made once.

// vapidSubject is the JWT's `sub`: where the push service can read about the sender. The project's public page, never
// the user's address.
const vapidSubject = "https://github.com/Luisotee/agent-mesh"

// vapidTTL is how long a token lives (the RFC allows at most 24 hours).
const vapidTTL = 12 * time.Hour

// VAPID is the host's application-server key pair.
type VAPID struct {
	key *ecdsa.PrivateKey
	pub string // the uncompressed public point, base64url
}

// LoadVAPID reads the key at path, made if there is none: the 32-byte private scalar, mode 0600, never logged, put in
// the store or sent anywhere.
func LoadVAPID(path string) (*VAPID, error) {
	raw, err := os.ReadFile(path)
	switch {
	case err == nil:
		if len(raw) != 32 {
			return nil, fmt.Errorf("%s is %d bytes, not 32", path, len(raw))
		}
	case errors.Is(err, os.ErrNotExist):
		k, err := ecdh.P256().GenerateKey(rand.Reader)
		if err != nil {
			return nil, err
		}
		raw = k.Bytes()
		if err := fsutil.WriteAtomic(path, raw, 0o600); err != nil {
			return nil, err
		}
	default:
		return nil, err
	}
	return newVAPID(raw)
}

func newVAPID(scalar []byte) (*VAPID, error) {
	k, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), scalar)
	if err != nil {
		return nil, fmt.Errorf("the VAPID key is not a P-256 key: %w", err)
	}
	ek, err := k.ECDH()
	if err != nil {
		return nil, err
	}
	return &VAPID{key: k, pub: base64.RawURLEncoding.EncodeToString(ek.PublicKey().Bytes())}, nil
}

// PublicKey is the key a browser subscribes with (`applicationServerKey`): the uncompressed point, base64url.
func (v *VAPID) PublicKey() string { return v.pub }

// Authorization is the `Authorization` header of a push to endpoint, valid for twelve hours from now: the `vapid`
// scheme of RFC 8292, a JWT naming the endpoint's origin as its audience.
func (v *VAPID) Authorization(endpoint string, now time.Time) (string, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", errors.New("the endpoint is not a URL")
	}
	head, _ := json.Marshal(map[string]string{"typ": "JWT", "alg": "ES256"})
	claims, _ := json.Marshal(map[string]any{"aud": u.Scheme + "://" + u.Host, "exp": now.Add(vapidTTL).Unix(), "sub": vapidSubject})
	enc := base64.RawURLEncoding
	signing := enc.EncodeToString(head) + "." + enc.EncodeToString(claims)
	digest := sha256.Sum256([]byte(signing))
	der, err := ecdsa.SignASN1(rand.Reader, v.key, digest[:])
	if err != nil {
		return "", err
	}
	// ES256 is r and s as two 32-byte big-endian numbers (RFC 7518 section 3.4), not DER.
	var rs struct{ R, S *big.Int }
	if _, err := asn1.Unmarshal(der, &rs); err != nil {
		return "", err
	}
	sig := make([]byte, 64)
	rs.R.FillBytes(sig[:32])
	rs.S.FillBytes(sig[32:])
	return "vapid t=" + signing + "." + enc.EncodeToString(sig) + ", k=" + v.pub, nil
}
