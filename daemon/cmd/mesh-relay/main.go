// Command mesh-relay is the self-hosted relay for agent-mesh. Daemons dial out to --listen (HTTP/WS,
// intended to sit behind nginx-proxy-manager TLS on 443); paired apps connect to --client-listen (raw TCP,
// carrying end-to-end pinned TLS after the MESH2 preamble). The relay never inspects or terminates inner TLS.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/Luisotee/agent-mesh/daemon/internal/fsutil"
	"github.com/Luisotee/agent-mesh/daemon/internal/relay"
)

const (
	tokenEnv       = "AGENT_MESH_RELAY_TOKEN"
	tokenFileEnv   = "AGENT_MESH_RELAY_TOKEN_FILE"
	credentialsEnv = "CREDENTIALS_DIRECTORY"
	credentialName = "relay.token"
)

// inCredentials reports whether path is a file in the unit's systemd credentials directory, where the service
// manager's own group-read mode is expected.
func inCredentials(path string) bool {
	dir := os.Getenv(credentialsEnv)
	if dir == "" {
		return false
	}
	rel, err := filepath.Rel(filepath.Clean(dir), filepath.Clean(path))
	return err == nil && rel != "." && !strings.HasPrefix(rel, "..")
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && st.Mode().IsRegular()
}

