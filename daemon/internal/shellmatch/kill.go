package shellmatch

import (
	"regexp"
	"runtime"
	"strings"
)

// patternKillers are the commands that signal every process whose name or command line matches: on a host
// several agents share, that is other sessions' processes too.
var patternKillers = map[string]bool{"pkill": true, "killall": true, "killall5": true}

// MatchPatternKill names the kill-by-pattern a shell command line runs, or "": `pkill`, `killall`, and a `kill`
// fed by a lookup of the same kind: `kill $(pgrep -f x)`, `pid=$(pgrep x); kill $pid`, `for p in $(pgrep x); do kill
// $p; done`, `pgrep x | xargs kill`, `pgrep x | while read p; do kill $p; done`, `ps … | grep … | xargs kill`.
// A kill of a PID the agent holds (`kill $!`, `kill "$(cat pidfile)"`, `kill -0 …`) and a lookup by parentage,
// session or group (`pgrep -P <pid>`, which walks one's own children) pass. It reads the line as
// MatchPublishCommand does, and guards against a mistake, not a determined agent.
//
// On Windows the same by name: `taskkill /IM` or `/FI`, `Stop-Process -Name` (`kill -Name`, `spps`), a Stop-Process or
// `.Kill()` fed by `Get-Process <name>`, `wmic process … delete|terminate` and a `Win32_Process` Terminate; a kill by
// PID (`taskkill /PID`, `Stop-Process -Id`) passes. From WSL, `cmd.exe /c` and `powershell.exe -Command` kill Windows'
// processes, so what they run is read the same on every system.
//
// A heredoc that is only text (a note, a commit message, a script an agent writes) is not read. Code fed to an
// interpreter runs, so it is, the commands in its strings too.
func MatchPatternKill(cmdline string) string {
	cmdline = withoutHeredocData(cmdline, textOnly)
	inWindows := cmdline
	if runtime.GOOS != "windows" {
		inWindows = ""
		if at := powershellRE.FindStringIndex(cmdline); at != nil {
			inWindows = cmdline[at[0]:]
		}
	}
	if windowsLookupKill(inWindows) {
		return "Stop-Process of a Get-Process result"
	}
	switch got := matchLine(cmdline, 0, killFinal); got {
	case "kill":
		if capturedLookup(cmdline) || pipedKill(cmdline) {
			return "kill of a pgrep/pidof/ps result"
		}
	default:
		return got
	}
	return ""
}

func killFinal(tokens []string, piped bool) string {
	cmd := CommandName(tokens[0])
	switch {
	case patternKillers[cmd]:
		return cmd
	case cmd == "taskkill":
		for _, a := range tokens[1:] {
			// Git Bash takes `//IM`
			if f := strings.ToLower(strings.TrimLeft(a, "/-")); len(f) < len(a) && (f == "im" || f == "fi") {
				return "taskkill /" + strings.ToUpper(f)
			}
		}
		return ""
	case cmd == "stop-process" || cmd == "spps" || cmd == "kill" && psNamed(tokens[1:]):
		if psNamed(tokens[1:]) {
			return "Stop-Process -Name"
		}
		return ""
	case cmd == "wmic":
		line := strings.ToLower(strings.Join(tokens[1:], " "))
		if strings.Contains(line, "process") && (strings.Contains(line, "delete") || strings.Contains(line, "terminate")) &&
			!strings.Contains(line, "processid=") && !strings.Contains(line, "processid =") {
			return "wmic process terminate"
		}
		return ""
	case cmd == "kill" && len(tokens) > 1 && (tokens[1] == "-0" || tokens[1] == "-l" || tokens[1] == "-L"):
		return "" // sends no signal
	case cmd == "kill":
		return "kill"
	}
	return ""
}

var (
	// a lookup by name or pattern whose output is captured, in a substitution (`$(…)`, backticks): its PIDs are
	// then in a variable, a loop or the kill's own arguments. The lookup's own arguments are group 2.
	capturedRE = regexp.MustCompile("(?:\\$\\(|`)[^)`]*?\\b(pgrep|pidof)\\b([^)`]*)")
	// a ps with a filter, in a substitution
	capturedPsRE = regexp.MustCompile("(?:\\$\\(|`)[^)`]*?\\bps\\b[^)`]*\\|\\s*(?:grep|awk)\\b")
	// a lookup piped on, to `xargs … kill` or a `while read` loop (the loop's kill is in the same line); group 2 is
	// the lookup's own arguments, up to its pipe
	pipedLookupRE = regexp.MustCompile("\\b(pgrep|pidof)\\b([^;&|)`\\n]*)\\|[^;&\\n]*?(?:\\bxargs\\b[^;&\\n]*\\bkill\\b|\\bwhile\\b)")
	pipedPsRE     = regexp.MustCompile("\\bps\\b[^;&|)`\\n]*\\|\\s*(?:grep|awk)\\b[^;&\\n]*\\|[^;&\\n]*\\bxargs\\b[^;&\\n]*\\bkill\\b")
	// pgrep's own flags that bound a lookup to what the caller holds: parent, session, process group (not -G, a
	// group id, which other agents share); a value may be attached (`-P1234`, `--parent=1234`)
	scopeFlagRE = regexp.MustCompile(`(?:^|\s)(?:-[a-zA-Z]*[Psg](?:\s|\d|$)|--(?:parent|session|pgroup)(?:\s|=|$))`)
)

