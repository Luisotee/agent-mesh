// The adopt plugin for OpenCode 2. It is the V2 counterpart of `../../adopt-plugin.js`: `mesh adopt` makes a session
// the user started themselves a run's root, and the daemon leaves a marker (`<opencode config>/agent-mesh/adopt/
// <pid>-<start>.json`) naming the session and the agent, which this plugin finds and drives through the server's own
// client.
//
// V2's TUI talks to a shared background server, so the plugin usually runs in a process that is not the session's own
// pid. It cannot tell from the marker's pid whether it can drive the session, so it asks the server (`ctx.session.get`)
// and serves only a session that server knows. The plugin loads before an adoption happens, so it polls the marker
// folder (about once a second). Only `prompt` is taken: a doorbell or the user's prompt for the adopted session.
// Everything is best-effort: a plugin must never take a session down.
import { mkdirSync, readdirSync, readFileSync, renameSync, rmSync, writeFileSync } from "node:fs"
import { homedir } from "node:os"
import { join } from "node:path"

const FLAG = "__agentMeshAdoptV2"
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

// markers is every adopt marker in the folder.
const markers = () => {
  let names = []
  try {
    names = readdirSync(markerDir).filter((n) => n.endsWith(".json"))
  } catch {
    return []
  }
  const out = []
  for (const n of names) {
    try {
      const m = JSON.parse(readFileSync(join(markerDir, n), "utf8"))
      if (m && m.session && m.state && m.agent) out.push(m)
    } catch {}
  }
  return out
}

export default {
  id: "agent-mesh-adopt",
  async setup(ctx) {
    if (globalThis[FLAG]) return
    globalThis[FLAG] = true

    const active = new Map() // session → { m, timer }

    const publish = (m, ready, session) => {
      try {
        writeAtomic(join(m.state, "agents", m.agent, "oc-ctl", "state.json"), JSON.stringify({ ready, session }))
      } catch {}
    }

    const stop = (session) => {
      const e = active.get(session)
      if (!e) return
      if (e.timer) clearInterval(e.timer)
      active.delete(session)
      publish(e.m, false, "")
    }

    const run = async (m, c) => {
      const sessionID = c.session || m.session
      if (!sessionID) throw new Error("no session")
      if (c.op !== "prompt") throw new Error("unknown command " + c.op)
      return await ctx.session.prompt({ sessionID, text: c.text ?? "" })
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
      active.set(m.session, { m, timer })
    }

    let ticking = false
    const tick = async () => {
      if (ticking) return
      ticking = true
      try {
        const all = markers()
        const seen = new Set()
        for (const m of all) {
          seen.add(m.session)
          const e = active.get(m.session)
          if (e && e.m.agent === m.agent && e.m.state === m.state) continue
          if (e) stop(m.session) // same session, another run's row: its channel moved
          try {
            await ctx.session.get({ sessionID: m.session })
          } catch {
            continue // another server's session: this one can't drive it
          }
          start(m)
        }
        for (const session of [...active.keys()]) {
          if (!seen.has(session)) stop(session)
        }
      } finally {
        ticking = false
      }
    }

    tick()
    const timer = setInterval(tick, MARKER_POLL_MS)
    if (timer.unref) timer.unref()
    return () => {
      clearInterval(timer)
      for (const session of [...active.keys()]) stop(session)
    }
  },
}
