"""Gives the browser's debugging port, which listens on 127.0.0.1 only, to the
host of this VM. For the recording only; never put this on a real PC."""
import socket
import threading


def pipe(a, b):
    try:
        while data := a.recv(65536):
            b.sendall(data)
    except OSError:
        pass
    finally:
        for s in (a, b):
            try:
                s.shutdown(socket.SHUT_RDWR)
            except OSError:
                pass


server = socket.create_server(("0.0.0.0", 9223))
while True:
    client, _ = server.accept()
    try:
        browser = socket.create_connection(("127.0.0.1", 9222))
    except OSError:
        client.close()
        continue
    threading.Thread(target=pipe, args=(client, browser), daemon=True).start()
    threading.Thread(target=pipe, args=(browser, client), daemon=True).start()
