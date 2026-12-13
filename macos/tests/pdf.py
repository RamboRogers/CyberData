# Copyright 2026 Matthew Rogers
# SPDX-License-Identifier: Apache-2.0

"""Check the packaged Go PDF pipeline with the existing generated test documents.

Swift is used only to create the fixtures on a Mac. To exercise the exact same
test on Linux set CYBERDATA_FIXTURES to the fixture directory and CYBERDATA_BIN
to the Linux executable.
"""
import base64
import json
import os
from pathlib import Path
import subprocess
import tempfile


def main():
    root = Path(__file__).resolve().parents[2]
    exe = Path(os.environ.get("CYBERDATA_BIN", root / "bin/CyberData.app/Contents/Helpers/cyberdata"))
    with tempfile.TemporaryDirectory() as tmp:
        fixtures = os.environ.get("CYBERDATA_FIXTURES")
        if not fixtures:
            subprocess.run(["xcrun", "swift", root / "macos/tests/pdfFixture.swift", tmp], check=True)
        directory = Path(fixtures or tmp)

        def read(operation="", page=1, count=1, render=True, name="mixed.pdf", **options):
            info = (directory / name).stat()
            request = dict(Root=str(directory), RelativePath=name,
                           Signature=f"{info.st_dev}:{info.st_ino}:{info.st_size}:{info.st_mtime_ns}",
                           Operation=operation, Selector=dict(kind="pages", start=page, count=count),
                           Budget=dict(MaxSourceBytes=8 << 20, MaxPDFPages=3,
                                       MaxTextTokens=2048, RenderPDFScans=render), **options)
            env = dict(GOMAXPROCS="1", CYBERDATA_WASM_CACHE=str(Path(tmp) / "wasm"))
            result = subprocess.run([exe, "__sample"], input=json.dumps(request).encode(),
                                    capture_output=True, timeout=60, check=True, env=env)
            assert len(result.stdout) <= 16 << 20
            assert b"North Harbor" not in result.stderr
            return json.loads(result.stdout)

        sample = read()["Sample"]
        first, scan, blank = sample["PDF"]["Pages"]
        assert "Café Méridien" in first["Text"]
        assert first["Method"] == "text"
        assert scan["Method"] == "scan" and not scan["Text"]
        assert blank["Method"] == "empty" and not blank["Image"]
        assert sample["PDF"]["Total"] == 5
        assert "lighthouse" not in sample["Text"]
        assert not read(render=False)["Sample"]["PDF"]
        jpeg = base64.b64decode(read("pdf_page", 2)["Image"])
        assert jpeg.startswith(b"\xff\xd8") and jpeg.endswith(b"\xff\xd9") and len(jpeg) <= 2 << 20
        assert "amber lighthouse" in read("read", 4)["Read"]["content"]
        assert read("find", Query="lighthouse")["Matches"][0]["selector"]["start"] == 4
        assert read("pdf_page", 6)["Code"] == "invalid_selector"
        assert read(name="locked.pdf")["Code"] == "encrypted"
        print("Embedded PDFium, Unicode, sparse page rendering, local reads and encryption passed")


if __name__ == "__main__":
    main()
