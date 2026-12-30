"""Runs on the throwaway machine: commands, mouse, keyboard and pictures over HTTP, each way encrypted with the walk's key (walk/w)."""
import io, json, os, subprocess, sys, threading, time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

import pyautogui
from cryptography.fernet import Fernet, InvalidToken
from PIL import ImageGrab

BOX = Fernet(os.environ.pop("WALK_KEY"))
WINDOWS = sys.platform == "win32"
pyautogui.FAILSAFE = False
pyautogui.PAUSE = 0.05


def run(cmd, timeout):
    shell = ["powershell", "-NoProfile", "-ExecutionPolicy", "Bypass", "-Command", "[Console]::OutputEncoding=[Text.Encoding]::UTF8;" + cmd] if WINDOWS else ["bash", "-lc", cmd]
    # A file, not a pipe: a program the command leaves running would hold a pipe open.
    path = os.path.join(os.environ.get("WALK_TEMP", "."), f"out-{time.time_ns()}.txt")
    with open(path, "wb") as out:
        p = subprocess.Popen(shell, stdout=out, stderr=subprocess.STDOUT, stdin=subprocess.DEVNULL)
        try:
            code = p.wait(timeout)
        except subprocess.TimeoutExpired:
            p.kill()
            code = "timeout"
    with open(path, "rb") as f:
        return f.read() + f"\n[exit {code}]\n".encode()


def act(steps):
    for name, *args in steps:
        if name == "sleep":
            time.sleep(args[0])
        elif name == "hotkey":
            pyautogui.hotkey(*args)
        else:
            {"click": pyautogui.click, "right": pyautogui.rightClick, "double": pyautogui.doubleClick, "move": pyautogui.moveTo,
             "scroll": pyautogui.scroll, "type": lambda s: pyautogui.write(s, interval=0.02), "press": pyautogui.press}[name](*args)


class Handler(BaseHTTPRequestHandler):
    def log_message(self, *_):
        pass

    def do_POST(self):
        try:
            body = json.loads(BOX.decrypt(self.rfile.read(int(self.headers.get("Content-Length", 0))), ttl=120))
        except InvalidToken:
            return self.send_error(403)
        kind, answer = body["kind"], b"ok\n"
        try:
            if kind == "run":
                answer = run(body["cmd"], body.get("timeout", 80))
            elif kind == "do":
                act(body["steps"])
            elif kind == "shot":
                b = io.BytesIO()
                ImageGrab.grab().save(b, "PNG")
                answer = b.getvalue()
            elif kind == "get":
                with open(body["path"], "rb") as f:
                    answer = f.read()
            elif kind == "stop":
                threading.Timer(1, os._exit, [0]).start()
            self.send_response(200)
        except Exception as e:
            self.send_response(500)
            answer = f"{type(e).__name__}: {e}\n".encode()
        answer = BOX.encrypt(answer)
        self.send_header("Content-Length", str(len(answer)))
        self.end_headers()
        self.wfile.write(answer)


ThreadingHTTPServer(("127.0.0.1", 8765), Handler).serve_forever()
