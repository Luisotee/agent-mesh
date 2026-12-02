package cli

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"

	"connectrpc.com/connect"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/client"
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

// hostConn dials the daemon, asks for the host's public key and returns the agent for it.
func hostConn(env Env, state, host string) (*hostAgent, *v1.SSHPublicKeyResponse, error) {
	conn, err := dialAs(env, state)
	if err != nil {
		return nil, nil, err
	}
	resp, err := conn.Mesh.SSHPublicKey(context.Background(), connect.NewRequest(&v1.SSHPublicKeyRequest{Host: host}))
	if err != nil {
		return nil, nil, err
	}
	pub, _, _, _, err := ssh.ParseAuthorizedKey([]byte(resp.Msg.PublicKey))
	if err != nil {
		return nil, nil, fmt.Errorf("the host's public key: %v", err)
	}
	a := &hostAgent{host: host, pub: pub}
	a.sign = func(ctx context.Context, data []byte, flags uint32) (*ssh.Signature, error) {
		r, err := conn.Mesh.SSHSign(ctx, connect.NewRequest(&v1.SSHSignRequest{Host: host, Key: pub.Marshal(), Data: data, Flags: flags}))
		if err != nil {
			return nil, err
		}
		return &ssh.Signature{Format: r.Msg.Format, Blob: r.Msg.Blob, Rest: r.Msg.Rest}, nil
	}
	return a, resp.Msg, nil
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
		fmt.Fprintln(env.Stderr, "mesh:", err)
		return ExitError
	}
}

func hostFlags(name string, env Env, args []string) (state, host string, rest []string, code int, done bool) {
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
	if name == "ssh" {
		fs.Usage = func() {
			fmt.Fprintln(fs.Output(), "usage: mesh ssh --host <host> [-- ssh arguments, e.g. a command to run]\nssh to a host of the knowledge store with the key the home host keeps: this machine never holds it.")
			fs.PrintDefaults()
		}
	} else {
		fs.Usage = func() {
			fmt.Fprintln(fs.Output(), "usage: mesh with-host --host <host> -- <program> [args]\nRuns the program (scp, rsync, git...) with an ssh agent that signs as that host's key; the key is never on this machine.")
			fs.PrintDefaults()
		}
	}
	if code, done := parseHand(fs, own, env); done {
		return "", "", nil, code, true
	}
	if fs.NArg() > 0 || *h == "" {
		fmt.Fprintf(env.Stderr, "mesh %s: give --host (mesh help %s)\n", name, name)
		return "", "", nil, ExitUsage, true
	}
	if *st == "" {
		fmt.Fprintln(env.Stderr, "mesh: give --state or $"+client.StateEnv)
		return "", "", nil, ExitUsage, true
	}
	return *st, *h, rest, 0, false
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

// SSH is `mesh ssh`.
func SSH(env Env, args []string) int {
	state, host, rest, code, done := hostFlags("ssh", env, args)
	if done {
		return code
	}
	a, info, err := hostConn(env, state, host)
	if err != nil {
		fmt.Fprintln(env.Stderr, "mesh ssh:", err)
		return ExitError
	}
	sock, stop, err := serveHostAgent(a)
	if err != nil {
		fmt.Fprintln(env.Stderr, "mesh ssh:", err)
		return ExitError
	}
	defer stop()
	argv := []string{"ssh", "-o", "IdentityAgent=" + sock, "-o", "IdentitiesOnly=no"}
	if info.Port != 0 {
		argv = append(argv, "-p", strconv.Itoa(int(info.Port)))
	}
	argv = append(argv, "-l", info.User, info.Address)
	argv = append(argv, rest...)
	return runChild(env, argv, append(withoutSock(envOf(env)), "SSH_AUTH_SOCK="+sock))
}

// WithHost is `mesh with-host`.
func WithHost(env Env, args []string) int {
	state, host, rest, code, done := hostFlags("with-host", env, args)
	if done {
		return code
	}
	if len(rest) == 0 {
		fmt.Fprintln(env.Stderr, "mesh with-host: give the program after --")
		return ExitUsage
	}
	a, _, err := hostConn(env, state, host)
	if err != nil {
		fmt.Fprintln(env.Stderr, "mesh with-host:", err)
		return ExitError
	}
	sock, stop, err := serveHostAgent(a)
	if err != nil {
		fmt.Fprintln(env.Stderr, "mesh with-host:", err)
		return ExitError
	}
	defer stop()
	return runChild(env, rest, append(withoutSock(envOf(env)), "SSH_AUTH_SOCK="+sock))
}
