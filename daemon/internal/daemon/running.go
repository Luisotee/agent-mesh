package daemon

// What an agent has going on beside its turn, kept in the store so that it survives the machine: a restart kills the
// processes that would show it, and an agent idle at its prompt for hours beside a long script is not a finished one
// (restart.go reads it). Three things are kept, in one meta row per agent, written only when they change:
//
//   - what its CLI said goes on when the last turn ended (Claude Code names its commands, subagents and timers;
//     Antigravity says only that something does);
//   - what the process table shows once a minute: the commands under its terminal, and what it left running detached
//     (`nohup`, `setsid`), which keeps the agent's id in its environment;
//   - the job a lead says it waits on (`mesh send parent --type wait --on job`), for what runs where nothing here shows
//     it: another machine, a container.
//
// A command line can hold a password, and this text is stored and later told to a model: likely secrets are hidden and
// the line is cut before it is stored (shownWork).

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	goruntime "runtime"
	"slices"
	"strings"
	"time"

	"connectrpc.com/connect"

	adapterv1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/adapter/v1"
	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/claude"
	"github.com/Luisotee/agent-mesh/daemon/internal/adapter/codex"
	"github.com/Luisotee/agent-mesh/daemon/internal/auth"
	"github.com/Luisotee/agent-mesh/daemon/internal/proc"
	"github.com/Luisotee/agent-mesh/daemon/internal/shellmatch"
	"github.com/Luisotee/agent-mesh/daemon/internal/store"
)

const (
	runningKept = 20 // commands kept per agent
	// runningMisses is how many looks in a row must miss a command before it is over: a machine on its way down ends
	// the agents' commands first, and a look in between must not take that for finished work.
	runningMisses = 2
	leadJobFor    = 24 * time.Hour // how long a lead's declared job holds with no `--until`
)

// runningWork is an agent's row.
type runningWork struct {
	Turn []turnWork `json:"turn,omitempty"`
	Seen []seenWork `json:"seen,omitempty"`
	Job  *leadJob   `json:"job,omitempty"`
}

type turnWork struct {
	What  string `json:"what"`
	Timer bool   `json:"timer,omitempty"`
}

type seenWork struct {
	What   string `json:"what"`
	Missed int    `json:"missed,omitempty"`
}

type leadJob struct {
	What  string    `json:"what"`
	Until time.Time `json:"until"`
}

func runningKey(agentID string) string { return "running:" + agentID }

func readRunning(r store.Reader, agentID string) (runningWork, error) {
	var w runningWork
	v, err := r.Meta(runningKey(agentID))
	if errors.Is(err, store.ErrNotFound) || err == nil && v == "" {
		return w, nil
	}
	if err != nil {
		return w, err
	}
	return w, json.Unmarshal([]byte(v), &w)
}

// editRunning changes an agent's row, and writes it when that changed anything. A row that can't be read starts anew.
func editRunning(tx *store.Tx, agentID string, edit func(*runningWork)) error {
	was, err := tx.Meta(runningKey(agentID))
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	w, err := readRunning(tx.Reader, agentID)
	if err != nil {
		w = runningWork{}
	}
	edit(&w)
	now := ""
	if len(w.Turn) > 0 || len(w.Seen) > 0 || w.Job != nil {
		b, err := json.Marshal(w)
		if err != nil {
			return err
		}
		now = string(b)
	}
	if now == was {
		return nil
	}
	return tx.PutMeta(runningKey(agentID), now)
}

