# shellcheck shell=bash
# What `mesh offload` and `scripts/release.sh --remote` run on the build host, as the offload user: it reports how full
# the disk is and what that user holds, and cleans what agent-mesh's builds left in that user's home and owned temp dirs.
# Variables prepended by the caller: go_days, go_gb, app_days, app_max_gb, gradle_days, tmp_hours (0 turns one off),
# line (percent used for disk pressure), mode (pre|post|force).
# `find` complains when it can't return to the folder it started in (sudo keeps the login's, which this user may not read),
# and the unused checks below take any complaint as "in use": nothing would ever be cleaned.
cd "$HOME" || exit 0
mkdir -p "$HOME/.cache/agent-mesh-offload"
# `mesh offload` sends the user's settings; a release (mode=force) sends none and uses the last ones it left here.
limits="$HOME/.cache/agent-mesh-offload/.limits"
if [ -n "${go_days:-}" ]; then
  printf 'go_days=%d go_gb=%d app_days=%d app_max_gb=%d gradle_days=%d tmp_hours=%d line=%d\n' \
    "$go_days" "$go_gb" "$app_days" "$app_max_gb" "$gradle_days" "$tmp_hours" "$line" >"$limits.$$" && mv -f "$limits.$$" "$limits"
elif [ -f "$limits" ]; then
  # shellcheck disable=SC1090
  . "$limits"
fi
: "${go_days:=5}" "${go_gb:=10}" "${app_days:=3}" "${app_max_gb:=16}" "${gradle_days:=14}" "${tmp_hours:=1}" "${line:=80}" "${mode:=post}"
base="$HOME/.cache/agent-mesh-offload"

used() { df -P "$HOME" | awk 'NR == 2 { sub(/%/, "", $5); print $5 }'; }

# True when a Gradle command or daemon of this user runs. Told by the program: this script's own command line names Gradle too.
gradle_running() {
  pgrep -u "$(id -u)" -f '^([^ ]*/)?(java .*[Gg]radle|((ba|da)?sh )?[^ ]*gradlew?( |$))' >/dev/null 2>&1
}

# True when a remote release build is still running (even if it started hours ago).
release_running() {
  local p
  for p in "$HOME"/agent-mesh-release/*/; do
    if [ ! -L "${p%/}" ] && release_builds "${p%/}"; then return 0; fi
  done
  return 1
}

# Nothing in $1 changed for $2 days, and no process of this user has something in it open.
unused_days() {
  [ -z "$(find "$1" -mtime -"$2" -print -quit 2>&1)" ] && ! grep -qF -- "$1/" <<<"$open"
}

# Nothing in $1 changed for $2 minutes, and no process of this user has something in it open.
unused_mins() {
  [ -z "$(find "$1" -mmin -"$2" -print -quit 2>&1)" ] && ! grep -qF -- "$1/" <<<"$open"
}

# The size limit $1 (GB) on a full disk: half of it, at least 2, never more than it was.
full_cap() {
  local half=$(($1 / 2))
  [ "$half" -ge 2 ] || half=2
  [ "$half" -le "$1" ] || half="$1"
  echo "$half"
}

dir_kb() {
  [ -e "$1" ] || { echo 0; return; }
  du -sk "$1" 2>/dev/null | awk '{print $1+0}'
}

add_freed() {
  local rule="$1" kb="$2"
  [ "${kb:-0}" -gt 0 ] || return 0
  printf 'freed %s %d\n' "$rule" "$((kb * 1024))" >>"$freed_file"
}

# One Cargo profile folder ($1), under Cargo's own locks. The lock files stay, for a build that waits on them.
clean_profile() (
  exec 8<"$1/.cargo-lock" && flock -n 8 || exit 0
  if [ -e "$1/.cargo-build-lock" ]; then exec 7<"$1/.cargo-build-lock" && flock -n 7 || exit 0; fi
  if [ "$app_days" -gt 0 ] && unused_days "$1" "$app_days"; then
    find "$1" -mindepth 1 -maxdepth 1 ! -name '.cargo*-lock' -exec rm -rf -- {} +
  elif [ -d "$1/incremental" ] && [ $((app_days + app_max_gb)) -gt 0 ]; then
    # Cargo keeps old incremental sessions for days; the active build only needs the recent ones.
    for s in "$1"/incremental/*/; do
      [ -d "$s" ] || continue
      if unused_mins "${s%/}" 360; then rm -rf -- "$s"; fi
    done
  fi
)

