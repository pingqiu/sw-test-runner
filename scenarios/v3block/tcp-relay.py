#!/usr/bin/env python3
"""tcp-relay.py LISTEN_ADDR LISTEN_PORT TARGET_ADDR TARGET_PORT

A plain TCP relay for the T8 single-host scenario (t8-netcut.yaml, G3a only):
blockmaster refuses a non-loopback listener without mutual TLS, so it stays
on 127.0.0.1 in the root namespace, and host 0 (a network namespace) reaches
it through this relay on the veth's root end. Each accepted connection gets
one connection to TARGET_ADDR:TARGET_PORT, and bytes are copied both ways
until either side closes. The master then sees host 0's calls coming from
the relay (127.0.0.1), so the holder-host identity check is not exercised in
that run (the scenario declares it). A two-host run must not use this relay.

Launched through m0-own.sh spawn (ledgered, identity-checked, stopped by the
teardown). It reads and writes nothing else; it logs one line per refused
upstream connect on stderr.
"""

import socket
import sys
import threading


def pump(src, dst):
    """Copy src to dst; on EOF half-close dst, on an error close both."""
    try:
        while True:
            b = src.recv(65536)
            if not b:
                break
            dst.sendall(b)
        dst.shutdown(socket.SHUT_WR)
    except OSError:
        for s in (src, dst):
            try:
                s.shutdown(socket.SHUT_RDWR)
            except OSError:
                pass


def serve(client, target):
    try:
        up = socket.create_connection(target, timeout=5)
    except OSError as e:
        sys.stderr.write("tcp-relay: connect %s:%d: %s\n" % (target[0], target[1], e))
        sys.stderr.flush()
        client.close()
        return
    up.settimeout(None)
    for s in (client, up):
        s.setsockopt(socket.IPPROTO_TCP, socket.TCP_NODELAY, 1)
    back = threading.Thread(target=pump, args=(up, client), daemon=True)
    back.start()
    pump(client, up)
    back.join()
    client.close()
    up.close()


def main(argv):
    if len(argv) != 4:
        sys.stderr.write("usage: tcp-relay.py LISTEN_ADDR LISTEN_PORT TARGET_ADDR TARGET_PORT\n")
        return 2
    listen, target = (argv[0], int(argv[1])), (argv[2], int(argv[3]))
    ls = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
    ls.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    ls.bind(listen)
    ls.listen(128)
    sys.stdout.write("tcp-relay: listen=%s:%d target=%s:%d\n" % (ls.getsockname()[0], ls.getsockname()[1], target[0], target[1]))
    sys.stdout.flush()
    while True:
        c, _ = ls.accept()
        threading.Thread(target=serve, args=(c, target), daemon=True).start()


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