// lines is what was going on at a moment, each thing once.
func (w runningWork) lines(at time.Time) []string {
	var out []string
	add := func(s string) {
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	for _, t := range w.Turn {
		add(t.What)
	}
	for _, s := range w.Seen {
		add(s.What)
	}
	if w.Job != nil && at.Before(w.Job.Until) {
		add(w.Job.What)
	}
	return out
}

// ── what the CLI says ──

// noteOpenWork keeps what an agent's CLI says goes on after the turn that ended, in place of what it said before. For a
// hook's events only: a turn the daemon itself calls ended (an interrupt) says nothing of what goes on. A CLI
// started again has lost all but the timers it restores; one that only compacted has lost nothing.
func noteOpenWork(tx *store.Tx, a *v1.Agent, evs []*adapterv1.AgentEvent) error {
	for _, ev := range evs {
		var edit func(*runningWork)
		if te := ev.GetTurnEnded(); te != nil {
			edit = func(w *runningWork) {
				w.Turn = nil
				for _, o := range te.Open[:min(len(te.Open), runningKept)] {
					w.Turn = append(w.Turn, turnWork{What: shownWork(o.What), Timer: o.Timer})
				}
			}
		} else if ss := ev.GetSessionStarted(); ss != nil && ss.Source != "compact" {
			edit = func(w *runningWork) {
				w.Turn = slices.DeleteFunc(w.Turn, func(t turnWork) bool { return !t.Timer || ss.Source != "resume" })
			}
		} else {
			continue
		}
		if err := editRunning(tx, a.Id, edit); err != nil {
			return err
		}
	}
	return nil
}

// ── what the process table shows ──

// seesAllWork reports whether nothing an agent of this CLI runs on this machine escapes the daemon: Claude Code says
// itself what goes on, and every command of Codex on a unix host has a terminal of its own. The others can have work that
// shows nowhere: a single command OpenCode or Grok Build runs in the background replaces its shell and looks like any
// server of theirs, Antigravity (`/schedule`) and Copilot (`/after`, `/every`) set timers, and on Windows a command has
// no terminal to tell it by.
func seesAllWork(kind string) bool {
	return kind == claude.Kind || kind == codex.Kind && goruntime.GOOS != "windows"
}

// envOwner is the agent a process belongs to by its environment ("" for none), for as long as the pid is the same process.
type envOwner struct {
	start uint64
	agent string
}

// lookRunning records what every live agent has running now. Called once a minute by restartAliveLoop, its only caller,
// which owns d.envOwners.
func (d *Daemon) lookRunning(ctx context.Context) {
	if d.rt.term == nil {
		return
	}
	r := d.store.Read(ctx)
	agents, err := r.AgentsWithTerminals()
	if err != nil {
		return
	}
	agents = slices.DeleteFunc(agents, func(a *v1.Agent) bool { return stopped(a) || isAdopted(a) || a.RemoteId != "" })
	if len(agents) == 0 {
		return
	}
	snap, ok := d.readProcs(ctx)
	if !ok {
		return
	}
	var found map[string][]string
	found, d.envOwners = runningNow(agents, snap, d.envOwners)
	edits := map[string]func(*runningWork){}
	for id, cmds := range found {
		w, err := readRunning(r, id)
		if seen := lookedAt(w.Seen, cmds); err != nil || !slices.Equal(seen, w.Seen) {
			edits[id] = func(w *runningWork) { w.Seen = lookedAt(w.Seen, cmds) }
		}
	}
	if len(edits) == 0 {
		return
	}
	err = d.store.Write(ctx, meshdActor, "", func(tx *store.Tx) error {
		for id, edit := range edits {
			if err := editRunning(tx, id, edit); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil && ctx.Err() == nil {
		d.log.Warn("recording what the agents have running", "err", err)
	}
}

// lookedAt is the commands known before with one more look at what runs now.
func lookedAt(was []seenWork, now []string) []seenWork {
	var out []seenWork
	for _, s := range was {
		if slices.Contains(now, s.What) {
			s.Missed = 0
		} else if s.Missed++; s.Missed >= runningMisses {
			continue
		}
		out = append(out, s)
	}
	for _, cmd := range now {
		if len(out) < runningKept && !slices.ContainsFunc(out, func(s seenWork) bool { return s.What == cmd }) {
			out = append(out, seenWork{What: cmd})
		}
	}
	return out
}

// runningNow is what each agent whose process is up runs, as text to store, and the environments read, for the next look.
func runningNow(agents []*v1.Agent, snap procSnapshot, known map[int]envOwner) (map[string][]string, map[int]envOwner) {
	out := map[string][]string{}
	inTerminal := map[int]bool{}
	for _, a := range agents {
		pid := snap.pids[a.TerminalId]
		if pid <= 0 {
			continue // its process is going or gone: what it ran is not over by its own doing
		}
		for _, id := range proc.Tree(pid, snap.table) {
			inTerminal[id] = true
		}
		out[a.Id] = []string{}
		if a.Kind == claude.Kind {
			for _, cmd := range claudeCommands(snap.table, pid) {
				out[a.Id] = append(out[a.Id], shownWork(cmd))
			}
		} else if cmd, ok := backgroundShellOf(a.Kind, withoutToolServers(snap.table, pid), pid); ok {
			out[a.Id] = append(out[a.Id], shownWork(cmd))
		}
	}
	owners := make(map[int]envOwner, len(snap.table))
	byPID := make(map[int]proc.Info, len(snap.table))
	for _, p := range snap.table {
		byPID[p.PID] = p
		if inTerminal[p.PID] || len(p.Argv) == 0 {
			continue
		}
		o, ok := known[p.PID]
		if !ok || o.start != p.StartTicks {
			o = envOwner{start: p.StartTicks}
			if env, err := proc.Environ(p.PID); err == nil { // another user's can't be read, and is no agent's
				o.agent = env["AGENT_MESH_AGENT"]
			}
		}
		owners[p.PID] = o
	}
	for _, p := range snap.table {
		id := owners[p.PID].agent
		if _, live := out[id]; !live || keepsOthers(p) || !topOfItsWork(p, byPID, owners) {
			continue
		}
		if cmd := shownWork(quotedArgv(p.Argv)); !slices.Contains(out[id], cmd) {
			out[id] = append(out[id], cmd)
		}
	}
	return out, owners
}

// quotedArgv is a process's arguments as one line, the value of several words in quotes, so that shownWork sees where a
// secret ends.
func quotedArgv(argv []string) string {
	out := make([]string, len(argv))
	for i, arg := range argv {
		name := ""
		if at := strings.IndexByte(arg, '='); at > 0 && !strings.ContainsAny(arg[:at], " \t\n") {
			name, arg = arg[:at+1], arg[at+1:]
		}
		if strings.ContainsAny(arg, " \t\n") {
			if strings.Contains(arg, `"`) {
				arg = "'" + arg + "'"
			} else {
				arg = `"` + arg + `"`
			}
		}
		out[i] = name + arg
	}
	return strings.Join(out, " ")
}

// topOfItsWork reports whether a detached process of an agent is the one to name: no helper server, nor below one or
// below another process already named.
func topOfItsWork(p proc.Info, byPID map[int]proc.Info, owners map[int]envOwner) bool {
	if isHelperServer(p) {
		return false
	}
	id := owners[p.PID].agent
	for range 64 { // a pid table read while it changes can hold a cycle
		up, ok := byPID[p.PPID]
		if !ok || owners[up.PID].agent != id {
			return true
		}
		if isHelperServer(up) || !keepsOthers(up) {
			return false
		}
		p = up
	}
	return false
}

// keepsOthers reports whether a process only holds others, which are looked at themselves: a terminal multiplexer, or a
// shell sitting at its prompt.
func keepsOthers(p proc.Info) bool {
	switch shellmatch.CommandName(p.Argv[0]) {
	case "tmux", "tmux: server", "screen", "zellij":
		return true
	}
	return len(p.Argv) == 1 && isShellArgv([]string{strings.TrimPrefix(p.Argv[0], "-")}) // a login shell is `-bash`
}

// helperServers are programs that stay behind by themselves after the command that started them: none is work of the
// agent's. One missing here costs its agent a turn after a restart, and the note it gets names it.
var helperServers = map[string]bool{
	"adb": true, "gopls": true, "rust-analyzer": true, "clangd": true, "watchman": true, "sccache": true, "eslint_d": true,
	"prettierd": true, "gpg-agent": true, "ssh-agent": true, "dirmngr": true, "scdaemon": true, "keyboxd": true,
	"dbus-daemon": true, "dbus-launch": true, "gitstatusd": true,
	"chrome": true, "chromium": true, "chromium-browser": true, "google-chrome": true, "chrome-headless-shell": true,
	"headless_shell": true, "chrome_crashpad_handler": true, "firefox": true, "msedge": true,
}

// helperArgs name the ones that run under another program (`java`, `node`) or as a mode of one.
var helperArgs = []string{"GradleDaemon", "KotlinCompileDaemon", "gradle-daemon", "tsserver", "typingsInstaller",
	"language-server", "langserver", "fsmonitor--daemon", "credential-cache--daemon", "nailgun", "VBCSCompiler", "MSBuild.dll",
	"nx/src/daemon", "xai-grok-agent-host", "grok-agent-host-supervisor"}

func isHelperServer(p proc.Info) bool {
	name := shellmatch.CommandName(p.Argv[0])
	switch name {
	case "opencode", "codex", "copilot", "grok", "agy", "claude": // a CLI's own shared service, not a run of it
		return slices.ContainsFunc(p.Argv[1:], func(a string) bool {
			return a == "serve" || a == "service" || a == "daemon" || a == "app-server"
		})
	}
	if helperServers[name] || strings.HasPrefix(p.Argv[0], "ssh: ") { // an ssh connection kept open for the next command
		return true
	}
	return slices.ContainsFunc(helperArgs, func(h string) bool { return argvHas(p.Argv, h) })
}

// withoutToolServers is the table without the tool servers (MCP) a CLI starts through a package runner: `npx` runs them
// as `sh -c <server>`, which reads like a command of the agent's. The CLIs start commands through a shell of their own or
// on a terminal of its own, so a runner directly under the CLI, on its terminal or on none, is never one.
func withoutToolServers(table []proc.Info, pid int) []proc.Info {
	var tty uint64
	for _, p := range table {
		if p.PID == pid {
			tty = p.TTY
		}
	}
	drop := map[int]bool{}
	for _, p := range table {
		if p.PPID != pid || p.TTY != 0 && p.TTY != tty || len(p.Argv) == 0 {
			continue
		}
		runner := false
		switch shellmatch.CommandName(p.Argv[0]) {
		case "npm", "npx", "pnpm", "bunx", "uv", "uvx", "docker":
			runner = true
		case "node":
			runner = argvHas(p.Argv, "npx-cli") || argvHas(p.Argv, "npm-cli")
		default:
			runner = strings.HasPrefix(p.Argv[0], "npm ") // npm sets its own title: `npm exec <server>`
		}
		if runner {
			for _, id := range proc.Tree(p.PID, table) {
				drop[id] = true
			}
		}
	}
	if len(drop) == 0 {
		return table
	}
	return slices.DeleteFunc(slices.Clone(table), func(p proc.Info) bool { return drop[p.PID] })
}

// ── what is stored of a command line ──

// workSecrets are the ways a command line carries a secret that the scan of a note (scan.go) does not know: a variable
// or a flag named for one, a header, a user with a password. Each hides its last group. They hide too much rather than
// too little: the line only has to remind the agent what it ran.
var workSecrets = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\b(?:[a-z0-9_]*(?:pass|pwd|secret|token|key|credential|auth)[a-z0-9_]*|(?:[a-z0-9_]*_)?pw)=("[^"]*"?|'[^']*'?|[^\s"']+)`),
	regexp.MustCompile(`(?i)(?:^|\s)--?(?:[a-z0-9-]*(?:pass|pwd|secret|token|key|credential|auth)[a-z0-9-]*|pw)[\s=]+("[^"]*"?|'[^']*'?|[^\s"']+)`),
	regexp.MustCompile(`(?i)\b(?:cookie|[a-z_-]*(?:pass|pwd|secret|token|key|credential|auth)[a-z_-]*)[\\"']*\s*:\s*(\\"[^"]*"?|"[^"]*"?|'[^']*'?|[^"'\n]+)`),
	regexp.MustCompile(`://(?:[^\s/@:]*:)?([^\s/@]+)@`),
	regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY[A-Z ]*-----([\s\S]+)`),
	regexp.MustCompile(`\b(?:echo|printf)\s+((?:"[^"]*"|'[^']*'|[^|"'\n])+)\|[^|\n]*(?:sudo|login|stdin|passwd|with-token)`),
	regexp.MustCompile(`<<<\s*("[^"]*"?|'[^']*'?|[^\s"']+)`),
	regexp.MustCompile(`\bredis-cli\b[^|;&\n]*?\s-a\s*("[^"]*"?|'[^']*'?|[^\s"']+)`),
	regexp.MustCompile(`\blogin\b[^|;&\n]*?\s-p\s*("[^"]*"?|'[^']*'?|[^\s"']+)`),
	regexp.MustCompile(`\b(?:7z[a-z]*|rar|unrar|zip|unzip)\b[^|;&\n]*?\s-(?:h?p|P)\s*("[^"]*"?|'[^']*'?|[^\s"']+)`),
	regexp.MustCompile(`(?i)(?:^|\s)(?:-u|--user|--proxy-user)[\s=]*("[^"]*"?|'[^']*'?|[^\s"':]+:[^\s"']+)`),
	regexp.MustCompile(`\bsshpass\s+-p\s*("[^"]*"?|'[^']*'?|[^\s"']+)`),
	regexp.MustCompile(`\b(?:mysql|mysqldump|mysqladmin|mariadb|mariadb-dump)\b[^|;&\n]*?\s-p("[^"]*"?|'[^']*'?|[^\s"']+)`),
}

const (
	workRead     = 4 << 10 // bytes of a command line looked at: far more than is shown
	hiddenSecret = "[hidden]"
)

// shownWork is a command line as it is stored and shown: one line, cut, its likely secrets hidden first.
func shownWork(cmd string) string {
	if len(cmd) > workRead {
		cmd = cmd[:utf8Floor(cmd, workRead)]
	}
	for _, re := range workSecrets {
		var b strings.Builder
		last := 0
		for _, m := range re.FindAllStringSubmatchIndex(cmd, -1) {
			b.WriteString(cmd[last:m[2]])
			b.WriteString(hiddenSecret)
			last = m[3]
		}
		cmd = b.String() + cmd[last:]
	}
	var b strings.Builder
	last := 0
	for _, f := range findSecrets(cmd) {
		b.WriteString(cmd[last:f.start])
		b.WriteString(hiddenSecret)
		last = f.end
	}
	return orDefault(cutLine(b.String()+cmd[last:], commandShown), "a command")
}

// ── a lead's declared job ──

// isLeadWait reports whether a send is a lead's wait to a parent it does not have: kept for a restart (leadWaits).
func isLeadWait(r store.Reader, actor *v1.Actor, m *v1.SendMessageRequest) bool {
	if m.To != "parent" || m.Type != v1.MessageType_MESSAGE_TYPE_WAIT || actor.GetClass() != v1.ActorClass_ACTOR_CLASS_ROOT {
		return false
	}
	a, err := r.GetAgent(actor.Id)
	return err == nil && a.ParentId == ""
}

// leadWaits keeps the job a lead says it waits on, in place of the one before, until its `until` (24 hours with none; 0
// ends it). It is no message: nobody reads it but the daemon, which wakes the lead after a restart for it, and the
// apps, which show it.
func (d *Daemon) leadWaits(ctx context.Context, procedure string, req *connect.Request[v1.SendMessageRequest]) (*connect.Response[v1.SendMessageResponse], error) {
	m, actor := req.Msg, auth.ActorFrom(ctx)
	if strings.TrimSpace(m.OnPr) != "" || m.On != "" && m.On != waitOnJob {
		return nil, invalid("a lead's wait is on a job (--on job): ask a person in your chat, and only a worker waits on a PR")
	}
	if strings.TrimSpace(m.Body) == "" {
		return nil, invalid("say what you wait on and how to check it (--body)")
	}
	until, ends := d.now().Add(leadJobFor), strings.TrimSpace(m.Until) == "0"
	if !ends && strings.TrimSpace(m.Until) != "" {
		var err error
		if until, err = parseWaitUntil(m.Type, m.Until, d.now()); err != nil {
			return nil, err
		}
	}
	out := &v1.SendMessageResponse{}
	_, err := d.write(ctx, m.Meta, procedure, out, func(tx *store.Tx) error {
		out.Note = "kept until " + holdWhen(until, d.now()) + ": a restart wakes you for it. When it ends: `mesh send parent --type wait --until 0 --body ended`."
		if ends {
			out.Note = "ended: a restart no longer wakes you for it."
		}
		return editRunning(tx, actor.Id, func(w *runningWork) {
			w.Job = nil
			if !ends {
				w.Job = &leadJob{What: shownWork(m.Body), Until: until}
			}
		})
	})
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(out), nil
}

// moveLeadJob gives a lead's declared job to its successor.
func moveLeadJob(tx *store.Tx, from, to string) error {
	was, err := readRunning(tx.Reader, from)
	if err != nil || was.Job == nil {
		return nil // one that can't be read is no reason to refuse the move
	}
	if err := editRunning(tx, to, func(w *runningWork) { w.Job = was.Job }); err != nil {
		return err
	}
	return editRunning(tx, from, func(w *runningWork) { w.Job = nil })
}

// leadJobWait is a lead's declared job as what it waits on, nil for none.
func leadJobWait(r store.Reader, a *v1.Agent, now time.Time) *v1.AgentWait {
	if a.Role != v1.AgentRole_AGENT_ROLE_ROOT {
		return nil
	}
	w, err := readRunning(r, a.Id)
	if err != nil || w.Job == nil || !now.Before(w.Job.Until) {
		return nil
	}
	// Without its `until`, which the apps would word as the time it goes on by itself.
	return waitOf(v1.AgentWaitKind_AGENT_WAIT_KIND_DECLARED, w.Job.What)
}
