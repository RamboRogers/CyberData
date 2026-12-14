# Copyright 2026 Matthew Rogers
# SPDX-License-Identifier: Apache-2.0

"""Exercise optional media sampling with synthetic files and a disposable local vision server."""

import argparse
import base64
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
from pathlib import Path
import secrets
import shutil
import socket
import struct
import subprocess
import tempfile
import threading
import time
import urllib.error
import urllib.request


class Vision(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_POST(self):
        req = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        user = req["messages"][-1]["content"]
        self.server.requests.append(user)
        if isinstance(user, list):
            answer = {"summary": "Synthetic test pattern with chromatic swatches."}
        else:
            # Recommend labeling everything. The service still decides which files need pixels.
            groups = json.loads(user)
            action = "label_selected" if groups["content_labeling_allowed"] else "extract_titles"
            answer = {"recommendations": [
                {"group_id": group["group_id"], "action": action, "reason": "Review unnamed media"}
                for group in groups["groups"]
            ]}
        data = json.dumps({"choices": [{"message": {"content": json.dumps(answer)}}]}).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)


def fixtures(directory, ffmpeg):
    media = directory / "Media library"
    private = directory / "Names only"
    local = directory / "No content grant"
    for folder in (media, private, local):
        folder.mkdir()

    def run(*args):
        subprocess.run([ffmpeg, "-nostdin", "-v", "error", *args], check=True, timeout=30)

    movie = media / "VID_0001.mp4"
    run("-f", "lavfi", "-i", "testsrc2=size=320x180:rate=8:duration=6", "-c:v", "mpeg4", "-q:v", "4", movie)
    data = movie.read_bytes()
    assert 0 < data.index(b"mdat") < data.index(b"moov"), "Expected a trailing movie header"
    run("-i", movie, "-c", "copy", media / "VID_0002.mkv")
    run("-i", movie, "-c", "copy", "-metadata", "title=Zircon Lighthouse", media / "VID_0003.mkv")
    photo = media / "IMG_0001.jpg"
    run("-i", movie, "-frames:v", "1", photo)
    # A single EXIF Make entry points to byte 26 of the TIFF header. Only
    # the allowlisted string should be indexed, and the preview strips APP1.
    make = b"Asteroptics\0"
    exif = (b"Exif\0\0II" + struct.pack("<HIH", 42, 8, 1)
            + struct.pack("<HHIII", 0x010F, 2, len(make), 26, 0) + make + b"private-marker")
    jpeg = photo.read_bytes()
    photo.write_bytes(jpeg[:2] + b"\xff\xe1" + struct.pack(">H", len(exif) + 2) + exif + jpeg[2:])
    shutil.copyfile(movie, media / "Family picnic at the lake.mp4")
    shutil.copyfile(movie, local / "VID_0010.mp4")
    shutil.copyfile(movie, private / "VID_0020.mp4")
    return [
        {"id": "media", "path": str(media), "allow_content": True},
        {"id": "local", "path": str(local), "allow_content": False},
        {"id": "private", "path": str(private), "names_only": True},
    ]


def check_visuals(requests, state, expected):
    # Count calls across restarts and check that encoded previews stayed ephemeral.
    database = b"".join(p.read_bytes() for p in state.glob("cyberdata.db*"))
    assert b"private-marker" not in database
    prompts = []
    for user in requests:
        assert "VID_0020.mp4" not in str(user)
        assert isinstance(user, list), "media-only folders should not trigger extra text model calls"
        prompts.append(" ".join(m["text"] for m in user if m["type"] == "text"))
        urls = [m["image_url"]["url"] for m in user if m["type"] == "image_url"]
        assert len(urls) == 1 and urls[0].startswith("data:image/jpeg;base64,")
        payload = urls[0].split(",", 1)[1]
        jpeg = base64.b64decode(payload, validate=True)
        assert jpeg.startswith(b"\xff\xd8") and jpeg.endswith(b"\xff\xd9")
        assert b"Exif\0\0" not in jpeg and b"private-marker" not in jpeg
        assert jpeg[:128] not in database and payload[:128].encode() not in database
    assert len(prompts) == len(expected), prompts
    assert all(sum(name in p for p in prompts) == 1 for name in expected), prompts


