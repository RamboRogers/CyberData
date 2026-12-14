# Copyright 2026 Matthew Rogers
# SPDX-License-Identifier: Apache-2.0

"""Build unsigned Linux and Windows archives from the current checkout."""

import argparse
import hashlib
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tarfile
import tempfile
import zipfile

ROOT = Path(__file__).resolve().parents[1]
OUTPUT = ROOT / "dist/standalone"
FILES = (
    "LICENSE", "NOTICE", "THIRD_PARTY_NOTICES.md", "licenses/GO-NOTICES.txt",
    "licenses/PDFIUM-NOTICES.txt", "licenses/JetBrainsMono-OFL.txt",
    "licenses/SpaceGrotesk-OFL.txt", "docs/demo/Roof Replacement 2024.pdf",
    "docs/REMOTE_MCP.md", "docs/MEDIA.md", "docs/cyberdata.example.yaml",
)


def build(system, arch, directory):
    name = f"CyberData-{system}-{arch}"
    binary = directory / ("cyberdata.exe" if system == "windows" else "cyberdata")
    env = dict(os.environ, GOOS=system, GOARCH=arch, CGO_ENABLED="0")
    subprocess.run(["go", "build", "-mod=readonly", "-trimpath", "-ldflags=-s -w",
                    "-o", binary, "./cmd/cyberdata"], cwd=ROOT, env=env, check=True)
    files = [(binary, binary.name)] + [(ROOT / path, path) for path in FILES]
    if system == "windows":
        archive = directory / (name + ".zip")
        with zipfile.ZipFile(archive, "w", compression=zipfile.ZIP_DEFLATED) as out:
            for src, dest in files:
                out.write(src, f"{name}/{dest}")
    else:
        archive = directory / (name + ".tar.gz")
        with tarfile.open(archive, "w:gz") as out:
            for src, dest in files:
                info = out.gettarinfo(str(src), f"{name}/{dest}")
                info.uid = info.gid = 0
                info.uname = info.gname = ""
                info.mode = 0o755 if src == binary else 0o644
                with src.open("rb") as stream:
                    out.addfile(info, stream)
    return archive


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--test-native", action="store_true",
                        help="Build only the host archive and test its extracted executable.")
    args = parser.parse_args()
    targets = [(system, arch) for system in ("linux", "windows") for arch in ("amd64", "arm64")]
    if args.test_native:
        host = tuple(subprocess.check_output(["go", "env", "GOOS", "GOARCH"], text=True).splitlines())
        if host not in targets:
            parser.error("native packaging requires Linux or Windows on amd64 or arm64")
        targets = [host]
    OUTPUT.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(dir=OUTPUT) as tmp:
        archives = [build(system, arch, Path(tmp)) for system, arch in targets]
        if args.test_native:
            archive = archives[0]
            shutil.unpack_archive(archive, tmp)
            exe = "cyberdata.exe" if host[0] == "windows" else "cyberdata"
            binary = Path(tmp) / f"CyberData-{host[0]}-{host[1]}" / exe
            checks = ["test-service.py", "test-remote.py"]
            if host[0] == "linux":
                checks.append("test-omarchy.py")
            for check in checks:
                subprocess.run([sys.executable, ROOT / "scripts" / check, binary], check=True)
        sums = Path(tmp) / "SHA256SUMS"
        sums.write_bytes("".join(f"{hashlib.sha256(p.read_bytes()).hexdigest()}  {p.name}\n"
                                 for p in archives).encode())
        for artifact in [*archives, sums]:
            print(artifact.replace(OUTPUT / artifact.name))
