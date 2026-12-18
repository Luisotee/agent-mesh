#!/usr/bin/env bash
# Updates a mesh-relay that systemd runs, on the relay's host, as root, and rolls back by itself when the new one does
# not answer: it checks the new binary's SHA-256 and that it runs here, keeps the running one as <bin>.bak, swaps the
# binary, restarts the unit and waits for the unit to be active and the health URL to answer; if they don't within
# --wait seconds it puts <bin>.bak back, restarts again and exits 1 (docs/relay.md, "Deploying the MESH2 relay").
#
#   update.sh --new <path> --sha256 <hex> [--bin /usr/local/bin/mesh-relay] [--unit agent-mesh-relay]
#             [--health <unit --listen>/healthz] [--wait 30]
#
# It runs itself again under `systemd-run --wait --pipe`, so a dropped ssh session (`mesh ssh` signs through the relay
# this restarts) can't stop it between the swap and the check. The restart is inside this script, past the agents'
# guards: the rollback is what makes it safe, and a second way in (`mesh break-glass add --host <relay host>`) is still
# the advice for anything this script does not cover.
set -euo pipefail

new="" sum="" bin=/usr/local/bin/mesh-relay unit=agent-mesh-relay health="" health_insecure="${RELAY_UPDATE_INSECURE:-}" wait=30

usage() {
  awk 'NR > 1 && /^#/ { sub(/^# ?/, ""); print; next } NR > 1 { exit }' "${BASH_SOURCE[0]}"
  exit "${1:-2}"
}
die() {
  echo "update.sh: $*" >&2
  exit 1
}

