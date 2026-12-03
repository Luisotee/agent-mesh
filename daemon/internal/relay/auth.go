// Package relay implements the zero-trust TCP/WebSocket stream relay: daemons dial out and keep a control
// WebSocket; for each client connection the relay asks the daemon to dial back with a one-time ticket and
// splices the raw byte streams without terminating or inspecting inner TLS.
package relay

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"

	"github.com/Luisotee/agent-mesh/daemon/internal/ids"
)

// SecretPrefix identifies relay shared secrets and derived client relay tokens.
const SecretPrefix = "amr_"

// NewSecret returns a fresh 256-bit relay secret.
func NewSecret() string { return ids.Secret(SecretPrefix) }

// ClientToken derives a per-host client relay token from the daemon/relay shared secret. Paired apps present
// this token to the relay so they can connect only to that host without ever holding the daemon's secret.
func ClientToken(relaySecret, hostID string) string {
	mac := hmac.New(sha256.New, []byte(relaySecret))
	mac.Write([]byte("agentmesh-client-v1:" + hostID))
	return SecretPrefix + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// DeviceToken derives the relay token of one paired device from the relay secret. The daemon puts it in the
// device's pairing link and tells the relay its hash while the device may connect (ClientTokens), so the relay
// refuses a revoked device at the preamble, before it asks the daemon to dial back.
func DeviceToken(relaySecret, hostID, deviceID string) string {
	mac := hmac.New(sha256.New, []byte(relaySecret))
	mac.Write([]byte("agentmesh-device-v1:" + hostID + ":" + deviceID))
	return SecretPrefix + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// TokenHash is the SHA-256 of a client relay token, the form the relay keeps it in.
func TokenHash(token string) [sha256.Size]byte { return sha256.Sum256([]byte(token)) }

// ValidSecret reports whether got matches the relay secret in constant time.
func ValidSecret(want, got string) bool {
	if want == "" || got == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(want), []byte(got)) == 1
}

// ValidClientToken reports whether got is a valid client relay token for hostID.
func ValidClientToken(relaySecret, hostID, got string) bool {
	if relaySecret == "" || hostID == "" || got == "" {
		return false
	}
	want := ClientToken(relaySecret, hostID)
	return subtle.ConstantTimeCompare([]byte(want), []byte(got)) == 1
}

// PreambleMACKey is what the relay holds of a client token for the MESH2 handshake: the SHA-256 of the token, the
// same hash it already keeps (ClientToken.sha256). A client derives it from its token; the relay never needs the token.
func PreambleMACKey(token string) [sha256.Size]byte { return TokenHash(token) }

// PreambleMAC answers the relay's challenge in the MESH2 handshake (docs/relay.md, "MESH2"): an HMAC-SHA256, keyed
// by the token's hash, over a fixed label, the host id and the relay's nonce. The token itself never crosses the wire.
func PreambleMAC(token, hostID string, nonce []byte) string {
	k := PreambleMACKey(token)
	return preambleMAC(k[:], hostID, nonce)
}

func preambleMAC(key []byte, hostID string, nonce []byte) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("agentmesh-relay-v2\x00" + hostID + "\x00"))
	mac.Write(nonce)
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// validPreambleMAC reports whether got answers the challenge for the token whose hash is key, in constant time.
func validPreambleMAC(key [sha256.Size]byte, hostID string, nonce []byte, got string) bool {
	want := preambleMAC(key[:], hostID, nonce)
	return subtle.ConstantTimeCompare([]byte(want), []byte(got)) == 1
}