# Evict one unlocked Cargo profile ($1) when over app_max_gb.
evict_profile() (
  exec 8<"$1/.cargo-lock" && flock -n 8 || exit 1
  if [ -e "$1/.cargo-build-lock" ]; then exec 7<"$1/.cargo-build-lock" && flock -n 7 || exit 1; fi
  unused_mins "$1" "$grace_min" || exit 1
  find "$1" -mindepth 1 -maxdepth 1 ! -name '.cargo*-lock' -exec rm -rf -- {} +
)

clean_apps() {
  local dir p lock before=0 after=0 rel_live=0
  if release_running; then rel_live=1; fi
  for dir in "$HOME"/.cache/agent-mesh-app-*/; do
    dir="${dir%/}"
    [ -d "$dir" ] && [ ! -L "$dir" ] || continue
    case "$dir" in *-ui) continue ;; esac
    before=$((before + $(dir_kb "$dir")))
  done
  for dir in "$HOME"/.cache/agent-mesh-app-*/; do
    dir="${dir%/}"
    [ -d "$dir" ] && [ ! -L "$dir" ] || continue
    case "$dir" in
      *-ui) continue ;;
      *-tools)
        if [ "$rel_live" -eq 0 ] && [ "$app_days" -gt 0 ] && unused_days "$dir" "$app_days"; then
          rm -rf -- "$dir"
        fi
        continue
        ;;
      *-release)
        [ "$rel_live" -eq 0 ] || continue
        ;;
    esac
    while IFS= read -r lock; do
      [ -n "$lock" ] || continue
      clean_profile "${lock%/.cargo-lock}"
    done < <(find "$dir" -mindepth 2 -maxdepth 4 -name .cargo-lock 2>/dev/null)
    # Zig's packages and Cargo's own files serve the profiles beside them.
    local kept=""
    while IFS= read -r lock; do
      [ -n "$lock" ] || continue
      if [ -n "$(find "${lock%/.cargo-lock}" -mindepth 1 ! -name '.cargo*-lock' -print -quit 2>/dev/null)" ]; then kept=1; fi
    done < <(find "$dir" -mindepth 2 -maxdepth 4 -name .cargo-lock 2>/dev/null)
    for p in "$dir"/*; do
      [ -e "$p" ] || continue
      if [ -n "$kept" ] && { [ ! -d "$p" ] || [ "${p##*/}" = zig-global ]; }; then continue; fi
      if [ -d "$p" ] && [ -n "$(find "$p" -maxdepth 3 -name .cargo-lock -print -quit 2>/dev/null)" ]; then continue; fi
      if [ "$app_days" -gt 0 ] && unused_days "$p" "$app_days"; then rm -rf -- "$p"; fi
    done
  done

  # Size cap beside the age pass (halved when the disk is at or over the alert line).
  if [ "$app_max_gb" -gt 0 ]; then
    local cap_gb="$app_max_gb" total_kb=0 cap_kb
    if [ "$pressured" -eq 1 ]; then
      cap_gb="$(full_cap "$app_max_gb")"
    fi
    cap_kb=$((cap_gb * 1048576))
    for dir in "$HOME"/.cache/agent-mesh-app-*/; do
      dir="${dir%/}"
      [ -d "$dir" ] && [ ! -L "$dir" ] || continue
      case "$dir" in *-ui|*-tools) continue ;; esac
      total_kb=$((total_kb + $(dir_kb "$dir")))
    done
    if [ "$total_kb" -gt "$cap_kb" ]; then
      local over=$((total_kb - cap_kb)) cand mtime sz kind path
      while IFS=$'\t' read -r mtime sz kind path; do
        [ "$over" -gt 0 ] || break
        [ -n "$path" ] || continue
        if [ "$kind" = profile ]; then
          if evict_profile "$path"; then
            over=$((over - sz))
          fi
        elif unused_mins "$path" "$grace_min"; then
          rm -rf -- "$path"
          over=$((over - sz))
        fi
      done < <(
        for dir in "$HOME"/.cache/agent-mesh-app-*/; do
          dir="${dir%/}"
          [ -d "$dir" ] && [ ! -L "$dir" ] || continue
          case "$dir" in *-ui|*-tools) continue ;; *-release) [ "$rel_live" -eq 0 ] || continue ;; esac
          while IFS= read -r lock; do
            [ -n "$lock" ] || continue
            cand="${lock%/.cargo-lock}"
            [ -n "$(find "$cand" -mindepth 1 ! -name '.cargo*-lock' -print -quit 2>/dev/null)" ] || continue
            mtime="$(find "$cand" -printf '%T@\n' 2>/dev/null | sort -n | tail -1)"
            sz="$(dir_kb "$cand")"
            [ "${sz:-0}" -gt 0 ] && printf '%s\t%s\tprofile\t%s\n' "${mtime:-0}" "$sz" "$cand"
          done < <(find "$dir" -mindepth 2 -maxdepth 4 -name .cargo-lock 2>/dev/null)
          for p in "$dir"/*; do
            [ -d "$p" ] && [ ! -L "$p" ] || continue
            [ "${p##*/}" != zig-global ] || continue
            [ -z "$(find "$p" -maxdepth 3 -name .cargo-lock -print -quit 2>/dev/null)" ] || continue
            mtime="$(find "$p" -printf '%T@\n' 2>/dev/null | sort -n | tail -1)"
            sz="$(dir_kb "$p")"
            [ "${sz:-0}" -gt 0 ] && printf '%s\t%s\tdir\t%s\n' "${mtime:-0}" "$sz" "$p"
          done
        done | sort -n
      )
    fi
  fi

  for dir in "$HOME"/.cache/agent-mesh-app-*/; do
    dir="${dir%/}"
    [ -d "$dir" ] && [ ! -L "$dir" ] || continue
    case "$dir" in *-ui) continue ;; esac
    after=$((after + $(dir_kb "$dir")))
  done
  add_freed build_caches "$((before - after))"
}

