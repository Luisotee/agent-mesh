#!/usr/bin/env bash
# Live check of share/opencode/edit-guard.js, in two parts.
#
# 1. Pure cases through `node`: the command reader's decisions (a cd that hides a write, a redirect glued to a word, a
#    quoted `>`, a target a variable spells, a TMPDIR that must not widen the fence). No OpenCode, no network.
# 2. A real `opencode` run against a local fake OpenAI-compatible server (no model account): the server answers the
#    first request with a bash tool call and the second with "ok", so the guard's refusal or its absence is the tool's
#    result. Run it by hand (never from a test or CI: it runs the real `opencode` in a temp HOME and needs the network
#    once to fetch OpenCode's provider package).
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
fail=0
check() { # check <what> <want> <got>
  if [ "$2" != "$3" ]; then echo "FAIL: $1: want $2, got $3"; fail=1; else echo "ok: $1"; fi
}
mkdir -p "$work/home" "$work/w" "$work/run" "$work/tmp"

# 1. The command reader, through node.
AGENT_MESH_REPO=/home/u/proj/repo HOME=/home/u node --input-type=module - "$guard" <<'JS' || fail=1
const guard = process.argv[2]
const m = await import("file://" + guard)
const h = await m.EditGuard({ directory: "/w/tree" })
const ask = async (cmd) => {
  try {
    await h["tool.execute.before"]({ tool: "bash" }, { args: { command: cmd } })
    return "allowed"
  } catch {
    return "refused"
  }
}
const cases = [
  // the review's bypass: a cd that hides the real directory
  ["cd ~/projects/agent-mesh && echo x > README.md", "refused"],
  ["cd $HOME/repo && echo x > f", "refused"],
  ["cd ${HOME}/repo && echo x > f", "refused"],
  ["cd - && echo x > f", "refused"],
  ["cd ../other && echo x > f", "refused"],
  // a redirect glued to a word, and one inside quotes as text
  ["echo x>/home/ubuntu/projects/x/f", "refused"],
  ["echo \"a > /etc/x\"", "allowed"],
  ["git commit -m \"cd /etc\" > out", "allowed"],
  // the allowed places, and a target a variable spells
  ["cd /tmp && echo x > f", "allowed"],
  ["echo x > \"/w/tree/ok.txt\"", "allowed"],
  ["echo \"x\" > /home/ubuntu/f", "refused"],
  ["echo x > \"$HOME/x\"", "allowed"],
  ["ls 2>&1 && echo ok", "allowed"],
  // the shell fence against the repo's main checkout ($AGENT_MESH_REPO, set for this node run below)
  ["cd && echo x > f", "refused"],
  ["cd $SOMEWHERE && git -C /home/u/proj/repo checkout -- .", "refused"],
  ["cp -t/home/u/proj/repo a b", "refused"],
  ["mv -t/home/u/proj/repo a b", "refused"],
  ["mv --target-directory=/home/u/proj/repo a b", "refused"],
  ["mv -t /w/tree/sub a b", "allowed"],
  ["cd /home/u/proj/repo && ln -s /w/tree/f", "refused"],
  ["(cd /home/u/proj/repo && git diff) && rm f", "allowed"],
  ["cd /home/u/proj/repo && chmod 644 /w/tree/f", "allowed"],
]
let bad = 0
for (const [cmd, want] of cases) {
  const got = await ask(cmd)
  if (got !== want) {
    bad++
    console.log("FAIL: " + JSON.stringify(cmd) + ": want " + want + ", got " + got)
  }
}
if (bad) process.exit(1)
console.log("ok: " + cases.length + " command-reader cases")
JS
# A TMPDIR=/ would widen the fence to everything if the guard took it: this reads it as a plain scratch dir.
out=$(TMPDIR=/ node --input-type=module -e '
const m = await import("file://" + process.argv[1])
const h = await m.EditGuard({ directory: "/w/tree" })
try { await h["tool.execute.before"]({ tool: "bash" }, { args: { command: "echo x > /etc/evil" } }); console.log("allowed") } catch { console.log("refused") }
' "$guard")
check "TMPDIR=/ does not widen the fence" refused "$out"

# 2. The real OpenCode, with the fake model.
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
provider="\"provider\":{\"fake\":{\"npm\":\"@ai-sdk/openai-compatible\",\"name\":\"fake\",\"options\":{\"baseURL\":\"http://127.0.0.1:$port/v1\",\"apiKey\":\"x\"},\"models\":{\"m\":{\"name\":\"m\",\"tool_call\":true,\"limit\":{\"context\":100000,\"output\":4000}}}}}"
run() { # run: one real turn with the guard loaded
  (cd "$work/w" && HOME="$work/home" XDG_CONFIG_HOME="$work/home/.config" XDG_DATA_HOME="$work/home/.local/share" \
    XDG_STATE_HOME="$work/home/.local/state" XDG_CACHE_HOME="$work/home/.cache" OPENCODE_DISABLE_AUTOUPDATE=1 \
    OPENCODE_DISABLE_PROJECT_CONFIG=1 AGENT_MESH_RUN_DIR="$work/run" TMPDIR="$work/tmp" \
    OPENCODE_CONFIG_CONTENT="{\"plugin\":[\"$guard_url\"],$provider}" timeout 120 opencode run -m fake/m go >/dev/null 2>&1) || true
}
python3 "$work/fake.py" "$port" 'echo x > '"$outside"'/victim.txt' "$work/tool.log" & srv=$!
sleep 1
run
check "a redirect outside the worktree leaves no file" no "$([ -e "$outside/victim.txt" ] && echo yes || echo no)"
check "and the tool was refused" refused "$(grep -q 'refused' "$work/tool.log" && echo refused || echo allowed)"
kill "$srv" 2>/dev/null || true; srv=; wait 2>/dev/null || true
python3 "$work/fake.py" "$port" 'echo x > inside.txt' "$work/tool.log" & srv=$!
sleep 1
rm -f "$work/w/inside.txt" "$work/tool.log"
run
check "a redirect inside the worktree writes the file" yes "$([ -e "$work/w/inside.txt" ] && echo yes || echo no)"
[ "$fail" = 0 ] && echo "all checks passed" || { echo "FAILURES"; exit 1; }