var (
	// PowerShell started as a command, from another shell (WSL's, Git Bash's or cmd's), its path quoted when it has a space
	powershellRE = regexp.MustCompile("(?i)(?:^|[;&|({`\\n]|\\s(?:-\\w*c|//?[ck])\\s+[\"']?)\\s*(?:(?:sudo|env|nohup|timeout|time|exec|command)\\s+(?:-\\S+\\s+|\\d+\\w?\\s+)*)*" +
		"(?:\"[^\"\\n]*[\\\\/]|'[^'\\n]*[\\\\/]|[\"']?(?:[^\\s\"';&|]*[\\\\/])?)(?:powershell|pwsh)(?:\\.exe)?[\"']?\\s")
	// a Get-Process (gps, ps) whose result reaches a Stop-Process (spps, kill) or a .Kill() in the same line; read on
	// Windows, and in what a PowerShell started elsewhere runs, so a Linux `ps aux | grep x` or a line quoting these forms (a grep, a commit message) is not refused
	psLookupKillRE = regexp.MustCompile(`(?i)\b(?:get-process|gps|ps)\b[^|;]*\|[^;]*\b(?:stop-process|spps|kill)\b|` +
		`(?i)\b(?:get-process|gps|ps)\b[^;]*\.kill\(\)|(?i)win32_process\b.*\bterminate\b`)
)

// windowsLookupKill says whether the line kills what a Get-Process by name found (or terminates Win32_Process
// instances): `Get-Process node | Stop-Process`, `(Get-Process node).Kill()`, `gps node | kill`. A Get-Process -Id
// is one's own PID, and passes.
func windowsLookupKill(line string) bool {
	m := psLookupKillRE.FindString(line)
	if m == "" {
		return false
	}
	lower := strings.ToLower(m)
	return !strings.Contains(lower, "-id ") && !strings.Contains(lower, "-id:") && !strings.Contains(lower, "processid")
}

// psNamed says whether PowerShell parameters pick processes by name: -Name (or a prefix, `-n`), or -ProcessName.
func psNamed(args []string) bool {
	for i, a := range args {
		// the value may be attached (`-Name:node`)
		w, attached, _ := strings.Cut(strings.ToLower(a), ":")
		if len(w) > 1 && w[0] == '-' && (strings.HasPrefix("name", w[1:]) || strings.HasPrefix("processname", w[1:]) && len(w) > 2) {
			if attached != "" {
				return true
			}
			// bash's `kill -n 9 <pid>` names a signal by number
			return i+1 >= len(args) || strings.Trim(args[i+1], "0123456789") != ""
		}
	}
	return false
}

func unscoped(name, args string) bool {
	return name == "pidof" || !scopeFlagRE.MatchString(" "+strings.TrimSpace(args))
}

// capturedLookup says whether the line captures PIDs looked up by name or pattern.
func capturedLookup(line string) bool {
	if capturedPsRE.MatchString(line) {
		return true
	}
	for _, m := range capturedRE.FindAllStringSubmatch(line, -1) {
		if unscoped(m[1], m[2]) {
			return true
		}
	}
	return false
}

// pipedKill says whether a lookup by name or pattern is piped into `xargs kill` or a loop that kills.
func pipedKill(line string) bool {
	if pipedPsRE.MatchString(line) {
		return true
	}
	for _, m := range pipedLookupRE.FindAllStringSubmatch(line, -1) {
		if unscoped(m[1], m[2]) {
			return true
		}
	}
	return false
}

