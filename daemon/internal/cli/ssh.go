package cli

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"connectrpc.com/connect"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/client"
	"github.com/Luisotee/agent-mesh/daemon/internal/shellmatch"
)

// `mesh ssh` and `mesh with-host` reach a host of the user's knowledge store with the key the home host keeps: they
// serve a one-shot ssh-agent socket (a 0700 dir, this process's lifetime) that holds no key. It lists the host's
// public key and asks the daemon to sign each authentication, so the private key is never on this machine.

// hostAgent is an ssh-agent with one public key whose signatures come from the daemon.
type hostAgent struct {
	host string
	pub  ssh.PublicKey
	sign func(ctx context.Context, data []byte, flags uint32) (*ssh.Signature, error)
}

var errAgentReadOnly = errors.New("this ssh agent only signs for one host")

func (a *hostAgent) List() ([]*agent.Key, error) {
	return []*agent.Key{{Format: a.pub.Type(), Blob: a.pub.Marshal(), Comment: "agent-mesh " + a.host}}, nil
}

func (a *hostAgent) Sign(key ssh.PublicKey, data []byte) (*ssh.Signature, error) {
	return a.SignWithFlags(key, data, 0)
}

func (a *hostAgent) SignWithFlags(key ssh.PublicKey, data []byte, flags agent.SignatureFlags) (*ssh.Signature, error) {
	if !bytes.Equal(key.Marshal(), a.pub.Marshal()) {
		return nil, errors.New("not the key of " + a.host)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	return a.sign(ctx, data, uint32(flags))
}

func (*hostAgent) Add(agent.AddedKey) error       { return errAgentReadOnly }
func (*hostAgent) Remove(ssh.PublicKey) error     { return errAgentReadOnly }
func (*hostAgent) RemoveAll() error               { return errAgentReadOnly }
func (*hostAgent) Lock([]byte) error              { return errAgentReadOnly }
func (*hostAgent) Unlock([]byte) error            { return errAgentReadOnly }
func (*hostAgent) Signers() ([]ssh.Signer, error) { return nil, errAgentReadOnly }
func (*hostAgent) Extension(string, []byte) ([]byte, error) {
	return nil, agent.ErrExtensionUnsupported
}

// serveHostAgent opens the socket and serves it until stop is called.
func serveHostAgent(a agent.ExtendedAgent) (sock string, stop func(), err error) {
	base := os.Getenv("XDG_RUNTIME_DIR")
	if base != "" {
		base = filepath.Join(base, "agent-mesh")
		if err := os.MkdirAll(base, 0o700); err != nil {
			base = ""
		}
	}
	dir, err := os.MkdirTemp(base, "ssh-")
	if err != nil {
		return "", nil, err
	}
	sock = filepath.Join(dir, "agent.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		os.RemoveAll(dir)
		return "", nil, err
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_ = agent.ServeAgent(a, c)
			}()
		}
	}()
	return sock, func() {
		ln.Close()
		<-done
		os.RemoveAll(dir)
	}, nil
}

// hostConn dials the daemon, asks for the host's public key and returns the agent for it. With breakGlass, only the
// host's break-glass key is used; without, the daemon answers with it by itself when the home can't be reached.
func hostConn(env Env, state, host string, breakGlass bool) (*hostAgent, *v1.SSHPublicKeyResponse, error) {
	conn, err := dialAs(env, state)
	if err != nil {
		return nil, nil, err
	}
	resp, err := conn.Mesh.SSHPublicKey(context.Background(), connect.NewRequest(&v1.SSHPublicKeyRequest{Host: host, BreakGlass: breakGlass}))
	if err != nil {
		return nil, nil, err
	}
	pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(resp.Msg.PublicKey))
	if err != nil {
		return nil, nil, fmt.Errorf("the host's public key: %v", err)
	}
	bg := resp.Msg.BreakGlass
	if bg && !breakGlass {
		fmt.Fprintf(env.Stderr, "mesh: the knowledge home can't be reached: logging in to %s with this host's break-glass key (the user is told)\n", host)
	}
	a := &hostAgent{host: host, pub: pub}
	a.sign = func(ctx context.Context, data []byte, flags uint32) (*ssh.Signature, error) {
		r, err := conn.Mesh.SSHSign(ctx, connect.NewRequest(&v1.SSHSignRequest{Host: host, Key: pub.Marshal(), Data: data, Flags: flags, BreakGlass: bg}))
		if err != nil {
			return nil, err
		}
		return &ssh.Signature{Format: r.Msg.Format, Blob: r.Msg.Blob, Rest: r.Msg.Rest}, nil
	}
	return a, resp.Msg, nil
}

