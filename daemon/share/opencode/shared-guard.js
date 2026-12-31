// Turns on what only one agent of the host can use at a time (the `shared.things` setting; daemon/internal/daemon/
// shared.go), for OpenCode, which has no hooks: a bash command that names a program of such a thing is put to the daemon
// before it runs, and refused with who has the thing when another agent does; its result carries the line about the turn
// it took. The daemon writes the programs to `<state>/shared-programs.json` only while the setting names any: without
// that file a command costs one failed read, and no process. Any failure lets the command run.

import { spawn } from "node:child_process"
import { readFileSync } from "node:fs"
import { join } from "node:path"

const { AGENT_MESH_STATE: stateDir, AGENT_MESH_AGENT: agent } = process.env

const names = (command) => {
  if (!stateDir || !agent || !command) return false
  try {
    const line = command.toLowerCase()
    return JSON.parse(readFileSync(join(stateDir, "shared-programs.json"), "utf8")).some((p) => line.includes(p))
  } catch {
    return false
  }
}

const ask = (event, command) =>
  new Promise((resolve) => {
    let out = ""
    try {
      const child = spawn("mesh", ["hook", "opencode", "--state", stateDir, "--agent", agent, event], {
        windowsHide: true,
        stdio: ["pipe", "pipe", "ignore"],
      })
      const timer = setTimeout(() => {
        child.kill()
        resolve("")
      }, 4000)
      child.on("error", () => resolve(""))
      child.stdin.on("error", () => {})
      child.stdout.on("data", (b) => (out += b))
      child.on("close", () => {
        clearTimeout(timer)
        resolve(out.trim())
      })
      child.stdin.end(JSON.stringify({ event, command }))
    } catch {
      resolve("")
    }
  })

// The commands put to the daemon, by call, until their result comes. OpenCode takes every export for a plugin, so this
// factory is the only one; ./v2/shared-guard adapts it.
export const SharedGuard = async () => {
  const calls = new Map()
  return {
    "tool.execute.before": async (input, output) => {
      const command = String(output?.args?.command ?? "")
      if (input?.tool !== "bash" || !names(command)) return
      let answer
      try {
        answer = JSON.parse(await ask("shared-before", command))
      } catch {}
      if (answer?.decision === "deny") throw new Error(answer.reason)
      calls.set(input.callID, command)
    },
    "tool.execute.after": async (input, output) => {
      const command = calls.get(input?.callID)
      if (command === undefined) return
      calls.delete(input.callID)
      const note = await ask("shared-after", command)
      if (note && typeof output?.output === "string") output.output += "\n" + note
    },
  }
}
