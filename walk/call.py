"""Sends the request on stdin to the machine named in the file argv[1], encrypted, and writes its answer to stdout."""
import sys, time, urllib.error, urllib.request

from cryptography.fernet import Fernet

url, key = open(sys.argv[1]).read().split()
box, body = Fernet(key), sys.stdin.buffer.read()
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
    except urllib.error.URLError as e:  # never reached the machine
        answer, code = b"", 1
        sys.stderr.write(f"tunnel: {e}\n")
    time.sleep(3)
try:
    answer = box.decrypt(answer)
except Exception:
    sys.exit("no answer from the machine: is it still up? (walk/w start)")
sys.stdout.buffer.write(answer)
sys.exit(code)
