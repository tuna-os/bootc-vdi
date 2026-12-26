"""Sends commands to a QEMU monitor socket: monitor.py SOCKET COMMAND..."""
import socket
import sys
import time

s = socket.socket(socket.AF_UNIX)
s.connect(sys.argv[1])
for line in sys.argv[2:]:
    s.sendall(line.encode() + b"\n")
    time.sleep(0.3)
s.close()
