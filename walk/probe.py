import os, subprocess, sys, time, threading
ssh = r"C:\Windows\System32\OpenSSH\ssh.exe"
T = os.environ["RUNNER_TEMP"]
subprocess.run([r"C:\Windows\System32\OpenSSH\ssh-keygen.exe", "-q", "-t", "ed25519", "-N", "", "-f", T + r"\k"])
base = ["-v", "-T", "-o", "StrictHostKeyChecking=no", "-o", "BatchMode=yes"]
C = {"pinggy-nokey": ["-p", "443", "-R", "0:127.0.0.1:8765", "a.pinggy.io"], "pinggy-key": ["-p", "443", "-i", T + r"\k", "-R", "0:127.0.0.1:8765", "a.pinggy.io"],
     "pinggy-gitssh": ["-p", "443", "-R", "0:127.0.0.1:8765", "a.pinggy.io"], "serveo": ["-i", T + r"\k", "-R", "80:127.0.0.1:8765", "serveo.net"]}
P = {}
for n, a in C.items():
    exe = r"C:\Program Files\Git\usr\bin\ssh.exe" if "gitssh" in n else ssh
    P[n] = subprocess.Popen([exe, *base, *a], stdout=open(T + "\\" + n, "wb"), stderr=subprocess.STDOUT, stdin=subprocess.DEVNULL)
time.sleep(25)
for n, p in P.items():
    print("=====", n, p.poll()); p.kill()
    print("\n".join(l for l in open(T + "\\" + n, errors="replace").read().splitlines() if "[7m" not in l and "kex" not in l and "identity file" not in l)[-2500:])
