package daemon

import (
	"context"
	"strings"
	"sync"
	"time"

	"connectrpc.com/connect"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
	termv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/term/v1"
	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/agy"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/codex"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/copilot"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/cursor"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/opencode"
	"github.com/Luisotee/agent-mesh/daemon/internal/proc"
	"github.com/Luisotee/agent-mesh/daemon/internal/shellmatch"
	"github.com/Luisotee/agent-mesh/daemon/internal/transcript"
)

// A Claude agent that ends its turn while a background command runs is waiting on it, declared or not: Claude
// Code starts each command as `bash -c 'source ~/.claude/shell-snapshots/… && eval …'`, a child of its own process
// (seen on a live agent with `ps --forest`), and nothing else it runs holds such a shell at a prompt (its MCP
// servers are `node` children). The accountability pass leaves such an agent alone (no nudge, no `silent`
// alert) for backgroundGrace from its last activity (at most `accountability.wait_max`, as a declared wait is);
// after that a command still running is one the agent forgot (a dev server, a watcher), and it is nudged once to
// declare a wait or stop it, as an agent with nothing running would be.

// An OpenCode agent's shell tool starts each command as `<shell> -c <command>`, a child of its own process (`Shell.create`,
// `packages/core/src/shell.ts` of anomalyco/opencode: `spawn(shell, args)`, stdin ignored, its own process group but not its
// own parent), and a command it runs in the background (`background: true`, which notifies the session when it ends) is such a
// shell that outlives the turn. A foreground command ends within the turn, so a shell with `-c` under an OpenCode agent at its
// prompt is a command it left running. Its other children are not shells with `-c` (its language servers and MCP servers run
// their program directly, unless an MCP server is configured as `sh -c …`, or a tool such as `npx` starts one: that would be
// read as a command left running and hold the nudge for the grace; the walk is of the whole tree under the terminal's process,
// as a wrapper may stand between it and OpenCode). A job it detached with `&`, `nohup` or `setsid` has no shell to see: it is no longer under the
// agent, as it is not for Claude. Read from the source and the docs of OpenCode's dev branch, not seen on a live agent: the
// bash tool of the 1.19.6 installed here has no `background` argument yet, so the check finds nothing there.

// A Codex agent's `exec_command` (unified exec) spawns `<shell> -lc|-c <command>` under its own process (`Shell.derive_exec_args`,
// codex-rs/core/src/shell.rs of openai/codex; its tests spawn `bash -lc`), in a PTY when the tool call asks for one, and a command
// still running past `yield_time_ms` keeps running under a session id the agent polls with `write_stdin`: that shell outlives the
// turn as OpenCode's does, through whatever sandbox wrapper stands between. A single simple command (`sleep 100`) is exec-optimized
// by bash into the bare command, shell gone; on the PTY that command still sits, so what is on a child PTY counts too (see
// ptyCommand). Read from Codex's source, not seen live: no `codex` is installed on the writing host.
//
// A Grok Build agent (the `cursor` kind, binary `grok`) runs `run_terminal_command` as `<shell> -lc <command>` piped (its
// LocalTerminalRunner; the streaming runner uses `-c`), and a background one (`background: true`, or a foreground command past its
// block budget) as an ACP terminal whose command string is `<shell> -lc '<command>'` (shlex-quoted) under the streaming runner's
// `<shell> -c` (xai-grok-shell-terminal, xai-org/grok-build). What keeps a plain shellCommand walk from reading it: the grok process
// always carries its agent-host supervisor, a persistent `/bin/sh -c <script> grok-agent-host-supervisor …` direct child (seen live
// on grok 2.0.31 in the `ps` of a running grok agent) whose subtree holds the node agent-host (`xai-grok-agent-host.cjs`, which runs
// the session's tools and MCP servers) and a socket watcher. Only shells outside the supervisor subtree count: direct children of
// grok itself (its own terminals) and what runs under the node agent-host. A bare simple command exec-optimizes the shell away and,
// the terminal being piped (no PTY), is then missed, as OpenCode's are. Its monitor tool spawns the same way.
//
// A Copilot agent's bash tool runs each command in an interactive PTY bash session: `mode: "async"` (and a sync command still running
// past its initial wait) keeps the session under a shellId the agent drives with read_bash/write_bash/stop_bash, and a completion
// wakes it (GitHub's copilot-cli issues and tool docs). The session's shell stays in the tree after its command ends, kept for a
// follow-up write, so the shell alone is not work: its command's processes are its children, and a child-PTY shell with a child is
// running (ptyCommand). Read from those issues and docs, not seen live: this host's Copilot policy denied every model, and an idle
// Copilot TUI seen here has no shell children at all.
//
// backgroundGrace is how long a background command is let run, from the agent's last activity, before the agent
// is nudged about it. A variable for tests.
var backgroundGrace = 30 * time.Minute

