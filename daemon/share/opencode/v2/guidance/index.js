// The user's guidance for OpenCode 2: the text `mesh guidance-hook opencode` prints (the user's preferences and, when the
// session may be told them, the repo's notes) is pushed into the system prompt of every model request of a session, so a
// compaction can't lose it (V1: ../../guidance-plugin.js). Asked once per session and model, kept in this process only.
// Loaded by the daemon into every mesh agent's launch and, by install.sh, into the user's own OpenCode 2 sessions; a
// launch that sees both runs the first one loaded only. Best effort: a failure leaves the prompt as it is.
import { execFile } from "node:child_process"

const FLAG = "__agentMeshGuidanceV2"
const TIMEOUT_MS = 15000

const ask = (dir, model) =>
  new Promise((resolve) => {
    const args = ["guidance-hook", "opencode"]
    if (dir) args.push("--cwd", dir)
    if (model) args.push("--model", model)
    try {
      execFile("mesh", args, { windowsHide: true, timeout: TIMEOUT_MS, maxBuffer: 1 << 20 }, (_err, stdout) => {
        resolve(typeof stdout === "string" ? stdout.trim() : "")
      })
    } catch {
      resolve("")
    }
  })

export default {
  id: "agent-mesh-guidance",
  async setup(ctx) {
    if (globalThis[FLAG]) return
    globalThis[FLAG] = true
    const dir = ctx?.location?.directory ?? process.cwd()
    const texts = new Map() // sessionID + model → Promise<string>
    await ctx.session.hook("context", async (e) => {
      try {
        const m = e?.model ?? {}
        const model = m.providerID && m.id ? `${m.providerID}/${m.id}` : ""
        const key = (e?.sessionID ?? "") + "\u0000" + model
        if (!texts.has(key)) texts.set(key, ask(dir, model))
        const text = await texts.get(key)
        if (text && Array.isArray(e?.system)) e.system.push({ type: "text", text })
      } catch {}
    })
  },
}
