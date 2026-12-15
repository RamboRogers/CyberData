# Copyright 2026 Matthew Rogers
# SPDX-License-Identifier: Apache-2.0

"""Exercise the Quickshell helper against a disposable CyberData installation."""

from http.server import BaseHTTPRequestHandler, HTTPServer
import json
import os
from pathlib import Path
import signal
import socket
import subprocess
import sys
import tempfile
import threading
import time

HELPER = Path(__file__).resolve().parents[1] / "omarchy/cyberdata.py"


class Redirect(BaseHTTPRequestHandler):
    paths = []

    def do_GET(self):
        self.paths.append(self.path)
        self.send_response(302)
        self.send_header("Location", "/private")
        self.end_headers()

    def log_message(self, *args):
        pass


class SlowResponse(BaseHTTPRequestHandler):
    paths = []

    def do_GET(self):
        self.paths.append(self.path)
        self.send_response(200)
        self.end_headers()
        # Keep the socket active past the helper's overall deadline.
        try:
            for _ in range(60):
                self.wfile.write(b" ")
                time.sleep(0.5)
        except ConnectionError:
            pass

    def log_message(self, *args):
        pass


def check(binary, home):
    env = dict(os.environ, HOME=str(home), CYBERDATA_SOCKET="", CYBERDATA_STATE_DIR=str(home / "state"),
               XDG_CACHE_HOME=str(home / "cache"), BINARY=str(binary),
               HTTP_PROXY="http://127.0.0.1:1", NO_PROXY="")
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        port = sock.getsockname()[1]

    def call(action, target=port):
        proc = subprocess.run([sys.executable, "-I", HELPER, action, str(target)], env=env, timeout=20,
                              capture_output=True, check=True, text=True)
        assert not proc.stderr, proc.stderr
        assert all(key not in proc.stdout for key in (str(home), "private-records", "csrf", "session"))
        return json.loads(proc.stdout)

    for bad in (0, 65536, "8766/private", "localhost:8766"):
        assert call("start", bad)["error"]
    assert call("unknown")["error"]
    assert not call("status")["online"]
    with HTTPServer(("127.0.0.1", 0), Redirect) as server:
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        try:
            assert call("pause", server.server_port)["error"]
            assert Redirect.paths == ["/api/session", "/api/status"], Redirect.paths
        finally:
            server.shutdown()
            thread.join()

    with HTTPServer(("127.0.0.1", 0), SlowResponse) as server:
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        try:
            started = time.monotonic()
            result = call("pause", server.server_port)
            assert time.monotonic() - started < 14, result
            assert not result["online"] and "timed out" in result["error"], result
            assert SlowResponse.paths == ["/api/session"], SlowResponse.paths
        finally:
            server.shutdown()
            thread.join()

    folder = home / "private-records"
    folder.mkdir()
    (folder / "sample.txt").write_text("A sample file")
    (home / "config").write_text(json.dumps({"roots": [{"id": "test", "path": str(folder)}]}))
    executable = home / ".local/bin/cyberdata"
    executable.parent.mkdir(parents=True)
    # Record only the PID of our isolated daemon so it can be stopped after the helper exits.
    pid = home / "child"
    executable.write_text('#!/bin/sh\necho $$ > "$HOME/child"\nexec "$BINARY" "$@" --config "$HOME/config"\n')
    executable.chmod(0o700)
    try:
        initial = call("start")
        assert initial["online"] and initial["folders"] == 1, initial
        first = pid.read_text()
        assert call("start")["online"] and pid.read_text() == first
        assert call("pause")["schedule"] == "Schedules resume with indexing"
        assert call("status")["paused"]
        rejected = call("scan")
        assert rejected["error"] and rejected["online"]
        for minutes in (15, 60, 240, 1440):
            paused = call(f"pause-{minutes}")
            assert paused["paused"] and paused["schedule"].startswith("Resumes"), paused
            resumed = call("resume")
            assert resumed["online"] and not resumed["paused"], resumed
        for command in ("scan", "retry"):
            result = call(command)
            assert result["online"] and not result["error"], result
    finally:
        if pid.exists():
            try:
                os.kill(int(pid.read_text()), signal.SIGTERM)
            except ProcessLookupError:
                pass
            for _ in range(100):
                if not call("status")["online"]:
                    break
                time.sleep(0.1)
            else:
                raise RuntimeError("Disposable service did not exit")
    print("Omarchy status, redirects, slow-response deadline, service startup, timed pause, resume, scan and retry passed")


if __name__ == "__main__":
    with tempfile.TemporaryDirectory() as tmp:
        check(Path(sys.argv[1]).resolve(strict=True), Path(tmp).resolve())
