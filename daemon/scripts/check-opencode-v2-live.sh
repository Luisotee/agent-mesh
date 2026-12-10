#!/usr/bin/env bash
# A live check of the OpenCode 2 line, by hand (no check or test runs it): installs `@opencode/cli` into a folder of its
# own, starts a dev meshd (its own state dir, HOME and XDG dirs) and a fake OpenAI-compatible model, launches a V2 worker
# and asserts what the port promises: the worker goes idle, a doorbell is taken while a human draft stays in the box (the
# native prompt), an interrupt stops a slow turn, a `provider.go-limit` reply makes the agent LIMITED, a shell `pkill` is
# refused by the guard, and `mesh cost` reads its tokens. It never touches the user's OpenCode (its install, config,
# data or the default service port): every path is asserted to be under the lab folder first.
#
#   daemon/scripts/check-opencode-v2-live.sh [version]        # default 2.4.4; needs node/npm, python3, go on PATH
#   KEEP=1 daemon/scripts/check-opencode-v2-live.sh           # keep the lab folders (about 1 GB under /tmp) to look around
#
# What it can't do is a real Go limit or the Go meter's key (they need the user's Go key and a Go window that is not at
# its limit: `TODO.md`, "OpenCode 2, live Go check").
set -euo pipefail
version="${1:-2.4.4}"
here="$(cd "$(dirname "$0")/.." && pwd)"
export PATH="$PATH:$HOME/.local/go/bin"
lab="$(mktemp -d /tmp/oc2lab.XXXXXX)"
state="$(mktemp -d /tmp/oc2s.XXXXXX)"   # short: a unix socket path holds about 107 bytes
pids=()
cleanup() {
  for p in "${pids[@]}"; do kill "$p" 2>/dev/null || true; done   # only PIDs this script started
  # OpenCode 2's shared background service (fixed port 49374) that a lab command started, found by its HOME
  for p in $(ss -ltnp 2>/dev/null | grep ':49374 ' | grep -o 'pid=[0-9]*' | cut -d= -f2); do
    tr '\0' '\n' < "/proc/$p/environ" 2>/dev/null | grep -x "HOME=$lab/home" >/dev/null && kill "$p" 2>/dev/null || true
  done
  sleep 1
  if [[ "${KEEP:-0}" == 1 ]]; then
    echo "lab kept at $lab and $state"
  else
    chmod -R u+w "$lab" "$state" 2>/dev/null || true   # Go's module cache is read-only
    rm -rf "$lab" "$state"
  fi
}
trap cleanup EXIT
mkdir -p "$lab"/{home,xdg/config,xdg/data,xdg/cache,xdg/state,bins,repo}
# built with the real HOME (Go's module and build caches live there), before the lab's takes over
(cd "$here" && go build -o "$lab/bins/" ./cmd/meshd ./cmd/mesh ./cmd/mesh-term ./internal/testutil/screendump)
export HOME="$lab/home" XDG_CONFIG_HOME="$lab/xdg/config" XDG_DATA_HOME="$lab/xdg/data" \
  XDG_CACHE_HOME="$lab/xdg/cache" XDG_STATE_HOME="$lab/xdg/state" OPENCODE_DISABLE_AUTOUPDATE=1
