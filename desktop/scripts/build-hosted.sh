#!/usr/bin/env bash
# Builds the hosted web client (desktop/dist-hosted: index.html, its assets and the WebAssembly relay client): the page
# a public site serves, which reaches hosts only through their relay (docs/relay.md, "Browser clients"). Needs Go (the
# WebAssembly build of daemon/cmd/mesh-web, and Go's own wasm_exec.js) and pnpm. VITE_DEFAULT_RELAY in the environment
# names the relay the sign-in screen offers first (default: the page's own origin). Prints the folder on stdout.
#
#   VITE_DEFAULT_RELAY=https://relay.example.com desktop/scripts/build-hosted.sh
set -euo pipefail
desktop="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
repo="$(cd "$desktop/.." && pwd)"
PATH="$PATH:$HOME/.local/go/bin"
command -v go >/dev/null || { echo "build-hosted.sh: go is not on PATH (the WebAssembly relay client)" >&2; exit 1; }
command -v pnpm >/dev/null || { echo "build-hosted.sh: pnpm is not on PATH" >&2; exit 1; }
out="$desktop/src/web/wasm"
mkdir -p "$out"
(cd "$repo/daemon" && GOOS=js GOARCH=wasm go build -trimpath -ldflags="-s -w" -o "$out/mesh-web.wasm" ./cmd/mesh-web) >&2
cp "$(go env GOROOT)/lib/wasm/wasm_exec.js" "$out/wasm_exec.js"
cd "$desktop"
pnpm install --frozen-lockfile --ignore-scripts >&2
pnpm build:hosted >&2
[[ -f dist-hosted/index.html ]] || { echo "build-hosted.sh: the build left no dist-hosted/index.html" >&2; exit 1; }
echo "$desktop/dist-hosted"
