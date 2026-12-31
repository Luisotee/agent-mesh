# shellcheck shell=bash
# The `mesh offload` queue, run on the build host as the offload user, before the worktree-slot loop, in the same
# SSH session as the command: one queue per offload account, in ~/.cache/agent-mesh-offload/.queue/, first come
# first served. Variables prepended by the caller: q_max (0 = from the host), q_wait (minutes, 0 = no limit),
# q_label, q_host, q_mode (wait|status). A run takes a numbered ticket and holds an flock on it (fd 9) until the
# run ends and cleans its slot, so the ticket frees itself when a run dies. The 60-minute stop-counting limit
# runs from `.started`, never from the ticket: a waiting ticket never goes stale while its lock is held. At each
# wait expiry (up to 3 rounds) the script writes a marker line to stdout and reads one decision line from stdin
# ("keep" = no memory room here, wait another round; anything else = run here), so the place is kept, not
# re-queued. q_mode=status only lists, and exits.
command -v flock >/dev/null 2>&1 || exit 193
: "${q_max:=0}" "${q_wait:=30}" "${q_label:=offload}" "${q_host:=host}" "${q_mode:=wait}"
qdir="$HOME/.cache/agent-mesh-offload/.queue"
q_stale=3600 # a started run older than this stops counting against the limit
q_rounds=3   # wait rounds before falling back here whatever the memory is

q_compute_max() {
  if [ "${q_max:-0}" -gt 0 ] 2>/dev/null; then printf '%s\n' "$q_max"; return; fi
  local cores mem mem_gb m mg
  cores=$(nproc 2>/dev/null || echo 1)
  case "$cores" in ''|*[!0-9]*) cores=1 ;; esac
  [ "$cores" -ge 1 ] || cores=1
  mem=$(awk '/^MemTotal:/ { print $2 }' /proc/meminfo 2>/dev/null || echo 0)
  case "$mem" in ''|*[!0-9]*) mem=0 ;; esac
  mem_gb=$((mem / 1024 / 1024))
  m=$((cores / 4))
  mg=$((mem_gb / 4))
  if [ "$mg" -lt "$m" ]; then m=$mg; fi
  [ "$m" -ge 1 ] || m=1
  printf '%s\n' "$m"
}

q_hhmm() { date -d "@$1" +%H:%M 2>/dev/null || date +%H:%M; }

# q_is_locked: true when some process holds the flock on $1. A probe opens its own fd and tries a non-blocking
# lock: it never holds the lock, and the owner takes its lock with a blocking flock, so a probe cannot steal it.
q_is_locked() {
  [ -f "$1" ] || return 1
  local rc=0
  ( exec 8<"$1" || exit 2; flock -n 8 ) 2>/dev/null || rc=$?
  [ "$rc" -eq 1 ] # 1 = held by another; 0 = free, 2 = could not open (not "locked")
}

# A ticket counts while its holder holds the flock; a started one stops counting q_stale seconds after
# `.started`. A waiting one (started 0) never goes stale while locked.
q_live() { # $1 ticket file, $2 started epoch (0 = still waiting)
  [ -f "$1" ] || return 1
  if [ "${2:-0}" -gt 0 ]; then
    [ $(( $(date +%s) - $2 )) -lt "$q_stale" ] || return 1
  fi
  q_is_locked "$1"
}

q_num_or_0() { case "${1:-}" in ''|*[!0-9]*) echo 0 ;; *) printf '%s\n' "$1" ;; esac; }
q_ticket_epoch() { q_num_or_0 "$(sed -n '2p' "$1" 2>/dev/null)"; }
q_ticket_label() { local v; v=$(sed -n '1p' "$1" 2>/dev/null); [ -n "$v" ] && printf '%s\n' "$v" || printf 'offload\n'; }
q_started_epoch() { local v=""; [ -f "$1.started" ] && v=$(cat "$1.started" 2>/dev/null); q_num_or_0 "$v"; }

# Remove tickets with no holder (a killed run, an exit before the slot's trap). Under .seq.lock, so a ticket
# being taken is never seen half-created: its owner locks it before releasing the sequence lock.
q_prune_dead() {
  [ -d "$qdir" ] || return 0
  exec 7>>"$qdir/.seq.lock" || return 0 # no 2>/dev/null on exec: it would stay redirected for the shell
  if ! flock 7 2>/dev/null; then
    exec 7>&- || true
    return 0
  fi
  local t seq
  for t in "$qdir"/ticket-*; do
    [ -f "$t" ] || continue
    case "${t##*/}" in ticket-[0-9]*) ;; *) continue ;; esac
    seq="${t##*-}"
    case "$seq" in ''|*[!0-9]*) continue ;; esac
    q_is_locked "$t" && continue
    rm -f "$t" "$t.started"
  done
  exec 7>&- || true
}

