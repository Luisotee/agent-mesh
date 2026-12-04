#!/usr/bin/env bash
# Captures what a real Claude Code fires when a turn ends on a usage limit: its StopFailure hook and the screen. A real
# limit can't be had on demand, so the API is a local stand-in (internal/testutil/capturehooks/limit_stub.py) that
# answers HTTP 429 with the unified rate-limit headers (a five-hour window, a weekly one) and, last, a 429 with none (a
# capacity error): ANTHROPIC_BASE_URL points the agent at it, nothing is spent, and what is real is Claude Code's own
# message and hook. Run it BY HAND; never from a test or CI. Like the main capture it runs the real `claude` through a
# meshd of its own on a temp state dir, in a temp git repo, on Haiku (the stand-in answers before any token is used).
# Output: internal/adapter/claude/hookcases/<claude version>/limit-*/ and limits.json.
#
#   daemon/scripts/capture-claude-limit.sh [--claude <path>]
#
# Read the diff before committing: the scrubber refuses a payload that still names the user, the host or an email.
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

root=$(mktemp -d /tmp/capture-limit-XXXXXX)
meshd_pid=
stub_pid=
cleanup() {
  [ -n "$meshd_pid" ] && kill "$meshd_pid" 2>/dev/null || true
  [ -n "$stub_pid" ] && kill "$stub_pid" 2>/dev/null || true
  rm -rf "$root"
}
trap cleanup EXIT

echo "building into $root/bin"
(cd "$daemon_dir" && CGO_ENABLED=0 go build -o "$root/bin/" ./cmd/meshd ./cmd/mesh-term ./cmd/mesh ./internal/testutil/capturehooks)

repo="$root/repo"
mkdir -p "$repo" "$root/capture"
git -C "$repo" init -q -b main
printf '# Capture repo\n\nA repository for recording a Claude Code session.\n' > "$repo/README.md"
git -C "$repo" add README.md
git -C "$repo" -c user.name=capture -c user.email=capture@example.invalid commit -q -m "init"

port=$((20000 + RANDOM % 20000))
python3 "$daemon_dir/internal/testutil/capturehooks/limit_stub.py" "$port" "$root/stub-mode" >/dev/null 2>&1 &
stub_pid=$!

state="$root/state"
"$root/bin/meshd" --state "$state" --term-launch detached --max-lifetime 30m \
  --mesh "$root/bin/mesh" --term-binary "$root/bin/mesh-term" --cli "claude=$claude_path" \
  --agent-env "AGENT_MESH_HOOK_CAPTURE=$root/capture" --agent-env "ANTHROPIC_BASE_URL=http://127.0.0.1:$port" >"$root/meshd.log" 2>&1 &
meshd_pid=$!
for _ in $(seq 1 100); do [ -f "$state/meshd.json" ] && break; sleep 0.1; done
[ -f "$state/meshd.json" ] || { cat "$root/meshd.log" >&2; echo "meshd did not start" >&2; exit 1; }
# A limit moves the agent to the next model of its chain by default: the capture wants it to stay and show it.
env -u AGENT_MESH_TOKEN AGENT_MESH_STATE="$state" "$root/bin/mesh" set --key limits.auto --value off >/dev/null

"$root/bin/capturehooks" --limit --stub-mode-file "$root/stub-mode" --state "$state" --capture "$root/capture" --repo "$repo" \
  --out "$daemon_dir/internal/adapter/claude/hookcases" --claude "$claude_path" || { echo "--- meshd log" >&2; tail -20 "$root/meshd.log" >&2; exit 1; }
