#!/usr/bin/env bash
# The CI equivalent for android/ (the repo runs no hosted CI): generated code up to date, JVM unit tests (the
# Compose screens under Robolectric, and the end-to-end tests against a real meshd, skipped when Go isn't found),
# lint, and a debug APK. No emulator is needed.
#
#   android/scripts/check.sh
#   SKIP_E2E=1 android/scripts/check.sh   # without the meshd end-to-end tests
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
gate_record_begin android "${SKIP_E2E:+partial}" # the done marker and, after a full pass, the record (scripts/gate-record.sh)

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
step "unit tests, lint, debug APK"
./gradlew --no-daemon testDebugUnitTest lintDebug assembleDebug
ls -l app/build/outputs/apk/debug/app-debug.apk

# The release-type APK must at least build (R8 complains about a missing class here, not on the phone); it has not run on a device.
step "release-type APK (R8, debug-signed)"
./gradlew --no-daemon assembleRelease
ls -l app/build/outputs/apk/release/app-release.apk

gate_record_complete # every check passed: only now may the done marker and the record say so
echo
echo "android/check.sh: all passed"
