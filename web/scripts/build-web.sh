#!/usr/bin/env bash
# Builds the web client (web/dist-web: index.html and its assets), the page meshd serves from <lib>/web
# (`meshd --web-dir`). Installs the locked dependencies without their install scripts (a page
# needs none), builds, and prints the folder on stdout; progress goes to stderr.
#
#   web/scripts/build-web.sh        # scripts/release.sh, install.sh and app/packaging/daemon-resources.sh call it
set -euo pipefail
web="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
command -v pnpm >/dev/null || { echo "build-web.sh: pnpm is not on PATH (the web client's build)" >&2; exit 1; }
cd "$web"
pnpm install --frozen-lockfile --ignore-scripts >&2
pnpm build:web >&2
[[ -f dist-web/index.html ]] || { echo "build-web.sh: the build left no dist-web/index.html" >&2; exit 1; }
echo "$web/dist-web"
