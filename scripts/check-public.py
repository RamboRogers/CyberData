# Copyright 2026 Matthew Rogers
# SPDX-License-Identifier: Apache-2.0

"""Check the Git index before exporting a public source tree."""
from pathlib import Path, PurePosixPath
import subprocess
import sys

ROOT = Path(__file__).resolve().parents[1]
ROOT_FILES = {"LICENSE", "NOTICE", "README.md", "WHITEPAPER.md", "THIRD_PARTY_NOTICES.md", "go.mod", "go.sum"}
# Keep local tools, private documents, signing inputs and build products out,
# even when staged with git add -f. Review new asset types before shipping.
ASSETS = {
    "docs/cyberdata.example.yaml",
    "docs/demo/Roof Replacement 2024.pdf",
    "docs/media/ai-connect.png",
    "docs/media/cyberdata-overview.mp4",
    "docs/media/folders.png",
    "docs/media/hermes-answer.png",
    "docs/media/overview.png",
    "docs/media/search.png",
    "internal/agentsetup/cyberdata-search/SKILL.md",
    "internal/store/schema.sql",
    "licenses/GO-NOTICES.txt",
    "licenses/JetBrainsMono-OFL.txt",
    "licenses/PDFIUM-NOTICES.txt",
    "licenses/SpaceGrotesk-OFL.txt",
    "macos/Info.plist",
    "omarchy/CyberData.qml",
    "omarchy/LICENSE",
    "omarchy/Mark.qml",
    "omarchy/NOTICE",
    "omarchy/README.md",
    "omarchy/cyberdata.py",
    "omarchy/i18n/en.json",
    "omarchy/manifest.json",
    "omarchy/preview.png",
    "omarchy/verify-linux.sh",
}


def approved(name):
    path = PurePosixPath(name)
    if name == ".github/workflows/platforms.yml":
        return True
    if any(part.startswith(".") for part in path.parts):
        return False
    if name in ROOT_FILES or name in ASSETS:
        return True
    if path.parts[0] in {"internal", "cmd"} and path.suffix == ".go":
        return True
    if name.startswith("internal/web/assets/"):
        return path.suffix in {".js", ".css", ".html", ".svg", ".woff2"}
    if path.parent == PurePosixPath("docs"):
        return path.suffix == ".md" and path.stem.upper() not in {"PRODUCT", "DESIGN"}
    return path.suffix in {
        "licenses": {".txt"},
        "macos": {".sh", ".swift"},
        "macos/tests": {".py", ".swift"},
        "scripts": {".py", ".sh"},
    }.get(str(path.parent), set())


def main():
    files = set()
    problems = []
    entries = subprocess.check_output(["git", "ls-files", "--stage", "-z"], cwd=ROOT)
    for record in entries.split(b"\0"):
        if not record:
            continue
        header, raw = record.split(b"\t", 1)
        mode, _, stage = header.split()
        name = raw.decode("utf-8", "surrogateescape")
        if mode not in (b"100644", b"100755") or stage != b"0" or not approved(name):
            problems.append(f"Review staged path {name!r}")
        files.add(name)
    for name in sorted((ROOT_FILES | ASSETS) - files):
        problems.append(f"Missing public file {name}")
    if problems:
        sys.exit("\n".join(problems))
    print(f"Public path check passed for {len(files)} indexed files.")


if __name__ == "__main__":
    main()
