# Copyright 2026 Matthew Rogers
# SPDX-License-Identifier: Apache-2.0

"""Exercise a standalone CyberData binary using only disposable local data."""

import http.client
import json
import os
from pathlib import Path
import secrets
import shutil
import socket
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request


def check_remote(address, key, shared, private):
    # Use a separate client with no dashboard cookies or redirect handling.
    headers = {"Accept": "application/json, text/event-stream", "Content-Type": "application/json",
               "MCP-Protocol-Version": "2025-11-25"}

    def rpc(method, params=None, *, path="/mcp", expected=200, auth=key):
        request_headers = headers.copy()
        if auth:
            request_headers["Authorization"] = "Bearer " + auth
        body = None
        if method:
            message = {"jsonrpc": "2.0", "method": method, "params": params or {}}
            if not method.startswith("notifications/"):
                message["id"] = 1
            body = json.dumps(message)
        client = http.client.HTTPConnection(address, timeout=65)
        try:
            client.request("POST" if method else "GET", path, body, request_headers)
            response = client.getresponse()
            assert response.status == expected, (path, method, response.status)
            if expected == 200:
                payload = json.load(response)
                assert "error" not in payload, payload
                return payload["result"]
        finally:
            client.close()

    rpc("tools/list", auth=None, expected=401)
    rpc("tools/list", auth=secrets.token_hex(32), expected=401)
    rpc(None, path="/api/session", expected=404)
    info = rpc("initialize", {"protocolVersion": headers["MCP-Protocol-Version"], "capabilities": {},
                              "clientInfo": {"name": "standalone-test", "version": "1"}})
    assert info["serverInfo"]["name"] == "cyberdata"
    rpc("notifications/initialized", expected=202)
    tools = rpc("tools/list")["tools"]
    assert {t["name"] for t in tools} == {
        "search_files", "inspect_file", "find_in_file", "read_file", "get_index_status"
    }
    status = rpc("tools/call", {"name": "get_index_status", "arguments": {}})["structuredContent"]
    assert [root["root_id"] for root in status["roots"]] == ["shared"]
    assert status["total_files"] == 2 and "socket_path" not in status and "http_mcp_endpoint" not in status
    found = rpc("tools/call", {"name": "search_files", "arguments": {"query": "roof replacement", "mode": "keyword"}})
    hits = found["structuredContent"]["results"]
    assert [hit["file_id"] for hit in hits] == [shared["file_id"]], hits
    hit = hits[0]
    page = rpc("tools/call", {"name": "read_file", "arguments": {
        "file_id": hit["file_id"], "file_revision": hit["file_revision"], "kind": "pages", "start": 4, "count": 1
    }})
    assert "555-0142" in page["structuredContent"]["content"], page
    graphic = rpc("tools/call", {"name": "search_files", "arguments": {"query": "Breakwater", "mode": "keyword"}})
    drawings = graphic["structuredContent"]["results"]
    assert len(drawings) == 1 and drawings[0]["filename"] == "Plan.svg", drawings
    ref = {"file_id": drawings[0]["file_id"]}
    detail = rpc("tools/call", {"name": "inspect_file", "arguments": ref})["structuredContent"]
    assert detail["supported_selectors"] == ["blocks"] and detail["file"]["mime_type"] == "image/svg+xml", detail
    ref["file_revision"] = detail["file"]["file_revision"]
    found = rpc("tools/call", {"name": "find_in_file", "arguments": {**ref, "query": "Breakwater"}})
    matches = found["structuredContent"]["matches"]
    assert len(matches) == 1 and matches[0]["selector"]["start"] == 2, matches
    label = rpc("tools/call", {"name": "read_file", "arguments": {**ref, **matches[0]["selector"]}})
    assert label["structuredContent"]["content"] == "East Breakwater", label
    denied = rpc("tools/call", {"name": "inspect_file", "arguments": {"file_id": private["file_id"]}})
    assert denied["isError"], denied


