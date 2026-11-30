// The mesh plugin for OpenCode (V1 API), loaded by the daemon into every agent's launch (`OPENCODE_CONFIG_CONTENT`'s
// `plugin`; adapter/opencode `PlanLaunch`). OpenCode has no hooks of its own, so this is the equivalent: a turn's end
// (and a failed one) is reported to the daemon at once through `mesh hook opencode`, like a Claude `Stop`, instead of
// waiting for the daemon's poll of `opencode.db`; and a worker cannot ask its terminal a question (nobody is there to
// answer it), so the `question` tool is refused with what to do instead. It observes and spawns only, and swallows
// every failure: a plugin must never take the agent's session down (as a shared-memory lesson from repowire).
import { spawnSync } from "node:child_process"

// A turn can end with two events back to back (`session.status` idle, then the legacy `session.idle`): one report.
let lastIdle = 0
const IDLE_GAP_MS = 1500

const report = (event) => {
  const state = process.env.AGENT_MESH_STATE
  const agent = process.env.AGENT_MESH_AGENT
  if (!state || !agent) return // a session the mesh did not start
  if (event === "idle") {
    const now = Date.now()
    if (now - lastIdle < IDLE_GAP_MS) return
    lastIdle = now
  }
  try {
    spawnSync("mesh", ["hook", "opencode", "--state", state, "--agent", agent, event], {
      input: JSON.stringify({ event }),
      timeout: 5000,
      stdio: ["pipe", "ignore", "ignore"],
    })
  } catch {}
}

export const MeshPlugin = async () => ({
  event: async ({ event }) => {
    const type = event?.type ?? ""
    const status = event?.properties?.status
    const statusType = typeof status === "string" ? status : status?.type
    if (type === "session.status") {
      if (statusType === "idle") report("idle")
    } else if (type === "session.idle") {
      report("idle")
    } else if (type === "session.error") {
      report("error")
    }
  },
  "tool.execute.before": async (input) => {
    if (input?.tool === "question") {
      throw new Error(
        "agent-mesh: a worker asks its parent, and nobody is at this screen to answer a question: " +
          "`mesh send parent --type question --body \"…\"`, then end your turn and wait for the answer.",
      )
    }
  },
})
