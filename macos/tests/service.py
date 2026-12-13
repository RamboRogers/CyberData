# Copyright 2026 Matthew Rogers
# SPDX-License-Identifier: Apache-2.0

"""Check the built helper with an isolated database, Unix socket and loopback ports."""

import fcntl
import os
from pathlib import Path
import socket
import subprocess
import tempfile
import time


def main():
    base = Path(__file__).resolve().parents[1]
    bundle = base.parent / "bin" / "CyberData.app"
    helper = bundle / "Contents" / "Helpers" / "cyberdata"
    subprocess.run(["codesign", "--verify", "--deep", "--strict", bundle], check=True)
    metadata = subprocess.check_output(["go", "version", "-m", helper], text=True)
    assert "CGO_ENABLED=0" in metadata
    with tempfile.TemporaryDirectory(dir="/tmp") as temp, socket.socket() as busy:
        state = Path(temp) / "state"
        env = dict(os.environ, CYBERDATA_STATE_DIR=str(state), CYBERDATA_SOCKET=str(state / "test.sock"))
        checks = Path(temp) / "service-checks"
        subprocess.run(["xcrun", "swiftc", "-swift-version", "6", "-warnings-as-errors",
                        "-parse-as-library", base / "Dashboard.swift", base / "LocalService.swift",
                        base / "tests" / "LocalServiceChecks.swift", "-o", checks], check=True)
        busy.bind(("127.0.0.1", 0))
        busy.listen()
        with socket.socket() as available, socket.socket() as second:
            available.bind(("127.0.0.1", 0))
            second.bind(("127.0.0.1", 0))
            port = str(available.getsockname()[1])
            other = str(second.getsockname()[1])
        subprocess.run([checks, helper, port, str(busy.getsockname()[1]), state, other],
                       check=True, timeout=45, env=env)
        with (state / "daemon.lock").open() as lock:
            for _ in range(150):
                try:
                    fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
                    break
                except BlockingIOError:
                    time.sleep(0.1)
            else:
                raise AssertionError("Helper survived the end of its owner's lifetime pipe")
        print("Signed bundle, CGO-free helper and parent-exit shutdown passed")


if __name__ == "__main__":
    main()
