#!/usr/bin/env bash
# Builds the daemon the Windows app ships beside itself: meshd, mesh-term
# and mesh for windows/amd64 and windows/arm64 (meshd and mesh-term as GUI-subsystem programs, so no console window
# opens at logon), with the daemon's share folder, the web client and the rules, into OUT/x64 and OUT/arm64. The installer's `mesh service install` sets them up (windows/installer.nsi).
#
#   app/packaging/daemon-resources.sh OUT
#
# Needs Go (on PATH or in ~/.local/go). DAEMON_LDFLAGS adds -ldflags (scripts/release.sh stamps the version with it).
set -euo pipefail
repo="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
out="${1:?usage: daemon-resources.sh OUT}"
go_bin="$(command -v go || echo "$HOME/.local/go/bin/go")"
[[ -x "$go_bin" ]] || { echo "daemon-resources.sh: Go is not installed (PATH or ~/.local/go)" >&2; exit 1; }
tags="ts_omit_logtail,ts_omit_peerapiserver"
ldflags="-s -w ${DAEMON_LDFLAGS:-}"
web="$("$repo/web/scripts/build-web.sh")"
for pair in x64:amd64 arm64:arm64; do
  arch="${pair%%:*}" goarch="${pair#*:}"
  dir="$out/$arch"
  rm -rf "$dir"
  mkdir -p "$dir/bin"
  echo "building the daemon for windows/$goarch into $dir..."
  (cd "$repo/daemon" && env CGO_ENABLED=0 GOOS=windows GOARCH="$goarch" "$go_bin" build -trimpath -buildvcs=false -tags "$tags" \
    -ldflags "$ldflags -H windowsgui" -o "$dir/bin/" ./cmd/meshd ./cmd/mesh-term \
    && env CGO_ENABLED=0 GOOS=windows GOARCH="$goarch" "$go_bin" build -trimpath -buildvcs=false -tags "$tags" \
    -ldflags "$ldflags" -o "$dir/bin/" ./cmd/mesh)
  cp -R "$repo/daemon/share" "$dir/share"
  cp -R "$web" "$dir/web"
  cp -R "$repo/rules" "$dir/rules"
done