// sshValueFlags are ssh's options that take a value.
const sshValueFlags = "BbcDEeFIiJLlmOoPpQRSWw"

// sshOptions reads the ssh options at the start of args (the words `mesh ssh` passes after the host, which ssh reads
// as options up to the command): local is the first that could run a command on this machine (an -o ProxyCommand,
// LocalCommand, KnownHostsCommand, Include or Match, or an -F config file, which can set any of them), empty when
// none does, and n is how many words they take.
func sshOptions(args []string) (local string, n int) {
	for i := 0; i < len(args); i++ {
		w := args[i]
		if w == "--" {
			return "", i + 1
		}
		if len(w) < 2 || w[0] != '-' {
			return "", i
		}
		for j := 1; j < len(w); j++ {
			if !strings.ContainsRune(sshValueFlags, rune(w[j])) {
				continue
			}
			value := w[j+1:]
			if value == "" && i+1 < len(args) {
				i++
				value = args[i]
			}
			if w[j] == 'F' || w[j] == 'o' && sshLocalOptionRE.MatchString(value) {
				return w[:j+1] + " " + value, i + 1
			}
			break
		}
	}
	return "", len(args)
}

var sshLocalOptionRE = regexp.MustCompile(`(?i)^\s*(?:proxycommand|localcommand|knownhostscommand|include|match)\b`)

// guardLockout refuses a remote command that would stop or restart agent-mesh (or power the host off) unless this
// host's break-glass key for the host logs in right now: `mesh ssh` signs at the home through its relay, so if what
// the command stops does not come back, nothing else gets in. It refuses any command to a host that is this machine
// (the agents' hooks leave `mesh ssh`'s remote command to this check, so nothing reads it for a local stop), and a
// `mesh with-host` command that stops the daemon here: its program runs here, and so does an ssh option's command
// (ProxyCommand…). It refuses a `mesh ssh` given an ssh option that runs a command here (`sshOptions`). It says
// why and returns false when it refuses.
func guardLockout(env Env, name, state, host string, rest []string) bool {
	if name == "with-host" {
		// `mesh with-host` runs its program here, so it is read as a local command (an ssh option's command included).
		if local := shellmatch.MatchLiveDaemonStop(strings.Join(rest, " ")); local != "" {
			fmt.Fprintf(env.Stderr, "mesh %s: refused: this command %s, and %s runs it on this machine, not on %s: every agent here runs under its agent-mesh daemon. Installing or upgrading the live daemon (./install.sh) is the user's or the root's.\n", name, local, name, host)
			return false
		}
	}
	command := rest // the remote command
	if name == "ssh" {
		opt, n := sshOptions(rest)
		if opt != "" {
			fmt.Fprintf(env.Stderr, "mesh %s: refused: the ssh option %q runs a command on this machine, past the agents' hooks; run that command here directly, or connect with `mesh with-host`, which reads it as a local command.\n", name, opt)
			return false
		}
		command = rest[n:]
	}
	conn, cerr := dialAs(env, state)
	// The host is this machine: whatever runs there runs beside the daemon every agent here runs under, and the hooks
	// leave a `mesh ssh` command to this check, so no command is read for a stop: it is refused whole.
	if cerr == nil {
		if pk, perr := conn.Mesh.SSHPublicKey(context.Background(), connect.NewRequest(&v1.SSHPublicKeyRequest{Host: host})); perr == nil && isThisMachine(pk.Msg.Address) {
			fmt.Fprintf(env.Stderr, "mesh %s: refused: %s is this machine (%s): run the command here directly. The agents' hooks read a local command for a stop of the agent-mesh daemon every agent here runs under; `mesh %s` to this machine would go round them.\n", name, host, pk.Msg.Address, name)
			return false
		}
	}
	what := shellmatch.MatchHomeLockout(command)
	if what == "" {
		return true // nothing that stops the host's own daemon
	}
	why := "this host has no break-glass key for it"
	if cerr == nil {
		resp, err := conn.Mesh.CheckBreakGlass(context.Background(), connect.NewRequest(&v1.CheckBreakGlassRequest{Host: host}))
		switch {
		case err == nil && resp.Msg.Home:
			fmt.Fprintf(env.Stderr, "mesh %s: this command %s on %s; this host is the knowledge home, which signs here and not through a relay: going ahead (if it stops this host's own meshd, `mesh ssh` stops here until it is back)\n", name, what, host)
			return true
		case err == nil && resp.Msg.Key.GetOk():
			fmt.Fprintf(env.Stderr, "mesh %s: this command %s on %s; this host's break-glass key for it logs in, so there is a way back: going ahead\n", name, what, host)
			return true
		case err == nil:
			why = "this host's break-glass key for it did not log in just now (" + resp.Msg.Key.GetError() + ")"
		case connect.CodeOf(err) != connect.CodeNotFound:
			why = "its break-glass key could not be checked (" + err.Error() + ")"
		}
	}
	fmt.Fprintf(env.Stderr, "mesh %s: refused: this command %s on %s. `mesh ssh` and `mesh with-host` sign at the knowledge home through its relay, so if what it stops does not come back, nobody gets in again, and %s. "+
		"Make a second way in first: `mesh break-glass add --host %s` (a key this host logs in with on its own), then run it again.\n", name, what, host, why, host)
	return false
}

