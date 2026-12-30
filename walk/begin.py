"""Starts remote.py and a tunnel to it, and writes where it is, encrypted for the one who started the walk, to where.bin."""
import os, re, secrets, subprocess, sys, time, urllib.request

HERE = os.path.dirname(os.path.abspath(__file__))
TEMP = os.environ["RUNNER_TEMP"]
WINDOWS = sys.platform == "win32"
BASE = "https://github.com/cloudflare/cloudflared/releases/download/2026.12.2/cloudflared-"
token = secrets.token_hex(24)
detached = {"creationflags": 0x00000200 | 0x08000000} if WINDOWS else {"start_new_session": True}
# The programs under test must not find a CI in their environment.
env = {k: v for k, v in os.environ.items() if not k.startswith(("GITHUB_", "ACTIONS_", "RUNNER_")) and k != "CI"} | {"RUNNER_TEMP": TEMP}


def start(name, args, extra=None):
    log = os.path.join(TEMP, name + ".log")
    subprocess.Popen(args, stdout=open(log, "wb"), stderr=subprocess.STDOUT, stdin=subprocess.DEVNULL, env=env | (extra or {}), cwd=os.path.expanduser("~"), **detached)
    return log


start("remote", [sys.executable, os.path.join(HERE, "remote.py")], {"WALK_TOKEN": token})
if WINDOWS:
    program = os.path.join(TEMP, "cloudflared.exe")
    urllib.request.urlretrieve(BASE + "windows-amd64.exe", program)
else:
    program = os.path.join(TEMP, "cloudflared")
    subprocess.run(f"curl -fsSL {BASE}darwin-{'arm64' if os.uname().machine == 'arm64' else 'amd64'}.tgz | tar xz -C '{TEMP}'", shell=True, check=True)
log = start("tunnel", [program, "tunnel", "--no-autoupdate", "--protocol", "http2", "--url", "http://127.0.0.1:8765"])
for _ in range(60):
    time.sleep(1)
    said = open(log, "rb").read()
    found = re.search(rb"https://[a-z0-9-]+\.trycloudflare\.com", said)
    if found and b"Registered tunnel connection" in said:
        break
else:
    sys.exit("no tunnel:\n" + said.decode(errors="replace"))
openssl = next((p for p in [r"C:\Program Files\OpenSSL\bin\openssl.exe", r"C:\Program Files\Git\usr\bin\openssl.exe"] if os.path.exists(p)), "openssl")
subprocess.run([openssl, "pkeyutl", "-encrypt", "-pubin", "-inkey", os.path.join(HERE, "key.pub"), "-pkeyopt", "rsa_padding_mode:oaep", "-out", os.path.join(TEMP, "where.bin")],
               input=found.group() + b" " + token.encode(), check=True)
print("up")
