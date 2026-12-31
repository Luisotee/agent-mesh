package daemon

import (
	"context"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"connectrpc.com/connect"
	"golang.org/x/crypto/chacha20poly1305"
	"golang.org/x/crypto/ssh"
	"google.golang.org/protobuf/proto"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/notice"
	"github.com/Luisotee/agent-mesh/daemon/internal/remote"
	"github.com/Luisotee/agent-mesh/daemon/internal/say"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// The user's secrets: ssh keys, files and tokens that an agent may USE but never read. They live encrypted on the
// home host (the host `knowledge.home` names; empty: this host) and never leave it: a call from another host crosses
// the pinned host link and the home answers with a signature (`mesh ssh`, sshsecret.go) or a program's redacted
// output (`mesh secret run`, broker.go), never the value. No RPC returns a value to anyone; the one value on the wire
// is the one a caller sets.
//
// What this does and does not stop is in README.md ("Knowledge and secrets"): it keeps a value out of every
// transcript, rules file, note, setting, event and log, and out of the machines that are not the home; it does not
// stop a process of the same Unix user on the home host from reading `secrets.key` or a running child's environment.

const (
	secretMinLen    = 8
	secretMaxLen    = 64 << 10
	secretMaxCount  = 200
	secretMaxAllow  = 16
	secretMaxEnv    = 32
	secretMaxEnvLen = 1024
	// A sudo password is short (often under secretMinLen) and one line.
	sudoMaxLen = 1024
)

// secretValue holds a secret's bytes so that no formatter, JSON encoder or logger can print them: every one writes
// "[secret]". The value is read only through expose, which is what a search for it finds.
type secretValue struct{ b []byte }

func (secretValue) String() string               { return "[secret]" }
func (secretValue) GoString() string             { return "[secret]" }
func (secretValue) Format(f fmt.State, _ rune)   { _, _ = io.WriteString(f, "[secret]") }
func (secretValue) MarshalJSON() ([]byte, error) { return []byte(`"[secret]"`), nil }
func (secretValue) MarshalText() ([]byte, error) { return []byte("[secret]"), nil }
func (secretValue) LogValue() slog.Value         { return slog.StringValue("[secret]") }

// expose is the value, for the one place that uses it (the ssh signer, the broker's child).
func (s secretValue) expose() []byte { return s.b }

// wipe overwrites the bytes: a best effort, Go may have copied them.
func (s secretValue) wipe() {
	for i := range s.b {
		s.b[i] = 0
	}
}

// secretBox seals and opens values under the state dir's key.
type secretBox struct {
	aead cipher.AEAD
	id   string
}

// loadSecretBox reads `secrets.key`. With create it makes the key when there is none and no secret is stored; with
// secrets stored and no key it fails closed (a new key would never open them).
func (d *Daemon) loadSecretBox(r store.Reader, create bool) (*secretBox, error) {
	d.secretKeyMu.Lock()
	defer d.secretKeyMu.Unlock()
	path := d.paths.SecretsKey()
	key, err := os.ReadFile(path)
	switch {
	case err == nil:
	case errors.Is(err, os.ErrNotExist):
		n, cerr := r.CountSecrets()
		if cerr != nil {
			return nil, cerr
		}
		if n > 0 || !create {
			return nil, failedPrecondition("the secrets key %s is missing, so the %d stored secret(s) can't be opened: restore the file from a backup, or delete the secrets and set them again", path, n)
		}
		key = make([]byte, chacha20poly1305.KeySize)
		if _, err := rand.Read(key); err != nil {
			return nil, err
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil, err
		}
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return nil, err
		}
		if _, err := f.Write(key); err != nil {
			f.Close()
			_ = os.Remove(path)
			return nil, err
		}
		if err := f.Close(); err != nil {
			_ = os.Remove(path)
			return nil, err
		}
	default:
		return nil, err
	}
	if len(key) != chacha20poly1305.KeySize {
		return nil, failedPrecondition("the secrets key %s is %d bytes, not %d: it is damaged", path, len(key), chacha20poly1305.KeySize)
	}
	aead, err := chacha20poly1305.NewX(key)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(append([]byte("agent-mesh secrets key id\x00"), key...))
	return &secretBox{aead: aead, id: hex.EncodeToString(sum[:8])}, nil
}

// aad binds a sealed value to its secret, so a row's value can't be moved to another name or kind.
func secretAAD(name, kind string) []byte { return []byte(name + "\x00" + kind) }

