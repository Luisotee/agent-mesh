package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"connectrpc.com/connect"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/client"
)

// guidanceDownLine is what a session gets when the daemon itself does not answer.
const guidanceDownLine = "agent-mesh guidance: agent-mesh's daemon is not running here, so this session has none of the user's guidance " +
	"(their preferences and this project's notes): ask the user before anything that needs access, and tell them the daemon is down."

// GuidanceHook prints the user's guidance for a session, for its CLI to add to the session's context: what a Claude
// SessionStart hook, the OpenCode plugin and agy's launch run (`mesh guidance-hook <kind> [--part all|project]`). It
// reads the session's folder and model from a Claude hook's payload on stdin, or from --cwd and --model, and always
// exits 0: a hook must never stop a session. --user marks the hook of the user's own sessions, which a mesh agent
// (it has its own) and meshd's headless turns skip.
func GuidanceHook(env Env, args []string) int {
	fs := flag.NewFlagSet("mesh guidance-hook", flag.ContinueOnError)
	state := fs.String("state", DefaultState(env), "the daemon's state dir (or $"+client.StateEnv+")")
	part := fs.String("part", "", "all (the user's preferences), project (the repo's and its super projects' notes), or empty for both")
	cwd := fs.String("cwd", "", "the session's folder (default: the hook payload's cwd, else the current folder)")
	model := fs.String("model", "", "the session's model (default: the hook payload's)")
	user := fs.Bool("user", false, "the hook of the user's own sessions: silent in a mesh agent and in meshd's own headless turns")
	kind := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		kind, args = args[0], args[1:]
	}
	if _, done := parseHand(fs, args, env); done {
		return ExitOK // a hook exits 0 whatever it was given
	}
	// NoGuidanceEnv silences every guidance hook, --user or not: meshd's headless turns set it, and the adapters'
	// own hooks (Codex, Cursor, OpenCode's plugin) invoke this command without --user, so gating it on --user
	// would hand a compaction turn the user's private guidance as the device.
	if env.Getenv(client.NoGuidanceEnv) != "" || env.Getenv(client.NoDeviceEnv) != "" ||
		(*user && env.Getenv("AGENT_MESH_AGENT") != "") {
		return ExitOK
	}
	var payload struct {
		Cwd   string `json:"cwd"`
		Model string `json:"model"`
	}
	if (kind == "claude" || kind == "codex" || kind == "cursor") && env.Stdin != nil {
		if f, ok := env.Stdin.(*os.File); !ok || !isTerminal(f) {
			b, _ := io.ReadAll(io.LimitReader(env.Stdin, 1<<20))
			_ = json.Unmarshal(b, &payload)
		}
	}
	dir := firstOf(*cwd, payload.Cwd)
	if dir == "" && env.Getwd != nil {
		dir, _ = env.Getwd()
	}
	if *state == "" {
		if *part != "project" {
			fmt.Fprintln(env.Stdout, guidanceDownLine)
		}
		return ExitOK
	}
	conn, err := dialAs(env, *state)
	if err != nil {
		if *part != "project" {
			fmt.Fprintln(env.Stdout, guidanceDownLine)
		}
		return ExitOK
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	resp, err := conn.Mesh.GetGuidance(ctx, connect.NewRequest(&v1.GetGuidanceRequest{Dir: dir, Kind: kind,
		Model: firstOf(*model, payload.Model), Part: *part}))
	if err != nil {
		code := connect.CodeOf(err)
		if *part != "project" && (code == connect.CodeUnavailable || code == connect.CodeDeadlineExceeded) {
			fmt.Fprintln(env.Stdout, guidanceDownLine)
		}
		fmt.Fprintln(env.Stderr, "mesh guidance-hook:", err)
		return ExitOK
	}
	if t := strings.TrimSpace(resp.Msg.Text); t != "" {
		fmt.Fprintln(env.Stdout, t)
	}
	return ExitOK
}

func firstOf(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// isTerminal reports whether f is a character device (a person's terminal), whose read would wait for input.
func isTerminal(f *os.File) bool {
	st, err := f.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}
