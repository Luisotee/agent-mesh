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
// Everything is best-effort and asynchronous: the hook is a child process this plugin never waits on (a synchronous
// spawn would stall the TUI's event loop), and every failure is swallowed — a plugin must never take the session down.
import { spawn } from "node:child_process"

const sessions = new Map() // sessionID → { child: bool, failed: bool, idleReported: bool }

const state = (id) => {
  if (!sessions.has(id)) sessions.set(id, { child: false, failed: false, idleReported: false })
  return sessions.get(id)
}

const report = (event, sessionID, extra) => {
  const meshState = process.env.AGENT_MESH_STATE
  const agent = process.env.AGENT_MESH_AGENT
  if (!meshState || !agent) return // a session the mesh did not start
  try {
    const child = spawn("mesh", ["hook", "opencode", "--state", meshState, "--agent", agent, event], {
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

export const MeshPlugin = async () => ({
  event: async ({ event }) => {
    const type = event?.type ?? ""
    const props = event?.properties ?? {}
    const sessionID = props.sessionID ?? props.info?.id ?? ""
    if (!sessionID) return
    if (type === "session.created") {
      const s = state(sessionID)
      s.child = Boolean(props.info?.parentID)
      return
    }
    if (state(sessionID).child) return // a subagent's turn is not the agent's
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
        report("idle", sessionID)
      }
      return
    }
    if (type === "session.idle") {
      // The legacy twin of `session.status` idle: the same turn, reported once.
      if (s.failed || s.idleReported) return
      s.idleReported = true
      report("idle", sessionID)
      return
    }
    if (type === "session.error") {
      s.failed = true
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
  "tool.execute.before": async (input) => {
    if (input?.tool !== "question") return
    if (process.env.AGENT_MESH_ROLE === "root") return // the root's terminal is the user's: the question is the user's
    throw new Error(
      "agent-mesh: a worker asks its parent, and nobody is at this screen to answer a question: " +
        "`mesh send parent --type question --body \"…\"`, then end your turn and wait for the answer.",
    )
  },
})
