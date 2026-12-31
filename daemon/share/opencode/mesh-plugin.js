// The mesh plugin for OpenCode (V1 API), loaded by the daemon into every agent's launch (`OPENCODE_CONFIG_CONTENT`'s
// `plugin`; adapter/opencode `PlanLaunch`). OpenCode has no hooks of its own, so this is the equivalent: a turn's end
// (and a failed one) is reported to the daemon at once through `mesh hook opencode`, like a Claude `Stop`, instead of
// waiting for the daemon's poll of `opencode.db`; and a worker cannot ask its terminal a question (nobody is there to
// answer it), so the `question` tool is refused with what to do instead (a root's terminal is the user's, so a root
// keeps it).
//
// A turn's events are handled per session and in the order the CLI emits them, with the races removed here where the
// CLI's own order is known: a turn that reported an error reports no idle afterwards (OpenCode sets the session idle
// after the error, and the two async hooks could otherwise land idle-last and hide a limit); the status idle and the
// legacy `session.idle` of one turn are reported once, tracked by the turn rather than a clock; and a child session's
// turn (the `task` tool's subagent) is never reported for the agent.
//
// A permission prompt (`permission.asked`) and a question (`question.asked`) are forwarded too: each is handed to
// `mesh hook opencode permission-request|question-request`, which the daemon holds until the agent's parent or the user
// answers, and prints the answer, which this plugin replies with through OpenCode's own API (`/permission/{id}/reply`,
// `/question/{id}/reply`, `/question/{id}/reject`). A prompt answered at the terminal first (`permission.replied`,
// `question.replied`, `question.rejected`) ends that hook and says so to the daemon (`permission-ended`); a hook that
// prints nothing (nobody answered in time, no daemon) leaves the prompt on the screen.
//
// A compaction (`session.compacted`) loses the session's context without re-telling it who it is: the daemon's answer to
// `mesh hook opencode compacted` is kept per session and added to that session's system prompt
// (`experimental.chat.system.transform`).
//
// Everything is best-effort and asynchronous: the hook is a child process this plugin never waits on (a synchronous
// spawn would stall the TUI's event loop), and every failure is swallowed — a plugin must never take the session down.
import { spawn } from "node:child_process"
import { mkdirSync, readdirSync, readFileSync, renameSync, rmSync, writeFileSync } from "node:fs"
import { join } from "node:path"

const sessions = new Map() // sessionID → { child: bool, failed: bool, idleReported: bool }

const state = (id) => {
  if (!sessions.has(id)) sessions.set(id, { child: false, failed: false, idleReported: false })
  return sessions.get(id)
}

// The daemon's commands for this agent (`adapter/opencode/control.go`): V1's TUI runs no server of its own that the
// daemon can call, so the commands arrive as files and run here with the server the plugin is given. Only `steer` is
// taken, a send-now that joins the running turn as a prompt through the server with nothing typed; every other command
// is refused, and the daemon types it as it always did.
const meshEnv = process.env
const ctlDir =
  meshEnv.AGENT_MESH_STATE && meshEnv.AGENT_MESH_AGENT
    ? join(meshEnv.AGENT_MESH_STATE, "agents", meshEnv.AGENT_MESH_AGENT, "oc-ctl")
    : ""
const cmdDir = ctlDir ? join(ctlDir, "cmd") : ""
let current = meshEnv.AGENT_MESH_OC_SESSION || "" // the agent's own session: its newest top-level one

const writeAtomic = (path, body) => {
  const tmp = path + ".tmp"
  writeFileSync(tmp, body, { mode: 0o600 })
  renameSync(tmp, path)
}

const publish = () => {
  if (!ctlDir) return
  try {
    writeAtomic(join(ctlDir, "state.json"), JSON.stringify({ ready: Boolean(current), session: current }))
  } catch {}
}