def check(binary, directory, model, ffmpeg):
    roots = fixtures(directory, ffmpeg)
    state = directory / "state"
    key = secrets.token_hex(32)
    env = dict(os.environ, HOME=str(directory), USERPROFILE=str(directory), CYBERDATA_MCP_KEY=key,
               CYBERDATA_SOCKET="", CYBERDATA_STATE_DIR=str(state), XDG_CACHE_HOME=str(directory / "cache"))
    profile = {"adapter": "openai_chat", "model": "test-vision", "modalities": ["text", "image"],
               "endpoint": "http://127.0.0.1:%d/v1/chat/completions" % model.server_port}
    settings = {"roots": roots, "models": {"summarizer": {"active_profile": "vision", "profiles": {"vision": profile}}}}
    settings["http_mcp"] = {"enabled": True, "listen": "127.0.0.1:0", "auth_token_env": "CYBERDATA_MCP_KEY",
                            "allowed_roots": ["media"]}
    config = directory / "cyberdata.yaml"
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))

    def api(path, data=None):
        req = urllib.request.Request("http://" + address + "/api/" + path,
                                     data=json.dumps(data).encode() if data is not None else None,
                                     headers={"Content-Type": "application/json"})
        with opener.open(req, timeout=10) as response:
            return json.load(response)

    def remote(endpoint, name, arguments):
        body = {"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": {"name": name, "arguments": arguments}}
        req = urllib.request.Request(endpoint, data=json.dumps(body).encode(), headers={
            "Accept": "application/json, text/event-stream", "Content-Type": "application/json",
            "MCP-Protocol-Version": "2025-11-25", "Authorization": "Bearer " + key,
        })
        with opener.open(req, timeout=10) as response:
            return json.load(response)["result"]

    def search(query):
        response = api("search", {"query": query, "mode": "keyword"})
        return {hit["filename"]: hit["file_id"] for hit in response["results"]}

    for phase in ("metadata", "frames", "restart"):
        frames = phase != "metadata"
        expected_visuals = {"IMG_0001.jpg"}
        if frames:
            settings["sampling"] = {"ffmpeg_path": str(ffmpeg)}
            expected_visuals.update({"VID_0001.mp4", "VID_0002.mkv"})
        config.write_text(json.dumps(settings), encoding="utf-8")
        with socket.socket() as sock:
            sock.bind(("127.0.0.1", 0))
            address = "127.0.0.1:%d" % sock.getsockname()[1]
        started = time.time_ns() // 1_000_000
        proc = subprocess.Popen([binary, "serve", "--config", config, "--listen", address, "--exit-on-stdin-close"],
                                stdin=subprocess.PIPE, env=env)
        try:
            until = time.monotonic() + 60
            status = {}
            idle_since = None
            while proc.poll() is None and time.monotonic() < until:
                try:
                    status = api("status")
                    queue = status["queue"]
                    assert not queue["dead"], (phase, queue)
                    # Curation can enqueue previews just after the last scan completes.
                    scanned = status["total_files"] == 7 and all(
                        r.get("last_complete_scan_at", 0) >= started for r in status["roots"])
                    if scanned and not (status["active_scans"] or queue["queued"] or queue["leased"]):
                        idle_since = idle_since or time.monotonic()
                        if time.monotonic() - idle_since > 1:
                            break
                    else:
                        idle_since = None
                except urllib.error.HTTPError:
                    raise
                except urllib.error.URLError:
                    pass
                time.sleep(0.2)
            else:
                raise AssertionError((phase, "Service exited or timed out", proc.poll(), status.get("queue")))

            details = {name: api("files/" + file_id) for name, file_id in search("").items()}
            endpoint = status["http_mcp_endpoint"]
            result = remote(endpoint, "search_files", {"query": "Zircon", "mode": "keyword", "file_family": "video"})
            assert [r["filename"] for r in result["structuredContent"]["results"]] == ["VID_0003.mkv"]
            denied = remote(endpoint, "inspect_file", {"file_id": details["VID_0010.mp4"]["file"]["file_id"]})
            assert denied["isError"]
            assert set(search("Zircon")) == {"VID_0003.mkv"}
            assert details["VID_0003.mkv"]["file"]["facts"]["title"] == "Zircon Lighthouse"
            assert details["IMG_0001.jpg"]["file"]["facts"]["camera_make"] == "Asteroptics"
            assert set(search("Asteroptics")) == {"IMG_0001.jpg"}
            private = details["VID_0020.mp4"]
            assert private["names_only"] and "sample" not in private and "summary" not in private
            for name, det in details.items():
                if name == "VID_0020.mp4":
                    continue
                facts, sample = det["file"]["facts"], det["sample"]
                assert 0 < sample["source_bytes_read"] <= 8 << 20, name
                assert (facts["width"], facts["height"]) == (320, 180), (name, facts)
                if name.endswith(".jpg"):
                    assert sample["sample_method"] == "image_preview"
                    continue
                assert abs(facts["duration_ms"] - 6000) < 250 and facts["codecs"], (name, facts)
                if frames and name in ("VID_0001.mp4", "VID_0002.mkv"):
                    assert sample["sample_method"] == "video_frames", (name, sample)
                    read = remote(endpoint, "inspect_file", {"file_id": det["file"]["file_id"]})["structuredContent"]
                    assert read["file"]["facts"]["frame_times_ms"] == facts["frame_times_ms"]
                    times = [r.get("start_ms", 0) for r in sample["sample_range"] if r["kind"] == "frame"]
                    assert times == facts["frame_times_ms"]
                    assert 1 <= len(times) <= 3 and times == sorted(set(times)) and 0 <= times[0] <= times[-1] < 6000
                else:
                    expected = "mp4_metadata" if name.endswith(".mp4") else "matroska_metadata"
                    assert sample["sample_method"] == expected, (name, sample)
                    assert det.get("summary", {}).get("summary_model") == "local-metadata", (name, det.get("summary"))
            visual_hits = set(search("chromatic"))
            assert visual_hits == expected_visuals, (phase, visual_hits, expected_visuals)
        finally:
            proc.stdin.close()
            try:
                proc.wait(timeout=15)
            except subprocess.TimeoutExpired:
                proc.kill()
                proc.wait()
                raise
        assert proc.returncode == 0
        check_visuals(model.requests, state, expected_visuals)
        print(f"{phase} passed, {len(expected_visuals)} cumulative visual requests")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("binary", type=Path)
    parser.add_argument("--ffmpeg", type=Path, default=shutil.which("ffmpeg"), help="FFmpeg executable (default: PATH)")
    args = parser.parse_args()
    if args.ffmpeg is None:
        parser.error("install FFmpeg or provide --ffmpeg to run this optional check")
    with tempfile.TemporaryDirectory() as tmp, ThreadingHTTPServer(("127.0.0.1", 0), Vision) as server:
        server.requests = []
        threading.Thread(target=server.serve_forever, daemon=True).start()
        try:
            check(args.binary.resolve(strict=True), Path(tmp).resolve(), server, args.ffmpeg.resolve(strict=True))
        finally:
            server.shutdown()
