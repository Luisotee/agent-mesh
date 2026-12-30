"""Runs on the throwaway machine: commands, mouse, keyboard and pictures over HTTP, each way encrypted with the walk's key (walk/w)."""
import base64, io, json, os, socketserver, subprocess, sys, threading, time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

from cryptography.fernet import Fernet, InvalidToken
from PIL import ImageGrab

try:
    import pyautogui
except Exception as e:  # a Mac may refuse it; commands still work
    pyautogui = None
    print(f"no mouse or keyboard: {type(e).__name__}: {e}", flush=True)

BOX = Fernet(os.environ.pop("WALK_KEY"))
WINDOWS = sys.platform == "win32"
if pyautogui:
    pyautogui.FAILSAFE = False
    pyautogui.PAUSE = 0.05
DONE, LOCK = {}, threading.Lock()  # answers by request id: a request sent again is not done again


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


def click(x, y, button="left", times=1):
    # Drawn apps need to see the pointer arrive before it is pressed, and pressed for a moment.
    pyautogui.moveTo(x, y)
    time.sleep(0.25)
    for _ in range(times):
        pyautogui.mouseDown(button=button)
        time.sleep(0.06)
        pyautogui.mouseUp(button=button)
        time.sleep(0.06)


def act(steps):
    for name, *args in steps:
        if name == "sleep":
            time.sleep(args[0])
        elif name == "hotkey":
            pyautogui.hotkey(*args)
        else:
            {"click": click, "right": lambda x, y: click(x, y, "right"), "double": lambda x, y: click(x, y, times=2), "move": pyautogui.moveTo,
             "scroll": pyautogui.scroll, "type": lambda s: pyautogui.write(s, interval=0.02), "press": pyautogui.press}[name](*args)


def handle(body):
    kind = body["kind"]
    try:
        if kind == "run":
            return 200, run(body["cmd"], body.get("timeout", 80))
        if kind == "shot":
            b = io.BytesIO()
            ImageGrab.grab().save(b, "PNG")
            return 200, b.getvalue()
        if kind == "get":
            with open(os.path.expanduser(body["path"]), "rb") as f:
                return 200, f.read()
        if kind == "put":
            path = os.path.expanduser(body["path"])
            with open(path, "ab" if body["more"] else "wb") as f:
                f.write(base64.b64decode(body["data"]))
            return 200, f"{os.path.getsize(path)} bytes\n".encode()
        if kind == "do":
            act(body["steps"])
        elif kind == "stop":
            threading.Timer(1, os._exit, [0]).start()
        return 200, b"ok\n"
    except Exception as e:
        return 500, f"{type(e).__name__}: {e}\n".encode()


class Handler(BaseHTTPRequestHandler):
    def log_message(self, *_):
        pass

    def do_POST(self):
        try:
            body = json.loads(BOX.decrypt(self.rfile.read(int(self.headers.get("Content-Length", 0))), ttl=120))
        except InvalidToken:
            return self.send_error(403)
        with LOCK:
            code, answer = DONE.get(body["id"]) or handle(body)
            DONE[body["id"]] = code, answer
            while len(DONE) > 4:
                DONE.pop(next(iter(DONE)))
        answer = BOX.encrypt(answer)
        self.send_response(code)
        self.send_header("Content-Length", str(len(answer)))
        self.end_headers()
        self.wfile.write(answer)


class Server(ThreadingHTTPServer):
    def server_bind(self):  # without HTTPServer's lookup of its own name, which hangs on a Mac
        socketserver.TCPServer.server_bind(self)
        self.server_name, self.server_port = self.server_address[:2]


Server(("127.0.0.1", 8765), Handler).serve_forever()
