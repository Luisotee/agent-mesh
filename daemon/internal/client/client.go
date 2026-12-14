// Package client dials a host's daemon the way every local caller does (the CLI, hooks, tests): it reads the
// daemon's address from its state dir at call time and sends a bearer token.
package client

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"time"

	"connectrpc.com/connect"

	"github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1/agentmeshv1connect"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/fsutil"
	"github.com/Luisotee/agent-mesh/daemon/internal/statedir"
)

// BaseURL is the URL clients use over the unix socket; the host part is ignored.
const BaseURL = "http://meshd"

// TokenEnv is the environment variable that carries an agent's token.
const TokenEnv = "AGENT_MESH_TOKEN"

// RunDirEnv names the folder of the agent's run, for its plans, reports and tasks.
const RunDirEnv = "AGENT_MESH_RUN_DIR"

// RepoEnv names the repo's main checkout an agent works for (its worktree is a copy of it): OpenCode's edit guard
// refuses a shell command that writes there.
const RepoEnv = "AGENT_MESH_REPO"

// ShareEnv names the folder of the daemon's protocol and skills (`<share>/protocol`, `<share>/skills`), for an
// agent: the protocol file its first doorbell names is under it, and a Claude agent loads the skills from it.
const ShareEnv = "AGENT_MESH_SHARE"

// PluginDirsEnv names the plugin folders an agent's CLI loads, one absolute path per line (the share first,
// then bundled and installed declarative plugins). A plugin loads in Claude Code only when the folder carries
// `.claude-plugin/plugin.json`; a CLI with no such mechanism ignores it.
const PluginDirsEnv = "AGENT_MESH_PLUGIN_DIRS"

// StateEnv names the daemon's state dir.
const StateEnv = "AGENT_MESH_STATE"

// NoGuidanceEnv, when set, keeps the user's own guidance hook (`mesh guidance-hook --user`) silent: meshd sets it on
// its own headless turns that load the user's settings (a compaction of an agent's conversation), which must not get
// the user's guidance as the user's own session would.
const NoGuidanceEnv = "AGENT_MESH_NO_GUIDANCE"

// NoDeviceEnv, when set, marks a process meshd itself spawned for a headless turn (a compaction): it carries no
// agent token, and `mesh` run under it must never fall back to the host's device token, which would act with the
// host owner's full privileges where the agent it compacts for may act only as itself (or not at all).
const NoDeviceEnv = "AGENT_MESH_NO_DEVICE"

// UnixHTTP returns an HTTP client whose every connection goes to a unix socket.
func UnixHTTP(socket string, dialTimeout time.Duration) *http.Client {
	d := net.Dialer{Timeout: dialTimeout}
	return &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return d.DialContext(ctx, "unix", socket)
		},
		MaxIdleConnsPerHost: 4,
	}}
}

// Options tune Dial.
type Options struct {
	// DialTimeout bounds connecting to the socket (default 2 s).
	DialTimeout time.Duration
	// Headers are extra HTTP headers sent on every RPC over the local Unix socket (e.g. adopted agy credentials).
	Headers http.Header
}

// Token picks the caller's token: AGENT_MESH_TOKEN when set (an agent), else the host's device token.
func Token(stateDir string) (string, error) {
	if tok := os.Getenv(TokenEnv); tok != "" {
		return tok, nil
	}
	tok, err := fsutil.ReadSecret(statedir.Paths{Dir: stateDir}.DeviceToken())
	if errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("no %s and no device token in %s: has meshd run there?", TokenEnv, stateDir)
	}
	return tok, err
}

// Conn is a dialled daemon.
type Conn struct {
	HTTP  *http.Client
	Token string
	Mesh  agentmeshv1connect.MeshServiceClient
}

// Dial makes a client for the daemon of a state dir. It reads the socket's path now, not once per process,
// so it follows a restarted daemon.
func Dial(stateDir, token string, opts Options) (*Conn, error) {
	if opts.DialTimeout == 0 {
		opts.DialTimeout = 2 * time.Second
	}
	socket := statedir.Paths{Dir: stateDir}.Socket()
	if info, err := statedir.ReadInfo(stateDir); err == nil && info.Socket != "" {
		socket = info.Socket
	}
	hc := UnixHTTP(socket, opts.DialTimeout)
	interceptors := []connect.Interceptor{auth.ClientToken(token)}
	if len(opts.Headers) > 0 {
		hdr := opts.Headers.Clone()
		interceptors = append(interceptors, connect.UnaryInterceptorFunc(func(next connect.UnaryFunc) connect.UnaryFunc {
			return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
				for k, vals := range hdr {
					if req.Header().Get(k) != "" {
						continue
					}
					for _, v := range vals {
						req.Header().Add(k, v)
					}
				}
				return next(ctx, req)
			}
		}))
	}
	return &Conn{HTTP: hc, Token: token, Mesh: agentmeshv1connect.NewMeshServiceClient(hc, BaseURL,
		connect.WithInterceptors(interceptors...))}, nil
}