// backgroundNudge is the nudge of an agent that ended a turn with a background command still running, past the
// grace.
func backgroundNudge(name string) string {
	return nudgeTag + " Your turn ended without a report to your parent, and a background command you started still runs. " +
		"If you are waiting on it, declare that now: `mesh send parent --type wait --on job --body \"<what>\"` (a wait ends when something wakes you: " +
		"if you end that turn still waiting, declare a fresh wait first). If you are not, stop it. If the task is finished, run `mesh inbox`, " +
		"then report it: `mesh send parent --type done --body @$(mesh dir)/reports/" + name + ".md`."
}

// hasBackgroundCommand reports whether the process tree under pid holds a Claude background command.
func hasBackgroundCommand(table []proc.Info, pid int) bool {
	_, ok := backgroundCommand(table, pid)
	return ok
}

// backgroundCommand is the command line of a Claude background command in the process tree under pid, as the user
// would read it (`make test`), and whether there is one. A command whose line can't be told apart from the snapshot
// plumbing comes back empty with true.
func backgroundCommand(table []proc.Info, pid int) (string, bool) {
	if cmds := claudeCommands(table, pid); len(cmds) > 0 {
		return cmds[0], true
	}
	return "", false
}

// claudeCommands is every command Claude Code runs in the process tree under pid, in the foreground or not.
func claudeCommands(table []proc.Info, pid int) []string {
	var out []string
	byPID := map[int]proc.Info{}
	for _, p := range table {
		byPID[p.PID] = p
	}
	for _, id := range proc.Tree(pid, table) {
		p := byPID[id]
		if id == pid || len(p.Argv) < 3 {
			continue
		}
		switch shellmatch.CommandName(p.Argv[0]) { // `bash`, and on Windows `C:\Program Files\Git\usr\bin\bash.exe`
		case "bash", "sh", "zsh", "dash":
			if p.Argv[1] == "-c" && strings.Contains(p.Argv[2], "/shell-snapshots/") {
				out = append(out, evalLine(p.Argv[2]))
			}
		}
	}
	return out
}

// shellCommand is the command line of an OpenCode command shell (`<shell> -c <command>`, a login or interactive shell
// too) in the process tree under pid, and whether there is one. The shell's own flags may come before `-c`.
func shellCommand(table []proc.Info, pid int) (string, bool) {
	byPID := map[int]proc.Info{}
	for _, p := range table {
		byPID[p.PID] = p
	}
	for _, id := range proc.Tree(pid, table) {
		p := byPID[id]
		if id == pid || len(p.Argv) < 3 {
			continue
		}
		switch shellmatch.CommandName(p.Argv[0]) {
		case "pwsh", "powershell":
			// OpenCode on Windows with no Git Bash: `pwsh -NoLogo -NoProfile -NonInteractive -Command <command>`.
			for i := 1; i < len(p.Argv)-1; i++ {
				if a := strings.ToLower(p.Argv[i]); a == "-c" || a == "-command" || a == "/c" || a == "/command" {
					return strings.TrimSpace(strings.Join(p.Argv[i+1:], " ")), true
				}
			}
		case "cmd":
			for i := 1; i < len(p.Argv)-1; i++ {
				if a := strings.ToLower(p.Argv[i]); a == "/c" || a == "/s/c" {
					return strings.TrimSpace(strings.Join(p.Argv[i+1:], " ")), true
				}
			}
		case "bash", "sh", "zsh", "dash", "fish", "ksh":
			// OpenCode starts zsh as `zsh +o nomatch -c <command>`: flags of either sign and the name an `-o`/`+o` takes come first.
			for i := 1; i < len(p.Argv)-1 && i <= 6; i++ {
				switch p.Argv[i] {
				case "-c", "-lc", "-ic", "-cl", "-ci":
					return strings.TrimSpace(p.Argv[i+1]), true
				case "-o", "+o":
					i++ // the option's name
					continue
				}
				if a := p.Argv[i]; !strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "+") {
					break // a script's name, not a flag: not a command shell
				}
			}
		}
	}
	return "", false
}

