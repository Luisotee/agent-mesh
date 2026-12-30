"""Keeps the machine until `walk/w stop`, or 52 minutes. Python, as walk/clean-windows.ps1 takes Git's bash away."""
import socket, time

end = time.monotonic() + 52 * 60
missed = 0
while time.monotonic() < end and missed < 3:
    time.sleep(5)
    try:
        socket.create_connection(("127.0.0.1", 8765), 5).close()
        missed = 0
    except OSError:
        missed += 1
