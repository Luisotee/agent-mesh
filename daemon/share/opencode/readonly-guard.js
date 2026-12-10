// A guard the daemon loads into the OpenCode of an asker, a reviewer and a planner (`OPENCODE_CONFIG_CONTENT`'s `plugin`;
// adapter/opencode `PlanLaunch`). It closes two things OpenCode 1.19.6's permissions leave open in their bash, both
// checked live; it runs before every tool call.
//
// 1. A bare redirect. Their bash is fenced by permission patterns (`readOnlyBash`), but OpenCode asks for nothing when
//    a command line has no command in it, so `> file`, `>> file` or `2> file` runs with no rule seen and truncates or
//    creates a file. A bash command that holds a `>` is refused: the patterns already deny a `>` in any command they
//    see, so no read-only command is lost.
// 2. A file outside the worktree. The `external_directory` rule refuses the read tool and `cat` there, but the scan
//    only looks at a few commands: `head`, `tail`, `wc`, `grep`, `find`, `stat`, `file`, `jq`, `diff` and `awk` read
//    `/etc/hostname` or `~/.ssh/config` with no rule asked. A bash command that names a path under a place the agent
//    has no business reading (`/etc`, `/root`, `/home`, `/var` but its scratch, `/proc`, `/sys`, `/mnt`, `/srv`, `/boot`,
//    `~`, `$HOME`, or `..` out of the worktree) is refused, unless it is under the worktree, the run's folder, the
//    share, the repo's checkout (a planner's `AGENT_MESH_READ_DIRS`) or the toolchain and scratch dirs the `external_directory` rule allows (`toolchainDirs`, adapter/opencode).
//    A word is read as the shell reads it, quotes and backslashes removed and its braces expanded (each word judged),
//    an option's attached value (`-f/x`) included, a glob judged by its literal part (`/e?c/x` as `/`, so a link a
//    wildcard would match is not seen), `~user` refused, and every path, relative ones and the `workdir` too, judged
//    where its links lead (a link a PR head committed, a `..` after it included).
//    What it can't see: a path a variable (other than HOME) or a substitution spells, a command that builds one
//    (`bash -c`, an interpreter, a program file), and a command that follows links on its own while it walks a folder
//    (`grep -R`, `find -L`, `rg -L`): a guard against a mistake and against a hostile PR's plain instructions, not a
//    determined agent (SECURITY.md, "What the guards promise").
import { lstatSync, readlinkSync } from "node:fs"
// On Windows (OpenCode pinned to Git Bash, or its PowerShell) a path comes as `C:\x`, `C:/x` or Git Bash's `/c/x`:
// the guard reads every one as `/c/x` and compares paths case-blind, as Windows does; fsPath turns it back for node's
// fs calls (node reads `/c/x` as `\c\x` on the current drive).
const WIN = process.platform === "win32"
const posix = (p) => (WIN && p ? p.replace(/\\/g, "/").replace(/^([A-Za-z]):(?=\/|$)/, (_, d) => "/" + d.toLowerCase()) : p)
// drives is a command line with its Windows paths spelt as the guard reads them: the profile's variables as $HOME, a
// path that starts with a drive, $HOME or `~` with its backslashes as slashes (PowerShell's separator; under Git Bash
// such a backslash is an escape, so this reads more paths, never fewer), then `C:/` as `/c/`.
const drives = (s) => {
  if (!WIN) return s
  s = s.replace(/\$\{env:userprofile\}|\$env:userprofile|%userprofile%/gi, "$HOME")
  s = s.replace(/(^|[\s"'=<>;&|(])((?:[A-Za-z]:|\$HOME|~)\\[^\s"'`;&|<>()]*)/g, (_, b, w) => b + w.replace(/\\/g, "/"))
  return s.replace(/(^|[\s"'=<>;&|(])([A-Za-z]):[\\/]/g, (_, b, d) => b + "/" + d.toLowerCase() + "/")
}
const fsPath = (p) => (WIN ? p.replace(/^\/([A-Za-z])(?=\/|$)/, "$1:") : p)
const fold = (p) => (WIN ? p.toLowerCase() : p)
const norm = (p) => {
  const out = []
  for (const seg of p.split("/")) {
    if (seg === "" || seg === ".") continue
    if (seg === "..") out.pop()
    else out.push(seg)
  }
  return "/" + out.join("/")
}
const under = (p, dir) => {
  if (!dir) return false
  const d = fold(norm(dir))
  p = fold(p)
  return d === "/" ? true : p === d || p.startsWith(d + "/")
}
const SENSITIVE = ["/etc", "/root", "/home", "/var", "/proc", "/sys", "/mnt", "/srv", "/boot"].concat(
  WIN ? ["/c/users", "/c/windows", "/c/programdata"] : [],
)
// real is a path with its links resolved, as the shell's command will open it: the part that exists resolved link by
// link, the rest kept as text. A worktree's committed link (`docs/cfg -> /home`) is judged where it leads. It takes
// the path as written, never normalised first: `link/../x` is `x` beside where the link leads, not beside the link.
const real = (p, depth = 0) => {
  // Part by part, as the kernel walks it: node's and Bun's `realpathSync` (`.native` too) collapse a `..` as text first.
  const segs = p.split("/")
  let cur = "/"
  for (let i = 0; i < segs.length; i++) {
    const s = segs[i]
    if (!s || s === ".") continue
    if (s === "..") {
      cur = cur.slice(0, cur.lastIndexOf("/")) || "/"
      continue
    }
    const next = cur === "/" ? "/" + s : cur + "/" + s
    let st
    try {
      st = lstatSync(fsPath(next))
    } catch {
      return norm(next + "/" + segs.slice(i + 1).join("/")) // the rest doesn't exist: kept as text
    }
    if (st.isSymbolicLink() && depth < 40) {
      const t = posix(readlinkSync(fsPath(next)))
      cur = real(t.startsWith("/") ? t : cur + "/" + t, depth + 1)
    } else cur = next
  }
  return cur
}
const GLOB = /[*?[]/
// braces expands a word's brace expressions as bash does (`a{b,c}d`, nested, `{1..3}`, `{a..e}`), every result a word;
// null when there would be more than BRACE_CAP of them (the caller refuses). A `{` after `$` (`${VAR}`) and a brace with
// neither a top-level comma nor a sequence (`{print}`) stay as they are.
const BRACE_CAP = 256
const braces = (w) => {
  const out = []
  const go = (s) => {
    if (out.length > BRACE_CAP) return
    for (let i = s.indexOf("{"); i >= 0; i = s.indexOf("{", i + 1)) {
      if (i > 0 && s[i - 1] === "$") continue
      let depth = 0
      let j = i
      const commas = []
      for (; j < s.length; j++) {
        if (s[j] === "{") depth++
        else if (s[j] === "}" && --depth === 0) break
        else if (s[j] === "," && depth === 1) commas.push(j)
      }
      if (j >= s.length) return void out.push(s) // no closing brace: the rest is text
      const body = s.slice(i + 1, j)
      let alts = null
      if (commas.length) {
        alts = []
        let from = i + 1
        for (const c of commas) {
          alts.push(s.slice(from, c))
          from = c + 1
        }
        alts.push(s.slice(from, j))
      } else {
        const m = body.match(/^(-?\d+|[A-Za-z])\.\.(-?\d+|[A-Za-z])(?:\.\.(-?\d+))?$/)
        if (m) {
          const num = /\d/.test(m[1])
          const a = num ? Number(m[1]) : m[1].charCodeAt(0)
          const b = num ? Number(m[2]) : m[2].charCodeAt(0)
          const step = Math.max(1, Math.abs(Number(m[3] || 1)))
          if (Math.abs(b - a) / step > BRACE_CAP) return void (out.length = BRACE_CAP + 1)
          alts = []
          for (let k = a; a <= b ? k <= b : k >= b; k += a <= b ? step : -step) alts.push(num ? String(k) : String.fromCharCode(k))
        }
      }
      if (!alts) continue // `{print}`: text, look for the next brace
      for (const alt of alts) go(s.slice(0, i) + alt + s.slice(j + 1))
      return
    }
    out.push(s)
  }
  go(w)
  return out.length > BRACE_CAP ? null : out
}
const reads = (command, cwd, workdir, env) => {
  const home = posix(env.HOME || (WIN ? env.USERPROFILE || "" : ""))
  // TMPDIR only as edit-guard.js takes it: absolute, not `/` and not HOME, which would allow every path.
  const tmp = posix(env.TMPDIR || (WIN ? env.TEMP || "" : ""))
  const tmpOK = tmp.startsWith("/") && norm(tmp) !== "/" && (!home || norm(tmp) !== norm(home))
  const allowed = [cwd, posix(env.AGENT_MESH_RUN_DIR), posix(env.AGENT_MESH_SHARE), tmpOK ? tmp : "", ...(env.AGENT_MESH_READ_DIRS || "").split(WIN ? ";" : ":").map(posix), "/tmp", "/var/tmp", "/usr/local/go", "/usr/lib/go"]
  for (const rel of [".local/go", "go", ".cache/go-build", ".local/opt"]) if (home) allowed.push(home + "/" + rel)
  const allowedReal = allowed.filter(Boolean).map((a) => real(norm(a)))
  const ok = (p) => allowedReal.some((a) => under(p, a))
  const homeReal = home ? real(norm(home)) : ""
  // A path outside the allowed dirs under HOME or a SENSITIVE root; for a glob's literal part (`/e?c/x` is judged as
  // `/`), also one that holds such a place.
  const outside = (p, glob) => {
    if (ok(p)) return false
    const places = homeReal ? [homeReal, ...SENSITIVE] : SENSITIVE
    return places.some((s) => under(p, s) || (glob && under(s, p)))
  }
  // The directory the command runs in must be one of the allowed ones (a relative `workdir` is read against the worktree):
  // a `workdir` such as `/opt`, or a link to one, would otherwise make a bare `head passwd` read outside it.
  const wdReal = workdir ? real(workdir) : ""
  if (workdir && !ok(wdReal)) return workdir
  // judge is a word as a path the command would open: where it leads when that is outside the allowed dirs, else "".
  const judge = (w) => {
    if (/^~[^/]/.test(w)) return w // `~user/…`: another user's home
    // The path as the shell opens it, not normalised (real resolves each link before a `..` after it).
    let p = ""
    if (/^(~|\$HOME|\$\{HOME\})(\/|$)/.test(w)) p = home + "/" + w.replace(/^(~|\$HOME|\$\{HOME\})/, "")
    else if (w.startsWith("/")) p = w
    else if (w && wdReal && !w.includes("$")) p = wdReal + "/" + w // relative: through a link it may lead out
    else return ""
    // A glob is judged by its literal part, the segments before the first that holds a wildcard (so a link the
    // wildcard would match is not seen: `x*/passwd` with `x -> /etc`).
    const segs = p.split("/")
    const g = segs.findIndex((s) => GLOB.test(s))
    const glob = g >= 0
    if (glob) p = segs.slice(0, g).join("/") || "/"
    const r = real(p)
    if (outside(r, glob)) return r === norm(p) ? r : `${p} (it leads to ${r})`
    return ""
  }
  for (const raw of command.split(/[\s;&|()<`]+/)) {
    // The shell's quote and backslash removal (`/"etc"/x`, `\/etc/x`, `"$HOME"/x`), then its brace expansion
    // (`/e{tc,x}/x`, `{/etc/x,}`), each word it makes judged on its own; too many words is refused. `${HOME}` is HOME's
    // spelling, not a brace.
    const words = braces(raw.replace(/["'\\]/g, "").replaceAll("${HOME}", "$HOME"))
    if (!words) return `${raw} (a brace expansion of more than ${BRACE_CAP} words)`
    for (let w of words) {
      const eq = w.indexOf("=")
      if (eq > 0 && /^[A-Za-z_-]/.test(w) && !w.startsWith("/")) w = w.slice(eq + 1) // `--dir=/etc`, `VAR=/etc`
      if (w.startsWith("-")) {
        if (w.startsWith("--")) continue // a long option's value comes after `=` (above) or as the next word
        // A short option's attached value: `-f<path>` (relative ones too), and an absolute or `~` one after a bundle
        // (`-rf/etc/x`). Each is judged like a word of its own.
        const vals = [w.slice(2)]
        const at = w.search(/[/~]/)
        if (at > 2 && /^-[A-Za-z]+$/.test(w.slice(0, at))) vals.push(w.slice(at))
        for (const v of vals) {
          const hit = v && judge(v)
          if (hit) return hit
        }
        continue
      }
      const hit = judge(w)
      if (hit) return hit
    }
  }
  return ""
}
export const ReadOnlyGuard = async ({ directory } = {}) => ({
  "tool.execute.before": async (input, output) => {
    if (input.tool !== "bash") return
    const command = drives(String(output.args?.command ?? ""))
    if (command.includes(">")) {
      throw new Error("agent-mesh: a read-only agent's bash takes no redirect (a `>` in the command), so it can't write a file")
    }
    const cwd = directory ? norm(posix(directory)) : ""
    const wd = output.args?.workdir ? posix(String(output.args.workdir)) : ""
    const workdir = wd ? (wd.startsWith("/") ? wd : cwd + "/" + wd) : cwd // as written: reads() resolves it
    const outside = reads(command, cwd, workdir, process.env)
    if (outside) {
      throw new Error(`agent-mesh: a read-only agent's bash reads only its worktree, the run's folder, the share and the toolchain: ${outside} is outside them`)
    }
  },
})