// An agy agent's run_command allocates a child PTY of its own (p.TTY != 0 && p.TTY != root.TTY) directly under agy
// (checked live on agy 1.5.27): compound commands run as `bash -c <cmd>` on that PTY, while single simple commands
// (e.g. `sleep 10`) are exec-optimized by bash and appear directly on that child PTY without `bash -c`. Idle agy
// processes have zero child-PTY descendants (stdio MCP servers run over pipes with TTY == 0). On Windows (TTY == 0),
// agyCommand falls back to shellCommand.

// agyCommand is the command line of a background command running under an agy agent. On Unix (root.TTY != 0),
// agy's run_command allocates a child PTY (p.TTY != 0 && p.TTY != root.TTY), while stdio MCP servers run over pipes
// with TTY == 0, so only child-PTY descendants match (preventing a TTY-0 `sh -c` MCP server from being misread as a
// background command). On Windows (root.TTY == 0), falls back to shellCommand.
func agyCommand(table []proc.Info, pid int) (string, bool) {
	byPID := map[int]proc.Info{}
	for _, p := range table {
		byPID[p.PID] = p
	}
	root := byPID[pid]
	if root.TTY == 0 {
		return shellCommand(table, pid)
	}
	var childPTY []proc.Info
	childPTY = append(childPTY, root)
	for _, id := range proc.Tree(pid, table) {
		if id == pid {
			continue
		}
		if p := byPID[id]; p.TTY != 0 && p.TTY != root.TTY {
			childPTY = append(childPTY, p)
		}
	}
	if len(childPTY) <= 1 {
		return "", false
	}
	if cmd, ok := shellCommand(childPTY, pid); ok {
		return cmd, true
	}
	for _, p := range childPTY[1:] {
		if len(p.Argv) > 0 {
			return strings.TrimSpace(strings.Join(p.Argv, " ")), true
		}
	}
	return "", false
}

// shellOrPTYCommand is the command line of a background command of a Codex or Copilot agent: a command shell under
// pid if there is one (Codex's unified-exec `<shell> -lc|-c <command>`, through any sandbox wrapper between; a
// Copilot Windows PowerShell), else what runs on a PTY of its own under it (the bare command bash exec-optimized a
// single simple Codex command into, on its exec session's PTY; the running command of a Copilot interactive session).
func shellOrPTYCommand(table []proc.Info, pid int) (string, bool) {
	if cmd, ok := shellCommand(table, pid); ok {
		return cmd, true
	}
	return ptyCommand(table, pid)
}

