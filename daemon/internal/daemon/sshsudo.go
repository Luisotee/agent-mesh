package daemon

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"connectrpc.com/connect"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/remote"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// `mesh ssh --host H --sudo -- <command>` runs a command as root on a knowledge host with the host's sudo password,
// which stays on the home host like every secret: the home's meshd opens the ssh connection itself (with the host's
// ssh key, opened in memory as SSHSign does, and the host key checked against the home user's known_hosts), runs
// sudoLine, and writes the password as the channel's only input when sudo needs it. The password is never on the
// caller's host, in an argument, a log or a response; the output is redacted as RunWithSecret's is.

const (
	sudoMaxCommand  = 8 << 10
	sudoDialTimeout = 15 * time.Second
	// sudoKeepalive is how often a quiet run asks the host whether it is still there: a host that went away ends the
	// run instead of holding it until secrets.run_timeout.
	sudoKeepalive = 30 * time.Second
)

// sudoProbe asks, on a session of its own and with no input, whether sudo needs a password at all (NOPASSWD).
const sudoProbe = "sudo -n true"

// sudoLine is the remote command line. With the password, sudo reads it from the channel (`-S`, no prompt) up to its
// line break, and the channel then ends, so nothing is left unread for the root command to find on sudo's stdin
// (`/proc/$PPID/fd/0`); without it (the probe passed), `-n` and no input at all. Either way the command's own stdin is
// /dev/null. The command is one single-quoted argument of `sh -c`: the login shell that parses this line sees no
// character of it unquoted.
func sudoLine(command string, withPassword bool) string {
	sudo := "sudo -n --"
	if withPassword {
		sudo = "sudo -S -p '' --"
	}
	return sudo + " sh -c " + shQuote("exec </dev/null; "+command)
}

// shQuote quotes s as one POSIX shell word.
func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// sudoFor finds the sudo password confirmed for a host as its entry is now, and checks the caller may use it.
func sudoFor(r store.Reader, who kcaller, h *v1.KnowledgeHost) (*v1.SecretInfo, error) {
	if h.SudoSecret == "" {
		return nil, failedPrecondition("host %s has no sudo password: a device stores one with `mesh secret set --kind sudo` and confirms it with `mesh secret policy --ssh-host %s`", h.Name, h.Name)
	}
	info, err := r.GetSecretInfo(h.SudoSecret)
	if errors.Is(err, store.ErrNotFound) {
		return nil, failedPrecondition("host %s names the sudo password %q, which is gone", h.Name, h.SudoSecret)
	}
	if err != nil {
		return nil, err
	}
	if info.Kind != "sudo" || info.SshHost != h.Name || info.BoundTo != boundTo(h) {
		return nil, failedPrecondition("the sudo password %s is not confirmed for %s as it is now (%s): a device confirms it again on the home host (`mesh secret policy --name %s --ssh-host %s`)", info.Name, h.Name, boundTo(h), info.Name, h.Name)
	}
	if !kindAllowed(info.Kinds, who.kind) {
		return nil, denied("the sudo password %s is not for this kind of agent", info.Name)
	}
	return info, nil
}

// hostKeyCheck is the host key check for a host: the home user's ~/.ssh/known_hosts must already hold its key, and
// only those keys' algorithms are negotiated (else the server may offer a type the file doesn't list and fail).
func (d *Daemon) hostKeyCheck(h *v1.KnowledgeHost) (ssh.HostKeyCallback, []string, error) {
	file := d.path("~/.ssh/known_hosts")
	cb, err := knownhosts.New(file)
	if err != nil {
		return nil, nil, failedPrecondition("the home host's known_hosts (%s) can't be read: %v", file, err)
	}
	port := int(h.Port)
	if port == 0 {
		port = 22
	}
	addr := net.JoinHostPort(h.Address, strconv.Itoa(port))
	// Ask the file with a key no host has: the KeyError lists the keys it knows for this address.
	probe, err := ssh.NewPublicKey(ed25519.PublicKey(make([]byte, ed25519.PublicKeySize)))
	if err != nil {
		return nil, nil, err
	}
	var ke *knownhosts.KeyError
	if err := cb(addr, &net.TCPAddr{IP: net.IPv4zero, Port: port}, probe); !errors.As(err, &ke) || len(ke.Want) == 0 {
		return nil, nil, failedPrecondition("the home host does not know %s's host key: add it to %s on the home host (from a machine that already trusts it: `ssh-keygen -F %s`)", h.Name, file, h.Address)
	}
	var algos []string
	for _, k := range ke.Want {
		t := k.Key.Type()
		if t == ssh.KeyAlgoRSA {
			algos = append(algos, ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256)
		}
		if !slices.Contains(algos, t) {
			algos = append(algos, t)
		}
	}
	return cb, algos, nil
}

