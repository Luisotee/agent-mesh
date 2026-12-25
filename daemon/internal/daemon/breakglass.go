package daemon

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"connectrpc.com/connect"
	"golang.org/x/crypto/ssh"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/fsutil"
	"github.com/Luisotee/agent-mesh/daemon/internal/remote"
	"github.com/Luisotee/agent-mesh/daemon/internal/say"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// A break-glass key is a way back in when the knowledge home or its relay is down. `mesh ssh` signs at the home, so
// an agent that stops the home's meshd or breaks its relay cuts the very connection it would need to undo it. A
// break-glass key is an ed25519 key of this host's own for one knowledge host: this daemon makes it and keeps it in
// its state dir (the hooks refuse an agent's read of it, as of every secret path), the home installs its public half
// in the host user's authorized_keys by logging in with the host's own key (SetBreakGlassKey), and this daemon logs in
// with it once to prove it works. When the home can't be reached, SSHPublicKey and SSHSign answer from it here; the
// private half never leaves this daemon, never reaches an agent, a log or a response.

const (
	breakGlassTag     = "agent-mesh-break-glass"
	breakGlassTimeout = 15 * time.Second
)

// breakGlassFile is one key as kept in the state dir.
type breakGlassFile struct {
	Host       string    `json:"host"`
	Address    string    `json:"address"`
	Port       int32     `json:"port,omitempty"`
	User       string    `json:"user"`
	HostKey    string    `json:"host_key"` // the host's key, authorized_keys form, as the home checked it
	PublicKey  string    `json:"public_key"`
	PrivateKey string    `json:"private_key"`     // OpenSSH PEM
	Kinds      []string  `json:"kinds,omitempty"` // the CLI kinds the host's own key is for, as the home said
	AddedAt    time.Time `json:"added_at"`
	CheckedAt  time.Time `json:"checked_at,omitzero"`
	OK         bool      `json:"ok"`
	Error      string    `json:"error,omitempty"`
}

func (f *breakGlassFile) info() *v1.BreakGlassInfo {
	out := &v1.BreakGlassInfo{Host: f.Host, Address: f.Address, Port: f.Port, User: f.User, AddedAt: tsOf(f.AddedAt),
		Ok: f.OK, Error: f.Error}
	if pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(f.PublicKey)); err == nil {
		out.Fingerprint = ssh.FingerprintSHA256(pub)
	}
	if !f.CheckedAt.IsZero() {
		out.CheckedAt = tsOf(f.CheckedAt)
	}
	return out
}

// breakGlassPath is the file of a host's key: named by a hash, since a host's name is the user's text.
func (d *Daemon) breakGlassPath(host string) string {
	sum := sha256.Sum256([]byte(host))
	return filepath.Join(d.paths.BreakGlass(), hex.EncodeToString(sum[:12])+".json")
}

func (d *Daemon) readBreakGlass(host string) (*breakGlassFile, error) {
	b, err := os.ReadFile(d.breakGlassPath(host))
	if err != nil {
		return nil, err
	}
	var f breakGlassFile
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("the break-glass key of %s can't be read: %v", host, err)
	}
	if f.Host != host {
		return nil, os.ErrNotExist
	}
	return &f, nil
}

func (d *Daemon) writeBreakGlass(f *breakGlassFile) error {
	if err := os.MkdirAll(d.paths.BreakGlass(), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(f, "", "  ") //nolint:gosec // G117: the key is written to the key file on purpose (mode 0600)
	if err != nil {
		return err
	}
	return fsutil.WriteAtomic(d.breakGlassPath(f.Host), append(b, '\n'), 0o600)
}

// breakGlassSigner opens a key's private half, for this file's own use.
func (f *breakGlassFile) signer() (ssh.Signer, ssh.PublicKey, error) {
	s, err := ssh.ParsePrivateKey([]byte(f.PrivateKey))
	if err != nil {
		return nil, nil, fmt.Errorf("the break-glass key of %s can't be read", f.Host)
	}
	pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(f.PublicKey))
	if err != nil || !bytes.Equal(pub.Marshal(), s.PublicKey().Marshal()) {
		return nil, nil, fmt.Errorf("the break-glass key of %s is damaged", f.Host)
	}
	return s, pub, nil
}

func (f *breakGlassFile) addr() string {
	port := int(f.Port)
	if port == 0 {
		port = 22
	}
	return net.JoinHostPort(f.Address, strconv.Itoa(port))
}

