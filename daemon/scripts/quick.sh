#!/usr/bin/env bash
# The quick check for daemon/: what a worker runs while it works, about a minute, before the full gate (check.sh).
# gofmt, go vet and go test (no -race, Go's test cache on) of the packages this branch changed against origin/main
# (committed, uncommitted and new files) and the packages that import them. A change to go.mod, go.sum or the
# generated code (gen/) checks every package. The full gate stays the one that runs -race, once per PR head.
#
#   daemon/scripts/quick.sh                       # the changed packages and their dependents
#   daemon/scripts/quick.sh -run TestName         # the same packages, only the tests matching (go test flags pass through)
#   QUICK_ALL=1 daemon/scripts/quick.sh           # every package, internal/daemon whole
#   QUICK_FULL=1 daemon/scripts/quick.sh          # the chosen packages, internal/daemon whole
#   QUICK_BASE=<rev> daemon/scripts/quick.sh      # compare with another revision than origin/main (or main)
#
# Not queued (scripts/gate-slot.sh): it runs no race build and is short. It takes no part in what check.sh records.
set -euo pipefail

daemon_dir=$(cd "$(dirname "$0")/.." && pwd)
repo=$(cd "$daemon_dir/.." && pwd)
export PATH="$PATH:$HOME/.local/go/bin"
export CGO_ENABLED=0 # no -race here, and the SQLite driver is pure Go: no C compiler needed
# An agent's identity in the environment makes the tests' daemons refuse their own tokens (see check.sh).
for name in $(compgen -e | grep '^AGENT_MESH_' || true); do unset "$name"; done
cd "$daemon_dir"

# The package selection is the gate's (scripts/gate-scope.sh): the changed packages and their importers, everything for go.mod,
# go.sum or gen/.
source "$repo/scripts/gate-scope.sh"
base=${QUICK_BASE:-$(gate_scope_base)}
module=$(go list -m)

# Everything the branch changed under daemon/, relative to it.
changed=$(gate_changed_files "$base" | sed -n 's#^daemon/##p')

pkgs=()
if [ -n "${QUICK_ALL:-}" ]; then
  pkgs=(./...)
else
  if [ -z "$(gate_changed_files "$base")" ]; then
    echo "quick.sh: nothing changed against ${base:-nothing}: nothing to check"
    exit 0
  fi
  mapfile -t pkgs < <(gate_go_packages "$base")
  if [ ${#pkgs[@]} -eq 0 ]; then
    echo "quick.sh: no Go package changed against ${base:-nothing}: nothing to check"
    exit 0
  fi
fi
[ ${#pkgs[@]} -gt 0 ] || { echo "quick.sh: nothing to check"; exit 0; }

echo "quick.sh: ${#pkgs[@]} package(s): ${pkgs[*]}" | cut -c1-300
unformatted=$(gofmt -l cmd internal e2e)
if [ -n "$unformatted" ]; then
  echo "$unformatted"
  echo "not gofmt'd: run 'gofmt -w' on these" >&2
  exit 1
fi
go vet "${pkgs[@]}"

# internal/daemon alone takes about 3 minutes without -race (1000 tests that each start a daemon), so the quick check
# narrows it: when files of it changed, only the tests in the test files that carry those files' names (foo.go: foo_test.go,
# foo_internal_test.go, foo_*_test.go) and in changed test files; when it is only a dependent of a changed package, it is
# left to the full gate. QUICK_FULL=1 runs it whole.
big=$module/internal/daemon
rest=()
run_big=
for p in "${pkgs[@]}"; do
  if [ "$p" = "$big" ] && [ -z "${QUICK_FULL:-}" ] && [ -z "${QUICK_ALL:-}" ]; then run_big=1; else rest+=("$p"); fi
done
failed=0
if [ ${#rest[@]} -gt 0 ]; then go test -parallel "${GO_TEST_PARALLEL:-8}" "${rest[@]}" "$@" || failed=1; fi
if [ -n "$run_big" ]; then
  names=$({
    { printf '%s\n' "$changed" | grep -E '^internal/daemon/[^/]+\.go$' || true; } | while read -r f; do
      b=$(basename "$f" .go); b=${b%_test}; b=${b%_internal}
      ls internal/daemon/"$b"_test.go internal/daemon/"$b"_*test.go 2>/dev/null || true
    done
  } | sort -u | { xargs -r grep -h -o -E '^func Test[A-Za-z0-9_]+' || true; } | sed 's/^func //' | sort -u | paste -sd'|')
  if [ -n "$names" ]; then
    go test -parallel "${GO_TEST_PARALLEL:-8}" "$big" -run "^($names)\$" "$@" || failed=1
  else
    echo "quick.sh: internal/daemon: no test file carries the changed files' names (or none changed): left to check.sh; QUICK_FULL=1 runs it whole"
  fi
fi
[ "$failed" = 0 ] || exit 1
echo "quick.sh: passed"
