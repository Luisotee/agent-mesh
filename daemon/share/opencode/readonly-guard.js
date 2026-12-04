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
//    A path a variable or a substitution spells, or a command that builds one (`bash -c`, an interpreter), is not
//    caught: a guard against a mistake and against a hostile PR's plain instructions, not a determined agent.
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
const reads = (command, cwd, workdir, env) => {
  const home = env.HOME || ""
  const allowed = [cwd, env.AGENT_MESH_RUN_DIR, env.AGENT_MESH_SHARE, env.TMPDIR, ...(env.AGENT_MESH_READ_DIRS || "").split(":"), "/tmp", "/var/tmp", "/usr/local/go", "/usr/lib/go"]
  for (const rel of [".local/go", "go", ".cache/go-build", ".local/opt"]) if (home) allowed.push(home + "/" + rel)
  const ok = (p) => allowed.some((a) => a && under(p, a))
  // The directory the command runs in must be one of the allowed ones (a relative `workdir` is read against the worktree):
  // a `workdir` such as `/opt` would otherwise make a bare `head passwd` read outside it.
  if (workdir && !ok(workdir)) return workdir
  // Every word that starts like a path (an absolute one, `~`, `$HOME`, or a relative one with `..`), quotes stripped.
  for (let w of command.split(/[\s;&|()<`]+/)) {
    w = w.replace(/^["']+|["']+$/g, "")
    const eq = w.indexOf("=")
    if (eq > 0 && /^[A-Za-z_-]/.test(w) && !w.startsWith("/")) w = w.slice(eq + 1) // `--dir=/etc`, `VAR=/etc`
    let p = ""
    if (/^(~|\$HOME|\$\{HOME\})(\/|$)/.test(w)) p = norm(home + "/" + w.replace(/^(~|\$HOME|\$\{HOME\})/, ""))
    else if (w.startsWith("/")) p = norm(w)
    else if (/(^|\/)\.\.(\/|$)/.test(w) && workdir) p = norm(workdir + "/" + w)
    else continue
    if (ok(p)) continue
    if (home && under(p, home)) return p
    if (SENSITIVE.some((s) => under(p, s))) return p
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