# Reads the relay's --listen from the unit's ExecStart and turns it into the local /healthz URL. The relay's
# listen address comes only from that flag (no env or file), so the unit is the source of truth.
derive_health() {
  local execstart argv listen tls tls_key
  execstart=$(systemctl show -p ExecStart --value "$unit") || die "cannot read ExecStart of $unit"
  argv=""
  if [[ "$execstart" == *"argv[]="* ]]; then
    argv=${execstart#*argv[]=}
    argv=$(printf '%s\n' "$argv" | head -n 1 | sed 's/ ; [a-z_]*=.*$//')
  fi
  [[ -n "$argv" ]] || die "cannot find argv[] in ExecStart of $unit (pass --health)"

  local -a words
  read -r -a words <<<"$argv"
  listen=""
  tls=""
  tls_key=""
  local i w
  for ((i = 0; i < ${#words[@]}; i++)); do
    w=${words[i]}
    case "$w" in
      --listen=* | -listen=*)
        listen=${w#*=}
        ;;
      --listen | -listen)
        ((i + 1 < ${#words[@]})) || die "$w needs a value in ExecStart of $unit (pass --health)"
        i=$((i + 1))
        listen=${words[i]}
        ;;
      --tls-cert=* | -tls-cert=*)
        tls=${w#*=}
        ;;
      --tls-cert | -tls-cert)
        tls=1
        if ((i + 1 < ${#words[@]})) && [[ ${words[i + 1]} != -* ]]; then
          i=$((i + 1))
          tls=${words[i]}
        fi
        ;;
      --tls-key=* | -tls-key=*)
        tls_key=${w#*=}
        ;;
      --tls-key | -tls-key)
        tls_key=1
        if ((i + 1 < ${#words[@]})) && [[ ${words[i + 1]} != -* ]]; then
          i=$((i + 1))
          tls_key=${words[i]}
        fi
        ;;
    esac
  done

  if [[ -n "$tls" && -z "$tls_key" ]] || [[ -z "$tls" && -n "$tls_key" ]]; then
    die "ExecStart of $unit sets only one of --tls-cert/--tls-key (relay needs both): pass --health"
  fi

  [[ -n "$listen" ]] || listen=":8080"
  [[ "$listen" == *'$'* ]] && die "listen address in ExecStart of $unit uses a variable ($listen): pass --health"

  local host port
  if [[ "$listen" == \[*\]:* ]]; then
    host=${listen%:*}
    port=${listen##*:}
  elif [[ "$listen" == *:*:* ]]; then
    die "listen address in ExecStart of $unit ($listen) is ambiguous: pass --health"
  else
    host=${listen%:*}
    port=${listen##*:}
    if [[ "$host" == "$listen" ]]; then
      die "listen address in ExecStart of $unit ($listen) has no port: pass --health"
    fi
  fi
  [[ -n "$port" ]] || die "listen address in ExecStart of $unit ($listen) has no port: pass --health"
  [[ "$port" =~ ^[0-9]+$ ]] || die "listen port in ExecStart of $unit ($listen) is not numeric: pass --health"

  case "$host" in
    "" | "0.0.0.0") host="127.0.0.1" ;;
    "[::]") host="[::1]" ;;
  esac

  local scheme="http"
  if [[ -n "$tls" ]]; then
    scheme="https"
    health_insecure=1
  fi
  health="${scheme}://${host}:${port}/healthz"
}

args=("$@")
while [[ $# -gt 0 ]]; do
  case "$1" in
    --new | --sha256 | --bin | --unit | --health | --wait)
      [[ $# -ge 2 ]] || die "$1 needs a value"
      case "$1" in
        --new) new="$2" ;;
        --sha256) sum="$2" ;;
        --bin) bin="$2" ;;
        --unit) unit="$2" ;;
        --health) health="$2" ;;
        --wait) wait="$2" ;;
      esac
      shift 2
      ;;
    -h | --help) usage 0 ;;
    *)
      echo "update.sh: unknown argument: $1" >&2
      usage 2
      ;;
  esac
done

[[ -n "$new" && -n "$sum" ]] || usage 2
[[ "$wait" =~ ^[0-9]+$ && "$wait" -ge 1 ]] || die "--wait is a number of seconds, at least 1"
[[ $EUID -eq 0 ]] || die "run it as root (mesh ssh --host <relay host> --sudo -- …)"
command -v curl >/dev/null || die "curl is not installed"
[[ -f "$new" ]] || die "$new is not a file"
[[ -f "$bin" ]] || die "$bin is not a file: give the binary the unit's ExecStart runs (--bin)"
systemctl cat "$unit" >/dev/null 2>&1 || die "no systemd unit $unit (--unit)"

if [[ -z "${RELAY_UPDATE_DETACHED:-}" ]]; then
  if [[ -z "$health" ]]; then
    derive_health
    echo "update.sh: health check at $health"
    args+=(--health "$health")
  fi
  self="$(readlink -f "${BASH_SOURCE[0]}")"
  new="$(readlink -f "$new")"
  for i in "${!args[@]}"; do
    if [[ "${args[$i]}" == --new ]]; then args[i + 1]="$new"; fi
  done
  pipe=(--pipe)
  if ! grep -q -- --pipe <<<"$(systemd-run --help 2>/dev/null)"; then
    pipe=() # systemd before 235: the output goes to the journal only
    echo "update.sh: this systemd has no --pipe: the output is in journalctl -u agent-mesh-relay-update-*" >&2
  fi
  run_env=(--setenv RELAY_UPDATE_DETACHED=1)
  if [[ -n "$health_insecure" ]]; then run_env+=(--setenv RELAY_UPDATE_INSECURE=1); fi
  exec systemd-run --quiet --wait "${pipe[@]}" --collect --unit "agent-mesh-relay-update-$(date +%s)-$$" \
    "${run_env[@]}" -- /usr/bin/env bash "$self" "${args[@]}"
fi

echo "$sum  $new" | sha256sum -c --quiet - || die "$new does not have SHA-256 $sum"
"$new" --gen-token >/dev/null || die "$new does not run on this host (another architecture?)"

healthy() {
  local i
  local -a k=()
  if [[ -n "$health_insecure" ]]; then k=(-k); fi
  for ((i = 0; i < wait; i++)); do
    if systemctl is-active --quiet "$unit" && curl -fsS "${k[@]}" --max-time 3 -o /dev/null "$health"; then
      return 0
    fi
    sleep 1
  done
  return 1
}

install -m 0755 "$new" "$bin.new"
# A rollback run (--new is $bin.bak) keeps the binary it replaces apart, so $bin.bak stays what it installs.
bak="$bin.bak"
if [[ "$new" -ef "$bin.bak" ]]; then bak="$bin.prev"; fi
cp -p "$bin" "$bak"
mv -f "$bin.new" "$bin"
# A restart that fails (the unit does not start, a start limit) rolls back like a failed health check.
if systemctl restart "$unit" && healthy; then
  echo "update.sh: $unit runs the new binary and $health answers; the previous one is $bak"
  exit 0
fi

echo "update.sh: $unit did not answer at $health within ${wait}s: rolling back to $bak" >&2
journalctl -u "$unit" -n 20 --no-pager >&2 || true
cp -p "$bak" "$bin.new"
mv -f "$bin.new" "$bin"
if systemctl restart "$unit" && healthy; then
  echo "update.sh: rolled back; $unit answers again with the previous binary" >&2
else
  echo "update.sh: rolled back, but $unit still does not answer: log in with the break-glass key (mesh ssh --break-glass)" >&2
fi
exit 1
