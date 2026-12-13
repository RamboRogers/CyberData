# Copyright 2026 Matthew Rogers
# SPDX-License-Identifier: Apache-2.0

"""Run AppKit connection checks with isolated loopback services."""

import json
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
import socket
import subprocess
import tempfile
from threading import Thread
import time


class Handler(BaseHTTPRequestHandler):
    def do_GET(self):
        assert self.path == "/api/status"
        if self.server.valid:
            time.sleep(0.3)
            status = dict(status="ready", indexing_paused=False, total_files=10, roots=[dict(health="ready")],
                          queue=dict(queued=0, leased=0, dead=0), active_scans=0, pdf_reader_available=True)
        else:
            status = dict(status="unrelated")
        try:
            self.send_response(200)
            self.end_headers()
            self.wfile.write(json.dumps(status).encode())
        except (BrokenPipeError, ConnectionResetError):
            pass  # The stale request is cancelled while the server waits.


def main():
    base = Path(__file__).resolve().parents[1]
    with tempfile.TemporaryDirectory() as temp, socket.socket() as offline:
        executable = Path(temp) / "connection-checks"
        subprocess.run(["xcrun", "swiftc", "-swift-version", "6", "-warnings-as-errors",
                        "-parse-as-library", base / "Dashboard.swift", base / "ConnectionWindow.swift",
                        base / "tests" / "ConnectionChecks.swift", "-o", executable], check=True)
        endpoint = ("127.0.0.1", 0)
        offline.bind(endpoint)
        with ThreadingHTTPServer(endpoint, Handler) as valid, ThreadingHTTPServer(endpoint, Handler) as wrong:
            valid.valid, wrong.valid = True, False
            for server in (valid, wrong):
                Thread(target=server.serve_forever, daemon=True).start()
            try:
                subprocess.run([executable, str(valid.server_port), str(wrong.server_port),
                                str(offline.getsockname()[1])], check=True, timeout=30)
            finally:
                valid.shutdown()
                wrong.shutdown()


if __name__ == "__main__":
    main()