func (b *secretBox) seal(name, kind string, value []byte) ([]byte, error) {
	nonce := make([]byte, b.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return b.aead.Seal(nonce, nonce, value, secretAAD(name, kind)), nil
}

func (b *secretBox) open(name, kind string, sealed []byte) (secretValue, error) {
	ns := b.aead.NonceSize()
	if len(sealed) < ns {
		return secretValue{}, failedPrecondition("the stored value of secret %s is damaged", name)
	}
	v, err := b.aead.Open(nil, sealed[:ns], sealed[ns:], secretAAD(name, kind))
	if err != nil {
		return secretValue{}, failedPrecondition("secret %s can't be opened with this host's secrets.key", name)
	}
	return secretValue{b: v}, nil
}

// openSecret loads a secret's metadata and opens its value.
func (d *Daemon) openSecret(r store.Reader, name string) (*v1.SecretInfo, secretValue, error) {
	info, err := r.GetSecretInfo(name)
	if errors.Is(err, store.ErrNotFound) {
		return nil, secretValue{}, notFound("no secret %q (`mesh secret list`)", name)
	}
	if err != nil {
		return nil, secretValue{}, err
	}
	box, err := d.loadSecretBox(r, false)
	if err != nil {
		return nil, secretValue{}, err
	}
	keyID, sealed, err := r.SecretSealed(name)
	if err != nil {
		return nil, secretValue{}, err
	}
	if keyID != box.id {
		return nil, secretValue{}, failedPrecondition("secret %s was sealed under another key (%s) than this host's secrets.key (%s)", name, keyID, box.id)
	}
	info.Grants = d.liveGrants(info.Grants)
	v, err := box.open(name, info.Kind, sealed)
	return info, v, err
}

var (
	secretKinds = []string{"ssh_key", "file", "env", "sudo"}
	envNameRE   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	// envForbidden are variables a program run with a secret may not be given by its policy: they change what the
	// program loads or runs, or which host it talks to.
	envForbidden = []string{"PATH", "HOME", "IFS", "SHELL", "BASH_ENV", "ENV", "NODE_OPTIONS", "PYTHONPATH", "PYTHONSTARTUP",
		"PYTHONHOME", "PERL5OPT", "PERL5LIB", "RUBYOPT", "RUBYLIB", "GIT_SSH", "GIT_SSH_COMMAND", "GIT_ASKPASS", "SSH_ASKPASS",
		"SSH_AUTH_SOCK", "GOFLAGS", "CDPATH", "TMPDIR"}
)

func envAllowed(name string) bool {
	u := strings.ToUpper(name)
	return !(strings.HasPrefix(u, "LD_") || strings.HasPrefix(u, "DYLD_") || slices.Contains(envForbidden, u))
}

// checkEnvLines validates `NAME=value` lines of a secret's non-secret environment.
func checkEnvLines(lines []string) ([]string, error) {
	if len(lines) > secretMaxEnv {
		return nil, invalid("at most %d environment variables", secretMaxEnv)
	}
	var out []string
	seen := map[string]bool{}
	for _, l := range lines {
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		name, val, ok := strings.Cut(l, "=")
		if !ok || !envNameRE.MatchString(name) {
			return nil, invalid("env %q: write NAME=value", l)
		}
		if !envAllowed(name) {
			return nil, invalid("env %s: a program run with a secret may not be given it (it changes what the program loads or runs)", name)
		}
		if seen[name] {
			return nil, invalid("env %s is given twice", name)
		}
		if len(val) > secretMaxEnvLen || strings.ContainsFunc(val, func(r rune) bool { return r == 0 || r == '\n' || r == '\r' }) {
			return nil, invalid("env %s: one line of at most %d bytes", name, secretMaxEnvLen)
		}
		seen[name] = true
		out = append(out, name+"="+val)
	}
	return out, nil
}

// checkAllow validates the absolute paths of the programs a secret may be run with.
func checkAllow(paths []string) ([]string, error) {
	if len(paths) > secretMaxAllow {
		return nil, invalid("at most %d programs", secretMaxAllow)
	}
	var out []string
	for _, p := range paths {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if !filepath.IsAbs(p) || filepath.Clean(p) != p {
			return nil, invalid("allow %q: an absolute, clean path of a program on the home host", p)
		}
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out, nil
}

// sudoPassword is a sudo password as stored: the value without the one line break a file or a pipe ends it with.
func sudoPassword(v []byte) []byte {
	return []byte(strings.TrimSuffix(strings.TrimSuffix(string(v), "\n"), "\r"))
}

func boundTo(h *v1.KnowledgeHost) string {
	port := h.Port
	if port == 0 {
		port = 22
	}
	return fmt.Sprintf("%s@%s:%d", h.User, h.Address, port)
}

// secretView is a secret's metadata as an RPC shows it: whether an ssh key is still confirmed for its host is read
// from the host's entry now, and the run_on and grant host names are filled in (an id no longer found shows as
// "<id> (gone)").

func secretView(r store.Reader, info *v1.SecretInfo) *v1.SecretInfo {
	out := proto.Clone(info).(*v1.SecretInfo)
	if info.SshHost != "" {
		if h, err := r.GetKnowledgeHost(info.SshHost); err == nil {
			named := h.SshSecret
			if info.Kind == "sudo" {
				named = h.SudoSecret
			}
			out.SshConfirmed = named == info.Name && boundTo(h) == info.BoundTo
		}
	}
	out.RunOnNames = runOnNames(r, out.RunOn)
	if len(out.Grants) > 0 {
		names := runOnNames(r, grantHosts(out.Grants))
		for i, g := range out.Grants {
			if i < len(names) {
				g.HostName = names[i]
			}
		}
	}
	return out
}

// secretViewHome is secretView with the home's own grants named: a grant for the home's own daemon id runs on
// the home itself, never through run_on, so it shows the home's name instead of "<id> (gone)".
func (d *Daemon) secretViewHome(r store.Reader, info *v1.SecretInfo) *v1.SecretInfo {
	info = proto.Clone(info).(*v1.SecretInfo)
	info.Grants = d.liveGrants(info.Grants)
	out := secretView(r, info)
	for _, g := range out.Grants {
		if g.GetHostDaemonId() == d.daemonID {
			g.HostName = d.hostName + " (the home itself)"
		}
	}
	return out
}

// grantHosts is the peer daemon ids of the grants, in order, for runOnNames.
func grantHosts(grants []*v1.SecretGrant) []string {
	ids := make([]string, 0, len(grants))
	for _, g := range grants {
		ids = append(ids, g.GetHostDaemonId())
	}
	return ids
}

// secretCaller is knowledgeCaller for the secrets, and who the call is for in the home's record. Its one
// write call (SetSecret, the value itself) also admits the run's lead in the trusted tier, announced by
// tellSecretChange: approval (DecideSecretUse) and policy (SetSecretPolicy) stay device-only and never come
// through here with write set.
func (d *Daemon) secretCaller(ctx context.Context, r store.Reader, write bool, forwardedKind, forwardedFor string) (kcaller, error) {
	who, err := d.knowledgeCaller(ctx, r, write)
	if err != nil && write && d.isTrustedRootR(r, ctx) {
		who, err = d.knowledgeCaller(ctx, r, false) // a holder like any other: the write check above is the only bar lifted
	}
	if err != nil {
		return who, err
	}
	if who.host && who.lease == nil { // a lease's CLI is the lease's own (leaseCaller), never the request's
		who.kind = strings.TrimSpace(forwardedKind)
		if f := strings.TrimSpace(forwardedFor); f != "" && who.lease == nil { // a lease is named by its own worker
			who.name = who.name + "/" + f
		}
	}
	return who, nil
}

// ListSecrets lists the secrets' metadata: here when this host is the home, else at the home. A device behind a
// linked owned host is forwarded with its name (forwarded_device), which the home trusts an owned link for and
// nothing else. Pending requests are filled for a full device only: agents, leases and read-only devices never see
// them on either end. Expired requests are never listed.
func (d *Daemon) ListSecrets(ctx context.Context, req *connect.Request[v1.ListSecretsRequest]) (*connect.Response[v1.ListSecretsResponse], error) {
	r := d.store.Read(ctx)
	who, err := d.secretCaller(ctx, r, false, req.Msg.Kind, "")
	if err != nil {
		return nil, err
	}
	a := auth.ActorFrom(ctx)
	name := strings.TrimSpace(req.Msg.Name)
	var out *v1.ListSecretsResponse
	forwarded, err := d.withHome(ctx, r, func(ctx context.Context, c *remote.Client) error {
		fwd := &v1.ListSecretsRequest{Name: name, Kind: who.kind}
		if a != nil && a.Class == v1.ActorClass_ACTOR_CLASS_DEVICE {
			fwd.ForwardedDevice = a.Name
		}
		resp, err := c.Mesh.ListSecrets(ctx, connect.NewRequest(fwd))
		if err != nil {
			return err
		}
		out = resp.Msg
		return nil
	})
	if err != nil {
		return nil, err
	}
	if forwarded {
		return connect.NewResponse(out), nil
	}
	// The home: a host link that forwards names the device it checked; anything else from a host is the host itself.
	forwardedDevice := strings.TrimSpace(req.Msg.ForwardedDevice)
	if a != nil && a.Class == v1.ActorClass_ACTOR_CLASS_HOST {
		if forwardedDevice != "" {
			owned, _, _, perr := r.HostPeer(a.Id)
			if perr != nil || !owned {
				return nil, denied("host %s is not marked as owned, so it may not forward its device's secrets", a.Name)
			}
		} else {
			forwardedDevice = ""
		}
	} else if forwardedDevice != "" {
		// Only a linked host's meshd sets it; a direct caller never does.
		return nil, denied("only a linked host's meshd forwards a device's secrets")
	}
	infos, err := r.ListSecretInfos()
	if err != nil {
		return nil, err
	}
	out = &v1.ListSecretsResponse{}
	for _, i := range infos {
		if (name == "" || i.Name == name) && kindAllowed(i.Kinds, who.kind) {
			out.Secrets = append(out.Secrets, d.secretViewHome(r, i))
		}
	}
	if name != "" && len(out.Secrets) == 0 {
		return nil, notFound("no secret %q (`mesh secret list`)", name)
	}
	// Pending requests: a full device of the home, or the forwarded device an owned link checked.
	showRequests := forwardedDevice != ""
	if a != nil && a.Class == v1.ActorClass_ACTOR_CLASS_DEVICE {
		if local, _, lerr := d.knowledgeHome(r); lerr == nil && local {
			showRequests = true
		}
	}
	if showRequests {
		d.secretReqMu.Lock()
		var expired []string
		now := d.now()
		for _, q := range d.secretReqs {
			if now.Sub(q.at) > secretReqKeep {
				expired = append(expired, q.id)
				continue
			}
			if name != "" && q.name != name {
				continue
			}
			out.Requests = append(out.Requests, &v1.SecretUseRequest{Id: q.id, Name: q.name,
				Program: q.program, InjectAs: q.injectAs, Dir: q.dir, Why: q.why, By: q.by,
				HostName: q.hostName, At: tsOf(q.at), Repo: q.repo, Branch: q.branch})
		}
		for _, id := range expired {
			delete(d.secretReqs, id)
		}
		d.secretReqMu.Unlock()
		for _, id := range expired {
			if _, rerr := d.record(ctx, "", notice.Resolved(secretReqTagPref+id,
				"Secret request expired", "it was not approved in time")); rerr != nil {
				d.log.Warn("recording a secret request expiry notice", "id", id, "err", rerr)
			}
		}
	}
	return connect.NewResponse(out), nil
}

// redactSecretResponse is what a mutation record keeps of a SetSecret response: the metadata is no secret, but the
// record never holds more than it must.
func redactSecretResponse(m *v1.SetSecretResponse) *v1.SetSecretResponse {
	return &v1.SetSecretResponse{Secret: &v1.SecretInfo{Name: m.GetSecret().GetName(), Kind: m.GetSecret().GetKind()}, Note: m.Note}
}

// SetSecret stores a secret's value on the home host. The value is taken from the request, a file of the caller's
// host or a scan's candidate; another host's meshd forwards it to the home over the pinned link and keeps nothing.
func (d *Daemon) SetSecret(ctx context.Context, req *connect.Request[v1.SetSecretRequest]) (*connect.Response[v1.SetSecretResponse], error) {
	m := req.Msg
	// The request holds the value: whatever happens, it is wiped when the call ends.
	defer wipeBytes(m.Value)
	defer wipeBytes(m.Passphrase)
	r := d.store.Read(ctx)
	a := auth.ActorFrom(ctx)
	if _, err := d.secretCaller(ctx, r, true, "", ""); err != nil {
		return nil, err
	}
	name := strings.TrimSpace(m.Name)
	if !slugRE.MatchString(name) {
		return nil, invalid("name %q: lowercase letters, digits and dashes", m.Name)
	}
	kind := strings.TrimSpace(m.Kind)
	if !slices.Contains(secretKinds, kind) {
		return nil, invalid("kind %q: one of %s", m.Kind, strings.Join(secretKinds, ", "))
	}
	for _, f := range [][2]string{{"about", m.About}, {"source", m.Source}} {
		if err := checkLine(f[0], f[1], 255); err != nil {
			return nil, err
		}
	}
	// Where the value comes from: exactly one way. A file or a scan is of the caller's own host, so another host's
	// meshd has already turned it into the value (a paired host's call carries the value only).
	given := 0
	for _, b := range []bool{len(m.Value) > 0, m.FromFile != "", m.FromScan != ""} {
		if b {
			given++
		}
	}
	if given != 1 {
		return nil, invalid("give the value one way: on stdin (`mesh secret set`), --from-file or --from-scan")
	}
	value := m.Value
	if m.FromFile != "" || m.FromScan != "" {
		if a == nil || a.Class == v1.ActorClass_ACTOR_CLASS_HOST {
			return nil, denied("a file or a scan is read by the host that has it: send the value")
		}
		var err error
		if value, err = d.secretFromSource(ctx, a, m); err != nil {
			return nil, err
		}
		defer wipeBytes(value)
		if m.Source == "" && m.FromFile != "" {
			m = copySetSecret(m)
			m.Source = m.FromFile
		}
	}
	if kind == "sudo" {
		if n := len(sudoPassword(value)); n < 1 || n > sudoMaxLen {
			return nil, invalid("a sudo password is 1 to %d bytes, without its line break (it is %d)", sudoMaxLen, n)
		}
	} else if len(value) < secretMinLen || len(value) > secretMaxLen {
		return nil, invalid("a secret's value is %d to %d bytes (it is %d)", secretMinLen, secretMaxLen, len(value))
	}
	local, _, err := d.knowledgeHome(r)
	if err != nil {
		return nil, err
	}
	if !local {
		var out *v1.SetSecretResponse
		_, err := d.withHome(ctx, r, func(ctx context.Context, c *remote.Client) error {
			resp, err := c.Mesh.SetSecret(ctx, connect.NewRequest(&v1.SetSecretRequest{Meta: m.Meta, Name: name, Kind: kind,
				About: m.About, Value: value, Passphrase: m.Passphrase, Source: m.Source}))
			if err != nil {
				return err
			}
			out = resp.Msg
			return nil
		})
		if err != nil {
			return nil, err
		}
		d.tellSecretChange(ctx, "stored", name)
		return connect.NewResponse(out), nil
	}
	// A new value for a key: the break-glass lines put in with the old one come off while it can still log in.
	d.breakGlassBeforeSecretGone(ctx, name)
	resp, err := d.storeSecret(ctx, r, m, name, kind, value)
	if err == nil {
		d.tellSecretChange(ctx, "stored", name)
	}
	return resp, err
}

func copySetSecret(m *v1.SetSecretRequest) *v1.SetSecretRequest {
	return &v1.SetSecretRequest{Meta: m.Meta, Name: m.Name, Kind: m.Kind, About: m.About, Value: m.Value, FromFile: m.FromFile,
		FromScan: m.FromScan, Passphrase: m.Passphrase, Source: m.Source}
}

func wipeBytes(b []byte) {
	for i := range b {
		b[i] = 0
	}
}

// secretFromSource reads the value from a file or a scan of this host. Only the user, the setup agent and a lead the user trusts may.
func (d *Daemon) secretFromSource(ctx context.Context, a *v1.Actor, m *v1.SetSecretRequest) ([]byte, error) {
	if IsAgent(a.Class) && !(a.Class == v1.ActorClass_ACTOR_CLASS_ROOT && d.isSetupRun(d.store.Read(ctx), a.RunId)) {
		if _, err := d.requireTrust(ctx, byTrust); err != nil { // SetSecret announces it (tellSecretChange)
			return nil, err
		}
	}
	if m.FromScan != "" {
		i := strings.LastIndex(m.FromScan, ":")
		n, nerr := strconv.Atoi(m.FromScan[i+1:])
		id := m.FromScan[:max(i, 0)]
		if i < 1 || nerr != nil {
			return nil, invalid("--from-scan is <scan id>:<n>, as `mesh knowledge-scan` printed it")
		}
		v, ok := d.scans.take(id, n, d.now())
		if !ok {
			return nil, notFound("scan %s has no candidate %d (scans are kept 30 minutes, in memory)", id, n)
		}
		return []byte(v), nil
	}
	path := d.path(strings.TrimSpace(m.FromFile))
	if path == "" || !filepath.IsAbs(path) {
		return nil, invalid("--from-file %q: give an absolute path or one starting with ~/", m.FromFile)
	}
	path = filepath.Clean(path)
	if d.scanRefused(path) {
		return nil, denied("%s is this daemon's own state: it is not read", path)
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, invalid("%v", err)
	}
	if !info.Mode().IsRegular() || info.Size() > secretMaxLen {
		return nil, invalid("%s: a regular file of at most %d bytes", m.FromFile, secretMaxLen)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, invalid("%v", err)
	}
	return b, nil
}

// storeSecret is SetSecret on the home host: it checks the value for its kind, seals it and writes the row.
func (d *Daemon) storeSecret(ctx context.Context, r store.Reader, m *v1.SetSecretRequest, name, kind string, value []byte) (*connect.Response[v1.SetSecretResponse], error) {
	info := &v1.SecretInfo{Name: name, Kind: kind, About: strings.TrimSpace(m.About), Source: strings.TrimSpace(m.Source), Size: int32(len(value))}
	stored := value
	switch kind {
	case "ssh_key":
		pemBytes, pub, err := normalizeSSHKey(value, m.Passphrase)
		if err != nil {
			return nil, err
		}
		stored = pemBytes
		defer wipeBytes(pemBytes)
		info.PublicKey = strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub)))
		info.Fingerprint = ssh.FingerprintSHA256(pub)
		info.Size = int32(len(stored))
	case "env":
		// A token typed or piped carries a line break the program must not get.
		stored = []byte(strings.TrimRight(string(value), "\r\n"))
		if len(stored) < secretMinLen {
			return nil, invalid("a secret's value is at least %d bytes", secretMinLen)
		}
		info.Size = int32(len(stored))
	case "sudo":
		// One line: sudo reads up to the first line break, so a password with one inside would be cut there.
		stored = sudoPassword(value)
		if len(stored) == 0 || strings.ContainsAny(string(stored), "\x00\r\n") {
			return nil, invalid("a sudo password is one line, with no NUL")
		}
		info.Size = int32(len(stored))
	}
	box, err := d.loadSecretBox(r, true)
	if err != nil {
		return nil, err
	}
	sealed, err := box.seal(name, kind, stored)
	if err != nil {
		return nil, err
	}
	out := &v1.SetSecretResponse{}
	_, err = d.writeRedacted(ctx, m.Meta, agentmeshv1connect.MeshServiceSetSecretProcedure, out, func(t *store.Tx) error {
		old, oerr := t.Reader.GetSecretInfo(name)
		switch {
		case oerr == nil:
			// A replacement keeps what the user said may use it, unless it is another kind of secret, or another ssh
			// key (the confirmation was for the old one).
			if old.Kind == kind {
				info.Env, info.InjectAs, info.Allow, info.Kinds, info.RunOn, info.Grants = old.Env, old.InjectAs, old.Allow, old.Kinds, old.RunOn, old.Grants
				info.LeadsApprove = old.LeadsApprove
				info.LastUsedAt, info.LastUsedBy = old.LastUsedAt, old.LastUsedBy
				// A sudo password has no fingerprint: a new value is always confirmed again, by a device of the home. It
				// keeps the host it was for, unbound, so an app can offer to confirm it again in one step.
				if kind != "sudo" && old.Fingerprint == info.Fingerprint {
					info.SshHost, info.BoundTo = old.SshHost, old.BoundTo
				} else if old.SshHost != "" {
					if kind == "sudo" {
						info.SshHost = old.SshHost
					}
					what := "the ssh key is not the one"
					if kind == "sudo" {
						what = "a new sudo password is not the one"
					}
					out.Note = what + " " + old.SshHost + " was confirmed for: confirm it again in this host's app (Settings \u203a Knowledge)"
				}
			}
			if info.About == "" {
				info.About = old.About
			}
		case errors.Is(oerr, store.ErrNotFound):
			if n, _ := t.Reader.CountSecrets(); n >= secretMaxCount {
				return failedPrecondition("%d secrets are stored already", secretMaxCount)
			}
			// A trusted lead (the only agent that may store one) knew the value: it may approve released-code uses of it too.
			if a := auth.ActorFrom(ctx); a != nil && IsAgent(a.Class) && (kind == "env" || kind == "file") {
				info.LeadsApprove = true
			}
		default:
			return oerr
		}
		info.UpdatedAt = tsOf(t.Now())
		if err := t.PutSecret(info, box.id, sealed); err != nil {
			return err
		}
		out.Secret = info
		if out.Note == "" && (kind == "ssh_key" || kind == "sudo" || len(info.Allow) == 0) {
			switch kind {
			case "ssh_key", "sudo":
				if info.SshHost == "" {
					out.Note = "stored. A device confirms which host it belongs to in this host's app (Settings \u203a Knowledge)"
				}
			default:
				out.Note = "stored. Nothing may use it yet: the user sets the programs allowed to use it in this host's app (Settings \u203a Knowledge)"
			}
		}
		_, err := t.AppendEvent(&v1.Event{Payload: &v1.Event_SecretChanged{SecretChanged: &v1.SecretChanged{Name: name, Change: "set"}}})
		return err
	}, func(p proto.Message) proto.Message {
		if r, ok := p.(*v1.SetSecretResponse); ok {
			return redactSecretResponse(r)
		}
		return p
	})
	if err != nil {
		return nil, err
	}
	out.Secret = d.secretViewHome(d.store.Read(ctx), out.Secret)
	return connect.NewResponse(out), nil
}

