# CyberData software notices

CyberData is licensed under the [Apache License, Version 2.0](LICENSE). See [NOTICE](NOTICE) for the project attribution. Third-party components retain their own copyrights and license terms. CyberData distributions include this file, `LICENSE`, `NOTICE` and the complete `licenses/` directory.

## Go components

[Go notices and license texts](licenses/GO-NOTICES.txt) cover the Go runtime and nonstandard modules linked by the CGO-disabled service on macOS arm64 and on Linux and Windows amd64/arm64. The section headings identify the versions. They include the license and patent grants for the Go packages, the MCP SDK’s MIT/Apache transition notice, wazero’s NOTICE, YAML’s NOTICE and the third-party material distributed by modernc.

| Component | Terms |
| --- | --- |
| Go, golang.org/x packages, fsnotify, godbus/dbus, google/uuid, bigfft, uritemplate, modernc.org packages | BSD-style licenses, with separate component notices for translated libraries and public-domain SQLite |
| go-humanize, jsonschema-go, go-pdfium, go-isatty, go-strftime, go-winio, Segment packages | MIT |
| Model Context Protocol Go SDK, yaml.v3 | MIT and Apache-2.0, by component |
| go-commons-pool/v2, wazero | Apache-2.0 |

## PDFium and WebAssembly

This software is based in part on the work of the Independent JPEG Group.

Portions of this software are copyright © 1996–2026 The FreeType Project (www.freetype.org). All rights reserved.

[PDFium and WebAssembly notices](licenses/PDFIUM-NOTICES.txt) include the upstream PDFium license, build-project notice and third-party license texts. These cover the IJG README, FreeType, libjpeg-turbo, libpng, OpenJPEG, LCMS, zlib, Brotli, ICU, HarfBuzz, Abseil, AGG 2.3, Highway, Dragonbox, fast_float, simdutf and runtime libraries. The PDFium license contains modified BSD and Apache-2.0 terms.

| Artifact | Provenance |
| --- | --- |
| Go wrapper and embedded module | [klippa-app/go-pdfium v1.21.6](https://github.com/klippa-app/go-pdfium/tree/22600e4ffc381523f0da182902cc60d7f09e233c). The [binary update](https://github.com/klippa-app/go-pdfium/commit/a612e48ac17c3bf7fafb157d29952d50ba8daca4) identifies PDFium 8193. SHA-256 of `internal/pdfium_wasm/pdfium.wasm` is `f418f31e8d51cbc3619730ceb536ff45edcfd1548c57406c56af3b752d42dada`. |
| PDFium | [Chromium branch 8193](https://pdfium.googlesource.com/pdfium/+/ae33e57aff13857a4dd73b4bf59d399ab6d51da7/) and its [dependency pins](https://pdfium.googlesource.com/pdfium/+/ae33e57aff13857a4dd73b4bf59d399ab6d51da7/DEPS). |
| WebAssembly build | The [wrapper’s build notes](https://github.com/klippa-app/go-pdfium/blob/22600e4ffc381523f0da182902cc60d7f09e233c/NATIVE_VS_WEBASSEMBLY.md) identify the [wasm-standalone build and patches](https://github.com/jerbob92/pdfium-binaries/tree/990f07d6d61e11968807b1bfbaeff9e400b41165). That revision targets 8165. The [8193 header patch](https://github.com/bblanchon/pdfium-binaries/commit/02feff9f75486f5caac18147db45087b6ffbbec6) applies to the newer headers. This candidate recipe has yet to be verified against the embedded binary. |
| Third-party notices | The [8193 release](https://github.com/bblanchon/pdfium-binaries/releases/tag/chromium%2F8193) provided the baseline license files in `pdfium-linux-x64.tgz`, verified against the published SHA-256 `36c4e0662cd8189e43a67632dc39ed895ff80d68d51213058f17cc2d186845d3`. These are same-revision notices. The WebAssembly port uses a separate build. Additional notices cover [Brotli](https://chromium.googlesource.com/chromium/src/third_party/brotli/+/803ac71664ad62af1de39ff55e63ebbe07006fc8/LICENSE) and [Emscripten and its runtime libraries](https://github.com/emscripten-core/emscripten/tree/42f14074fefce506cfd3927922db1e1d6b967258). |

## Dashboard fonts

The unmodified bundled font files are separately licensed assets under the SIL Open Font License 1.1. The [OFL FAQ on software bundling](https://openfontlicense.org/ofl-faq/) explains how these terms coexist with software licenses.

- Space Grotesk. Copyright 2020 The Space Grotesk Project Authors. [License](licenses/SpaceGrotesk-OFL.txt) and [upstream](https://github.com/google/fonts/tree/97b86ff6f36da243cc5de16185f9e82eebec2970/ofl/spacegrotesk).
- JetBrains Mono. Copyright 2020 The JetBrains Mono Project Authors. [License](licenses/JetBrainsMono-OFL.txt) and [upstream](https://github.com/google/fonts/tree/97b86ff6f36da243cc5de16185f9e82eebec2970/ofl/jetbrainsmono).

## Release verification

Run `python3 scripts/check-licenses.py` in the source tree with the pinned toolchain and dependencies cached. It checks the project license and attribution, compares the Go notices with the actual release dependencies, and verifies the PDFium module, fonts and license files. After reviewing dependency changes, `python3 scripts/check-licenses.py --write` refreshes the Go notices. Recheck font and PDFium notices separately when those components change.

The pinned Go module supplies a precompiled WebAssembly file. Its digest identifies the bytes in the release. The upstream build recipe has not been independently reproduced. The Emscripten link identifies the license text reviewed. The precise compiler version used for this module remains unconfirmed.
