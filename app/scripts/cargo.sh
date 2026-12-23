#!/usr/bin/env bash
# Runs cargo for the app. A machine without a C compiler (or with AGENT_MESH_APP_DOCKER=1) runs it in the
# `agent-mesh-gpui` image, as the calling user and with the paths unchanged. One build at a time per machine.
set -euo pipefail
app="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
root="$(cd "$app/.." && pwd)"
export CARGO_TARGET_DIR="${CARGO_TARGET_DIR:-$HOME/.cache/agent-mesh-app-target}"
# Fewer on a small machine: other agents work beside the build.
jobs=6
[ "$(awk '/^MemTotal:/ {print $2}' /proc/meminfo 2>/dev/null || echo 0)" -ge 12582912 ] || jobs=4
export CARGO_BUILD_JOBS="${CARGO_BUILD_JOBS:-$jobs}"
mkdir -p "$CARGO_TARGET_DIR"
lock="$HOME/.cache/agent-mesh-app-build.lock"
cargo="${CARGO:-$(command -v cargo || echo "$HOME/.cargo/bin/cargo")}"
if command -v cc >/dev/null && [ -z "${AGENT_MESH_APP_DOCKER:-}" ]; then
  cd "$app"
  exec flock "$lock" "$cargo" "$@"
fi
tools="${AGENT_MESH_APP_TOOLS:-$HOME/.cache/agent-mesh-app-tools}" # what app/packaging/tools.sh fetched, for a release build
mkdir -p "$tools"
exec flock "$lock" docker run --rm --user "$(id -u):$(id -g)" --network host \
  -e HOME="$HOME" -e CARGO_TARGET_DIR -e CARGO_BUILD_JOBS -e ZIG_GLOBAL_CACHE_DIR="$CARGO_TARGET_DIR/zig-global" -e PATH="$tools/zig:$HOME/.cargo/bin:/usr/local/bin:/usr/bin:/bin" \
  -v "$HOME/.cargo:$HOME/.cargo" -v "$HOME/.rustup:$HOME/.rustup" -v "$CARGO_TARGET_DIR:$CARGO_TARGET_DIR" -v "$root:$root" -v "$tools:$tools" \
  -w "$app" "${AGENT_MESH_APP_IMAGE:-agent-mesh-gpui}" cargo "$@"
