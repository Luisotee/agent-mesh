// Package wire is what a relay client needs of the relay's protocol (docs/relay.md, "MESH2"): the answer to the
// relay's challenge and the meaning of its refusals. It imports nothing of the daemon's own, so it also builds for
// the browser's WebAssembly client (cmd/mesh-web).
package wire

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
)

var (
	// ErrAuth means the relay rejected the client relay token.
	ErrAuth = errors.New("relay rejected client token")
	// ErrOffline means the target daemon is not connected to the relay.
	ErrOffline = errors.New("daemon offline on relay")
	// ErrRelayTooOld means the relay does not speak MESH2: it is older than this client, so update mesh-relay first.
	ErrRelayTooOld = errors.New("the relay is older than this client (it does not speak MESH2): update mesh-relay")
	// ErrTimeout means the daemon did not dial back in time.
	ErrTimeout = errors.New("relay dial-back timed out")
	// ErrBusy means the relay holds this source off for now (too many failures or connections from it), or the host
	// has too many streams waiting: retry later.
	ErrBusy = errors.New("relay busy")
)

// TokenHash is the SHA-256 of a client relay token, the form the relay keeps it in.
func TokenHash(token string) [sha256.Size]byte { return sha256.Sum256([]byte(token)) }

// PreambleMACKey is what the relay holds of a client token for the MESH2 handshake: the SHA-256 of the token, the
// same hash it already keeps (ClientToken.sha256). A client derives it from its token; the relay never needs the token.
func PreambleMACKey(token string) [sha256.Size]byte { return TokenHash(token) }

// PreambleMAC answers the relay's challenge in the MESH2 handshake (docs/relay.md, "MESH2"): an HMAC-SHA256, keyed
// by the token's hash, over a fixed label, the host id and the relay's nonce. The token itself never crosses the wire.
func PreambleMAC(token, hostID string, nonce []byte) string {
	k := PreambleMACKey(token)
	return MACWithKey(k[:], hostID, nonce)
}

// MACWithKey is PreambleMAC for one who holds only the token's hash (the relay).
func MACWithKey(key []byte, hostID string, nonce []byte) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("agentmesh-relay-v2\x00" + hostID + "\x00"))
	mac.Write(nonce)
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// ParseError turns a relay's refusal line ("ERR <code> <message>") into one of the errors above.
func ParseError(line string) error {
	rest, ok := strings.CutPrefix(line, "ERR ")
	if !ok {
		return fmt.Errorf("unexpected relay response %q", line)
	}
	code, msg, _ := strings.Cut(rest, " ")
	if code == "bad_request" && strings.Contains(msg, "expected MESH1") {
		return ErrRelayTooOld
	}
	switch code {
	case "auth":
		return fmt.Errorf("%w: %s", ErrAuth, msg)
	case "offline":
		return fmt.Errorf("%w: %s", ErrOffline, msg)
	case "timeout":
		return fmt.Errorf("%w: %s", ErrTimeout, msg)
	case "busy":
		return fmt.Errorf("%w: %s", ErrBusy, msg)
	default:
		return fmt.Errorf("relay %s: %s", code, msg)
	}
}