// MatchLiveDaemonStop names what a shell line run by an agent would do to the agent-mesh daemon of the host it runs
// on, or "": stop, restart, disable, mask or kill its units or processes (MatchHomeLockout's reading, which also
// counts powering the host off). Every agent of the host runs under that daemon, so stopping it ends them all (an
// agent's `install.sh --uninstall` in a temp HOME did, 2026-12-09: a temp HOME does not isolate `systemctl --user`).
//
// The remote command of `mesh ssh` and `mesh ssh-sudo` is not read here: it runs on another host, and `mesh ssh`
// checks it itself (guardLockout: a working break-glass key, and never this machine). A command substitution in it
// that the local shell runs (`"$(…)"`, a backquote) is still read, as is everything after it on the line. The program
// of `mesh with-host` runs here, so it is read as the command.
//
// The remote command of a plain `ssh` to another host is not read either: it runs there, beside a plain ssh key that
// does not depend on this daemon (docs/releases.md, step 5), so restarting agent-mesh on the knowledge home is
// possible. An ssh to this machine (`localhost`, a loopback or own address, the own host name) is read as a local
// command, and so is an ssh with `$(…)` or a backquote. The body of a heredoc that only feeds `cat`, `tee` or such an
// ssh is data, not commands (a script an agent writes): it is left out (withoutHeredocData).
func MatchLiveDaemonStop(cmdline string) string {
	// An ssh option's command (ProxyCommand…) runs on this machine, wherever the ssh stands: read as a command of its own.
	cmdline = ExposeSSHLocalCommands(withoutMeshRemote(withoutHeredocData(cmdline, textRemote)))
	if m := winDaemonStopRE.FindStringSubmatch(cmdline); m != nil {
		return "stops or removes agent-mesh's logon task (" + strings.TrimSpace(m[1]) + ")"
	}
	for _, m := range meshServiceStopRE.FindAllStringSubmatch(cmdline, -1) {
		if !otherTask(m[0]) {
			return "stops, restarts or removes the agent-mesh daemon (mesh service " + strings.ToLower(m[2]) + ")"
		}
	}
	return MatchHomeLockout([]string{cmdline})
}

