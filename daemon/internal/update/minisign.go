package update

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/crypto/blake2b"
)

// PublicKey is a minisign public key: the algorithm byte pair, an 8-byte key id and the Ed25519 key.
type PublicKey struct {
	KeyID [8]byte
	Key   ed25519.PublicKey
}

// ParsePublicKey reads a minisign public key file (its second line is the key).
func ParsePublicKey(text string) (PublicKey, error) {
	var pk PublicKey
	lines := splitLines(text)
	if len(lines) < 2 {
		return pk, errors.New("not a minisign public key file")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(lines[1]))
	if err != nil {
		return pk, fmt.Errorf("minisign public key: %w", err)
	}
	if len(raw) != 42 || string(raw[:2]) != "Ed" {
		return pk, errors.New("minisign public key: not an Ed25519 key")
	}
	copy(pk.KeyID[:], raw[2:10])
	pk.Key = ed25519.PublicKey(append([]byte{}, raw[10:]...))
	return pk, nil
}

// VerifyMinisign checks content against a minisign signature file. A key id that is not the pinned key's says the
// file was signed by another key, so the caller can name the cause instead of "bad signature".
func VerifyMinisign(pk PublicKey, content []byte, sigText string) error {
	lines := splitLines(sigText)
	if len(lines) < 4 {
		return errors.New("minisign signature: the file is incomplete")
	}
	sigRaw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(lines[1]))
	if err != nil {
		return fmt.Errorf("minisign signature: %w", err)
	}
	if len(sigRaw) != 74 {
		return errors.New("minisign signature: not a 74-byte signature packet")
	}
	alg := string(sigRaw[:2])
	if !bytes.Equal(sigRaw[2:10], pk.KeyID[:]) {
		return fmt.Errorf("signed by another key (%x), not the pinned one (%x)", sigRaw[2:10], pk.KeyID[:])
	}
	sig := sigRaw[10:]
	var payload []byte
	switch alg {
	case "ED": // prehashed: Ed25519 over BLAKE2b-512(content)
		sum := blake2b.Sum512(content)
		payload = sum[:]
	case "Ed": // legacy: Ed25519 over the content itself
		payload = content
	default:
		return fmt.Errorf("minisign signature: unknown algorithm %q", alg)
	}
	if !ed25519.Verify(pk.Key, payload, sig) {
		return errors.New("minisign signature: it does not match the file")
	}
	trusted := strings.TrimPrefix(lines[2], "trusted comment: ")
	if trusted == lines[2] {
		return errors.New("minisign signature: no trusted comment")
	}
	global, err := base64.StdEncoding.DecodeString(strings.TrimSpace(lines[3]))
	if err != nil {
		return fmt.Errorf("minisign global signature: %w", err)
	}
	if len(global) != 64 {
		return errors.New("minisign global signature: not 64 bytes")
	}
	msg := append(append([]byte{}, sig...), []byte(trusted)...)
	if !ed25519.Verify(pk.Key, msg, global) {
		return errors.New("minisign signature: the trusted comment does not match")
	}
	return nil
}

func splitLines(text string) []string {
	return strings.Split(strings.ReplaceAll(strings.TrimSpace(text), "\r\n", "\n"), "\n")
}
