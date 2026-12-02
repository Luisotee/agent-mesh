#!/usr/bin/env bash
# The checks of a change: every part's check.sh (lint, format, generated code current, compile; no test), for the parts the
# change touches (scripts/gate-scope.sh), one after the other. A PR's checks take at most about a minute in total.
#
#   scripts/check.sh            # the parts this branch touches against origin/main
#   scripts/check.sh --all      # every part (also GATES_SCOPE=full)
set -euo pipefail
repo=$(cd "$(dirname "$0")/.." && pwd)
[ "${1:-}" != --all ] || export GATES_SCOPE=full
parts=$("$repo/scripts/gate-scope.sh" parts)
[ -n "$parts" ] || { echo "check.sh: no part to check"; exit 0; }
for p in $parts; do
  echo "######## $p"
  "$repo/$p/scripts/check.sh"
done
echo
echo "check.sh: all passed ($(echo $parts))"
