#!/usr/bin/env bash
# The Android quick check, for a worker while building: compile and the unit tests the branch's changes call for
# (scripts/scope.py), no lint, no APK, no gate queue. check.sh is the gate.
#
#   android/scripts/quick.sh          # what the branch changed
#   android/scripts/quick.sh --full   # every unit test (also GATES_SCOPE=full)
set -euo pipefail
cd "$(dirname "$0")/.."
source scripts/env.sh
scope_args=()
for a in "$@"; do [ "$a" = --full ] && scope_args+=(--full); done
while IFS== read -r key value; do printf -v "scope_$key" %s "$value"; done < <(python3 scripts/scope.py "${scope_args[@]}")
echo "== scope: tests=${scope_tests:0:200} ($scope_why)"
case "$scope_tests" in
  none) tasks=(compileDebugUnitTestKotlin) ;;
  full) tasks=(testDebugUnitTest) ;;
  *) tasks=(testDebugUnitTest); for c in $scope_tests; do tasks+=(--tests "*.$c"); done ;;
esac
./gradlew --no-daemon "${tasks[@]}"
echo "android/scripts/quick.sh: passed"
