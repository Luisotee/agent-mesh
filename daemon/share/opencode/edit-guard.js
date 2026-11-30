// A guard the daemon loads into the OpenCode of a worker or a planner (`OPENCODE_CONFIG_CONTENT`'s `plugin`;
// adapter/opencode `PlanLaunch`). OpenCode's permission rules deny the edit tools outside the worktree, but a shell
// redirect is no command to its scanner: `echo x > ../../main/file` writes the file with no rule seen (checked live on
// 1.19.6). The repo's main checkout, the share and the toolchain are read-only to an agent, so a redirect that names a
// path outside the worktree, the run's folder and the scratch dirs is refused before the command runs. A path a shell
// variable spells is left alone: a guard against a mistake, not a determined agent (as the kill guard is). A read-only
// or planning agent loads readonly-guard.js instead, which refuses every redirect.
const UNQUOTE = /^["']|["']$/g
const unquote = (s) => s.replace(UNQUOTE, "")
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
// targets are the file names a command redirects into: > f, >> f, 2> f, >| f, &> f, and their quoted forms.
const REDIRECT = /(?:^|[\s;&|()])(?:[0-9]?|&)>{1,2}\|?\s*("[^"]*"|'[^']*'|[^\s;&|()<>]+)/g
const targets = (command) => {
  const out = []
  for (const m of command.matchAll(REDIRECT)) out.push(unquote(m[1]))
  return out
}
// base is the directory a relative target is written in: the worktree, or the last absolute `cd` of the command
// (`cd /elsewhere && echo > f` writes /elsewhere/f, not f in the worktree). A variable or a substitution is not read.
const CD = /(?:^|[\s;&|()])cd\s+("[^"]*"|'[^']*'|[^\s;&|()]+)/g
const base = (command, cwd) => {
  let dir = cwd
  for (const m of command.matchAll(CD)) {
    const t = unquote(m[1])
    if (t.includes("$") || t.includes("`")) continue
    if (t.startsWith("/")) dir = t
    else if (t === ".." || t.startsWith("../") || t.startsWith("./")) dir = dir + "/" + t
  }
  return dir
}
// devices are writable everywhere: a discard or a descriptor is never a file of the user's.
const devices = ["/dev/null", "/dev/stdout", "/dev/stderr", "/dev/stdin", "/dev/tty", "/dev/fd"]

export const EditGuard = async (ctx) => ({
  "tool.execute.before": async (input, output) => {
    if (input.tool !== "bash") return
    const command = String(output.args?.command ?? "")
    const cwd = ctx?.directory || process.cwd()
    const allow = [cwd, process.env.AGENT_MESH_RUN_DIR, process.env.TMPDIR, "/tmp", "/var/tmp"].filter(Boolean)
    const from = base(command, cwd)
    for (const target of targets(command)) {
      // A descriptor, a discarded path, or one a variable or a command substitution spells: not resolvable here.
      if (target === "-" || target.startsWith("&") || target.includes("$") || target.includes("`")) continue
      let path = target
      if (path.startsWith("~")) path = (process.env.HOME || "") + path.slice(1)
      if (!path.startsWith("/")) path = from + "/" + path
      path = norm(path)
      if (devices.some((d) => under(path, d))) continue
      if (allow.some((d) => under(path, d))) continue
      throw new Error(
        "agent-mesh: refused, this command redirects into " +
          target +
          ", which is outside your worktree. Write inside your worktree, or under $AGENT_MESH_RUN_DIR for plans and " +
          "reports; the repo's main checkout, the share and the toolchain are read-only for an agent.",
      )
    }
  },
})