// knownHostLine is the host's key as a known_hosts line for the address `ssh` is given.
func (f *breakGlassFile) knownHostLine() (string, error) {
	key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(f.HostKey))
	if err != nil {
		return "", fmt.Errorf("the host key kept with the break-glass key of %s can't be read", f.Host)
	}
	return knownHostsLine(f.addr(), key), nil
}

// knownHostsLine is `<host> <key>` as OpenSSH writes it: the bare address on port 22, `[address]:port` otherwise.
func knownHostsLine(addr string, key ssh.PublicKey) string {
	host, port, _ := net.SplitHostPort(addr)
	name := host
	if port != "22" {
		name = "[" + host + "]:" + port
	}
	return name + " " + strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))
}

// breakGlassRun logs in to addr as user with signer, the host key pinned to hostKey, and runs command. It returns
// the command's stderr (short) with its error.
func breakGlassRun(ctx context.Context, addr, user string, signer ssh.Signer, hostKey ssh.HostKeyCallback, algos []string, command string) error {
	dctx, cancel := context.WithTimeout(ctx, breakGlassTimeout)
	defer cancel()
	nc, err := (&net.Dialer{}).DialContext(dctx, "tcp", addr)
	if err != nil {
		return err
	}
	stop := context.AfterFunc(dctx, func() { nc.Close() })
	defer stop()
	defer nc.Close()
	cfg := &ssh.ClientConfig{User: user, Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)}, HostKeyCallback: hostKey,
		HostKeyAlgorithms: algos, Timeout: breakGlassTimeout}
	cc, chans, reqs, err := ssh.NewClientConn(nc, addr, cfg)
	if err != nil {
		return err
	}
	client := ssh.NewClient(cc, chans, reqs)
	defer client.Close()
	sess, err := client.NewSession()
	if err != nil {
		return err
	}
	defer sess.Close()
	var stderr bytes.Buffer
	sess.Stderr = &stderr
	if err := sess.Run(command); err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return fmt.Errorf("%v: %s", err, cutLine(msg, 300))
		}
		return err
	}
	return nil
}

// hostKeyAlgos are the algorithms to negotiate for one known host key.
func hostKeyAlgos(key ssh.PublicKey) []string {
	if key.Type() == ssh.KeyAlgoRSA {
		return []string{ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256}
	}
	return []string{key.Type()}
}

// checkBreakGlass logs in with the key, straight from this host, and records the result in its file.
func (d *Daemon) checkBreakGlass(ctx context.Context, f *breakGlassFile) {
	err := func() error {
		signer, _, err := f.signer()
		if err != nil {
			return err
		}
		key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(f.HostKey))
		if err != nil {
			return fmt.Errorf("the host key kept with the break-glass key can't be read")
		}
		return breakGlassRun(ctx, f.addr(), f.User, signer, ssh.FixedHostKey(key), hostKeyAlgos(key), "true")
	}()
	f.CheckedAt, f.OK, f.Error = d.now(), err == nil, ""
	if err != nil {
		f.Error = cutLine(err.Error(), 300)
	}
}

// breakGlassCaller is the caller check of the break-glass calls: whoever may use the user's secrets, on this host.
func (d *Daemon) breakGlassCaller(ctx context.Context) (kcaller, error) {
	r := d.store.Read(ctx)
	who, err := d.knowledgeCaller(ctx, r, false)
	if err != nil {
		return who, err
	}
	if who.host {
		return who, denied("a break-glass key is made and used by the host that holds it, not over a host link")
	}
	if d.callerLease(ctx, r) != nil {
		return who, denied("a worker on a lease uses the knowledge home's keys, never this host's break-glass keys")
	}
	return who, nil
}

