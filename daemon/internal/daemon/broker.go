package daemon

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/remote"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

// The broker runs a program with a secret on the home host and streams back its output with the value replaced by
// `[secret:<name>]`. What it guards, and what it does not (an allowlisted program that is steered into printing a
// transformed value), is in README.md ("Knowledge and secrets").

const (
	brokerMaxOutput   = 8 << 20 // bytes of output streamed before the program is stopped
	brokerChunk       = 32 << 10
	brokerMaxArgv     = 256
	brokerInputMax    = 1 << 20             // bytes of one input file written into the input dir
	brokerInputsMax   = 8 << 20             // bytes of all of a run's input files
	brokerInputsCount = 8                   // input files in all
	brokerInputsDir   = "in"                // the input directory under the scratch dir
	brokerInputsEnv   = "AGENT_MESH_INPUTS" // the environment variable holding their absolute paths
)

// redactor replaces a secret and its common encodings in a byte stream, across chunk boundaries.
type redactor struct {
	rep     *strings.Replacer
	hold    int
	pending []byte
}

// redactForms are the byte strings that stand for a value: itself, its trimmed form, its base64 and hex forms and,
// for a multi-line value (a PEM key), each of its lines and the JSON-escaped form.
func redactForms(value []byte) []string {
	seen := map[string]bool{}
	var out []string
	add := func(s string) {
		if len(s) >= 6 && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	forms := [][]byte{value, bytes.TrimSpace(value)}
	for _, f := range forms {
		add(string(f))
		add(base64.StdEncoding.EncodeToString(f))
		add(base64.RawStdEncoding.EncodeToString(f))
		add(base64.URLEncoding.EncodeToString(f))
		add(base64.RawURLEncoding.EncodeToString(f))
		add(hex.EncodeToString(f))
		add(strings.ToUpper(hex.EncodeToString(f)))
		add(jsonInner(string(f)))
	}
	if bytes.ContainsRune(value, '\n') {
		for _, l := range strings.Split(string(value), "\n") {
			l = strings.TrimSpace(l)
			if strings.HasPrefix(l, "-----") {
				continue
			}
			add(l)
			add(base64.StdEncoding.EncodeToString([]byte(l)))
		}
	}
	slices.SortFunc(out, func(a, b string) int { return len(b) - len(a) })
	return out
}

func newRedactor(name string, value []byte) *redactor {
	return newRedactorForms(name, redactForms(value))
}

// newRedactorForms replaces each form (longest first) by `[secret:<name>]`.
func newRedactorForms(name string, forms []string) *redactor {
	slices.SortFunc(forms, func(a, b string) int { return len(b) - len(a) })
	args := make([]string, 0, 2*len(forms))
	hold := 0
	for _, f := range forms {
		args = append(args, f, "[secret:"+name+"]")
		hold = max(hold, len(f))
	}
	return &redactor{rep: strings.NewReplacer(args...), hold: hold}
}

// write takes a chunk and returns what is safe to send now: all but the last bytes, which could start a form that
// the next chunk completes.
func (r *redactor) write(p []byte) []byte {
	buf := append(r.pending, p...)
	s := r.rep.Replace(string(buf))
	keep := min(max(r.hold-1, 0), len(s))
	r.pending = []byte(s[len(s)-keep:])
	return []byte(s[:len(s)-keep])
}

func (r *redactor) flush() []byte {
	out := []byte(r.rep.Replace(string(r.pending)))
	r.pending = nil
	return out
}

// brokerSink streams one of the child's outputs, redacted, in order, to the response stream.
type brokerSink struct {
	mu      *sync.Mutex
	red     *redactor
	send    func(stdout, stderr []byte) error
	stderr  bool
	written *int64
	stop    func(error)
}

func (s *brokerSink) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	*s.written += int64(len(p))
	if *s.written > brokerMaxOutput {
		s.stop(fmt.Errorf("the program printed more than %d MiB: stopped", brokerMaxOutput>>20))
		return len(p), nil
	}
	return len(p), s.emit(s.red.write(p))
}

func (s *brokerSink) emit(b []byte) error {
	for len(b) > 0 {
		n := min(len(b), brokerChunk)
		var err error
		if s.stderr {
			err = s.send(nil, b[:n])
		} else {
			err = s.send(b[:n], nil)
		}
		if err != nil {
			s.stop(err)
			return nil
		}
		b = b[n:]
	}
	return nil
}