# Live release builds on this host (pid without rc), one ahead, capped at q_stale by the pid file's age.
q_release_ahead() {
  local p pid now mtime
  [ -d "$HOME/agent-mesh-release" ] || return 0
  for p in "$HOME"/agent-mesh-release/*/; do
    p="${p%/}"
    [ -f "$p/pid" ] && [ ! -f "$p/rc" ] || continue
    now=$(date +%s)
    mtime=$(stat -c %Y "$p/pid" 2>/dev/null || echo 0)
    case "$mtime" in ''|*[!0-9]*) continue ;; esac
    [ $((now - mtime)) -lt "$q_stale" ] || continue
    pid=$(cat "$p/pid" 2>/dev/null || true)
    case "$pid" in ''|*[!0-9]*|0) continue ;; esac
    kill -0 "$pid" 2>/dev/null && printf '999999999|release build|%s|%s\n' "$mtime" "$mtime" && return 0
  done
}

# Prints, one per line, the live tickets ahead of seq $1 (its own included only when $1 is empty, for status),
# each as "<label>|<epoch>|<started-epoch or 0>", in ticket-number order (the glob is lexicographic, so the
# seq is sorted numerically first); then a line for a live release build.
q_ahead() {
  local mine="${1:-}"
  [ -d "$qdir" ] || return 0
  q_prune_dead
  local t seq ep started lines=""
  for t in "$qdir"/ticket-*; do
    [ -f "$t" ] || continue
    case "${t##*/}" in ticket-[0-9]*) ;; *) continue ;; esac
    seq="${t##*-}"
    case "$seq" in ''|*[!0-9]*) continue ;; esac
    if [ -n "$mine" ] && [ "$seq" -ge "$mine" ]; then continue; fi
    ep=$(q_ticket_epoch "$t")
    started=$(q_started_epoch "$t")
    q_live "$t" "$started" || continue
    lines="${lines:+$lines
}$seq|$(q_ticket_label "$t")|$ep|$started"
  done
  local rel
  rel=$(q_release_ahead)
  [ -n "$rel" ] && lines="${lines:+$lines
}$rel"
  [ -n "$lines" ] || return 0
  printf '%s\n' "$lines" | sort -t'|' -k1,1n | cut -d'|' -f2-
}

if [ "$q_mode" = status ]; then
  max=$(q_compute_max)
  load=$(cut -d' ' -f1 /proc/loadavg 2>/dev/null || echo '?')
  printf 'mesh offload: %s: at most %s at a time (load %s, %s cores)\n' "$q_host" "$max" "$load" "$(nproc 2>/dev/null || echo '?')"
  if [ ! -d "$qdir" ]; then
    printf '  nothing queued\n'
    exit 0
  fi
  found=0
  while IFS='|' read -r label ep started; do
    [ -n "$label" ] || continue
    found=1
    now=$(date +%s)
    if [ "${started:-0}" -gt 0 ]; then
      printf '  running: %s (since %s, %d min)\n' "$label" "$(q_hhmm "$started")" $(( (now - started) / 60 ))
    else
      printf '  waiting: %s (since %s, %d min)\n' "$label" "$(q_hhmm "$ep")" $(( (now - ep) / 60 ))
    fi
  done <<EOF
$(q_ahead "")
EOF
  [ "$found" -eq 1 ] || printf '  nothing queued\n'
  exit 0
fi

# Take the next ticket under .seq.lock and lock it (fd 9) before releasing that lock, in this shell: the file
# is never visible unlocked, and a probe's brief hold only delays the owner's blocking flock, never steals it.
mkdir -p "$qdir" 2>/dev/null || echo "mesh offload: the queue on $q_host is unavailable: running without it" >&2
q_ticket=""
q_seq=""
if [ -d "$qdir" ]; then
  if exec 7>>"$qdir/.seq.lock"; then
    if flock 7; then
      seq=$(cat "$qdir/.seq" 2>/dev/null || echo 0)
      case "$seq" in ''|*[!0-9]*) seq=0 ;; esac
      # Skip numbers already taken (a truncated .seq must not overwrite a live ticket).
      while :; do seq=$((seq + 1)); [ -e "$qdir/ticket-$seq" ] || break; done
      if ! { printf '%s\n' "$seq" >"$qdir/.seq.tmp" && mv -f "$qdir/.seq.tmp" "$qdir/.seq"; }; then
        exec 7>&- || true
        echo "mesh offload: the queue on $q_host is unavailable: running without it" >&2
      elif ! printf '%s\n%s\n' "$q_label" "$(date +%s)" >"$qdir/ticket-$seq"; then
        exec 7>&- || true
        rm -f "$qdir/ticket-$seq"
        echo "mesh offload: the queue on $q_host is unavailable: running without it" >&2
      elif exec 9>>"$qdir/ticket-$seq" && flock -w 5 9; then
        q_ticket="$qdir/ticket-$seq"
        q_seq="$seq"
        exec 7>&- || true # release the sequence lock, keep fd 9
      else
        exec 7>&- || true
        exec 9>&- || true
        rm -f "$qdir/ticket-$seq"
        echo "mesh offload: the queue on $q_host is unavailable: running without it" >&2
      fi
    else
      exec 7>&- || true
      echo "mesh offload: the queue on $q_host is unavailable: running without it" >&2
    fi
  else
    echo "mesh offload: the queue on $q_host is unavailable: running without it" >&2
  fi
