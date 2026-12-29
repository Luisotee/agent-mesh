// Command meshd is agent-mesh's host daemon.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/Luisotee/agent-mesh/daemon/internal/client"
	"github.com/Luisotee/agent-mesh/daemon/internal/clifiles"
	"github.com/Luisotee/agent-mesh/daemon/internal/daemon"
	"github.com/Luisotee/agent-mesh/daemon/internal/fsutil"
	"github.com/Luisotee/agent-mesh/daemon/internal/settings"
	"github.com/Luisotee/agent-mesh/daemon/internal/tailnet"
	"github.com/Luisotee/agent-mesh/daemon/internal/termclient"
	"github.com/Luisotee/agent-mesh/daemon/internal/update"
)

type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

// gcPercent is how much garbage the heap may gather before it is collected, in percent of what is in use (Go's own is 100).
// meshd stays up for weeks beside editors and builds, and what it holds is mostly text, which costs little to mark: measured
// on a long history, 50 took 40 MB less for 0.3 % of a core.
const gcPercent = 50

func main() {
	if os.Getenv("GOGC") == "" {
		debug.SetGCPercent(gcPercent)
	}
	fsutil.EnsureHomeEnv()
	// Secrets given in the environment are read and taken out of it first, before the login shell, git, gh or
	// anything else meshd starts could inherit them, whether or not the flag that uses them is on.
	// A supervisor passes them on to the meshd it starts, which takes them the same way.
	secretEnv := envOf("AGENT_MESH_TAILSCALE_AUTH_KEY", "AGENT_MESH_RELAY_TOKEN",
		"AGENT_MESH_TAILSCALE_AUTH_KEY_FILE", "AGENT_MESH_RELAY_TOKEN_FILE")
	tsKeyEnv := takeEnv("AGENT_MESH_TAILSCALE_AUTH_KEY")
	relayTokenEnv := takeEnv("AGENT_MESH_RELAY_TOKEN")
	self, _ := os.Executable()
	here := filepath.Dir(self)
	state := flag.String("state", os.Getenv(client.StateEnv), "state dir (or $"+client.StateEnv+"); required")
	applyUpdate := flag.String("apply-update", "", "internal: install the release in this plan file and restart the service (started by a running meshd; not for use by hand)")
	checkDefaults := flag.Bool("check-defaults", false, "validate the embedded maintainers' chains (defaults/chains.json) against the settings schema and exit (used by check.sh)")
	tcp := flag.String("tcp", defaultTCP, "also listen (plain HTTP) on this loopback address, e.g. 127.0.0.1:0 (the default on Windows)")
	web := flag.String("web", "127.0.0.1:47600", "serve the web client on this loopback address (plain HTTP; empty turns it off; a busy address is skipped, not fatal, and the default one moves to the next free port and stays there). Needs the build in --web-dir")
	webDir := flag.String("web-dir", filepath.Join(here, "..", "web"), "the web client's build (an index.html and its assets): <lib>/web installed, web/dist-web in a checkout; without it meshd serves no page")
	superviseFlag := flag.Bool("supervise", false, "run meshd as a child and start it again when it exits 75 (a restart asked for), crashes or is stopped by anything but this process: the service manager where there is no systemd (the Windows logon task)")
	logFile := flag.String("log-file", "", "with --supervise, write meshd's output to this file, size-capped with one older file kept (default <state>/meshd.log on Windows, stderr elsewhere)")
	listen := flag.String("listen", os.Getenv("AGENT_MESH_LISTEN"), "opt-in TLS listen address for direct remote clients, e.g. :9443 (off by default)")
	relayURL := flag.String("relay-url", os.Getenv("AGENT_MESH_RELAY_URL"), "self-hosted relay URL (for example https://relay.example.com)")
	relayTCP := flag.String("relay-tcp", os.Getenv("AGENT_MESH_RELAY_TCP"), "relay raw TCP client address (for example relay.example.com:8443) for pairing payloads")
	relayOldURL := flag.String("relay-old-url", os.Getenv("AGENT_MESH_RELAY_OLD_URL"), "a relay being moved away from: stay registered there too, so paired devices and host links still on it reach this host and learn the new relay (drop it once they have)")
	relayTokenFile := flag.String("relay-token-file", takeEnv("AGENT_MESH_RELAY_TOKEN_FILE"), "file holding the relay shared secret (mode 0600, or $AGENT_MESH_RELAY_TOKEN)")
	tsOn := flag.Bool("tailscale", envBool("AGENT_MESH_TAILSCALE"), "join a tailnet (Tailscale, or Headscale with --tailscale-control-url) and serve the TLS API there (or $AGENT_MESH_TAILSCALE=1)")
	tsHost := flag.String("tailscale-hostname", os.Getenv("AGENT_MESH_TAILSCALE_HOSTNAME"), "the node's name on the tailnet (default mesh-<host name>)")
	tsPort := flag.Uint("tailscale-port", 443, "the tailnet port the TLS API is served on (or $AGENT_MESH_TAILSCALE_PORT)")
	tsControl := flag.String("tailscale-control-url", os.Getenv("AGENT_MESH_TAILSCALE_CONTROL_URL"), "the control server, such as a Headscale URL (default Tailscale's)")
	tsKeyFile := flag.String("tailscale-auth-key-file", takeEnv("AGENT_MESH_TAILSCALE_AUTH_KEY_FILE"), "file holding a Tailscale auth key (mode 0600, or $AGENT_MESH_TAILSCALE_AUTH_KEY): logs the node in without a browser")
	hostName := flag.String("host-name", os.Getenv("AGENT_MESH_HOST_NAME"), "readable host name advertised over relay and pairing (default hostname)")
	maxLife := flag.Duration("max-lifetime", 0, "exit after this long, and start mesh-term with the same "+
		"(tests: no orphan survives a killed test)")
	termLaunch := flag.String("term-launch", string(termclient.LaunchDetached),
		"how to start the terminal host when none answers: detached, systemd, launchd, external, or none (no agents)")
	termBinary := flag.String("term-binary", filepath.Join(here, "mesh-term"+exeSuffix), "mesh-term, for --term-launch detached")
	termUnit := flag.String("term-unit", "agent-mesh-term.service", "the user unit for --term-launch systemd, the LaunchAgent label for launchd")
	mesh := flag.String("mesh", filepath.Join(here, "mesh"+exeSuffix), "the mesh CLI: the agents' hooks run it, and its folder goes first on their PATH")
	share := flag.String("share", filepath.Join(here, "..", "share"), "the daemon's protocol and skills (protocol/, skills/): agents get it as $"+client.ShareEnv+", their first doorbell names its protocol, and Claude agents load its skills; ignored when it isn't there")
	worktrees := flag.String("worktrees", "", "where agents' worktrees go (default <state>/worktrees)")
	policyFile := flag.String("policy-file", "", "bin/mesh's policy file (~/.config/agent-mesh.json): imported into the settings the first time meshd starts with this path (never read again; `mesh import-settings` re-applies it)")
	skip := flag.Bool("skip-permissions", false, "start agents with their CLI's permission prompts off whatever the skip_permissions setting says (the setting, default on, decides without it)")
	noLoginPath := flag.Bool("no-login-path", false, "do not resolve PATH from a login shell at startup")
	var bins, envs multi
	flag.Var(&bins, "cli", "kind=path of an agent CLI, e.g. claude=/usr/local/bin/claude (repeatable)")
	flag.Var(&envs, "agent-env", "KEY=VALUE added to every agent's environment (repeatable)")
	flag.Parse()
	if *checkDefaults {
		if err := settings.CheckEmbedded(settings.Default()); err != nil {
			fmt.Fprintln(os.Stderr, "meshd --check-defaults:", err)
			os.Exit(1)
		}
		for _, w := range settings.EmbeddedPriceWarnings(time.Now()) {
			fmt.Fprintln(os.Stderr, "meshd --check-defaults: warning:", w)
		}
		fmt.Printf("meshd --check-defaults: chains.json serial %d is valid\n", settings.EmbeddedSerial())
		return
	}
	if *applyUpdate != "" {
		// The update helper: download, verify, install, wait for the new daemon, roll back on failure. Started outside
		// this service by a running meshd, so it survives the installer's restart.
		if err := update.Apply(*applyUpdate); err != nil {
			fmt.Fprintln(os.Stderr, "meshd --apply-update:", err)
			os.Exit(1)
		}
		return
	}
	if *superviseFlag {
		lf := *logFile
		if lf == "" {
			lf = defaultLogFile(*state)
		}
		// The state dir is made here, owner-only, before the log file's folder could make it with its parent's access.
		if *state != "" {
			if err := fsutil.EnsureDir(*state); err != nil {
				fmt.Fprintln(os.Stderr, "meshd --supervise:", err)
				os.Exit(1)
			}
		}
		os.Exit(supervise(withoutFlag(os.Args[1:], "supervise"), lf, secretEnv))
	}
	// Agents run in worktrees: a relative path to the CLI would not lead anywhere there, nor name its folder.
	if abs, err := filepath.Abs(*mesh); err == nil {
		*mesh = abs
	}
	shareGiven := false
	webGiven := false
	flag.Visit(func(f *flag.Flag) {
		shareGiven = shareGiven || f.Name == "share"
		webGiven = webGiven || f.Name == "web"
	})
	if abs, err := filepath.Abs(*share); err == nil {
		if st, err := os.Stat(filepath.Join(abs, "protocol")); err == nil && st.IsDir() {
			*share = abs
		} else {
			*share = ""
		}
	} else {
		*share = ""
	}
	if shareGiven && *share == "" {
		fmt.Fprintln(os.Stderr, "meshd: --share has no protocol/ folder: agents get no protocol pointer and no skills")
	}
	if *state == "" {
		fmt.Fprintln(os.Stderr, "meshd: give --state or $"+client.StateEnv)
		os.Exit(2)
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	agents := daemon.AgentConfig{TermBinary: *termBinary, TermUnit: *termUnit, Mesh: *mesh, Share: *share,
		Worktrees: *worktrees, SkipPermissions: *skip, Binaries: map[string]string{}, Env: map[string]string{}, SeedOpenCodeDeps: true}
	if *termLaunch != "none" {
		agents.TermLaunch = termclient.Launch(*termLaunch)
	}
	if *maxLife > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, *maxLife)
		defer cancel()
		agents.TermArgs = []string{"--max-lifetime", maxLife.String()}
	}
	for _, b := range bins {
		k, v, ok := strings.Cut(b, "=")
		if !ok {
			fmt.Fprintf(os.Stderr, "meshd: --cli %q: want kind=path\n", b)
			os.Exit(2)
		}
		agents.Binaries[k] = v
	}
	for _, e := range envs {
		k, v, ok := strings.Cut(e, "=")
		if !ok {
			fmt.Fprintf(os.Stderr, "meshd: --agent-env %q: want KEY=VALUE\n", e)
			os.Exit(2)
		}
		agents.Env[k] = v
	}
	var loginPath string
	if !*noLoginPath && agents.Env["PATH"] == "" {
		if resolved, err := daemon.ResolveLoginPath(ctx, os.Getenv("SHELL"), os.Getenv("HOME"), os.Getenv("PATH")); err != nil {
			log.Warn("login shell PATH resolution failed; using fallback PATH", "err", err)
			loginPath = resolved
			_ = os.Setenv("PATH", resolved)
		} else if resolved != "" {
			loginPath = resolved
			_ = os.Setenv("PATH", resolved)
		}
	}
	// A relay address given by flag or environment wins; without one, meshd reads the relay settings, which may name
	// the hosted relay. `--relay-url none` (or $AGENT_MESH_RELAY_URL=none) keeps this host off every relay. An open
	// relay needs no token: the daemon proves its key and the relay asks for no bearer.
	resolveHosted := true
	if strings.EqualFold(strings.TrimSpace(*relayURL), "none") {
		*relayURL, resolveHosted = "", false
	}
	var relaySecret string
	if *relayURL != "" {
		if *relayTokenFile != "" {
			var err error
			relaySecret, err = fsutil.ReadSecret(*relayTokenFile)
			if err != nil {
				fmt.Fprintln(os.Stderr, "meshd: --relay-token-file:", err)
				os.Exit(2)
			}
		} else {
			relaySecret = relayTokenEnv
		}
	}
	var tn daemon.Tailnet
	// The app's SetTailnet leaves a marker in the state dir: it turns the node on as the flag does, and the flag wins.
	fromFlag := *tsOn
	if _, err := os.Stat(daemon.TailnetMarker(*state)); err == nil {
		*tsOn = true
	}
	if *tsOn {
		// The port's env twin counts only with --tailscale on, and below the flag.
		portGiven := false
		flag.Visit(func(f *flag.Flag) { portGiven = portGiven || f.Name == "tailscale-port" })
		if v := strings.TrimSpace(os.Getenv("AGENT_MESH_TAILSCALE_PORT")); v != "" && !portGiven {
			n, err := strconv.ParseUint(v, 10, 32)
			if err != nil {
				fmt.Fprintf(os.Stderr, "meshd: $AGENT_MESH_TAILSCALE_PORT=%q: not a number\n", v)
				os.Exit(2)
			}
			*tsPort = uint(n)
		}
		node, err := startTailnet(*state, *hostName, *tsHost, *tsPort, *tsControl, *tsKeyFile, tsKeyEnv, log)
		if err != nil {
			fmt.Fprintln(os.Stderr, "meshd:", err)
			os.Exit(2)
		}
		tn = node
	}
	// Under a service manager a restart asked for from the app is a clean stop and a failure exit status, so the manager starts
	// meshd again (its units restart on failure); otherwise meshd says a restart is needed.
	var restarting atomic.Bool
	var restart func()
	if underServiceManager() {
		restart = func() {
			restarting.Store(true)
			stop()
		}
	}
	d, err := daemon.New(daemon.Config{
		StateDir:   *state,
		PolicyFile: *policyFile,
		TCP:        *tcp,
		Web:        *web,
		WebMoves:   !webGiven,
		WebDir:     *webDir,
		Listen:     *listen,
		Relay: daemon.RelayConfig{
			URL:           *relayURL,
			OldURL:        *relayOldURL,
			TCP:           *relayTCP,
			Token:         relaySecret,
			HostName:      *hostName,
			ResolveHosted: resolveHosted,
		},
		Tailnet:         tn,
		TailnetFromFlag: fromFlag,
		TailnetCheck:    tailnet.CheckBuild,
		Restart:         restart,
		UpdateManaged:   updateManaged(),
		InstallRoot:     installRoot(),
		Logger:          log,
		Now:             time.Now,
		Agents:          agents,
		LoginPath:       loginPath,
	})
	if err != nil {
		if tn != nil {
			_ = tn.Close()
		}
		fmt.Fprintln(os.Stderr, "meshd:", err)
		os.Exit(1)
	}
	go dumpIfStopHangs(ctx)
	err = d.Serve(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "meshd:", err)
		os.Exit(1)
	}
	if restarting.Load() {
		os.Exit(75) // EX_TEMPFAIL: not a failure of meshd's, but the status that makes the service manager start it again
	}
}

