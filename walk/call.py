"""Sends the request on stdin to the machine named in the file argv[1], encrypted, and writes its answer to stdout."""
import json, secrets, sys, time, urllib.error, urllib.request

from cryptography.fernet import Fernet

url, key = open(sys.argv[1]).read().split()
box, body = Fernet(key), json.dumps(json.load(sys.stdin) | {"id": secrets.token_hex(8)}).encode()  # one id for all tries: it is done once
for attempt in range(4):
    try:
        with urllib.request.urlopen(urllib.request.Request(url, box.encrypt(body), {"User-Agent": "walk"}), timeout=100) as r:
            answer, code = r.read(), 0
        break
    except urllib.error.HTTPError as e:
        answer, code = e.read(), 1
        if e.code == 500:
            break
        sys.stderr.write(f"tunnel: {e}\n")
    except OSError as e:
        answer, code = b"", 1
        sys.stderr.write(f"tunnel: {e}\n")
    time.sleep(3)
try:
    answer = box.decrypt(answer)
except Exception:
    sys.exit("no answer from the machine: is it still up? (walk/w start)")
sys.stdout.buffer.write(answer)
sys.exit(code)