// RunWithSecret runs an allowlisted program with a secret and streams its redacted output. On a host that is not the
// home it is forwarded: the program runs at the home, from a scratch dir of its own.
func (d *Daemon) RunWithSecret(ctx context.Context, req *connect.Request[v1.RunWithSecretRequest], stream *connect.ServerStream[v1.RunWithSecretResponse]) error {
	m := req.Msg
	r := d.store.Read(ctx)
	who, err := d.secretCaller(ctx, r, false, m.Kind, m.OnBehalfOf)
	if err != nil {
		return err
	}
	name := strings.TrimSpace(m.Name)
	local, h, err := d.knowledgeHome(r)
	if err != nil {
		return err
	}
	if !local {
		return d.forwardRun(ctx, h, &v1.RunWithSecretRequest{Name: name, Argv: m.Argv, OnBehalfOf: who.name, Kind: who.kind, Inputs: m.Inputs}, stream)
	}
	if len(m.Argv) == 0 || len(m.Argv) > brokerMaxArgv {
		return invalid("give the program and its arguments after --")
	}
	info, value, err := d.openSecret(r, name)
	if err != nil {
		return err
	}
	defer value.wipe()
	if info.Kind == "ssh_key" {
		return invalid("%s is an ssh key: use `mesh ssh <host>`", name)
	}
	if info.Kind == "sudo" {
		return invalid("%s is a sudo password: use `mesh ssh --host <host> --sudo -- <command>`", name)
	}
	if !kindAllowed(info.Kinds, who.kind) {
		return denied("the secret %s is not for this kind of agent", name)
	}
	if len(info.Allow) == 0 || info.InjectAs == "" {
		return failedPrecondition("nothing may use %s yet: a device on the home host sets the programs and the variable (`mesh secret policy --name %s --allow <absolute path> --inject-as <VARIABLE>`)", name, name)
	}
	// The program is named by its absolute path, never looked up on the caller's PATH or cwd, and must be listed.
	prog := m.Argv[0]
	if !filepath.IsAbs(prog) || !slices.Contains(info.Allow, prog) {
		return denied("%q may not be run with %s: the allowed programs are %s (write the absolute path)", prog, name, strings.Join(info.Allow, ", "))
	}
	for _, a := range m.Argv {
		if strings.ContainsRune(a, 0) {
			return invalid("an argument holds a NUL byte")
		}
	}
	timeout := d.runTimeout(r)
	// The home's own timeout goes first: a host that forwards the run waits that long plus a margin, not its own
	// (a home with a longer timeout must not be cut early by the caller).
	if err := stream.Send(&v1.RunWithSecretResponse{TimeoutSeconds: int32(timeout / time.Second)}); err != nil {
		return err
	}

	scratch, err := d.newScratch()
	if err != nil {
		return err
	}
	defer os.RemoveAll(scratch)
	env := []string{"HOME=" + scratch, "PATH=/usr/local/bin:/usr/bin:/bin", "LANG=C.UTF-8", "TZ=UTC", "TMPDIR=" + scratch}
	if len(m.Inputs) > 0 {
		in := filepath.Join(scratch, brokerInputsDir)
		if err := os.Mkdir(in, 0o700); err != nil {
			return err
		}
		if err := writeInputs(in, m.Inputs); err != nil {
			return err
		}
		paths := make([]string, 0, len(m.Inputs))
		for _, f := range m.Inputs {
			paths = append(paths, filepath.Join(in, strings.TrimSpace(f.GetName())))
		}
		env = append(env, brokerInputsEnv+"="+strings.Join(paths, "\n"))
	}
	env = append(env, info.Env...)
	switch info.Kind {
	case "file":
		p := filepath.Join(scratch, "secret")
		if err := os.WriteFile(p, value.expose(), 0o600); err != nil {
			return err
		}
		env = append(env, info.InjectAs+"="+p)
	default:
		env = append(env, info.InjectAs+"="+string(value.expose()))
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
	cmd := exec.CommandContext(rctx, prog, m.Argv[1:]...)
	cmd.Env = env
	cmd.Dir = scratch
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 2 * time.Second

	var mu sync.Mutex
	var written int64
	send := func(stdout, stderr []byte) error {
		return stream.Send(&v1.RunWithSecretResponse{Stdout: stdout, Stderr: stderr})
	}
	outS := &brokerSink{mu: &mu, red: newRedactor(name, value.expose()), send: send, written: &written, stop: stop}
	errS := &brokerSink{mu: &mu, red: newRedactor(name, value.expose()), send: send, stderr: true, written: &written, stop: stop}
	cmd.Stdout, cmd.Stderr = outS, errS

	d.touchSecret(ctx, name, who.name)
	d.log.Info("secret used", "secret", name, "by", who.name, "program", prog)
	runErr := cmd.Run()
	// A program that left a child behind (a daemon, `docker run -d`) must not keep the secret in its environment: the
	// group dies with the run. A child holding the output open makes Run return ErrWaitDelay after the program itself
	// exited with success (a nonzero exit comes back as an ExitError), so it is not a failure to run. The group kill
	// follows the reaping of the leader: a pid reused by another group leader in that instant would be hit, which
	// needs a pid wrap and an empty group, and cmd.Cancel has the same shape.
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	if errors.Is(runErr, exec.ErrWaitDelay) {
		runErr = nil
	}

	// The held-back tail goes out only when the program ended by itself: a run the broker cut (output cap, timeout, a
	// cancelled caller) may end in the middle of the value, and the tail would then be a prefix of it.
	stopMu.Lock()
	cut := stopErr != nil || rctx.Err() != nil
	stopMu.Unlock()
	mu.Lock()
	if !cut {
		_ = outS.emit(outS.red.flush())
		_ = errS.emit(errS.red.flush())
	}
	mu.Unlock()
	done := &v1.RunWithSecretResponse{Done: true}
	var ee *exec.ExitError
	switch {
	case runErr == nil:
	case errors.As(runErr, &ee):
		done.ExitCode = int32(ee.ExitCode())
	default:
		done.ExitCode = -1
		done.Error = "could not run " + prog + ": " + redactText(runErr.Error(), value.expose(), name)
	}
	stopMu.Lock()
	se := stopErr
	stopMu.Unlock()
	switch {
	case se != nil:
		done.ExitCode, done.Error = -1, se.Error()
	case errors.Is(rctx.Err(), context.DeadlineExceeded):
		done.ExitCode, done.Error = -1, fmt.Sprintf("stopped after %s (secrets.run_timeout)", timeout)
	}
	return stream.Send(done)
}

func redactText(s string, value []byte, name string) string {
	return newRedactor(name, value).rep.Replace(s)
}

// writeInputs writes a run's input files into the input directory under its scratch dir, each 0600; AGENT_MESH_INPUTS
// gives the program their absolute paths there (it is neither the program's HOME nor its working directory, so an input
// cannot configure it by being read from either). They are bounded in size and count; an empty or unsafe name is refused.
func writeInputs(dir string, inputs []*v1.SecretInput) error {
	if len(inputs) > brokerInputsCount {
		return invalid("a run takes at most %d input files", brokerInputsCount)
	}
	seen := map[string]bool{}
	var total int
	for _, in := range inputs {
		name := strings.TrimSpace(in.GetName())
		if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\") || strings.ContainsFunc(name, unicode.IsControl) {
			return invalid("an input file needs a base name of its own, not %q", in.GetName())
		}
		if seen[name] {
			return invalid("two input files are named %q", name)
		}
		seen[name] = true
		if len(in.Content) > brokerInputMax {
			return invalid("the input file %q is over %d bytes", name, brokerInputMax)
		}
		total += len(in.Content)
		if total > brokerInputsMax {
			return invalid("the input files are over %d bytes together", brokerInputsMax)
		}
		if err := os.WriteFile(filepath.Join(dir, name), in.Content, 0o600); err != nil {
			return err
		}
	}
	return nil
}

