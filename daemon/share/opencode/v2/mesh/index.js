// The mesh plugin for OpenCode 2, loaded by the daemon into every agent's launch (`OPENCODE_CONFIG_CONTENT`'s `plugins`;
// adapter/opencode `planLaunchV2`). It is the V2 counterpart of `../../mesh-plugin.js` (the V1 API, which V2 does not
// run) and does what that does, plus the daemon's commands, which V1 had no way to take:
//
//  - A turn's start, its end and a failed one are reported to the daemon at once through `mesh hook opencode` (start,
//    idle, error), from `session.execution.started|succeeded|interrupted|failed`. A child session's turn (a subagent) is never the agent's.
//  - A compaction (`session.compaction.ended`) loses the session's context: the daemon's reminder is added to the
//    session's system prompt.
//  - A stream's sign of life: a part that streams writes nothing to the database until it ends, so the daemon's stall
//    check reads the mtime of `<state>/agents/<agent>/stream-beat`, touched here at most every 2 s.
//  - A permission prompt (`permission.asked`) is handed to `mesh hook opencode permission-request`, which the daemon holds
//    until the agent's parent or the user answers; the answer is replied in process (`ctx.permission.reply`). One answered
//    at the terminal first (`permission.replied`) ends that hook and says so (`permission-ended`).
//  - The `question` tool is refused to a worker, as in V1 (nobody is at its screen).
//  - The control channel: the TUI runs a private server per agent whose address and password the daemon never learns, so
//    the daemon's commands (a doorbell as a prompt, an interrupt, a model or agent switch, a permission reply, the
//    context) arrive as files in `<state>/agents/<agent>/oc-ctl/` and are run here with the server's own client
//    (`adapter/opencode/control.go` has the protocol). `state.json` says which session the agent is in.
//  - A resumed session keeps the agent and model it stored, which the config's `default_agent` and `model` do not change:
//    `AGENT_MESH_OC_AGENT|MODEL|VARIANT|SESSION` (set at launch) are applied to it at start.
//  - The launch agent is registered in this instance's agent registry at setup and re-checked on every path a message
//    takes into the session (the control prompt below, a prompt typed in the TUI — a doorbell typed there submits the
//    same way — a resumed session, and on `session.execution.failed`, which repairs the name for the next submit when
//    the refusal fired before any earlier event): upstream resolves a session's stored agent name in the instance executing the
//    prompt, with no fallback, and refuses the turn (`Agent not found: "<name>"`) when the name is absent there. The
//    launch config alone does not prevent that: its agents reach the registry only through an internal config
//    transform, which a fresh instance (checked live 2026-12-12: the shared background service the daemon's own
//    `debug config` probe used to restart, booting this worktree with no mesh config at all and draining this
//    session) may never apply. Registering the name here covers every entry path in this instance, because the
//    registry is the instance's, not the entry's. This covers only an instance that loaded this plugin (a mesh
//    launch's): a foreign instance with no mesh config loads no mesh plugin either, so that case is kept from
//    draining mesh sessions by the commands probe's `--standalone` (adapter/opencode `commands.go`), not by this guard.
//
// Everything is best-effort: every failure is swallowed, a plugin must never take the session down.
import { spawn } from "node:child_process"
import { mkdirSync, readdirSync, readFileSync, renameSync, rmSync, writeFileSync } from "node:fs"
import { join } from "node:path"

const env = process.env
const stateDir = env.AGENT_MESH_STATE
const agentName = env.AGENT_MESH_AGENT
const mine = Boolean(stateDir && agentName) // a session the mesh did not start has no channel and reports nothing
const agentDir = mine ? join(stateDir, "agents", agentName) : ""
const ctlDir = mine ? join(agentDir, "oc-ctl") : ""
const cmdDir = mine ? join(ctlDir, "cmd") : ""

