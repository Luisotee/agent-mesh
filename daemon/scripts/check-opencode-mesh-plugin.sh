#!/usr/bin/env bash
# Checks share/opencode/mesh-plugin.js without a daemon or a model: node loads it as OpenCode does (V1 plugin), and the
# hook's decisions are asserted — the `question` tool is refused with what to do instead, another tool passes, and its
# event hooks are harmless in a session the mesh did not start (no AGENT_MESH_STATE/AGENT: they must not spawn or
# throw). The spawn into `mesh hook opencode` needs a daemon and is checked live (`daemon/README.md`, "Live checks").
#
#   daemon/scripts/check-opencode-mesh-plugin.sh
set -euo pipefail
here="$(cd "$(dirname "$0")/.." && pwd)"
plugin="$here/share/opencode/mesh-plugin.js"
node --input-type=module - "$plugin" <<'JS'
const plugin = process.argv[2]
const m = await import("file://" + plugin)
const h = await m.MeshPlugin()
let bad = 0
const check = (what, ok) => {
  if (ok) console.log("ok: " + what)
  else {
    bad++
    console.log("FAIL: " + what)
  }
}
try {
  await h["tool.execute.before"]({ tool: "question" }, { args: {} })
  check("the question tool is refused", false)
} catch (e) {
  check("the question tool is refused, naming `mesh send parent --type question`", /mesh send parent --type question/.test(e.message))
}
try {
  await h["tool.execute.before"]({ tool: "bash" }, { args: { command: "ls" } })
  check("another tool passes", true)
} catch {
  check("another tool passes", false)
}
// A root's terminal is the user's: the question is theirs, so it passes there.
process.env.AGENT_MESH_ROLE = "root"
try {
  await h["tool.execute.before"]({ tool: "question" }, { args: {} })
  check("a root keeps the question tool", true)
} catch {
  check("a root keeps the question tool", false)
}
delete process.env.AGENT_MESH_ROLE
// A session the mesh did not start: no state, no agent to report to, and nothing to spawn.
delete process.env.AGENT_MESH_STATE
delete process.env.AGENT_MESH_AGENT
for (const type of ["session.status", "session.idle", "session.error", "session.created", "message.updated"]) {
  await h.event({ event: { type, properties: { status: { type: "idle" }, sessionID: "ses_x" } } })
}
check("its events are harmless outside a mesh session", true)
if (bad) process.exit(1)
JS
echo "all checks passed"
