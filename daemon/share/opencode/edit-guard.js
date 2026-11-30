// A guard the daemon loads into the OpenCode of a worker (`OPENCODE_CONFIG_CONTENT`'s `plugin`; adapter/opencode
// `PlanLaunch`). OpenCode's permission rules deny the edit tools outside the worktree, but a shell redirect is no
// command to its scanner: `echo x > ../../main/file` writes the file with no rule seen (checked live on 1.19.6). The
// repo's main checkout, the share and the toolchain are read-only to an agent, so a redirect that names a path outside
// the worktree, the run's folder and the scratch dirs is refused before the command runs.
//
// The command is read with a small quote-aware scan: a `>` or a `cd` inside a quoted string is text, a redirect glued
// to a word (`cmd>file`) counts, and a quoted target (`> "$D/x"`) or `cd` argument is read whole. A relative target is
// resolved against the last `cd` of the same command; a `cd` whose target can't be read (a variable, a substitution,
// `cd -`) leaves the base unknown, and a relative redirect after it is refused rather than assumed to be in the
// worktree. A path a variable spells in the target itself is left alone, and a command that writes through a tool the
// guard does not read (`tee`, `cp`, `mv`, `dd of=`, `sed -i`) is not caught: a guard against a mistake, not a
// determined agent (as the kill guard is). A read-only or planning agent loads readonly-guard.js instead, which
// refuses every redirect.
const under = (p, dir) => {
  if (!dir) return false
  const d = dir.replace(/\/+$/, "")
  return p === d || p.startsWith(d + "/")
}
// norm collapses ".", ".." and empty segments of an absolute path; a path that walks above root keeps its root.
const norm = (p) => {
  const out = []
  for (const seg of p.split("/")) {
    if (seg === "" || seg === ".") continue
    if (seg === "..") out.pop()
    else out.push(seg)
  }
  return "/" + out.join("/")
}
// maskQuotes blanks the inside of '…' and "…" (same length), so an operator or a cd inside a quoted string is not
// read as one; a backslash-escaped quote inside double quotes is kept.
const maskQuotes = (s) => {
  const out = s.split("")
  let q = ""
  let i = 0
  while (i < s.length) {
    const c = s[i]
    if (q) {
      out[i] = " "
      if (q === '"' && c === "\\" && i + 1 < s.length) {
        out[i + 1] = " "
        i += 2
        continue
      }
      if (c === q) q = ""
      i++
      continue
    }
    if (c === '"' || c === "'") {
      q = c
      out[i] = " "
    }
    i++
  }
  return out.join("")
}
// readArg reads one shell word of the original command from p: a quoted string's content, or an unquoted run.
const readArg = (command, p) => {
  while (p < command.length && /\s/.test(command[p])) p++
  if (command[p] === '"' || command[p] === "'") {
    const q = command[p]
    let out = ""
    p++
    while (p < command.length && command[p] !== q) {
      if (q === '"' && command[p] === "\\" && p + 1 < command.length) {
        out += command[p + 1]
        p += 2
        continue
      }
      out += command[p]
      p++
    }
    return out
  }
  let out = ""
  while (p < command.length && !/[\s;&|()<>]/.test(command[p])) {
    out += command[p]
    p++
  }
  return out
}
// OPERATOR is a redirect: >, >>, >|, &>, and their fd forms (2>, 1>>); `<>` and heredocs are read as the `>` they hold.
const OPERATOR = /(?:[0-9]?|&)>{1,2}\|?/g
const redirects = (command) => {
  const out = []
  for (const m of maskQuotes(command).matchAll(OPERATOR)) out.push(readArg(command, m.index + m[0].length))
  return out
}
const CD = /(?:^|[\s;&|()])cd\s+/g
// cdBase is the directory relative targets are written in (resolved through every readable `cd` of the command), and
// whether every `cd` could be read.
const cdBase = (command, cwd) => {
  let dir = cwd
  let ok = true
  for (const m of maskQuotes(command).matchAll(CD)) {
    const arg = readArg(command, m.index + m[0].length)
    if (!arg || arg === "-" || arg.includes("$") || arg.includes("`")) {
      ok = false
      continue
    }
    let t = arg
    if (t === "~" || t.startsWith("~/")) t = (process.env.HOME || "") + t.slice(1)
    else if (t.startsWith("~")) {
      ok = false
      continue
    }
    dir = t.startsWith("/") ? t : dir + "/" + t
  }
  return { dir: ok ? norm(dir) : dir, ok }
}
// scratch is where a worker may write outside its worktree: TMPDIR when the adapter would accept it (absolute, not /
// and not HOME, which would widen this to everything), /tmp and /var/tmp.
const scratch = () => {
  const home = process.env.HOME || ""
  const tmp = process.env.TMPDIR || ""
  const dirs = []
  if (tmp.startsWith("/") && norm(tmp) !== "/" && (!home || norm(tmp) !== norm(home))) dirs.push(tmp)
  return dirs.concat(["/tmp", "/var/tmp"])
}
const devices = ["/dev/null", "/dev/stdout", "/dev/stderr", "/dev/stdin", "/dev/tty", "/dev/fd"]
const refuse = (target) =>
  new Error(
    "agent-mesh: refused, this command redirects into " +
      target +
      ", which is outside your worktree. Write inside your worktree, or under $AGENT_MESH_RUN_DIR for plans and " +
      "reports; the repo's main checkout, the share and the toolchain are read-only for an agent.",
  )

export const EditGuard = async (ctx) => ({
  "tool.execute.before": async (input, output) => {
    if (input.tool !== "bash") return
    const command = String(output.args?.command ?? "")
    const cwd = ctx?.directory || process.cwd()
    const allow = [cwd, process.env.AGENT_MESH_RUN_DIR, ...scratch()].filter(Boolean)
    const { dir, ok } = cdBase(command, cwd)
    for (const target of redirects(command)) {
      // A descriptor, a discarded path, or one a variable or a command substitution spells: not resolvable here.
      if (!target || target === "-" || target.startsWith("&") || target.includes("$") || target.includes("`")) continue
      let path = target
      if (path === "~" || path.startsWith("~/")) path = (process.env.HOME || "") + path.slice(1)
      if (!path.startsWith("/")) {
        if (!ok) {
          throw new Error(
            "agent-mesh: refused, this command writes " +
              target +
              " after a `cd` whose target I can't read; write with an absolute path inside your worktree, or under " +
              "$AGENT_MESH_RUN_DIR for plans and reports.",
          )
        }
        path = dir + "/" + path
      }
      path = norm(path)
      if (devices.some((d) => under(path, d))) continue
      if (allow.some((d) => under(path, d))) continue
      throw refuse(target)
    }
  },
})
