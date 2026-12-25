# shellcheck shell=bash
# What `mesh offload` runs on the build host, as the offload user, before each command: it says how full the disk is and what
# that user holds, and at most once an hour cleans what agent-mesh's builds left in that user's home. It comes after a line
# that sets go_days, go_gb, app_days (0 turns one off) and line (percent used), by the `housekeeping.*` settings.
: "${go_days:=0}" "${go_gb:=0}" "${app_days:=0}" "${line:=80}"
base="$HOME/.cache/agent-mesh-offload"

# Nothing in $1 changed for $2 days, and no process of this user has something in it open.
unused() {
  [ -z "$(find "$1" -mtime -"$2" -print -quit 2>&1)" ] && ! grep -qF -- "$1/" <<<"$open"
}

# One Cargo profile folder ($1), under Cargo's own locks. The lock files stay, for a build that waits on them.
clean_profile() (
  exec 8<"$1/.cargo-lock" && flock -n 8 || exit 0
  if [ -e "$1/.cargo-build-lock" ]; then exec 7<"$1/.cargo-build-lock" && flock -n 7 || exit 0; fi
  if unused "$1" "$app_days"; then
    find "$1" -mindepth 1 -maxdepth 1 ! -name '.cargo*-lock' -exec rm -rf -- {} +
  elif [ -d "$1/incremental" ]; then
    for s in "$1"/incremental/*/; do
      if [ -d "$s" ] && unused "${s%/}" "$app_days"; then rm -rf -- "$s"; fi
    done
  fi
)

clean_apps() {
  local dir p lock
  for dir in "$HOME"/.cache/agent-mesh-app-*/; do
    dir="${dir%/}"
    [ -d "$dir" ] && [ ! -L "$dir" ] || continue
    case "$dir" in
      *-ui) continue ;;
      *-tools) if unused "$dir" "$app_days"; then rm -rf -- "$dir"; fi; continue ;;
    esac
    while IFS= read -r lock; do clean_profile "${lock%/.cargo-lock}"; done < <(find "$dir" -mindepth 2 -maxdepth 4 -name .cargo-lock)
    # Zig's packages and Cargo's own files serve the profiles beside them.
    local kept=""
    while IFS= read -r lock; do
      if [ -n "$(find "${lock%/.cargo-lock}" -mindepth 1 ! -name '.cargo*-lock' -print -quit)" ]; then kept=1; fi
    done < <(find "$dir" -mindepth 2 -maxdepth 4 -name .cargo-lock)
    for p in "$dir"/*; do
      [ -e "$p" ] || continue
      if [ -n "$kept" ] && { [ ! -d "$p" ] || [ "${p##*/}" = zig-global ]; }; then continue; fi
      if [ -d "$p" ] && [ -n "$(find "$p" -maxdepth 3 -name .cargo-lock -print -quit)" ]; then continue; fi
      if unused "$p" "$app_days"; then rm -rf -- "$p"; fi
    done
  done
  # A release build that failed keeps its folder for a look (scripts/release.sh --remote).
  for p in "$HOME"/agent-mesh-release/*/; do
    p="${p%/}"
    [ -d "$p" ] && [ ! -L "$p" ] || continue
    if [ -f "$p/pid" ] && [ ! -f "$p/rc" ] && kill -0 "$(cat "$p/pid")" 2>/dev/null; then continue; fi
    if unused "$p" "$app_days"; then rm -rf -- "$p"; fi
  done
}

# Go marks an entry as used by its time, at most once an hour. The size limit spares what the last day used: several repos and
# agents share the cache, and would only build it again.
clean_go() {
  local cache over
  cache="$(go env GOCACHE 2>/dev/null)" || cache=""
  cache="${cache:-$HOME/.cache/go-build}"
  case "$cache" in "$HOME"/*) ;; *) return ;; esac
  [ -d "$cache/00" ] || return
  if [ "$go_days" -gt 0 ]; then
    find "$cache" -mindepth 2 -type f -path "$cache/[0-9a-f][0-9a-f]/*" -mmin +$((go_days * 1440)) -delete
  fi
  [ "$go_gb" -gt 0 ] || return
  over=$(($(du -sk "$cache" | cut -f1) - go_gb * 1048576))
  [ "$over" -gt 0 ] || return
  find "$cache" -mindepth 2 -type f -path "$cache/[0-9a-f][0-9a-f]/*" -mmin +1440 -printf '%T@ %k %p\n' | sort -n |
    awk -v over="$over" 'freed < over { freed += $2; sub(/^[^ ]+ [^ ]+ /, ""); print }' | xargs -r -d '\n' rm -f --
}

clean_offload() {
  local repo run
  for repo in "$base"/*/; do
    repo="${repo%/}"
    [ -d "$repo/repo.git" ] || continue
    while IFS= read -r run; do
      git -C "$repo/repo.git" worktree remove --force "$run" 2>/dev/null || rm -rf -- "$run"
    done < <(find "$repo/runs" -mindepth 1 -maxdepth 1 -mmin +1440 2>/dev/null)
    # A copy nobody sent to for a month: the next run sends the repo again.
    if [ -z "$(ls -A "$repo/runs" 2>/dev/null)" ] && unused "$repo" 30; then rm -rf -- "$repo"; fi
  done
}

clean() {
  exec 9>>"$base/.clean.lock"
  flock -n 9 || return 0
  touch "$base/.cleaned"
  open="$(find /proc/[0-9]*/cwd /proc/[0-9]*/exe /proc/[0-9]*/fd -maxdepth 1 -type l -printf '%l/\n' 2>/dev/null)"
  clean_offload
  clean_go
  if [ "$app_days" -gt 0 ]; then clean_apps; fi
  if command -v pnpm >/dev/null && [ -z "$(find "$base/.pnpm-pruned" -mtime -7 2>/dev/null)" ]; then
    # Told by the program: this script's own command line names pnpm too.
    if ! pgrep -u "$(id -u)" -f '^([^ ]*/)?(node [^ ]*/)?pnpm([.][cm]?js)?( |$)' >/dev/null; then
      pnpm store prune >/dev/null 2>&1
      touch "$base/.pnpm-pruned"
    fi
  fi
  du -sk "$HOME" 2>/dev/null | cut -f1 >"$base/.size.new"
  mv -f "$base/.size.new" "$base/.size"
}

used() { df -P "$HOME" | awk 'NR == 2 { sub(/%/, "", $5); print $5 }'; }

mkdir -p "$base"
if [ -z "$(find "$base/.cleaned" -mmin -60 2>/dev/null)" ]; then
  full="$(used)"
  if [ "${full:-0}" -ge "$line" ]; then
    clean </dev/null >/dev/null 2>&1 # room first
  else
    export go_days go_gb app_days base
    export -f unused clean_profile clean_apps clean_go clean_offload clean
    setsid nohup nice -n 19 bash -c clean </dev/null >/dev/null 2>&1 &
  fi
fi
echo "disk $(used) $(cat "$base/.size" 2>/dev/null || echo 0)"
