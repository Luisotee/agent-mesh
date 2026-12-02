#!/usr/bin/env bash
# The desktop's quick check, for a worker while building: typecheck and the unit tests of the files the branch changed
# (vitest's import graph, scripts/scope.mjs), no build, no end-to-end tests, no gate queue. check.sh is the gate.
#
#   desktop/scripts/quick.sh          # what the branch changed
#   desktop/scripts/quick.sh --full   # every unit test (also GATES_SCOPE=full)
set -euo pipefail
desktop_dir=$(cd "$(dirname "$0")/.." && pwd)
cd "$desktop_dir"
scope_args=()
for a in "$@"; do [ "$a" = --full ] && scope_args+=(--full); done
while IFS== read -r key value; do printf -v "scope_$key" %s "$value"; done < <(node scripts/scope.mjs "${scope_args[@]}")
echo "== scope: unit=$scope_unit ($scope_why)"
echo "== typecheck"
pnpm typecheck
case "$scope_unit" in
  full) echo "== unit tests"; pnpm test ;;
  changed) echo "== unit tests of what changed"; pnpm exec vitest run --changed "$scope_base" --passWithNoTests ;;
esac
echo "desktop/scripts/quick.sh: passed (e2e not run: $(node scripts/scope.mjs "${scope_args[@]}" | sed -n 's/^e2e=//p'))"
