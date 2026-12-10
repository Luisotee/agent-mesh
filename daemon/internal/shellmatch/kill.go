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
// PID (`taskkill /PID`, `Stop-Process -Id`) passes.
func MatchPatternKill(cmdline string) string {
	if runtime.GOOS == "windows" && windowsLookupKill(cmdline) {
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
			if f := strings.ToLower(a); f == "/im" || f == "-im" || f == "/fi" || f == "-fi" {
				return "taskkill " + strings.ToUpper(f)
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
	// a Get-Process (gps, ps) whose result reaches a Stop-Process (spps, kill) or a .Kill() in the same line; read on
	// Windows only, so a Linux `ps aux | grep x` or a line quoting these forms (a grep, a commit message) is not refused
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
func MatchLiveDaemonStop(cmdline string) string {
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
