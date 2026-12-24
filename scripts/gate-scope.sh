#!/usr/bin/env bash
# Which parts a change touches, decided by paths and never by the worker: a check runs only for the parts its diff can
# break. The worker may widen (`GATES_SCOPE=full`, `--full`), never narrow.
#
#   scripts/gate-scope.sh files [--base <rev>]        # the changed paths: committed, uncommitted and untracked, against
#                                                     # the merge-base with origin/main (else main)
#   scripts/gate-scope.sh parts [--base <rev>]        # the parts (daemon, web, android, app) the change needs, one a line
#   scripts/gate-scope.sh needs <part> [--base <rev>] # exit 0 when the part's check is needed, 1 when not
#   --full (or GATES_SCOPE=full) answers "everything": every part
#
# Sourced by the check scripts: `gate_changed_files [<base>]`, `gate_part_needed <part>` and `gate_skip_unless_needed <part>`,
# which a check script calls first: a part the change cannot break ends at once (exit 0) with a done marker that says it was
# skipped and records no pass (scripts/gate-record.sh): a skip is never a pass and never a block.
#
# The table of parts is gate_touches (scripts/gate-record.sh): web/, android/ and app/ own theirs; all read proto/,
# shared/ and scripts/; the daemon part is everything else. A change with no paths at all (a branch with nothing against main, a
# run on main) is not narrowed: everything runs.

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
  # Not through a pipe: gate_touches stops at its first match, and pipefail would read the broken pipe as "not needed".
  gate_touches "$part" <<<"$changed"
}

# gate_skip_unless_needed PART: for a check script, first thing.
gate_skip_unless_needed() {
  local part=$1
  gate_part_needed "$part" && return 0
  echo "check.sh: the $part gate is not needed: nothing this change touches can break it (GATES_SCOPE=full runs it anyway)"
  gate_record_skip "$part" "$(gate_scope_repo)"
  exit 0
}

if [ "${BASH_SOURCE[0]}" = "$0" ]; then
  set -euo pipefail
  cmd=${1:-}
  [ $# -eq 0 ] || shift
  part=
  if [ "$cmd" = needs ]; then part=${1:?part: daemon, web, android or app}; shift; fi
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
    parts) for p in daemon web android app; do ! gate_part_needed "$p" "$base" || echo "$p"; done ;;
    needs) gate_part_needed "$part" "$base" ;;
    *) echo "usage: gate-scope.sh files|parts [--base <rev>] [--full] | needs <part> [--base <rev>] [--full]" >&2; exit 2 ;;
  esac
fi
