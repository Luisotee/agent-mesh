// A guard the daemon loads into the OpenCode of every agent (`OPENCODE_CONFIG_CONTENT`'s `plugin`; adapter/opencode
// `PlanLaunch`): no kill by pattern. `pkill`, `killall` and a `kill` fed by `pgrep`/`pidof` signal every process on the
// host that matches, other agents' sessions included, so a bash command that runs one is refused with what to do
// instead. The other adapters check the same in Go (`internal/shellmatch`, `MatchPatternKill`); this is that check
// by regular expression, which reads a command line less exactly. It guards against a mistake, not a determined agent.

import { hostname, networkInterfaces } from "node:os"
import { isIPv4 } from "node:net"

// what may stand between a command's start and the command: a shell keyword, an assignment, or a wrapper with its
// options (`sudo -u x`, `timeout 5`, `xargs -n1`)
const lead =
  "(?:(?:if|then|else|elif|do|while|until|!)\\s+|[A-Za-z_]\\w*=\\S*\\s+|" +
  "(?:sudo|doas|env|nohup|setsid|timeout|time|exec|command|nice|ionice|stdbuf|xargs|systemd-run)\\s+(?:" +
  "(?:-[puEMH]|--(?:property|unit|setenv|description|slice|uid|gid|machine|host|working-directory|nice))\\s+\\S+\\s+|-\\S+\\s+|\\d+[smhd]?\\s+|[A-Za-z_]\\w*=\\S*\\s+|\\{\\}\\s+)*)*"