// SSHSudo runs a command as root on a knowledge host with its sudo password and streams the redacted output. On a
// host that is not the home it is forwarded: the connection is made by the home.
func (d *Daemon) SSHSudo(ctx context.Context, req *connect.Request[v1.SSHSudoRequest], stream *connect.ServerStream[v1.SSHSudoResponse]) error {
	m := req.Msg
	r := d.store.Read(ctx)
	who, err := d.secretCaller(ctx, r, false, m.Kind, m.OnBehalfOf)
	if err != nil {
		return err
	}
	host := strings.TrimSpace(m.Host)
	local, home, err := d.knowledgeHome(r)
	if err != nil {
		return err
	}
	if !local {
		return d.forwardSudo(ctx, home, &v1.SSHSudoRequest{Host: host, Command: m.Command, OnBehalfOf: who.name, Kind: who.kind}, stream)
	}
	if strings.TrimSpace(m.Command) == "" || len(m.Command) > sudoMaxCommand {
		return invalid("give the command after -- (at most %d bytes)", sudoMaxCommand)
	}
	if strings.ContainsRune(m.Command, 0) {
		return invalid("the command holds a NUL byte")
	}
	h, keyInfo, err := d.sshKeyFor(r, who, host)
	if err != nil {
		return err
	}
	sudoInfo, err := sudoFor(r, who, h)
	if err != nil {
		return err
	}
	hostKey, algos, err := d.hostKeyCheck(h)
	if err != nil {
		return err
	}
	_, keyVal, err := d.openSecret(r, keyInfo.Name)
	if err != nil {
		return err
	}
	defer keyVal.wipe()
	raw, err := ssh.ParseRawPrivateKey(keyVal.expose())
	if err != nil {
		return failedPrecondition("the stored ssh key %s can't be read", keyInfo.Name)
	}
	signer, err := ssh.NewSignerFromKey(raw)
	if err != nil {
		return err
	}
	_, pw, err := d.openSecret(r, sudoInfo.Name)
	if err != nil {
		return err
	}
	defer pw.wipe()
	input := make([]byte, 0, len(pw.expose())+1)
	input = append(append(input, pw.expose()...), '\n')
	defer wipeBytes(input)

	timeout := d.runTimeout(r)
	// The home's own timeout goes first: a host that forwards the command waits that long plus a margin, not its own.
	if err := stream.Send(&v1.SSHSudoResponse{TimeoutSeconds: int32(timeout / time.Second)}); err != nil {
		return err
	}
	rctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var stopErr error
	var stopMu sync.Mutex
	stop := func(err error) {
		stopMu.Lock()
		if stopErr == nil {
			stopErr = err
		}
		stopMu.Unlock()
		cancel()
	}

	d.touchSecret(ctx, sudoInfo.Name, who.name)
	// An audit line: which caller ran a command as root where. The command is not logged (it may hold a value of its
	// own): its length and hash identify it. The output is never logged.
	sum := sha256.Sum256([]byte(m.Command))
	d.log.Info("sudo used", "secret", sudoInfo.Name, "host", host, "by", who.name,
		"command_len", len(m.Command), "command_sha256", hex.EncodeToString(sum[:8]))
	runErr := d.runSudo(rctx, h, signer, hostKey, algos, input, m.Command, sudoInfo.Name, pw.expose(), stream, stop)

	stopMu.Lock()
	se := stopErr
	stopMu.Unlock()
	done := &v1.SSHSudoResponse{Done: true}
	var ee *ssh.ExitError
	switch {
	case se != nil:
		done.ExitCode, done.Error = -1, se.Error()
	case errors.Is(rctx.Err(), context.DeadlineExceeded):
		done.ExitCode, done.Error = -1, fmt.Sprintf("stopped after %s (secrets.run_timeout)", timeout)
	case runErr == nil:
	case errors.As(runErr, &ee):
		done.ExitCode = int32(ee.ExitStatus())
		if ee.Signal() != "" {
			done.ExitCode, done.Error = -1, "killed by signal "+ee.Signal()
		}
	default:
		done.ExitCode = -1
		done.Error = "could not run on " + host + ": " + newSudoRedactor(sudoInfo.Name, pw.expose()).rep.Replace(runErr.Error())
	}
	return stream.Send(done)
}

