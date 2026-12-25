package daemon

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"os"
	"strings"

	"connectrpc.com/connect"
	"golang.org/x/crypto/ssh"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/remote"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// An ssh key is used by signing: `mesh ssh` serves a one-shot ssh-agent socket whose Sign asks these two calls
// (SSHPublicKey, SSHSign), here when this host is the home and over the host link when not. The private key is opened
// only inside SSHSign, to sign one authentication of the host it is confirmed for.

// sshKeyFor finds the ssh key confirmed for a knowledge host and checks the caller may use it. The returned signer
// is the open key: for the caller's own use inside this file only.
func (d *Daemon) sshKeyFor(r store.Reader, who kcaller, host string) (*v1.KnowledgeHost, *v1.SecretInfo, error) {
	host = strings.TrimSpace(host)
	h, err := r.GetKnowledgeHost(host)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil, notFound("no host %q in the knowledge store (`mesh knowledge`)", host)
	}
	if err != nil {
		return nil, nil, err
	}
	if h.SshSecret == "" {
		return nil, nil, failedPrecondition("host %s has no ssh key: a device stores one with `mesh secret set` and confirms it with `mesh secret policy --ssh-host %s`", host, host)
	}
	info, err := r.GetSecretInfo(h.SshSecret)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil, failedPrecondition("host %s names the ssh key %q, which is gone", host, h.SshSecret)
	}
	if err != nil {
		return nil, nil, err
	}
	if info.Kind != "ssh_key" || info.SshHost != host || info.BoundTo != boundTo(h) {
		return nil, nil, failedPrecondition("the ssh key %s is not confirmed for %s as it is now (%s): a device confirms it again on the home host (`mesh secret policy --name %s --ssh-host %s`)", info.Name, host, boundTo(h), info.Name, host)
	}
	if !kindAllowed(info.Kinds, who.kind) {
		return nil, nil, denied("the ssh key %s is not for this kind of agent", info.Name)
	}
	return h, info, nil
}

// SSHPublicKey is the public half of the key for a host, so a caller's agent can list it.
func (d *Daemon) SSHPublicKey(ctx context.Context, req *connect.Request[v1.SSHPublicKeyRequest]) (*connect.Response[v1.SSHPublicKeyResponse], error) {
	r := d.store.Read(ctx)
	who, err := d.secretCaller(ctx, r, false, req.Msg.Kind, req.Msg.OnBehalfOf)
	if err != nil {
		return nil, err
	}
	host := strings.TrimSpace(req.Msg.Host)
	if req.Msg.BreakGlass {
		if who.host || d.callerLease(ctx, r) != nil {
			return nil, denied("a break-glass key is used by the host that holds it, not over a host link or by a worker on a lease")
		}
		if err := d.breakGlassHomeDown(ctx, r, who, host); err != nil {
			return nil, err
		}
		out, err := d.breakGlassPublicKey(who, host)
		if errors.Is(err, os.ErrNotExist) {
			return nil, notFound("no break-glass key for %q on this host (`mesh break-glass add --host %s`)", host, host)
		}
		if err != nil {
			return nil, err
		}
		return connect.NewResponse(out), nil
	}
	var out *v1.SSHPublicKeyResponse
	forwarded, err := d.withHome(ctx, r, func(ctx context.Context, c *remote.Client) error {
		resp, err := c.Mesh.SSHPublicKey(ctx, connect.NewRequest(&v1.SSHPublicKeyRequest{Host: host, OnBehalfOf: who.name, Kind: who.kind}))
		if err != nil {
			return err
		}
		out = resp.Msg
		return nil
	})
	if err != nil && isHomeUnreachable(err) && !who.host {
		// The way back in: this host's own key for the host, when it has one.
		d.markHomeDown()
		if bg, berr := d.breakGlassPublicKey(who, host); berr == nil {
			return connect.NewResponse(bg), nil
		} else if !errors.Is(berr, os.ErrNotExist) {
			return nil, failedPrecondition("%s; and the break-glass key: %v", errMessage(err), berr)
		}
		return nil, failedPrecondition("%s. This host has no break-glass key for %s: with the home back, `mesh break-glass add --host %s` makes one", errMessage(err), host, host)
	}
	if err != nil {
		return nil, err
	}
	if forwarded {
		return connect.NewResponse(out), nil
	}
	h, info, err := d.sshKeyFor(r, who, host)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&v1.SSHPublicKeyResponse{PublicKey: info.PublicKey, Fingerprint: info.Fingerprint,
		Address: h.Address, Port: h.Port, User: h.User}), nil
}