# True when the release run $1 still builds.
release_builds() {
  local pid
  [ -f "$1/pid" ] && [ ! -f "$1/rc" ] || return 1
  pid="$(cat "$1/pid" 2>/dev/null || true)"
  [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null
}

# True when no process of this user has something in $1 open (the $open list, built in clean()).
not_open() {
  ! grep -qF -- "$1/" <<<"$open"
}

# True when the release run $1 ended with no result: no rc, and no live build. A build writes its pid
# seconds after `started`, so with no pid file the run counts as dead only once it is past the grace
# time (a build still starting, or one cut short before its pid was written).
release_dead() {
  [ -f "$1/rc" ] && return 1
  if [ -f "$1/pid" ]; then
    local pid
    pid="$(cat "$1/pid" 2>/dev/null || true)"
    case "$pid" in ''|*[!0-9]*|0) return 0 ;; esac
    ! kill -0 "$pid" 2>/dev/null
    return
  fi
  if [ -f "$1/started" ]; then
    unused_mins "$1/started" "$grace_min"
    return
  fi
  unused_mins "$1" "$grace_min"
}

# True when the run $1 is past app_days, by its own markers (started/rc/log/pid): the folder's mtime
# refreshes when its subdirs go, so it cannot date the run.
release_aged() {
  local f seen=0
  for f in "$1"/started "$1"/rc "$1"/log "$1"/pid; do
    [ -f "$f" ] || continue
    seen=1
    [ -n "$(find "$f" -mtime -"$app_days" -print -quit 2>/dev/null)" ] && return 1
  done
  [ "$seen" -eq 1 ]
}

