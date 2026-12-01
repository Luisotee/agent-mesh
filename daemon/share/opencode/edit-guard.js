// A guard the daemon loads into the OpenCode of a worker (`OPENCODE_CONFIG_CONTENT`'s `plugin`; adapter/opencode
// `PlanLaunch`). OpenCode's permission rules deny the edit tools outside the worktree, but a shell redirect is no
// command to its scanner: `echo x > ../../main/file` writes the file with no rule seen (checked live on 1.19.6). The
// repo's main checkout, the share and the toolchain are read-only to an agent, so a redirect that names a path outside
// the worktree, the run's folder and the scratch dirs is refused before the command runs.
//
// The command is read with a small quote-aware scan: a `>` or a `cd` inside a quoted string is text, a redirect glued
// to a word (`cmd>file`) counts, and a quoted target (`> "$D/x"`) or `cd` argument is read whole. A relative target is
// resolved against the `cd`s before it in the same command; a `cd` whose target can't be read (a variable, a substitution,
// `cd -`) leaves the base unknown, and a relative redirect after it is refused rather than assumed to be in the
// worktree. A path a variable spells in the target itself is left alone, and a command that writes through a tool the
// guard does not read (a script, `bash -c`, an interpreter) is not caught: a guard against a mistake, not a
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

// words splits one simple command into its shell words, quotes removed; `dyn` marks a word a variable or a command
// substitution spells, which can't be resolved here. A redirect and its target are dropped (`redirects` reads them).
const words = (s) => {
  const out = []
  let i = 0
  const readWord = () => {
    let text = ""
    let dyn = false
    while (i < s.length && !/[\s<>]/.test(s[i])) {
      const c = s[i]
      if (c === "'") {
        const end = s.indexOf("'", i + 1)
        const stop = end < 0 ? s.length : end
        text += s.slice(i + 1, stop)
        i = stop + 1
      } else if (c === '"') {
        i++
        while (i < s.length && s[i] !== '"') {
          if (s[i] === "\\" && i + 1 < s.length) i++
          else if (s[i] === "$" || s[i] === "`") dyn = true
          text += s[i++]
        }
        i++
      } else if (c === "\\" && i + 1 < s.length) {
        text += s[i + 1]
        i += 2
      } else {
        if (c === "$" || c === "`") dyn = true
        text += c
        i++
      }
    }
    return { text, dyn }
  }
  while (i < s.length) {
    if (/\s/.test(s[i])) {
      i++
      continue
    }
    if (s[i] === ">" || s[i] === "<") {
      while (i < s.length && /[<>&|]/.test(s[i])) i++
      while (i < s.length && /\s/.test(s[i])) i++
      readWord()
      continue
    }
    const w = readWord()
    // A file descriptor glued to a redirect (`2>f`) is no word of the command.
    if (/^[0-9]+$/.test(w.text) && (s[i] === ">" || s[i] === "<")) continue
    out.push(w)
  }
  return out
}
// simples cuts a command into its simple commands at `;`, `&&`, `||`, `|`, `&`, a newline and a subshell's parentheses
// (a quoted operator is text), keeping the order.
const simples = (command) => {
  const masked = maskQuotes(command)
  const out = []
  let from = 0
  for (const m of masked.matchAll(/&&|\|\||[;|\n()]|(?<![>&])&(?![>&])/g)) {
    out.push(command.slice(from, m.index))
    from = m.index + m[0].length
  }
  out.push(command.slice(from))
  return out
}
const WRAPPERS = new Set(["sudo", "command", "env", "time", "nice", "nohup", "exec", "builtin", "xargs"])
// stripWrappers drops the leading assignments and wrappers (`FOO=1 sudo`) off a simple command's words.
const stripWrappers = (w) => {
  while (w.length && (/^[A-Za-z_][A-Za-z0-9_]*=/.test(w[0].text) || WRAPPERS.has(w[0].text.split("/").pop()))) w = w.slice(1)
  return w
}
// stepDir is the directory after a simple command, which only a `cd` changes: its target resolved against the
// directory before it, and whether that is known (a variable, a substitution, `cd -` and `~user` leave it unknown, and a
// relative path is then not judged).
const stepDir = (w, dir, known) => {
  if (!w.length || w[0].text !== "cd") return { dir, known }
  const t = w.slice(1).find((a) => !a.text.startsWith("-"))
  if (!t) return { dir, known }
  const next = resolveIn(t, dir, known)
  return next ? { dir: next, known: true } : { dir, known: false }
}
// resolveIn is a word as an absolute path, "" when it can't be resolved (dynamic, `~user`, or relative to an unknown dir).
const resolveIn = (w, base, baseKnown) => {
  if (w.dyn || !w.text || w.text === "-" || (w.text.startsWith("~") && w.text !== "~" && !w.text.startsWith("~/"))) return ""
  const t = expand(w.text)
  if (t.startsWith("/")) return norm(t)
  return baseKnown ? norm(base + "/" + t) : ""
}
// Every git subcommand that changes the working tree, the index or the branch the checkout is on.
const GIT_WRITES = new Set([
  "checkout", "switch", "restore", "reset", "clean", "stash", "apply", "am", "merge", "rebase", "cherry-pick",
  "revert", "commit", "pull", "rm", "mv", "add",
])
// GIT_VALUE_OPTIONS take the next word as their value.
const GIT_VALUE_OPTIONS = new Set(["-c", "--exec-path", "--namespace", "--super-prefix", "--config-env"])
// ALL_ARGS_WRITTEN: every path argument of these is written, moved away or removed.
const ALL_ARGS_WRITTEN = new Set(["tee", "mv", "rm", "rmdir", "unlink", "touch", "mkdir", "truncate", "chmod", "chown", "shred"])
// LAST_ARG_WRITTEN: the last argument (or `-t DIR`) is where the copy goes.
const LAST_ARG_WRITTEN = new Set(["cp", "install", "ln", "rsync"])
const expand = (t) => (t === "~" || t.startsWith("~/") ? (process.env.HOME || "") + t.slice(1) : t)

