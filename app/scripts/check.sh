#!/usr/bin/env bash
# The check for app/ (CI runs this same script, .github/workflows/ci.yml): format, generated code current, clippy (which
# compiles), no tests. A warm run is about a minute; a cold one compiles GPUI and takes a few.
#
#   app/scripts/check.sh                   # format, generated code current, clippy
#   GATES_SCOPE=full app/scripts/check.sh  # even when the change cannot break the app part (scripts/gate-scope.sh)
set -euo pipefail

app_dir=$(cd "$(dirname "$0")/.." && pwd)

step() { printf '\n== %s\n' "$*"; }

source "$app_dir/../scripts/gate-scope.sh"
gate_skip_unless_needed app # a change that cannot break this part ends here, at once
scratch=$(mktemp -d "${TMPDIR:-/var/tmp}/ck.XXXXXX")
trap 'rm -rf "$scratch"' EXIT
source "$app_dir/../scripts/gate-record.sh"
gate_record_begin app # the done marker and, after a pass, the record (scripts/gate-record.sh)
cd "$app_dir"

step "rustfmt"
scripts/cargo.sh fmt --all --check

step "generated code is current"
cp -R crates/client/src/gen "$scratch/gen"
scripts/gen.sh
if ! diff -r "$scratch/gen" crates/client/src/gen >/dev/null; then
  diff -rq "$scratch/gen" crates/client/src/gen || true
  echo "app/crates/client/src/gen is stale: commit the output of 'app/scripts/gen.sh'" >&2
  exit 1
fi

step "clippy (product code, no test files)"
scripts/cargo.sh clippy --workspace --locked -- -D warnings

step "release notes are current"
"$app_dir/../scripts/notes.py" --check

step "texts are marked for translation"
"$app_dir/../scripts/lang.py" check app

step "shellcheck"
"$app_dir/../scripts/lint-shell.sh" app

gate_record_complete # every check passed: only now may the done marker and the record say so
echo
echo "app/scripts/check.sh: all passed"