// takeEnv reads a variable and removes it from meshd's environment.
func takeEnv(key string) string {
	v := strings.TrimSpace(os.Getenv(key))
	_ = os.Unsetenv(key)
	return v
}

func envBool(key string) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(key))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// startTailnet makes the host's Tailscale node in <state>/tailscale. The auth key is read once and dropped from
// the environment, so nothing meshd starts inherits it.
func startTailnet(state, hostName, tsHost string, port uint, controlURL, keyFile, keyEnv string, log *slog.Logger) (*tailnet.Node, error) {
	if err := tailnet.CheckBuild(); err != nil {
		return nil, err
	}
	if port == 0 || port > 65535 {
		return nil, fmt.Errorf("--tailscale-port %d: want 1-65535", port)
	}
	var authKey string
	if keyFile != "" {
		var err error
		if authKey, err = fsutil.ReadSecret(keyFile); err != nil {
			return nil, fmt.Errorf("--tailscale-auth-key-file: %w", err)
		}
	} else {
		authKey = keyEnv
	}
	if tsHost == "" {
		if hostName == "" {
			hostName, _ = os.Hostname()
		}
		tsHost = "mesh-" + hostName
	}
	return tailnet.New(tailnet.Config{
		Dir:        filepath.Join(state, "tailscale"),
		Hostname:   tsHost,
		Port:       uint16(port),
		ControlURL: strings.TrimSpace(controlURL),
		AuthKey:    authKey,
		Logger:     log,
	})
}

