# Copyright 2026 Matthew Rogers
# SPDX-License-Identifier: Apache-2.0

"""Check headless HTTPS administration and scoped MCP using a disposable index."""

from contextlib import contextmanager
import hashlib
import http.client
import json
import os
from pathlib import Path
import socket
import ssl
import subprocess
import sys
import tempfile
import time


HOST = "127.0.0.1"


def check(binary, directory):
    state = directory / "state"
    ca = state / "tls" / "ca.pem"
    config = directory / "cyberdata.yaml"
    log = directory / "service.log"
    admin_key = subprocess.check_output([binary, "keygen"], timeout=10, text=True).strip()
    assert len(admin_key) == 64 and len(bytes.fromhex(admin_key)) == 32
    credentials = [admin_key]
    env = dict(os.environ, CYBERDATA_ADMIN_KEY=admin_key, CYBERDATA_STATE_DIR=str(state),
               CYBERDATA_SOCKET="", HOME=str(directory), USERPROFILE=str(directory))

    @contextmanager
    def serve():
        with socket.socket() as first, socket.socket() as second:
            first.bind((HOST, 0))
            second.bind((HOST, 0))
            admin, mcp = first.getsockname()[1], second.getsockname()[1]
            config.write_text(json.dumps({
                "listen": HOST + ":0",
                "remote_admin": {"enabled": True, "listen": f"{HOST}:{admin}", "tls_mode": "auto",
                                 "auth_token_env": "CYBERDATA_ADMIN_KEY"},
                "http_mcp": {"enabled": True, "listen": f"{HOST}:{mcp}", "tls_mode": "auto",
                             "managed_keys": True},
            }), encoding="utf-8")
        with log.open("ab") as output:
            proc = subprocess.Popen([binary, "serve", "--config", config, "--exit-on-stdin-close"],
                                    stdin=subprocess.PIPE, stdout=output, stderr=subprocess.STDOUT, env=env)
        try:
            until = time.monotonic() + 30
            while proc.poll() is None and time.monotonic() < until:
                try:
                    if ca.is_file():
                        with socket.create_connection((HOST, admin), timeout=1):
                            break
                except ConnectionRefusedError:
                    pass
                time.sleep(0.1)
            else:
                raise RuntimeError(f"Remote dashboard startup failed (exit {proc.poll()})")
            yield admin, mcp, ssl.create_default_context(cafile=str(ca))
        finally:
            proc.stdin.close()
            try:
                proc.wait(timeout=15)
            except subprocess.TimeoutExpired:
                proc.kill()
                proc.wait()
                raise
        assert proc.returncode == 0
        for path in [log, *state.glob("mcp-keys*"), *state.glob("cyberdata.db*")]:
            data = path.read_bytes()
            assert all(key.encode() not in data for key in credentials), f"Plaintext key in {path.name}"

    def request(path, method="GET", data=None, *, headers=None, want=200, agent=False):
        port = mcp if agent else admin
        client = http.client.HTTPSConnection(HOST, port, context=tls, timeout=10)
        try:
            client.request(method, path, json.dumps(data) if data is not None else None,
                           {"Content-Type": "application/json", **(headers or {})})
            response = client.getresponse()
            raw = response.read()
            assert response.status == want, (method, path, response.status)
            assert all(key.encode() not in raw for key in credentials), f"Echoed credential on {path}"
            return raw, response.headers
        finally:
            client.close()

    def api(path, method="GET", data=None, **kwargs):
        raw, _ = request("/api/" + path, method, data, headers=session, **kwargs)
        return json.loads(raw) if raw else {}

    def login():
        origin = f"https://{HOST}:{admin}"
        _, headers = request("/api/login", "POST", {"token": admin_key}, headers={"Origin": origin})
        cookie = headers["Set-Cookie"]
        assert all(flag in cookie.lower() for flag in ("secure", "httponly", "samesite=strict"))
        session.update({"Cookie": cookie.split(";")[0], "Origin": origin})
        info = api("session")
        assert info["remote"] and info["csrf_token"] and info["expires_at"] > time.time() * 1000
        session["X-CyberData-CSRF"] = info["csrf_token"]

    def rpc(key, method="tools/list", params=None, *, want=200):
        headers = {"Accept": "application/json, text/event-stream", "MCP-Protocol-Version": "2025-11-25",
                   "Authorization": "Bearer " + key}
        message = {"jsonrpc": "2.0", "id": 1, "method": method, "params": params or {}}
        raw, _ = request("/mcp", "POST", message, headers=headers, want=want, agent=True)
        if want == 200:
            return json.loads(raw)["result"]

    def check_scope(key, root_id):
        result = rpc(key, "tools/call", {"name": "get_index_status", "arguments": {}})
        assert [r["root_id"] for r in result["structuredContent"]["roots"]] == [root_id]
        assert api("status")["http_mcp_roots"] == [root_id]

    session = {}
    with serve() as (admin, mcp, tls):
        original_ca = ca.read_bytes()
        for path in ("session", "status", "folders", "fs/browse", "access"):
            api(path, want=401)
        request("/api/session", agent=True, want=404)
        rpc(admin_key, want=401)
        login()
        request("/mcp", headers=session, want=404)
        request("/mcp", agent=True, headers={"Cookie": session["Cookie"]}, want=401)
        api("agents/status", "POST", {"client": "hermes"}, want=403)
        api("files/example/reveal", "POST", {}, want=403)
        assert request("/api/access/ca.pem", headers=session)[0] == original_ca
        access = api("access")
        assert access["mcp_endpoint"] == f"https://{HOST}:{mcp}/mcp"
        assert access["admin_endpoint"] == f"https://{HOST}:{admin}"
        assert access["admin_mode"] == access["mcp_mode"] == "auto"
        assert access["managed_keys"] and not access["keys"]
        der = ssl.PEM_cert_to_DER_cert(original_ca.decode("ascii"))
        assert access["ca_sha256"] == hashlib.sha256(der).hexdigest().upper()
        request("/api/folders", "POST", {}, headers={"Cookie": session["Cookie"]}, want=403)
        request("/api/folders", "POST", {}, headers={**session, "Origin": "https://other.invalid"}, want=403)
        roots = []
        for name in ("Shared", "Other"):
            folder = directory / name
            folder.mkdir()
            roots.append(api("folders", "POST", {"path": str(folder)}, want=201)["root_id"])
        issued = api("access/keys", "POST", {"name": "Laptop", "allowed_roots": roots[:1]}, want=201)
        key = issued["token"]
        credentials.append(key)
        path = "access/keys/" + issued["key"]["id"]
        assert issued["key"]["managed"] and not issued["key"]["operator"]
        assert [k["name"] for k in api("access")["keys"]] == ["Laptop"]
        request("/api/access", headers={"Authorization": "Bearer " + key}, want=401)
        rpc(admin_key, want=401)
        assert {t["name"] for t in rpc(key)["tools"]} == {
            "search_files", "inspect_file", "read_file", "find_in_file", "get_index_status"
        }
        api(path, "PUT", {"allowed_roots": []}, want=400)
        api(path, "PUT", {"allowed_roots": ["unregistered"]}, want=409)
        check_scope(key, roots[0])
        api(path, "PUT", {"allowed_roots": roots[1:]})
        check_scope(key, roots[1])
        rotated = api(path + "/rotate", "POST", {})["token"]
        credentials.append(rotated)
        rpc(key, want=401)
        check_scope(rotated, roots[1])
        api("logout", "POST", {})
        api("session", want=401)
        request("/api/login", "POST", {"token": rotated}, headers={"Origin": session["Origin"]}, want=401)
        login()

    with serve() as (admin, mcp, tls):
        assert ca.read_bytes() == original_ca
        request("/api/session", headers={"Cookie": session["Cookie"]}, want=401)
        session.clear()
        login()
        assert [k["name"] for k in api("access")["keys"]] == ["Laptop"]
        rpc(key, want=401)
        check_scope(rotated, roots[1])
        api(path, "DELETE")
        rpc(rotated, want=401)
        assert not api("access")["keys"]
    print("Verified HTTPS, admin sessions, CSRF, MCP key scopes, rotation, restart and revocation")


if __name__ == "__main__":
    with tempfile.TemporaryDirectory() as tmp:
        check(Path(sys.argv[1]).resolve(strict=True), Path(tmp).resolve())