// ptyCommand is the command line of the first thing running on a PTY of its own under pid: a non-shell process there
// (a command bash exec-optimized into, on a Codex exec session's PTY), or the child of a shell there (the command an
// interactive session shell is running). A shell there with no child sits at its prompt. On Windows (TTY == 0) there
// is no PTY to tell by, as for agyCommand.
func ptyCommand(table []proc.Info, pid int) (string, bool) {
	byPID := map[int]proc.Info{}
	children := map[int][]proc.Info{}
	for _, p := range table {
		byPID[p.PID] = p
		children[p.PPID] = append(children[p.PPID], p)
	}
	root, ok := byPID[pid]
	if !ok || root.TTY == 0 {
		return "", false
	}
	for _, id := range proc.Tree(pid, table) {
		if id == pid {
			continue
		}
		p := byPID[id]
		if p.TTY == 0 || p.TTY == root.TTY {
			continue
		}
		if isShellArgv(p.Argv) {
			if kids := children[p.PID]; len(kids) > 0 {
				return strings.TrimSpace(strings.Join(kids[0].Argv, " ")), true
			}
			continue // a session shell at its prompt: nothing of the agent's runs
		}
		return strings.TrimSpace(strings.Join(p.Argv, " ")), true
	}
	return "", false
}

// isShellArgv reports whether argv runs a shell (any of the shells shellCommand reads, and cmd).
func isShellArgv(argv []string) bool {
	if len(argv) == 0 {
		return false
	}
	switch shellmatch.CommandName(argv[0]) {
	case "bash", "sh", "zsh", "dash", "fish", "ksh", "pwsh", "powershell", "cmd":
		return true
	}
	return false
}

// grokCommand is the command line of a background command running under a Grok Build agent. Its terminals run under
// grok itself or under the node agent-host in the supervisor's subtree, and both are read; the supervisor shell and
// its socket watcher are not (see the file's head). The command it shows is the agent's own, unwrapped from the
// `<shell> -lc '<command>'` a background terminal wraps it in.
func grokCommand(table []proc.Info, pid int) (string, bool) {
	byPID := map[int]proc.Info{}
	for _, p := range table {
		byPID[p.PID] = p
	}
	root, ok := byPID[pid]
	if !ok {
		return "", false
	}
	sub := []proc.Info{root}
	inSub := map[int]bool{pid: true}
	addTree := func(treePid int, reparent bool) {
		for _, id := range proc.Tree(treePid, table) {
			if inSub[id] {
				continue
			}
			p := byPID[id]
			if reparent && id == treePid {
				p.PPID = pid // the node agent-host, read as grok's own child here
			}
			sub = append(sub, p)
			inSub[id] = true
		}
	}
	for _, p := range table {
		if p.PPID != pid {
			continue
		}
		if grokSupervisor(p) {
			for _, id := range proc.Tree(p.PID, table) {
				if argvHas(byPID[id].Argv, "xai-grok-agent-host") {
					addTree(id, true)
				}
			}
			continue
		}
		addTree(p.PID, false)
	}
	cmd, ok := shellCommand(sub, pid)
	if !ok {
		return "", false
	}
	return grokUnwrapped(cmd), true
}

// grokSupervisor reports whether p is grok's agent-host supervisor shell: the `/bin/sh -c <script>
// grok-agent-host-supervisor <socket> …` it keeps for the session's life (seen live on grok 2.0.31).
func grokSupervisor(p proc.Info) bool {
	return argvHas(p.Argv, "grok-agent-host-supervisor")
}

// argvHas reports whether some element of argv contains part.
func argvHas(argv []string, part string) bool {
	for _, a := range argv {
		if strings.Contains(a, part) {
			return true
		}
	}
	return false
}

// grokUnwrapped takes grok's background wrapping (`<shell> -lc '<command>'`, the whole command shlex-quoted) off a
// command line shellCommand read, leaving the command as the agent wrote it. Anything else is left as it is.
func grokUnwrapped(cmd string) string {
	i := strings.Index(cmd, " -lc ")
	if i <= 0 {
		return cmd
	}
	rest := strings.TrimSpace(cmd[i+len(" -lc "):])
	if rest == "" {
		return cmd
	}
	if rest[0] == '\'' || rest[0] == '"' {
		if word := strings.TrimSpace(unquoteFirst(rest)); word != "" {
			return word
		}
	}
	return rest
}

