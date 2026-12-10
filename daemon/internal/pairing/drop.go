package pairing

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// A browser signs in with a code instead of a link (docs/relay.md, "Pairing drops"): a host's daemon seals its
// ordinary pairing link with a key derived from the code and leaves it on its relay under an id derived from the same
// code; the browser, holding the code, derives the id, reads the drop and opens it. The relay sees the id and the
// sealed bytes only. Either side may make the code: the daemon (a phone shows it, the browser types or scans it) or
// the browser (it shows it, a phone scans or types it and approves).

// CodeLen is the length of a code without its dashes: 16 Crockford base32 characters, 80 bits.
const CodeLen = 16

// MaxSealed bounds a sealed drop: a pairing link is a few hundred bytes.
const MaxSealed = 4096

const crockford = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

var (
	// ErrBadCode means a code is not 16 Crockford base32 characters.
	ErrBadCode = errors.New("a sign-in code is 16 letters and digits (XXXX-XXXX-XXXX-XXXX)")
	// ErrOpen means a drop did not open with the code: another code's drop, or one changed on the way.
	ErrOpen = errors.New("the sign-in code does not open this drop")
)

// NewCode returns a fresh code, normalized (no dashes): 80 random bits.
func NewCode() string {
	var b [10]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read never fails (Go 1.24+)
	var out strings.Builder
	var acc uint64
	bits := 0
	for _, x := range b {
		acc = acc<<8 | uint64(x)
		bits += 8
		for bits >= 5 {
			bits -= 5
			out.WriteByte(crockford[(acc>>bits)&31])
		}
	}
	return out.String()
}

// NormalizeCode reads a code the way a person types it: case, spaces and dashes don't matter, and I/L read as 1
// and O as 0 (Crockford). It returns the 16 characters, or ErrBadCode.
func NormalizeCode(s string) (string, error) {
	var out strings.Builder
	for _, r := range strings.ToUpper(s) {
		switch r {
		case '-', ' ', '\t':
			continue
		case 'I', 'L':
			r = '1'
		case 'O':
			r = '0'
		}
		if r > 127 || !strings.ContainsRune(crockford, r) {
			return "", ErrBadCode
		}
		out.WriteRune(r)
	}
	if out.Len() != CodeLen {
		return "", ErrBadCode
	}
	return out.String(), nil
}

// FormatCode shows a normalized code in groups of four: XXXX-XXXX-XXXX-XXXX.
func FormatCode(code string) string {
	var parts []string
	for i := 0; i+4 <= len(code); i += 4 {
		parts = append(parts, code[i:i+4])
	}
	return strings.Join(parts, "-")
}

func derive(code, label string, n int) ([]byte, error) {
	return hkdf.Key(sha256.New, []byte(code), nil, label, n)
}

// DropID is the name a code's drop has on the relay: 16 bytes derived from the code, base64url. It tells nothing
// of the code.
func DropID(code string) (string, error) {
	code, err := NormalizeCode(code)
	if err != nil {
		return "", err
	}
	b, err := derive(code, "agentmesh-pair-drop-id-v1", 16)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func dropAEAD(code string) (cipher.AEAD, string, error) {
	code, err := NormalizeCode(code)
	if err != nil {
		return nil, "", err
	}
	id, err := DropID(code)
	if err != nil {
		return nil, "", err
	}
	key, err := derive(code, "agentmesh-pair-drop-key-v1", 32)
	if err != nil {
		return nil, "", err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, "", err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, "", err
	}
	return aead, id, nil
}

func dropAD(id string) []byte { return []byte("agentmesh-pair-drop-v1\x00" + id) }

// Seal seals a pairing link for the code: AES-256-GCM under a key derived from the code, a random nonce in front,
// the drop's id as associated data. It returns the drop's id and the sealed bytes.
func Seal(code, link string) (id string, sealed []byte, err error) {
	aead, id, err := dropAEAD(code)
	if err != nil {
		return "", nil, err
	}
	nonce := make([]byte, aead.NonceSize())
	_, _ = rand.Read(nonce)
	sealed = aead.Seal(nonce, nonce, []byte(link), dropAD(id))
	if len(sealed) > MaxSealed {
		return "", nil, fmt.Errorf("the pairing link is too long for a drop (%d bytes)", len(sealed))
	}
	return id, sealed, nil
}

// Open opens a drop sealed for the code and returns the pairing link in it.
func Open(code string, sealed []byte) (string, error) {
	aead, id, err := dropAEAD(code)
	if err != nil {
		return "", err
	}
	if len(sealed) < aead.NonceSize()+aead.Overhead() {
		return "", ErrOpen
	}
	plain, err := aead.Open(nil, sealed[:aead.NonceSize()], sealed[aead.NonceSize():], dropAD(id))
	if err != nil {
		return "", ErrOpen
	}
	return string(plain), nil
}

// BrowserURIScheme starts the link a browser shows for a phone to scan: agentmesh://browser?c=<code>&r=<relay URL>.
const BrowserURIScheme = "agentmesh://browser"

// EncodeBrowserURI is the link a browser shows (as a QR code) to be signed in by a phone.
func EncodeBrowserURI(code, relayURL string) string {
	q := url.Values{}
	q.Set("c", code)
	q.Set("r", relayURL)
	return BrowserURIScheme + "?" + q.Encode()
}

// ParseBrowserURI reads a browser's link (or a bare code, which names no relay).
func ParseBrowserURI(s string) (code, relayURL string, err error) {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, BrowserURIScheme) {
		code, err = NormalizeCode(s)
		return code, "", err
	}
	u, err := url.Parse(s)
	if err != nil {
		return "", "", fmt.Errorf("not a browser sign-in link: %w", err)
	}
	q := u.Query()
	code, err = NormalizeCode(q.Get("c"))
	if err != nil {
		return "", "", err
	}
	return code, strings.TrimSpace(q.Get("r")), nil
}

// WebSignInURL is the link a host shows for a browser on the hosted site: the code and the relay ride in the
// fragment, which a browser never sends to the site's server.
func WebSignInURL(publicURL, code, relayURL string) string {
	q := url.Values{}
	q.Set("pair", FormatCode(code))
	q.Set("r", relayURL)
	return strings.TrimRight(publicURL, "/") + "/#" + q.Encode()
}