// isThisMachine says whether an address (an IP or a name) is this machine: a loopback address, one of its
// interfaces' addresses, or its own host name. A name that does not resolve in a few seconds is taken as another host.
func isThisMachine(addr string) bool {
	addr = strings.TrimSpace(strings.Trim(addr, "[]"))
	if addr == "" {
		return false
	}
	if hn, err := os.Hostname(); err == nil && strings.EqualFold(addr, hn) {
		return true
	}
	var ips []net.IP
	if ip := net.ParseIP(addr); ip != nil {
		ips = []net.IP{ip}
	} else {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		found, err := net.DefaultResolver.LookupIP(ctx, "ip", addr)
		if err != nil {
			return false
		}
		ips = found
	}
	own, _ := net.InterfaceAddrs()
	for _, ip := range ips {
		if ip.IsLoopback() || ip.IsUnspecified() {
			return true
		}
		for _, a := range own {
			if n, ok := a.(*net.IPNet); ok && n.IP.Equal(ip) {
				return true
			}
		}
	}
	return false
}

// runChild runs a program with the agent's socket and returns its exit code.
func runChild(env Env, argv, environ []string) int {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = env.Stdin, env.Stdout, env.Stderr
	cmd.Env = environ
	err := cmd.Run()
	var ee *exec.ExitError
	switch {
	case err == nil:
		return ExitOK
	case errors.As(err, &ee):
		if c := ee.ExitCode(); c >= 0 {
			return c
		}
		return ExitError
	default:
		fmt.Fprintln(termSafe{env.Stderr}, "mesh:", err)
		return ExitError
	}
}

func hostFlags(name string, env Env, args []string) (state, host string, breakGlass bool, rest []string, code int, done bool) {
	state, host, _, breakGlass, rest, code, done = hostFlagsBoth(name, env, args)
	return
}

// hostFlagsSudo parses the flags of `mesh ssh`, `mesh ssh-sudo` and `mesh with-host`; `--sudo` is `mesh ssh`'s only.
func hostFlagsSudo(name string, env Env, args []string) (state, host string, sudo bool, rest []string, code int, done bool) {
	state, host, sudo, _, rest, code, done = hostFlagsBoth(name, env, args)
	return
}