fi
q_drop_ticket() {
  if [ -n "${q_ticket:-}" ]; then
    exec 9>&- || true
    rm -f "$q_ticket" "$q_ticket.started"
    q_ticket=""
  fi
}
if [ -z "$q_ticket" ]; then
  q_max_n=0 # no ticket: the slot loop runs without the queue
else
q_max_n=$(q_compute_max)
q_first=$(date +%s) # first wait, for the "started after N min" total across rounds
q_start=$q_first
q_deadline=0
[ "$q_wait" -gt 0 ] 2>/dev/null && q_deadline=$((q_start + q_wait * 60))
q_round=1
q_last_report=0
q_last_ahead=-1
q_report() {
  local ahead="$1" count="$2" list="" line label ep started n=0
  while IFS='|' read -r label ep started; do
    [ -n "$label" ] || continue
    n=$((n + 1))
    [ "$n" -le 3 ] || continue
    if [ "${started:-0}" -gt 0 ]; then
      line="$label, running $(( ($(date +%s) - started) / 60 )) min"
    else
      line="$label, waiting $(( ($(date +%s) - ep) / 60 )) min"
    fi
    [ -n "$list" ] && list="$list; "
    list="$list$line"
  done <<EOF
$ahead
EOF
  [ "$n" -gt 3 ] && list="$list; …"
  local tail=""
  if [ "$q_deadline" -gt 0 ]; then
    if [ "$q_round" -lt "$q_rounds" ]; then
      tail=" At $(q_hhmm "$q_deadline") it checks memory here and keeps its place if there is no room (round $q_round of $q_rounds)."
    else
      tail=" Runs here if there is no place by $(q_hhmm "$q_deadline") (round $q_round of $q_rounds)."
    fi
  fi
  printf 'mesh offload: waiting for %s (%s at a time), %d ahead: %s.%s If your tool limits a command'\''s time, run this in the background.\n' \
    "$q_host" "$q_max_n" "$count" "$list" "$tail" >&2
}
while :; do
  ahead_list=$(q_ahead "$q_seq")
  ahead=$(printf '%s\n' "$ahead_list" | grep -c . || true)
  if [ "$ahead" -lt "$q_max_n" ]; then break; fi
  now=$(date +%s)
  if [ "$q_deadline" -gt 0 ] && [ "$now" -ge "$q_deadline" ]; then
    if [ "$q_round" -ge "$q_rounds" ]; then
      q_drop_ticket
      exit 198
    fi
    printf 'mesh offload: no place on %s after %d min (round %d of %d): asking here if there is memory room\n' \
      "$q_host" "$q_wait" "$q_round" "$q_rounds" >&2
    printf '__MESH_OFFLOAD_QUEUE_EXPIRED__:%s\n' "${q_token:-}"
    q_decision=""
    IFS= read -r -t 60 q_decision <&0 || q_decision=""
    if [ "$q_decision" = keep ]; then
      q_round=$((q_round + 1))
      q_start=$(date +%s)
      q_deadline=$((q_start + q_wait * 60))
      q_last_report=0
      q_last_ahead=-1
      printf 'mesh offload: no memory room here: keeping the queue place for another wait round (round %d of %d)\n' \
        "$q_round" "$q_rounds" >&2
      continue
    fi
    q_drop_ticket
    exit 198
  fi
  if [ "$ahead" -ne "$q_last_ahead" ] || [ $((now - q_last_report)) -ge 300 ]; then
    q_report "$ahead_list" "$ahead"
    q_last_ahead=$ahead
    q_last_report=$now
  fi
  rc=0
  read -r -t 3 <&0 || rc=$?
  if [ "$rc" -eq 1 ]; then # stdin closed: the caller is gone
    q_drop_ticket
    exit 198
  fi
done
if ! printf '%s\n' "$(date +%s)" >"$q_ticket.started"; then
  echo "mesh offload: could not record the start on $q_host: the 60-minute stop-counting cutoff may not apply" >&2
fi
if [ $(( $(date +%s) - q_first )) -gt 0 ]; then
  printf 'mesh offload: started on %s after %d min\n' "$q_host" $(( ($(date +%s) - q_first) / 60 )) >&2
fi
fi
printf '__MESH_OFFLOAD_QUEUE_DONE__:%s\n' "${q_token:-}"
