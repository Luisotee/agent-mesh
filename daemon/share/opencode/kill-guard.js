// A guard the daemon loads into the OpenCode of every agent (`OPENCODE_CONFIG_CONTENT`'s `plugin`; adapter/opencode
// `PlanLaunch`): no kill by pattern. `pkill`, `killall` and a `kill` fed by `pgrep`/`pidof` signal every process on the
// host that matches, other agents' sessions included, so a bash command that runs one is refused with what to do
// instead. The other adapters check the same in Go (`internal/shellmatch`, `MatchPatternKill`); this is that check
// by regular expression, which reads a command line less exactly. It guards against a mistake, not a determined agent.

import { hostname, networkInterfaces } from "node:os"

// what may stand between a command's start and the command: a shell keyword, an assignment, or a wrapper with its
// options (`sudo -u x`, `timeout 5`, `xargs -n1`)
const lead =
  "(?:(?:if|then|else|elif|do|while|until|!)\\s+|[A-Za-z_]\\w*=\\S*\\s+|" +
  "(?:sudo|doas|env|nohup|setsid|timeout|time|exec|command|nice|ionice|stdbuf|xargs|systemd-run)\\s+(?:" +
  "(?:-[puEMH]|--(?:property|unit|setenv|description|slice|uid|gid|machine|host|working-directory|nice))\\s+\\S+\\s+|-\\S+\\s+|\\d+[smhd]?\\s+|[A-Za-z_]\\w*=\\S*\\s+|\\{\\}\\s+)*)*"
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
// (`shellmatch.MatchLiveDaemonStop`): each such simple command (cut at separators outside quotes) is taken out, unless
// it holds a `$(…)` or backquoted command, which the local shell runs. `mesh with-host`'s program runs here: it is read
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
// a plain `ssh` to another host: its remote command runs there (`shellmatch.remoteSSHLocalPart`), so only the command and
// its options are read here; an ssh to this machine runs it here (the remote command is read as a command of its own),
// and one with `$(…)` or a backquote is read whole. A name is never resolved: an ssh config alias of this machine passes.
const sshValueFlags = "BbcDEeFIiJLlmOoPpQRSWw"
const plainSSH = new RegExp("^\\s*" + lead + "(?:\\S*/)?ssh(?:\\.exe)?(?=\\s|$)", "i")
const sshDestination = (args) => {
  for (let i = 0; i < args.length; i++) {
    const w = args[i]
    if (w === "--") return i + 1 < args.length ? { n: i + 1, dest: args[i + 1] } : null
    if (w.length < 2 || w[0] !== "-") return { n: i, dest: w }
    for (let j = 1; j < w.length; j++) {
      if (!sshValueFlags.includes(w[j])) continue
      if (j + 1 === w.length) i++ // the value is the next word
      break
    }
  }
  return null
}
const numericHost = /^(?:0x[0-9a-f]+|\d+)(?:\.(?:0x[0-9a-f]+|\d+))*$/
const isLocalHost = (dest) => {
  let h = dest.trim().toLowerCase().replace(/^ssh:\/\//, "")
  if (h.includes("@")) h = h.slice(h.lastIndexOf("@") + 1)
  h = h.split(/[/?]/)[0]
  if (h.startsWith("[")) {
    const e = h.indexOf("]")
    if (e > 0) h = h.slice(1, e)
  } else if (h.split(":").length === 2) h = h.split(":")[0]
  h = h.replace(/\.$/, "").split("%")[0]
  if (h === "" || h === "localhost" || h.endsWith(".localhost")) return true
  const v4 = /^(\d+)\.(\d+)\.(\d+)\.(\d+)$/.exec(h)
  if (numericHost.test(h) && !(v4 && v4.slice(1).every((n) => Number(n) <= 255))) return true
  const hn = hostname().toLowerCase()
  if (h === hn || h === hn.split(".")[0]) return true
  if (v4 && (v4[1] === "127" || h === "0.0.0.0")) return true
  if (h === "::1" || h === "::") return true
  for (const list of Object.values(networkInterfaces()))
    for (const a of list ?? []) if (a.address.toLowerCase() === h) return true
  return false
}
// a command's words with their quotes taken off (`shellmatch.shellWords`)
const shellWords = (s) => {
  const words = []
  let cur = ""
  let inWord = false
  let quote = ""
  for (let i = 0; i < s.length; i++) {
    const c = s[i]
    if (quote) {
      if (c === quote) quote = ""
      else if (quote === '"' && c === "\\" && i + 1 < s.length) cur += s[++i]
      else cur += c
    } else if (c === "'" || c === '"') {
      quote = c
      inWord = true
    } else if (c === "\\" && i + 1 < s.length) {
      cur += s[++i]
      inWord = true
    } else if (/\s/.test(c)) {
      if (inWord) words.push(cur)
      cur = ""
      inWord = false
    } else {
      cur += c
      inWord = true
    }
  }
  if (inWord) words.push(cur)
  return words
}
const remoteSSHLocalPart = (seg) => {
  const bare = seg.replace(/["']/g, "")
  const m = plainSSH.exec(bare)
  if (!m || seg.includes("$(") || seg.includes("`")) return seg
  const all = shellWords(seg)
  const at = all.findIndex((w) => /^(?:\S*\/)?ssh(?:\.exe)?$/i.test(w))
  if (at < 0) return seg
  const words = all.slice(at + 1)
  const found = sshDestination(words)
  if (!found) return seg
  const head = all.slice(0, at + 1).join(" ") + " " + words.slice(0, found.n).join(" ")
  if (isLocalHost(found.dest)) return seg + " ; " + words.slice(found.n + 1).join(" ") + " ; "
  return " " + head + " "
}
// an ssh option that runs a command on this machine, up to its value, in any form OpenSSH takes (-o K=V, -oK V,
// clustered -4oK=V, quoted, any case, behind any wrapper)
const sshLocalCommand = /(?:proxy|local|knownhosts)command["']?(?:\s*=\s*|\s+)["']?/gi
const withoutMeshRemote = (line) => {
  if (!/ssh|with-host/i.test(line)) return line
  // ANSI-C quotes ($'…\'…') and here-documents hide separators from this splitter: such a line is read whole
  // a # comment hides quotes from it too (… # '): any of them, and the line is read whole
  if (line.includes("$'") || line.includes("<<") || line.includes("#")) return line
  let out = ""
  let start = 0
  const flush = (end) => {
    const seg = line.slice(start, end)
    const bare = seg.replace(/["']/g, "")
    // `mesh with-host`'s program runs here: it is read as the command
    // a command substitution in it runs here: such a segment is read whole
    if (meshSSH.test(bare)) out += seg.includes("$(") || seg.includes("`") ? seg : " ; "
    else if (meshWithHost.test(seg)) {
      // ssh runs a ProxyCommand, LocalCommand or KnownHostsCommand here, through the shell: each -o value is a command
      out += " ;" + remoteSSHLocalPart(seg.replace(meshWithHost, "")) + "; "
    }
    else out += remoteSSHLocalPart(seg)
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
// the body of a data heredoc left out (`shellmatch.withoutHeredocData`): its command is `cat`, `tee` or an ssh to another
// host, its line goes on to no pipe, and an unquoted delimiter's body holds no `$(` or backquote. A body fed to anything
// else (`bash <<EOF`), one with no terminator, and a line with more than one heredoc or a `<<<` stay.
const heredoc = /<<(-?)[ \t]*(?:'([^'\n]+)'|"([^"\n]+)"|\\?([A-Za-z0-9_]+))/g
const dataFeeder = (before) => {
  const cut = Math.max(...[...";&|(){}`"].map((c) => before.lastIndexOf(c)))
  const seg = before.slice(cut + 1).replace(/["']/g, "")
  const cat = new RegExp("^\\s*" + lead + "(?:\\S*/)?(?:cat|tee)(?=\\s|$)", "i")
  if (cat.test(seg)) return true
  const m = plainSSH.exec(seg)
  if (!m) return false
  const all = shellWords(before.slice(cut + 1))
  const at = all.findIndex((w) => /^(?:\S*\/)?ssh(?:\.exe)?$/i.test(w))
  const found = at < 0 ? null : sshDestination(all.slice(at + 1))
  return found !== null && !isLocalHost(found.dest)
}
const withoutHeredocData = (line) => {
  if (!line.includes("<<") || line.includes("<<<")) return line
  const lines = line.split("\n")
  const out = []
  for (let i = 0; i < lines.length; i++) {
    const l = lines[i]
    const ms = [...l.matchAll(heredoc)]
    if (ms.length !== 1) {
      out.push(l)
      continue
    }
    const m = ms[0]
    const quoted = m[2] !== undefined || m[3] !== undefined
    const delim = m[2] ?? m[3] ?? m[4]
    let end = -1
    for (let j = i + 1; j < lines.length; j++) {
      let t = lines[j].replace(/\r$/, "")
      if (m[1] === "-") t = t.replace(/^\t+/, "")
      if (t === delim) {
        end = j
        break
      }
    }
    const body = end > i ? lines.slice(i + 1, end).join("\n") : ""
    const after = l.slice(m.index + m[0].length)
    if (end < 0 || !dataFeeder(l.slice(0, m.index)) || after.includes("|") || (!quoted && (body.includes("$(") || body.includes("`")))) {
      out.push(l)
      continue
    }
    out.push(l.slice(0, m.index) + " " + after)
    i = end
  }
  return out.join("\n")
}
const stopsDaemon = (raw) => {
  // an ssh option's command (ProxyCommand…) runs on this machine wherever the ssh stands: read as a command of its own
  const command = withoutMeshRemote(withoutHeredocData(raw)).replace(sshLocalCommand, " ; ")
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
