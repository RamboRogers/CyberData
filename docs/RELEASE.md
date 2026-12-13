# CyberData release guide

## Linux and Windows standalone builds

For a source installation, see the [README](../README.md#install). To prepare unsigned archives from the current checkout, run the following with Go and Python 3 at the repository root.

```sh
go mod download
go mod verify
python3 scripts/check-licenses.py
python3 scripts/build-standalone.py
```

The script builds x86-64 (`amd64`) and ARM64 (`arm64`) executables with CGO disabled. It writes Linux tarballs, Windows ZIPs and `SHA256SUMS` under `dist/standalone/`. Each archive includes the license files, notices and sample PDF. Nothing is uploaded.

The **Standalone service** workflow runs `scripts/build-standalone.py --test-native` on each Linux and Windows target. It extracts the new archive and tests the executable before saving the archive as a workflow artifact. When publishing those artifacts, collect all four from the same commit and generate `SHA256SUMS` over the exact files to be published.

Use a clean checkout of the intended revision for release builds. Before publishing, verify each checksum, extract the archive and run [the service test](GUIDE.md#verification) on the target OS using the extracted executable. From the extracted directory, start the dashboard with `./cyberdata serve` on Linux or `.\cyberdata.exe serve` in PowerShell. Keep the executable at a stable path for AI Connect.

## CyberData 0.2.3 for macOS

The [CyberData 0.2.3 release](https://github.com/RamboRogers/CyberData/releases/tag/v0.2.3) includes a menu bar app, local service, dashboard and PDF reader for Apple silicon Macs running macOS 13 or later. CyberData is licensed under the [Apache License, Version 2.0](../LICENSE). The optional CyberData Search skill has its own version, 1.0.0.

### Install from a release

Download the [signed and notarized DMG](https://github.com/RamboRogers/CyberData/releases/download/v0.2.3/CyberData-0.2.3-macOS-arm64.dmg) and its [SHA-256 checksum](https://github.com/RamboRogers/CyberData/releases/download/v0.2.3/CyberData-0.2.3-macOS-arm64.dmg.sha256) into the same directory. The separate `SHA256SUMS` file covers the Linux, Windows and source archives. Run the following in the download directory and check for `OK` before opening the DMG.

```sh
shasum -a 256 -c CyberData-0.2.3-macOS-arm64.dmg.sha256
```

Open the disk image, drag CyberData into Applications, eject the image and open the installed app. Choose **Start Local Service** if needed. See the [operating guide](GUIDE.md#start-cyberdata) for setup and the [upgrade instructions](GUIDE.md#upgrading-an-existing-installation) for an existing index.

### Prepare the source

Use a Git checkout on an Apple silicon Mac with Xcode, Python 3 and the Go toolchain in [go.mod](../go.mod). Run commands at the repository root. Review the whole Git index before building. Only indexed files enter the release build. Keep local configuration, signing material and generated output outside commits. Run a secret scan as well as the path check.

```sh
git status --short
git diff --cached --stat
python3 scripts/check-public.py
go mod download
go mod verify
go vet ./...
CGO_ENABLED=0 go test ./...
go test -race ./...
python3 scripts/test_vector_schema.py
python3 scripts/check-licenses.py
python3 macos/tests/test.py
python3 macos/tests/Connection.py
./macos/release.sh preview
```

The preview is for local testing. The script tests helper lifecycle, PDF processing and the mounted image. The packaged helper uses the WebAssembly interpreter under the hardened runtime. Standalone Mac builds retain the default runtime.

### Sign and notarize

Use a [Developer ID Application identity](https://developer.apple.com/help/account/certificates/create-developer-id-certificates/) in the login keychain. If more than one is available, set `CODE_SIGN_IDENTITY` to the intended identity’s full name or SHA-1 fingerprint. Set up the notary profile once using local, interactive prompts.

```sh
security find-identity -v -p codesigning
xcrun notarytool store-credentials AppleNotary
./macos/release.sh sign
```

The helper and app are signed inside out with the hardened runtime and a secure timestamp. The script also signs the read-only disk image. The intermediate file ends in `-signed.dmg`. Keep it private.

The next command sends that signed DMG to Apple. It checks the staged tree and image digest, waits for acceptance, staples and validates the ticket, and checks Gatekeeper. Set `NOTARY_PROFILE` to use another keychain profile. See [Apple’s disk image instructions](https://developer.apple.com/documentation/xcode/packaging-mac-software-for-distribution).

```sh
./macos/release.sh notarize
```

### Release checklist

1. Check that the source archive and the app's `Contents/Resources/Legal` directory contain the same `LICENSE`, [NOTICE](../NOTICE), `THIRD_PARTY_NOTICES.md` and `licenses/`. Review the [PDFium and font notices](../THIRD_PARTY_NOTICES.md#release-verification) when dependencies change. Rebuild and sign again after changing any bundled file.
2. Compare `git rev-parse 'v0.2.3^{tree}'` with `dist/CyberData-0.2.3-macOS-arm64.tree`. The source archive and DMG must come from the same tree. Test a clean installation, the sample PDF workflow and removal on a separate Mac or clean user account.
3. Publish the final DMG and its `.dmg.sha256` alongside the source archive, Linux and Windows packages and `SHA256SUMS`. For an existing release, preserve its tag and previously published assets. Keep previews, intermediate files, signing material and Apple submission logs private.
4. Download the published files without signing in. Verify the checksums and Gatekeeper assessment, then update the README and installation instructions with the verified download links.
