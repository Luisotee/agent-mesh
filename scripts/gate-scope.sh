#!/usr/bin/env bash
# Which gates and which Go packages a change needs, decided by paths and never by the worker: a PR runs the full gate of
# a part once, on its final head, and only for the parts and packages its diff can break. The worker may widen
# (`GATES_SCOPE=full`, `--full`), never narrow. The settings `gates.scope` (relevant | full) and `gates.when` reach an
# agent as $GATES_SCOPE and $AGENT_MESH_GATES_WHEN.
#
#   scripts/gate-scope.sh files [--base <rev>]        # the changed paths: committed, uncommitted and untracked, against
#                                                     # the merge-base with origin/main (else main)
#   scripts/gate-scope.sh parts [--base <rev>]        # the parts (daemon, desktop, android) the change needs, one a line
#   scripts/gate-scope.sh needs <part> [--base <rev>] # exit 0 when the part's gate is needed, 1 when not
#   scripts/gate-scope.sh go-packages [--base <rev>]  # the Go packages (import paths) the change can break: the changed
#                                                     # ones and what imports them; `./...` for everything
#   scripts/gate-scope.sh pytest [--base <rev>]       # exit 0 when the Python suite is needed
#   --full (or GATES_SCOPE=full) answers "everything": every part, `./...`
#
# Sourced by the check scripts: `gate_changed_files [<base>]` (the paths), `gate_part_needed <part>`, `gate_go_packages`
# `gate_pytest_needed` and `gate_skip_unless_needed <part>`, which a check script calls first: a gate for a part the change cannot break ends
# at once (exit 0) with a done marker that says it was skipped and records no pass (scripts/gate-record.sh): a skip is
# never a pass and never a block.
#
# The table of parts is gate_touches (scripts/gate-record.sh), the one the record's reuse rule reads too: desktop/ and
# android/ own theirs; both read proto/, shared/ and scripts/; the daemon part is everything else, and it also runs the
# repo's Python suite. A change with no paths at all (a branch with nothing against main, a run on main) is not narrowed:
# everything runs.
#
# Go packages: a changed file belongs to the nearest folder at or above it that holds Go files (a fixture, a testdata
# file or an embedded file belongs to the package that uses it); a change to go.mod, go.sum or gen/ is every package. The
# files under daemon/share/ (the protocol, the skills, plugin.json) belong to no Go folder but are read by Go code and its
# tests: they select every package whose Go files name the share folder.

_GATE_SCOPE_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=gate-record.sh
source "$_GATE_SCOPE_DIR/gate-record.sh"

gate_scope_repo() { cd "$_GATE_SCOPE_DIR/.." && pwd; }

# gate_scope_base [<rev>]: the revision the change is measured against: the argument, else origin/main, else main.
gate_scope_base() {
  local repo
  repo=$(gate_scope_repo)
  if [ -n "${1:-}" ]; then echo "$1"; else gate_base_ref "$repo"; fi
}

# gate_changed_files [<base>]: the paths (relative to the repo root) that differ from the merge-base of HEAD and <base>:
# committed, uncommitted and untracked ones. Nothing when there is no base to compare with.
gate_changed_files() {
  local repo base mb
  repo=$(gate_scope_repo)
  base=$(gate_scope_base "${1:-}")
  [ -n "$base" ] || return 0
  mb=$(git -C "$repo" merge-base HEAD "$base" 2>/dev/null) || return 0
  {
    git -C "$repo" diff --name-only "$mb" 2>/dev/null || true
    git -C "$repo" ls-files --others --exclude-standard 2>/dev/null || true
  } | sort -u
}

gate_scope_full() { [ "${GATES_SCOPE:-relevant}" = full ]; }

# gate_part_needed PART [<base>]: exit 0 when the part's gate must run for this change.
gate_part_needed() {
  local part=$1 changed
  gate_scope_full && return 0
  changed=$(gate_changed_files "${2:-}")
  [ -n "$changed" ] || return 0
  printf '%s\n' "$changed" | gate_touches "$part"
}

# gate_skip_unless_needed PART: for a check script, first thing.
gate_skip_unless_needed() {
  local part=$1
  gate_part_needed "$part" && return 0
  echo "check.sh: the $part gate is not needed: nothing this change touches can break it (GATES_SCOPE=full runs it anyway)"
  gate_record_skip "$part" "$(gate_scope_repo)"
  exit 0
}