# A run that ended keeps its log for a look, the newest two, then goes whole once it is past app_days
# (empty folders included). Its source, output and temp files go at once when it ended: a failed build,
# a fetched one, or a cut-short build with no result (its pid dead, or no pid once past the grace time).
# A build still running, or one whose result has not been fetched yet (rc 0 with `out` still there),
# is never touched until `out` is past app_days, when it goes whole so the release can build again.
clean_release() {
  local root="$HOME/agent-mesh-release" p sub rc before after kept=0
  [ -d "$root" ] && [ "$app_days" -gt 0 ] || return 0
  before="$(dir_kb "$root")"
  while IFS= read -r p; do
    p="${p%/}"
    [ -d "$p" ] && [ ! -L "$p" ] && [ "${p##*/}" != repo.git ] || continue
    if release_builds "$p"; then continue; fi
    rc="$(cat "$p/rc" 2>/dev/null || true)"
    if [ "$rc" = 0 ] && [ -d "$p/out" ]; then
      # Built, but not fetched and signed yet (scripts/release.sh removes `out` after the signing).
      if unused_days "$p/out" "$app_days"; then rm -rf -- "$p"; fi
      continue
    fi
    if [ -n "$rc" ] || release_dead "$p"; then
      # Ended (a failed build, a fetched one, or one cut short with no result): its bulk goes at once,
      # unless a process still has it open. The log stays with the newest two, then expires by age.
      for sub in src out tmp; do
        if [ -d "$p/$sub" ] && not_open "$p/$sub"; then rm -rf -- "${p:?}/${sub:?}"; fi
      done
    fi
    kept=$((kept + 1))
    if { [ "$kept" -gt 2 ] && unused_mins "$p" "$grace_min"; } || release_aged "$p"; then
      rm -rf -- "$p"
      continue
    fi
  done < <(ls -1dt "$root"/*/ 2>/dev/null || true)
  [ -d "$root/repo.git" ] && git -C "$root/repo.git" worktree prune 2>/dev/null || true
  after="$(dir_kb "$root")"
  add_freed release "$((before - after))"
}

# Go marks an entry as used by its mtime, at most once an hour. Spare the last 60 minutes normally (10 minutes when the
# disk is full, halving the cap down to at least 2 GB). While a release build lives, keep go_gb and spare 60m unless >=92%.
clean_go() {
  local cache before after cap_gb go_grace over
  cache="$(go env GOCACHE 2>/dev/null)" || cache=""
  cache="${cache:-$HOME/.cache/go-build}"
  case "$cache" in "$HOME"/*) ;; *) return 0 ;; esac
  [ -d "$cache/00" ] || return 0
  before="$(dir_kb "$cache")"
  if [ "$go_days" -gt 0 ]; then
    find "$cache" -mindepth 2 -type f -path "$cache/[0-9a-f][0-9a-f]/*" -mmin +"$((go_days * 1440))" -delete 2>/dev/null || true
  fi
  if [ "$go_gb" -gt 0 ]; then
    cap_gb="$go_gb"
    go_grace=60
    if [ "$pressured" -eq 1 ]; then
      if release_running; then
        [ "${full:-0}" -ge 92 ] && go_grace=10
      else
        go_grace=10
        cap_gb="$(full_cap "$go_gb")"
      fi
    fi
    over=$(($(dir_kb "$cache") - cap_gb * 1048576))
    if [ "$over" -gt 0 ]; then
      find "$cache" -mindepth 2 -type f -path "$cache/[0-9a-f][0-9a-f]/*" -mmin +"$go_grace" -printf '%T@ %k %p\n' 2>/dev/null | sort -n |
        awk -v over="$over" 'freed < over { freed += $2; sub(/^[^ ]+ [^ ]+ /, ""); print }' | xargs -r -d '\n' rm -f -- 2>/dev/null || true
    fi
  fi
  after="$(dir_kb "$cache")"
  add_freed go_cache "$((before - after))"
}

clean_gradle() {
  [ "$gradle_days" -gt 0 ] || return 0
  if release_running; then return 0; fi
  if gradle_running; then return 0; fi
  local age="$gradle_days" g sub entry before=0 after=0 seen=""
  if [ "$pressured" -eq 1 ] && [ "$age" -gt 1 ]; then age=1; fi
  local homes=("$HOME/.gradle" "$HOME/.local/opt/gradle-home")
  if [ -n "${GRADLE_USER_HOME:-}" ]; then
    case "$GRADLE_USER_HOME" in "$HOME"/*) homes+=("$GRADLE_USER_HOME") ;; esac
  fi
  for g in "${homes[@]}"; do
    [ -d "$g/caches" ] && [ ! -L "$g" ] || continue
    case "$seen" in *"|$g|"*) continue ;; esac
    seen="$seen|$g|"
    before=$((before + $(dir_kb "$g/caches")))
    for sub in "$g"/caches/build-cache-* "$g"/caches/transforms-* "$g"/caches/*/transforms; do
      [ -d "$sub" ] && [ ! -L "$sub" ] || continue
      for entry in "$sub"/*; do
        [ -e "$entry" ] && [ ! -L "$entry" ] || continue
        if unused_days "$entry" "$age"; then rm -rf -- "$entry"; fi
      done
    done
    after=$((after + $(dir_kb "$g/caches")))
  done
  add_freed gradle "$((before - after))"
}

# Reclaim one unlocked offload slot ($1=repo, $2=lockfile).
clean_slot() (
  local repo="$1" lock="$2" slot tmp
  slot="${lock##*/.slot-}"
  slot="${slot%.lock}"
  exec 8<"$lock" && flock -n 8 || exit 1
  # The run's temp folder, by the link the run left (a short path: programs bind unix sockets in it).
  tmp="$(readlink "$repo/runs/.tmp-$slot" 2>/dev/null)"
  case "$tmp" in /var/tmp/mo.??????) if [ -d "$tmp" ] && [ ! -L "$tmp" ] && [ -O "$tmp" ]; then rm -rf -- "$tmp"; fi ;; esac
  rm -f -- "$repo/runs/.tmp-$slot"
  if [ "$slot" != "0" ] && [ -d "$repo/runs/$slot" ]; then
    (
      exec 7>>"$repo/.repo.lock" && flock 7
      git -C "$repo/repo.git" worktree remove --force "$repo/runs/$slot" 2>/dev/null || rm -rf -- "$repo/runs/$slot"
    )
  elif [ "$slot" = "0" ] && [ -d "$repo/runs/0" ] && unused_mins "$repo/runs/0" "$grace_min"; then
    chmod -R u+w "$repo/runs/0" 2>/dev/null || true
    git -C "$repo/runs/0" clean -fdx >/dev/null 2>&1 || true
  fi
  exit 0
)

