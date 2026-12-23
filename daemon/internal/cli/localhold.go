package cli

// `mesh local-hold`: a GPU hold on a local engine (daemon/internal/daemon/localhold.go). The usual form wraps the job
// that needs the GPU: the hold is bound to this process, the job runs as its child, and the hold is released when the
// job ends, or ends by itself within a probe if this process is killed. `--pid` binds a long-lived program's own
// process instead; `--check` shows who uses the engine.

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"connectrpc.com/connect"
	"github.com/google/uuid"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/client"
	"github.com/Luisotee/agent-mesh/daemon/internal/proc"
)

// LocalHold is `mesh local-hold`.
func LocalHold(env Env, args []string) int {
	own, rest := args, []string(nil)
	for i, a := range args {
		if a == "--" {
			own, rest = args[:i], args[i+1:]
			break
		}
	}
	fs := flag.NewFlagSet("mesh local-hold", flag.ContinueOnError)
	st := fs.String("state", DefaultState(env), "the daemon's state dir (or $"+client.StateEnv+")")
	engine := fs.String("engine", "", "the local engine (a name of `local.engines`)")
	why := fs.String("why", "", "what the GPU is for, shown to every agent the hold keeps off it")
	pid := fs.Int("pid", 0, "bind the hold to this running process of this host instead of a wrapped command; end it with `mesh local-release`")
	ttl := fs.Duration("ttl", 0, "the hold's longest life, a backstop (default 12h, at most 24h)")
	wait := fs.Duration("wait", 0, "how long to wait for the engine's turns and calls in flight to end (default 30m; -1s answers at once)")
	check := fs.Bool("check", false, "show who uses the engine (turns, idle agents, calls, holds) and take nothing")
	tellMe := fs.Bool("tell-me", false, "with --check, an agent is told when the engine is free of holds")
	project := fs.String("project", "", "the project this hold is for (a folder name, a path or a project group): `local.order` ranks it like that project's runs, and it waits its turn behind a higher-ranked run using the engines, retrying until --wait; for the user's own programs (the device token), not agents")
	renew := fs.String("renew", "", "start this hold's TTL again (its holder only)")
	keep := fs.Bool("keep-running", false, "reserve the engine for this hold's run (or --project) instead of stopping it: it is started if it is off and keeps running for them, everyone else is kept off it until the hold ends; no command or --pid needed")
	format := fs.String("format", "text", "text or json")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "usage: mesh local-hold --engine <name> --why <what for> -- <command> [args]\n"+
			"       mesh local-hold --engine <name> --why <what for> --pid <pid>   (end it with mesh local-release --hold <id>)\n"+
			"       mesh local-hold --engine <name> --project <project> --why <what for> -- <command>   (ranked by `local.order` as that project)\n"+
			"       mesh local-hold --engine <name> --check [--tell-me] [--project <project>]\n"+
			"       mesh local-hold --engine <name> --renew <hold> [--ttl 12h]\n"+
			"       mesh local-hold --engine <name> --keep-running --why <what for> [--ttl 2h]   (a reservation: the engine keeps running for you)\n"+
			"Holds a local engine for a job that needs its GPU: once its turns and calls in flight end, the engine is stopped and\n"+
			"kept stopped until the hold ends, which it does when the command (or the --pid process) exits, its agent stops,\n"+
			"or the TTL runs out. Agents waiting for the engine are told when it is free.\n"+
			"An engine that is off needs no command: using its model (mesh llm, a spawn) starts it.")
		fs.PrintDefaults()
	}
	if code, done := parseHand(fs, own, env); done {
		return code
	}
	if *engine == "" || fs.NArg() > 0 {
		fmt.Fprintln(env.Stderr, "mesh local-hold: give --engine, and the command after -- (mesh local-hold --help)")
		return ExitUsage
	}
	forms := 0
	for _, on := range []bool{len(rest) > 0, *pid > 0, *check, *renew != "", *keep} {
		if on {
			forms++
		}
	}
	if forms != 1 {
		fmt.Fprintln(env.Stderr, "mesh local-hold: give one of: a command after --, --pid <pid>, --check, --renew <hold>")
		return ExitUsage
	}
	if *st == "" {
		fmt.Fprintln(env.Stderr, "mesh: give --state or $"+client.StateEnv)
		return ExitUsage
	}
	conn, err := dialAs(env, *st)
	if err != nil {
		fmt.Fprintln(env.Stderr, "mesh:", err)
		return ExitError
	}
	req := &v1.HoldLocalEngineRequest{Meta: &v1.RequestMeta{MutationId: uuid.NewString()}, Engine: *engine, Why: *why,
		TtlSeconds: int32(ttl.Seconds()), Check: *check, TellMe: *tellMe, Renew: *renew, Project: projectArg(*project), KeepRunning: *keep}
	switch {
	case *wait < 0:
		req.WaitSeconds = -1
	case *wait > 0:
		req.WaitSeconds = int32(wait.Seconds())
	}
	target := *pid
	if len(rest) > 0 {
		target = os.Getpid()
		req.Command = strings.Join(rest, " ")
	}
	if target > 0 {
		t, err := proc.StartTicks(target)
		if err != nil {
			fmt.Fprintf(env.Stderr, "mesh local-hold: process %d is not running on this host\n", target)
			return ExitError
		}
		req.Pid, req.PidStart = int32(target), t //nolint:gosec // G115: a pid fits an int32
	}
	ctx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	resp, err := conn.Mesh.HoldLocalEngine(ctx, connect.NewRequest(req))
	// A device has no inbox: a hold refused for its project's place in `local.order` asks again until --wait runs out.
	if until := time.Now().Add(holdTurnWait(*wait)); err == nil && resp.Msg.Queued && !*check {
		for err == nil && resp.Msg.Queued && time.Now().Before(until) {
			select {
			case <-ctx.Done():
				err = ctx.Err()
			case <-time.After(min(holdTurnPoll, time.Until(until))):
				req.Meta = &v1.RequestMeta{MutationId: uuid.NewString()}
				req.WaitSeconds = max(1, int32(time.Until(until).Seconds())) //nolint:gosec // G115: at most the --wait, seconds
				resp, err = conn.Mesh.HoldLocalEngine(ctx, connect.NewRequest(req))
			}
		}
	}
	stopSignals()
	if err != nil {
		fmt.Fprintf(termSafe{env.Stderr}, "mesh local-hold: %v\n", err)
		return ExitError
	}
	m := resp.Msg
	if *format == "json" && len(rest) == 0 {
		return printJSON(env.Stdout, m)
	}
	if len(rest) == 0 {
		printHold(termSafe{env.Stdout}, m)
		if !m.Granted && !*check {
			return ExitError
		}
		return ExitOK
	}
	printHold(termSafe{env.Stderr}, m)
	if !m.Granted {
		return ExitError
	}
	code := runHeld(env, rest)
	rctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := conn.Mesh.ReleaseLocalEngine(rctx, connect.NewRequest(&v1.ReleaseLocalEngineRequest{
		Meta: &v1.RequestMeta{MutationId: uuid.NewString()}, Hold: m.Hold.GetId()})); err != nil {
		fmt.Fprintf(termSafe{env.Stderr}, "mesh local-hold: releasing %s: %v (it ends by itself within a probe, as this process is gone)\n", m.Hold.GetId(), err)
	}
	return code
}

