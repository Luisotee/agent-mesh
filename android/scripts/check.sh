#!/usr/bin/env bash
# The CI equivalent for android/ (the repo runs no hosted CI): generated code up to date, JVM unit tests (the
# Compose screens under Robolectric, and the end-to-end tests against a real meshd, skipped when Go isn't found),
# lint, and a debug APK. No emulator is needed.
#
#   android/scripts/check.sh             # compile, and the tests, lint and APKs the branch's changes call for (scripts/scope.py)
#   android/scripts/check.sh --full      # every test, lint, the debug and the release APK (also GATES_SCOPE=full)
#   SKIP_E2E=1 android/scripts/check.sh   # without the meshd end-to-end tests
#
# One Gradle run does all of it (one JVM start and configuration, not two). The release APK (R8) is built only when the build,
# the manifest or the proguard rules changed, or with --full; ShotsTest (pictures, no assertions) runs only with SHOTS=1.
#
# Toolchains come from scripts/setup.sh (the SDK, a JDK and Gradle under ~/.local/opt); nothing is global.
set -euo pipefail
cd "$(dirname "$0")/.."
repo=$(cd .. && pwd)
# A change that cannot break this part ends here: the gate is skipped, its done marker says so, no pass is recorded
# (scripts/gate-scope.sh; GATES_SCOPE=full runs it anyway).
source "$repo/scripts/gate-scope.sh"
gate_skip_unless_needed android
source scripts/env.sh
[ -d "$ANDROID_HOME/platforms" ] && command -v javac >/dev/null || { echo "run android/scripts/setup.sh first" >&2; exit 1; }

source "$repo/scripts/gate-record.sh"
scope_args=()
for a in "$@"; do [ "$a" = --full ] && scope_args+=(--full); done
while IFS== read -r key value; do printf -v "scope_$key" %s "$value"; done < <(python3 scripts/scope.py "${scope_args[@]}")
partial=${SKIP_E2E:+partial}
# A scoped pass is not a full one, so it leaves no record (the root's `gate-record.sh check` then re-runs it: scoped, so cheap).
{ [ "$scope_tests" != full ] || [ "$scope_lint" != 1 ] || [ "$scope_release" != 1 ]; } && partial=partial
gate_record_begin android "$partial" # the done marker and, after a full pass, the record (scripts/gate-record.sh)

step() { printf '\n== %s\n' "$*"; }

step "generated code is current"
scripts/gen.sh
# Regenerating must change nothing against what is staged or committed, and add no file.
if ! git -C "$repo" diff --quiet -- android/app/src/gen || [ -n "$(git -C "$repo" ls-files --others --exclude-standard -- android/app/src/gen)" ]; then
  git -C "$repo" status --short -- android/app/src/gen
  echo "android/app/src/gen is stale: commit the output of android/scripts/gen.sh" >&2
  exit 1
fi

# Gradle and its test JVM are the heaviest of the gates: wait for room in the host-wide gate queue (scripts/gate-slot.sh) first.
source "$repo/scripts/gate-slot.sh"
gate_slot android

# SKIP_E2E reaches the test JVM, where DaemonHarness skips the meshd tests (and is part of the test task's inputs).
step "scope: tests=${scope_tests:0:200} lint=$scope_lint release=$scope_release ($scope_why)"
tasks=()
case "$scope_tests" in
  none) tasks+=(compileDebugUnitTestKotlin) ;;
  full) tasks+=(testDebugUnitTest) ;;
  *) tasks+=(testDebugUnitTest); for c in $scope_tests; do tasks+=(--tests "*.$c"); done ;;
esac
[ "$scope_lint" = 1 ] && tasks+=(lintDebug assembleDebug)
# The release-type APK must at least build (R8 complains about a missing class here, not on the phone); it has not run on a device.
[ "$scope_release" = 1 ] && tasks+=(assembleRelease)
step "gradle ${tasks[*]:0:3}…"
./gradlew --no-daemon "${tasks[@]}"
[ "$scope_lint" = 1 ] && ls -l app/build/outputs/apk/debug/app-debug.apk
[ "$scope_release" = 1 ] && ls -l app/build/outputs/apk/release/app-release.apk

gate_record_complete # every check passed: only now may the done marker and the record say so
echo
echo "android/check.sh: all passed"
