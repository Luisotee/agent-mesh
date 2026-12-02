#!/usr/bin/env bash
# The CI equivalent for proto/ and daemon/ (the repo runs no hosted CI): buf lint, buf breaking against main,
# generated code up to date, gofmt, go vet, go test -race, and the Python suite from the repo root.
#
#   daemon/scripts/check.sh            # everything
#   SKIP_PYTEST=1 daemon/scripts/check.sh
#
# Toolchains are looked for on PATH, then in the user-local spots docs name: ~/.local/go, ~/.local/opt/buf,
# and ~/.local/opt/zigcc/cc as the C compiler the race detector needs when the machine has none. Its scratch dirs are
# removed when it ends, however it ends (not by a SIGKILL).
set -euo pipefail

daemon_dir=$(cd "$(dirname "$0")/.." && pwd)
repo=$(cd "$daemon_dir/.." && pwd)
export PATH="$PATH:$HOME/.local/go/bin:$HOME/.local/opt/buf/bin"
if [ -z "${CC:-}" ] && ! command -v cc >/dev/null 2>&1 && [ -x "$HOME/.local/opt/zigcc/cc" ]; then
  export CC="$HOME/.local/opt/zigcc/cc"
fi
export CGO_ENABLED=1
# A change that cannot break this part ends here: the gate is skipped, its done marker says so, no pass is recorded
# (scripts/gate-scope.sh; GATES_SCOPE=full runs it anyway).
source "$repo/scripts/gate-scope.sh"
gate_skip_unless_needed daemon
# An agent of the daemon runs this with its own identity in the environment (AGENT_MESH_TOKEN, AGENT_MESH_STATE, …):
# the tests start daemons of their own, which would refuse that token ("unknown or revoked token").
# The gate queue's helper is sourced first: it keeps the identity to tell the worker's parent about a wait for a slot.
source "$repo/scripts/gate-slot.sh"
for name in $(compgen -e | grep '^AGENT_MESH_' || true); do unset "$name"; done

# The tests and the Go toolchain write scratch dirs (state dirs, built binaries, go-build trees). They go into dirs of
# this run, removed when it ends, also when it is killed (TERM, INT) or a test run times out: /tmp is a tmpfs, and a
# gate that leaves its dirs there fills it for every other one. TMPDIR keeps the user's own value as the parent (a long
# one is the test of the suite; unset, /var/tmp); the short dir is for unix sockets (shortdir), which cannot take a long path.
# The big scratch (go-build trees, built test binaries) goes on disk, not on the /tmp tmpfs that every gate on the host
# shares: $TMPDIR when set, else /var/tmp, else /tmp.
scratch_base=${TMPDIR:-/var/tmp}
[ -d "$scratch_base" ] && [ -w "$scratch_base" ] || scratch_base=/tmp
scratch=$(mktemp -d "$scratch_base/ck.XXXXXX")
short=$(mktemp -d /tmp/cs.XXXXXX 2>/dev/null || echo "$scratch")
export TMPDIR="$scratch" GOTMPDIR="$scratch" MESH_TEST_SHORT_TMP="$short"
# Every step but the quick gofmt runs as a job of their own session, waited for: a TERM or INT to this script (a `pkill`, a Ctrl-C)
# then stops at once instead of when `go test` ends, and takes the job's whole process group with it before the scratch
# dirs go. What the tests started in a session of their own (a terminal host, `--max-lifetime` 3 minutes) is not in
# that group: it ends by its own lifetime.
child=
cleanup() {
  if [ -n "$child" ]; then
    kill -TERM -- "-$child" 2>/dev/null || true
    sleep 1
    kill -KILL -- "-$child" 2>/dev/null || true
  fi
  rm -rf "$scratch" "$short"
}
trap cleanup EXIT
trap 'exit 143' TERM
trap 'exit 130' INT
# The gate's result for whoever waits on it or may reuse it (scripts/gate-record.sh): a done marker, and a record of a full pass.
source "$repo/scripts/gate-record.sh"
gate_record_begin daemon "${SKIP_PYTEST:+partial}"
# A background job of a non-interactive bash starts with SIGINT and SIGQUIT ignored, and the tests below would inherit
# that: they get the default back (where this env can).
if env --default-signal=INT,QUIT true 2>/dev/null; then defsig=(env --default-signal=INT,QUIT); else defsig=(); fi
run() {
  setsid "${defsig[@]}" "$@" &
  child=$!
  local rc=0
  wait "$child" || rc=$?
  child=
  return $rc
}
# runin DIR CMD ARGS: run in DIR.
runin() {
  local dir=$1
  shift
  run bash -c 'cd "$1" && shift && exec "$@"' _ "$dir" "$@"
}

step() { printf '\n== %s\n' "$*"; }