func main() {
	listen := flag.String("listen", ":8080", "HTTP/WebSocket listen address for daemon control, dial-back streams, and /healthz")
	clientListen := flag.String("client-listen", ":8443", "raw TCP listen address for native clients (MESH2 preamble, or the old MESH1 line until --no-mesh1, + raw splice); empty disables")
	tokenFile := flag.String("token-file", os.Getenv(tokenFileEnv), "file holding the relay shared secret (mode 0600, or $"+tokenEnv+")")
	genToken := flag.Bool("gen-token", false, "print a fresh random relay secret and exit")
	tlsCert := flag.String("tls-cert", "", "optional TLS certificate for --listen (omit when behind nginx-proxy-manager)")
	tlsKey := flag.String("tls-key", "", "optional TLS private key for --listen")
	maxLife := flag.Duration("max-lifetime", 0, "exit after this long (tests)")
	trustedProxy := flag.String("trusted-proxy", "127.0.0.1/32,::1/128", "comma-separated CIDRs or addresses of reverse proxies in front of --listen whose X-Forwarded-For names the client for the per-source limits (empty: trust none)")
	noMesh1 := flag.Bool("no-mesh1", false, "refuse the old MESH1 preamble, which sends a client token in the clear (only once every app and daemon speaks MESH2)")
	maxStreams := flag.Int("max-streams-per-host", 0, "most streams one host may have open through the relay at once, pending dial-backs and spliced ones together, over both client listeners (default 256, or 64 with --open)")
	webOrigin := flag.String("web-origin", "", "comma-separated browser pages, besides one served from this relay's own host, that may use the browser endpoints (/v1/client/connect, /v1/pair/{id}): host patterns (web.example.com, *.example.com: https pages only, or http on localhost) or full origins (https://web.example.com)")
	open := flag.Bool("open", false, "run without a shared secret: any daemon may register if it proves its key and declares its client tokens, under the --open-mode limits (docs/relay.md, \"Open relay\")")
	maxHosts := flag.Int("max-hosts", 0, "open mode: most live host sessions (default 1000)")
	maxHostsPerSource := flag.Int("max-hosts-per-source", 0, "open mode: most host registrations from one source per minute (default 30)")
	maxPins := flag.Int("max-pins", 0, "open mode: most host ids bound to keys at once (default --max-hosts)")
	idleTimeout := flag.Duration("stream-idle-timeout", 0, "open mode: close a stream with no bytes in either direction for this long (default 30m; negative keeps streams open)")
	hostBandwidth := flag.Int("host-bandwidth", 0, "open mode: sustained MiB/s one host's streams share (default 5; negative removes the cap)")
	hostBurst := flag.Int("host-burst", 0, "open mode: the burst of --host-bandwidth in MiB (default 32)")
	logLevel := flag.String("log-level", "", "log level: info, warn, error or debug (default info, or warn with --open)")
	flag.Parse()

	if *genToken {
		fmt.Println(relay.NewSecret())
		return
	}
	var secret string
	var err error
	if *open {
		// A token is not needed; read one only so NewServer can refuse the mix. An unreadable one is not an open
		// relay's problem.
		secret, _ = loadSecret(*tokenFile)
	} else {
		secret, err = loadSecret(*tokenFile)
		if err != nil {
			fmt.Fprintln(os.Stderr, "mesh-relay:", err)
			os.Exit(2)
		}
	}
	if *maxStreams < 0 {
		fmt.Fprintln(os.Stderr, "mesh-relay: --max-streams-per-host must not be negative")
		os.Exit(2)
	}
	if *maxHosts < 0 || *maxHostsPerSource < 0 || *maxPins < 0 || *hostBurst < 0 {
		fmt.Fprintln(os.Stderr, "mesh-relay: the --max-hosts, --max-hosts-per-source, --max-pins and --host-burst caps must not be negative")
		os.Exit(2)
	}
	if (*tlsCert == "") != (*tlsKey == "") {
		fmt.Fprintln(os.Stderr, "mesh-relay: pass both --tls-cert and --tls-key, or neither")
		os.Exit(2)
	}

	trusted, err := parsePrefixes(*trustedProxy)
	if err != nil {
		fmt.Fprintln(os.Stderr, "mesh-relay: --trusted-proxy:", err)
		os.Exit(2)
	}

	level := slog.LevelInfo
	if *open {
		// An open relay's routine lines (registrations, disconnects) say nothing worth a default log.
		level = slog.LevelWarn
	}
	if *logLevel != "" {
		if err := level.UnmarshalText([]byte(strings.ToLower(*logLevel))); err != nil {
			fmt.Fprintln(os.Stderr, "mesh-relay: --log-level:", err)
			os.Exit(2)
		}
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
	srv, err := relay.NewServer(relay.ServerConfig{Secret: secret, Open: *open, Logger: log, DisableMESH1: *noMesh1,
		TrustedProxies: trusted, WebOrigins: splitList(*webOrigin), MaxStreamsPerHost: *maxStreams, MaxHosts: *maxHosts,
		MaxHostsPerSource: *maxHostsPerSource, MaxPins: *maxPins, StreamIdleTimeout: *idleTimeout,
		HostBandwidth: int64(*hostBandwidth) << 20, HostBurst: int64(*hostBurst) << 20})
	if err != nil {
		fmt.Fprintln(os.Stderr, "mesh-relay:", err)
		os.Exit(1)
	}

	httpLn, err := net.Listen("tcp", *listen)
	if err != nil {
		fmt.Fprintln(os.Stderr, "mesh-relay:", err)
		os.Exit(1)
	}
	var tcpLn net.Listener
	if *clientListen != "" {
		tcpLn, err = net.Listen("tcp", *clientListen)
		if err != nil {
			httpLn.Close()
			fmt.Fprintln(os.Stderr, "mesh-relay:", err)
			os.Exit(1)
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	if *maxLife > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, *maxLife)
		defer cancel()
	}

	httpSrv := &http.Server{Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second}
	errc := make(chan error, 2)
	go func() {
		if *tlsCert != "" {
			errc <- httpSrv.ServeTLS(relay.NoDelayListener(httpLn), *tlsCert, *tlsKey)
			return
		}
		errc <- httpSrv.Serve(relay.NoDelayListener(httpLn))
	}()
	if tcpLn != nil {
		go func() { errc <- srv.ServeClientTCP(ctx, tcpLn) }()
	}
	tcpAddr := ""
	if tcpLn != nil {
		tcpAddr = tcpLn.Addr().String()
	}
	log.Info("mesh-relay serving", "listen", httpLn.Addr().String(), "client_listen", tcpAddr)

	var serveErr error
	select {
	case <-ctx.Done():
	case serveErr = <-errc:
	}

	srv.Close()
	if tcpLn != nil {
		_ = tcpLn.Close()
	}
	sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := httpSrv.Shutdown(sctx); err != nil {
		_ = httpSrv.Close()
	}
	if errors.Is(serveErr, http.ErrServerClosed) {
		serveErr = nil
	}
	if serveErr != nil {
		fmt.Fprintln(os.Stderr, "mesh-relay:", serveErr)
		os.Exit(1)
	}
}

func loadSecret(path string) (string, error) {
	if path != "" {
		if inCredentials(path) {
			return fsutil.ReadCredential(path)
		}
		return fsutil.ReadSecret(path)
	}
	if v := strings.TrimSpace(os.Getenv(tokenEnv)); v != "" {
		return v, nil
	}
	// A systemd unit with `LoadCredential=relay.token:<file>` needs no flag.
	if dir := os.Getenv(credentialsEnv); dir != "" {
		if p := filepath.Join(dir, credentialName); fileExists(p) {
			return fsutil.ReadCredential(p)
		}
	}
	return "", fmt.Errorf("give --token-file, $%s, $%s, or a systemd credential named %s", tokenFileEnv, tokenEnv, credentialName)
}

// parsePrefixes reads a comma-separated list of CIDRs or bare addresses (a bare address is its own /32 or /128).
func parsePrefixes(list string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, f := range strings.Split(list, ",") {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		if strings.Contains(f, "/") {
			p, err := netip.ParsePrefix(f)
			if err != nil {
				return nil, err
			}
			if a := p.Addr(); a.Is4In6() && p.Bits() >= 96 {
				p = netip.PrefixFrom(a.Unmap(), p.Bits()-96) // addresses are matched unmapped (relay.inPrefixes)
			}
			out = append(out, p.Masked())
			continue
		}
		a, err := netip.ParseAddr(f)
		if err != nil {
			return nil, err
		}
		a = a.Unmap()
		out = append(out, netip.PrefixFrom(a, a.BitLen()))
	}
	return out, nil
}

// splitList reads a comma-separated flag, dropping empty items.
func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
