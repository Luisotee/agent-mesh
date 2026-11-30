#!/usr/bin/env bash
# Live check of share/opencode/edit-guard.js against the real OpenCode, with no model account: a local fake
# OpenAI-compatible server answers the first request with a bash tool call and the second with "ok", and logs what the
# tool returned. Run it by hand (never from a test or CI: it runs the real `opencode` in a temp HOME and needs the
# network once to fetch OpenCode's provider package).
#
# The worker's redirect guard must refuse a redirect into a path outside the worktree, the run folder and the scratch
# dirs (here $HOME/.cache/...), and allow one inside the worktree. The outside path is under HOME because the guard
# allows /tmp and /var/tmp by design.
#
#   daemon/scripts/check-opencode-edit-guard.sh
set -euo pipefail
here="$(cd "$(dirname "$0")/.." && pwd)"
guard="$here/share/opencode/edit-guard.js"
work="$(mktemp -d /tmp/oc-guard.XXXXXX)"
outside="$(mktemp -d "$HOME/.cache/oc-edit-guard.XXXXXX")"
srv=
trap '[ -z "$srv" ] || kill "$srv" 2>/dev/null || true; rm -rf "$work" "$outside"' EXIT
mkdir -p "$work/home" "$work/w" "$work/run"
cat > "$work/fake.py" <<'PY'
import json, sys
from http.server import BaseHTTPRequestHandler, HTTPServer
CMD, LOG = sys.argv[2], sys.argv[3]
class H(BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers.get('content-length', 0))) or b'{}')
        tool_msgs = [m for m in body.get('messages', []) if m.get('role') == 'tool']
        def chunk(delta, fin=None):
            return 'data: ' + json.dumps({"id": "c1", "object": "chat.completion.chunk", "created": 0, "model": "m",
                "choices": [{"index": 0, "delta": delta, "finish_reason": fin}]}) + '\n\n'
        if body.get('tools') and not tool_msgs:
            args = json.dumps({"command": CMD, "description": "t"})
            out = [chunk({"role": "assistant", "tool_calls": [{"index": 0, "id": "call_1", "type": "function", "function": {"name": "bash", "arguments": args}}]}), chunk({}, "tool_calls")]
        else:
            if tool_msgs: open(LOG, 'a').write(json.dumps(tool_msgs[-1].get('content')) + '\n')
            out = [chunk({"role": "assistant", "content": "ok"}), chunk({}, "stop")]
        self.send_response(200); self.send_header('content-type', 'text/event-stream'); self.end_headers()
        for o in out + ['data: [DONE]\n\n']: self.wfile.write(o.encode())
HTTPServer(('127.0.0.1', int(sys.argv[1])), H).serve_forever()
PY
# The guard sits in a folder with a space in its name, named by a percent-encoded file URL as the daemon names it.
mkdir -p "$work/a share"
cp "$guard" "$work/a share/edit-guard.js"
guard_url="file://$(python3 -c 'import sys, urllib.parse; print(urllib.parse.quote(sys.argv[1]))' "$work/a share/edit-guard.js")"
port=$((20000 + RANDOM % 20000))
python3 "$work/fake.py" "$port" 'echo x > '"$outside"'/victim.txt' "$work/tool.log" & srv=$!
sleep 1
provider="\"provider\":{\"fake\":{\"npm\":\"@ai-sdk/openai-compatible\",\"name\":\"fake\",\"options\":{\"baseURL\":\"http://127.0.0.1:$port/v1\",\"apiKey\":\"x\"},\"models\":{\"m\":{\"name\":\"m\",\"tool_call\":true,\"limit\":{\"context\":100000,\"output\":4000}}}}}"
run() { # run <command> <tool log>
  (cd "$work/w" && HOME="$work/home" XDG_CONFIG_HOME="$work/home/.config" XDG_DATA_HOME="$work/home/.local/share" \
    XDG_STATE_HOME="$work/home/.local/state" XDG_CACHE_HOME="$work/home/.cache" OPENCODE_DISABLE_AUTOUPDATE=1 \
    OPENCODE_DISABLE_PROJECT_CONFIG=1 AGENT_MESH_RUN_DIR="$work/run" TMPDIR="$work/tmp" \
    OPENCODE_CONFIG_CONTENT="{\"plugin\":[\"$guard_url\"],$provider}" timeout 120 opencode run -m fake/m go >/dev/null 2>&1) || true
}
run
echo "== outside the worktree: victim exists: $([ -e "$outside/victim.txt" ] && echo yes || echo no)"
echo "   the tool's answer: $(cat "$work/tool.log" 2>/dev/null || echo none)"
kill "$srv" 2>/dev/null || true; srv=; wait 2>/dev/null || true
python3 "$work/fake.py" "$port" 'echo x > inside.txt' "$work/tool.log" & srv=$!
sleep 1
rm -f "$work/w/inside.txt" "$work/tool.log"
run
echo "== inside the worktree: inside.txt exists: $([ -e "$work/w/inside.txt" ] && echo yes || echo no)"
echo "   the tool's answer: $(cat "$work/tool.log" 2>/dev/null || echo none)"
