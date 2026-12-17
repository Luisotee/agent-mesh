// A guard the daemon loads into the OpenCode of every agent (`OPENCODE_CONFIG_CONTENT`'s `plugin`; adapter/opencode
// `PlanLaunch`): no kill by pattern. `pkill`, `killall` and a `kill` fed by `pgrep`/`pidof` signal every process on the
// host that matches, other agents' sessions included, so a bash command that runs one is refused with what to do
// instead. The other adapters check the same in Go (`internal/shellmatch`, `MatchPatternKill`); this is that check
// by regular expression, which reads a command line less exactly. It guards against a mistake, not a determined agent.

// what may stand between a command's start and the command: a shell keyword, an assignment, or a wrapper with its
// options (`sudo -u x`, `timeout 5`, `xargs -n1`)
const lead =
  "(?:(?:if|then|else|elif|do|while|until|!)\\s+|[A-Za-z_]\\w*=\\S*\\s+|" +
  "(?:sudo|doas|env|nohup|setsid|timeout|time|exec|command|nice|ionice|stdbuf|xargs)\\s+(?:-\\S+\\s+|\\d+[smhd]?\\s+|[A-Za-z_]\\w*=\\S*\\s+|\\{\\}\\s+)*)*"
const start = "(?:^|[;&|(`{\\n]|\\$\\(|\\s-c\\s+[\"'])\\s*"
const killers = new RegExp(start + lead + "(?:\\S*/)?(?:pkill|killall5?)(?=\\s|$|[;&|)`])")
const hasKill = new RegExp("(?:" + start + ")" + lead + "(?:\\S*/)?kill(?!\\s+-[0lL]\\b)(?=\\s|$|[;&|)`])")

// pgrep's own flags that keep a lookup to what the caller holds: parent, session, process group (not -G, a group id);
// a value may be attached (`-P1234`, `--parent=1234`)
const scoped = /(?:^|\s)(?:-[a-zA-Z]*[Psg](?:\s|\d|$)|--(?:parent|session|pgroup)(?:\s|=|$))/
const unscopedIn = (re, line) => {
  for (const m of line.matchAll(re)) if (m[1] === "pidof" || !scoped.test(" " + m[2].trim())) return true
  return false
}
const captured = /(?:\$\(|`)[^)`]*?\b(pgrep|pidof)\b([^)`]*)/g
const capturedPs = /(?:\$\(|`)[^)`]*?\bps\b[^)`]*\|\s*(?:grep|awk)\b/
const pipedLookup = /\b(pgrep|pidof)\b([^;&|)`\n]*)\|[^;&\n]*?(?:\bxargs\b[^;&\n]*\bkill\b|\bwhile\b)/g
const pipedPs = /\bps\b[^;&|)`\n]*\|\s*(?:grep|awk)\b[^;&\n]*\|[^;&\n]*\bxargs\b[^;&\n]*\bkill\b/

// the same by name on Windows, where OpenCode without Git Bash runs PowerShell or cmd (`shellmatch.MatchPatternKill`):
// taskkill by image name or filter, Stop-Process (spps, PowerShell's kill) by -Name, a Stop-Process or .Kill() fed by
// Get-Process, wmic's and Win32_Process's terminate. A kill by PID (`taskkill /PID`, `Stop-Process -Id`) passes.
const winStart = "(?:^|[;&|(`{\\n]|\\$\\(|\\s)\\s*(?:\\S*[\\\\/])?"
const winKillers = [
  new RegExp(winStart + "taskkill(?:\\.exe)?\\b[^;&|\\n]*\\s[/-](?:im|fi)\\b", "i"),
  new RegExp(winStart + "(?:stop-process|spps|kill)\\b[^;&|\\n]*\\s-(?:n|na|nam|name|processname)\\b(?!:?\\s*\\d+\\b)", "i"),
  /\b(?:get-process|gps|ps)\b(?![^|;]*-id\b)[^|;]*\|[^;]*\b(?:stop-process|spps|kill)\b/i,
  /\b(?:get-process|gps|ps)\b(?![^;]*-id\b)[^;]*\.kill\(\)/i,
  /\bwmic(?:\.exe)?\b(?![^;&|\n]*processid)[^;&|\n]*\bprocess\b[^;&|\n]*\b(?:delete|terminate)\b/i,
  /\bwin32_process\b.*\bterminate\b/i,
]

