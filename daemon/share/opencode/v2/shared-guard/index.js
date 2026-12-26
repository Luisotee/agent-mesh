// Turns on what only one agent can use at a time, for OpenCode 2 (see ../../shared-guard.js, the check).
import { SharedGuard } from "../../shared-guard.js"

export default {
  id: "agent-mesh-shared-guard",
  async setup(ctx) {
    const guard = await SharedGuard()
    await ctx.tool.hook("execute.before", async (e) => {
      if (e?.tool !== "shell") return
      await guard["tool.execute.before"]({ tool: "bash", callID: e.id }, { args: { command: e.input?.command ?? "" } })
    })
    await ctx.tool.hook("execute.after", async (e) => {
      if (e?.tool !== "shell") return
      const result = { output: "" }
      await guard["tool.execute.after"]({ callID: e.id }, result)
      const text = result.output.trim()
      if (!text || e.status !== "completed") return
      const content = e.result?.content
      e.result = { ...e.result, content: Array.isArray(content) ? [...content, { type: "text", text }] : `${content ?? ""}\n${text}` }
    })
  },
}