// normalizeSSHKey parses a private key (opening it with its passphrase when it has one) and returns it unprotected
// in OpenSSH form, with its public half. The passphrase is never kept.
func normalizeSSHKey(pemBytes, passphrase []byte) ([]byte, ssh.PublicKey, error) {
	raw, err := ssh.ParseRawPrivateKey(pemBytes)
	var missing *ssh.PassphraseMissingError
	if errors.As(err, &missing) {
		if len(passphrase) == 0 {
			return nil, nil, invalid("the key is protected by a passphrase: give it (`mesh secret set --passphrase`)")
		}
		raw, err = ssh.ParseRawPrivateKeyWithPassphrase(pemBytes, passphrase)
		if err != nil {
			return nil, nil, invalid("the passphrase does not open the key")
		}
	} else if err != nil {
		return nil, nil, invalid("not an ssh private key (OpenSSH, PEM or PKCS#8)")
	}
	signer, err := ssh.NewSignerFromKey(raw)
	if err != nil {
		return nil, nil, invalid("an ssh key of this type can't sign: %v", err)
	}
	block, err := ssh.MarshalPrivateKey(raw, "")
	if err != nil {
		return nil, nil, err
	}
	return pem.EncodeToMemory(block), signer.PublicKey(), nil
}

// DeleteSecret removes a secret and the host links that named it. Only a device of the home host, or the run's
// lead on a paid model acting for the user (announced by tellSecretChange).
func (d *Daemon) DeleteSecret(ctx context.Context, req *connect.Request[v1.DeleteSecretRequest]) (*connect.Response[v1.DeleteSecretResponse], error) {
	m := req.Msg
	if err := d.homeDeviceOrTrusted(ctx, "delete a secret"); err != nil {
		return nil, err
	}
	name := strings.TrimSpace(m.Name)
	out := &v1.DeleteSecretResponse{Name: name}
	// The break-glass lines put in with this key come off while it can still log in.
	d.breakGlassBeforeSecretGone(ctx, name)
	_, err := d.write(ctx, m.Meta, agentmeshv1connect.MeshServiceDeleteSecretProcedure, out, func(t *store.Tx) error {
		ok, err := t.DeleteSecret(name)
		if err != nil {
			return err
		}
		if !ok {
			return notFound("no secret %q", name)
		}
		hosts, err := t.Reader.ListKnowledgeHosts()
		if err != nil {
			return err
		}
		for _, h := range hosts {
			if h.SshSecret == name || h.SudoSecret == name {
				if h.SshSecret == name {
					h.SshSecret = ""
				}
				if h.SudoSecret == name {
					h.SudoSecret = ""
				}
				if err := t.PutKnowledgeHost(h); err != nil {
					return err
				}
			}
		}
		_, err = t.AppendEvent(&v1.Event{Payload: &v1.Event_SecretChanged{SecretChanged: &v1.SecretChanged{Name: name, Change: "deleted"}}})
		return err
	})
	if err != nil {
		return nil, err
	}
	d.tellSecretChange(ctx, "deleted", name)
	return connect.NewResponse(out), nil
}

