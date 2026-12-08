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
//    an option's attached value (`-f/x`) included, a glob judged by its literal part (`/e?c/x` as `/`), `~user` refused,
//    and every path, relative ones and the `workdir` too, judged where its links lead (a link a PR head committed).
//    What it can't see: a path a variable (other than HOME) or a substitution spells, a command that builds one
//    (`bash -c`, an interpreter, a program file), and a command that follows links on its own while it walks a folder
//    (`grep -R`, `find -L`, `rg -L`): a guard against a mistake and against a hostile PR's plain instructions, not a
//    determined agent (SECURITY.md, "What the guards promise").
import { realpathSync } from "node:fs"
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
// real is a path with its links resolved, as the shell's command will open it: the longest part that exists resolved
// (realpath), the rest kept as text. A worktree's committed link (`docs/cfg -> /home`) is judged where it leads.
const real = (p) => {
  let head = p
  let tail = ""
  for (;;) {
    try {
      return norm(realpathSync(head) + tail)
    } catch {
      const i = head.lastIndexOf("/")
      if (i <= 0) return p
      tail = head.slice(i) + tail
      head = head.slice(0, i)
    }
  }
}
const GLOB = /[*?[]/
const reads = (command, cwd, workdir, env) => {
  const home = env.HOME || ""
  const allowed = [cwd, env.AGENT_MESH_RUN_DIR, env.AGENT_MESH_SHARE, env.TMPDIR, ...(env.AGENT_MESH_READ_DIRS || "").split(":"), "/tmp", "/var/tmp", "/usr/local/go", "/usr/lib/go"]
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
  if (workdir && !ok(real(workdir))) return workdir
  for (const raw of command.split(/[\s;&|()<`]+/)) {
    // The shell's quote and backslash removal (`/"etc"/x`, `\/etc/x`, `"$HOME"/x`), then each part of a brace
    // expansion (`{/etc/x,}`) on its own.
    for (let w of raw.replace(/["'\\]/g, "").split(/[{},]/)) {
      const eq = w.indexOf("=")
      if (eq > 0 && /^[A-Za-z_-]/.test(w) && !w.startsWith("/")) w = w.slice(eq + 1) // `--dir=/etc`, `VAR=/etc`
      if (w.startsWith("-")) {
        const at = w.search(/[/~]/) // an option's attached value: `-f/home/u/x`
        if (at < 0) continue
        w = w.slice(at)
      }
      if (/^~[^/]/.test(w)) return w // `~user/…`: another user's home
      let p = ""
      if (/^(~|\$HOME|\$\{HOME\})(\/|$)/.test(w)) p = norm(home + "/" + w.replace(/^(~|\$HOME|\$\{HOME\})/, ""))
      else if (w.startsWith("/")) p = norm(w)
      else if (w && workdir && !w.includes("$")) p = norm(workdir + "/" + w) // relative: through a link it may lead out
      else continue
      // A glob is judged by its literal part, the segments before the first that holds a wildcard.
      const segs = p.split("/")
      const g = segs.findIndex((s) => GLOB.test(s))
      const glob = g >= 0
      if (glob) p = norm(segs.slice(0, g).join("/"))
      const r = real(p)
      if (outside(r, glob)) return r === p ? p : `${p} (a link to ${r})`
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
    const workdir = wd ? norm(wd.startsWith("/") ? wd : cwd + "/" + wd) : cwd
    const outside = reads(command, cwd, workdir, process.env)
    if (outside) {
      throw new Error(`agent-mesh: a read-only agent's bash reads only its worktree, the run's folder, the share and the toolchain: ${outside} is outside them`)
    }
  },
})