npm install --silent --no-audit --no-fund --prefix "$lab/npm" "@opencode/cli@$version" >/dev/null
export PATH="$lab/npm/node_modules/.bin:$lab/bins:$PATH"
oc="$lab/npm/node_modules/.bin/opencode"
[[ "$(command -v opencode)" == "$oc" ]] || { echo "FAIL: opencode on PATH is not the lab's"; exit 1; }
for dir in data config cache state; do
  line="$(cd "$lab/repo" && opencode debug paths | awk -v d="$dir" '$1==d {print $2}')"
  [[ "$line" == "$lab"/* ]] || { echo "FAIL: OpenCode's $dir path $line is outside the lab"; exit 1; }
done
echo "ok: OpenCode $(opencode --version) runs only under $lab"
# the default shared service of OpenCode 2 listens on a fixed port: a lab one must never be left behind
ss -ltnp 2>/dev/null | grep ':49374 ' >/dev/null && echo "note: something already listens on 49374 (not started by this script, left alone)"

# a fake model: replies "ok from fake"; `SLOW` streams for 40 s, `LIMIT` answers with Go's usage-limit error,
# `TOOL <name> <json>` calls a tool
cat > "$lab/fake.py" <<'PY'
import json, re, sys, time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
class H(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    def log_message(self, *a): pass
    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers.get("content-length", 0))) or b"{}")
        msgs = body.get("messages", [])
        users = [m for m in msgs if m.get("role") == "user"]
        last = json.dumps(users[-1].get("content")) if users else ""
        tools = [m for m in msgs if m.get("role") == "tool"]
        def chunk(delta, fin=None, usage=None):
            d = {"id": "c1", "object": "chat.completion.chunk", "created": 0, "model": "m", "choices": [{"index": 0, "delta": delta, "finish_reason": fin}]}
            if usage: d["usage"] = usage
            return "data: " + json.dumps(d) + "\n\n"
        if "LIMIT" in last and not tools:
            b = json.dumps({"type": "error", "error": {"type": "GoUsageLimitError", "message": "Subscription quota exceeded. Retry in 5 hours."}}).encode()
            self.send_response(429); self.send_header("content-type", "application/json"); self.send_header("content-length", str(len(b))); self.end_headers(); self.wfile.write(b); return
        self.send_response(200); self.send_header("content-type", "text/event-stream"); self.send_header("transfer-encoding", "chunked"); self.end_headers()
        def w(s):
            b = s.encode(); self.wfile.write(("%x\r\n" % len(b)).encode() + b + b"\r\n"); self.wfile.flush()
        if "SLOW" in last and not tools:
            w(chunk({"role": "assistant", "content": "thinking "}))
            for _ in range(40): time.sleep(1); w(chunk({"content": "."}))
            w(chunk({}, "stop")); w("data: [DONE]\n\n"); self.wfile.write(b"0\r\n\r\n"); return
        m = re.search(r"TOOL (\w+) (\{.*?\})(?: |\\\"|$)", last.replace('\\"', '"'))
        if m and not tools:
            for o in [chunk({"role": "assistant", "tool_calls": [{"index": 0, "id": "call_1", "type": "function", "function": {"name": m.group(1), "arguments": m.group(2)}}]}), chunk({}, "tool_calls", {"prompt_tokens": 20, "completion_tokens": 5, "total_tokens": 25})]: w(o)
        else:
            for o in [chunk({"role": "assistant", "content": "ok from fake"}), chunk({}, "stop", {"prompt_tokens": 11, "completion_tokens": 3, "total_tokens": 14})]: w(o)
        w("data: [DONE]\n\n"); self.wfile.write(b"0\r\n\r\n")
ThreadingHTTPServer(("127.0.0.1", int(sys.argv[1])), H).serve_forever()
PY
port="$(python3 -c 'import socket;s=socket.socket();s.bind(("127.0.0.1",0));print(s.getsockname()[1])')"
python3 "$lab/fake.py" "$port" >/dev/null 2>&1 & pids+=($!)
cat > "$lab/prov.json" <<EOF
{"provider":{"fake":{"npm":"@ai-sdk/openai-compatible","name":"fake","options":{"baseURL":"http://127.0.0.1:$port/v1","apiKey":"x"},"models":{"m":{"name":"m","tool_call":true,"limit":{"context":100000,"output":4000}}}}}}
EOF

git -C "$lab/repo" init -q -b main && git -C "$lab/repo" -c user.name=t -c user.email=t@t commit -q --allow-empty -m init
"$lab/bins/meshd" --state "$state" --term-launch detached --term-binary "$lab/bins/mesh-term" --mesh "$lab/bins/mesh" \
  --share "$here/share" --max-lifetime 40m --cli "opencode=$oc" --agent-env "OPENCODE_CONFIG=$lab/prov.json" --no-login-path \
  >"$lab/meshd.log" 2>&1 & pids+=($!)
sleep 5
m() { env -i HOME="$HOME" PATH="$lab/bins:/usr/bin:/bin" AGENT_MESH_STATE="$state" "$lab/bins/mesh" "$@"; }
jq1() { python3 -c "import sys,json;d=json.load(sys.stdin);print($1)"; }
fail=0
check() { if [[ "$2" == "$3" ]]; then echo "ok: $1"; else echo "FAIL: $1 (got '$2', want '$3')"; fail=1; fi; }
state_of() { m agent --agent "$1" | jq1 'd["agent"]["state"]'; }
newagent() { # newagent <slug> <role>: prints the id once the agent is idle
  m spawn --run-id "$run" --repo "$lab/repo" --slug "$1" --kind opencode --role "${2:-worker}" --model fake/m >/dev/null
  sleep 12
  m agents --run-id "$run" | jq1 "[a['id'] for a in d['agents'] if a['name']=='repo-$1'][0]"
}
run="$(m start-run --title v2live | jq1 'd["run"]["id"]')"

w="$(newagent w1)"
check "a V2 worker goes idle after launch" "$(state_of "$w")" AGENT_STATE_IDLE
m send --to "$w" --type info --body hi >/dev/null; sleep 12
check "the first doorbell (typed) is answered" "$(state_of "$w")" AGENT_STATE_IDLE
term="$(m agent --agent "$w" | jq1 'd["agent"]["terminalId"]')"
env -i HOME="$HOME" PATH=/usr/bin:/bin AGENT_MESH_STATE="$state" "$lab/bins/screendump" -term "$state/term" -id "$term" -profile opencode -write 'my draft' >/dev/null
m send --to "$w" --type info --body "over a draft" >/dev/null; sleep 8
box="$(env -i HOME="$HOME" PATH=/usr/bin:/bin "$lab/bins/screendump" -term "$state/term" -id "$term" -profile opencode | tail -1)"
check "a doorbell goes in natively and the human's draft stays" "${box#*: }" 'typed "my draft"'
env -i HOME="$HOME" PATH=/usr/bin:/bin "$lab/bins/screendump" -term "$state/term" -id "$term" -profile opencode -write '\x15' >/dev/null

s="$(newagent w2)"
m prompt --agent "$s" --text "SLOW " >/dev/null; sleep 5
check "a slow turn is WORKING" "$(state_of "$s")" AGENT_STATE_WORKING
m interrupt --agent "$s" >/dev/null; sleep 2
check "an interrupt (through the plugin, no Esc) ends it" "$(state_of "$s")" AGENT_STATE_IDLE

l="$(newagent w3)"
m prompt --agent "$l" --text "LIMIT " >/dev/null; sleep 10
check "a provider.go-limit reply makes the agent LIMITED" "$(state_of "$l")" AGENT_STATE_LIMITED

k="$(newagent w4)"
m prompt --agent "$k" --text 'TOOL shell {"command":"pkill -f nothing"} ' >/dev/null; sleep 10
refused="$(python3 - "$XDG_DATA_HOME/opencode/opencode.db" <<'PY'
import sqlite3, sys
c = sqlite3.connect("file:%s?mode=ro" % sys.argv[1], uri=True)
r = c.execute("select data from session_part where data like '%pkill -f nothing%' order by time_created desc limit 1").fetchone()
print("refused" if r and "agent-mesh: refused, a kill by pattern" in r[0] else "not refused")
PY
)"
check "the kill guard refuses a pkill in the V2 shell tool" "$refused" refused

check "mesh cost reads the V2 database" "$(m cost --run-id "$run" | grep -c '^opencode  ')" 1
[[ "$fail" == 0 ]] && echo "all OpenCode 2 checks passed" || { echo "some OpenCode 2 checks FAILED"; exit 1; }