# Go's build cache has no size cap: Go drops only entries no build used for five days, and the race builds of a day of
# parallel gates filled it to 275 GB on 2026-11-27. Past GOCACHE_MAX_GB (default 30; 0 turns the trim off), drop the
# entries no build used for two hours. Go refreshes an entry's mtime when a build reads it and the mtime is over an hour
# old, so what a gate running beside this one reads is kept; an output it only stats (a dependency of a cached link or
# test result) may go, which costs that gate a rebuild of it, not an error, as Go's own trim does.
trim_gocache() {
  local max=${GOCACHE_MAX_GB:-30} dir kb
  case $max in
    *[!0-9]* | '') echo "GOCACHE_MAX_GB=$max is not a whole number of GB: the Go build cache is not trimmed" >&2; return 0 ;;
  esac
  max=$((10#$max)) # 08 is eight, not a bad octal number
  [ "$max" -gt 0 ] || return 0
  dir=$(go env GOCACHE 2>/dev/null) || return 0
  [ -n "$dir" ] && [ -d "$dir" ] || return 0
  kb=$(du -sk "$dir" 2>/dev/null | cut -f1) || return 0
  [ "${kb:-0}" -gt $((max * 1024 * 1024)) ] || return 0
  step "go build cache: $(du -sh "$dir" 2>/dev/null | cut -f1) is over ${max} GB, dropping what no build used for two hours"
  find "$dir" -type f -mmin +120 -delete 2>/dev/null || true
  echo "now $(du -sh "$dir" 2>/dev/null | cut -f1)"
}
trim_gocache

step "buf lint"
runin "$repo/proto" buf lint

step "buf breaking"
base=$(git -C "$repo" rev-parse --verify -q origin/main || git -C "$repo" rev-parse --verify -q main || true)
if [ -n "$base" ] && [ -n "$(git -C "$repo" ls-tree -d "$base" proto)" ]; then
  gitdir=$(cd "$repo" && cd "$(git rev-parse --git-common-dir)" && pwd)
  runin "$repo/proto" buf breaking --against "$gitdir#ref=$base,subdir=proto"
else
  echo "skipped: main has no proto/ yet"
fi

step "generated code is current"
runin "$daemon_dir" bash -c 'go tool protoc-gen-go --version >/dev/null && go tool protoc-gen-connect-go --version >/dev/null'
runin "$repo/proto" buf generate
if [ -n "$(git -C "$repo" status --porcelain -- daemon/gen)" ]; then
  git -C "$repo" status --short -- daemon/gen
  echo "daemon/gen is stale: commit the output of 'cd proto && buf generate'" >&2
  exit 1
fi

step "gofmt"
unformatted=$(cd "$daemon_dir" && gofmt -l cmd internal e2e)
if [ -n "$unformatted" ]; then
  echo "$unformatted"
  echo "not gofmt'd: run 'gofmt -w' on these" >&2
  exit 1
fi

# The heavy part (vet, the race build and test run, pytest) waits for room in the host-wide gate queue (scripts/gate-slot.sh,
# sourced at the top): the cheap steps above never do, so a gate that fails on them fails at once.
gate_slot daemon

# What the change can break, from its paths (scripts/gate-scope.sh): the changed Go packages and what imports them (everything
# for go.mod, go.sum or generated code), the Python suite unless only Go files changed. The worker never narrows this
# further; GATES_SCOPE=full runs all. A pass over a selection is recorded as scoped (scripts/gate-record.sh).
pkgs=$(gate_go_packages)
case $pkgs in
  ./...) selection= ;;
  '') selection="no Go package" ;;
  *) selection="Go packages: $(printf '%s\n' "$pkgs" | sed 's#^github.com/Luisotee/agent-mesh/daemon/##' | paste -sd' ')" ;;
esac
if [ -z "${SKIP_PYTEST:-}" ] && ! gate_pytest_needed; then
  skip_pytest=1
  selection="${selection:+$selection; }no pytest"
fi
[ -z "$selection" ] || echo "check.sh: scoped to what the change can break: $selection"
export GATE_SCOPE_SELECTION=$selection

if [ -n "$pkgs" ]; then
step "go vet"
runin "$daemon_dir" go vet $pkgs
fi

if [ -n "$pkgs" ]; then
step "go test -race"
# The daemon package alone runs about 4 minutes under -race on 3 cores (its tests run in parallel; more on a loaded host):
# past go test's default 10-minute timeout, hence -timeout. The race detector's pointer checks (checkptr) are off for
# modernc.org/..., the SQLite driver transpiled from C, which this code does not own and which spent a fifth of the CPU on
# them; the code of this repo is still checked, and the race detector itself runs everywhere.
# -parallel 8, not the default (GOMAXPROCS, 3 here): the daemon's tests spend most of their time waiting for a process, a
# poll or a timer, so three at a time left the cores idle between them. Measured on this host at load 10-15 (the other
# gates): 3m20 twice at 8, 4m33 at 3 at load 5, 5m08 at 6 and 7m09 at 16 (both with a flaky test timing out at that load:
# past 8 the tests only crowd each other). GO_TEST_PARALLEL overrides it.
run go -C "$daemon_dir" test -race -gcflags='modernc.org/...=-d=checkptr=0' -count=1 -timeout 20m -parallel "${GO_TEST_PARALLEL:-8}" $pkgs
fi

if [ -z "${SKIP_PYTEST:-}" ] && [ -z "${skip_pytest:-}" ]; then
  step "python suite"
  run bash -c 'cd "$1" && exec uvx pytest -q tests' _ "$repo"
fi

gate_record_complete # every check passed: only now may the done marker and the record say so
echo
echo "check.sh: all passed"
