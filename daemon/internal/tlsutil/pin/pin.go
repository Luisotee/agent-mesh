// Package pin is the client half of tlsutil: a host's certificate fingerprint and a TLS config pinned to it. It
// imports nothing of the daemon's own, so it also builds for the browser's WebAssembly client (cmd/mesh-web).
package pin

import (
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

// ErrPinMismatch is returned when the peer's leaf certificate does not match the pinned SHA-256 fingerprint.
var ErrPinMismatch = errors.New("tls certificate fingerprint mismatch")

// FormatFingerprint returns the canonical "sha256:<64-lower-hex>" fingerprint of a DER-encoded certificate.
func FormatFingerprint(rawCert []byte) string {
	sum := sha256.Sum256(rawCert)
	return FormatFingerprintBytes(sum)
}

// FormatFingerprintBytes formats a 32-byte SHA-256 digest as "sha256:<64-lower-hex>".
func FormatFingerprintBytes(sum [32]byte) string {
	return "sha256:" + hex.EncodeToString(sum[:])
}

// ParseFingerprint parses "sha256:<64-hex>" (case-insensitive) or a bare 64-hex SHA-256 digest.
func ParseFingerprint(s string) ([32]byte, error) {
	var out [32]byte
	s = strings.TrimSpace(s)
	if rest, ok := strings.CutPrefix(strings.ToLower(s), "sha256:"); ok {
		s = rest
	}
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != 32 {
		return out, fmt.Errorf("invalid certificate fingerprint %q: want sha256:<64-hex>", s)
	}
	copy(out[:], b)
	return out, nil
}

// PinnedConfig returns a client tls.Config that verifies the server's leaf certificate matches the pinned
// SHA-256 fingerprint instead of relying on system CAs or hostname SANs.
func PinnedConfig(fingerprint string, nextProtos ...string) (*tls.Config, error) {
	want, err := ParseFingerprint(fingerprint)
	if err != nil {
		return nil, err
	}
	return &tls.Config{
		// Verification is performed exclusively by leaf certificate SHA-256 pinning below.
		InsecureSkipVerify: true, //nolint:gosec // G402: leaf-certificate SHA-256 pinning replaces CA verification (VerifyPeerCertificate below)
		MinVersion:         tls.VersionTLS12,
		NextProtos:         nextProtos,
		VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error { //nolint:gosec // G123: a client config with no ClientSessionCache never resumes a session, so the pin runs on every handshake
			if len(rawCerts) == 0 {
				return fmt.Errorf("%w: no peer certificate", ErrPinMismatch)
			}
			got := sha256.Sum256(rawCerts[0])
			if subtle.ConstantTimeCompare(got[:], want[:]) != 1 {
				return fmt.Errorf("%w: got %s, want %s", ErrPinMismatch, FormatFingerprint(rawCerts[0]), FormatFingerprintBytes(want))
			}
			return nil
		},
	}, nil
}
