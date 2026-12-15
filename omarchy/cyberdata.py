# Copyright 2026 Matthew Rogers
# SPDX-License-Identifier: Apache-2.0

"""Report only display-safe CyberData status and run local operator actions."""

from datetime import datetime
from http.client import HTTPConnection, HTTPException
from http.cookies import CookieError, SimpleCookie
import json
from pathlib import Path
import re
import shutil
import signal
import subprocess
import sys
import time

HOST = "127.0.0.1"
DEADLINE_SECONDS = 10
ACTIONS = {
    "pause": ("pause", {"paused": True}),
    "resume": ("pause", {"paused": False}),
    "scan": ("scan", {}),
    "retry": ("retry-dead", {}),
    **{f"pause-{n}": ("pause", {"paused": True, "minutes": n}) for n in (15, 60, 240, 1440)},
}
FAILURES = (OSError, HTTPException, CookieError, KeyError, TypeError, ValueError, OverflowError, RecursionError)


def request(port, route, data=None, headers=None):
    # HTTPConnection never consults proxies or follows redirects.
    client = HTTPConnection(HOST, port, timeout=5)
    try:
        client.request("GET" if data is None else "POST", "/api/" + route,
                       None if data is None else json.dumps(data), headers or {})
        response = client.getresponse()
        if not 200 <= response.status < 300:
            raise HTTPException()
        result = json.loads(response.read(4 * 1024 * 1024))
        if not isinstance(result, dict):
            raise ValueError()
        return result, response.getheader("Set-Cookie", "")
    finally:
        client.close()


def perform(port, action):
    route, body = ACTIONS[action]
    session, cookie = request(port, "session")
    token = session["csrf_token"]
    value = SimpleCookie(cookie)["cyberdata_session"].value
    if not all(re.fullmatch("[a-f0-9]+", field) for field in (token, value)):
        raise ValueError()
    request(port, "indexing/" + route, body, {
        "Content-Type": "application/json",
        "Cookie": "cyberdata_session=" + value,
        "X-CyberData-CSRF": token,
    })


def status(port):
    raw, _ = request(port, "status")
    paused = raw["indexing_paused"]
    roots = raw["roots"] or []
    queue = raw["queue"]
    running, queued, failed = queue["leased"], queue["queued"], queue["dead"]
    files, folders, scans = raw["total_files"], len(roots), raw["active_scans"]
    if type(paused) is not bool or not isinstance(roots, list) or not all(
            type(n) is int and n >= 0 for n in (running, queued, failed, files, scans)):
        raise ValueError()
    unavailable = any(root["health"] == "offline" for root in roots)
    headline = next((text for condition, text in (
        (paused, "Indexing paused"),
        (scans, "Scanning folders"),
        (running, "Indexing"),
        (failed, "Jobs need attention"),
        (unavailable, "Folder unavailable"),
        (not folders, "Add a folder to begin"),
        (queued, "Waiting to index"),
        (raw["status"] == "degraded", "Limited functionality"),
    ) if condition), "Ready")
    counts = [(running, "running"), (queued, "queued"), (failed, "failed")]
    jobs = " · ".join(f"{n:,} {label}" for n, label in counts if n)
    inventory = f"{files:,} file{'s' if files != 1 else ''} · {folders:,} folder{'s' if folders != 1 else ''}"
    schedule = "Schedules resume with indexing" if paused else "No upcoming scans"
    stamp = raw.get("resume_at" if paused else "next_scan_at")
    if stamp and (paused or folders):
        schedule = ("Resumes  " if paused else "Next scan  ") + datetime.fromtimestamp(stamp / 1000).strftime("%a %H:%M")
    return dict(online=True, headline=headline, inventory=inventory, jobs=jobs or "No pending jobs",
                schedule=schedule, paused=paused, failures=failed, folders=folders, scanning=scans > 0,
                attention=failed > 0 or unavailable, error="")


def start(port):
    try:
        return status(port)
    except ConnectionRefusedError:
        pass
    local = Path.home() / ".local/bin/cyberdata"
    binary = str(local) if local.is_file() else shutil.which("cyberdata")
    if not binary or not Path(binary).is_absolute():
        raise FileNotFoundError()
    child = subprocess.Popen([binary, "serve", "--listen", f"{HOST}:{port}"],
                             stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL,
                             stderr=subprocess.DEVNULL, start_new_session=True)
    deadline = time.monotonic() + 8
    while child.poll() is None and time.monotonic() < deadline:
        time.sleep(0.2)
        try:
            return status(port)
        except ConnectionRefusedError:
            continue
    raise OSError()


class DeadlineExceeded(Exception):
    """Abort the entire command, including any follow-up status request."""


def expire(signum, frame):
    raise DeadlineExceeded()


def run(args):
    offline = dict(online=False, headline="Offline", inventory="", jobs="Start CyberData or check the dashboard port.",
                   schedule="", paused=False, failures=0, folders=0, scanning=False, attention=True, error="")
    if len(args) != 2 or args[0] not in (*ACTIONS, "start", "status") or not (
            re.fullmatch("[0-9]{1,5}", args[1]) and 1 <= int(args[1]) <= 65535):
        return dict(offline, error="Invalid command or port.")
    action, port = args[0], int(args[1])
    offline["inventory"] = f"{HOST}:{port}"
    # The socket timeout alone resets whenever a slow server sends another byte.
    signal.signal(signal.SIGALRM, expire)
    signal.alarm(DEADLINE_SECONDS)
    try:
        return execute(action, port, offline)
    except DeadlineExceeded:
        return dict(offline, error="CyberData timed out. Refresh to check its status.")
    finally:
        signal.alarm(0)


def execute(action, port, offline):
    if action == "start":
        try:
            return start(port)
        except FileNotFoundError:
            return dict(offline, error="Install CyberData in ~/.local/bin or PATH.")
        except FAILURES:
            return dict(offline, error="Could not start CyberData. Check the port and service.")
    error = ""
    if action in ACTIONS:
        try:
            perform(port, action)
        except FAILURES:
            error = "Request failed. Check Activity and try again."
    try:
        return dict(status(port), error=error)
    except ConnectionRefusedError:
        return dict(offline, error=error)
    except FAILURES:
        return dict(offline, error=error or "Check the dashboard port and service.")


if __name__ == "__main__":
    print(json.dumps(run(sys.argv[1:]), separators=(",", ":")))
