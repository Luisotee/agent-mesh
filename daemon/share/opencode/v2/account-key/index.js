// An added account's launch for OpenCode 2 (the alias providers of ../../../internal/adapter/opencode, addAccountProvider):
// the alias inherits the canonical provider whole, with the console login's workspace header, which would send the
// account's key to that login's workspace (403 "Workspace access denied"). The header is deleted as the request leaves:
// no config can remove it, and the gateway answers an empty one with a bare 400. The key names its own workspace.
const ORG = "x-opencode-org-id"

export default {
  id: "agent-mesh-account-key",
  async setup(ctx) {
    for (const providerID of ["mesh-opencode-go", "mesh-opencode-zen"]) {
      // The Responses models stream over a WebSocket, whose handshake is a hook of its own.
      for (const hook of ["http.request", "experimental.ws.handshake"]) {
        await ctx.session.hook(hook, (e) => strip(e), { providerID })
      }
    }
  },
}

function strip(e) {
  for (const h of [e?.request?.headers, e?.headers]) {
    if (!h) continue
    if (typeof h.delete === "function") h.delete(ORG)
    else for (const k of Object.keys(h)) if (k.toLowerCase() === ORG) delete h[k]
  }
}