// AddBreakGlass makes a break-glass key for a knowledge host (see the top of this file). A key the host had from
// here is replaced, on the host too.
func (d *Daemon) AddBreakGlass(ctx context.Context, req *connect.Request[v1.AddBreakGlassRequest]) (*connect.Response[v1.AddBreakGlassResponse], error) {
	who, err := d.breakGlassCaller(ctx)
	if err != nil {
		return nil, err
	}
	// One add or remove at a time: the key the host holds and the file here must end up the same one.
	d.breakGlassOpMu.Lock()
	defer d.breakGlassOpMu.Unlock()
	host := strings.TrimSpace(req.Msg.Host)
	if host == "" {
		return nil, invalid("name the knowledge host (--host)")
	}
	r := d.store.Read(ctx)
	local, _, err := d.knowledgeHome(r)
	if err != nil {
		return nil, err
	}
	if local {
		return nil, failedPrecondition("this host is the home of the knowledge store: a break-glass key is for a host that reaches the store through the home, so that it still gets in when the home is down. Make it there")
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		return nil, err
	}
	block, err := ssh.MarshalPrivateKey(priv, breakGlassTag)
	if err != nil {
		return nil, err
	}
	pubLine := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub)))
	var got *v1.SetBreakGlassKeyResponse
	if _, err := d.withHome(ctx, r, func(ctx context.Context, c *remote.Client) error {
		resp, err := c.Mesh.SetBreakGlassKey(ctx, connect.NewRequest(&v1.SetBreakGlassKeyRequest{Host: host, PublicKey: pubLine,
			OnBehalfOf: who.name, Kind: who.kind}))
		if err != nil {
			return err
		}
		got = resp.Msg
		return nil
	}); err != nil {
		return nil, err
	}
	if got == nil || got.HostKey == "" {
		return nil, failedPrecondition("the home did not install the break-glass key (it named no host key): try again")
	}
	f := &breakGlassFile{Host: host, Address: got.Address, Port: got.Port, User: got.User, HostKey: got.HostKey,
		PublicKey: pubLine, PrivateKey: string(pem.EncodeToMemory(block)), Kinds: got.Kinds, AddedAt: d.now()}
	d.checkBreakGlass(ctx, f)
	d.breakGlassMu.Lock()
	err = d.writeBreakGlass(f)
	d.breakGlassMu.Unlock()
	if err != nil {
		return nil, err
	}
	d.log.Info("break-glass key added", "host", host, "by", who.name, "fingerprint", ssh.FingerprintSHA256(sshPub), "login_ok", f.OK)
	return connect.NewResponse(&v1.AddBreakGlassResponse{Key: f.info()}), nil
}

// ListBreakGlass lists this host's break-glass keys.
func (d *Daemon) ListBreakGlass(ctx context.Context, req *connect.Request[v1.ListBreakGlassRequest]) (*connect.Response[v1.ListBreakGlassResponse], error) {
	who, err := d.breakGlassCaller(ctx)
	if err != nil {
		return nil, err
	}
	out := &v1.ListBreakGlassResponse{}
	entries, err := os.ReadDir(d.paths.BreakGlass())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(d.paths.BreakGlass(), e.Name()))
		if err != nil {
			continue
		}
		var f breakGlassFile
		if json.Unmarshal(b, &f) != nil || f.Host == "" || !kindAllowed(f.Kinds, who.kind) {
			continue
		}
		out.Keys = append(out.Keys, f.info())
	}
	sort.Slice(out.Keys, func(i, j int) bool { return out.Keys[i].Host < out.Keys[j].Host })
	return connect.NewResponse(out), nil
}

// CheckBreakGlass logs in with a host's break-glass key now and records whether it worked.
func (d *Daemon) CheckBreakGlass(ctx context.Context, req *connect.Request[v1.CheckBreakGlassRequest]) (*connect.Response[v1.CheckBreakGlassResponse], error) {
	who, err := d.breakGlassCaller(ctx)
	if err != nil {
		return nil, err
	}
	host := strings.TrimSpace(req.Msg.Host)
	if host == "" {
		return nil, invalid("name the knowledge host (--host)")
	}
	f, err := d.readBreakGlass(host)
	if errors.Is(err, os.ErrNotExist) {
		// The home signs here: its own logins don't go through a relay, so it needs no key (and makes none).
		if local, _, herr := d.knowledgeHome(d.store.Read(ctx)); herr == nil && local {
			return connect.NewResponse(&v1.CheckBreakGlassResponse{Home: true}), nil
		}
		return nil, notFound("no break-glass key for %q on this host (`mesh break-glass add --host %s`)", host, host)
	}
	if err != nil {
		return nil, err
	}
	if !kindAllowed(f.Kinds, who.kind) {
		return nil, denied("the break-glass key of %s is not for this kind of agent", host)
	}
	d.checkBreakGlass(ctx, f)
	d.breakGlassMu.Lock()
	// Only the check's result is written over the file read above: a key replaced meanwhile is kept.
	if cur, err := d.readBreakGlass(host); err == nil && cur.PublicKey == f.PublicKey {
		err = d.writeBreakGlass(f)
		if err != nil {
			d.log.Warn("break-glass check not recorded", "host", host, "err", err)
		}
	}
	d.breakGlassMu.Unlock()
	return connect.NewResponse(&v1.CheckBreakGlassResponse{Key: f.info()}), nil
}