// homeDeviceOrTrusted is homeDeviceOnly for the calls the run's lead in the trusted tier may make for the user
// (storing or deleting a secret's value, revoking a grant): the lead acts only at the home, what it did is
// announced (tellSecretChange), and approval itself (DecideSecretUse) and policy (SetSecretPolicy) stay
// device-only below.
func (d *Daemon) homeDeviceOrTrusted(ctx context.Context, what string) error {
	a := auth.ActorFrom(ctx)
	if a == nil || !IsAgent(a.Class) {
		return d.homeDeviceOnly(ctx, what)
	}
	if err := d.requireTrustedRoot(ctx); err != nil {
		return err
	}
	local, h, err := d.knowledgeHome(d.store.Read(ctx))
	if err != nil {
		return err
	}
	if !local {
		return failedPrecondition("secrets are kept on %s: %s there (bring the user to the Knowledge screen in the app connected to it)", h.Name, what)
	}
	return nil
}

// secretChangeTexts is what the user reads of a change to a secret, each in a sentence of its own for its translation.
func secretChangeTexts(agent, what, name string) (title, body string) {
	switch what {
	case "stored":
		return say.Say("{agent} stored a secret you may want to check", agent),
			say.Say("stored the secret {secret} at your agent's request on this host; the Knowledge panel shows its policy", name)
	case "deleted":
		return say.Say("{agent} deleted a secret you may want to check", agent),
			say.Say("deleted the secret {secret} at your agent's request on this host; the Knowledge panel shows its policy", name)
	}
	return say.Say("{agent} revoked an approved pair for a secret you may want to check", agent),
		say.Say("revoked an approved pair for the secret {secret} at your agent's request on this host; the Knowledge panel shows its policy", name)
}

