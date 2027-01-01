#!/usr/bin/env bash
# What a gate (daemon/, web/, android/, app/ and site/ `scripts/check.sh`) leaves behind, so nobody runs or waits for it twice.
#
# A check script sources this file, calls `gate_record_begin <part> [partial]` once its own EXIT trap is set (it chains
# onto that trap), and `gate_record_complete` as its last step, after every check passed. When the script ends, however it
# ends short of a SIGKILL:
#   - `<git-dir>/gate-<part>.done` is written, atomically: {"part","exit","head"}. It is removed when the gate starts, so a
#     waiter waits for the file, never for a process (`pgrep -f` matches other agents' gates):
#         until [ -s "$(scripts/gate-record.sh done-file daemon)" ]; do sleep 5; done
#     A missing file once the gate's process is gone means it was killed (failed). A pass is earned: a script that ends
#     without having called `gate_record_complete` leaves a nonzero exit even when its EXIT trap saw `$?` = 0, which is
#     what bash reports after a SIGTERM or SIGHUP to the script (the trap runs, `$?` is 0, the process status is 143): a
#     gate stopped mid-run (a reaped background shell, a `kill`) must never record a pass.
#   - when it passed in full (`partial` not given: no SKIP_* part), a record is written under
#     `<git-common-dir>/mesh-gates/<part>/<key>.json`: {"part","head","base","merge_tree","exit","at"}. The key is the tree
#     `git merge-tree --write-tree <head> <base>` makes: what would land on main. A worktree's .git dir is per worktree, the
#     common dir is the repo's, so the root finds a worker's record.
#
#   scripts/gate-record.sh check <part> [<head>]   # may the gate's result be reused? exit 0 reuse, 1 run it, prints why
#   scripts/gate-record.sh done-file <part>        # the path of the done marker of this checkout
#
# `check` reuses the newest green record of the part when the merge tree of <head> (default HEAD) and the current
# origin/main (else main) equals the recorded one (the same head with main not moved, or moved without effect), or when
# every path that differs between the recorded tree and the current one lies outside the part's paths: after a review
# fix or a main that moved, only what the change can touch re-runs. The paths of a part (any change outside them cannot
# break it): web/, android/, app/ and site/ own theirs; the first three read proto/, shared/, the release notes
# (daemon/share/notes, checked by scripts/notes.py), web release/VERSION and app release/minisign.pub, all four the
# shared scripts gate_touches names (a check that comes to call another script adds it there), and
# the site also reads shared/lang/ and web/src/lang.ts, builds docs/privacy.md and checks docs/install.md (its /install.md and the landing prompt) and README.md's
# copy of the prompt; the daemon part is everything else (the repo's scripts, docs and Python tests too: kept wide so a
# change nothing else owns still gets a check), so everything but web/, android/, app/, site/ and shared/ is its. A
# record is advisory: no record, an unreadable one or a tree git no longer has means "run the gate".

gate_git_dir() { git -C "$1" rev-parse --absolute-git-dir 2>/dev/null; }
gate_common_dir() { (cd "$1" && cd "$(git rev-parse --git-common-dir 2>/dev/null)" 2>/dev/null && pwd); }
gate_base_ref() { git -C "$1" rev-parse --verify -q origin/main || git -C "$1" rev-parse --verify -q main || true; }

# gate_merge_tree REPO HEAD BASE: the tree that merging HEAD into BASE makes (a conflict still names one); empty if git can't.
gate_merge_tree() {
  local out
  out=$(git -C "$1" merge-tree --write-tree "$2" "$3" 2>/dev/null | head -1) || true
  case $out in *[!0-9a-f]* | '') return 0 ;; esac
  echo "$out"
}

gate_json_field() { sed -n "s/.*\"$2\": *\"\\{0,1\\}\\([^\",}]*\\).*/\\1/p" "$1" | head -1; }