clean_offload() {
  local repo run lock before after mirror_days=7 busy
  before="$(dir_kb "$base")"
  [ "$pressured" -eq 1 ] && mirror_days=1
  for repo in "$base"/*/; do
    repo="${repo%/}"
    [ -d "$repo/repo.git" ] || continue
    busy=0
    for lock in "$repo"/runs/.slot-*.lock; do
      [ -e "$lock" ] || continue
      if ! clean_slot "$repo" "$lock"; then busy=1; fi
    done
    # Legacy runs/<unix>-<pid> dirs from before numbered slots.
    if [ -d "$repo/runs" ]; then
      for run in "$repo"/runs/*; do
        [ -d "$run" ] || continue
        case "${run##*/}" in [0-9]|[0-9][0-9]) continue ;; esac
        if unused_mins "$run" "$grace_min"; then
          (
            exec 7>>"$repo/.repo.lock" && flock 7
            git -C "$repo/repo.git" worktree remove --force "$run" 2>/dev/null || rm -rf -- "$run"
          )
        else
          busy=1
        fi
      done
      find "$repo/runs" -maxdepth 1 \( -name '.gates-*.tar' -o -name '.started-*' \) -mmin +60 -delete 2>/dev/null || true
    fi
    # An unused repo mirror: drop after 7 days (1 day when pressured).
    if [ "$busy" -eq 0 ] && unused_days "$repo" "$mirror_days"; then
      rm -rf -- "$repo"
    fi
  done
  after="$(dir_kb "$base")"
  add_freed offload "$((before - after))"
}

clean_tmp() {
  [ "$tmp_hours" -gt 0 ] || return 0
  local uid tmp_min p sz freed_kb=0
  uid="$(id -u)"
  tmp_min=$((tmp_hours * 60))
  [ "$pressured" -eq 1 ] && tmp_min=10
  for p in /var/tmp/mesh-check-daemon.* /tmp/mesh-check-short.* /tmp/go-build* /tmp/electron-download-*; do
    [ -d "$p" ] && [ ! -L "$p" ] || continue
    [ "$(stat -c %u "$p" 2>/dev/null || echo -1)" = "$uid" ] || continue
    if unused_mins "$p" "$tmp_min"; then
      sz="$(dir_kb "$p")"
      rm -rf -- "$p" 2>/dev/null && freed_kb=$((freed_kb + sz))
    fi
  done
  for p in /tmp/kotlin-daemon.[0-9][0-9][0-9][0-9]-*.log /tmp/kotlin-daemon.[0-9][0-9][0-9][0-9]-*.log.lck /tmp/studtmp-*; do
    [ -f "$p" ] && [ ! -L "$p" ] || continue
    [ "$(stat -c %u "$p" 2>/dev/null || echo -1)" = "$uid" ] || continue
    if ! grep -qF -- "$p/" <<<"$open" && [ -n "$(find "$p" -maxdepth 0 -mmin +"$tmp_min" -print 2>/dev/null)" ]; then
      sz="$(dir_kb "$p")"
      rm -f -- "$p" 2>/dev/null && freed_kb=$((freed_kb + sz))
    fi
  done
  if [ -d /tmp/robolectric-nativeruntime-assets ] && [ ! -L /tmp/robolectric-nativeruntime-assets ] &&
     [ "$(stat -c %u /tmp/robolectric-nativeruntime-assets 2>/dev/null || echo -1)" = "$uid" ] &&
     ! release_running && ! gradle_running && ! pgrep -u "$uid" -x java >/dev/null 2>&1; then
    local rob_min=1440
    [ "$pressured" -eq 1 ] && rob_min=10
    if unused_mins /tmp/robolectric-nativeruntime-assets "$rob_min"; then
      sz="$(dir_kb /tmp/robolectric-nativeruntime-assets)"
      rm -rf -- /tmp/robolectric-nativeruntime-assets 2>/dev/null && freed_kb=$((freed_kb + sz))
    fi
  fi
  add_freed tmp "$freed_kb"
}

