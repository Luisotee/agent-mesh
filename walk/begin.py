"""Starts remote.py and a tunnel to it, and writes where it is, encrypted for the one who started the walk, to where.bin."""
import os, re, socket, subprocess, sys, time

from cryptography.fernet import Fernet
from cryptography.hazmat.primitives import hashes, serialization
from cryptography.hazmat.primitives.asymmetric import padding

HERE = os.path.dirname(os.path.abspath(__file__))
TEMP = os.environ["RUNNER_TEMP"]
WINDOWS = sys.platform == "win32"
key = Fernet.generate_key()
detached = {"creationflags": 0x00000200 | 0x08000000} if WINDOWS else {"start_new_session": True}
# The programs under test must not find a CI in their environment.
env = {k: v for k, v in os.environ.items() if not k.startswith(("GITHUB_", "ACTIONS_", "RUNNER_")) and k != "CI"} | {"WALK_TEMP": TEMP}


def start(name, args, extra=None):
    log = os.path.join(TEMP, name + ".log")
    subprocess.Popen(args, stdout=open(log, "wb"), stderr=subprocess.STDOUT, stdin=subprocess.DEVNULL, env=env | (extra or {}), cwd=os.path.expanduser("~"), **detached)
    return log


remote = start("remote", [sys.executable, os.path.join(HERE, "remote.py")], {"WALK_KEY": key.decode()})
ssh = "C:\\Windows\\System32\\OpenSSH\\ssh" if WINDOWS else "ssh"
own = os.path.join(TEMP, "tunnel-key")  # without a key it asks for a password
subprocess.run([ssh + "-keygen", "-q", "-t", "ed25519", "-N", "", "-f", own], check=True)
# No account, 60 minutes. The tunnel's operator sees only what remote.py encrypts.
log = start("tunnel", [ssh, "-T", "-i", own, "-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=no", "-o", "ServerAliveInterval=20", "-p", "443", "-R", "0:127.0.0.1:8765", "a.pinggy.io"])
for _ in range(60):
    time.sleep(1)
    said = open(log, "rb").read()
    found = re.search(rb"https://[a-z0-9-]+\.(?:run\.pinggy-free\.link|free\.pinggy\.(?:net|link|io|online))", said)
    if found:
        break
else:
    sys.exit("no tunnel:\n" + said.decode(errors="replace"))
try:
    socket.create_connection(("127.0.0.1", 8765), 5).close()
except OSError as e:
    sys.exit(f"remote.py is not running ({e}):\n" + open(remote, errors="replace").read())
with open(os.path.join(HERE, "key.pub"), "rb") as f:
    public = serialization.load_pem_public_key(f.read())
with open(os.path.join(TEMP, "where.bin"), "wb") as f:
    f.write(public.encrypt(found.group() + b" " + key, padding.OAEP(padding.MGF1(hashes.SHA256()), hashes.SHA256(), None)))
print("up")
