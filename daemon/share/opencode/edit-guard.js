// A guard the daemon loads into the OpenCode of a worker (`OPENCODE_CONFIG_CONTENT`'s `plugin`; adapter/opencode
// `PlanLaunch`). OpenCode's permission rules deny the edit tools outside the worktree, but a shell redirect is no
// command to its scanner: `echo x > ../../main/file` writes the file with no rule seen (checked live on 1.19.6). The
// repo's main checkout, the share and the toolchain are read-only to an agent, so a redirect that names a path outside
// the worktree, the run's folder and the scratch dirs is refused before the command runs.
//
// The command is read with a small quote-aware scan: a `>` or a `cd` inside a quoted string is text, a redirect glued
// to a word (`cmd>file`) counts, and a quoted target (`> "$D/x"`) or `cd` argument is read whole. A relative target is
// resolved against the bash tool's `workdir` (the worktree when it has none) and the `cd`s and `pushd`s before it in the
// same command; a `cd` whose target can't be read (a variable, a substitution, `cd -`, a `popd`) leaves the base
// unknown, and a relative redirect after it is refused rather than assumed to be in the worktree. A path a variable
// spells in the target itself is left alone, and a command that writes through a tool the guard does not read (a
// script, `bash -c`, an interpreter) is not caught: a guard against a mistake, not a determined agent (as the kill
// guard is). A redirect's target and a path a write names are judged where their links lead (a link a PR head
// committed), but a `cd` through a link and then `..` is read as text. A read-only or planning agent loads
// readonly-guard.js instead, which refuses every redirect.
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
const under = (p, dir) => {
  if (!dir) return false
  const d = fold(dir.replace(/\/+$/, ""))
  p = fold(p)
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
  const home = posix(process.env.HOME || process.env.USERPROFILE || "")
  const tmp = posix(process.env.TMPDIR || (WIN ? process.env.TEMP || "" : ""))
  const dirs = []
  if (tmp.startsWith("/") && norm(tmp) !== "/" && (!home || norm(tmp) !== norm(home))) dirs.push(tmp)
  return dirs.concat(["/tmp", "/var/tmp"])
}
// writeDirs are the extra folders this project's workers may write in (AGENT_MESH_WRITE_DIRS, the
// daemon's `projects.write_dirs`): a path list, each resolved where its links lead.
const writeDirs = () => (process.env.AGENT_MESH_WRITE_DIRS || "").split(WIN ? ";" : ":").filter(Boolean).map(posix)
// real is a path with its links resolved: the part that exists resolved link by link, the rest kept as text,
// so a link in the worktree (one a PR head committed) is judged where it leads. It takes the path as written.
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
// withoutHeredocs blanks the body of each heredoc (`<<EOF`, `<<-'EOF'`, `<< "EOF"`): it is text a command is fed, not
// commands of its own, which the scans would read as ones (a Dockerfile's `RUN rm -rf …` is no rm of ours). The
// delimiter is read outside quotes, as bash reads it, and a `<<-` body ends on a line whose leading tabs are stripped.
const withoutHeredocs = (command) => {
  const lines = command.split("\n")
  const out = []
  let end = null
  let stripTabs = false
  for (const line of lines) {
    if (end !== null) {
      const t = stripTabs ? line.replace(/^\t+/, "") : line
      if (t.trim() === end) end = null
      out.push("")
      continue
    }
    out.push(line)
    for (const m of maskQuotes(line).matchAll(/(?<!<)<<(?!<)/g)) {
      const rest = line.slice(m.index).match(/^<<(-?)\s*(['"]?)([A-Za-z0-9_]+)\2/)
      if (!rest) continue
      end = rest[3] // the last heredoc of a line wins: one body at a time is enough for a guard
      stripTabs = rest[1] === "-"
    }
  }
  return out.join("\n")
}
// tokens cuts a command into its simple commands at `;`, `&&`, `||`, `|`, `&` and a newline (a quoted operator is text),
// keeping the order, with a `push` before a subshell's `(` and a `pop` at its `)`: a `cd` inside a subshell ends with it.
const tokens = (command) => {
  const masked = maskQuotes(command)
  const out = []
  let from = 0
  for (const m of masked.matchAll(/&&|\|\||[;|\n()]|(?<![>&])&(?![>&])/g)) {
    out.push({ kind: "seg", text: command.slice(from, m.index) })
    if (m[0] === "(") out.push({ kind: "push" })
    else if (m[0] === ")") out.push({ kind: "pop" })
    from = m.index + m[0].length
  }
  out.push({ kind: "seg", text: command.slice(from) })
  return out
}
const WRAPPERS = new Set(["sudo", "command", "env", "time", "nice", "nohup", "exec", "builtin", "xargs"])
// stripWrappers drops the leading assignments and wrappers (`FOO=1 sudo`) off a simple command's words.
const stripWrappers = (w) => {
  while (w.length && (/^[A-Za-z_][A-Za-z0-9_]*=/.test(w[0].text) || WRAPPERS.has(w[0].text.split("/").pop()))) w = w.slice(1)
  return w
}
// CD_FLAGS are the flags of `cd` (`-` is its target, the previous directory, not a flag).
const CD_FLAGS = /^-[LPe@]+$/
// stepDir is the directory after a simple command, which a `cd` or a `pushd` changes: its target resolved against the
// directory before it, and whether that is known (a variable, a substitution, `cd -` and `~user` leave it unknown, and a
// relative path is then not judged). A bare `cd` goes to HOME. A `popd`, and a `pushd` with no directory or a stack
// index (`+1`), go back to a directory the guard didn't keep: unknown.
const stepDir = (w, dir, known) => {
  if (!w.length) return { dir, known }
  if (w[0].text === "popd") return { dir, known: false }
  if (w[0].text === "pushd") {
    const t = w.slice(1).find((a) => a.text !== "-n" && a.text !== "--")
    if (!t || /^[+-][0-9]*$/.test(t.text)) return { dir, known: false }
    const next = resolveIn(t, dir, known)
    return next ? { dir: next, known: true } : { dir, known: false }
  }
  if (w[0].text !== "cd") return { dir, known }
  let t
  let ddash = false
  for (const a of w.slice(1)) {
    if (!ddash && a.text === "--") ddash = true
    else if (ddash || !CD_FLAGS.test(a.text)) {
      t = a
      break
    }
  }
  if (!t) {
    const home = process.env.HOME || ""
    return home.startsWith("/") ? { dir: norm(home), known: true } : { dir, known: false }
  }
  const next = resolveIn(t, dir, known)
  return next ? { dir: next, known: true } : { dir, known: false }
}
// walk visits the simple commands of a command in order with the directory in effect where each stands (`known` false
// when a `cd` before it can't be read), and returns the first non-empty result of `visit`. A subshell's `cd` is undone at
// its `)`.
const walk = (command, cwd, visit) => {
  let dir = cwd
  let known = true
  const stack = []
  for (const tok of tokens(command)) {
    if (tok.kind === "push") stack.push({ dir, known })
    else if (tok.kind === "pop") {
      if (stack.length) ({ dir, known } = stack.pop())
    } else {
      // Each word as bash expands its braces (`rm <repo>/{a,b}`); too many to judge is a word the guard can't read.
      const w = stripWrappers(
        words(tok.text).flatMap((x) => {
          const each = braces(x.text)
          return each ? each.map((t) => ({ text: t, dyn: x.dyn })) : [{ text: x.text, dyn: true }]
        }),
      )
      const r = visit(tok.text, w, dir, known)
      if (r) return r
      ;({ dir, known } = stepDir(w, dir, known))
    }
  }
  return ""
}
// resolveIn is a word as an absolute path, "" when it can't be resolved (dynamic, `~user`, or relative to an unknown dir).
const resolveIn = (w, base, baseKnown) => {
  if (w.dyn || !w.text || w.text === "-" || (w.text.startsWith("~") && w.text !== "~" && !w.text.startsWith("~/"))) return ""
  const t = expand(w.text)
  if (t.startsWith("/")) return norm(t)
  return baseKnown ? norm(base + "/" + t) : ""
}
// resolveRaw is resolveIn without the textual `..` collapse: the path a write names, as written, for real() to follow
// link by link (`link/../x` is `x` beside where the link leads, as the kernel opens it).
const resolveRaw = (w, base, baseKnown) => {
  if (w.dyn || !w.text || w.text === "-" || (w.text.startsWith("~") && w.text !== "~" && !w.text.startsWith("~/"))) return ""
  const t = expand(w.text)
  if (t.startsWith("/")) return t
  return baseKnown ? base + "/" + t : ""
}
// Every git subcommand that changes the working tree, the index or the branch the checkout is on.
const GIT_WRITES = new Set([
  "checkout", "switch", "restore", "reset", "clean", "stash", "apply", "am", "merge", "rebase", "cherry-pick",
  "revert", "commit", "pull", "rm", "mv", "add",
])
// GIT_VALUE_OPTIONS take the next word as their value.
const GIT_VALUE_OPTIONS = new Set(["-c", "--exec-path", "--namespace", "--super-prefix", "--config-env", "--git-dir"])
// ALL_ARGS_WRITTEN: every path argument of these is written, moved away or removed.
const ALL_ARGS_WRITTEN = new Set(["tee", "mv", "rm", "rmdir", "unlink", "touch", "mkdir", "truncate", "chmod", "chown", "shred"])
// LAST_ARG_WRITTEN: the last argument (or `-t DIR`) is where the copy goes.
const LAST_ARG_WRITTEN = new Set(["cp", "install", "ln", "rsync"])
const expand = (t) => (t === "~" || t.startsWith("~/") ? posix(process.env.HOME || process.env.USERPROFILE || "") + t.slice(1) : t)

// INSTALL_VALUE_OPTIONS take the next word as their value (`install -m 644 a b`: 644 is no path).
const INSTALL_VALUE_OPTIONS = new Set(["-m", "-o", "-g", "-S"])
// targetDir reads the `-t DIR`, `-tDIR`, `-rtDIR` (a cluster whose `t` takes the rest or the next word) and
// `--target-directory[=]DIR` of cp, install, ln and mv: the word naming the directory the files go to, or undefined.
const targetDir = (args) => {
  for (let k = 0; k < args.length; k++) {
    const t = args[k].text
    if (t === "--target-directory") return args[k + 1]
    if (t.startsWith("--target-directory=")) return { text: t.slice(19), dyn: args[k].dyn }
    if (t.startsWith("-") && !t.startsWith("--")) {
      // A cluster of short flags: `S` takes the rest as its value, `t` takes the rest, or the next word, as the directory.
      for (let c = 1; c < t.length; c++) {
        if (t[c] === "S") break
        if (t[c] === "t") return c + 1 < t.length ? { text: t.slice(c + 1), dyn: args[k].dyn } : args[k + 1]
      }
    }
  }
  return undefined
}

// writeScan finds a path in the segments that a command writes where it may not: into the repo's main checkout
// (`repo`, which has its own message) or outside the folders it may write in (`allow`: the worktree, the run's
// folder, the scratch dirs and the project's extra write folders). A device file (/dev/null, /dev/stdout) is no
// file it writes. `dir` follows the `cd`s in order (a subshell's end undoes its own); a path or a directory the guard
// can't resolve (a variable, `cd -`) is not judged. The hit is {cmd, path, why}, why "repo" or "outside".
const writeScan = (command, cwd, repo, allow) => {
  const resolve = resolveRaw // verdict follows the links (real)
  const verdict = (path, entry) => {
    if (!path) return ""
    let r
    if (entry && !path.endsWith("/")) {
      // The entry a path names, not where it leads: `rm`, `unlink` and a `mv` source act on a link itself, so only
      // its folder is resolved (removing the worktree's link to a file of the checkout is no write there).
      const i = path.lastIndexOf("/")
      const leaf = path.slice(i + 1)
      r = i < 0 || leaf === "" || leaf === "." || leaf === ".." ? real(path) : norm(real(path.slice(0, i) || "/") + "/" + leaf)
    } else r = real(path) // `rm -r link/` goes through the link
    if (devices.some((d) => under(norm(r), d))) return ""
    if (allow.some((d) => under(r, d))) return ""
    return repo && under(r, repo) ? "repo" : "outside"
  }
  const ENTRY_OPS = new Set(["rm", "unlink", "mv"])
  return walk(command, cwd, (_seg, w, dir, known) => {
    if (!w.length) return ""
    const cmd = w[0].text.split("/").pop()
    if (cmd === "cd") return ""
    const args = w.slice(1)
    const plain = []
    let rest = false
    for (let k = 0; k < args.length; k++) {
      const a = args[k]
      if (!rest && a.text === "--") rest = true
      else if (rest || !a.text.startsWith("-")) plain.push(a)
      else if (cmd === "install" && INSTALL_VALUE_OPTIONS.has(a.text)) k++
      else if (cmd === "truncate" && (a.text === "-s" || a.text === "--size" || a.text === "-r" || a.text === "--reference")) k++
      else if (cmd === "touch" && (a.text === "-r" || a.text === "-d" || a.text === "--reference" || a.text === "--date")) k++ // a reference file or date, read not written
    }
    const flag = (re) => args.some((a) => re.test(a.text))
    let hit = null
    const take = (paths, entry) => {
      if (hit) return
      for (const p of paths) {
        const abs = resolve(p, dir, known)
        const why = verdict(abs, entry)
        if (why) {
          hit = { cmd, path: abs, why }
          return
        }
      }
    }
    if (cmd === "git") {
      let base = dir
      let baseKnown = known
      // A directory option: the base is what it spells when that can be read (an absolute path needs no known base), else unknown.
      const setBase = (word) => {
        const next = resolve(word, base, baseKnown)
        if (next) {
          base = next
          baseKnown = true
        } else baseKnown = false
      }
      let sub = ""
      let j = 0
      for (; j < args.length; j++) {
        const t = args[j].text
        if (t === "-C" && j + 1 < args.length) setBase(args[++j])
        else if (t.startsWith("-C") && t.length > 2) setBase({ text: t.slice(2), dyn: args[j].dyn })
        else if (t.startsWith("--work-tree=")) setBase({ text: t.slice(12), dyn: args[j].dyn })
        else if (t === "--work-tree" && j + 1 < args.length) setBase(args[++j])
        else if (GIT_VALUE_OPTIONS.has(t)) j++
        else if (!t.startsWith("-")) {
          sub = t
          break
        }
      }
      const after = args[j + 1]?.text
      // Git writes are judged as before: only the repo's main checkout, never the extra write folders' rule.
      // A lead brings checked work into a checkout with no remote by fast-forward, which never overwrites the user's changes.
      const landing = sub === "merge" && process.env.AGENT_MESH_ROLE === "root" && args.slice(j + 1).some((a) => a.text === "--ff-only")
      if (GIT_WRITES.has(sub) && !landing && !(sub === "stash" && (after === "list" || after === "show")) && baseKnown && verdict(base, false) === "repo") {
        hit = { cmd: "git", path: base, why: "repo" }
      }
    } else if (cmd === "sed" && args.some((a) => /^-[A-Za-z]*i[^ ]*$/.test(a.text) || a.text === "--in-place" || a.text.startsWith("--in-place="))) {
      // The script operand is no path (`sed -i '/^foo/d' f`): the first plain word, or each -e/-f value.
      const scripts = new Set()
      for (let k = 0; k < args.length; k++) {
        if (args[k].text === "-e" || args[k].text === "-f" || args[k].text === "--expression" || args[k].text === "--file") scripts.add(args[k + 1])
      }
      if (!scripts.size && plain.length) scripts.add(plain[0])
      take(plain.filter((a) => !scripts.has(a)), false)
    } else if (cmd === "dd") {
      const of = args.find((a) => a.text.startsWith("of="))
      if (of) take([{ text: of.text.slice(3), dyn: of.dyn }], false)
    } else if (cmd === "install" && (flag(/^-[A-Za-z]*d[A-Za-z]*$/) || args.some((a) => a.text === "--directory"))) {
      // `install -d` makes every path argument.
      take(plain, false)
    } else if (LAST_ARG_WRITTEN.has(cmd)) {
      const t = cmd === "rsync" ? undefined : targetDir(args)
      if (cmd === "ln" && !t && plain.length === 1) {
        // `ln -s target` makes the link in the current directory.
        if (known) {
          const why = verdict(dir, false)
          if (why) hit = { cmd, path: dir, why }
        }
      } else {
        const dest = t || plain[plain.length - 1]
        if (dest) take([dest], false)
      }
    } else if (ALL_ARGS_WRITTEN.has(cmd)) {
      // `chmod MODE path…` and `chown OWNER path…` name their first word no path (unless a `--reference` stands for it).
      const paths = (cmd === "chmod" || cmd === "chown") && plain.length >= 2 && !flag(/^--reference(=|$)/) ? plain.slice(1) : plain
      if (ENTRY_OPS.has(cmd)) {
        // A source is the entry itself; `mv`'s last word (when no `-t`) is where it goes, judged where it leads.
        const dest = cmd === "mv" && !targetDir(args) && paths.length > 1 ? paths[paths.length - 1] : undefined
        take(dest ? paths.slice(0, -1) : paths, true)
        if (dest) take([dest], false)
      } else take(paths, false)
      // `mv -t DIR a b` moves into DIR, which the words after the flags never name.
      const t = cmd === "mv" ? targetDir(args) : undefined
      if (t) take([t], false)
    }
    return hit || ""
  })
}
const refuse = (target) =>
  new Error(
    "agent-mesh: refused, this command writes " +
      target +
      ", which is outside your worktree. Write inside your worktree, under $AGENT_MESH_RUN_DIR for plans and " +
      "reports, in a folder your project allows ($AGENT_MESH_WRITE_DIRS) or in $TMPDIR; the repo's main checkout, the " +
      "share and the toolchain are read-only for an agent.",
  )

export const EditGuard = async (ctx) => ({
  "tool.execute.before": async (input, output) => {
    if (input.tool !== "bash") return
    const command = withoutHeredocs(drives(String(output.args?.command ?? "")))
    const cwd = posix(ctx?.directory || process.cwd())
    const allow = [cwd, posix(process.env.AGENT_MESH_RUN_DIR), ...scratch(), ...writeDirs()].filter(Boolean).map((d) => real(norm(d)))
    // The bash tool's `workdir` is where the command runs (a relative one against the worktree): every path and `cd` is
    // read from there, as the shell does.
    const wd = output.args?.workdir ? posix(String(output.args.workdir)) : ""
    const start = wd ? real(wd.startsWith("/") ? wd : cwd + "/" + wd) : cwd // where it leads, a link then `..` included
    const repo = posix(process.env.AGENT_MESH_REPO)
    const hit = writeScan(command, start, repo?.startsWith("/") && norm(repo) !== "/" ? real(norm(repo)) : "", allow)
    if (hit?.why === "repo") {
      throw new Error(
        "agent-mesh: refused, this command writes the repo's main checkout (" +
          hit.cmd +
          " " +
          hit.path +
          "). Work in your worktree (" +
          cwd +
          "); reading the repo is fine (`git -C <repo> diff|log|status`, `cat`, `cp <repo>/file .`).",
      )
    }
    if (hit) throw refuse(hit.path)
    // Each redirect is resolved against the directory in effect where it stands: the `cd`s before it in the line.
    walk(command, start, (seg, _w, dir, ok) => {
      for (const target of redirects(seg)) {
        // A descriptor, a discarded path, or one a variable or a command substitution spells: not resolvable here.
        if (!target || target === "-" || target.startsWith("&") || target.includes("$") || target.includes("`")) continue
        let path = target
        if (path === "~" || path.startsWith("~/")) path = posix(process.env.HOME || process.env.USERPROFILE || "") + path.slice(1)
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
        if (devices.some((d) => under(norm(path), d))) continue
        path = real(path) // where it leads, as written: a link (and a `..` after it) is followed as the shell does
        if (allow.some((d) => under(path, d))) continue
        throw refuse(target)
      }
      return ""
    })
  },
})