// SSHSign signs one ssh authentication with the key of a host. It signs nothing else: the data must be the
// publickey userauth blob of an ssh-connection for the host's user and this key, so the home is no oracle for
// signing a git commit, a certificate or another service's challenge.
func (d *Daemon) SSHSign(ctx context.Context, req *connect.Request[v1.SSHSignRequest]) (*connect.Response[v1.SSHSignResponse], error) {
	m := req.Msg
	r := d.store.Read(ctx)
	who, err := d.secretCaller(ctx, r, false, m.Kind, m.OnBehalfOf)
	if err != nil {
		return nil, err
	}
	host := strings.TrimSpace(m.Host)
	if m.BreakGlass {
		if who.host || d.callerLease(ctx, r) != nil {
			return nil, denied("a break-glass key is used by the host that holds it, not over a host link or by a worker on a lease")
		}
		out, err := d.breakGlassSign(ctx, r, who, host, m)
		if err != nil {
			return nil, err
		}
		return connect.NewResponse(out), nil
	}
	var out *v1.SSHSignResponse
	forwarded, err := d.withHome(ctx, r, func(ctx context.Context, c *remote.Client) error {
		resp, err := c.Mesh.SSHSign(ctx, connect.NewRequest(&v1.SSHSignRequest{Host: host, Key: m.Key, Data: m.Data, Flags: m.Flags,
			OnBehalfOf: who.name, Kind: who.kind}))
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
		d.noteRemoteUse(ctx, r, host, !m.Offload)
		return connect.NewResponse(out), nil
	}
	h, info, err := d.sshKeyFor(r, who, host)
	if err != nil {
		return nil, err
	}
	pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(info.PublicKey))
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(m.Key, pub.Marshal()) {
		return nil, denied("that is not the key of host %s", host)
	}
	algo, err := checkUserauthData(m.Data, h.User, pub)
	if err != nil {
		return nil, err
	}
	_, v, err := d.openSecret(r, info.Name)
	if err != nil {
		return nil, err
	}
	defer v.wipe()
	raw, err := ssh.ParseRawPrivateKey(v.expose())
	if err != nil {
		return nil, failedPrecondition("the stored ssh key %s can't be read", info.Name)
	}
	signer, err := ssh.NewSignerFromKey(raw)
	if err != nil {
		return nil, err
	}
	var sig *ssh.Signature
	if as, ok := signer.(ssh.AlgorithmSigner); ok && pub.Type() == ssh.KeyAlgoRSA {
		sig, err = as.SignWithAlgorithm(rand.Reader, m.Data, algo)
	} else {
		sig, err = signer.Sign(rand.Reader, m.Data)
	}
	if err != nil {
		return nil, err
	}
	d.touchSecret(ctx, info.Name, who.name)
	d.log.Info("ssh key used", "secret", info.Name, "host", host, "by", who.name)
	d.leaseUsedBy(ctx, who, "ssh login to "+h.User+"@"+host+" with "+info.Name)
	d.noteRemoteUse(ctx, r, host, !m.Offload)
	return connect.NewResponse(&v1.SSHSignResponse{Format: sig.Format, Blob: sig.Blob, Rest: sig.Rest}), nil
}

// checkUserauthData parses what an ssh client signs to authenticate (RFC 4252, section 7) and checks it is for this
// user and this key: string session id, byte 50, string user, string "ssh-connection", string "publickey",
// boolean true, string algorithm, string key. OpenSSH 8.9 and later send the method "publickey-hostbound-v00@openssh.com"
// and append the server's host key as one more string (PROTOCOL.agent, "publickey-hostbound"): both forms are for the
// same login and both are accepted. It returns the algorithm to sign with.
func checkUserauthData(data []byte, user string, pub ssh.PublicKey) (string, error) {
	bad := denied("only an ssh login to the host's user is signed")
	rd := data
	str := func() ([]byte, bool) {
		if len(rd) < 4 {
			return nil, false
		}
		n := binary.BigEndian.Uint32(rd)
		if uint64(n) > uint64(len(rd)-4) {
			return nil, false
		}
		s := rd[4 : 4+n]
		rd = rd[4+n:]
		return s, true
	}
	if _, ok := str(); !ok { // the session id
		return "", bad
	}
	if len(rd) < 1 || rd[0] != 50 {
		return "", bad
	}
	rd = rd[1:]
	u, ok1 := str()
	svc, ok2 := str()
	method, ok3 := str()
	if !ok1 || !ok2 || !ok3 || len(rd) < 1 || rd[0] != 1 {
		return "", bad
	}
	rd = rd[1:]
	algo, ok4 := str()
	key, ok5 := str()
	if !ok4 || !ok5 {
		return "", bad
	}
	switch string(method) {
	case "publickey":
	case "publickey-hostbound-v00@openssh.com":
		if _, ok := str(); !ok { // the server's host key
			return "", bad
		}
	default:
		return "", bad
	}
	if len(rd) != 0 {
		return "", bad
	}
	if string(u) != user || string(svc) != "ssh-connection" || !bytes.Equal(key, pub.Marshal()) {
		return "", bad
	}
	a := string(algo)
	if pub.Type() == ssh.KeyAlgoRSA {
		if a != ssh.KeyAlgoRSA && a != ssh.KeyAlgoRSASHA256 && a != ssh.KeyAlgoRSASHA512 {
			return "", bad
		}
	} else if a != pub.Type() {
		return "", bad
	}
	return a, nil
}
