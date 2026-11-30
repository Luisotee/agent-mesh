// The mesh plugin for OpenCode (V1 API), loaded by the daemon into every agent's launch (`OPENCODE_CONFIG_CONTENT`'s
// `plugin`; adapter/opencode `PlanLaunch`). OpenCode has no hooks of its own, so this is the equivalent: a turn's end
// (and a failed one) is reported to the daemon at once through `mesh hook opencode`, like a Claude `Stop`, instead of
// waiting for the daemon's poll of `opencode.db`; and a worker cannot ask its terminal a question (nobody is there to
// answer it), so the `question` tool is refused with what to do instead (a root's terminal is the user's, so a root
// keeps it). It reports the event's session id, so a subagent's turn in a child session never ends its parent's, and it
// classifies the error in the adapter, not here.
//
// Everything is best-effort and asynchronous: the hook is a child process this plugin never waits on (a synchronous
// spawn would stall the TUI's event loop), and every failure is swallowed — a plugin must never take the session down.
import { spawn } from "node:child_process"

// A turn can end with two events back to back (`session.status` idle, then the legacy `session.idle`): one report per
// session, so a child's idle does not swallow its parent's.
const lastIdle = new Map()
const IDLE_GAP_MS = 1500

const report = (event, sessionID, extra) => {
  const state = process.env.AGENT_MESH_STATE
  const agent = process.env.AGENT_MESH_AGENT
  if (!state || !agent) return // a session the mesh did not start
  if (event === "idle") {
    const now = Date.now()
    if (now - (lastIdle.get(sessionID) || 0) < IDLE_GAP_MS) return
    lastIdle.set(sessionID, now)
  }
  try {
    const child = spawn("mesh", ["hook", "opencode", "--state", state, "--agent", agent, event], {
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
    const status = props.status
    const statusType = typeof status === "string" ? status : status?.type
    if (type === "session.status") {
      if (statusType === "idle") report("idle", sessionID)
    } else if (type === "session.idle") {
      report("idle", sessionID)
    } else if (type === "session.error") {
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
