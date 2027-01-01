#!/usr/bin/env bash
# The check for proto/ and daemon/ (CI runs this same script, .github/workflows/ci.yml): lint, format, generated code
# current, and compile of the product code, in about a minute. It runs no test: the Go suites are deprecated
# (daemon/CLAUDE.md, "The old suites").
#
#   daemon/scripts/check.sh            # buf lint, buf breaking, generated code current, migration numbers, gofmt, go build (linux, windows, darwin, js/wasm mesh-web),
#                                      # go vet (no test files), golangci-lint, govulncheck, shellcheck, actionlint, gitleaks
#   daemon/scripts/check.sh lint|build # one half, as CI's two parallel jobs run them: a half is never recorded as a pass
#   GATES_SCOPE=full daemon/scripts/check.sh   # even when the change cannot break the daemon part (scripts/gate-scope.sh)
#
# Toolchains are looked for on PATH, then in the user-local spots docs name: ~/.local/go and ~/.local/opt/buf. The last five
# steps need golangci-lint, govulncheck, shellcheck, actionlint and gitleaks (docs/install.md, "Lint and scan tools"): a
# developer without one skips that step with a notice, and CI (CI set) fails when one is missing (scripts/tools.sh).
set -euo pipefail

group=${1:-}
case $group in '' | lint | build) ;; *) echo "usage: check.sh [lint|build]" >&2; exit 2 ;; esac
runs() { [ -z "$group" ] || [ "$group" = "$1" ]; }

daemon_dir=$(cd "$(dirname "$0")/.." && pwd)
repo=$(cd "$daemon_dir/.." && pwd)
export PATH="$PATH:$HOME/.local/go/bin:$HOME/.local/opt/buf/bin"
export CGO_ENABLED=0 # the SQLite driver is pure Go: no C compiler
for name in $(compgen -e | grep '^AGENT_MESH_' || true); do unset "$name"; done

step() { printf '\n== %s\n' "$*"; }

source "$repo/scripts/gate-scope.sh"
source "$repo/scripts/tools.sh"
gate_skip_unless_needed daemon # a change that cannot break this part ends here, at once

# Scratch dirs of the gate's own, removed when it ends (also on a TERM or an INT: bash runs the EXIT trap for those):
# TMPDIR and GOTMPDIR on disk under the caller's TMPDIR (else /var/tmp), not on the shared /tmp tmpfs, and a short one
# in /tmp for unix socket paths (shortdir follows MESH_TEST_SHORT_TMP). A killed gate leaves nothing behind.
scratch=$(mktemp -d "${TMPDIR:-/var/tmp}/mesh-check-daemon.XXXXXX")
short=$(mktemp -d /tmp/mesh-check-short.XXXXXX)
export TMPDIR="$scratch/tmp" GOTMPDIR="$scratch/gotmp" TEMP="$scratch/tmp" TMP="$scratch/tmp" CLAUDE_CODE_TMPDIR="$scratch/claude" MESH_TEST_SHORT_TMP="$short"
mkdir -p "$TMPDIR" "$GOTMPDIR" "$CLAUDE_CODE_TMPDIR"
trap 'rm -rf "$scratch" "$short"' EXIT

source "$repo/scripts/gate-record.sh"
gate_record_begin daemon ${group:+partial} # the done marker and, after a pass, the record (scripts/gate-record.sh)

if runs lint; then

step "buf lint"
(cd "$repo/proto" && buf lint)

step "buf breaking"
base=$(git -C "$repo" rev-parse --verify -q origin/main || git -C "$repo" rev-parse --verify -q main || true)
# Against the merge base, not main's tip: a branch behind main (or a PR run whose merge ref lags main) must not see what main
# added since as a deletion.
[ -n "$base" ] && base=$(git -C "$repo" merge-base HEAD "$base" || echo "$base")
if [ -n "$base" ] && [ -n "$(git -C "$repo" ls-tree -d "$base" proto)" ]; then
  gitdir=$(cd "$repo" && cd "$(git rev-parse --git-common-dir)" && pwd)
  (cd "$repo/proto" && buf breaking --against "$gitdir#ref=$base,subdir=proto")
else
  echo "skipped: main has no proto/ yet"
fi

step "generated code is current"
(cd "$daemon_dir" && go tool protoc-gen-go --version >/dev/null && go tool protoc-gen-connect-go --version >/dev/null)
(cd "$repo/proto" && buf generate)
if [ -n "$(git -C "$repo" status --porcelain -- daemon/gen)" ]; then
  git -C "$repo" status --short -- daemon/gen
  echo "daemon/gen is stale: commit the output of 'cd proto && buf generate'" >&2
  exit 1
fi
# The daemon verifies releases against its embedded copy of the release key: a stale copy refuses every real release.
if ! cmp -s "$repo/release/minisign.pub" "$daemon_dir/internal/update/minisign.pub"; then
  echo "daemon/internal/update/minisign.pub differs from release/minisign.pub: cp release/minisign.pub daemon/internal/update/minisign.pub" >&2
  exit 1
fi

step "maintainers' chains signature"
if command -v minisign >/dev/null 2>&1; then
  minisign -V -p "$repo/release/minisign.pub" -m "$daemon_dir/internal/settings/defaults/chains.json" -x "$daemon_dir/internal/settings/defaults/chains.json.minisig"
