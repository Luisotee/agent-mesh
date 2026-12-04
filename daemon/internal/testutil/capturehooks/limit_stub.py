#!/usr/bin/env python3
"""A local stand-in for the Anthropic API that answers every request with an HTTP 429: a subscription usage limit (the
unified rate-limit headers Claude Code reads, for the window the mode file names: `five_hour` or `seven_day`) or, for the
mode `capacity`, a plain rate-limit error with no such headers. The mode is read from a file at each request, so the
driver can change it between turns. It never logs a header or a body. For scripts/capture-claude-limit.sh.

    limit_stub.py <port> <mode file>
"""
import json, sys, time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

MODE_FILE = sys.argv[2]


def mode():
    try:
        return open(MODE_FILE).read().strip() or "five_hour"
    except OSError:
        return "five_hour"

class H(BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def do_GET(self):
        self.send_response(404); self.end_headers()
    def do_POST(self):
        n = int(self.headers.get("content-length") or 0)
        self.rfile.read(n)
        if not self.path.startswith("/v1/messages"):
            self.send_response(404); self.end_headers(); return
        reset = int(time.time()) + 3 * 3600
        body = json.dumps({"type": "error", "error": {"type": "rate_limit_error", "message": "Number of request tokens has exceeded your per-minute rate limit"}}).encode()
        CLAIM = mode()
        self.send_response(429)
        if CLAIM == "capacity":
            for k, v in {"content-type": "application/json", "content-length": str(len(body))}.items():
                self.send_header(k, v)
            self.end_headers(); self.wfile.write(body); return
        for k, v in {
            "content-type": "application/json",
            "anthropic-ratelimit-unified-status": "rejected",
            "anthropic-ratelimit-unified-representative-claim": CLAIM,
            "anthropic-ratelimit-unified-reset": str(reset),
            f"anthropic-ratelimit-unified-{CLAIM.replace('_','-')}-status": "rejected",
            f"anthropic-ratelimit-unified-{CLAIM.replace('_','-')}-reset": str(reset),
            f"anthropic-ratelimit-unified-{CLAIM.replace('_','-')}-utilization": "1.0",
            "anthropic-ratelimit-unified-overage-status": "rejected",
            "anthropic-ratelimit-unified-overage-disabled-reason": "org_level_disabled",
            "retry-after": "10800",
        }.items():
            self.send_header(k, v)
        self.send_header("content-length", str(len(body)))
        self.end_headers(); self.wfile.write(body)

ThreadingHTTPServer(("127.0.0.1", int(sys.argv[1])), H).serve_forever()
