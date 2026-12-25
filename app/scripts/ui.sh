#!/usr/bin/env bash
# Drives the app on a hidden screen against a throwaway daemon with fake agents, to look at a change.
# Not part of any check. Needs Go and Docker (the `agent-mesh-gpui` image: Xvfb, openbox, Vulkan in
# software).
#
#   ui.sh start [WIDTHxHEIGHT]   build and start (default 1440x900)
#   ui.sh do 'COMMAND' ...       GPUI Kit driver commands, one reply each:
#                                  find role:button     list elements by accessible name
#                                  click "label:New lead" · click 40 80 · key ctrl-k · type hello
#                                  scroll 700 400 0 -300 · resize 1120 720 · wait 500
#   ui.sh shot FILE.png          screenshot of the whole screen
#   ui.sh mesh ARGS...           the `mesh` CLI against the throwaway daemon (to make agents)
#   ui.sh seed                   two sample projects with a few leads
#   ui.sh log                    the app's and the daemon's output
#   ui.sh stop
#
# AGENT_MESH_UI_PROFILE=release runs a release build (to measure CPU and memory).
# AGENT_MESH_APP_FPS sets the rate of the app's motion, to compare CPU.
# AGENT_MESH_UI_CLIS=1 adds a fake Antigravity and OpenCode to the fake Claude Code.
# AGENT_MESH_UI_SCALE=2 draws every point as 2x2 pixels, for sharp pictures.
# AGENT_MESH_UI_LISTEN=127.0.0.1:47931 lets a phone pair with the throwaway daemon (`adb reverse`).
# AGENT_MESH_UI_NAME separates two sessions on one machine. The user's own state is never touched.
set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
app="$(dirname "$here")"
root="$(dirname "$app")"
name="${AGENT_MESH_UI_NAME:-default}"
profile="${AGENT_MESH_UI_PROFILE:-debug}"
session="${XDG_CACHE_HOME:-$HOME/.cache}/agent-mesh-app-ui/$name"
target="${CARGO_TARGET_DIR:-$HOME/.cache/agent-mesh-app-target}"
container="agent-mesh-ui-$name"
image="${AGENT_MESH_APP_IMAGE:-agent-mesh-gpui}"
# The containers share the machine's network, and with it the X servers' sockets: a display of its own for each session.
display=99
[ "$name" = default ] || display=$((100 + $(cksum <<<"$name" | cut -d' ' -f1) % 900))

die() { echo "ui.sh: $*" >&2; exit 1; }
dir() { [ -f "$session" ] || die "not started (ui.sh start)"; cat "$session"; }

# The pids that run a program of the sample's own folder ($1): its daemon, the terminal host, which
# outlives the daemon on purpose, and the fake agents the host started.
running_of() {
  local p exe
  for p in /proc/[0-9]*; do
    exe="$(readlink "$p/exe" 2>/dev/null)" || continue
    case "$exe" in "$1/bin/"*) echo "${p#/proc/}" ;; esac
  done
}

# Asked to end first, so that the terminal host hangs up its agents; what is left after 5 s is killed.
end_sample() {
  local i pids
  for i in $(seq 50); do
    pids="$(running_of "$1")"
    [ -n "$pids" ] || return 0
    # shellcheck disable=SC2086 # one word a pid
    [ "$i" != 1 ] || kill $pids 2>/dev/null || true
    sleep 0.1
  done
  # shellcheck disable=SC2086
  kill -KILL $pids 2>/dev/null || true
}

stop() {
  docker rm -f "$container" >/dev/null 2>&1 || true
  if [ -f "$session" ]; then
    d="$(cat "$session")"
    end_sample "$d"
    rm -rf "$d" "$session"
  fi
}

