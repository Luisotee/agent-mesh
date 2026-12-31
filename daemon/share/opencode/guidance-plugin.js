// The user's guidance for OpenCode (V1 API): the user's preferences (agent-mesh's `all` scope) and, when the session
// may be told them, the repo's and its super projects' notes, put into the system prompt of every model request of a
// session, so a compaction can't lose them. The text comes from `mesh guidance-hook opencode`, asked once per session
// (kept in this process only, never written anywhere): the daemon decides what this session may be told, by the mesh
// agent's own identity, or for the user's own session by its model (a free model gets only the `all` scope).
//
// It is loaded twice over: by the daemon into every mesh agent's launch (`OPENCODE_CONFIG_CONTENT`'s `plugin`), and by
// install.sh into the user's own `~/.config/opencode/plugins/` for their own sessions. A launch that sees both (a mesh
// agent that isn't lean) runs the first one loaded only.
//
// Best effort: a failure, a slow daemon or no `mesh` on PATH leaves the prompt as it is.
import { execFile } from "node:child_process"

const FLAG = "__agentMeshGuidance"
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

export const GuidancePlugin = async (input) => {
  if (globalThis[FLAG]) return {}
  globalThis[FLAG] = true
  const dir = input?.directory ?? process.cwd()
  const texts = new Map() // sessionID → Promise<string>
  return {
    "experimental.chat.system.transform": async (hook, output) => {
      try {
        const m = hook?.model ?? {}
        const model = m.providerID && m.id ? `${m.providerID}/${m.id}` : ""
        const key = (hook?.sessionID ?? "") + "\u0000" + model
        if (!texts.has(key)) texts.set(key, ask(dir, model))
        const text = await texts.get(key)
        if (text && Array.isArray(output?.system)) output.system.push(text)
      } catch {}
    },
  }
}