const report = (event, sessionID, extra) => {
  const meshState = process.env.AGENT_MESH_STATE
  const agent = process.env.AGENT_MESH_AGENT
  if (!meshState || !agent) return // a session the mesh did not start
  try {
    const child = spawn("mesh", ["hook", "opencode", "--state", meshState, "--agent", agent, event], {
      windowsHide: true,
      stdio: ["pipe", "ignore", "ignore"],
    })
    child.on("error", () => {})
    child.stdin.on("error", () => {})
    child.stdin.end(JSON.stringify({ event, sessionID, ...extra }))
    // A hook that hangs must not outlive its purpose: the daemon's own call timeout is 3 s.
    const timer = setTimeout(() => {
      try {
        child.kill()
      } catch {}
    }, 8000)
    if (timer.unref) timer.unref()
    if (child.unref) child.unref()
  } catch {}
}

// A reply that streams writes nothing to `opencode.db` until each part ends (a 54 s text part was written once, at its
// end; a reasoning part not for 90 s: checked live on 1.19.6), so the daemon's stall alert, which reads the DB, could
// not tell a long reply from a dead stream. The part events (`message.part.delta`, `message.part.updated`) arrive as the
// tokens do: they touch `<state>/agents/<agent>/stream-beat` at most every 2 s, and the daemon takes its mtime as the
// last sign of life.
let lastBeat = 0
const beat = () => {
  const now = Date.now()
  if (now - lastBeat < 2000) return
  lastBeat = now
  const meshState = process.env.AGENT_MESH_STATE
  const agent = process.env.AGENT_MESH_AGENT
  if (!meshState || !agent) return
  try {
    writeFileSync(join(meshState, "agents", agent, "stream-beat"), String(now))
  } catch {}
}

// A compaction takes the session's context away; the daemon's reminder (who the agent is, its task, its inbox) is
// asked for here and added to that session's system prompt. The request that follows the compaction is the
// one that needs it, so the answer is a promise the transform hook waits on (the wait is I/O only: the event loop is
// not blocked). Unlike report, this one is not fire-and-forget.
// The reminder is in no message, so every request has to carry it: the whole text until the turn that first used it
// ends, then only its first line (who the agent is, where its card and task are), which stays true when the task changes.
const reminders = new Map() // sessionID → { text: Promise of what to add to that session's system prompt, used }

const turnOver = (sessionID) => {
  const r = reminders.get(sessionID)
  if (r?.used) r.text = r.text.then((text) => text.split("\n")[0])
}

// event is "compacted", or "opened" for a conversation this process did not see before: the daemon answers that one only
// for a conversation that was compacted.
const remind = (sessionID, event) => {
  const meshState = process.env.AGENT_MESH_STATE
  const agent = process.env.AGENT_MESH_AGENT
  if (!meshState || !agent || !sessionID) return
  reminders.set(sessionID, {
    used: false,
    text: new Promise((done) => {
      try {
        const child = spawn("mesh", ["hook", "opencode", "--state", meshState, "--agent", agent, event], {
          windowsHide: true,
          stdio: ["pipe", "pipe", "ignore"],
        })
        let out = ""
        child.stdout.on("data", (d) => (out += d))
        child.stdout.on("error", () => {})
        child.stdin.on("error", () => {})
        child.stdin.end(JSON.stringify({ event, sessionID }))
        const timer = setTimeout(() => {
          try {
            child.kill()
          } catch {}
        }, 8000)
        if (timer.unref) timer.unref()
        child.on("error", () => {
          clearTimeout(timer)
          done("")
        })
        child.on("close", () => {
          clearTimeout(timer)
          done(out.trim())
        })
      } catch {
        done("")
      }
    }),
  })
}

// The hook of a prompt is held as long as the daemon holds the prompt (adapter/opencode `PermissionTimeout`, a little
// over its longest wait).
const ASK_TIMEOUT_MS = 3700 * 1000

const pending = new Map() // requestID → the held `mesh hook` child of a prompt still open
const mine = new Set() // requestIDs this plugin replied to: their `replied` event is not a terminal answer

// post replies to OpenCode's own API: the in-process client the plugin is given, or the server's URL.
const post = async (input, path, body) => {
  const init = { headers: { "Content-Type": "application/json" } }
  const client = input?.client?._client
  if (client && typeof client.post === "function") {
    const res = await client.post({ url: path, body, ...init })
    if (res?.error) throw new Error("reply refused")
    return
  }
  if (!input?.serverUrl) throw new Error("no way to reply")
  const res = await fetch(new URL(path, input.serverUrl), { method: "POST", body: body === undefined ? undefined : JSON.stringify(body), ...init })
  if (!res.ok) throw new Error("reply refused: " + res.status)
}