// hasBackgroundShape reports whether the daemon can read background commands off the process table of an agent of this kind.
func hasBackgroundShape(kind string) bool {
	switch kind {
	case claude.Kind, opencode.Kind, agy.Kind, codex.Kind, cursor.Kind, copilot.Kind:
		return true
	}
	return false
}

// evalLine is what a snapshot shell evaluates: the quoted text after its `eval`, with the quotes taken off.
func evalLine(script string) string {
	i := strings.Index(script, "eval ")
	if i < 0 {
		return ""
	}
	cmd := strings.TrimSpace(script[i+len("eval "):])
	if len(cmd) >= 2 && (cmd[0] == '\'' || cmd[0] == '"') {
		cmd = unquoteFirst(cmd)
	}
	return strings.TrimSpace(cmd)
}

// unquoteFirst is the shell word `s` opens with, unquoted: single-quoted parts as they are, double-quoted ones with a
// backslash escaping a quote, a backslash, a dollar, a backtick or a newline, and a backslash outside quotes escaping the next character, joined until a
// space ends the word (what follows, the `< /dev/null` and the cwd plumbing, is left out). Claude Code writes a quote
// inside a command as `'"'"'` (close, a double-quoted quote, reopen), a shell as `'\”`: both read as a quote. An unclosed
// quote takes the rest.
func unquoteFirst(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		switch c := s[i]; c {
		case '\'':
			j := strings.IndexByte(s[i+1:], '\'')
			if j < 0 {
				b.WriteString(s[i+1:])
				return b.String()
			}
			b.WriteString(s[i+1 : i+1+j])
			i += j + 1
		case '"':
			for i++; i < len(s) && s[i] != '"'; i++ {
				if s[i] == '\\' && i+1 < len(s) && strings.IndexByte("\"\\$`\n", s[i+1]) >= 0 {
					i++
				}
				b.WriteByte(s[i])
			}
		case '\\':
			if i+1 < len(s) {
				i++
				b.WriteByte(s[i])
			}
		case ' ', '\t', '\n':
			return b.String()
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// backgroundWork reports whether an agent has a background command running, as far as its kind's shape can be read.
func (d *Daemon) backgroundWork(ctx context.Context, a *v1.Agent) bool {
	_, ok := d.backgroundCommandOf(ctx, a)
	return ok
}

// backgroundCommandOf is the command line of the background command an agent has running, and whether it has one.
// It reads the terminals and the process table now: the accountability pass asks it.
func (d *Daemon) backgroundCommandOf(ctx context.Context, a *v1.Agent) (string, bool) {
	if !hasBackgroundShape(a.Kind) || a.TerminalId == "" || d.rt.term == nil {
		return "", false
	}
	snap, ok := d.readProcs(ctx)
	if !ok {
		return "", false
	}
	return snap.backgroundCommand(a)
}

// commandsUnder is what runs under an agent's process now, foreground or background, as far as the process table tells: every
// command of a Claude agent, and the first command of another CLI's, read each kind's own way. Each is cut to a line's length.
func (d *Daemon) commandsUnder(ctx context.Context, a *v1.Agent) []string {
	snap, ok := d.readProcs(ctx)
	if !ok {
		return nil
	}
	pid := snap.pids[a.TerminalId]
	if pid <= 0 {
		return nil
	}
	var cmds []string
	if a.Kind == claude.Kind {
		cmds = claudeCommands(snap.table, pid)
	} else if cmd, ok := backgroundShellOf(a.Kind, snap.table, pid); ok {
		cmds = []string{cmd}
	}
	for i, cmd := range cmds {
		if r := []rune(cmd); len(r) > commandShown {
			cmd = string(r[:commandShown]) + "…"
		}
		cmds[i] = orDefault(cmd, "a command")
	}
	return cmds
}

// commandShown is how much of a command's line commandsUnder keeps.
const commandShown = 200

// shownBackgroundCommand is backgroundCommandOf for what an app shows (GetAgentProgress): the apps poll it for every
// open chat, so it reuses a read of the terminals and the process table up to waitReadTTL old.
func (d *Daemon) shownBackgroundCommand(ctx context.Context, a *v1.Agent) (string, bool) {
	if !hasBackgroundShape(a.Kind) || a.TerminalId == "" || d.rt.term == nil {
		return "", false
	}
	snap, ok := d.recentProcs(ctx)
	if !ok {
		return "", false
	}
	return snap.backgroundCommand(a)
}

// waitReadTTL is how old a read of the terminals and the process table may be when an app asks what an agent waits on.
const waitReadTTL = 5 * time.Second

// procSnapshot is what the terminal host and the process table said at one moment: the pid of each live terminal.
type procSnapshot struct {
	pids  map[string]int
	table []proc.Info
}

func (s procSnapshot) backgroundCommand(a *v1.Agent) (string, bool) {
	pid := s.pids[a.TerminalId]
	if pid <= 0 {
		return "", false
	}
	if a.Kind == claude.Kind {
		return backgroundCommand(s.table, pid)
	}
	return backgroundShellOf(a.Kind, s.table, pid)
}

// backgroundShellOf is the command line of a background command of an agent of this kind, read the kind's own way
// (Claude's snapshot shells are backgroundCommand's, above).
func backgroundShellOf(kind string, table []proc.Info, pid int) (string, bool) {
	switch kind {
	case agy.Kind:
		return agyCommand(table, pid)
	case codex.Kind, copilot.Kind:
		return shellOrPTYCommand(table, pid)
	case cursor.Kind:
		return grokCommand(table, pid)
	default:
		return shellCommand(table, pid)
	}
}

// readProcs reads the live terminals' pids and the process table now.
func (d *Daemon) readProcs(ctx context.Context) (procSnapshot, bool) {
	res, err := d.rt.term.API.ListTerminals(ctx, connect.NewRequest(&termv1.ListTerminalsRequest{}))
	if err != nil {
		return procSnapshot{}, false
	}
	pids := map[string]int{}
	for _, t := range res.Msg.Terminals {
		if !t.Exited {
			pids[t.Id] = int(t.Pid)
		}
	}
	table, err := d.rt.sys.ProcTable()
	if err != nil {
		return procSnapshot{}, false
	}
	return procSnapshot{pids: pids, table: table}, true
}

// procReads is the read recentProcs keeps: one for the whole daemon, shared by every agent asked about. A read that
// failed is kept too (ok false), so a terminal host that does not answer is asked once per waitReadTTL, not by every
// caller that queues behind it.
type procReads struct {
	mu   sync.Mutex
	at   time.Time
	snap procSnapshot
	ok   bool
}

// procReadTimeout bounds the read recentProcs makes, so a terminal host that stalls holds callers for this long at most.
const procReadTimeout = 3 * time.Second

// recentProcs is readProcs, or the last read (a failed one too) when it is less than waitReadTTL old. Callers at once
// make one read.
func (d *Daemon) recentProcs(ctx context.Context) (procSnapshot, bool) {
	d.procs.mu.Lock()
	defer d.procs.mu.Unlock()
	now := d.now()
	if age := now.Sub(d.procs.at); !d.procs.at.IsZero() && age >= 0 && age < waitReadTTL {
		return d.procs.snap, d.procs.ok
	}
	rctx, cancel := context.WithTimeout(ctx, procReadTimeout)
	defer cancel()
	snap, ok := d.readProcs(rctx)
	d.procs.at, d.procs.snap, d.procs.ok = now, snap, ok
	return snap, ok
}

// withinBackgroundGrace reports whether a running background command is still let run: the agent's last activity
// is within the grace (and within waitMax). With no activity to measure from it is not.
func (d *Daemon) withinBackgroundGrace(a *v1.Agent, waitMax time.Duration) bool {
	if a.LastActivity == nil {
		return false
	}
	return d.now().Sub(a.LastActivity.AsTime()) < min(backgroundGrace, waitMax)
}

// taskToolReadBytes is one page of the conversation read for a running subagent call, and taskToolScanBytes how far
// back the search goes: a call can sit behind a stretch of large tool results, so the pages continue until a call is
// found (an older page whose calls all ended says the rest are ended too, see taskToolRunning).
const (
	taskToolReadBytes = 256 << 10
	taskToolScanBytes = 1 << 20
)

// subagentTools are the tool calls that start a subagent in the agent's own conversation: Claude's `Task` and its
// alias `Agent`.
var subagentTools = map[string]bool{"Task": true, "Agent": true}

// asyncAgentResult begins the tool result of a subagent the CLI starts in the background: the call returns at once
// with that metadata, and the task-notification written when the subagent stops (an event carrying the call's id) is
// what says it ended. A CLI that runs the call to the subagent's end returns its words, which end it too.
const asyncAgentResult = "Async agent launched successfully"

// taskToolRunning reports whether a Claude agent's conversation holds a subagent call that hasn't ended: it still
// runs, so a wait on it would be woken. It reads the conversation backward a page at a time while the pages hold no
// call, up to taskToolScanBytes: a call the conversation has outgrown (a subagent started long before) is no reason
// to hold a wait. A call whose CLI died with the subagent alive never gets its notification and reads as running
// while it stays in the scanned window. Claude only; the other CLIs have no such conversation to read here.
func (d *Daemon) taskToolRunning(ctx context.Context, a *v1.Agent) (bool, error) {
	if a.Kind != claude.Kind || a.SessionId == "" || stopped(a) || !d.rt.adapters.HasCapability(a.Kind, transcript.Cap) {
		return false, nil
	}
	ad, err := d.rt.adapters.Get(a.Kind)
	if err != nil {
		return false, err
	}
	rctx, cancel := context.WithTimeout(ctx, exitWordsRead)
	defer cancel()
	ended := map[string]bool{}
	off, covered := int64(-1), int64(0)
	for covered < taskToolScanBytes {
		res, err := ad.ReadTranscript(rctx, connect.NewRequest(&adapterv1.ReadTranscriptRequest{
			SessionId: a.SessionId, Cwd: d.agentCwd(a), Env: d.agentEnv(a, ""), Offset: off, Backward: true, MaxBytes: taskToolReadBytes}))
		if err != nil {
			return false, err
		}
		calls := 0
		for _, e := range res.Msg.Entries {
			switch e.Kind {
			case v1.TranscriptKind_TRANSCRIPT_KIND_TOOL_RESULT:
				if e.ToolUseId != "" && !strings.HasPrefix(e.Text, asyncAgentResult) {
					ended[e.ToolUseId] = true
				}
			case v1.TranscriptKind_TRANSCRIPT_KIND_EVENT:
				// The subagent's own notification, which the adapter ties to the call it answers.
				if e.ToolUseId != "" {
					ended[e.ToolUseId] = true
				}
			}
		}
		for _, e := range res.Msg.Entries {
			if e.Kind == v1.TranscriptKind_TRANSCRIPT_KIND_TOOL_CALL && subagentTools[e.Tool] && e.ToolUseId != "" {
				calls++
				if !ended[e.ToolUseId] {
					return true, nil
				}
			}
		}
		// An older call's end comes after it in the record: it is in this page or one already read, so a page whose
		// calls all ended ends the search.
		if calls > 0 || res.Msg.AtStart || res.Msg.StartOffset <= 0 {
			return false, nil
		}
		covered += res.Msg.EndOffset - res.Msg.StartOffset
		off = res.Msg.StartOffset
	}
	return false, nil
}

// visibleWork is what a declared wait asks the daemon about: a background command, a subagent, or a helper the agent
// started, running where the daemon can see it. Every part reads the terminal, the process table or the conversation,
// so a caller makes it once.
func (d *Daemon) visibleWork(ctx context.Context, a *v1.Agent) bool {
	if d.backgroundWork(ctx, a) {
		return true
	}
	running, _ := d.taskToolRunning(ctx, a) // a conversation that can't be read shows no subagent
	return running || d.helperRunning(ctx, a)
}
