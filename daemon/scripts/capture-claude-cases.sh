#!/usr/bin/env bash
# Captures what the main capture (capture-claude-hooks.sh) leaves out, from a real Claude Code: a subagent, a
# refused permission, the idle reminder, an MCP elicitation dialog and the task tools (TaskCreate/TaskUpdate, which
# Claude Code 2.1.336 offers in place of TodoWrite when CLAUDE_CODE_ENABLE_TODO_TOOLS=1). Run it BY HAND; never
# from a test or CI. Like the main capture it runs the real `claude` through a meshd of its own on a temp state dir
# (the account's usage, a few short turns on Haiku, a transcript under ~/.claude/projects/), in a temp git repo that
# holds a tiny MCP server (internal/testutil/capturehooks/elicit_server.py) in its .mcp.json. Output:
# internal/adapter/claude/hookcases/<claude version>/<case>/ (scrubbed hook payloads, the dialogs' screens, the
# task tools' session record) and cases.json.
#
#   daemon/scripts/capture-claude-cases.sh [--claude <path>]
#
# Read the diff before committing: the scrubber refuses a payload that still names the user, the host or an email,
# but it can't know what else a prompt revealed.
set -euo pipefail

daemon_dir=$(cd "$(dirname "$0")/.." && pwd)
export PATH="$PATH:$HOME/.local/go/bin"
claude=claude
case "${1:-}" in
  "") ;;
  --claude) claude=${2:?--claude needs a path to the claude binary} ;;
  *) echo "usage: $0 [--claude <path>]" >&2; exit 2 ;;
esac
command -v "$claude" >/dev/null || { echo "no claude on PATH (or --claude <path>)" >&2; exit 1; }
claude_path=$(command -v "$claude")

root=$(mktemp -d /tmp/capture-cases-XXXXXX)
meshd_pid=
cleanup() {
  [ -n "$meshd_pid" ] && kill "$meshd_pid" 2>/dev/null || true
  rm -rf "$root"
}
trap cleanup EXIT

echo "building into $root/bin"
(cd "$daemon_dir" && CGO_ENABLED=0 go build -o "$root/bin/" ./cmd/meshd ./cmd/mesh-term ./cmd/mesh ./internal/testutil/capturehooks)

repo="$root/repo"
mkdir -p "$repo/.claude" "$root/capture"
git -C "$repo" init -q -b main
printf '# Capture repo\n\nA repository for recording a Claude Code session.\n' > "$repo/README.md"
cp "$daemon_dir/internal/testutil/capturehooks/elicit_server.py" "$repo/elicit_server.py"
printf '{"mcpServers":{"elicit":{"command":"python3","args":["elicit_server.py"]}}}\n' > "$repo/.mcp.json"
# The server is approved up front: its approval dialog is not what is captured here.
printf '{"enableAllProjectMcpServers":true}\n' > "$repo/.claude/settings.json"
git -C "$repo" add -A
git -C "$repo" -c user.name=capture -c user.email=capture@example.invalid commit -q -m "init"

# The account's own settings may bypass permissions: the agent runs through a wrapper that asks.
cat > "$root/bin/claude-asks" <<WRAP
#!/usr/bin/env bash
exec "$claude_path" --permission-mode default "\$@"
WRAP
chmod +x "$root/bin/claude-asks"

state="$root/state"
AGENT_MESH_HOOK_CAPTURE_EVENTS="SubagentStart,PostToolUseFailure,PermissionDenied,Elicitation,ElicitationResult,TaskCreated,TaskCompleted" \
"$root/bin/meshd" --state "$state" --term-launch detached --max-lifetime 40m \
  --mesh "$root/bin/mesh" --term-binary "$root/bin/mesh-term" --cli "claude=$root/bin/claude-asks" \
  --agent-env "AGENT_MESH_HOOK_CAPTURE=$root/capture" --agent-env "CLAUDE_CODE_ENABLE_TODO_TOOLS=1" >"$root/meshd.log" 2>&1 &
meshd_pid=$!
for _ in $(seq 1 100); do [ -f "$state/meshd.json" ] && break; sleep 0.1; done
[ -f "$state/meshd.json" ] || { cat "$root/meshd.log" >&2; echo "meshd did not start" >&2; exit 1; }
# Lean off: a lean launch is --strict-mcp-config, which ignores the repo's .mcp.json. Permission prompts on: the
# default (`skip_permissions` true) starts Claude with --dangerously-skip-permissions, which nothing then asks under.
mesh() { env -u AGENT_MESH_TOKEN AGENT_MESH_STATE="$state" "$root/bin/mesh" "$@" >/dev/null; }
mesh set --key claude.lean --value false
mesh set --key skip_permissions --value false

"$root/bin/capturehooks" --cases --state "$state" --capture "$root/capture" --repo "$repo" \
  --out "$daemon_dir/internal/adapter/claude/hookcases" --claude "$claude_path" || { echo "--- meshd log" >&2; tail -20 "$root/meshd.log" >&2; exit 1; }
