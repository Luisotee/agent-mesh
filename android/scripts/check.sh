#!/usr/bin/env bash
# The check for android/ (CI runs this same script, .github/workflows/ci.yml): generated code up to date and the Kotlin of the app compiles
# (debug). It runs no test, no Android lint and builds no APK: the JVM suites are deprecated (android/CLAUDE.md, "The old
# suites"), and the test sources are not compiled. No emulator is needed.
#
#   android/scripts/check.sh                    # generated code current, compileDebugKotlin
#   GATES_SCOPE=full android/scripts/check.sh   # even when the change cannot break the android part (scripts/gate-scope.sh)
#
# Toolchains come from scripts/setup.sh (the SDK, a JDK and Gradle under ~/.local/opt); nothing is global.
set -euo pipefail
cd "$(dirname "$0")/.."
repo=$(cd .. && pwd)

source "$repo/scripts/gate-scope.sh"
gate_skip_unless_needed android # a change that cannot break this part ends here, at once
source scripts/env.sh
[ -d "$ANDROID_HOME/platforms" ] && command -v javac >/dev/null || { echo "run android/scripts/setup.sh first" >&2; exit 1; }

source "$repo/scripts/gate-record.sh"
gate_record_begin android # the done marker and, after a pass, the record (scripts/gate-record.sh)

step() { printf '\n== %s\n' "$*"; }

step "generated code is current"
scripts/gen.sh
# Regenerating must change nothing against what is staged or committed, and add no file.
if ! git -C "$repo" diff --quiet -- android/app/src/gen || [ -n "$(git -C "$repo" ls-files --others --exclude-standard -- android/app/src/gen)" ]; then
  git -C "$repo" status --short -- android/app/src/gen
  echo "android/app/src/gen is stale: commit the output of android/scripts/gen.sh" >&2
  exit 1
fi

step "compile (debug Kotlin, no test sources)"
# Compile inside this check's own Gradle process: the Kotlin compile daemon is shared by every build on a machine, and
# checks running at once filled its heap until they hung. This way each check is bounded by gradle.properties' heap alone.
./gradlew --no-daemon -Pkotlin.compiler.execution.strategy=in-process -PnoCommit compileDebugKotlin

step "release notes are current"
"$repo/scripts/notes.py" --check

step "texts are marked for translation"
"$repo/scripts/lang.py" check android

step "shellcheck"
"$repo/scripts/lint-shell.sh" android

gate_record_complete # every check passed: only now may the done marker and the record say so
echo
echo "android/check.sh: all passed"