// RemoveBreakGlass takes a host's break-glass key out of the host's authorized_keys (through the home; when it can't
// be reached, with the key itself) and then deletes it here.
func (d *Daemon) RemoveBreakGlass(ctx context.Context, req *connect.Request[v1.RemoveBreakGlassRequest]) (*connect.Response[v1.RemoveBreakGlassResponse], error) {
	who, err := d.breakGlassCaller(ctx)
	if err != nil {
		return nil, err
	}
	d.breakGlassOpMu.Lock()
	defer d.breakGlassOpMu.Unlock()
	host := strings.TrimSpace(req.Msg.Host)
	f, err := d.readBreakGlass(host)
	if errors.Is(err, os.ErrNotExist) {
		return nil, notFound("no break-glass key for %q on this host", host)
	}
	if err != nil {
		return nil, err
	}
	r := d.store.Read(ctx)
	_, herr := d.withHome(ctx, r, func(ctx context.Context, c *remote.Client) error {
		_, err := c.Mesh.SetBreakGlassKey(ctx, connect.NewRequest(&v1.SetBreakGlassKeyRequest{Host: host, OnBehalfOf: who.name, Kind: who.kind}))
		return err
	})
	// The home's "no" stands; the key takes itself out only when the home can't be reached or no longer knows the host
	// or its ssh key (deleted there first), so a key is never left here with no way to remove it.
	if c := connect.CodeOf(herr); herr != nil && !isHomeUnreachable(herr) && c != connect.CodeNotFound && c != connect.CodeFailedPrecondition {
		return nil, herr
	}
	if herr != nil {
		// The key takes itself out: its own line, by its key.
		if !kindAllowed(f.Kinds, who.kind) {
			return nil, denied("the break-glass key of %s is not for this kind of agent", host)
		}
		signer, pub, err := f.signer()
		if err == nil {
			var key ssh.PublicKey
			if key, _, _, _, err = ssh.ParseAuthorizedKey([]byte(f.HostKey)); err == nil {
				b64 := strings.Fields(strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub))))[1]
				err = breakGlassRun(ctx, f.addr(), f.User, signer, ssh.FixedHostKey(key), hostKeyAlgos(key), authorizedKeysEdit("", regexp.QuoteMeta(b64)))
			}
		}
		if err != nil {
			return nil, failedPrecondition("the key could not be taken off %s, so it was kept here: through the home: %v; with the key itself: %v", host, herr, err)
		}
	}
	d.breakGlassMu.Lock()
	err = os.Remove(d.breakGlassPath(host))
	d.breakGlassMu.Unlock()
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	d.log.Info("break-glass key removed", "host", host, "by", who.name)
	return connect.NewResponse(&v1.RemoveBreakGlassResponse{}), nil
}

// authorizedKeysEdit is the shell line that rewrites the login user's authorized_keys without the lines matching
// drop (an extended regexp), then with add appended when it is not empty. The new file is 0600 and replaces the old
// one by a rename.
func authorizedKeysEdit(add, drop string) string {
	line := `umask 077; mkdir -p ~/.ssh && f=~/.ssh/authorized_keys && touch "$f" && t=$(mktemp "$f.XXXXXX") && ` +
		`{ grep -v -E ` + shQuote(drop) + ` "$f" > "$t"; [ $? -le 1 ]; }` // 1 is "no line left", 2 an error: never write a file grep failed to read
	if add != "" {
		line += ` && printf '%s\n' ` + shQuote(add) + ` >> "$t"`
	}
	// The new file replaces the old one in one rename, only once it is whole: a full disk leaves the old file as it
	// was, never a cut one that would lock the host's own key out too.
	return line + ` && chmod 600 "$t" && mv -f "$t" "$f"; rc=$?; rm -f "$t"; exit $rc`
}