// tellSecretChange announces an agent's store or delete of a secret, so lifting it for the trusted tier never
// makes it silent. The secret's value is never in the notice.
func (d *Daemon) tellSecretChange(ctx context.Context, what, name string) {
	a := auth.ActorFrom(ctx)
	if a == nil || !IsAgent(a.Class) || d.push == nil {
		return
	}
	runID := a.RunId
	if _, err := d.store.Read(ctx).GetRun(runID); err != nil {
		runID = ""
	}
	title, body := secretChangeTexts(a.Name, what, name)
	d.push.announce(ctx, &v1.Event{RunId: runID, Time: tsOf(d.now())}, &notice.Notice{
		Kind: notice.Notify, Title: title,
		Body:    body,
		Tab:     notice.TabOverview,
		ForUser: true, Tag: "secret:" + what + ":" + name})
}

// homeDeviceOnly refuses all but a device of this host when this host is the home: what a secret may be used for is
// the user's word, given where the secret is, never through a link or by an agent.
func (d *Daemon) homeDeviceOnly(ctx context.Context, what string) error {
	a := auth.ActorFrom(ctx)
	if a == nil || a.Class != v1.ActorClass_ACTOR_CLASS_DEVICE {
		return denied("only a device of the home host may %s", what)
	}
	local, h, err := d.knowledgeHome(d.store.Read(ctx))
	if err != nil {
		return err
	}
	if !local {
		return failedPrecondition("secrets are kept on %s: %s there (bring the user to the Knowledge screen in the app connected to that host)", h.Name, what)
	}
	return nil
}