const holdTurnPoll = 30 * time.Second

// holdTurnWait is how long a project's hold waits for its turn: --wait, else the daemon's default of 30 minutes.
func holdTurnWait(wait time.Duration) time.Duration {
	if wait > 0 {
		return wait
	}
	if wait < 0 {
		return 0
	}
	return 30 * time.Minute
}

// projectArg is --project as the daemon reads it: a path starting with `.` or `/` made absolute against the caller's
// cwd, a name (or a `~/` path, which the daemon expands) as it is.
func projectArg(p string) string {
	p = strings.TrimSpace(p)
	if strings.HasPrefix(p, ".") || strings.HasPrefix(p, "/") {
		if abs, err := filepath.Abs(p); err == nil {
			return abs
		}
	}
	return p
}

// runHeld runs the held job as a child with the caller's streams, passing on an interrupt or a stop, and returns its
// exit code.
func runHeld(env Env, argv []string) int {
	cmd := exec.Command(argv[0], argv[1:]...) //nolint:gosec // G204: the caller's own command, run as asked
	cmd.Stdin, cmd.Stdout, cmd.Stderr = env.Stdin, env.Stdout, env.Stderr
	cmd.Env = envOf(env)
	sig := make(chan os.Signal, 2)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM) // before Start: a stop in the gap is passed on, never lost
	defer signal.Stop(sig)
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(termSafe{env.Stderr}, "mesh local-hold:", err)
		return ExitError
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	for {
		select {
		case s := <-sig:
			_ = cmd.Process.Signal(s)
		case err := <-done:
			if err == nil {
				return ExitOK
			}
			if ee, ok := err.(*exec.ExitError); ok && ee.ExitCode() >= 0 {
				return ee.ExitCode()
			}
			return ExitError
		}
	}
}

// printHold prints a hold answer: the hold or what is in the way, then the engine's use.
func printHold(w io.Writer, m *v1.HoldLocalEngineResponse) {
	if h := m.Hold; h != nil {
		fmt.Fprintf(w, "hold %s: %s\n", h.Id, h.About)
	}
	if m.Note != "" {
		fmt.Fprintln(w, m.Note)
	}
	if e := m.Engine; e != nil {
		line := fmt.Sprintf("%s: %s", e.Name, strings.ToLower(strings.TrimPrefix(e.State.String(), "LOCAL_ENGINE_STATE_")))
		// A GPU hold is itself the reason an engine is stopped, and is listed below; a reservation is not.
		held := slices.ContainsFunc(e.Holds, func(h *v1.LocalHold) bool { return !h.KeepRunning })
		if e.Reason != "" && !held {
			line += " (" + e.Reason + ")"
		}
		line += fmt.Sprintf("; %d turn(s) in flight, %d idle agent(s), %d one-shot call(s)", e.TurnsInFlight, e.IdleAgents, e.CallsInFlight)
		if e.TurnsInFlight == 0 && e.IdleAgents == 0 && e.CallsInFlight == 0 && len(e.Holds) == 0 {
			line += ": unused"
		}
		fmt.Fprintln(w, line)
		for _, h := range e.Holds {
			if m.Hold == nil || h.Id != m.Hold.Id {
				fmt.Fprintf(w, "  hold %s: %s\n", h.Id, h.About)
			}
		}
	}
}