// SetBreakGlassKey runs on the home for a paired host it marks owned: it logs in to the knowledge host with the host's
// own key (the host key checked against the home user's known_hosts, as `mesh ssh --sudo` does) and puts the caller's
// break-glass public key in the login user's authorized_keys, replacing the one it had, or with no key takes it out.
// The line is tagged with the caller's id, so each paired host has at most one.
func (d *Daemon) SetBreakGlassKey(ctx context.Context, req *connect.Request[v1.SetBreakGlassKeyRequest]) (*connect.Response[v1.SetBreakGlassKeyResponse], error) {
	m := req.Msg
	a := auth.ActorFrom(ctx)
	if a == nil || a.Class != v1.ActorClass_ACTOR_CLASS_HOST {
		return nil, denied("only a paired host sets its break-glass key")
	}
	r := d.store.Read(ctx)
	who, err := d.secretCaller(ctx, r, false, m.Kind, m.OnBehalfOf) // the home, and a host it marks owned
	if err != nil {
		return nil, err
	}
	if !breakGlassIDRE.MatchString(a.Id) {
		return nil, denied("unusable caller id %q", a.Id)
	}
	tag := breakGlassTag + " " + a.Id
	var add string
	if strings.TrimSpace(m.PublicKey) != "" {
		pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(m.PublicKey))
		if err != nil || pub.Type() != ssh.KeyAlgoED25519 {
			return nil, invalid("a break-glass key is an ed25519 public key in authorized_keys form")
		}
		// restrict: no forwarding of ports, agents or X11, and no ~/.ssh/rc; pty: an interactive login still works.
		add = "restrict,pty " + strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub))) + " " + tag
	}
	host := strings.TrimSpace(m.Host)
	h, keyInfo, err := d.sshKeyFor(r, who, host)
	if err != nil {
		return nil, err
	}
	// One authorized_keys edit at a time: two callers' read-and-replace must not drop each other's line.
	d.breakGlassSetMu.Lock()
	defer d.breakGlassSetMu.Unlock()
	known, algos, err := d.hostKeyCheck(h)
	if err != nil {
		return nil, err
	}
	var seen ssh.PublicKey
	check := func(hostname string, remote net.Addr, key ssh.PublicKey) error {
		if err := known(hostname, remote, key); err != nil {
			return err
		}
		seen = key
		return nil
	}
	_, keyVal, err := d.openSecret(r, keyInfo.Name)
	if err != nil {
		return nil, err
	}
	defer keyVal.wipe()
	raw, err := ssh.ParseRawPrivateKey(keyVal.expose())
	if err != nil {
		return nil, failedPrecondition("the stored ssh key %s can't be read", keyInfo.Name)
	}
	signer, err := ssh.NewSignerFromKey(raw)
	if err != nil {
		return nil, err
	}
	port := int(h.Port)
	if port == 0 {
		port = 22
	}
	addr := net.JoinHostPort(h.Address, strconv.Itoa(port))
	d.touchSecret(ctx, keyInfo.Name, who.name)
	if err := breakGlassRun(ctx, addr, h.User, signer, check, algos, authorizedKeysEdit(add, " "+regexp.QuoteMeta(tag)+"$")); err != nil {
		return nil, failedPrecondition("could not change %s's authorized_keys: %v", host, err)
	}
	out := &v1.SetBreakGlassKeyResponse{Address: h.Address, Port: h.Port, User: h.User, Kinds: keyInfo.Kinds}
	if seen != nil {
		out.HostKey = strings.TrimSpace(string(ssh.MarshalAuthorizedKey(seen)))
	}
	// The record lets the home take the line off when the host is revoked or un-owned, or this access changes.
	d.recordInstalled(host, a.Id, add != "", &breakGlassLines{Address: h.Address, Port: h.Port, User: h.User,
		HostKey: out.HostKey, Secret: keyInfo.Name, KeyFP: keyInfo.Fingerprint, Kinds: keyInfo.Kinds})
	if add != "" {
		d.log.Info("break-glass key installed", "host", host, "for", who.name)
	} else {
		d.log.Info("break-glass key taken off", "host", host, "for", who.name)
	}
	return connect.NewResponse(out), nil
}