// SetSecretPolicy says what may use a secret. Only a device of the home host.
func (d *Daemon) SetSecretPolicy(ctx context.Context, req *connect.Request[v1.SetSecretPolicyRequest]) (*connect.Response[v1.SetSecretPolicyResponse], error) {
	m := req.Msg
	if err := d.homeDeviceOnly(ctx, "say what may use a secret"); err != nil {
		return nil, err
	}
	name := strings.TrimSpace(m.Name)
	allow, err := checkAllow(m.Allow)
	if err != nil {
		return nil, err
	}
	env, err := checkEnvLines(m.Env)
	if err != nil {
		return nil, err
	}
	kinds, err := checkKnowledgeKinds(m.Kinds)
	if err != nil {
		return nil, err
	}
	inject := strings.TrimSpace(m.InjectAs)
	if inject != "" && (!envNameRE.MatchString(inject) || !envAllowed(inject)) {
		return nil, invalid("inject_as %q: the name of an environment variable (not PATH, HOME, LD_*...)", inject)
	}
	if err := checkLine("about", m.About, 255); err != nil {
		return nil, err
	}
	runOn, err := resolveRunOn(d.store.Read(ctx), m.RunOn)
	if err != nil {
		return nil, err
	}
	out := &v1.SetSecretPolicyResponse{}
	_, err = d.write(ctx, m.Meta, agentmeshv1connect.MeshServiceSetSecretPolicyProcedure, out, func(t *store.Tx) error {
		info, err := t.Reader.GetSecretInfo(name)
		if errors.Is(err, store.ErrNotFound) {
			return notFound("no secret %q (`mesh secret list`)", name)
		}
		if err != nil {
			return err
		}
		if info.Kind == "ssh_key" && (len(allow) > 0 || inject != "" || len(env) > 0) {
			return invalid("an ssh key is used by `mesh ssh` for the host it is confirmed for: it has no programs, variables or inject_as")
		}
		if info.Kind == "sudo" && (len(allow) > 0 || inject != "" || len(env) > 0) {
			return invalid("a sudo password is used by `mesh ssh --sudo` on the host it is confirmed for: it has no programs, variables or inject_as")
		}
		if (info.Kind == "ssh_key" || info.Kind == "sudo") && (len(runOn) > 0 || len(m.RunOn) > 0) {
			return invalid("an ssh key or a sudo password is used on the home host only: it has no run_on")
		}
		if (info.Kind == "ssh_key" || info.Kind == "sudo") && m.LeadsApprove {
			return invalid("an ssh key or a sudo password is never released to code: a lead approves no use of it")
		}
		info.LeadsApprove = m.LeadsApprove
		if (info.Kind == "ssh_key" || info.Kind == "sudo") && len(kinds) == 0 && strings.TrimSpace(m.SshHost) != "" {
			// Confirming a key for a host names no kinds: the key keeps the ones the user set (`--kinds ''` alone resets).
			kinds = info.Kinds
		}
		// Policy edits drop grants the new policy no longer covers: a grant whose program was removed from
		// allow (when it was there) or whose host left run_on. Grants whose program was never in allow stay:
		// they can only go explicitly (`RevokeSecretGrant`). Home grants (the home's own daemon id) never run
		// through run_on, so only a removed program drops them.
		oldAllow, oldRunOn := append([]string(nil), info.Allow...), append([]string(nil), info.RunOn...)
		info.Allow, info.Env, info.InjectAs, info.Kinds, info.RunOn = allow, env, inject, kinds, runOn
		if len(info.Grants) > 0 {
			var removedPrograms, removedHosts []string
			for _, pr := range oldAllow {
				if !secretContains(allow, pr) {
					removedPrograms = append(removedPrograms, pr)
				}
			}
			for _, h := range oldRunOn {
				if !secretContains(runOn, h) {
					removedHosts = append(removedHosts, h)
				}
			}
			if len(removedPrograms) > 0 || len(removedHosts) > 0 {
				kept := make([]*v1.SecretGrant, 0, len(info.Grants))
				for _, g := range info.Grants {
					if secretContains(removedPrograms, g.GetProgram()) {
						continue
					}
					if g.GetHostDaemonId() != d.daemonID && secretContains(removedHosts, g.GetHostDaemonId()) {
						continue
					}
					kept = append(kept, g)
				}
				info.Grants = kept
			}
		}
		if m.About != "" {
			info.About = strings.TrimSpace(m.About)
		}
		if host := strings.TrimSpace(m.SshHost); host != "" {
			if info.Kind != "ssh_key" && info.Kind != "sudo" {
				return invalid("%s is not an ssh key or a sudo password", name)
			}
			h, err := t.Reader.GetKnowledgeHost(host)
			if errors.Is(err, store.ErrNotFound) {
				return notFound("no host %q in the knowledge store (`mesh knowledge`)", host)
			}
			if err != nil {
				return err
			}
			if h.Address == "" || h.User == "" {
				return failedPrecondition("host %s has no address or user in the knowledge store: an ssh key is confirmed for both", host)
			}
			if info.Kind == "sudo" {
				h.SudoSecret = name
			} else {
				h.SshSecret = name
			}
			h.UpdatedAt = tsOf(t.Now())
			if err := t.PutKnowledgeHost(h); err != nil {
				return err
			}
			info.SshHost, info.BoundTo = host, boundTo(h)
			if _, err := t.AppendEvent(&v1.Event{Payload: &v1.Event_KnowledgeChanged{KnowledgeChanged: &v1.KnowledgeChanged{Kind: "host", Name: host}}}); err != nil {
				return err
			}
		}
		if ok, err := t.PutSecretInfo(info); err != nil || !ok {
			return errors.Join(err, notFound("no secret %q", name))
		}
		out.Secret = info
		_, err = t.AppendEvent(&v1.Event{Payload: &v1.Event_SecretChanged{SecretChanged: &v1.SecretChanged{Name: name, Change: "policy"}}})
		return err
	})
	if err != nil {
		return nil, err
	}
	out.Secret = d.secretViewHome(d.store.Read(ctx), out.Secret)
	d.breakGlassReconcileSoon() // a key confirmed for another host, or its kinds changed: its break-glass lines come off
	return connect.NewResponse(out), nil
}

// touchSecret records a use (best effort: a failed note never fails the use).
func (d *Daemon) touchSecret(ctx context.Context, name, by string) {
	err := d.store.Write(context.WithoutCancel(ctx), nil, "", func(t *store.Tx) error {
		info, err := t.Reader.GetSecretInfo(name)
		if err != nil {
			return err
		}
		info.LastUsedAt, info.LastUsedBy = tsOf(t.Now()), by
		_, err = t.PutSecretInfo(info)
		return err
	})
	if err != nil {
		d.log.Warn("recording a use of a secret", "secret", name, "err", err)
	}
}

// sweepSecretsRun removes the scratch dirs of programs a stopped daemon left behind.
func (d *Daemon) sweepSecretsRun() {
	dir := d.paths.SecretsRun()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		_ = os.RemoveAll(filepath.Join(dir, e.Name()))
	}
}

// jsonQuote is s as a JSON string's inner text, the form a program that prints JSON writes a multi-line value in.
func jsonInner(s string) string {
	b, _ := json.Marshal(s)
	return string(b[1 : len(b)-1])
}