const start = "(?:^|[;&|(`{\\n]|\\$\\(|\\s-\\w*c\\s+[\"'])\\s*"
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
const winStart = "(?:^|[;&|(`{\\n\"']|\\$\\(|\\s)\\s*(?:[^\\s\"';&|]*[\\\\/])?"
const winKillers = [
  new RegExp(winStart + "taskkill(?:\\.exe)?\\b[^;&|\\n]*\\s(?:-|//?)(?:im|fi)\\b", "i"),
  new RegExp(winStart + "(?:stop-process|spps|kill)\\b[^;&|\\n]*\\s-(?:n|na|nam|name|processname)\\b(?!:?\\s*\\d+\\b)", "i"),
  /\bwmic(?:\.exe)?\b(?![^;&|\n]*processid)[^;&|\n]*\bprocess\b[^;&|\n]*\b(?:delete|terminate)\b/i,
]
const winLookupKillers = [
  /\b(?:get-process|gps|ps)\b(?![^|;]*-id\b)[^|;]*\|[^;]*\b(?:stop-process|spps|kill)\b/i,
  /\b(?:get-process|gps|ps)\b(?![^;]*-id\b)[^;]*\.kill\(\)/i,
  /\bwin32_process\b.*\bterminate\b/i,
]
// PowerShell's lookups are read where PowerShell runs: on Linux `ps aux | grep x` is not a kill.
const WIN = process.platform === "win32"
// a shell that reads its argument as a command. From WSL, cmd.exe and powershell.exe kill Windows' processes, so what
// they run is read on every system.
const shellRun = new RegExp(
  start + lead + "(?:\"[^\"\\n]*[\\\\/]|'[^'\\n]*[\\\\/]|[\"']?(?:[^\\s\"';&|]*[\\\\/])?)(cmd|powershell|pwsh|start-process|saps|start|iex|invoke-expression|eval|(?:ba|z|da)?sh)(?:\\.exe)?[\"']?(?=\\s)",
  "gi",
)
// the line without its quoted texts of more than one word: a grep or a commit message that names a kill runs none
// (every quoted text is stepped over in turn, so an apostrophe inside "don't" opens none)
const quotedText = WIN ? /"[^"\n]*"|'[^'\n]*'/g : /\\.|"(?:\\.|[^"\\\n])*"|'[^'\n]*'/g
const withoutQuotedText = (s) => s.replace(quotedText, (q) => (/^["'][^]*\s/.test(q) ? '""' : q))
// what a shell started before `at` is given: up to the end of its command, quotes included
const commandFrom = (s, at) => {
  let quote = ""
  for (let i = at; i < s.length; i++) {
    if (!WIN && s[i] === "\\" && quote !== "'") i++ // `\|` is the started shell's own pipe
    else if (quote) {
      if (s[i] === quote) quote = ""
    } else if (s[i] === "'" || s[i] === '"') quote = s[i]
    else if (";&|\n".includes(s[i])) return s.slice(at, i)
  }
  return s.slice(at)
}

const killsWindows = (command) => {
  const bare = withoutQuotedText(command)
  if (winKillers.some((re) => re.test(bare)) || (WIN && winLookupKillers.some((re) => re.test(bare)))) return true
  return [...command.matchAll(shellRun)].some((m) => {
    const run = commandFrom(command, m.index + m[0].length)
    const windows = WIN || /^(?:cmd|powershell|pwsh|start-process|saps|start)$/i.test(m[1])
    return winKillers.some((re) => re.test(run)) || (windows && winLookupKillers.some((re) => re.test(run)))
  })
}

const killsByPattern = (raw) => {
  // a heredoc that is only text (a note, a commit message, a script an agent writes) runs nothing; code fed to an interpreter does
  const command = withoutHeredocData(raw, true)
  return (
    killers.test(command) ||
    killsWindows(command) ||
    (hasKill.test(command) &&
      (capturedPs.test(command) || pipedPs.test(command) || unscopedIn(captured, command) || unscopedIn(pipedLookup, command)))
  )
}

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
// a dotted quad without leading zeros (what Go's net.ParseIP accepts)
const canonicalV4 = /^(?:(?:25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)\.){3}(?:25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)$/
const ownAddresses = () => {
  const own = new Set()
  for (const list of Object.values(networkInterfaces()))
    for (const a of list ?? []) own.add(normalizeIP(a.address.split("%")[0]) ?? a.address.toLowerCase())
  return own
}
// an IPv6 address in the URL parser's compressed form, or null
const normalizeIP = (h) => {
  if (!h.includes(":")) return h
  try {
    return new URL("http://[" + h + "]/").hostname.slice(1, -1)
  } catch {
    return null
  }
}
const isLocalAddress = (h) => {
  if (isIPv4(h)) return h.startsWith("127.") || h === "0.0.0.0" || ownAddresses().has(h)
  const n = normalizeIP(h)
  if (n === null) return false
  if (n === "::1" || n === "::") return true
  const mapped = /^::ffff:([0-9a-f]{1,4}):([0-9a-f]{1,4})$/.exec(n) // ::ffff:a.b.c.d
  if (mapped) {
    const hi = parseInt(mapped[1], 16)
    const lo = parseInt(mapped[2], 16)
    return isLocalAddress([hi >> 8, hi & 255, lo >> 8, lo & 255].join("."))
  }
  return ownAddresses().has(n)
}
// whether an ssh destination is this machine (`shellmatch.isLocalHost`): localhost and its /etc/hosts names, a loopback
// or own address, the own host name, a numeric form ssh would read as an address that is no canonical one here, and a
// destination the shell expands: all local, the careful side. A name is never resolved.
const isLocalHost = (dest) => {
  let h = dest.trim().toLowerCase()
  if (/[$~*?{}`\\]/.test(h) || h.indexOf("[") > 0) return true
  h = h.replace(/^ssh:\/\//, "")
  if (h.includes("@")) h = h.slice(h.lastIndexOf("@") + 1)
  h = h.split(/[/?]/)[0]
  if (h.startsWith("[")) {
    const e = h.indexOf("]")
    if (e > 0) h = h.slice(1, e)
  } else if (h.split(":").length === 2) h = h.split(":")[0]
  h = h.replace(/\.$/, "").split("%")[0]
  if (h === "" || h === "localhost" || h.endsWith(".localhost") || h === "localhost.localdomain") return true
  if (h === "ip6-localhost" || h === "ip6-loopback") return true
  if (numericHost.test(h) && !canonicalV4.test(h)) return true
  const hn = hostname().toLowerCase()
  if (h === hn || h === hn.split(".")[0]) return true
  return isLocalAddress(h)
}
// an ssh `-o HostName=…` option: where the connection really goes
const hostNameOption = /hostname(?:\s*=\s*|\s+)["']?([^\s"';]+)/gi
const sshRunsHere = (dest, text) =>
  isLocalHost(dest) || [...text.matchAll(hostNameOption)].some((m) => isLocalHost(m[1]))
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
// a command word's name: the last element of a path, lower case, without .exe (`shellmatch.CommandName`)
const baseName = (w) => w.replace(/^.*[/\\]/, "").toLowerCase().replace(/(?<=.)\.(?:exe|cmd|bat|com|ps1)$/, "")
// wrappers and the options of theirs that take the next word as a value (`shellmatch.wrapperValueFlags`)
const wrapperValueFlags = {
  command: [], builtin: [], nohup: [], time: [], stdbuf: [], setsid: [], call: [],
  exec: ["-a"],
  sudo: ["-u", "-g", "-C", "-D", "-h", "-p", "-r", "-t", "-U"],
  doas: ["-u", "-C"],
  nice: ["-n"],
  ionice: ["-c", "-n", "-p"],
  timeout: ["-s", "-k", "--signal", "--kill-after"],
  env: ["-u", "-C", "--unset", "--chdir"],
}
// the index of the command word in a simple command's words, past assignments and wrappers (`shellmatch.commandIndex`)
const commandIndex = (words) => {
  let i = 0
  while (i < words.length) {
    const w = words[i]
    if (/^[A-Za-z_][A-Za-z0-9_]*=/.test(w)) {
      i++
      continue
    }
    const name = baseName(w)
    if (!Object.hasOwn(wrapperValueFlags, name)) break
    i++
    while (i < words.length && words[i].startsWith("-")) {
      if (wrapperValueFlags[name].includes(words[i])) i++
      i++
    }
    if (name === "timeout" && i < words.length) i++ // its duration
  }
  return i
}
const remoteSSHLocalPart = (seg) => {
  if (seg.includes("$(") || seg.includes("`")) return seg
  const all = shellWords(seg)
  const at = commandIndex(all)
  if (at >= all.length || baseName(all[at]) !== "ssh") return seg
  const words = all.slice(at + 1)
  const found = sshDestination(words)
  if (!found) return seg
  const rest = words.slice(found.n + 1)
  if (new RegExp(sshLocalCommand.source, "i").test(rest.join(" "))) return seg // an option after the destination that runs a command here
  if (sshRunsHere(found.dest, seg)) return seg + " ; " + rest.join(" ") + " ; "
  return " " + all.slice(0, at + 1).join(" ") + " " + words.slice(0, found.n).join(" ") + " "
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
// the quote state at the end of s, read from the state `open` ("", ' or "), and whether it met a backslash or a # outside
// quotes, which withoutHeredocData does not try to follow
const quoteScan = (open, s) => {
  let tainted = false
  for (let i = 0; i < s.length; i++) {
    const c = s[i]
    if (open === "'") {
      if (c === "'") open = ""
    } else if (c === "\\") {
      tainted = true
      i++
    } else if (open === '"') {
      if (c === '"') open = ""
    } else if (c === "'" || c === '"') open = c
    else if (c === "#") tainted = true
  }
  return [open, tainted]
}
// a message fed to a command (`git commit -F -`, `mesh send --body -`)
const messageFeeder = (name, args) =>
  (name === "git" && ["commit", "tag", "notes"].some((w) => args.includes(w))) ||
  (name === "gh" && ["pr", "issue", "release", "api"].includes(args[0])) ||
  (name === "mesh" && ["send", "ask", "spawn"].includes(args[0]))
// an interpreter on a heredoc's line, behind a wrapper or a pipe too
const interpreter = /(?:^|[\s/;&|(])(?:python[\d.]*|node|bun|deno|ruby|perl|php)(?:\.exe)?(?:\s|$)/
// with `textOnly` a message is data and what an ssh runs on another host is not; without, the other way round
const dataFeeder = (before, textOnly) => {
  let quote = ""
  for (let i = 0; i < before.length; i++) {
    // the last separator outside quotes starts the command
    const c = before[i]
    if (quote) {
      if (c === quote) quote = ""
    } else if (c === "'" || c === '"') quote = c
    else if (c === "(" || c === "`") return false // a command or process substitution: its output may be run
    else if (";&|){}".includes(c)) {
      before = before.slice(i + 1)
      i = -1
    }
  }
  const all = shellWords(before)
  const at = commandIndex(all)
  if (at >= all.length) return false
  const name = baseName(all[at])
  if (name === "cat" || name === "tee") return true
  if (textOnly) return messageFeeder(name, all.slice(at + 1))
  if (name !== "ssh") return false
  const found = sshDestination(all.slice(at + 1))
  return found !== null && !sshRunsHere(found.dest, before)
}
// with `textOnly`, code fed to an interpreter is also read string by string: `os.system("…")` runs what it quotes
const withoutHeredocData = (line, textOnly = false) => {
  if (!line.includes("<<") || line.includes("<<<")) return line
  const lines = line.split("\n")
  const out = []
  let open = "" // the quote a line starts in
  for (let i = 0; i < lines.length; i++) {
    const l = lines[i]
    const ms = [...l.matchAll(heredoc)]
    const keep = () => {
      out.push(l)
      open = quoteScan(open, l)[0]
    }
    if (open || ms.length !== 1) {
      keep()
      continue
    }
    const m = ms[0]
    // the operator must be one the shell reads (outside quotes, before any comment), its delimiter word ending where bash's does
    const [st, tainted] = quoteScan("", l.slice(0, m.index))
    const next = l[m.index + m[0].length]
    if (st || tainted || (next !== undefined && !" \t\r;|&<>()".includes(next))) {
      keep()
      continue
    }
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
    if (end < 0 || !dataFeeder(l.slice(0, m.index), textOnly) || after.includes("|") || after.includes(">(") || (!quoted && (body.includes("$(") || body.includes("`")))) {
      keep()
      if (textOnly && interpreter.test(l.slice(0, m.index) + " " + after)) out.push(body.replace(/["']/g, "\n"))
      continue
    }
    const kept = l.slice(0, m.index) + " " + after
    out.push(kept)
    open = quoteScan(open, kept)[0]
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
