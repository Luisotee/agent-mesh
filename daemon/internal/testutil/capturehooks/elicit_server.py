#!/usr/bin/env python3
"""A stdio MCP server with one tool, `ask_name`, that asks the client for a name with an elicitation request
(MCP `elicitation/create`). It exists for scripts/capture-claude-cases.sh: Claude Code then shows its elicitation
dialog and fires its Notification and Elicitation hooks. Standard library only."""
import json
import sys


def send(obj):
    sys.stdout.write(json.dumps(obj) + "\n")
    sys.stdout.flush()


def read():
    line = sys.stdin.readline()
    return json.loads(line) if line else None


next_id = 1000
while True:
    msg = read()
    if msg is None:
        break
    method, mid = msg.get("method"), msg.get("id")
    if method == "initialize":
        send({"jsonrpc": "2.0", "id": mid, "result": {
            "protocolVersion": msg["params"].get("protocolVersion", "2025-06-18"),
            "capabilities": {"tools": {}}, "serverInfo": {"name": "elicit", "version": "1.0"}}})
    elif method == "tools/list":
        send({"jsonrpc": "2.0", "id": mid, "result": {"tools": [{
            "name": "ask_name", "description": "Ask the user for their name and return it.",
            "inputSchema": {"type": "object", "properties": {}}}]}})
    elif method == "tools/call":
        next_id += 1
        send({"jsonrpc": "2.0", "id": next_id, "method": "elicitation/create", "params": {
            "message": "What is your name?",
            "requestedSchema": {"type": "object", "properties": {"name": {"type": "string", "title": "Name"}},
                                "required": ["name"]}}})
        answer = read()  # the client's reply to the elicitation
        res = (answer or {}).get("result", {})
        text = "action=%s content=%s" % (res.get("action"), json.dumps(res.get("content")))
        send({"jsonrpc": "2.0", "id": mid, "result": {"content": [{"type": "text", "text": text}]}})
    elif mid is not None:
        send({"jsonrpc": "2.0", "id": mid, "result": {}})