// repoWrite finds a path in the repo's main checkout (`repo`) that a command in the segments writes, "" when none.
// `allow` (the worktree, the run's folder, the scratch dirs) wins over the repo, as a worktree may sit inside it.
// `dir` follows the `cd`s in order; a path or a directory the guard can't resolve (a variable, `cd -`) is not judged.
const repoWrite = (command, cwd, repo, allow) => {
  let dir = cwd
  let known = true
  const resolve = resolveIn
  const inRepo = (path) => path && under(path, repo) && !allow.some((d) => under(path, d))
  for (const seg of simples(command)) {
    const w = stripWrappers(words(seg))
    if (!w.length) continue
    const cmd = w[0].text.split("/").pop()
    const args = w.slice(1)
    if (cmd === "cd") {
      ;({ dir, known } = stepDir(w, dir, known))
      continue
    }
    const plain = []
    let rest = false
    for (const a of args) {
      if (!rest && a.text === "--") rest = true
      else if (rest || !a.text.startsWith("-")) plain.push(a)
    }
    let hit = ""
    if (cmd === "git") {
      let base = dir
      let baseKnown = known
      let sub = ""
      let j = 0
      for (; j < args.length; j++) {
        const t = args[j].text
        if (t === "-C" && j + 1 < args.length) {
          base = resolve(args[++j], base, baseKnown) || base
          baseKnown = baseKnown && !args[j].dyn
        } else if (t.startsWith("--work-tree=")) {
          base = resolve({ text: t.slice(12), dyn: args[j].dyn }, base, baseKnown) || base
        } else if (t === "--work-tree" && j + 1 < args.length) {
          base = resolve(args[++j], base, baseKnown) || base
        } else if (GIT_VALUE_OPTIONS.has(t)) j++
        else if (!t.startsWith("-")) {
          sub = t
          break
        }
      }
      const after = args[j + 1]?.text
      if (GIT_WRITES.has(sub) && !(sub === "stash" && (after === "list" || after === "show")) && baseKnown && inRepo(base)) hit = base
    } else if (cmd === "sed" && args.some((a) => /^-[A-Za-z]*i[^ ]*$/.test(a.text) || a.text === "--in-place" || a.text.startsWith("--in-place="))) {
      hit = plain.map((a) => resolve(a, dir, known)).find(inRepo) || ""
    } else if (cmd === "dd") {
      const of = args.find((a) => a.text.startsWith("of="))
      hit = of ? [resolve({ text: of.text.slice(3), dyn: of.dyn }, dir, known)].find(inRepo) || "" : ""
    } else if (LAST_ARG_WRITTEN.has(cmd)) {
      const t = args.findIndex((a) => a.text === "-t" || a.text.startsWith("--target-directory"))
      const dest = t >= 0 ? (args[t].text.includes("=") ? { text: args[t].text.split("=")[1], dyn: args[t].dyn } : args[t + 1]) : plain[plain.length - 1]
      hit = dest ? [resolve(dest, dir, known)].find(inRepo) || "" : ""
    } else if (ALL_ARGS_WRITTEN.has(cmd)) {
      hit = plain.map((a) => resolve(a, dir, known)).find(inRepo) || ""
    }
    if (hit) return cmd + " " + hit
  }
  return ""
}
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
    const repo = process.env.AGENT_MESH_REPO
    if (repo?.startsWith("/") && norm(repo) !== "/") {
      const hit = repoWrite(command, cwd, norm(repo), allow)
      if (hit) {
        throw new Error(
          "agent-mesh: refused, this command writes the repo's main checkout (" +
            hit +
            "). Work in your worktree (" +
            cwd +
            "); reading the repo is fine (`git -C <repo> diff|log|status`, `cat`, `cp <repo>/file .`).",
        )
      }
    }
    // Each redirect is resolved against the directory in effect where it stands: the `cd`s before it in the line.
    let dir = cwd
    let ok = true
    for (const seg of simples(command)) {
      for (const target of redirects(seg)) {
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
      ;({ dir, known: ok } = stepDir(stripWrappers(words(seg)), dir, ok))
    }
  },
})