clean() {
  exec 9>>"$base/.clean.lock"
  flock -n 9 || return 0
  touch "$base/.cleaned"
  full="$(used)"
  pressured=0
  grace_min=60
  if [ "${full:-0}" -ge "$line" ]; then
    pressured=1
    grace_min=10
  fi
  freed_file="$base/.freed.new"
  : >"$freed_file"
  open="$(find /proc/[0-9]*/cwd /proc/[0-9]*/exe /proc/[0-9]*/fd -maxdepth 1 -type l -printf '%l/\n' 2>/dev/null || true)"
  clean_offload
  clean_go
  clean_apps
  clean_release
  clean_gradle
  clean_tmp
  if command -v pnpm >/dev/null && ! release_running && [ -z "$(find "$base/.pnpm-pruned" -mtime -7 2>/dev/null)" ]; then
    # Told by the program: this script's own command line names pnpm too.
    if ! pgrep -u "$(id -u)" -f '^([^ ]*/)?(node [^ ]*/)?pnpm([.][cm]?js)?( |$)' >/dev/null; then
      local pbefore pafter
      pbefore="$(dir_kb "$HOME/.local/share/pnpm")"
      pnpm store prune >/dev/null 2>&1 || true
      touch "$base/.pnpm-pruned"
      pafter="$(dir_kb "$HOME/.local/share/pnpm")"
      add_freed pnpm "$((pbefore - pafter))"
    fi
  fi
  if [ -s "$freed_file" ]; then
    cat "$freed_file" >>"$base/.freed"
  fi
  rm -f -- "$freed_file"
  du -sk "$HOME" 2>/dev/null | cut -f1 >"$base/.size.new"
  mv -f "$base/.size.new" "$base/.size"
}

mkdir -p "$base"
full="$(used)"
need_clean=0
if [ "$mode" = "force" ]; then
  need_clean=1
elif [ "${full:-0}" -ge "$line" ]; then
  # Under disk pressure, allow a cleanup every 5 minutes instead of 60.
  if [ -z "$(find "$base/.cleaned" -mmin -5 2>/dev/null)" ]; then need_clean=1; fi
elif [ "$mode" = "post" ]; then
  if [ -z "$(find "$base/.cleaned" -mmin -30 2>/dev/null)" ]; then need_clean=1; fi
fi

if [ "$need_clean" -eq 1 ]; then
  if [ "$mode" = "force" ] || [ "${full:-0}" -ge "$line" ]; then
    clean </dev/null >/dev/null 2>&1
  else
    export go_days go_gb app_days app_max_gb gradle_days tmp_hours line mode base
    export -f used gradle_running release_running unused_days unused_mins full_cap dir_kb add_freed release_builds not_open release_dead release_aged clean_profile evict_profile clean_apps clean_release clean_go clean_gradle clean_slot clean_offload clean_tmp clean
    setsid nohup nice -n 19 bash -c clean </dev/null >/dev/null 2>&1 &
  fi
fi
echo "disk $(used) $(cat "$base/.size" 2>/dev/null || echo 0)"
# A release throws this output away: what it freed waits for the next `mesh offload`, which records it.
if [ "$mode" != force ] && [ -s "$base/.freed" ]; then
  if mv -f "$base/.freed" "$base/.freed.emit" 2>/dev/null; then
    cat "$base/.freed.emit"
    rm -f -- "$base/.freed.emit"
  fi
fi