// hostFlagsBoth parses the flags of `mesh ssh`, `mesh ssh-sudo` and `mesh with-host`; `--sudo` is `mesh ssh`'s only,
// `--break-glass` that of `mesh ssh` and `mesh with-host`.
func hostFlagsBoth(name string, env Env, args []string) (state, host string, sudo, breakGlass bool, rest []string, code int, done bool) {
	own := args
	for i, a := range args {
		if a == "--" {
			own, rest = args[:i], args[i+1:]
			break
		}
	}
	fs := flag.NewFlagSet("mesh "+name, flag.ContinueOnError)
	st := fs.String("state", DefaultState(env), "the daemon's state dir (or $"+client.StateEnv+")")
	h := fs.String("host", "", "a host of the knowledge store (`mesh knowledge`) that has an ssh key")
	var cmdFlag *string
	var sudoFlag, bgFlag *bool
	if name != "ssh-sudo" {
		bgFlag = fs.Bool("break-glass", false, "log in with this host's own break-glass key for the host (`mesh break-glass add`): refused while the home answers (`mesh break-glass check` tries the key). Without it, it is used by itself when the home can't be reached")
	}
	switch name {
	case "ssh":
		sudoFlag = fs.Bool("sudo", false, "run the command after -- as root with the host's sudo password from the store: the home host connects and gives it to sudo, it never reaches this machine (the command gets no stdin)")
		fs.Usage = func() {
			fmt.Fprintln(fs.Output(), "usage: mesh ssh --host <host> [--sudo] [--] [ssh arguments, e.g. a command to run]\nssh to a host of the knowledge store with the key the home host keeps: this machine never holds it.\nWith --sudo, the command after -- runs as root through the home host, with the host's sudo password from the store.")
			fs.PrintDefaults()
		}
	case "ssh-sudo":
		cmdFlag = fs.String("command", "", "the command, as a shell line (`sh -c`); or give it after --")
		fs.Usage = func() {
			fmt.Fprintln(fs.Output(), "usage: mesh ssh-sudo --host <host> (--command <command> | [--] <command>)\nThe same as mesh ssh --host <host> --sudo -- <command>: runs the command as root through the home host, with the host's sudo password from the store (never on this machine). The command gets no stdin.")
			fs.PrintDefaults()
		}
	default:
		fs.Usage = func() {
			fmt.Fprintln(fs.Output(), "usage: mesh with-host --host <host> [--] <program> [args]\nRuns the program (scp, rsync, git...) with an ssh agent that signs as that host's key; the key is never on this machine.")
			fs.PrintDefaults()
		}
	}
	if code, done := parseHand(fs, own, env); done {
		return "", "", false, false, nil, code, true
	}
	if *h == "" {
		if len(args) > 0 {
			fmt.Fprintf(env.Stderr, "mesh %s: give --host <host> (a host of `mesh knowledge`)\n", name)
		}
		fs.SetOutput(env.Stderr)
		fs.Usage()
		return "", "", false, false, nil, ExitUsage, true
	}
	if fs.NArg() > 0 {
		// What follows the flags without a `--` is the command (`mesh ssh --host h uptime`), as with ssh itself.
		if rest != nil {
			fmt.Fprintf(env.Stderr, "mesh %s: give the command either before or after --, not both\n", name)
			return "", "", false, false, nil, ExitUsage, true
		}
		rest = fs.Args()
	}
	if *st == "" {
		fmt.Fprintln(env.Stderr, "mesh: give --state or $"+client.StateEnv)
		return "", "", false, false, nil, ExitUsage, true
	}
	if cmdFlag != nil && *cmdFlag != "" {
		if len(rest) > 0 {
			fmt.Fprintf(env.Stderr, "mesh %s: give the command either with --command or after --\n", name)
			return "", "", false, false, nil, ExitUsage, true
		}
		rest = []string{*cmdFlag}
	}
	sudo = name == "ssh-sudo" || (sudoFlag != nil && *sudoFlag)
	breakGlass = bgFlag != nil && *bgFlag
	if sudo && breakGlass {
		fmt.Fprintf(env.Stderr, "mesh %s: --sudo runs through the home, --break-glass without it: give one\n", name)
		return "", "", false, false, nil, ExitUsage, true
	}
	return *st, *h, sudo, breakGlass, rest, 0, false
}

func withoutSock(environ []string) []string {
	var out []string
	for _, e := range environ {
		if len(e) >= 14 && e[:14] == "SSH_AUTH_SOCK=" {
			continue
		}
		out = append(out, e)
	}
	return out
}

func envOf(env Env) []string {
	if env.Environ != nil {
		return env.Environ()
	}
	return os.Environ()
}

// helpOfSSHHand turns `help ssh`, `help with-host` and `help ssh-sudo` into the hand-written command asked for
// its usage.
func helpOfSSHHand(args []string) []string {
	if len(args) >= 1 && (args[0] == "ssh" || args[0] == "with-host" || args[0] == "ssh-sudo") {
		return []string{args[0], "-h"}
	}
	return nil
}