// withoutMeshRemote is the line with each `mesh ssh` or `mesh ssh-sudo` command taken out (its remote command runs on
// another host), unless it holds a command substitution, which the local shell runs. The line is cut into simple
// commands at the separators outside quotes, so a quoted remote line (`-- 'a && b'`) stays one command.
func withoutMeshRemote(line string) string {
	if l := strings.ToLower(line); !strings.Contains(l, "ssh") && !strings.Contains(l, "with-host") {
		return line
	}
	// ANSI-C quotes (`$'…\'…'`) and here-documents hide separators from this splitter: such a line is read whole.
	// A `#` comment hides quotes from it too (`… # '`). Any of them: read whole, so the stop matcher sees all of it.
	if strings.Contains(line, "$'") || strings.Contains(line, "<<") || strings.Contains(line, "#") {
		return line
	}
	var out strings.Builder
	start := 0
	flush := func(end int) {
		seg := line[start:end]
		words := shellWords(seg)
		switch sub, i := meshSubcommand(words); sub {
		case "ssh", "ssh-sudo":
			// A command substitution in it runs here: such a segment is read whole.
			if strings.Contains(seg, "$(") || strings.Contains(seg, "`") {
				out.WriteString(seg)
			} else {
				out.WriteString(" ; ")
			}
		case "with-host":
			// Its program runs here: read it as the command (`… -- bash -c '…'` stays a shell with its line).
			prog := withHostProgram(words[i+1:])
			out.WriteString(" ;" + remoteSSHLocalPart(strings.Join(prog, " "), prog) + "; ")
		default:
			out.WriteString(remoteSSHLocalPart(seg, words))
		}
	}
	var quote byte
	for i := 0; i < len(line); i++ {
		c := line[i]
		switch {
		case quote == '\'':
			if c == '\'' {
				quote = 0
			}
		case c == '\\':
			i++
		case quote == '"':
			if c == '"' {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote = c
		case strings.IndexByte(";&|\n\r(){}`", c) >= 0:
			flush(i)
			out.WriteByte(c)
			start = i + 1
		}
	}
	if quote != 0 {
		return line // an unclosed quote: read the line whole
	}
	flush(len(line))
	return out.String()
}

// sshLocalCommandRE is an ssh option that runs a command on this machine, up to its value, in any form OpenSSH takes
// (`-o K=V`, `-oK V`, clustered `-4oK=V`, quoted, any case, behind any wrapper).
var sshLocalCommandRE = regexp.MustCompile(`(?i)(?:proxy|local|knownhosts)command["']?(?:\s*=\s*|\s+)["']?`)

// ExposeSSHLocalCommands puts a separator before each command an ssh option would run here (a ProxyCommand runs on
// this machine), so the stop matcher reads it as a command of its own.
func ExposeSSHLocalCommands(line string) string {
	return sshLocalCommandRE.ReplaceAllString(line, " ; ")
}

// commandIndex is the index of the command word of a simple command's words, past variable assignments and wrappers
// (`timeout 60 …`, `sudo -u x …`); len(words) when there is none.
func commandIndex(words []string) int {
	i := 0
	for i < len(words) {
		w := words[i]
		if assignmentRE.MatchString(w) {
			i++
			continue
		}
		name := CommandName(w)
		values, wrapper := wrapperValueFlags[name]
		if !wrapper || name == "xargs" {
			break
		}
		i++
		for i < len(words) && strings.HasPrefix(words[i], "-") {
			if values[words[i]] {
				i++
			}
			i++
		}
		if name == "timeout" && i < len(words) {
			i++ // its duration
		}
	}
	return i
}

// meshSubcommand is the `mesh` subcommand a simple command's words run, and its index ("" when the command is not
// mesh), past variable assignments and wrappers (`timeout 60 mesh ssh …`) and mesh's own global flags (`mesh --state
// <dir> ssh`).
func meshSubcommand(words []string) (string, int) {
	i := commandIndex(words)
	if i >= len(words) || CommandName(words[i]) != "mesh" {
		return "", 0
	}
	for i++; i < len(words); i++ {
		w := strings.TrimLeft(words[i], "-")
		switch {
		case w == "state" || w == "json":
			i++ // the global flag's value
		case strings.HasPrefix(words[i], "-"):
		default:
			return words[i], i
		}
	}
	return "", 0
}

// withHostProgram is the program and arguments of `mesh with-host`'s words after the subcommand: past its flags
// (`--host <h>`, `--state <dir>`, `--break-glass`) and a `--`.
func withHostProgram(args []string) []string {
	for i := 0; i < len(args); i++ {
		w := strings.TrimLeft(args[i], "-")
		switch {
		case args[i] == "--":
			return args[i+1:]
		case w == "host" || w == "state":
			i++
		case strings.HasPrefix(args[i], "-"):
		default:
			return args[i:]
		}
	}
	return nil
}

// winDaemonStopRE is the stop of the Windows daemon's logon task "agent-mesh" (`mesh service`): schtasks /End, /Delete
// or /Change, or PowerShell's Stop-, Unregister- or Disable-ScheduledTask, naming that task (not agent-mesh-<other>, a
// scratch task of a live check). meshServiceStopRE is `mesh service stop|uninstall|install` (install restarts it) with no --task of its own.
var (
	winDaemonStopRE = regexp.MustCompile(`(?i)(?:^|[\s;&|(` + "`" + `{'"/\\])((?:schtasks(?:\.exe)?\b[^;&|\n]*?[/-](?:end|delete|change)\b|(?:stop|unregister|disable)-scheduledtask\b)[^;&|\n]*?\bagent-mesh(?:$|[\s"';&|)])|` +
		`(?:get-scheduledtask|gst)\b[^;&|\n]*?\bagent-mesh(?:$|[\s"'])[^;\n]*\|\s*(?:stop|unregister|disable)-scheduledtask\b)`)
	meshServiceStopRE = regexp.MustCompile(`(?i)(?:^|[\s;&|(` + "`" + `{'"/\\])mesh(?:\.exe)?["']?((?:\s+-\S+(?:\s+[^-\s;&|]\S*)?)*)\s+service\s+(stop|uninstall|install)\b[^;&|\n]*`)
	taskFlagRE        = regexp.MustCompile(`(?i)--?task(?:=|\s+)["']?([^\s"';&|]+)`)
)

// otherTask says whether a `mesh service` command names a task of its own (--task) other than the live "agent-mesh".
func otherTask(cmd string) bool {
	m := taskFlagRE.FindStringSubmatch(cmd)
	return m != nil && !strings.EqualFold(strings.TrimPrefix(m[1], `\`), "agent-mesh")
}

// DaemonStopAdvice is what a refused stop of the live daemon tells the agent.
func DaemonStopAdvice(what string) string {
	return "refused: it " + what + ". Every agent on this host runs under the host's agent-mesh daemon, so stopping it " +
		"(or the host) ends them all; a temp HOME does not isolate `systemctl --user`. For a live check start a dev meshd " +
		"with a temp state dir of its own (daemon/README.md, \"Live checks\"); installing or upgrading the live daemon " +
		"(./install.sh) is the user's or the root's."
}

// KillAdvice is what a refused pattern kill tells the agent.
func KillAdvice(what string) string {
	return "refused (" + what + "): it signals every process on this machine that matches, other agents' sessions " +
		"included. Kill only a process you started and recorded: keep its PID when you start it ($!, a pidfile, or " +
		"setsid and kill its process group), then `kill <pid>`; to find your own children use `pgrep -P <pid>`."
}
