#!/usr/bin/env bash
# Builds the hosted web client (desktop/dist-hosted: index.html, its assets and the WebAssembly relay client): the page
# a public site serves, which reaches hosts only through their relay (docs/relay.md, "Browser clients"). Needs Go (the
# WebAssembly build of daemon/cmd/mesh-web, and Go's own wasm_exec.js) and pnpm: GO in the environment names the Go
# binary, else it is found on PATH or at ~/.local/go/bin/go under the real home (not $HOME, a scratch dir under
# `mesh secret run`). VITE_DEFAULT_RELAY in the environment names the relay the sign-in screen offers first
# (default: the page's own origin). Prints the folder on stdout.
#
#   VITE_DEFAULT_RELAY=https://relay.example.com desktop/scripts/build-hosted.sh
set -euo pipefail
desktop="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
repo="$(cd "$desktop/.." && pwd)"
real_home() { # the account's home from the passwd database, not $HOME (a scratch dir under `mesh secret run`)
  local home=""
  if command -v getent >/dev/null; then
    home="$(getent passwd "$(id -u)" 2>/dev/null | cut -d: -f6)"
  fi
  if [[ -z "$home" ]]; then
    # shellcheck disable=SC2088 # tilde expansion is the point: ~user reads the passwd database, not $HOME
    home="$(eval echo "~$(id -un)")"
  fi
  printf '%s\n' "$home"
}
find_go() { # $GO, else the go on PATH, else a user-local install under $HOME or the real home
  if [[ -n "${GO:-}" ]]; then
    [[ -x "$GO" ]] && { printf '%s\n' "$GO"; return 0; }
    return 1
  fi
  if command -v go >/dev/null; then command -v go; return 0; fi
  local home
  for home in "${HOME:-}" "$(real_home)"; do
    if [[ -n "$home" && -x "$home/.local/go/bin/go" ]]; then printf '%s\n' "$home/.local/go/bin/go"; return 0; fi
  done
  return 1
}
go_bin="$(find_go)" || { echo "build-hosted.sh: no Go found (GO, go on PATH, or ~/.local/go/bin/go in the real home; the WebAssembly relay client)" >&2; exit 1; }
command -v pnpm >/dev/null || { echo "build-hosted.sh: pnpm is not on PATH" >&2; exit 1; }
out="$desktop/src/web/wasm"
mkdir -p "$out"
(cd "$repo/daemon" && GOOS=js GOARCH=wasm "$go_bin" build -trimpath -ldflags="-s -w" -o "$out/mesh-web.wasm" ./cmd/mesh-web) >&2
cp "$("$go_bin" env GOROOT)/lib/wasm/wasm_exec.js" "$out/wasm_exec.js"
cd "$desktop"
# A release deploy runs this under `mesh secret run`, which drops the caller's environment: pnpm then has a scratch HOME
# (a different store) and no TTY. If the desktop check installed node_modules with the real HOME, pnpm wants to recreate
# the directory and aborts with ERR_PNPM_ABORTED_REMOVE_MODULES_DIR_NO_TTY. Let it recreate the directory without a
# prompt; a direct run is unaffected, and this only changes this install, not the hosted build below. `CI=true` is not
# enough here: confirmModulesPurge is unset by default, so pnpm 11 still prompts (pnpm 12 ignores the flag harmlessly).
pnpm install --frozen-lockfile --ignore-scripts --config.confirmModulesPurge=false >&2
pnpm build:hosted >&2
[[ -f dist-hosted/index.html ]] || { echo "build-hosted.sh: the build left no dist-hosted/index.html" >&2; exit 1; }
echo "$desktop/dist-hosted"