# gate_part_paths PART: the path prefixes a change to which can break the part (an `*` is every path).
gate_touches() {
  local part=$1 path
  while read -r path; do
    [ -n "$path" ] || continue
    # The scripts the apps' and the page's checks reach; the others under scripts/ are the daemon part's alone.
    case $path in
      scripts/check.sh | scripts/gate-*.sh | scripts/tools.sh | scripts/lint-shell.sh | scripts/install-lint-tools.sh | scripts/lang.py)
        case $part in web | app | android | site) return 0 ;; esac ;;
    esac
    case $part in
      web) case $path in web/* | proto/* | shared/* | scripts/notes.py | daemon/share/notes/* | release/VERSION) return 0 ;; esac ;;
      app) case $path in app/* | proto/* | shared/* | scripts/notes.py | daemon/share/notes/* | release/minisign.pub) return 0 ;; esac ;;
      android) case $path in android/* | proto/* | shared/* | scripts/notes.py | daemon/share/notes/*) return 0 ;; esac ;;
      site) case $path in site/* | web/src/lang.ts | docs/privacy.md | docs/install.md | README.md | shared/lang/*) return 0 ;; esac ;;
      *) case $path in web/* | android/* | shared/* | app/* | site/*) ;; *) return 0 ;; esac ;;
    esac
  done
  return 1
}

# gate_record_complete: the script got to its end with every check passed; call it last. Without it no pass is recorded.
gate_record_complete() { _GATE_RECORD_COMPLETE=1; }

# gate_record_skip PART REPO: the check was not run because the change cannot break the part (scripts/gate-scope.sh): the done
# marker says so ({"exit": 0, "skipped": true}, so a waiter does not wait for a check that will never run) and no record is
# written: a skip is not a pass, and `check` answers for it from the paths.
gate_record_skip() {
  local part=$1 repo=$2 gitdir head tmp
  gitdir=$(gate_git_dir "$repo") || return 0
  [ -n "$gitdir" ] || return 0
  head=$(git -C "$repo" rev-parse HEAD 2>/dev/null || true)
  tmp="$gitdir/gate-$part.done.$$"
  printf '{"part": "%s", "exit": 0, "skipped": true, "head": "%s"}\n' "$part" "$head" >"$tmp" 2>/dev/null && mv -f "$tmp" "$gitdir/gate-$part.done" 2>/dev/null || true
}

# gate_record_end PART PARTIAL EXIT_CODE REPO
gate_record_end() {
  local part=$1 partial=$2 rc=$3 repo=$4 gitdir head base tree dir tmp
  # An exit status of 0 from a script that never reached its end is a stop, not a pass (see the header).
  if [ "$rc" = 0 ] && [ -z "${_GATE_RECORD_COMPLETE:-}" ]; then rc=1; fi
  gitdir=$(gate_git_dir "$repo") || return 0
  [ -n "$gitdir" ] || return 0
  head=$(git -C "$repo" rev-parse HEAD 2>/dev/null || true)
  tmp="$gitdir/gate-$part.done.$$"
  printf '{"part": "%s", "exit": %s, "head": "%s"}\n' "$part" "$rc" "$head" >"$tmp" 2>/dev/null && mv -f "$tmp" "$gitdir/gate-$part.done" 2>/dev/null || true
  [ "$rc" = 0 ] && [ -z "$partial" ] && [ -n "$head" ] || return 0
  # Only a clean tree is the head: a gate run over uncommitted changes proves nothing about the commit.
  [ -z "$(git -C "$repo" status --porcelain --untracked-files=no 2>/dev/null)" ] || return 0
  base=$(gate_base_ref "$repo")
  tree=$(gate_merge_tree "$repo" "$head" "${base:-$head}")
  [ -n "$tree" ] || return 0
  dir="$(gate_common_dir "$repo")/mesh-gates/$part"
  mkdir -p "$dir" 2>/dev/null || return 0
  tmp="$dir/.tmp.$$"
  printf '{"part": "%s", "head": "%s", "base": "%s", "merge_tree": "%s", "exit": 0, "at": "%s"}\n' \
    "$part" "$head" "$base" "$tree" "$(date -u +%Y-%m-%dT%H:%M:%SZ)" >"$tmp" 2>/dev/null && mv -f "$tmp" "$dir/$tree.json" 2>/dev/null || true
}

# gate_oom_prefer: make this gate (and every compile, link and tool it starts, which inherit it) the OOM killer's first
# choice. An agent and meshd run at the unit's `OOMScoreAdjust=200` and an unprivileged process can only raise its own
# value, so a spike kills a gate, not an agent. Best effort: never fails the check.
gate_oom_prefer() {
  local f=/proc/self/oom_score_adj cur
  [ -w "$f" ] || return 0
  cur=$(cat "$f" 2>/dev/null) || return 0
  [ "$cur" -ge 900 ] 2>/dev/null || echo 900 >"$f" 2>/dev/null || true
}

# gate_record_begin PART [partial]: remove an old done marker, and write the markers when the script ends.
gate_record_begin() {
  local part=$1 partial=${2:-} repo gitdir old
  gate_oom_prefer
  _GATE_RECORD_COMPLETE=
  repo=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
  gitdir=$(gate_git_dir "$repo")
  [ -n "$gitdir" ] && rm -f "$gitdir/gate-$part.done"
  old=$(trap -p EXIT | sed "s/^trap -- '\\(.*\\)' EXIT\$/\\1/")
  # shellcheck disable=SC2064
  trap "gate_record_end '$part' '$partial' \"\$?\" '$repo'; $old" EXIT
}

gate_check() {
  local part=${1:?part: daemon, web, android, app or site} head=${2:-HEAD} repo base tree dir rec rtree rhead changed
  repo=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
  head=$(git -C "$repo" rev-parse --verify -q "$head") || { echo "run: no such revision"; return 1; }
  base=$(gate_base_ref "$repo")
  tree=$(gate_merge_tree "$repo" "$head" "${base:-$head}")
  [ -n "$tree" ] || { echo "run: git could not merge $head with ${base:-main}"; return 1; }
  dir="$(gate_common_dir "$repo")/mesh-gates/$part"
  if [ -s "$dir/$tree.json" ] && [ "$(gate_json_field "$dir/$tree.json" exit)" = 0 ]; then
    echo "reuse: the $part gate passed on this merge result (head $(gate_json_field "$dir/$tree.json" head | cut -c1-9) at $(gate_json_field "$dir/$tree.json" at))"
    return 0
  fi
  # The newest green record whose tree differs: re-run only if a path the part cares about changed since.
  # shellcheck disable=SC2045 # ls -t: newest record first
  for rec in $(ls -t "$dir"/*.json 2>/dev/null); do
    [ "$(gate_json_field "$rec" exit)" = 0 ] || continue
    rtree=$(gate_json_field "$rec" merge_tree)
    rhead=$(gate_json_field "$rec" head)
    git -C "$repo" cat-file -e "$rtree^{tree}" 2>/dev/null || continue
    changed=$(git -C "$repo" diff --name-only "$rtree" "$tree" 2>/dev/null) || continue
    if gate_touches "$part" <<<"$changed"; then
      echo "run: the $part gate passed on ${rhead:0:9}, since then $(printf '%s\n' "$changed" | grep -c .) path(s) changed, among them $(printf '%s\n' "$changed" | head -3 | tr '\n' ' ')"
      return 1
    fi
    echo "reuse: nothing the $part gate covers changed since it passed on ${rhead:0:9} (the changes are outside its paths)"
    return 0
  done
  echo "run: no green $part record for this checkout"
  return 1
}

if [ "${BASH_SOURCE[0]}" = "$0" ]; then
  set -euo pipefail
  case ${1:-} in
    check) shift; gate_check "$@" ;;
    done-file)
      echo "$(gate_git_dir "$(cd "$(dirname "$0")/.." && pwd)")/gate-${2:?part}.done"
      ;;
    *) echo "usage: gate-record.sh check <part> [<head>] | done-file <part>" >&2; exit 2 ;;
  esac
fi
