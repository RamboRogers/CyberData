# Copyright 2026 Matthew Rogers
# SPDX-License-Identifier: Apache-2.0

"""Exercise the Swift client against a disposable loopback server. No login changes."""

import json
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path
import subprocess
import tempfile
from threading import Thread


class Handler(BaseHTTPRequestHandler):
    def respond(self, data, code=200, headers=None):
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        for key, value in (headers or {}).items():
            self.send_header(key, value)
        self.end_headers()
        self.wfile.write(json.dumps(data).encode())

    def do_GET(self):
        if self.path == "/api/status":
            roots = [dict(root_id="r_docs", label="Documents", absolute_path="/Users/example/Documents",
                          health="offline" if self.server.offline_reason else "ready",
                          offline_reason=self.server.offline_reason)]
            self.respond(dict(status="ready", indexing_paused=self.server.paused,
                              total_files=42, queue=dict(queued=2, leased=1, dead=3),
                              roots=roots, active_scans=0 if self.server.offline_reason else 1,
                              next_scan_at=1900000000000,
                              resume_at=1899999900000 if self.server.paused else None))
        elif self.path == "/api/session":
            self.server.sessions += 1
            n = self.server.sessions
            headers = {"Set-Cookie": f"cyberdata_session=s{n}; Path=/; HttpOnly; SameSite=Strict"}
            self.respond({"csrf_token": f"t{n}"}, headers=headers if n < 7 else None)
        else:
            self.respond({}, 404)

    def do_POST(self):
        n = self.server.sessions
        if (self.headers.get("Cookie") != f"cyberdata_session=s{n}" or
                self.headers.get("X-CyberData-CSRF") != f"t{n}"):
            self.respond({}, 403)
            return
        body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        self.server.requests.append((self.path, body))
        if "paused" in body:
            self.server.paused = body["paused"]
        if self.path == "/api/folders/r_docs/reconnect":
            self.server.offline_reason = None
        if n == 6:
            self.respond({}, 307, {"Location": "/unexpected-redirect"})
        else:
            self.respond({"ok": True})


def main():
    base = Path(__file__).resolve().parent
    with tempfile.TemporaryDirectory() as temp, HTTPServer(("127.0.0.1", 0), Handler) as server:
        executable = Path(temp) / "checks"
        subprocess.run(["xcrun", "swiftc", "-swift-version", "6", "-warnings-as-errors",
                        "-parse-as-library", base.parent / "Dashboard.swift", base / "Client.swift",
                        "-o", executable], check=True)
        server.sessions, server.requests, server.paused, server.offline_reason = 0, [], False, None
        Thread(target=server.serve_forever, daemon=True).start()
        try:
            subprocess.run([executable, str(server.server_port)], check=True, timeout=30)
        finally:
            server.shutdown()
        assert server.sessions == 7
        assert server.requests == [
            ("/api/indexing/pause", {"paused": True, "minutes": 60}),
            ("/api/indexing/pause", {"paused": False}),
            ("/api/indexing/scan", {}),
            ("/api/indexing/retry-dead", {}),
            ("/api/folders/r_docs/reconnect", {}),
            ("/api/indexing/retry-dead", {}),
        ]
        print("Menu bar client checks passed")


if __name__ == "__main__":
    main()
