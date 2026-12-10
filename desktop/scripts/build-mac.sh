#!/usr/bin/env bash
# Builds the macOS app (Apple Silicon and Intel) as two zips, on Linux or WSL: electron-builder packs the .app folders
# (off macOS it can neither sign nor make a dmg), rcodesign gives each an ad-hoc signature, and `zip` stores them with
# their symlinks. An ad-hoc signature is free and is what lets a modified Electron bundle start on Apple Silicon; it
# is not a Developer ID, so Gatekeeper still asks the user to approve the app once (docs/install.md, "macOS").
#
#   desktop/scripts/build-mac.sh                 # zips into desktop/release/
#   OUT_DIR=dir desktop/scripts/build-mac.sh     # a release's files into dir instead
#
# rcodesign (apple-codesign, a static binary: https://github.com/indygreg/apple-platform-rs/releases) is found on PATH, in
# ~/.local/bin or ~/.local/opt/rcodesign, or by $RCODESIGN; without it the zips are built unsigned, with a warning.
set -euo pipefail

desktop="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
out="${OUT_DIR:-$desktop/release}"
mkdir -p "$out"
out="$(cd "$out" && pwd)"
command -v zip >/dev/null || { echo "build-mac.sh: needs zip" >&2; exit 1; }

sign="${RCODESIGN:-}"
for c in rcodesign "$HOME/.local/bin/rcodesign" "$HOME/.local/opt/rcodesign/rcodesign"; do
  [[ -n "$sign" ]] || { command -v "$c" >/dev/null 2>&1 && sign="$(command -v "$c")"; } || true
done
[[ -n "$sign" ]] || echo "warning: rcodesign not found: the macOS zips are not signed at all, and an Apple Silicon Mac refuses to start an unsigned bundle (see the header)" >&2

cd "$desktop"
version="$(node -p "require('./package.json').version")"
rm -rf release/mac release/mac-arm64
CSC_IDENTITY_AUTO_DISCOVERY=false pnpm run pack:mac:dir

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
for pair in arm64:mac-arm64 x64:mac; do
  arch="${pair%%:*}" dir="release/${pair##*:}"
  app="$dir/agent-mesh.app"
  [[ -d "$app" ]] || { echo "build-mac.sh: electron-builder left no $app" >&2; exit 1; }
  mkdir -p "$work/$arch"
  if [[ -n "$sign" ]]; then
    "$sign" sign "$app" "$work/$arch/agent-mesh.app" >/dev/null
  else
    cp -R "$app" "$work/$arch/agent-mesh.app"
  fi
  zipfile="$out/agent-mesh-$version-mac-$arch.zip"
  rm -f "$zipfile"
  (cd "$work/$arch" && zip -qry "$zipfile" agent-mesh.app)
  echo "wrote $zipfile"
done
