package daemon

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

// A value never prints: every formatter, encoder and logger writes "[secret]".
func TestSecretValueNeverPrints(t *testing.T) {
	t.Parallel()
	v := secretValue{b: []byte("hunter2-hunter2")}
	b, err := json.Marshal(struct{ V secretValue }{v})
	if err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	slog.New(slog.NewTextHandler(&log, nil)).Info("x", "v", v, "p", &v)
	for name, got := range map[string]string{
		"%v": fmt.Sprintf("%v", v), "%+v": fmt.Sprintf("%+v", v), "%#v": fmt.Sprintf("%#v", v), "%s": fmt.Sprintf("%s", v),
		"%q": fmt.Sprintf("%q", v), "%x": fmt.Sprintf("%x", v), "%d": fmt.Sprintf("%d", v), "ptr": fmt.Sprintf("%v", &v),
		"json": string(b), "slog": log.String(), "struct": fmt.Sprintf("%+v", struct{ V secretValue }{v}),
	} {
		if strings.Contains(got, "hunter2") || strings.Contains(got, fmt.Sprintf("%x", "hunter2")) {
			t.Errorf("%s printed the value: %s", name, got)
		}
	}
}

// The redactor replaces the value and its encodings in what a program prints, even when a chunk boundary falls inside
// one, whatever the split.
func TestRedactorReplacesEncodingsAcrossChunks(t *testing.T) {
	t.Parallel()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	blk, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	pemKey := pem.EncodeToMemory(blk)
	token := []byte("Zx9-tOkEn-0123456789abcdef")
	pemLines := strings.Split(strings.TrimSpace(string(pemKey)), "\n")
	cases := map[string]struct {
		value []byte
		leak  []string // what the output must not contain
	}{
		"token": {token, []string{string(token), base64.StdEncoding.EncodeToString(token), hex.EncodeToString(token),
			strings.ToUpper(hex.EncodeToString(token)), base64.RawURLEncoding.EncodeToString(token)}},
		"pem": {pemKey, []string{string(pemKey), pemLines[1], pemLines[2], base64.StdEncoding.EncodeToString(pemKey)}},
	}
	for name, c := range cases {
		out := strings.Join(c.leak, " | ") + " | and a tail"
		for split := 0; split <= len(out); split++ {
			r := newRedactor("x", c.value)
			var got []byte
			got = append(got, r.write([]byte(out[:split]))...)
			got = append(got, r.write([]byte(out[split:]))...)
			got = append(got, r.flush()...)
			for _, l := range c.leak {
				if strings.Contains(string(got), l) {
					t.Fatalf("%s: split %d leaks %q in %q", name, split, l, got)
				}
			}
			if !strings.Contains(string(got), "[secret:x]") || !strings.HasSuffix(string(got), "and a tail") {
				t.Fatalf("%s: split %d: %q", name, split, got)
			}
		}
	}
	// A value in the JSON-escaped form (a PEM inside a JSON string) too.
	r := newRedactor("x", pemKey)
	esc, _ := json.Marshal(string(pemKey))
	got := string(r.write(esc)) + string(r.flush())
	if strings.Contains(got, "BEGIN OPENSSH PRIVATE KEY") && !strings.Contains(got, "[secret:x]") {
		t.Errorf("escaped PEM leaks: %q", got)
	}
	if strings.Contains(redactText("boom "+string(token), token, "x"), string(token)) {
		t.Error("redactText leaks")
	}
}

// userauthBlob is what an ssh client signs to log in (RFC 4252, section 7).
func userauthBlob(user, service, method string, pub ssh.PublicKey, algo string, trueFlag byte) []byte {
	var b []byte
	str := func(s []byte) { b = binary.BigEndian.AppendUint32(b, uint32(len(s))); b = append(b, s...) }
	str(bytes.Repeat([]byte{7}, 32))
	b = append(b, 50)
	str([]byte(user))
	str([]byte(service))
	str([]byte(method))
	b = append(b, trueFlag)
	str([]byte(algo))
	str(pub.Marshal())
	return b
}

// The ssh signer signs a login to the host's user with its key and nothing else: no git commit, no certificate, no
// other service, no other user, no other key, no trailing bytes.
func TestCheckUserauthDataSignsOnlyALoginForTheHostsUserAndKey(t *testing.T) {
	t.Parallel()
	pk, _, _ := ed25519.GenerateKey(rand.Reader)
	pub, _ := ssh.NewPublicKey(pk)
	ok := userauthBlob("ops", "ssh-connection", "publickey", pub, pub.Type(), 1)
	if algo, err := checkUserauthData(ok, "ops", pub); err != nil || algo != ssh.KeyAlgoED25519 {
		t.Fatalf("a login: %q, %v", algo, err)
	}
	other, _, _ := ed25519.GenerateKey(rand.Reader)
	otherPub, _ := ssh.NewPublicKey(other)
	bad := map[string][]byte{
		"another user":    userauthBlob("root", "ssh-connection", "publickey", pub, pub.Type(), 1),
		"another service": userauthBlob("ops", "ssh-userauth", "publickey", pub, pub.Type(), 1),
		"another method":  userauthBlob("ops", "ssh-connection", "password", pub, pub.Type(), 1),
		"a probe":         userauthBlob("ops", "ssh-connection", "publickey", pub, pub.Type(), 0),
		"another key":     userauthBlob("ops", "ssh-connection", "publickey", otherPub, otherPub.Type(), 1),
		"another algo":    userauthBlob("ops", "ssh-connection", "publickey", pub, "ssh-rsa", 1),
		"trailing bytes":  append(append([]byte{}, ok...), 0),
		"a git commit":    []byte("tree 4b825dc642cb6eb9a060e54bf8d69288fbee4904\nauthor x <x> 1 +0000\n"),
		"empty":           nil,
		"truncated":       ok[:len(ok)-3],
	}
	for name, data := range bad {
		if _, err := checkUserauthData(data, "ops", pub); err == nil {
			t.Errorf("%s: signed", name)
		}
	}
}

func TestEnvPolicyRefusesVariablesThatChangeWhatARunLoads(t *testing.T) {
	t.Parallel()
	for _, n := range []string{"PATH", "HOME", "LD_PRELOAD", "ld_library_path", "DYLD_INSERT_LIBRARIES", "BASH_ENV", "NODE_OPTIONS", "GIT_SSH_COMMAND", "SSH_AUTH_SOCK"} {
		if envAllowed(n) {
			t.Errorf("%s allowed", n)
		}
	}
	if !envAllowed("OCI_CLI_USER") {
		t.Error("OCI_CLI_USER refused")
	}
	if _, err := checkEnvLines([]string{"OCI_CLI_USER=ocid1.user.x", "LD_PRELOAD=/x"}); err == nil {
		t.Error("an env line setting LD_PRELOAD passed")
	}
}