// shippedInstall says this binary sits in a tree install.sh (or `mesh service install`) wrote: lib/bin/meshd beside
// lib/share/.shipped. A checkout build run in place has no such marker and never updates itself.
func shippedInstall() bool {
	self, err := os.Executable()
	if err != nil {
		return false
	}
	_, err = os.Stat(filepath.Join(filepath.Dir(filepath.Dir(self)), "share", ".shipped"))
	return err == nil
}

// installRoot is the install this binary belongs to; "" for a checkout's build.
func installRoot() string {
	if !shippedInstall() {
		return ""
	}
	self, err := os.Executable()
	if err != nil {
		return ""
	}
	if real, err := filepath.EvalSymlinks(self); err == nil {
		self = real // macOS names the program by the path it was started with, which goes through `current`
	}
	return clifiles.InstallRoot(self)
}

// stopDumpAfter is how long a stop may take before meshd writes every goroutine's stack to its log: under the
// service's TimeoutStopSec (15 s), so the journal shows what held a stop the service manager then kills.
const stopDumpAfter = 10 * time.Second

// dumpIfStopHangs writes all goroutine stacks to stderr when meshd is still running stopDumpAfter after ctx ended. A
// stop that ends in time exits the process first, and nothing is written.
func dumpIfStopHangs(ctx context.Context) {
	<-ctx.Done()
	time.Sleep(stopDumpAfter)
	buf := make([]byte, 16<<20)
	n := runtime.Stack(buf, true)
	fmt.Fprintf(os.Stderr, "meshd: still stopping after %s; every goroutine's stack follows\n%s\n", stopDumpAfter, buf[:n])
}
