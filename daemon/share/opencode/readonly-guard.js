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
//    A word is read as the shell reads it, quotes and backslashes removed and each part of a brace expansion apart,
//    an option's attached value (`-f/x`) included, a glob judged by its literal part (`/e?c/x` as `/`, so a link a
//    wildcard would match is not seen), `~user` refused, and every path, relative ones and the `workdir` too, judged
//    where its links lead (a link a PR head committed, a `..` after it included).
//    What it can't see: a path a variable (other than HOME) or a substitution spells, a command that builds one
//    (`bash -c`, an interpreter, a program file), and a command that follows links on its own while it walks a folder
//    (`grep -R`, `find -L`, `rg -L`): a guard against a mistake and against a hostile PR's plain instructions, not a
//    determined agent (SECURITY.md, "What the guards promise").
import { lstatSync, readlinkSync } from "node:fs"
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
  const d = norm(dir)
  return d === "/" ? true : p === d || p.startsWith(d + "/")
}
const SENSITIVE = ["/etc", "/root", "/home", "/var", "/proc", "/sys", "/mnt", "/srv", "/boot"]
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
      st = lstatSync(next)
    } catch {
      return norm(next + "/" + segs.slice(i + 1).join("/")) // the rest doesn't exist: kept as text
    }
    if (st.isSymbolicLink() && depth < 40) {
      const t = readlinkSync(next)
      cur = real(t.startsWith("/") ? t : cur + "/" + t, depth + 1)
    } else cur = next
  }
  return cur
}
const GLOB = /[*?[]/
const reads = (command, cwd, workdir, env) => {
  const home = env.HOME || ""
  // TMPDIR only as edit-guard.js takes it: absolute, not `/` and not HOME, which would allow every path.
  const tmp = env.TMPDIR || ""
  const tmpOK = tmp.startsWith("/") && norm(tmp) !== "/" && (!home || norm(tmp) !== norm(home))
  const allowed = [cwd, env.AGENT_MESH_RUN_DIR, env.AGENT_MESH_SHARE, tmpOK ? tmp : "", ...(env.AGENT_MESH_READ_DIRS || "").split(":"), "/tmp", "/var/tmp", "/usr/local/go", "/usr/lib/go"]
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
    // The shell's quote and backslash removal (`/"etc"/x`, `\/etc/x`, `"$HOME"/x`), then each part of a brace
    // expansion (`{/etc/x,}`) on its own.
    // `${HOME}` is HOME's spelling, not a brace expansion: made `$HOME` before the braces are split.
    for (let w of raw.replace(/["'\\]/g, "").replaceAll("${HOME}", "$HOME").split(/[{},]/)) {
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
    const command = String(output.args?.command ?? "")
    if (command.includes(">")) {
      throw new Error("agent-mesh: a read-only agent's bash takes no redirect (a `>` in the command), so it can't write a file")
    }
    const cwd = directory ? norm(directory) : ""
    const wd = output.args?.workdir ? String(output.args.workdir) : ""
    const workdir = wd ? (wd.startsWith("/") ? wd : cwd + "/" + wd) : cwd // as written: reads() resolves it
    const outside = reads(command, cwd, workdir, process.env)
    if (outside) {
      throw new Error(`agent-mesh: a read-only agent's bash reads only its worktree, the run's folder, the share and the toolchain: ${outside} is outside them`)
    }
  },
})