// answer replies to a prompt with what the hook printed: `{decision, reason, answers}`. Nothing readable is no answer.
const answer = async (input, kind, id, out) => {
  let r
  try {
    r = JSON.parse(out.trim().split("\n").pop())
  } catch {
    return
  }
  if (r?.decision !== "allow" && r?.decision !== "deny") return
  let path, body
  if (kind === "permission") {
    path = "/permission/" + id + "/reply"
    body = r.decision === "allow" ? { reply: "once" } : { reply: "reject", message: r.reason || undefined }
  } else if (r.decision === "allow" && Array.isArray(r.answers)) {
    path = "/question/" + id + "/reply"
    body = { answers: r.answers }
  } else {
    path = "/question/" + id + "/reject"
  }
  mine.add(id)
  try {
    await post(input, path, body)
  } catch {
    mine.delete(id) // the prompt is still open: a terminal answer to it is a terminal answer
  }
}

// ask holds a prompt for the daemon: the hook runs until it is decided, and its answer is replied.
const ask = (input, kind, props) => {
  const meshState = process.env.AGENT_MESH_STATE
  const agent = process.env.AGENT_MESH_AGENT
  const id = props?.id
  if (!meshState || !agent || !id || pending.has(id)) return
  try {
    const child = spawn("mesh", ["hook", "opencode", "--state", meshState, "--agent", agent, kind + "-request"], {
      windowsHide: true,
      stdio: ["pipe", "pipe", "ignore"],
    })
    pending.set(id, child)
    let out = ""
    child.stdout.on("data", (d) => (out += d))
    child.stdout.on("error", () => {})
    child.stdin.on("error", () => {})
    const timer = setTimeout(() => {
      try {
        child.kill()
      } catch {}
    }, ASK_TIMEOUT_MS)
    if (timer.unref) timer.unref()
    child.on("error", () => {
      clearTimeout(timer)
      if (pending.get(id) === child) pending.delete(id)
    })
    child.on("close", () => {
      clearTimeout(timer)
      if (pending.get(id) !== child) return // ended at the terminal: nothing to reply to
      pending.delete(id)
      answer(input, kind, id, out).catch(() => {})
    })
    child.stdin.end(JSON.stringify({ event: kind + "-request", sessionID: props.sessionID ?? "", requestID: id, properties: props }))
  } catch {}
}

// Under `--auto` the TUI answers every permission request but a `required` one, at once: the daemon hears only of one that
// is still open after that (a person turned the auto-accept off), or its lead would be asked about a call already running.
const AUTO_SETTLE_MS = 2000
const settling = new Map() // requestID → { timer, sessionID } of a prompt `--auto` should answer by itself

const askPermission = (input, props) => {
  const id = props?.id
  if (!id || settling.has(id)) return
  if (process.env.AGENT_MESH_SKIP_PERMISSIONS !== "1" || props.metadata?.required === true) return ask(input, "permission", props)
  const timer = setTimeout(() => {
    settling.delete(id)
    ask(input, "permission", props)
  }, AUTO_SETTLE_MS)
  if (timer.unref) timer.unref()
  settling.set(id, { timer, sessionID: props.sessionID })
}

// settled forgets the prompts of a session whose turn is over: none of them waits for anybody any more.
const settled = (sessionID) => {
  for (const [id, p] of settling) {
    if (p.sessionID !== sessionID) continue
    clearTimeout(p.timer)
    settling.delete(id)
  }
}

// asked is a prompt answered at the terminal (or one this plugin replied to, which is nothing more to say).
const answeredAtTerminal = (id, sessionID) => {
  if (!id) return
  if (settling.has(id)) {
    clearTimeout(settling.get(id).timer)
    settling.delete(id)
    return
  }
  if (mine.delete(id)) return
  const child = pending.get(id)
  if (child) {
    pending.delete(id)
    try {
      child.kill()
    } catch {}
  }
  report("permission-ended", sessionID ?? "", { requestID: id })
}