elif [ -x "$HOME/.local/bin/minisign" ]; then
  "$HOME/.local/bin/minisign" -V -p "$repo/release/minisign.pub" -m "$daemon_dir/internal/settings/defaults/chains.json" -x "$daemon_dir/internal/settings/defaults/chains.json.minisig"
else
  echo "skipped: minisign not installed (scripts/sign-defaults.sh / release signing needs it)"
fi

step "migration numbers"
# Two branches that each add the next migration collide on the number (meshd then refuses to start): every file is
# NNNN_name.sql, the numbers are unique and run from 0001 without a gap.
migrations=$(cd "$daemon_dir/internal/store/migrations" && ls)
n=0
for f in $migrations; do
  case $f in [0-9][0-9][0-9][0-9]_*.sql) ;; *) echo "migrations: $f is not named NNNN_name.sql" >&2; exit 1 ;; esac
  num=$((10#${f%%_*}))
  n=$((n + 1))
  if [ "$num" -ne "$n" ]; then
    echo "migrations: expected number $(printf %04d "$n") but found $f (a duplicate number or a gap: renumber the newer migration)" >&2
    exit 1
  fi
done

step "gofmt"
unformatted=$(cd "$daemon_dir" && gofmt -l cmd internal e2e)
if [ -n "$unformatted" ]; then
  echo "$unformatted"
  echo "not gofmt'd: run 'gofmt -w' on these" >&2
  exit 1
fi

fi

if runs build; then
step "go build"
(cd "$daemon_dir" && go build ./...)

step "embedded maintainers' chains validate (meshd --check-defaults)"
(cd "$daemon_dir" && go build -o "$scratch/meshd-check" ./cmd/meshd && "$scratch/meshd-check" --check-defaults)

step "go build (windows)"
# The daemon runs natively on Windows too: keep it compiling there (product code only: go build compiles no test file).
(cd "$daemon_dir" && GOOS=windows GOARCH=amd64 go build ./...)

# macOS: the daemon builds there too (the per-OS files, internal/proc and the like), so a Linux-only call can't slip in.
step "go build (darwin)"
(cd "$daemon_dir" && GOOS=darwin GOARCH=arm64 go build ./...)

# The hosted web client's relay client (cmd/mesh-web) is Go for js/wasm: built and vetted for that target, with what it
# imports (internal/webdial, pairing, tlsutil/pin, relay/wire), so a package it needs can't pick up a non-browser import.
step "go build and vet (js/wasm: cmd/mesh-web)"
(cd "$daemon_dir" && GOOS=js GOARCH=wasm go build -o /dev/null ./cmd/mesh-web && GOOS=js GOARCH=wasm go vet ./cmd/mesh-web ./internal/webdial)

fi

if runs lint; then
# Test files are not compiled (the old tests are left as they are, not kept compiling): vet the product code only,
# through an overlay that blanks every _test.go to its package clause (Go 1.27's -tests flag is now the tests
# analyzer, so -tests=false no longer skips them).
step "go vet (no test files)"
overlay_dir=$(mktemp -d "$scratch/vet-overlay.XXXXXX")
overlay_json="$overlay_dir/overlay.json"
{
  echo "{"
  echo '  "Replace": {'
  first=1
  while IFS= read -r f; do
    abs="$daemon_dir/$f"
    pkg=$(awk '/^package /{print $2; exit}' "$abs")
    [ -n "$pkg" ] || pkg="main"
    stub="$overlay_dir/$(echo "$f" | tr '/.' '__')"
    printf 'package %s\n' "$pkg" >"$stub"
    if [ "$first" -eq 1 ]; then first=0; else echo ","; fi
    printf '    "%s": "%s"' "$abs" "$stub"
  done < <(cd "$daemon_dir" && find cmd internal e2e -name '*_test.go')
  echo ""
  echo "  }"
  echo "}"
} >"$overlay_json"
(cd "$daemon_dir" && go vet -overlay="$overlay_json" ./...)

step "golangci-lint (standard set + gosec: daemon/.golangci.yml)"
if need_tool golangci-lint "Go lint"; then (cd "$daemon_dir" && golangci-lint run ./...); fi

step "govulncheck (vulnerabilities in the code paths the daemon calls)"
if need_tool govulncheck "Go vulnerabilities"; then (cd "$daemon_dir" && govulncheck ./...); fi

step "texts are marked for translation"
"$daemon_dir/../scripts/lang.py" check daemon

step "shellcheck"
"$repo/scripts/lint-shell.sh" daemon

step "actionlint"
if need_tool actionlint "workflow lint"; then (cd "$repo" && actionlint); fi

step "gitleaks (this branch's commits)"
# ci.yml sets this: security.yml scans the same commits there. Anywhere else the scan runs.
if [ -n "${GATE_SECRETS_ELSEWHERE:-}" ]; then echo "skipped: scanned by another job (GATE_SECRETS_ELSEWHERE)"; else "$repo/scripts/scan-secrets.sh"; fi
fi

gate_record_complete # every check passed: only now may the done marker and the record say so
echo
echo "check.sh: all passed"