// runSudo connects, probes whether sudo needs the password, runs the command (with the password as its input only
// when it does) and streams the output. The connection is closed when the run ends or rctx does (a timeout, a
// cancelled caller, the output cap), also during the handshake.
func (d *Daemon) runSudo(rctx context.Context, h *v1.KnowledgeHost, signer ssh.Signer, hostKey ssh.HostKeyCallback, algos []string,
	input []byte, command, name string, pw []byte, stream *connect.ServerStream[v1.SSHSudoResponse], stop func(error)) error {
	port := int(h.Port)
	if port == 0 {
		port = 22
	}
	addr := net.JoinHostPort(h.Address, strconv.Itoa(port))
	dctx, dcancel := context.WithTimeout(rctx, sudoDialTimeout)
	defer dcancel()
	nc, err := (&net.Dialer{}).DialContext(dctx, "tcp", addr)
	if err != nil {
		return err
	}
	stopClose := context.AfterFunc(rctx, func() { nc.Close() })
	defer stopClose()
	_ = nc.SetDeadline(time.Now().Add(sudoDialTimeout)) // the handshake; cleared once it is done
	cfg := &ssh.ClientConfig{User: h.User, Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)}, HostKeyCallback: hostKey,
		HostKeyAlgorithms: algos, Timeout: sudoDialTimeout}
	cc, chans, reqs, err := ssh.NewClientConn(nc, addr, cfg)
	if err != nil {
		nc.Close()
		return err
	}
	_ = nc.SetDeadline(time.Time{})
	client := ssh.NewClient(cc, chans, reqs)
	defer client.Close()
	alive := make(chan struct{})
	defer close(alive)
	go func() { // ends with the run: alive closes, and the deferred client.Close ends a request in flight
		t := time.NewTicker(sudoKeepalive)
		defer t.Stop()
		for {
			select {
			case <-alive:
				return
			case <-t.C:
				if _, _, err := client.SendRequest("keepalive@openssh.com", true, nil); err != nil {
					client.Close()
					return
				}
			}
		}
	}()
	probe, err := client.NewSession()
	if err != nil {
		return err
	}
	withPassword := probe.Run(sudoProbe) != nil
	probe.Close()
	if rctx.Err() != nil {
		return rctx.Err()
	}
	sess, err := client.NewSession()
	if err != nil {
		return err
	}
	defer sess.Close()

	var mu sync.Mutex
	var written int64
	send := func(stdout, stderr []byte) error {
		return stream.Send(&v1.SSHSudoResponse{Stdout: stdout, Stderr: stderr})
	}
	outS := &brokerSink{mu: &mu, red: newSudoRedactor(name, pw), send: send, written: &written, stop: stop}
	errS := &brokerSink{mu: &mu, red: newSudoRedactor(name, pw), send: send, stderr: true, written: &written, stop: stop}
	// The password, then EOF (the session copies the reader and closes the channel's write side); or no input at all.
	if withPassword {
		sess.Stdin = bytes.NewReader(input)
	}
	sess.Stdout, sess.Stderr = outS, errS
	runErr := sess.Run(sudoLine(command, withPassword))
	// As in RunWithSecret: the held-back tail goes out only when the run ended by itself, never after a cut.
	mu.Lock()
	if rctx.Err() == nil {
		_ = outS.emit(outS.red.flush())
		_ = errS.emit(errS.red.flush())
	}
	mu.Unlock()
	return runErr
}

// newSudoRedactor is the broker's redactor for a sudo password, which may be shorter than the forms it keeps: the
// bare value is always replaced.
func newSudoRedactor(name string, pw []byte) *redactor {
	forms := redactForms(pw)
	if v := string(pw); v != "" && !slices.Contains(forms, v) {
		forms = append(forms, v)
	}
	return newRedactorForms(name, forms)
}

// forwardSudo runs the command through the home host and relays its stream, bounded as forwardRun is: the home sends
// its own secrets.run_timeout first, and this host waits that long plus forwardWaitMargin from then on.
func (d *Daemon) forwardSudo(ctx context.Context, h *v1.Host, req *v1.SSHSudoRequest, out *connect.ServerStream[v1.SSHSudoResponse]) error {
	route, token, err := d.hostRoute(h)
	if err != nil {
		return d.knowledgeUnreachable(h, err)
	}
	dctx, dcancel := context.WithTimeout(ctx, 30*time.Second)
	c, err := remote.Dial(dctx, route, token)
	dcancel()
	if err != nil {
		return d.knowledgeUnreachable(h, err)
	}
	defer c.HTTP.CloseIdleConnections()
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// A context deadline cannot be extended: use a cancel and re-arm the timer when the home's timeout arrives.
	var homeWait *time.Timer
	var timedOut atomic.Bool
	defer func() {
		if homeWait != nil {
			homeWait.Stop()
		}
	}()
	arm := func(wait time.Duration) {
		if homeWait != nil {
			homeWait.Stop()
		}
		homeWait = time.AfterFunc(wait, func() {
			timedOut.Store(true)
			cancel()
		})
	}
	arm(d.runTimeout(d.store.Read(ctx)) + forwardWaitMargin)
	st, err := c.Mesh.SSHSudo(cctx, connect.NewRequest(req))
	if err != nil {
		return d.homeErr(h, err)
	}
	defer st.Close()
	for st.Receive() {
		m := st.Msg()
		if m.TimeoutSeconds > 0 && !m.Done && len(m.Stdout) == 0 && len(m.Stderr) == 0 && m.Error == "" {
			arm(time.Duration(m.TimeoutSeconds)*time.Second + forwardWaitMargin)
			continue
		}
		if err := out.Send(m); err != nil {
			return err
		}
	}
	if err := st.Err(); err != nil && !errors.Is(err, io.EOF) {
		if timedOut.Load() {
			return connect.NewError(connect.CodeDeadlineExceeded, errors.New("the home did not finish within its secrets.run_timeout plus a minute"))
		}
		return d.homeErr(h, err)
	}
	d.kstate.seen(d.now())
	return nil
}
