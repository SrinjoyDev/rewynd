#!/usr/bin/env python3
"""A minimal OTLP/HTTP receiver for record.sh: it keeps each export's body, byte for byte.

    python3 -I sink.py <out dir>

It listens on a free 127.0.0.1 port, prints that port on its first line, writes the body of the
n-th POST to /v1/traces or /v1/logs to <out dir>/traces-<n>.binpb or logs-<n>.binpb, and answers
200 with an empty protobuf (a valid, empty Export*ServiceResponse). Standard library only.
"""

import sys
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from threading import Lock

OUT = Path(sys.argv[1])
SIGNALS = {"/v1/traces": "traces", "/v1/logs": "logs"}
counts = {name: 0 for name in SIGNALS.values()}
lock = Lock()


class Sink(BaseHTTPRequestHandler):
    def do_POST(self):
        body = self.rfile.read(int(self.headers.get("Content-Length", "0")))
        name = SIGNALS.get(self.path)
        if name is None:
            self.send_response(404)
            self.end_headers()
            return
        with lock:
            counts[name] += 1
            (OUT / f"{name}-{counts[name]}.binpb").write_bytes(body)
        self.send_response(200)
        self.send_header("Content-Type", "application/x-protobuf")
        self.send_header("Content-Length", "0")
        self.end_headers()

    def log_message(self, format, *args):  # quiet: the files are the output
        pass


server = ThreadingHTTPServer(("127.0.0.1", 0), Sink)
print(server.server_address[1], flush=True)
server.serve_forever()
