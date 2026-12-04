// What the V2 guard plugins share (`share/opencode/v2`): the V1 guards (`../kill-guard.js`, `../readonly-guard.js`,
// `../edit-guard.js`) hold the checks, written once; this adapts a V1 guard to OpenCode 2's plugin API. A V1 guard is a
// factory returning `{"tool.execute.before": (input, output)}` for the `bash` tool with `output.args.command|workdir`;
// V2 calls `ctx.tool.hook("execute.before", e)` with `e.tool === "shell"` and `e.input.command`. A throw refuses the call.
export const adapt = (factory, id) => ({
  id,
  async setup(ctx) {
    const directory = ctx?.location?.directory ?? process.cwd()
    const guard = await factory({ directory })
    const before = guard?.["tool.execute.before"]
    if (!before) return
    await ctx.tool.hook("execute.before", async (e) => {
      if (e?.tool !== "shell") return
      const input = e.input ?? {}
      await before({ tool: "bash" }, { args: { command: input.command ?? "", workdir: input.workdir ?? input.cwd ?? "" } })
    })
  },
})