// SSH is `mesh ssh`.
func SSH(env Env, args []string) int {
	state, host, sudo, breakGlass, rest, code, done := hostFlagsBoth("ssh", env, args)
	if done {
		return code
	}
	if !guardLockout(env, "ssh", state, host, rest) {
		return ExitError
	}
	if sudo {
		return runSudo(env, "ssh --sudo", state, host, rest)
	}
	a, info, err := hostConn(env, state, host, breakGlass)
	if err != nil {
		fmt.Fprintln(termSafe{env.Stderr}, "mesh ssh:", err)
		return ExitError
	}
	sock, stop, err := serveHostAgent(a)
	if err != nil {
		fmt.Fprintln(termSafe{env.Stderr}, "mesh ssh:", err)
		return ExitError
	}
	defer stop()
	argv := []string{"ssh", "-o", "IdentityAgent=" + sock, "-o", "IdentitiesOnly=no"}
	if info.KnownHost != "" {
		// The break-glass key's host key, as the home checked it when the key was made: nothing else is trusted.
		known := filepath.Join(filepath.Dir(sock), "known_hosts")
		if err := os.WriteFile(known, []byte(info.KnownHost+"\n"), 0o600); err != nil {
			fmt.Fprintln(termSafe{env.Stderr}, "mesh ssh:", err)
			return ExitError
		}
		argv = append(argv, "-o", "UserKnownHostsFile="+known, "-o", "GlobalKnownHostsFile=/dev/null", "-o", "StrictHostKeyChecking=yes")
	}
	if info.Port != 0 {
		argv = append(argv, "-p", strconv.Itoa(int(info.Port)))
	}
	argv = append(argv, "-l", info.User, info.Address)
	argv = append(argv, rest...)
	return runChild(env, argv, append(withoutSock(envOf(env)), "SSH_AUTH_SOCK="+sock))
}

// WithHost is `mesh with-host`.
func WithHost(env Env, args []string) int {
	state, host, breakGlass, rest, code, done := hostFlags("with-host", env, args)
	if done {
		return code
	}
	if len(rest) == 0 {
		fmt.Fprintln(env.Stderr, "mesh with-host: give the program after --")
		return ExitUsage
	}
	if !guardLockout(env, "with-host", state, host, rest) {
		return ExitError
	}
	a, _, err := hostConn(env, state, host, breakGlass)
	if err != nil {
		fmt.Fprintln(termSafe{env.Stderr}, "mesh with-host:", err)
		return ExitError
	}
	sock, stop, err := serveHostAgent(a)
	if err != nil {
		fmt.Fprintln(termSafe{env.Stderr}, "mesh with-host:", err)
		return ExitError
	}
	defer stop()
	return runChild(env, rest, append(withoutSock(envOf(env)), "SSH_AUTH_SOCK="+sock))
}

// SSHSudo is `mesh ssh-sudo`, the registry's name for `mesh ssh --sudo`.
func SSHSudo(env Env, args []string) int {
	state, host, _, rest, code, done := hostFlagsSudo("ssh-sudo", env, args)
	if done {
		return code
	}
	if !guardLockout(env, "ssh-sudo", state, host, rest) {
		return ExitError
	}
	return runSudo(env, "ssh-sudo", state, host, rest)
}

// runSudo sends the command (the words after --, joined by spaces as ssh joins them) to the daemon, which has the home
// host run it as root, and streams the output back. The password is never on this machine.
func runSudo(env Env, name, state, host string, rest []string) int {
	command := strings.Join(rest, " ")
	if strings.TrimSpace(command) == "" {
		fmt.Fprintf(env.Stderr, "mesh %s: give the command after --\n", name)
		return ExitUsage
	}
	conn, err := dialAs(env, state)
	if err != nil {
		fmt.Fprintln(termSafe{env.Stderr}, "mesh:", err)
		return ExitError
	}
	stream, err := conn.Mesh.SSHSudo(context.Background(), connect.NewRequest(&v1.SSHSudoRequest{Host: host, Command: command}))
	if err != nil {
		fmt.Fprintf(termSafe{env.Stderr}, "mesh %s: %v\n", name, err)
		return ExitError
	}
	defer stream.Close()
	code := ExitError
	finished := false
	for stream.Receive() {
		m := stream.Msg()
		if len(m.Stdout) > 0 {
			_, _ = env.Stdout.Write(m.Stdout)
		}
		if len(m.Stderr) > 0 {
			_, _ = env.Stderr.Write(m.Stderr)
		}
		if m.Done {
			finished = true
			if m.Error != "" {
				fmt.Fprintf(termSafe{env.Stderr}, "mesh %s: %s\n", name, m.Error)
			}
			if m.ExitCode >= 0 && m.ExitCode < 256 {
				code = int(m.ExitCode)
			}
		}
	}
	if err := stream.Err(); err != nil && !errors.Is(err, io.EOF) {
		fmt.Fprintf(termSafe{env.Stderr}, "mesh %s: %v\n", name, err)
		return ExitError
	}
	if !finished {
		fmt.Fprintf(env.Stderr, "mesh %s: the stream ended before the command finished\n", name)
		return ExitError
	}
	return code
}
