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
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"connectrpc.com/connect"
	"golang.org/x/crypto/nacl/box"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/proc"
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
		add(reverseStr(string(f)))
		add(url.QueryEscape(string(f)))
		add(url.PathEscape(string(f)))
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

// reverseStr reverses s (the cheap extra form of a value a program may print).
func reverseStr(s string) string {
	r := []rune(s)
	for i, j := 0, len(r)-1; i < j; i, j = i+1, j-1 {
		r[i], r[j] = r[j], r[i]
	}
	return string(r)
}

// newRedactorForms replaces each form (longest first) by `[secret:<name>]`.
func newRedactorForms(name string, forms []string) *redactor {
	slices.SortFunc(forms, func(a, b string) int { return len(b) - len(a) })
	args := make([]string, 0, len(forms))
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
// home it is forwarded, unless the secret's run_on names this host and the program is allowed: then it runs here,
// with the value released per run, sealed to a one-run key. The program runs at the home from a scratch dir of its
// own, or here in the caller's working directory.
func (d *Daemon) RunWithSecret(ctx context.Context, req *connect.Request[v1.RunWithSecretRequest], stream *connect.ServerStream[v1.RunWithSecretResponse]) error {
	m := req.Msg
	r := d.store.Read(ctx)
	who, err := d.secretCaller(ctx, r, false, m.Kind, m.OnBehalfOf)
	if err != nil {
		return err
	}
	name := strings.TrimSpace(m.Name)
	local, ref, err := d.homeFor(ctx, r)
	if err != nil {
		return err
	}
	if !local && ref.held == nil {
		if run, ok, ferr := d.localSecretRun(ctx, r, who, name, m); ferr != nil {
			return ferr
		} else if ok {
			return d.runBrokered(ctx, stream, *run, who)
		}
		return d.forwardRun(ctx, ref, &v1.RunWithSecretRequest{Name: name, Argv: m.Argv, OnBehalfOf: who.name, Kind: who.kind, Inputs: m.Inputs, Dir: m.Dir}, stream)
	}
	if !local {
		return d.forwardRun(ctx, ref, &v1.RunWithSecretRequest{Name: name, Argv: m.Argv, OnBehalfOf: who.name, Kind: who.kind, Inputs: m.Inputs, Dir: m.Dir}, stream)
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
	if info.InjectAs == "" {
		return failedPrecondition("nothing may use %s yet: a device on the home host sets the programs and the variable (`mesh secret policy --name %s --allow <absolute path> --inject-as <VARIABLE>`)", name, name)
	}
	// The program is named by its absolute path, never looked up on the caller's PATH or cwd, and must be listed
	// or granted for the home itself (an approval grants the exact (program, home, scratch) pair).
	prog := m.Argv[0]
	if !filepath.IsAbs(prog) {
		return denied("%q may not be run with %s: write the absolute path", prog, name)
	}
	broad := slices.Contains(info.Allow, prog)
	granted := grantMatches(info.Grants, prog, d.daemonID, "")
	if !broad && !granted {
		g, err := releasedGrant(ctx, info.Grants, prog, "", d.daemonID)
		if err != nil {
			return err
		}
		granted = g != nil
	}
	if !broad && !granted {
		if len(info.Allow) == 0 && len(info.Grants) == 0 {
			return failedPrecondition("nothing may use %s yet: a device on the home host sets the programs and the variable (`mesh secret policy --name %s --allow <absolute path> --inject-as <VARIABLE>`)", name, name)
		}
		return denied("%q may not be run with %s: the allowed programs are %s (write the absolute path)", prog, name, strings.Join(info.Allow, ", "))
	}
	d.leaseUsedBy(ctx, who, "secret run "+name+": "+prog)
	if granted {
		d.touchGrant(ctx, name, prog, d.daemonID, "")
	}
	for _, a := range m.Argv {
		if strings.ContainsRune(a, 0) {
			return invalid("an argument holds a NUL byte")
		}
	}
	return d.runBrokered(ctx, stream, brokerRun{name: name, prog: prog, argv: m.Argv, inputs: m.Inputs,
		kind: info.Kind, injectAs: info.InjectAs, env: info.Env, value: value,
		dir: "", timeout: d.runTimeout(r), path: "/usr/local/bin:/usr/bin:/bin"}, who)
}

// localSecretRun fetches the secret's policy and value from the home and builds a local run, when the secret's
// exact (program, host, dir) pair is approved for this host (or the user's own broad allow+run_on policy covers it).
// It returns ok=false when the run must be forwarded to the home instead. A lease never runs locally: its host is
// not owned and could never receive the value. The program gets this host's own PATH (an --agent-env PATH when
// set, else the login PATH meshd resolved at startup): the program's own directory is never prepended to it, and
// files in the working directory may configure the program (a wrapper running git, for example), so the user
// approves the directory with the request. A policy env still may not set PATH or HOME.
func (d *Daemon) localSecretRun(ctx context.Context, r store.Reader, who kcaller, name string, m *v1.RunWithSecretRequest) (*brokerRun, bool, error) {
	if len(m.Argv) == 0 || len(m.Argv) > brokerMaxArgv {
		return nil, false, invalid("give the program and its arguments after --")
	}
	prog := m.Argv[0]
	if !filepath.IsAbs(prog) {
		// The home refuses a relative program; forward so the error stays the home's.
		return nil, false, nil
	}
	dir, err := cleanSecretDir(m.Dir)
	if err != nil {
		return nil, false, err
	}
	var info *v1.SecretInfo
	_, ferr := d.withHome(ctx, r, func(ctx context.Context, c *remote.Client) error {
		resp, err := c.Mesh.ListSecrets(ctx, connect.NewRequest(&v1.ListSecretsRequest{Name: name, Kind: who.kind}))
		if err != nil {
			return err
		}
		if len(resp.Msg.Secrets) > 0 {
			info = resp.Msg.Secrets[0]
		}
		return nil
	})
	if ferr != nil {
		return nil, false, ferr
	}
	if info == nil {
		return nil, false, nil
	}
	if !kindAllowed(info.Kinds, who.kind) {
		return nil, false, nil
	}
	// The home is asked for what this host was approved: the exact pair, or released code this host checked.
	relReq := &v1.ReleaseSecretRequest{Name: name, Program: prog, OnBehalfOf: who.name, Kind: who.kind, Dir: dir}
	broad := slices.Contains(info.Allow, prog) && slices.Contains(info.RunOn, d.daemonID)
	if !broad && !grantMatches(info.Grants, prog, d.daemonID, dir) {
		g, err := releasedGrant(ctx, info.Grants, prog, dir, d.daemonID)
		if err != nil || g == nil {
			return nil, false, err
		}
		relReq.Program, relReq.Dir, relReq.Repo, relReq.Branch = g.Program, "", g.Repo, g.Branch
	}
	if info.Kind == "ssh_key" || info.Kind == "sudo" {
		return nil, false, nil
	}
	if info.InjectAs == "" {
		return nil, false, nil
	}
	pub, priv, err := box.GenerateKey(rand.Reader)
	if err != nil {
		return nil, false, err
	}
	var rel *v1.ReleaseSecretResponse
	_, ferr = d.withHome(ctx, r, func(ctx context.Context, c *remote.Client) error {
		relReq.RecipientKey = pub[:]
		resp, err := c.Mesh.ReleaseSecret(ctx, connect.NewRequest(relReq))
		if err != nil {
			return err
		}
		rel = resp.Msg
		return nil
	})
	if ferr != nil {
		wipeBytes(pub[:])
		wipeBytes(priv[:])
		return nil, false, ferr
	}
	plain, ok := box.OpenAnonymous(nil, rel.SealedValue, pub, priv)
	wipeBytes(rel.SealedValue)
	wipeBytes(pub[:])
	wipeBytes(priv[:])
	if !ok {
		return nil, false, errors.New("the home's answer did not open")
	}
	d.leaseUsedBy(ctx, who, "secret run "+name+": "+prog)
	return &brokerRun{name: name, prog: prog, argv: m.Argv, inputs: m.Inputs,
		kind: rel.Kind, injectAs: rel.InjectAs, env: rel.Env, value: secretValue{b: plain},
		dir: dir, timeout: d.runTimeout(r), path: d.secretHostPath(), remote: true}, true, nil
}

// secretHostPath is the PATH a program run with a secret on this host gets: the explicit --agent-env PATH when
// set, else the login PATH meshd resolved at startup (Config.LoginPath), else the fixed system PATH. It is the
// daemon's own configuration, never the secret's policy env (PATH is in envForbidden) or the caller's env.
// Relative entries are dropped, so a file in the approved working directory (a `.` or `bin` entry would name
// it) cannot shadow a tool the approved program runs and receive the secret.
func (d *Daemon) secretHostPath() string {
	if p := cleanSecretPath(d.cfg.Agents.Env["PATH"]); p != "" {
		return p
	}
	if p := cleanSecretPath(d.cfg.LoginPath); p != "" {
		return p
	}
	return "/usr/local/bin:/usr/bin:/bin"
}

// cleanSecretPath keeps only the absolute entries of a PATH, de-duplicated; empty when none remain.
func cleanSecretPath(p string) string {
	var out []string
	seen := map[string]bool{}
	for _, e := range filepath.SplitList(p) {
		e = strings.TrimSpace(e)
		if e == "" || !filepath.IsAbs(e) || seen[e] {
			continue
		}
		seen[e] = true
		out = append(out, e)
	}
	return strings.Join(out, string(os.PathListSeparator))
}

// brokerRun is one program run with a secret: the value stays in the run's goroutine and is wiped at the end.
type brokerRun struct {
	name     string
	prog     string
	argv     []string
	inputs   []*v1.SecretInput
	kind     string
	injectAs string
	env      []string
	value    secretValue
	dir      string // the working directory; empty means the scratch dir
	timeout  time.Duration
	path     string // the PATH the program gets
	remote   bool   // a run on a host the secret may run on: the home already recorded the use at release
}

// runBrokered runs the program with the secret and streams its redacted output. The home calls it with dir "" (the
// scratch, as before) and no path prefix; a host the secret may run on calls it with the caller's working directory.
func (d *Daemon) runBrokered(ctx context.Context, stream *connect.ServerStream[v1.RunWithSecretResponse], run brokerRun, who kcaller) error {
	name, prog, value := run.name, run.prog, run.value
	defer value.wipe()
	for _, a := range run.argv {
		if strings.ContainsRune(a, 0) {
			return invalid("an argument holds a NUL byte")
		}
	}
	timeout := run.timeout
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
	dir := scratch
	if run.dir != "" {
		if !filepath.IsAbs(run.dir) {
			return invalid("the working directory must be absolute")
		}
		if fi, serr := os.Stat(run.dir); serr != nil || !fi.IsDir() {
			return invalid("the working directory %q does not exist", run.dir)
		}
		dir = run.dir
	}
	path := run.path
	if path == "" {
		path = "/usr/local/bin:/usr/bin:/bin"
	}
	env := []string{"HOME=" + scratch, "PATH=" + path, "LANG=C.UTF-8", "TZ=UTC", "TMPDIR=" + scratch}
	if len(run.inputs) > 0 {
		in := filepath.Join(scratch, brokerInputsDir)
		if err := os.Mkdir(in, 0o700); err != nil {
			return err
		}
		if err := writeInputs(in, run.inputs); err != nil {
			return err
		}
		paths := make([]string, 0, len(run.inputs))
		for _, f := range run.inputs {
			paths = append(paths, filepath.Join(in, strings.TrimSpace(f.GetName())))
		}
		env = append(env, brokerInputsEnv+"="+strings.Join(paths, "\n"))
	}
	env = append(env, run.env...)
	switch run.kind {
	case "file":
		p := filepath.Join(scratch, "secret")
		if err := os.WriteFile(p, value.expose(), 0o600); err != nil {
			return err
		}
		env = append(env, run.injectAs+"="+p)
	default:
		env = append(env, run.injectAs+"="+string(value.expose()))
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
	cmd := exec.CommandContext(rctx, prog, run.argv[1:]...)
	cmd.Env = env
	cmd.Dir = dir
	group := proc.Isolate(cmd, false)
	defer group.Close()
	cmd.Cancel = group.Kill
	cmd.WaitDelay = 2 * time.Second

	var mu sync.Mutex
	var written int64
	send := func(stdout, stderr []byte) error {
		return stream.Send(&v1.RunWithSecretResponse{Stdout: stdout, Stderr: stderr})
	}
	outS := &brokerSink{mu: &mu, red: newRedactor(name, value.expose()), send: send, written: &written, stop: stop}
	errS := &brokerSink{mu: &mu, red: newRedactor(name, value.expose()), send: send, stderr: true, written: &written, stop: stop}
	cmd.Stdout, cmd.Stderr = outS, errS

	// The home recorded the use at release for a remote run, and it holds no SecretInfo here.
	if !run.remote {
		d.touchSecret(ctx, name, who.name)
	}
	d.log.Info("secret used", "secret", name, "by", who.name, "program", prog)
	runErr := cmd.Start()
	if runErr == nil {
		group.Started()
		runErr = cmd.Wait()
	}
	// A program that left a child behind (a daemon, `docker run -d`) must not keep the secret in its environment: the
	// group dies with the run. A child holding the output open makes Run return ErrWaitDelay after the program itself
	// exited with success (a nonzero exit comes back as an ExitError), so it is not a failure to run. The group kill
	// follows the reaping of the leader: a pid reused by another group leader in that instant would be hit, which
	// needs a pid wrap and an empty group, and cmd.Cancel has the same shape.
	_ = group.Kill()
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
func (d *Daemon) forwardRun(ctx context.Context, h homeRef, req *v1.RunWithSecretRequest, out *connect.ServerStream[v1.RunWithSecretResponse]) error {
	dctx, dcancel := context.WithTimeout(ctx, 30*time.Second)
	c, err := d.dialHome(dctx, h)
	dcancel()
	if err != nil {
		return err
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
		return d.homeRefErr(h, err)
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
		return d.homeRefErr(h, err)
	}
	d.homeRefSeen(h)
	return nil
}

func (d *Daemon) homeErr(h *v1.Host, err error) error {
	var ce *connect.Error
	if errors.As(err, &ce) && (ce.Code() == connect.CodeUnavailable || ce.Code() == connect.CodeDeadlineExceeded) {
		return d.knowledgeUnreachable(h, err)
	}
	return err
}