const report = (event, sessionID, extra) => {
  if (!mine) return
  try {
    const child = spawn("mesh", ["hook", "opencode", "--state", stateDir, "--agent", agentName, event], {
      windowsHide: true,
      stdio: ["pipe", "ignore", "ignore"],
    })
    child.on("error", () => {})
    child.stdin.on("error", () => {})
    child.stdin.end(JSON.stringify({ event, sessionID, ...extra }))
    const timer = setTimeout(() => {
      try {
        child.kill()
      } catch {}
    }, 8000)
    if (timer.unref) timer.unref()
    if (child.unref) child.unref()
  } catch {}
}

let lastBeat = 0
const beat = () => {
  const now = Date.now()
  if (!mine || now - lastBeat < 2000) return
  lastBeat = now
  try {
    writeFileSync(join(agentDir, "stream-beat"), String(now))
  } catch {}
}

// A compaction takes the session's context away without re-telling it who it is: the daemon's answer to
// `mesh hook opencode compacted` is kept per session and added to that session's system prompt. The request
// that follows the compaction is the one that needs it, so the answer is a promise the hook waits on.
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
  if (!mine || !sessionID) return
  reminders.set(sessionID, {
    used: false,
    text: new Promise((done) => {
      try {
        const child = spawn("mesh", ["hook", "opencode", "--state", stateDir, "--agent", agentName, event], {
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

// Held for as long as the daemon holds a prompt (adapter/opencode `PermissionTimeout`, a little over its longest wait).
const ASK_TIMEOUT_MS = 3700 * 1000
const AUTO_SETTLE_MS = 2000 // how long `--auto` gets to answer a permission request before the daemon hears of it

const writeAtomic = (path, body) => {
  const tmp = path + ".tmp"
  writeFileSync(tmp, body, { mode: 0o600 })
  renameSync(tmp, path)
}

const isChild = (data) => Boolean(data?.parentID ?? data?.parentId ?? data?.parent)

export default {
  id: "agent-mesh-mesh",
  async setup(ctx) {
    const sessions = new Map() // sessionID → { child, failed, idleReported }
    const sess = (id) => {
      if (!sessions.has(id)) sessions.set(id, { child: false, failed: false, idleReported: false })
      return sessions.get(id)
    }
    const pending = new Map() // requestID → the held `mesh hook` child of a prompt still open
    const settling = new Map() // requestID → { timer, sessionID } of a prompt `--auto` should answer by itself
    const replied = new Set() // requestIDs this plugin replied to: their `replied` event is not a terminal answer
    let current = env.AGENT_MESH_OC_SESSION || "" // the agent's own session: its newest top-level one
    // A session's parent is on the event that creates it, or on its record: asked once for a session first met by another event.
    const childOf = async (sessionID) => {
      const s = sess(sessionID)
      if (!s.known) {
        s.known = true
        try {
          s.child = isChild(await ctx.session.get({ sessionID }))
        } catch {}
      }
      return s.child
    }

    const publish = () => {
      if (!mine) return
      try {
        writeAtomic(join(ctlDir, "state.json"), JSON.stringify({ ready: Boolean(current), session: current }))
      } catch {}
    }

    // The launch agent in this instance's registry (see the header): the config defines it, but only the internal
    // config transform puts it in the registry, and a prompt refuses a session whose stored name is absent there.
    // Registering it here — the plugin activates for every prompt path in this instance — makes the name resolve
    // however that transform fared. The callback never throws: upstream disables a whole plugin group whose
    // transform throws during a rebuild. An agent created here (the config transform did not) clones `build`'s
    // rules plus this launch's own config rules, not the permissive defaults a fresh agent starts with.
    const launchAgentName = env.AGENT_MESH_OC_AGENT || ""
    // The launch config's own permission rules (the secret-path and read-only denies among them), from the
    // `OPENCODE_CONFIG_CONTENT` this launch carries: when this plugin has to create the launch agent, `build` alone
    // would not hold them (the internal config transform is what extends agents with them, and it is the one that
    // did not run), so a created agent must not run without them.
    const launchConfigPermissions = (() => {
      try {
        const cfg = JSON.parse(env.OPENCODE_CONFIG_CONTENT || "")
        if (!Array.isArray(cfg?.permissions)) return []
        return cfg.permissions.filter((r) => r && typeof r === "object").map((r) => ({ ...r }))
      } catch {
        return []
      }
    })()
    const launchModelRef = () => {
      const [providerID, ...rest] = (env.AGENT_MESH_OC_MODEL || "").split("/")
      const id = rest.join("/")
      if (!providerID || !id) return undefined
      const ref = { providerID, id }
      if (env.AGENT_MESH_OC_VARIANT) ref.variant = env.AGENT_MESH_OC_VARIANT
      return ref
    }
    const registerLaunchAgent = async () => {
      if (!launchAgentName || typeof ctx.agent?.transform !== "function") return
      try {
        await ctx.agent.transform((editor) => {
          try {
            const existing = editor.get(launchAgentName)
            editor.update(launchAgentName, (agent) => {
              agent.mode = "primary"
              agent.hidden = false
              const ref = launchModelRef()
              if (ref) agent.model = ref
              if (!existing) {
                const build = editor.get("build")
                const base = build && Array.isArray(build.permissions) ? build.permissions.map((rule) => ({ ...rule })) : []
                agent.permissions = [...base, ...launchConfigPermissions.map((rule) => ({ ...rule }))]
              }
            })
            editor.default(launchAgentName)
          } catch {}
        })
      } catch {}
    }
    const resolves = async (agentID) => {
      try {
        const out = await ctx.agent.get({ agentID })
        const info = out?.data ?? out
        return Boolean(info && typeof info === "object" && "id" in info)
      } catch {
        return false
      }
    }
    // Upstream has no fallback for a stored name the executing instance cannot resolve, so before a control prompt —
    // and on the events a TUI-typed or resumed prompt produces — the session's name is resolved here: unresolved,
    // the launch agent is registered if needed and the session is pointed at it, so the next prompt (this control
    // one, or the user's retry in the TUI) runs under a name this instance holds. Best-effort: whatever cannot be
    // checked or switched leaves the prompt to upstream.
    const ensureSessionAgent = async (sessionID) => {
      if (!mine || !launchAgentName || !sessionID || typeof ctx.agent?.get !== "function") return
      try {
        const s = await ctx.session.get({ sessionID })
        const seen = s?.agent ?? s?.agentID ?? s?.agentId
        if (typeof seen !== "string" || !seen) return
        if (await resolves(seen)) return
        if (!(await resolves(launchAgentName))) await registerLaunchAgent()
        if (seen !== launchAgentName) {
          try {
            await ctx.session.switchAgent({ sessionID, agent: launchAgentName })
          } catch {}
        }
      } catch {}
    }
    // A reload can rebuild this instance's registry without the launch name (the config transform not applying):
    // put it back only when it is actually gone, so a reload does not re-trigger a rebuild of its own.
    const ensureLaunchAgent = async () => {
      if (!mine || !launchAgentName || typeof ctx.agent?.get !== "function") return
      if (!(await resolves(launchAgentName))) await registerLaunchAgent()
    }

    // A session of the agent starts with the agent and model the mesh chose; a resumed one keeps what it stored.
    // The switch is verified and retried (bounded): it can run while the resumed session is still loading, and a
    // prompt sent before it lands runs against the stored name, which this process may not define ("Agent not
    // found"). A failure that survives the retries is recorded in `apply-error` beside the control channel
    // instead of vanishing; setup still finishes, and the launch config defines every name the session may
    // carry. The prompt paths additionally ensure the stored name resolves before prompting (`ensureSessionAgent`).
    const applyStored = async (sessionID) => {
      const agent = env.AGENT_MESH_OC_AGENT
      const model = env.AGENT_MESH_OC_MODEL
      if (!sessionID) return
      let lastError = ""
      for (let attempt = 0; attempt < 20; attempt++) {
        try {
          if (agent) await ctx.session.switchAgent({ sessionID, agent })
          const [providerID, ...rest] = (model || "").split("/")
          const id = rest.join("/")
          if (providerID && id) {
            const m = { providerID, id }
            if (env.AGENT_MESH_OC_VARIANT) m.variant = env.AGENT_MESH_OC_VARIANT
            await ctx.session.switchModel({ sessionID, model: m })
          }
          if (agent && typeof ctx.session.get === "function") {
            const s = await ctx.session.get({ sessionID })
            const seen = s?.agent ?? s?.agentID ?? s?.agentId
            // Only a string can be compared: a record without an agent field (or with a nested one) verifies nothing.
            if (typeof seen === "string" && seen !== agent) throw new Error("session agent is " + seen + ", want " + agent)
          }
          if (mine) {
            try {
              rmSync(join(ctlDir, "apply-error"), { force: true })
            } catch {}
          }
          return
        } catch (e) {
          lastError = String((e && e.message) || e)
          if (attempt < 19) await new Promise((r) => setTimeout(r, 250))
        }
      }
      if (mine) {
        try {
          writeAtomic(join(ctlDir, "apply-error"), JSON.stringify({ agent, model, error: lastError, at: Date.now() }))
        } catch {}
      }
    }

    // the daemon's commands
    const run = async (c) => {
      const sessionID = c.session || current
      switch (c.op) {
        case "prompt":
          await ensureSessionAgent(sessionID)
          return await ctx.session.prompt({ sessionID, text: c.text ?? "" })
        case "steer":
          await ensureSessionAgent(sessionID)
          return await ctx.session.prompt({ sessionID, text: c.text ?? "", delivery: "steer" })
        case "interrupt":
          return await ctx.session.interrupt({ sessionID })
        case "model": {
          const [providerID, ...rest] = String(c.model ?? "").split("/")
          const model = { providerID, id: rest.join("/") }
          if (c.variant) model.variant = c.variant
          return await ctx.session.switchModel({ sessionID, model })
        }
        case "agent":
          return await ctx.session.switchAgent({ sessionID, agent: c.agent })
        case "context":
          return await ctx.session.context({ sessionID })
        case "reply":
          return await ctx.permission.reply({ sessionID, requestID: c.request, decision: c.decision, message: c.message || undefined })
        default:
          throw new Error("unknown command " + c.op)
      }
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
    let timer
    if (mine) {
      try {
        mkdirSync(ctlDir, { recursive: true, mode: 0o700 })
        // An earlier life's `ready` is stale until this one says so: no command is sent while the folder is cleared.
        writeAtomic(join(ctlDir, "state.json"), JSON.stringify({ ready: false, session: "" }))
        rmSync(cmdDir, { recursive: true, force: true }) // commands of an earlier life of this agent are stale
        mkdirSync(cmdDir, { recursive: true, mode: 0o700 })
      } catch {}
      publish()
      timer = setInterval(() => {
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

    // hold asks the daemon about a prompt that is open: `mesh hook` runs until somebody decides, and `answer` replies in
    // process with what it printed (`{decision, reason, answers}`). Nothing readable is no answer: the prompt stays open.
    // `unanswered`, when given, is told so.
    const hold = (id, event, sessionID, properties, answer, unanswered = () => {}) => {
      if (!mine || !id || pending.has(id)) return unanswered()
      try {
        const child = spawn("mesh", ["hook", "opencode", "--state", stateDir, "--agent", agentName, event], {
          windowsHide: true,
          stdio: ["pipe", "pipe", "ignore"],
        })
        pending.set(id, child)
        let out = ""
        child.stdout.on("data", (d) => (out += d))
        child.stdout.on("error", () => {})
        child.stdin.on("error", () => {})
        const t = setTimeout(() => {
          try {
            child.kill()
          } catch {}
        }, ASK_TIMEOUT_MS)
        if (t.unref) t.unref()
        child.on("error", () => {
          clearTimeout(t)
          if (pending.get(id) === child) pending.delete(id)
          unanswered()
        })
        child.on("close", () => {
          clearTimeout(t)
          if (pending.get(id) !== child) return unanswered() // ended at the terminal: nothing to reply to
          pending.delete(id)
          let r
          try {
            r = JSON.parse(out.trim().split("\n").pop())
          } catch {
            return unanswered()
          }
          if (r?.decision !== "allow" && r?.decision !== "deny") return unanswered()
          replied.add(id)
          answer(r).catch(() => replied.delete(id))
        })
        child.stdin.end(JSON.stringify({ event, sessionID, requestID: id, properties }))
      } catch {
        unanswered()
      }
    }

    const askPermission = (data) => {
      const id = data?.id
      const resources = Array.isArray(data?.resources) ? data.resources : []
      const sessionID = data?.sessionID ?? ""
      const properties = {
        id,
        sessionID,
        permission: data?.action === "shell" ? "bash" : data?.action, // the daemon knows the shell by OpenCode 1's name for it
        patterns: resources,
        metadata: { ...(data?.action === "shell" ? { command: resources.join("\n") } : {}), required: data?.metadata?.required === true },
      }
      hold(id, "permission-request", sessionID, properties, async (r) =>
        ctx.permission.reply(
          r.decision === "allow"
            ? { sessionID, requestID: id, decision: "once" }
            : { sessionID, requestID: id, decision: "reject", message: r.reason || undefined },
        ),
      )
    }

    // The question tool draws a form (kind `question`, one field a question). It goes to the daemon in OpenCode 1's shape,
    // so the user answers it in an app as well as at the terminal. No other form is answered here. An OpenCode 2 whose
    // plugins can't answer one (2.4) has the question held before its tool runs instead: see askBefore.
    const forms = typeof ctx.session.form?.reply === "function" && typeof ctx.session.form?.cancel === "function"
    const askQuestion = (form) => {
      const fields = Array.isArray(form?.fields) ? form.fields : []
      if (!forms || form?.metadata?.kind !== "question" || !fields.length) return
      const { id, sessionID } = form
      const questions = fields.map((f) => ({
        question: f.description || f.title || "",
        header: f.title ?? "",
        multiple: f.type === "multiselect",
        options: (f.options ?? []).map((o) => ({ label: o.label ?? o.value, description: o.description ?? "" })),
      }))
      hold(id, "question-request", sessionID, { id, sessionID, questions }, async (r) => {
        if (r.decision !== "allow" || !Array.isArray(r.answers)) {
          return ctx.session.form.cancel({ sessionID, formID: id, message: r.reason || undefined })
        }
        const answer = {}
        fields.forEach((f, i) => {
          const value = (label) => (f.options ?? []).find((o) => (o.label ?? o.value) === label)?.value ?? label
          const picked = (r.answers[i] ?? []).map(value)
          if (f.type === "multiselect") answer[f.key] = picked
          else if (picked.length) answer[f.key] = picked[0]
        })
        return ctx.session.form.reply({ sessionID, formID: id, answer })
      })
    }
    // askBefore holds a question whose form no plugin can answer, before its tool opens it, and returns what to refuse the
    // call with: the user's answer, which the model reads as the tool's result. Empty when nobody answered: the form opens
    // at the terminal, where the daemon's screen read finds it.
    const held = new Map() // the question's id -> its session and what ends the wait
    const askBefore = (e) =>
      new Promise((resolve) => {
        const questions = Array.isArray(e.input?.questions) ? e.input.questions : []
        if (!mine || !e.id || !questions.length) return resolve("")
        const end = (reason) => {
          held.delete(e.id)
          resolve(reason)
        }
        held.set(e.id, { sessionID: e.sessionID, end })
        hold(
          e.id,
          "question-request",
          e.sessionID,
          { id: e.id, sessionID: e.sessionID, questions },
          async (r) => {
            replied.delete(e.id) // no form event comes for it
            if (r.decision !== "allow" || !Array.isArray(r.answers)) {
              return end(`The user declined to answer your question(s) (do not ask again): ${r.reason ?? ""}`)
            }
            const pairs = questions.map((q, i) => `"${q.question}"="${(r.answers[i] ?? []).join(", ")}"`)
            end(`This is not an error: the user answered your question(s) in agent-mesh (do not ask again): ${pairs.join(", ")}. Go on with the answer.`)
          },
          () => end(""),
        )
      })
    // Under `--auto` the TUI answers every request but a `required` one, at once: the daemon hears only of one that is
    // still open after that (a person turned the auto-accept off), or its lead would be asked about a call already running.
    const asked = (data) => {
      const id = data?.id
      if (!id || settling.has(id)) return
      if (env.AGENT_MESH_SKIP_PERMISSIONS !== "1" || data.metadata?.required === true) return askPermission(data)
      const timer = setTimeout(() => {
        settling.delete(id)
        askPermission(data)
      }, AUTO_SETTLE_MS)
      if (timer.unref) timer.unref()
      settling.set(id, { timer, sessionID: data.sessionID })
    }
    const endedAtTerminal = (id, sessionID) => {
      if (!id) return
      if (settling.has(id)) {
        clearTimeout(settling.get(id).timer)
        settling.delete(id)
        return
      }
      if (replied.delete(id)) return
      const child = pending.get(id)
      if (child) {
        pending.delete(id)
        try {
          child.kill()
        } catch {}
      }
      report("permission-ended", sessionID ?? "", { requestID: id })
    }

    // a turn's end
    const ended = (sessionID, failedWith) => {
      for (const [id, p] of settling) {
        if (p.sessionID !== sessionID) continue // a prompt of a turn that is over waits for nobody
        clearTimeout(p.timer)
        settling.delete(id)
      }
      for (const [id, h] of held) {
        if (h.sessionID !== sessionID) continue // its card goes with the turn
        endedAtTerminal(id, sessionID)
        h.end("")
      }
      const s = sess(sessionID)
      if (s.child) return
      turnOver(sessionID)
      if (failedWith) {
        s.failed = true
        const e = failedWith
        report("error", sessionID, {
          error: { name: e.type ?? "", message: e.message ?? "", statusCode: e.status ?? 0, responseBody: e.response?.body ?? "", retryAfterMs: e.retryAfterMs ?? 0 },
        })
        return
      }
      if (s.failed || s.idleReported) return
      s.idleReported = true
      report("idle", sessionID)
    }

    const types = [
      "config.updated",
      "session.created",
      "session.execution.started",
      "session.execution.succeeded",
      "session.execution.interrupted",
      "session.execution.failed",
      "session.compaction.ended",
      "session.step.streamed",
      "session.text.delta",
      "session.reasoning.delta",
      "session.tool.progress",
      "session.tool.input.delta",
      "permission.asked",
      "permission.replied",
      ...(forms ? ["form.created", "form.replied", "form.cancelled"] : []),
    ]
    ;(async () => {
      for await (const ev of ctx.event.subscribe({ types })) {
        try {
          const type = ev?.type ?? ""
          const data = ev?.data ?? {}
          if (type === "config.updated") {
            void ensureLaunchAgent()
          } else if (type === "session.created") {
            const s = sess(data.sessionID)
            s.child = isChild(data)
            s.known = true
            if (!s.child && data.sessionID) {
              // The event may not carry the parent (a subagent's session): the session's own record does.
              try {
                s.child = isChild(await ctx.session.get({ sessionID: data.sessionID }))
              } catch {}
            }
            if (!s.child && data.sessionID) {
              current = data.sessionID // a new session takes the config's `default_agent` and `model`: nothing to apply
              publish()
              void ensureSessionAgent(data.sessionID)
            }
          } else if (type === "session.execution.started") {
            await childOf(data.sessionID)
            const s = sess(data.sessionID)
            s.failed = false
            s.idleReported = false
            if (!s.child && data.sessionID && data.sessionID !== current) {
              current = data.sessionID
              publish()
            }
            if (!s.child) report("start", data.sessionID)
            // A TUI-typed prompt (a doorbell typed at the screen submits here, with no control prompt to pre-check):
            // its execution already resolved the stored name to get this far, so this only repairs a name a later
            // reload can no longer resolve, before the next submit.
            if (!s.child) void ensureSessionAgent(data.sessionID)
            beat()
          } else if (type === "session.execution.succeeded" || type === "session.execution.interrupted") {
            ended(data.sessionID)
          } else if (type === "session.execution.failed") {
            // A stored name this instance cannot resolve refuses the turn before `execution.started` ever fires, so
            // no earlier event could repair it: do so now, so the user's next submit runs under a name this instance
            // holds (the failure itself is still reported below).
            if (!(await childOf(data.sessionID))) void ensureSessionAgent(data.sessionID)
            ended(data.sessionID, data.error ?? {})
          } else if (type === "session.compaction.ended") {
            if (!(await childOf(data.sessionID))) remind(data.sessionID, "compacted")
          } else if (type === "permission.asked") {
            asked(data)
          } else if (type === "permission.replied") {
            endedAtTerminal(data.requestID, data.sessionID)
          } else if (type === "form.created") {
            askQuestion(data.form)
          } else if (type === "form.replied" || type === "form.cancelled") {
            // Every form ends here, the ones never held too: only a held question's end is news to the daemon.
            if (pending.has(data.id) || replied.has(data.id)) endedAtTerminal(data.id, data.sessionID)
          } else {
            beat()
          }
        } catch {}
      }
    })().catch(() => {})

    // The reminder of a compacted conversation, in its own session's requests only (a subagent's is not the agent's).
    await ctx.session.hook("context", async (e) => {
      if (!e?.sessionID || (await childOf(e.sessionID))) return
      if (!reminders.has(e.sessionID)) remind(e.sessionID, "opened")
      const reminder = reminders.get(e.sessionID)
      if (!reminder) return
      reminder.used = true
      const text = await reminder.text
      if (text && Array.isArray(e?.system)) e.system.push({ type: "text", text })
    })

    // A worker can't ask its terminal a question: nobody is there to answer it. A lead's is the user's.
    await ctx.tool.hook("execute.before", async (e) => {
      if (e?.tool !== "question") return
      if (env.AGENT_MESH_ROLE === "root") {
        const answer = forms ? "" : await askBefore(e)
        if (answer) throw new Error(answer)
        return
      }
      throw new Error(
        "agent-mesh: a worker asks its parent, and nobody is at this screen to answer a question: " +
          "`mesh send parent --type question --body \"…\"`, then end your turn and wait for the answer.",
      )
    })

    // Registration is one transform, awaited: it lands before setup returns, so this instance's registry holds
    // the launch name before the first prompt on any path into the session (control prompt, TUI submit, a resumed
    // session's drain) — unlike the switch below, it has no retry budget to hold `ready`.
    if (mine) await registerLaunchAgent()

    // The resumed session's switch runs last and unawaited: awaiting it here would hold setup (and with it
    // every hook above) for the whole retry budget, and `ready` would stay false while the daemon fell back
    // to typing. The launch config defines every name the session may carry and the registration above holds
    // the launch name, so a prompt that races the switch still resolves.
    if (mine && current) void applyStored(current)

    return () => {
      if (timer) clearInterval(timer)
      for (const p of settling.values()) clearTimeout(p.timer)
      for (const child of pending.values()) {
        try {
          child.kill()
        } catch {}
      }
      if (mine) {
        try {
          writeAtomic(join(ctlDir, "state.json"), JSON.stringify({ ready: false, session: "" }))
        } catch {}
      }
    }
  },
}