// breakGlassIDRE is what an actor id may be to go into an authorized_keys comment and a regexp.
var breakGlassIDRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// breakGlassPublicKey answers SSHPublicKey from the host's break-glass key. The caller has found the home unreachable.
func (d *Daemon) breakGlassPublicKey(who kcaller, host string) (*v1.SSHPublicKeyResponse, error) {
	f, err := d.readBreakGlass(host)
	if err != nil {
		return nil, err
	}
	if !kindAllowed(f.Kinds, who.kind) {
		return nil, denied("the break-glass key of %s is not for this kind of agent", host)
	}
	_, pub, err := f.signer()
	if err != nil {
		return nil, err
	}
	known, err := f.knownHostLine()
	if err != nil {
		return nil, err
	}
	return &v1.SSHPublicKeyResponse{PublicKey: strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub))), Fingerprint: ssh.FingerprintSHA256(pub),
		Address: f.Address, Port: f.Port, User: f.User, KnownHost: known, BreakGlass: true}, nil
}

// breakGlassDownFor is how recently a finding that the home can't be reached still counts: an ssh login asks for the
// key and then for a signature, seconds apart.
const breakGlassDownFor = 2 * time.Minute

// breakGlassHomeDown is nil only when the knowledge home can't be reached right now: a break-glass key is used only
// then, never beside a home that answers (it would skip the home's record and its checks). A finding of the last two
// minutes stands, unless the home answered since; else it asks the home again.
func (d *Daemon) breakGlassHomeDown(ctx context.Context, r store.Reader, who kcaller, host string) error {
	d.breakGlassMu.Lock()
	at := d.breakGlassDownAt
	d.breakGlassMu.Unlock()
	d.kstate.mu.Lock()
	seen := d.kstate.lastSeen
	d.kstate.mu.Unlock()
	if !at.IsZero() && d.now().Sub(at) < breakGlassDownFor && !seen.After(at) {
		return nil
	}
	forwarded, err := d.withHome(ctx, r, func(ctx context.Context, c *remote.Client) error {
		_, err := c.Mesh.SSHPublicKey(ctx, connect.NewRequest(&v1.SSHPublicKeyRequest{Host: host, OnBehalfOf: who.name, Kind: who.kind}))
		return err
	})
	switch {
	case err != nil && isHomeUnreachable(err):
		d.markHomeDown()
		return nil
	case !forwarded && err == nil:
		return failedPrecondition("this host is the knowledge home: it has no break-glass key, `mesh ssh` signs here")
	case err != nil:
		return failedPrecondition("the knowledge home answers, so the break-glass key is not used (%s); `mesh break-glass check --host %s` tests it", errMessage(err), host)
	}
	return failedPrecondition("the knowledge home answers, so the break-glass key is not used: run it without --break-glass; `mesh break-glass check --host %s` tests the key", host)
}

func (d *Daemon) markHomeDown() {
	d.breakGlassMu.Lock()
	d.breakGlassDownAt = d.now()
	d.breakGlassMu.Unlock()
}

// breakGlassSign answers SSHSign with the host's break-glass key: one ssh login to its user, nothing else.
func (d *Daemon) breakGlassSign(ctx context.Context, r store.Reader, who kcaller, host string, m *v1.SSHSignRequest) (*v1.SSHSignResponse, error) {
	if err := d.breakGlassHomeDown(ctx, r, who, host); err != nil {
		return nil, err
	}
	f, err := d.readBreakGlass(host)
	if errors.Is(err, os.ErrNotExist) {
		return nil, notFound("no break-glass key for %q on this host", host)
	}
	if err != nil {
		return nil, err
	}
	if !kindAllowed(f.Kinds, who.kind) {
		return nil, denied("the break-glass key of %s is not for this kind of agent", host)
	}
	signer, pub, err := f.signer()
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(m.Key, pub.Marshal()) {
		return nil, denied("that is not the break-glass key of host %s", host)
	}
	if _, err := checkUserauthData(m.Data, f.User, pub); err != nil {
		return nil, err
	}
	sig, err := signer.Sign(rand.Reader, m.Data)
	if err != nil {
		return nil, err
	}
	d.log.Warn("break-glass key signed a login", "host", host, "by", who.name)
	d.breakGlassNotice(ctx, say.Say("Break-glass key used for {host}", host),
		say.Say("The knowledge home can't be reached, so {who} logged in to {host} with this host's break-glass key. Bring the home back.", who.name, host))
	return &v1.SSHSignResponse{Format: sig.Format, Blob: sig.Blob, Rest: sig.Rest}, nil
}
