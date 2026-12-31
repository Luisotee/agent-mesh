#!/usr/bin/env bash
# The check for web/ (CI runs this same script, .github/workflows/ci.yml): locked install, generated TypeScript current, typecheck and build
# of the product code (both pages' code), in about a minute. It runs no test: the old suite is deprecated (web/CLAUDE.md), and the typecheck leaves the test files out (tsconfig.check.json).
#
#   web/scripts/check.sh                   # install, generated code current, typecheck, build
#   GATES_SCOPE=full web/scripts/check.sh  # even when the change cannot break the web part (scripts/gate-scope.sh)
set -euo pipefail

web_dir=$(cd "$(dirname "$0")/.." && pwd)
export PATH="$PATH:$HOME/.local/go/bin:$HOME/.local/opt/buf/bin"

step() { printf '\n== %s\n' "$*"; }

source "$web_dir/../scripts/gate-scope.sh"
gate_skip_unless_needed web # a change that cannot break this part ends here, at once
# Scratch dirs of the gate's own on disk under the caller's TMPDIR (else /var/tmp), not the shared /tmp tmpfs:
# pnpm and every tool it runs (vite, tsc) then build there instead of filling /tmp. A killed gate leaves nothing behind.
scratch=$(mktemp -d "${TMPDIR:-/var/tmp}/ck.XXXXXX")
export TMPDIR="$scratch/tmp" GOTMPDIR="$scratch/gotmp" TEMP="$scratch/tmp" TMP="$scratch/tmp" CLAUDE_CODE_TMPDIR="$scratch/claude"
mkdir -p "$TMPDIR" "$GOTMPDIR" "$CLAUDE_CODE_TMPDIR"
before="$scratch/gen"
mkdir -p "$before"
trap 'rm -rf "$scratch"' EXIT
source "$web_dir/../scripts/gate-record.sh"
gate_record_begin web # the done marker and, after a pass, the record (scripts/gate-record.sh)
cd "$web_dir"

step "pnpm install (locked)"
pnpm install --frozen-lockfile

step "generated TypeScript is current"
cp -R src/gen/. "$before"
pnpm gen
if ! diff -r "$before" src/gen >/dev/null; then
  diff -rq "$before" src/gen || true
  echo "web/src/gen is stale: commit the output of 'pnpm gen' (in web/)" >&2
  exit 1
fi

step "typecheck (product code, no test files)"
pnpm typecheck

step "build"
pnpm build:web

step "release notes are current"
"$web_dir/../scripts/notes.py" --check

step "texts are marked for translation"
"$web_dir/../scripts/lang.py" check web

step "shellcheck"
"$web_dir/../scripts/lint-shell.sh" web

gate_record_complete # every check passed: only now may the done marker and the record say so
echo
echo "web/scripts/check.sh: all passed"