def check(binary, directory):
    folder = directory / "Household records"
    folder.mkdir()
    demo = Path(__file__).resolve().parents[1] / "docs/demo/Roof Replacement 2024.pdf"
    shutil.copyfile(demo, folder / demo.name)
    (folder / "Plan.svg").write_text(
        "<svg><title>Marina</title><text>East <tspan>Breakwater</tspan></text><script>ignoredmarker</script></svg>",
        encoding="utf-8")
    for name in ("~$Budget.xlsx", ".~lock.Notes.odt#", "Receipt.pdf.crdownload"):
        (folder / name).write_text("ignoredmarker", encoding="utf-8")
    private = directory / "Private"
    private.mkdir()
    (private / "Roof replacement notes.txt").write_text("Other records", encoding="utf-8")
    state = directory / "Index #1"
    key = secrets.token_hex(32)
    env = dict(os.environ, CYBERDATA_SOCKET="", CYBERDATA_STATE_DIR=str(state), CYBERDATA_MCP_KEY=key,
               XDG_CACHE_HOME=str(directory / "cache"), HOME=str(directory), USERPROFILE=str(directory))
    with socket.socket() as sock, socket.socket() as remote:
        sock.bind(("127.0.0.1", 0))
        remote.bind(("127.0.0.1", 0))
        address = "127.0.0.1:%d" % sock.getsockname()[1]
        mcp_address = "127.0.0.1:%d" % remote.getsockname()[1]
    config = directory / "cyberdata.yaml"
    config.write_text(json.dumps({
        "roots": [{"id": "shared", "path": str(folder)}],
        "http_mcp": {"enabled": True, "listen": mcp_address, "auth_token_env": "CYBERDATA_MCP_KEY",
                     "allowed_roots": ["shared"]},
    }), encoding="utf-8")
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

    proc = subprocess.Popen([binary, "serve", "--config", config, "--listen", address, "--exit-on-stdin-close"],
                            stdin=subprocess.PIPE, env=env)
    try:
        token = wait_for(lambda: api("session"))["csrf_token"]
        assert (state / "cyberdata.db").is_file()
        status = api("status")
        assert status["http_mcp_endpoint"] == "http://" + mcp_address + "/mcp"
        assert status["http_mcp_roots"] == ["shared"] and key not in json.dumps(status)
        other = subprocess.run([binary, "serve", "--state-dir", state, "--listen", "127.0.0.1:0"],
                               env=env, capture_output=True, timeout=10)
        assert other.returncode and b"cannot lock" in other.stderr, other.stderr
        assert api("agents/test", {})["ok"]
        # The dashboard can access both folders. Remote clients can only see the shared folder.
        hits = wait_for(lambda: api("search", {"query": "roof replacement", "mode": "keyword"})["results"])
        path = "files/" + hits[0]["file_id"]
        wait_for(lambda: api(path).get("sample"))
        matches = api(path + "/find", {"query": "Warranty desk"})["matches"]
        assert any(match["selector"]["start"] == 4 for match in matches), matches
        page = api(path + "/read", {"selector": {"kind": "pages", "start": 4, "count": 1}})
        assert "555-0142" in page["content"], page
        root = api("folders", {"path": str(private)})
        other_hits = wait_for(lambda: api("search", {"query": "roof replacement", "mode": "keyword",
                                                      "root_id": root["root_id"]})["results"])
        wait_for(lambda: api("search", {"query": "Breakwater", "mode": "keyword"})["results"])
        assert not api("search", {"query": "ignoredmarker", "mode": "keyword"})["results"]
        check_remote(mcp_address, key, hits[0], other_hits[0])
    finally:
        proc.stdin.close()
        try:
            proc.wait(timeout=15)
        except subprocess.TimeoutExpired:
            proc.kill()
            proc.wait()
            raise
    assert proc.returncode == 0
    print("Service startup, locking, MCP relay, scoped HTTP MCP, temp exclusions, SVG labels, PDF indexing, page 4 read and shutdown passed")


if __name__ == "__main__":
    with tempfile.TemporaryDirectory() as tmp:
        check(Path(sys.argv[1]).resolve(strict=True), Path(tmp).resolve())
