// Command mesh is agent-mesh's CLI for agents and users. Its commands
// are the action registry's, derived from the schemas at run time (internal/cli); only `hook` (what a CLI's
// hooks run), `guidance-hook` (the user's guidance for a session's context), `memory-hook` (refuses a preference saved to Claude's own memory), `service` (the Windows install), `cli-files` (our files in the CLIs' folders), `version`, `whoami`, `dir`, `offload` (a command on a build host) and `local-hold` (it runs the held job) are written
// by hand.
package main

import (
	"bytes"
	"fmt"
	"io"
	"os"

	"github.com/Luisotee/agent-mesh/daemon/internal/cli"
	"github.com/Luisotee/agent-mesh/daemon/internal/fsutil"
	"github.com/Luisotee/agent-mesh/daemon/internal/hook"
	buildinfo "github.com/Luisotee/agent-mesh/daemon/internal/version"
)

// Version is mesh's version (the release tag in a released binary).
var Version = buildinfo.Version

func main() {
	fsutil.EnsureHomeEnv()
	env := cli.OSEnv()
	os.Exit(cli.Main(os.Args[1:], env, map[string]func(cli.Env, []string) int{
		"hook":          func(_ cli.Env, a []string) int { return runHook(a) },
		"statusline":    runStatusLine,
		"whoami":        cli.Whoami,
		"guidance-hook": cli.GuidanceHook,
		"memory-hook":   cli.MemoryHook,
		"service":       cli.Service,
		"cli-files":     cli.CLIFiles,
		"dir":           cli.Dir,
		"protocol":      cli.Protocol,
		"ssh":           cli.SSH,
		"with-host":     cli.WithHost,
		"offload":       cli.Offload,
		"ssh-sudo":      cli.SSHSudo,
		"local-hold":    cli.LocalHold,
		"version":       func(cli.Env, []string) int { fmt.Println("mesh", buildinfo.String()); return 0 },
	}))
}

func runStatusLine(env cli.Env, args []string) int {
	var state string
	for i := 0; i < len(args); i++ {
		if args[i] == "--state" && i+1 < len(args) {
			state = args[i+1]
			i++
		}
	}
	if state == "" {
		state = cli.DefaultState(env)
	}
	_ = hook.RunStatusLine(hook.StatusLineOptions{
		StateDir: state,
		Stdin:    env.Stdin,
		Stdout:   env.Stdout,
		Env:      env.Getenv,
	})
	return 0
}

// runHook always exits 0: a hook that fails must not disturb the agent's CLI. Failures go to the state dir's
// hook.log. With $AGENT_MESH_HOOK_CAPTURE set it also saves each payload there. For a PreToolUse with
// deny flags, a denial JSON is printed to stdout; otherwise nothing is printed. --check-only checks those flags
// and reports nothing (a session that isn't the agent's). --own makes the hook of a session that isn't the agent's
// (its $AGENT_MESH_AGENT is another) exit 0 silently, or with deny flags check them only, as --check-only does.
// --deny-only prints nothing but a refusal (`{"decision":"deny"…`), so any other output or a failure lets the tool
// run: agy's hooks, which once did both in sh, now run as they are in any shell.
func runHook(args []string) int {
	var kind, state, agent, event string
	var denyPaths []string
	var denyPublish, checkOnly, own, denyOnly bool
	rest := args
	if len(rest) > 0 {
		kind, rest = rest[0], rest[1:]
	}
	for len(rest) > 0 {
		switch {
		case rest[0] == "--state" && len(rest) > 1:
			state, rest = rest[1], rest[2:]
		case rest[0] == "--agent" && len(rest) > 1:
			agent, rest = rest[1], rest[2:]
		case rest[0] == "--deny-path" && len(rest) > 1:
			denyPaths, rest = append(denyPaths, rest[1]), rest[2:]
		case rest[0] == "--deny-publish":
			denyPublish, rest = true, rest[1:]
		case rest[0] == "--check-only":
			checkOnly, rest = true, rest[1:]
		case rest[0] == "--own":
			own, rest = true, rest[1:]
		case rest[0] == "--deny-only":
			denyOnly, rest = true, rest[1:]
		default:
			event, rest = rest[0], rest[1:]
		}
	}
	if state == "" || agent == "" || kind == "" || event == "" {
		fmt.Fprintln(os.Stderr, "mesh hook: need <kind> --state <dir> --agent <id> <event>")
		return 0
	}
	if own && os.Getenv("AGENT_MESH_AGENT") != agent {
		// A Grok Build permission event is failClosed: it must print a valid answer even here (`ask` for a
		// permission tool, an `allow` for an ordinary one, in hook.Run), so it takes the check-only path
		// rather than the silent exit every other event takes — printing nothing would deny every tool call
		// in a person's own session that happens to share a mesh worktree.
		cursorPermission := kind == "cursor" && (event == "PreToolUse" || event == "beforeShellExecution" || event == "beforeMCPExecution")
		if len(denyPaths) == 0 && !denyPublish && !cursorPermission {
			return 0
		}
		checkOnly = true
	}
	var stdout io.Writer = os.Stdout
	var held bytes.Buffer
	if denyOnly {
		stdout = &held
		defer func() {
			if bytes.HasPrefix(held.Bytes(), []byte(`{"decision":"deny"`)) {
				os.Stdout.Write(held.Bytes())
			}
		}()
	}
	cwd, _ := os.Getwd()
	if err := hook.Run(hook.Options{StateDir: state, AgentID: agent, Kind: kind, Event: event,
		Stdin: os.Stdin, Stdout: stdout, Cwd: cwd, DenyPaths: denyPaths, DenyPublish: denyPublish, CheckOnly: checkOnly,
		CaptureDir: os.Getenv("AGENT_MESH_HOOK_CAPTURE")}); err != nil {
		hook.Log(state, "agent %s %s %s: %v", agent, kind, event, err)
	}
	return 0
}
