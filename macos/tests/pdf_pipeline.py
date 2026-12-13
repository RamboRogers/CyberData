# Copyright 2026 Matthew Rogers
# SPDX-License-Identifier: Apache-2.0

"""End-to-end checks for the signed helpers using a disposable loopback VLM."""

import base64
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
from pathlib import Path
import socket
import subprocess
import tempfile
import threading
import time
import urllib.request


class Model(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_POST(self):
        req = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        user = req["messages"][-1]["content"]
        if isinstance(user, list):
            self.server.images.append(user)
            result = json.dumps({
                "document_type": "Survey",
                "summary": "The page describes an inspection.",
                "key_facts": ["Harbor location: North"],
                "visuals": "Reference followed by date and depth.",
            }) + "\n---TRANSCRIPT---\nReference 478291\nReported depth 87 meters"
        else:
            self.server.prompts.append(user)
            groups = json.loads(user)["groups"]
            result = json.dumps({"recommendations": [
                {"group_id": g["group_id"], "action": "extract_titles", "reason": "Check scan"}
                for g in groups
            ]})
        data = json.dumps({"choices": [{"message": {"content": result}}]}).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)


def wait_for(test):
    until = time.monotonic() + 35
    while time.monotonic() < until:
        try:
            if test():
                return
        except urllib.error.URLError:
            pass
        time.sleep(0.2)
    raise AssertionError("Timed out waiting for the test index")


def check(directory, model):
    folder = directory / "fixtures"
    folder.mkdir()
    subprocess.run(["xcrun", "swift", Path(__file__).with_name("pdfFixture.swift"), folder], check=True)
    (folder / "locked.pdf").unlink()
    (folder / "zero.pdf").touch()
    # The PDF signature must take precedence over the misleading extension.
    (folder / "mixed.pdf").rename(folder / "mixed.jpg")
    binary = Path(__file__).resolve().parents[2] / "bin/CyberData.app/Contents/Helpers/cyberdata"
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        address = "127.0.0.1:%d" % sock.getsockname()[1]
    opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor())
    token = ""

    def api(path, payload=None):
        req = urllib.request.Request("http://" + address + "/api/" + path,
                                     data=json.dumps(payload).encode() if payload is not None else None,
                                     headers={"Content-Type": "application/json", "X-CyberData-CSRF": token})
        return json.load(opener.open(req, timeout=20))

    proc = subprocess.Popen([binary, "serve", "--listen", address, "--state-dir", directory / "state",
                             "--socket", directory / "test.sock"])
    try:
        wait_for(lambda: api("status")["pdf_reader_available"])
        token = api("session")["csrf_token"]
        api("models", dict(role="summarizer", adapter="openai_chat", profile_id="mock",
                           model_id="test-vlm", endpoint="http://127.0.0.1:%d/chat" % model.server_port,
                           modalities=["text", "image"], activate=True))
        api("folders", dict(path=str(folder), allow_content=True))
        wait_for(lambda: api("pdf/status")["vlm"] == 1)
        assert api("status")["total_files"] == 1
        assert all("zero.pdf" not in p for p in model.prompts)
        hits = api("search", dict(query="478291", mode="keyword"))["results"]
        assert len(hits) == 1
        path = "files/" + hits[0]["file_id"]
        det = api(path)
        assert det["file"]["file_family"] == "pdf"
        assert det["sample"]["sample_method"] == "pdf_vlm_mixed"
        assert "478291" in det["sample"]["sample_text"] and "lighthouse" not in det["sample"]["sample_text"]
        assert det["summary"]["generated"]["pages"][0]["page"] == 2
        assert "Harbor location" not in det["sample"]["sample_text"]
        assert api("search", dict(query="Harbor location", mode="keyword"))["results"]
        matches = api(path + "/find", dict(query="478291"))["matches"]
        assert len(matches) == 1 and matches[0]["selector"]["start"] == 2
        read = api(path + "/read", dict(file_revision=1, selector=matches[0]["selector"]))
        assert "478291" in read["content"] and "VLM" in read["content"]
        assert len(model.images) == 1
        images = [m["image_url"]["url"] for m in model.images[0] if m["type"] == "image_url"]
        assert len(images) == 1 and base64.b64decode(images[0].split(",", 1)[1]).startswith(b"\xff\xd8")
        print("Automatic VLM, structured chart facts, page provenance, local read/find and zero-byte skip passed")
    finally:
        proc.terminate()
        proc.wait(timeout=10)


if __name__ == "__main__":
    with tempfile.TemporaryDirectory(dir="/tmp") as tmp, ThreadingHTTPServer(("127.0.0.1", 0), Model) as server:
        server.images, server.prompts = [], []
        threading.Thread(target=server.serve_forever, daemon=True).start()
        try:
            check(Path(tmp), server)
        finally:
            server.shutdown()
