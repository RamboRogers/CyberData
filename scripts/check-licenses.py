# Copyright 2026 Matthew Rogers
# SPDX-License-Identifier: Apache-2.0

"""Verify the Apache license, attribution, third-party files and cached Go notices."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import subprocess

ROOT = Path(__file__).resolve().parents[1]
PDFIUM = "github.com/klippa-app/go-pdfium"
WASM_SHA256 = "f418f31e8d51cbc3619730ceb536ff45edcfd1548c57406c56af3b752d42dada"
GO_NOTICES = ROOT / "licenses/GO-NOTICES.txt"
REVIEWED_FILES = {
    # Canonical Apache License 2.0 from https://www.apache.org/licenses/LICENSE-2.0.txt
    "LICENSE": "cfc7749b96f63bd31c3c42b5c471bf756814053e847c10f3eb003417bc523d30",
    "NOTICE": "73c6b4e71d6c1555c5db98e88f43944fdbb70ccace02736e91bc9af2d6bbfdfa",
    "licenses/JetBrainsMono-OFL.txt": "b2fe5e8987594e9ffd1d2ca52a2f5d73eb8335243893c5d6254b5ad69269591d",
    "licenses/PDFIUM-NOTICES.txt": "7fcd9eb82190ba8c371f05c8ffde329f50856d749f1ae4abe6d91c60b2455701",
    "licenses/SpaceGrotesk-OFL.txt": "564ce565c371c5e5bbf286006565a7c9aa55a9f56e7ca58d56e05d649dd61a72",
    "internal/web/assets/fonts/jetbrains-mono-400.woff2": "14425ba9c695763c1547f48a206b7aa60350a33ae23de09f0407877f3fcd89eb",
    "internal/web/assets/fonts/jetbrains-mono-500.woff2": "cb182feeed4d798ff6961d3c79f7026279448fca0676438aaecb21f3fc39553a",
    "internal/web/assets/fonts/space-grotesk-400.woff2": "65fd17fcbd2e2f522940b5f67ead3d23329e02891aa5495e74d11a499c0b0673",
    "internal/web/assets/fonts/space-grotesk-500.woff2": "1b1a8131d9edf975d9decee81e2f2bf504812f7a4f498e5500f28a613e22e64c",
    "internal/web/assets/fonts/space-grotesk-600.woff2": "685bbbf69fa616df1ef81847c85fc76be097ddfb3468ff2257be54511ab3130f",
    "internal/web/assets/fonts/space-grotesk-700.woff2": "35f8aec56cfd5cbfdb03cc68733a54a0b05bb3617ffcd5fd332badc0b045ca55",
}


def go(*args, **environment):
    return subprocess.check_output(["go", *args], cwd=ROOT, text=True,
                                   env=dict(os.environ, GOPROXY="off", GOTOOLCHAIN="local", **environment)).strip()


def section(source, files):
    parts = []
    for path in files:
        text = path.read_text(encoding="utf-8")
        parts.append(f"\n{'=' * 72}\n{source} / {path.name}\n{'=' * 72}\n\n{text}\n")
    return "".join(parts)


def generate():
    manifest = json.loads(go("mod", "edit", "-json"))
    if manifest.get("Replace"):
        raise SystemExit("Review module replacements before preparing a release.")
    goroot = Path(go("env", "GOROOT"))
    license_file = goroot / "LICENSE"
    if not license_file.is_file():
        license_file = goroot.parent / "LICENSE"  # Homebrew installation
    if not license_file.is_file():
        raise SystemExit("Cannot locate the Go toolchain LICENSE.")
    runtime = [license_file]
    if (goroot / "PATENTS").is_file():
        runtime.append(goroot / "PATENTS")
    output = ["CyberData Go dependency notices\n", section(go("env", "GOVERSION"), runtime)]
    modules = set()
    template = "{{if and .Module (not .Module.Main)}}{{.Module.Path}}|{{.Module.Version}}|{{.Module.Dir}}{{end}}"
    for system, arch, tags in (("darwin", "arm64", "cyberdata_nojit"), ("darwin", "arm64", ""),
                              ("linux", "amd64", ""), ("linux", "arm64", ""),
                              ("windows", "amd64", ""), ("windows", "arm64", "")):
        lines = go("list", "-mod=readonly", "-tags=" + tags, "-deps", "-f", template, "./cmd/cyberdata",
                   CGO_ENABLED="0", GOOS=system, GOARCH=arch)
        modules.update(line for line in lines.splitlines() if line)
    for line in sorted(modules):
        module, version, directory = line.split("|")
        if not directory:
            raise SystemExit(f"Missing local module {module}@{version}. Prepare dependencies first.")
        source = Path(directory)
        if module == PDFIUM:
            wasm = source / "internal/pdfium_wasm/pdfium.wasm"
            if hashlib.sha256(wasm.read_bytes()).hexdigest() != WASM_SHA256:
                raise SystemExit("Unreviewed PDFium binary. Audit its sources and third-party notices.")
        files = sorted(p for p in source.iterdir()
                       if p.is_file() and p.name.startswith(("LICENSE", "NOTICE", "COPYING", "PATENTS")))
        if not files:
            raise SystemExit(f"No license found in {module}@{version}. Review manually.")
        output.append(section(f"{module}@{version}", files))
    return "".join(output).encode("utf-8")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--write", action="store_true", help="Write notices after reviewing any changes.")
    args = parser.parse_args()
    assets = {f.relative_to(ROOT).as_posix() for f in (ROOT / "internal/web/assets/fonts").glob("*.woff2")}
    if assets != {f for f in REVIEWED_FILES if f.endswith(".woff2")}:
        raise SystemExit("The font set changed. Review attribution and OFL terms.")
    for name, digest in REVIEWED_FILES.items():
        if hashlib.sha256((ROOT / name).read_bytes()).hexdigest() != digest:
            raise SystemExit(f"Review changed license, notice or asset {name}.")
    notices = generate()
    if args.write:
        GO_NOTICES.write_bytes(notices)
    if GO_NOTICES.read_bytes() != notices:
        raise SystemExit("Go notices changed. Review licenses and run with --write.")
    print("Apache-2.0, NOTICE, fonts, PDFium and Go notices verified for macOS arm64 and Linux/Windows amd64/arm64.")