# gate_pytest_needed [<base>]: the Python suite (install.sh, the plugins, the rules files, the docs, the scripts, the guard hook)
# reads everything but the Go code (but for the two Go files named below), so a change that is only Go files under daemon/
# cannot break it.
gate_pytest_needed() {
  local changed
  gate_scope_full && return 0
  changed=$(gate_changed_files "${1:-}")
  [ -n "$changed" ] || return 0
  # The Go files the Python suite itself reads (tests/test_docs.py, tests/test_install.py) count as non-Go here.
  printf '%s\n' "$changed" | grep -Evq '^daemon/((.*\.go|go\.mod|go\.sum)$)' && return 0
  printf '%s\n' "$changed" | grep -Eq '^daemon/internal/(settings/schema|tailnet/tailnet)\.go$'
}

# gate_go_packages [<base>]: see the header. Nothing when no Go package is affected.
gate_go_packages() {
  local repo daemon changed files dirs module d f
  repo=$(gate_scope_repo)
  daemon=$repo/daemon
  export PATH="$PATH:$HOME/.local/go/bin"
  if gate_scope_full; then echo "./..."; return 0; fi
  changed=$(gate_changed_files "${1:-}")
  [ -n "$changed" ] || { echo "./..."; return 0; }
  files=$(printf '%s\n' "$changed" | sed -n 's#^daemon/##p')
  [ -n "$files" ] || return 0
  if printf '%s\n' "$files" | grep -Eq '^(go\.mod|go\.sum|gen/)'; then echo "./..."; return 0; fi
  dirs=$(printf '%s\n' "$files" | while read -r f; do
    [ -n "$f" ] || continue
    d=$(dirname "$f")
    while [ "$d" != "." ] && ! ls "$daemon/$d"/*.go >/dev/null 2>&1; do d=$(dirname "$d"); done
    if [ "$d" != "." ]; then
      echo "$d"
    elif [ "${f#share/}" != "$f" ]; then
      # Read or embedded by Go code outside its folder: every package that names the share folder.
      (cd "$daemon" && grep -rlE --include='*.go' '"share"|/share/|share/protocol|share/skills' . 2>/dev/null | sed 's#^\./##; s#/[^/]*$##' | sort -u)
    fi
  done | sort -u)
  [ -n "$dirs" ] || return 0
  module=$(cd "$daemon" && go list -m)
  # The changed packages plus every package that depends on one of them: through its imports (Deps, already transitive) or
  # through the packages its tests import (direct only, so the closure is taken until nothing is added). daemon/e2e holds
  # only a test, which builds the binaries and fakes below with `go build`: it depends on all they depend on.
  (cd "$daemon" && go list -f '{{.ImportPath}} {{join .Deps " "}} @ {{join .TestImports " "}} {{join .XTestImports " "}}' ./... | awk -v mod="$module" -v dirs="$dirs" '
    BEGIN { n = split(dirs, a, "\n"); for (i = 1; i <= n; i++) if (a[i] != "") sel[mod "/" a[i]] = 1
            nb = split("cmd/meshd cmd/mesh-term cmd/mesh cmd/mesh-relay internal/testutil/fakeclaude internal/testutil/fakeagy", b, " ") }
    { pkg[NR] = $1; line[NR] = $0; row[$1] = NR; dep[$1] = $0 }
    END {
      e2e = mod "/e2e"
      if (e2e in row) for (k = 1; k <= nb; k++) { p = mod "/" b[k]; if (p in dep) line[row[e2e]] = line[row[e2e]] " " p " " dep[p] }
      do {
        added = 0
        for (r = 1; r <= NR; r++) {
          if (pkg[r] in sel) continue
          m = split(line[r], f, /[ ]+/)
          for (i = 2; i <= m; i++) if (f[i] in sel) { sel[pkg[r]] = 1; added = 1; break }
        }
      } while (added)
      for (r = 1; r <= NR; r++) if (pkg[r] in sel) print pkg[r]
    }')
}

if [ "${BASH_SOURCE[0]}" = "$0" ]; then
  set -euo pipefail
  cmd=${1:-}
  [ $# -eq 0 ] || shift
  part=
  if [ "$cmd" = needs ]; then part=${1:?part: daemon, desktop or android}; shift; fi
  base=
  while [ $# -gt 0 ]; do
    case $1 in
      --base) base=${2:?--base needs a revision}; shift 2 ;;
      --full) GATES_SCOPE=full; shift ;;
      *) echo "gate-scope.sh: unknown argument $1" >&2; exit 2 ;;
    esac
  done
  case $cmd in
    files) gate_changed_files "$base" ;;
    parts) for p in daemon desktop android; do ! gate_part_needed "$p" "$base" || echo "$p"; done ;;
    needs) gate_part_needed "$part" "$base" ;;
    go-packages) gate_go_packages "$base" ;;
    pytest) gate_pytest_needed "$base" ;;
    *) echo "usage: gate-scope.sh files|parts|go-packages|pytest [--base <rev>] [--full] | needs <part> [--base <rev>] [--full]" >&2; exit 2 ;;
  esac
fi
