# Copyright 2026 Matthew Rogers
# SPDX-License-Identifier: Apache-2.0

"""Exercise a standalone CyberData binary using only disposable local data."""

import json
import os
from pathlib import Path
import shutil
import socket
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request


def check(binary, directory):
    folder = directory / "Household records"
    folder.mkdir()
    demo = Path(__file__).resolve().parents[1] / "docs/demo/Roof Replacement 2024.pdf"
    shutil.copyfile(demo, folder / demo.name)
    state = directory / "Index #1"
    env = dict(os.environ, CYBERDATA_SOCKET="", CYBERDATA_STATE_DIR=str(state),
               XDG_CACHE_HOME=str(directory / "cache"), HOME=str(directory), USERPROFILE=str(directory))
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        address = "127.0.0.1:%d" % sock.getsockname()[1]
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}), urllib.request.HTTPCookieProcessor())
    token = ""

    def api(path, data=None):
        req = urllib.request.Request("http://" + address + "/api/" + path,
                                     data=json.dumps(data).encode() if data is not None else None,
                                     headers={"Content-Type": "application/json", "X-CyberData-CSRF": token})
        with opener.open(req, timeout=65) as response:
            return json.load(response)

    def wait_for(probe):
        until = time.monotonic() + 60
        while time.monotonic() < until and proc.poll() is None:
            try:
                result = probe()
                if result:
                    return result
            except urllib.error.HTTPError:
                raise
            except urllib.error.URLError:
                pass
            time.sleep(0.25)
        raise RuntimeError("Service exited or timed out")

    proc = subprocess.Popen([binary, "serve", "--listen", address, "--exit-on-stdin-close"],
                            stdin=subprocess.PIPE, env=env)
    try:
        token = wait_for(lambda: api("session"))["csrf_token"]
        assert (state / "cyberdata.db").is_file()
        other = subprocess.run([binary, "serve", "--state-dir", state, "--listen", "127.0.0.1:0"],
                               env=env, capture_output=True, timeout=10)
        assert other.returncode and b"cannot lock" in other.stderr, other.stderr
        assert api("agents/test", {})["ok"]
        api("folders", {"path": str(folder)})
        hits = wait_for(lambda: api("search", {"query": "roof replacement", "mode": "keyword"})["results"])
        path = "files/" + hits[0]["file_id"]
        wait_for(lambda: api(path).get("sample"))
        matches = api(path + "/find", {"query": "Warranty desk"})["matches"]
        assert any(match["selector"]["start"] == 4 for match in matches), matches
        page = api(path + "/read", {"selector": {"kind": "pages", "start": 4, "count": 1}})
        assert "555-0142" in page["content"], page
    finally:
        proc.stdin.close()
        try:
            proc.wait(timeout=15)
        except subprocess.TimeoutExpired:
            proc.kill()
            proc.wait()
            raise
    assert proc.returncode == 0
    print("Service startup, locking, MCP relay, PDF indexing, search, page 4 read and shutdown passed")


if __name__ == "__main__":
    with tempfile.TemporaryDirectory() as tmp:
        check(Path(sys.argv[1]).resolve(strict=True), Path(tmp).resolve())
