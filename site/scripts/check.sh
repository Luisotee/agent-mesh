#!/usr/bin/env bash
# The check for site/ (CI runs this same script, .github/workflows/ci.yml): locked install, typecheck and build of the page. It runs no test.
#
#   site/scripts/check.sh                   # install, typecheck, build
#   GATES_SCOPE=full site/scripts/check.sh  # even when the change cannot break the page (scripts/gate-scope.sh)
set -euo pipefail

site_dir=$(cd "$(dirname "$0")/.." && pwd)

step() { printf '\n== %s\n' "$*"; }

source "$site_dir/../scripts/gate-scope.sh"
gate_skip_unless_needed site # a change that cannot break this part ends here, at once
# Scratch on disk under the caller's TMPDIR (else /var/tmp), not the shared /tmp tmpfs, as in web/scripts/check.sh.
scratch=$(mktemp -d "${TMPDIR:-/var/tmp}/ck.XXXXXX")
export TMPDIR="$scratch"
trap 'rm -rf "$scratch"' EXIT
source "$site_dir/../scripts/gate-record.sh"
gate_record_begin site # the done marker and, after a pass, the record (scripts/gate-record.sh)
cd "$site_dir"

step "pnpm install (locked)"
pnpm install --frozen-lockfile

step "typecheck and build"
pnpm build

step "texts are marked for translation"
"$site_dir/../scripts/lang.py" check site

step "shellcheck"
"$site_dir/../scripts/lint-shell.sh" site

gate_record_complete # every check passed: only now may the done marker and the record say so
echo
echo "site/scripts/check.sh: all passed"
