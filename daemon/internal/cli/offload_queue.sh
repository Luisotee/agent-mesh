# shellcheck shell=bash
# The `mesh offload` queue, run on the build host as the offload user, before the worktree-slot loop, in the same
# SSH session as the command: one queue per offload account, in ~/.cache/agent-mesh-offload/.queue/, first come
# first served. Variables prepended by the caller: q_max (0 = from the host), q_wait (minutes, 0 = no limit),
# q_label, q_host, q_mode (wait|status). A run takes a numbered ticket and holds an flock on it until the run
# ends and cleans its slot, so the ticket frees itself when a run dies. q_mode=status only lists, and exits.
command -v flock >/dev/null 2>&1 || exit 193
: "${q_max:=0}" "${q_wait:=30}" "${q_label:=offload}" "${q_host:=host}" "${q_mode:=wait}"
qdir="$HOME/.cache/agent-mesh-offload/.queue"
q_stale=3600 # a run (or release) older than this stops counting against the limit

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

# A ticket counts while its holder holds the flock and it is younger than q_stale seconds.
q_live() { # $1 ticket file, $2 epoch of its holder
  [ -f "$1" ] || return 1
  local now
  now=$(date +%s)
  [ $((now - ${2:-0})) -lt "$q_stale" ] || return 1
  ( exec 8<"$1" && ! flock -n 8 ) 2>/dev/null
}

q_ticket_epoch() { sed -n '2p' "$1" 2>/dev/null || echo 0; }
q_ticket_label() { sed -n '1p' "$1" 2>/dev/null || echo offload; }

# Live release builds on this host (pid without rc), one ahead, capped at q_stale by the pid file's age.
q_release_ahead() {
  local p pid now
  [ -d "$HOME/agent-mesh-release" ] || return 0
  for p in "$HOME"/agent-mesh-release/*/; do
    p="${p%/}"
    [ -f "$p/pid" ] && [ ! -f "$p/rc" ] || continue
    now=$(date +%s)
    [ $((now - $(stat -c %Y "$p/pid" 2>/dev/null || echo 0))) -lt "$q_stale" ] || continue
    pid=$(cat "$p/pid" 2>/dev/null || true)
    [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null && printf 'release build|%s|0\n' "$(date +%s)" && return 0
  done
}

# Prints, one per line, the live tickets ahead of seq $1 (its own included only when $1 is empty, for status),
# each as "<label>|<epoch>|<started-epoch or 0>"; then a line for a live release build.
q_ahead() {
  local mine="${1:-}"
  local t seq ep started
  for t in "$qdir"/ticket-*; do
    [ -f "$t" ] || continue
    case "${t##*/}" in ticket-[0-9]*) ;; *) continue ;; esac
    seq="${t##*-}"
    case "$seq" in ''|*[!0-9]*) continue ;; esac
    if [ -n "$mine" ] && [ "$seq" -ge "$mine" ]; then continue; fi
    ep=$(q_ticket_epoch "$t")
    q_live "$t" "$ep" || continue
    started=0
    [ -f "$t.started" ] && started=$(cat "$t.started" 2>/dev/null || echo 0)
    printf '%s|%s|%s\n' "$(q_ticket_label "$t")" "$ep" "$started"
  done
  q_release_ahead
}

if [ "$q_mode" = status ]; then
  max=$(q_compute_max)
  load=$(cut -d' ' -f1 /proc/loadavg 2>/dev/null || echo '?')
  printf 'mesh offload: %s: at most %s at a time (load %s, %s cores)\n' "$q_host" "$max" "$load" "$(nproc 2>/dev/null || echo '?')"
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

mkdir -p "$qdir" 2>/dev/null || { echo "mesh offload: the queue on $q_host is unavailable: running without it" >&2; q_ticket=""; }
q_ticket=""
if [ -d "$qdir" ]; then
  # Take the next ticket number under the queue's short lock, then hold an flock on the ticket file.
  (
    exec 7>>"$qdir/.seq.lock" && flock 7
    seq=$(cat "$qdir/.seq" 2>/dev/null || echo 0)
    case "$seq" in ''|*[!0-9]*) seq=0 ;; esac
    seq=$((seq + 1))
    printf '%s\n' "$seq" >"$qdir/.seq"
    printf '%s\n%s\n' "$q_label" "$(date +%s)" >"$qdir/ticket-$seq"
    printf '%s\n' "$seq"
  ) >"$qdir/.last.$$" 2>/dev/null
  if [ -s "$qdir/.last.$$" ]; then
    q_seq=$(cat "$qdir/.last.$$")
    rm -f "$qdir/.last.$$"
    q_ticket="$qdir/ticket-$q_seq"
    if [ -f "$q_ticket" ] && exec 9>>"$q_ticket" && flock -n 9; then
      :
    else
      q_ticket=""
      echo "mesh offload: the queue on $q_host is unavailable: running without it" >&2
    fi
  else
    echo "mesh offload: the queue on $q_host is unavailable: running without it" >&2
  fi
fi
q_drop_ticket() {
  if [ -n "${q_ticket:-}" ]; then
    exec 9>&- 2>/dev/null || true
    rm -f "$q_ticket" "$q_ticket.started"
    q_ticket=""
  fi
}
if [ -z "$q_ticket" ]; then
  q_max_n=0 # no ticket: the slot loop runs without the queue
else
q_max_n=$(q_compute_max)
q_start=$(date +%s)
q_deadline=0
[ "$q_wait" -gt 0 ] 2>/dev/null && q_deadline=$((q_start + q_wait * 60))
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
    tail=" Runs here if there is no place by $(q_hhmm "$q_deadline")."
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
printf '%s\n' "$(date +%s)" >"$q_ticket.started"
if [ $(( $(date +%s) - q_start )) -gt 0 ]; then
  printf 'mesh offload: started on %s after %d min\n' "$q_host" $(( ($(date +%s) - q_start) / 60 )) >&2
fi
fi