export const MeshPlugin = async (input) => {
  if (cmdDir) {
    try {
      mkdirSync(ctlDir, { recursive: true, mode: 0o700 })
      rmSync(cmdDir, { recursive: true, force: true }) // commands of an earlier life of this agent are stale
      mkdirSync(cmdDir, { recursive: true, mode: 0o700 })
    } catch {}
    publish()
    const run = async (c) => {
      const sessionID = c.session || current
      if (c.op !== "steer") throw new Error("unknown command " + c.op)
      if (!sessionID) throw new Error("no session")
      return await post(input, "/api/session/" + encodeURIComponent(sessionID) + "/prompt", {
        prompt: { text: c.text ?? "" },
        delivery: "steer",
      })
    }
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
          const data = await run(c)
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
    }, 150)
    if (timer.unref) timer.unref()
  }
  return {
  event: async ({ event }) => {
    const type = event?.type ?? ""
    const props = event?.properties ?? {}
    if (type === "message.part.delta" || type === "message.part.updated") return beat()
    // A prompt is the agent's whichever session raised it: a subagent's waits for an answer too.
    if (type === "permission.asked") return askPermission(input, props)
    if (type === "question.asked") return ask(input, "question", props)
    if (type === "permission.replied" || type === "question.replied" || type === "question.rejected") {
      return answeredAtTerminal(props.requestID, props.sessionID)
    }
    const sessionID = props.sessionID ?? props.info?.id ?? ""
    if (!sessionID) return
    if (type === "session.created") {
      const s = state(sessionID)
      s.child = Boolean(props.info?.parentID)
      if (!s.child) {
        current = sessionID
        publish()
      }
      return
    }
    if (type === "session.idle" || type === "session.error" || (type === "session.status" && (props.status?.type ?? props.status) === "idle")) settled(sessionID)
    if (state(sessionID).child) return // a subagent's turn is not the agent's
    if (type === "session.compacted") {
      remind(sessionID, "compacted")
      return
    }
    const status = props.status
    const statusType = typeof status === "string" ? status : status?.type
    const s = state(sessionID)
    if (type === "session.status") {
      if (statusType === "busy") {
        // A new turn: the last turn's error or idle no longer applies.
        s.failed = false
        s.idleReported = false
      } else if (statusType === "idle") {
        if (s.failed || s.idleReported) return
        s.idleReported = true
        turnOver(sessionID)
        report("idle", sessionID)
      }
      return
    }
    if (type === "session.idle") {
      // The legacy twin of `session.status` idle: the same turn, reported once.
      if (s.failed || s.idleReported) return
      s.idleReported = true
      turnOver(sessionID)
      report("idle", sessionID)
      return
    }
    if (type === "session.error") {
      s.failed = true
      turnOver(sessionID)
      const err = props.error ?? {}
      const data = err.data ?? {}
      report("error", sessionID, {
        error: {
          name: err.name ?? "",
          message: data.message ?? err.message ?? "",
          statusCode: data.statusCode ?? 0,
          responseBody: data.responseBody ?? "",
        },
      })
    }
  },
  // The reminder of a compacted conversation, in its own session's requests only (a subagent's prompt is not the
  // agent's). After a compaction its fetch started at the event, so this waits on it rather than on one starting now.
  "experimental.chat.system.transform": async (input, output) => {
    const sessionID = input?.sessionID
    if (!sessionID || state(sessionID).child) return
    if (!reminders.has(sessionID)) remind(sessionID, "opened")
    const reminder = reminders.get(sessionID)
    if (!reminder) return
    reminder.used = true
    const text = await reminder.text
    if (text && Array.isArray(output?.system)) output.system.push(text)
  },
  "tool.execute.before": async (input) => {
    if (input?.tool !== "question") return
    if (process.env.AGENT_MESH_ROLE === "root") return // the root's terminal is the user's: the question is the user's
    throw new Error(
      "agent-mesh: a worker asks its parent, and nobody is at this screen to answer a question: " +
        "`mesh send parent --type question --body \"…\"`, then end your turn and wait for the answer.",
    )
  },
  }
}