// newScratch makes a private dir for one run, under the state dir.
func (d *Daemon) newScratch() (string, error) {
	base := d.paths.SecretsRun()
	if err := os.MkdirAll(base, 0o700); err != nil {
		return "", err
	}
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	p := filepath.Join(base, hex.EncodeToString(b))
	if err := os.Mkdir(p, 0o700); err != nil {
		return "", err
	}
	return p, nil
}

// runTimeout is secrets.run_timeout: how long a program run with a secret, or a sudo command, may take.
func (d *Daemon) runTimeout(r store.Reader) time.Duration {
	if v, err := d.Setting(r, "secrets.run_timeout"); err == nil {
		if s, ok := v.(float64); ok && s > 0 {
			return time.Duration(s * float64(time.Second))
		}
	}
	return 10 * time.Minute
}

// forwardWaitMargin is how much longer than its own secrets.run_timeout a host waits for a run it forwarded to the
// home: the home stops the program at its timeout and answers, so a live link always ends first.
const forwardWaitMargin = time.Minute

// forwardRun runs the program at the home host and relays its stream. The home stops the program at its own
// secrets.run_timeout and sends that timeout first, so this host waits that long plus forwardWaitMargin; until that
// first message arrives this host's own timeout is the bound. A cancelled caller cancels the relay and so the program.
// A link that dies mid-run is caught by the transport's HTTP/2 health check.
func (d *Daemon) forwardRun(ctx context.Context, h *v1.Host, req *v1.RunWithSecretRequest, out *connect.ServerStream[v1.RunWithSecretResponse]) error {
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
	st, err := c.Mesh.RunWithSecret(cctx, connect.NewRequest(req))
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

func (d *Daemon) homeErr(h *v1.Host, err error) error {
	var ce *connect.Error
	if errors.As(err, &ce) && (ce.Code() == connect.CodeUnavailable || ce.Code() == connect.CodeDeadlineExceeded) {
		return d.knowledgeUnreachable(h, err)
	}
	return err
}
