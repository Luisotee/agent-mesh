// The adopt plugin for OpenCode (V1 API). `mesh adopt` makes a session the user started themselves a run's root: the
// daemon has no terminal for it, so it leaves a marker (`<opencode config>/agent-mesh/adopt/<pid>-<start>.json`) naming
// the session and the agent, and this plugin — linked into the user's own `~/.config/opencode/plugins` by `install.sh`
// — finds that marker and drives the session through the server the plugin is given, exactly as the daemon's own mesh
// plugin does for an agent it launched.
//
// The plugin loads before a session is adopted, so it polls the marker folder (about once a second) instead of being
// told at load time. It serves only a marker whose process is this one (V1's TUI runs its server in-process, so the
// plugin's own pid is the adopted session's) or its direct child; any other session it leaves alone. The commands are
// the daemon's (`adapter/opencode/control.go`), typed into the agent's `oc-ctl` folder, and only `prompt` is taken: a
// doorbell or a user's prompt for the adopted session. Everything is best-effort: a plugin must never take a session
// down.
import { mkdirSync, readdirSync, readFileSync, renameSync, rmSync, writeFileSync } from "node:fs"
import { homedir } from "node:os"
import { join } from "node:path"

const FLAG = "__agentMeshAdoptV1"
const MARKER_POLL_MS = 1000
const CMD_POLL_MS = 150

const configHome = () => {
  const base = process.env.XDG_CONFIG_HOME || join(homedir(), ".config")
  return join(base, "opencode")
}
const markerDir = join(configHome(), "agent-mesh", "adopt")

const writeAtomic = (path, body) => {
  const tmp = path + ".tmp"
  writeFileSync(tmp, body, { mode: 0o600 })
  renameSync(tmp, path)
}

// post replies through OpenCode's own API: the in-process client the plugin is given, or the server's URL.
const post = async (input, path, body) => {
  const init = { headers: { "Content-Type": "application/json" } }
  const client = input?.client?._client
  if (client && typeof client.post === "function") {
    const res = await client.post({ url: path, body, ...init })
    if (res?.error) throw new Error("prompt refused")
    return
  }
  if (!input?.serverUrl) throw new Error("no way to prompt")
  const res = await fetch(new URL(path, input.serverUrl), { method: "POST", body: body === undefined ? undefined : JSON.stringify(body), ...init })
  if (!res.ok) throw new Error("prompt refused: " + res.status)
}

// markerFor is the first adopt marker that names this process (or its child), or null.
const markerFor = () => {
  let names = []
  try {
    names = readdirSync(markerDir).filter((n) => n.endsWith(".json"))
  } catch {
    return null
  }
  for (const n of names) {
    let m
    try {
      m = JSON.parse(readFileSync(join(markerDir, n), "utf8"))
    } catch {
      continue
    }
    if (!m || !m.session || !m.state || !m.agent) continue
    if (m.pid !== process.pid && m.pid !== process.ppid) continue
    return m
  }
  return null
}

export const AdoptPlugin = async (input) => {
  if (globalThis[FLAG]) return {}
  globalThis[FLAG] = true

  let active = null // { session, agent, state, ctlDir, timer }

  const publish = (m, ready, session) => {
    try {
      writeAtomic(join(m.state, "agents", m.agent, "oc-ctl", "state.json"), JSON.stringify({ ready, session }))
    } catch {}
  }

  const stop = () => {
    if (!active) return
    if (active.timer) clearInterval(active.timer)
    active = null
  }

  const run = async (m, c) => {
    const sessionID = c.session || m.session
    if (!sessionID) throw new Error("no session")
    if (c.op !== "prompt") throw new Error("unknown command " + c.op)
    return await post(input, "/api/session/" + encodeURIComponent(sessionID) + "/prompt", { prompt: { text: c.text ?? "" } })
  }

  const start = (m) => {
    const ctlDir = join(m.state, "agents", m.agent, "oc-ctl")
    const cmdDir = join(ctlDir, "cmd")
    try {
      mkdirSync(ctlDir, { recursive: true, mode: 0o700 })
      rmSync(cmdDir, { recursive: true, force: true }) // commands of an earlier life of this agent are stale
      mkdirSync(cmdDir, { recursive: true, mode: 0o700 })
    } catch {
      return
    }
    publish(m, true, m.session)
    const take = (name) => {
      const path = join(cmdDir, name)
      let c
      try {
        c = JSON.parse(readFileSync(path, "utf8"))
        renameSync(path, path + ".taken") // taking it: the daemon sees the file gone
      } catch {
        return
      }
      const outPath = join(cmdDir, name.replace(/\.json$/, ".out"))
      ;(async () => {
        let res
        try {
          const data = await run(m, c)
          res = { ok: true, data: data === undefined ? undefined : JSON.parse(JSON.stringify(data)) }
        } catch (e) {
          res = { ok: false, error: String((e && e.message) || e).slice(0, 500) }
        }
        try {
          writeAtomic(outPath, JSON.stringify(res))
        } catch {}
        try {
          rmSync(path + ".taken", { force: true })
        } catch {}
      })()
    }
    const timer = setInterval(() => {
      let names = []
      try {
        names = readdirSync(cmdDir).filter((n) => n.endsWith(".json"))
      } catch {
        return
      }
      for (const n of names) take(n)
    }, CMD_POLL_MS)
    if (timer.unref) timer.unref()
    active = { session: m.session, agent: m.agent, state: m.state, ctlDir, timer }
  }

  const tick = () => {
    const m = markerFor()
    if (!m) {
      if (active) {
        publish(active, false, "")
        stop()
      }
      return
    }
    if (active && active.session === m.session && active.agent === m.agent && active.state === m.state) return
    if (active) {
      publish(active, false, "")
      stop()
    }
    start(m)
  }

  tick()
  const timer = setInterval(tick, MARKER_POLL_MS)
  if (timer.unref) timer.unref()

  // A V1 plugin's export must return its hooks, or V1's loader pushes undefined into its hook list and every event
  // on that list (the daemon's doorbells included) throws. OpenCode 2 puts the session id in each shell command's
  // environment; 1.x does not, so add it under the same name for `mesh adopt`, which needs the exact session (a
  // shared OpenCode 2 service's process names none of its sessions, and 1.x's TUI can switch sessions too).
  return {
    "shell.env": (event, output) => {
      if (event?.sessionID && output?.env) output.env.OPENCODE_SESSION_ID = event.sessionID
    },
  }
}