start() {
  size="${1:-1440x900}" scale="${AGENT_MESH_UI_SCALE:-1}"
  stop
  # AGENT_MESH_UI_NOBUILD=1 runs the binary that is already built.
  features=driver
  flags=()
  if [ "$profile" = release ]; then
    features=driver,gpui-kit/driver-in-release
    flags=(--release)
  fi
  [ -n "${AGENT_MESH_UI_NOBUILD:-}" ] || "$here/cargo.sh" build "${flags[@]}" --features "$features" -p agent-mesh-app
  mkdir -p "$(dirname "$session")"
  # A start that fails or is interrupted leaves nothing running.
  trap 'exit 130' INT TERM HUP
  trap stop EXIT
  # A unix socket path holds about 107 bytes, so the state dir is short: an agent's own short folder, which goes with the agent.
  # By the marker the daemon removes one that was forgotten elsewhere.
  d="$(mktemp -d "${AGENT_MESH_SHORT_TMP:-/tmp}/amui.XXXXXX")"
  touch "$d/.shortdir"
  echo "$d" >"$session"
  mkdir -p "$d/bin" "$d/state" "$d/home" "$d/run"
  # Agents are told where their protocol is, and a picture may show it: a path that names nobody.
  cp -R "$root/daemon/share" "$d/share"
  chmod 700 "$d" "$d/run"
  (cd "$root/daemon" && go build -o "$d/bin/" ./cmd/meshd ./cmd/mesh ./cmd/mesh-term &&
    go build -o "$d/bin/claude" ./internal/testutil/fakeclaude)
  clis=(--cli "claude=$d/bin/claude")
  if [ -n "${AGENT_MESH_UI_CLIS:-}" ]; then
    (cd "$root/daemon" && go build -o "$d/bin/agy" ./internal/testutil/fakeagy && go build -o "$d/bin/opencode" ./internal/testutil/fakeopencode)
    clis+=(--cli "agy=$d/bin/agy" --cli "opencode=$d/bin/opencode")
  fi
  env -i PATH="$d/bin:/usr/bin:/bin" HOME="$d/home" TMPDIR="$d/run" \
    "$d/bin/meshd" --state "$d/state" --no-login-path "${clis[@]}" \
    --share "$d/share" --agent-env FAKECLAUDE_BOX=1 --agent-env FAKECLAUDE_TRANSCRIPT=1 --agent-env FAKECLAUDE_ESC=1 --agent-env FAKECLI_BUSY=1 \
    ${AGENT_MESH_UI_LISTEN:+--listen "$AGENT_MESH_UI_LISTEN"} \
    --relay-url http://127.0.0.1:1 --relay-tcp 127.0.0.1:1 >"$d/meshd.log" 2>&1 &
  echo $! >"$d/meshd.pid" # to end it by hand and see the app reconnect

  # AGENT_MESH_UI_FIRST=1: the app as on its first start, with no host given.
  fixed="AGENT_MESH_APP_STATE=$d/state"
  [ -z "${AGENT_MESH_UI_FIRST:-}" ] || fixed=
  # The app draws its own title bar: no second one from the window manager.
  cat >"$d/openbox.xml" <<'XML'
<?xml version="1.0" encoding="UTF-8"?>
<openbox_config xmlns="http://openbox.org/3.4/rc">
  <applications><application class="*"><decor>no</decor></application></applications>
</openbox_config>
XML
  cat >"$d/screen.sh" <<EOF
#!/bin/sh
export DISPLAY=:$display XDG_RUNTIME_DIR=$d/run
Xvfb :$display -screen 0 $((${size%x*} * scale))x$((${size#*x} * scale))x24 -nolisten tcp -nolisten local >$d/xvfb.log 2>&1 &
i=0; while [ ! -e /tmp/.X11-unix/X$display ] && [ \$i -lt 50 ]; do sleep 0.1; i=\$((i+1)); done
openbox --config-file $d/openbox.xml >$d/openbox.log 2>&1 &
# A window mapped before the window manager is ready can stay unmapped.
i=0; while ! xdotool getactivewindow >/dev/null 2>&1 && [ \$i -lt 20 ]; do sleep 0.1; i=\$((i+1)); done
# At a known place, so that a tray or a notification service can be run on it from outside.
dbus-daemon --session --fork --address=unix:path=$d/run/bus >$d/dbus.log 2>&1
exec env DBUS_SESSION_BUS_ADDRESS=unix:path=$d/run/bus GPUI_KIT_DRIVER=socket:$d/driver.sock GPUI_KIT_DRIVER_SIZE=$size \
  GPUI_X11_SCALE_FACTOR=$scale GPUI_KIT_DRIVER_FOREGROUND=1 $fixed AGENT_MESH_APP_DATA=$d/home/app ${AGENT_MESH_APP_FPS:+AGENT_MESH_APP_FPS=$AGENT_MESH_APP_FPS} \
  $target/$profile/agent-mesh-app >$d/app.log 2>&1
EOF
  chmod +x "$d/screen.sh"
  # A debug build reads GPUI Kit's icons from the cargo registry, so the container needs it.
  docker run -d --name "$container" --init --user "$(id -u):$(id -g)" --network host \
    -e HOME="$d/home" -v /usr/share/fonts:/usr/local/share/fonts:ro \
    -v "$d:$d" -v "$target:$target:ro" \
    -v "${CARGO_HOME:-$HOME/.cargo}/registry:${CARGO_HOME:-$HOME/.cargo}/registry:ro" "$image" "$d/screen.sh" >/dev/null
  i=0
  while [ ! -S "$d/driver.sock" ]; do
    sleep 0.2
    i=$((i + 1))
    if [ $i -gt 150 ] || [ -z "$(docker ps -q -f "name=$container")" ]; then
      cat "$d/app.log" >&2
      die "the app did not start"
    fi
  done
  trap - EXIT INT TERM HUP
  echo "started: $d"
}

drive() {
  d="$(dir)"
  printf '%s\n' "$@" | docker exec -i "$container" python3 -I -c '
import socket, sys
s = socket.socket(socket.AF_UNIX)
s.settimeout(60)
s.connect(sys.argv[1])
f = s.makefile("rw")
failed = False
for line in sys.stdin:
    f.write(line)
    f.flush()
    reply = f.readline()
    failed = failed or reply.startswith("{\"ok\":false")
    sys.stdout.write(reply)
sys.exit(1 if failed else 0)
' "$d/driver.sock"
}

shot() {
  d="$(dir)"
  [ -n "${1:-}" ] || die "shot FILE.png"
  docker exec -e "DISPLAY=:$display" "$container" import -window root "$d/shot.png"
  cp "$d/shot.png" "$1"
}

cmd="${1:-}"
[ $# -gt 0 ] && shift
# The throwaway daemon's CLI, with none of the caller's environment (an agent's own token would be refused).
mesh_of() {
  d="$1"
  shift
  env -i PATH="$d/bin:/usr/bin:/bin" HOME="$d/home" "$d/bin/mesh" --state "$d/state" "$@"
}

seed() {
  d="$(dir)"
  n=0
  for repo in web-shop weather-api; do
    git init -q -b main "$d/home/$repo"
    git -C "$d/home/$repo" -c user.name=dev -c user.email=dev@example.com commit -q --allow-empty -m init
  done
  for spec in "web-shop:Faster checkout page" "web-shop:Fix the search filters" "weather-api:Add hourly forecasts"; do
    repo="${spec%%:*}"
    title="${spec#*:}"
    n=$((n + 1))
    run="$(mesh_of "$d" start-run --title "$title" |
      python3 -I -c 'import json,sys; d=json.load(sys.stdin); print(d.get("run", d)["id"])')"
    mesh_of "$d" spawn --run-id "$run" --repo "$d/home/$repo" --role root --slug "lead-$n" \
      --kind claude --task "$title" >/dev/null
  done
}

case "$cmd" in
start) start "$@" ;;
do) drive "$@" ;;
shot) shot "$@" ;;
mesh)
  mesh_of "$(dir)" "$@"
  ;;
log)
  d="$(dir)"
  tail -n 40 "$d/app.log" "$d/meshd.log"
  ;;
seed) seed ;;
stop)
  trap '' INT TERM HUP
  stop
  ;;
*) die "start|do|shot|mesh|log|stop" ;;
esac
