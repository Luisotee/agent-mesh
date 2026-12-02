#!/usr/bin/env bash
# The CI equivalent for desktop/ (the repo runs no hosted CI): locked install, generated TypeScript current,
# typecheck, unit tests, build, and the end-to-end tests (the built app, driven over CDP, against a real meshd).
#
#   desktop/scripts/check.sh              # typecheck and build, and the tests the branch's changes can break (scripts/scope.mjs)
#   desktop/scripts/check.sh --full       # every test (also GATES_SCOPE=full); a change to the build, config, generated or shared code does it by itself
#   SKIP_E2E=1 desktop/scripts/check.sh   # without the end-to-end tests
#
# The e2e tests open a real Electron window: on a virtual display when xvfb-run is installed, so nothing pops
# up on your screen (E2E_VISIBLE=1 shows them), else on DISPLAY (scripts/e2e.sh). They build meshd,
# mesh-term, mesh and the fake claude from daemon/ into a temp dir and give every run a state dir, HOME and
# user-data dir of its own under the temp dir: nothing of the user's is read or written.
set -euo pipefail

desktop_dir=$(cd "$(dirname "$0")/.." && pwd)
scope_args=()
for a in "$@"; do [ "$a" = --full ] && scope_args+=(--full); done
export PATH="$PATH:$HOME/.local/go/bin:$HOME/.local/opt/buf/bin"
# A change that cannot break this part ends here: the gate is skipped, its done marker says so, no pass is recorded
# (scripts/gate-scope.sh; GATES_SCOPE=full runs it anyway).
source "$desktop_dir/../scripts/gate-scope.sh"
gate_skip_unless_needed desktop

step() { printf '\n== %s\n' "$*"; }
cd "$desktop_dir"

step "pnpm install (locked)"
pnpm install --frozen-lockfile

step "generated TypeScript is current"
before=$(mktemp -d)
trap 'rm -rf "$before"' EXIT
source "$desktop_dir/../scripts/gate-record.sh"
# What the branch touches decides the tests (scripts/scope.mjs); a scoped pass is not a full one, so it leaves no record
# (the root's `gate-record.sh check` then re-runs it: scoped, so cheap).
while IFS== read -r key value; do printf -v "scope_$key" %s "$value"; done < <(node "$desktop_dir/scripts/scope.mjs" "${scope_args[@]}")
partial=${SKIP_E2E:+partial}
{ [ "$scope_unit" != full ] || [ "$scope_e2e" != full ]; } && partial=partial
gate_record_begin desktop "$partial" # the done marker and, after a full pass, the record (scripts/gate-record.sh)
cp -r src/gen/. "$before"
pnpm gen
if ! diff -r "$before" src/gen >/dev/null; then
  diff -rq "$before" src/gen || true
  echo "desktop/src/gen is stale: commit the output of 'pnpm gen' (in desktop/)" >&2
  exit 1
fi

# The heavy part (typecheck, tests, build, e2e) waits for room in the host-wide gate queue (scripts/gate-slot.sh).
source "$desktop_dir/../scripts/gate-slot.sh"
gate_slot desktop

step "typecheck"
pnpm typecheck

step "scope: unit=$scope_unit e2e=${scope_e2e:-none} ($scope_why)"
case "$scope_unit" in
  full) step "unit tests"; pnpm test ;;
  changed) step "unit tests of what changed"; pnpm exec vitest run --changed "$scope_base" --passWithNoTests ;;
esac

step "build"
pnpm build

if [ -z "${SKIP_E2E:-}" ] && [ -n "$scope_e2e" ] && [ "$scope_e2e" != none ]; then
  step "end-to-end tests ($scope_e2e)"
  if [ "$scope_e2e" = full ]; then pnpm e2e; else pnpm e2e $(printf 'e2e/%s ' $scope_e2e); fi
fi

gate_record_complete # every check passed: only now may the done marker and the record say so
echo
echo "desktop/scripts/check.sh: all passed"