// The Windows forms are read on Windows only: on Linux `ps aux | grep x` is not a kill, and a line quoting them (a grep,
// a commit message) is not refused.
const WIN = process.platform === "win32"

const killsByPattern = (command) =>
  killers.test(command) ||
  (WIN && winKillers.some((re) => re.test(command))) ||
  (hasKill.test(command) &&
    (capturedPs.test(command) || pipedPs.test(command) || unscopedIn(captured, command) || unscopedIn(pipedLookup, command)))

// a stop of the live daemon every agent runs under (`shellmatch.MatchLiveDaemonStop`): systemctl's or service's stop,
// restart, disable, mask or kill verb and an agent-mesh unit in the same command, in either order (`service agent-mesh
// stop`). A temp HOME does not isolate `systemctl --user`.
const daemonStop = new RegExp(
  start + lead + "(?:\\S*/)?(?:systemctl|service)\\b" +
    "(?=[^;&|\\n]*\\b(?:stop|restart|kill|disable|mask|try-restart|reload-or-restart|condrestart|isolate)\\b)" +
    "(?=[^;&|\\n]*(?:agent-mesh|\\bmeshd\\b|\\bmesh-term\\b))",
)

// and on Windows its logon task "agent-mesh" (`mesh service`): schtasks /End, /Delete or /Change, PowerShell's Stop-,
// Unregister- or Disable-ScheduledTask, or `mesh service stop|uninstall|install` with no --task of its own (a scratch
// task named agent-mesh-<other> is a live check's).
const winDaemonStop =
  /(?:^|[\s;&|(`{'"/\\])(?:schtasks(?:\.exe)?\b[^;&|\n]*?[/-](?:end|delete|change)\b|(?:stop|unregister|disable)-scheduledtask\b)[^;&|\n]*?\bagent-mesh(?:$|[\s"';&|)])/i
const winDaemonStopPiped = /\b(?:get-scheduledtask|gst)\b[^;&|\n]*?\bagent-mesh(?:$|[\s"'])[^;\n]*\|\s*(?:stop|unregister|disable)-scheduledtask\b/i
const meshServiceStop =
  /(?:^|[\s;&|(`{'"/\\])mesh(?:\.exe)?["']?(?:\s+-\S+(?:\s+[^-\s;&|]\S*)?)*\s+service\s+(?:stop|uninstall|install)\b[^;&|\n]*/gi
// a `mesh service` command that names a task of its own other than the live "agent-mesh" (a live check's)
const otherTask = (cmd) => {
  const m = /--?task(?:=|\s+)["']?([^\s"';&|]+)/i.exec(cmd)
  return m !== null && m[1].replace(/^\\/, "").toLowerCase() !== "agent-mesh"
}
// the remote command of `mesh ssh` and `mesh ssh-sudo` runs on another host and `mesh ssh` checks it itself
// (`shellmatch.MatchLiveDaemonStop`): each such simple command (cut at separators outside quotes) is taken out, keeping
// the `$(…)` and backquoted commands in it that the local shell runs. `mesh with-host`'s program runs here: it is read
// as the command.
const meshSSH = new RegExp(
  "^\\s*" + lead + "(?:\\S*/)?mesh(?:\\.exe)?(?:\\s+--?(?:state|json)(?:=\\S+|\\s+\\S+)|\\s+-\\S+)*\\s+ssh(?:-sudo)?(?:\\s|$)",
  "i",
)
const meshWithHost = new RegExp(
  "^\\s*" + lead + "(?:\\S*/)?mesh(?:\\.exe)?(?:\\s+--?(?:state|json)(?:=\\S+|\\s+\\S+)|\\s+-\\S+)*\\s+with-host" +
    "(?:\\s+--?(?:host|state)(?:=\\S+|\\s+\\S+)|\\s+--?break-glass)*(?:\\s+--)?(?=\\s|$)",
  "i",
)
const localSubstitutions = (seg) => {
  const subs = []
  let quote = ""
  for (let i = 0; i < seg.length; i++) {
    const c = seg[i]
    if (quote === "'") {
      if (c === "'") quote = ""
    } else if (c === "\\") i++
    else if (c === "'" && quote === "") quote = c
    else if (c === '"') quote = quote === '"' ? "" : c
    else if (c === "`") {
      const j = seg.indexOf("`", i + 1)
      subs.push(seg.slice(i + 1, j < 0 ? seg.length : j))
      i = j < 0 ? seg.length : j
    } else if (c === "$" && seg[i + 1] === "(") {
      let depth = 1
      let j = i + 2
      for (; j < seg.length && depth > 0; j++) depth += seg[j] === "(" ? 1 : seg[j] === ")" ? -1 : 0
      subs.push(seg.slice(i + 2, depth === 0 ? j - 1 : j))
      i = j - 1
    }
  }
  return subs
}
const withoutMeshRemote = (line) => {
  if (!/ssh|with-host/i.test(line)) return line
  // ANSI-C quotes ($'…\'…') and here-documents hide separators from this splitter: such a line is read whole
  if (line.includes("$'") || line.includes("<<")) return line
  let out = ""
  let start = 0
  const flush = (end) => {
    const seg = line.slice(start, end)
    const bare = seg.replace(/["']/g, "")
    // `mesh with-host`'s program runs here: it is read as the command
    if (meshSSH.test(bare)) out += " ;" + localSubstitutions(seg).join(";") + "; "
    else if (meshWithHost.test(seg)) {
      // ssh runs a ProxyCommand, LocalCommand or KnownHostsCommand here, through the shell: each -o value is a command
      const prog = seg.replace(meshWithHost, "")
      out += " ;" + (/^\s*(?:\S*\/)?ssh\s/i.test(prog) ? prog.replace(/-o\s*["']?\w+(?:=|\s+)/gi, " ; ") : prog) + "; "
    }
    else out += seg
  }
  let quote = ""
  for (let i = 0; i < line.length; i++) {
    const c = line[i]
    if (quote === "'") {
      if (c === "'") quote = ""
    } else if (c === "\\") i++
    else if (quote === '"') {
      if (c === '"') quote = ""
    } else if (c === "'" || c === '"') quote = c
    else if (";&|\n\r(){}`".includes(c)) {
      flush(i)
      out += c
      start = i + 1
    }
  }
  if (quote) return line // an unclosed quote: read the line whole
  flush(line.length)
  return out
}
const stopsDaemon = (raw) => {
  const command = withoutMeshRemote(raw)
  return (
    daemonStop.test(command) ||
    winDaemonStop.test(command) ||
    winDaemonStopPiped.test(command) ||
    [...command.matchAll(meshServiceStop)].some((m) => !otherTask(m[0]))
  )
}

export const KillGuard = async () => ({
  "tool.execute.before": async (input, output) => {
    if (input.tool !== "bash") return
    const command = String(output.args?.command ?? "")
    if (stopsDaemon(command)) {
      throw new Error(
        "agent-mesh: refused, that stops the live agent-mesh daemon every agent on this host runs under, and stopping it " +
          "ends them all (a temp HOME does not isolate `systemctl --user`). For a live check start a dev meshd with a temp " +
          "state dir of its own; installing or upgrading the live daemon (./install.sh) is the user's or the root's.",
      )
    }
    if (killsByPattern(command)) {
      throw new Error(
        "agent-mesh: refused, a kill by pattern (pkill, killall, kill of a pgrep/pidof result, taskkill /IM, Stop-Process " +
          "-Name) signals every process on " +
          "this machine that matches, other agents' sessions included. Kill only a process you started and recorded: keep " +
          "its PID when you start it ($!, a pidfile, or setsid and kill its process group), then `kill <pid>`; to find " +
          "your own children use `pgrep -P <pid>`.",
      )
    }
  },
})
