# CyberData release guide

## 2.2.6 release notes

Improves cloud storage folder browsing, macOS folder permission recovery, and macOS desktop startup.

- **Symlinked folders and cloud drives in Add Folder**: The folder browser now lists symlinked directories (such as OneDrive and Google Drive links in your home directory) and resolves them to their canonical location. On macOS, detected `~/Library/CloudStorage` drives also appear as quick shortcuts in the Add Folder dialog.
- **Friendly folder access recovery**: CyberData distinguishes macOS privacy permission errors (`root_permission_denied`) and changed volume/cloud mounts (`mount_changed`) from missing folders. Both the macOS menu bar app and the **Folders** view now guide you to grant access (opening macOS Privacy Settings or a folder confirmation prompt) or reconnect a remounted drive without removing or re-adding the folder or rebuilding your index.
- **macOS desktop autostart and login default**: Launching `CyberData.app` now starts the bundled local service automatically when no CyberData service is already running on the configured port, and enables **Start CyberData at Login** by default (you can toggle it off anytime from the menu bar).

## 2.2.5 release notes

Fixes API key usage for inference.

Add, replace or remove an API key on an existing model without rebuilding its index or changing folder permissions. [Model authentication](GUIDE.md#servers-that-require-an-api-key) supports direct entry and environment variables. Direct keys are stored in plain text in the local database and require no Keychain access.

## 2.2.4 release notes

- CyberData now skips large embedded metadata blocks to find JPEG dimensions. A separate [JPEG read limit](MEDIA.md#resource-limits-and-remote-agents) allows larger photos to reach the preview step. Vision models receive a JPEG preview of up to 1,024 pixels on the long edge.
- Search [audio, video and photo metadata](MEDIA.md) locally. An optional FFmpeg decoder and an approved vision model can help identify ambiguous clips using up to three frames.
- Search [SVG and SVGZ labels, Office templates, PowerPoint shows, OpenDocument drawings and XHTML](GUIDE.md#documents-and-diagrams). CyberData [skips temporary files](GUIDE.md#temporary-files) such as lock files and partial downloads.
- Run [remote MCP](REMOTE_MCP.md) on a Linux or NAS host with per-client bearer keys and explicit folder access. Choose automatic HTTPS, custom certificates, HTTP on a private VPN address or loopback HTTP behind SSH or a local HTTPS proxy.
- The new **Remote access** view issues scoped search keys, edits their folders and rotates or revokes credentials. Administrators can download the public CA, check its fingerprint and copy client settings. Restricted clients see only their permitted files, counts and indexing activity. New indexes validate exclusions before importing folder settings.
- Use `cyberdata serve --headless HOST` for an authenticated HTTPS dashboard. Remote administration disables the ordinary loopback dashboard by default. Existing HTTP clients need the [new address and key settings](REMOTE_MCP.md#upgrading-and-troubleshooting). Local stdio settings stay the same. The index upgrades automatically and the next eligible scan retries previous JPEG read-limit failures.

Before publishing, test the packaged binary with a separate local client and a direct HTTPS connection. Confirm that missing credentials fail, the dashboard is unreachable on the MCP port and an unshared file ID is denied.

## Linux and Windows standalone builds

For a source installation, see the [README](../README.md#install). To prepare unsigned archives from the current checkout, run the following with Go and Python 3 at the repository root.

```sh
go mod download
go mod verify
python3 scripts/check-licenses.py
python3 scripts/build-standalone.py
```

The script builds x86-64 (`amd64`) and ARM64 (`arm64`) executables with CGO disabled. It writes Linux tarballs, Windows ZIPs and `SHA256SUMS` under `dist/standalone/`. Each archive includes the license files, notices, sample PDF, remote MCP and media guides, and an example configuration. Nothing is uploaded.

The **Standalone service** workflow runs `scripts/build-standalone.py --test-native` on each Linux and Windows target. It extracts the new archive and tests the executable with both `scripts/test-service.py` and `scripts/test-remote.py` before saving the archive as a workflow artifact. When publishing those artifacts, collect all four from the same commit and generate `SHA256SUMS` over the exact files to be published.

Use a clean checkout of the intended revision for release builds. Before publishing, verify each checksum, extract the archive and run [the service test](GUIDE.md#verification) on the target OS using the extracted executable. From the extracted directory, start the dashboard with `./cyberdata serve` on Linux or `.\cyberdata.exe serve` in PowerShell. Keep the executable at a stable path for AI Connect.

### Verify standalone build provenance

The [Standalone service workflow](../.github/workflows/platforms.yml) signs GitHub build provenance for the four tested archives on main and version tags (`v*`). A manual run on those refs also signs. Pull requests have read-only build jobs. A separate signing job downloads the archives from the same run after every native test passes. It never executes them. The workflow does not create releases or replace assets.

Use the exact archives from one successful run for releases starting with 2.2.5. Keep their original names and bytes. With a recent authenticated GitHub CLI, run the following from a checkout with the reviewed release tag available. Set `run` to the workflow run ID. Confirm that the commit matches the reviewed source before proceeding.

```bash
set -eu
tag=v2.2.6
repo=RamboRogers/CyberData
commit=$(git rev-parse "$tag^{commit}")
: "${run:?Set run to the successful Standalone service run ID}"
test "$(gh run view "$run" -R "$repo" --json conclusion --jq .conclusion)" = success
test "$(gh run view "$run" -R "$repo" --json headSha --jq .headSha)" = "$commit"
dir=$(mktemp -d)
for artifact in CyberData-{Linux,Windows}-{X64,ARM64}; do
  gh run download "$run" -R "$repo" --name "$artifact" --dir "$dir"
done
cd "$dir"
for archive in CyberData-linux-{amd64,arm64}.tar.gz CyberData-windows-{amd64,arm64}.zip; do
  gh attestation verify "$archive" --repo "$repo" --source-digest "$commit" \
    --signer-workflow "$repo/.github/workflows/platforms.yml" --deny-self-hosted-runners
done
shasum -a 256 CyberData-linux-*.tar.gz CyberData-windows-*.zip > SHA256SUMS
pwd
```

Stop on any failure. Include the source archive in the final checksum file and verify the published downloads with the same attestation command. Locally repackaged files have different digests. The source archive and notarized macOS DMG have separate release steps. For existing 2.2.4 Linux binaries use the [reproducible build instructions](../omarchy/README.md#verify-the-cyberdata-224-companion).

## CyberData 2.2.6 for macOS

The [CyberData 2.2.6 release](https://github.com/RamboRogers/CyberData/releases/tag/v2.2.6) includes a menu bar app, local service, dashboard and PDF reader for Apple silicon Macs running macOS 13 or later. CyberData is licensed under the [Apache License, Version 2.0](../LICENSE). The optional CyberData Search skill has its own version, 1.0.0.

### Install from a release

Download the [signed and notarized DMG](https://github.com/RamboRogers/CyberData/releases/download/v2.2.6/CyberData-2.2.6-macOS-arm64.dmg) and its [SHA-256 checksum](https://github.com/RamboRogers/CyberData/releases/download/v2.2.6/CyberData-2.2.6-macOS-arm64.dmg.sha256) into the same directory. The separate `SHA256SUMS` file covers the source archive. Run the following in the download directory and check for `OK` before opening the DMG.

```sh
shasum -a 256 -c CyberData-2.2.6-macOS-arm64.dmg.sha256
```

Open the disk image, drag CyberData into Applications, eject the image and open the installed app. CyberData automatically starts the local service and enables **Start CyberData at Login** by default. See the [operating guide](GUIDE.md#start-cyberdata) for setup and the [upgrade instructions](GUIDE.md#upgrading-an-existing-installation) for an existing index.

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
2. Compare `git rev-parse 'v2.2.6^{tree}'` with `dist/CyberData-2.2.6-macOS-arm64.tree`. The source archive and DMG must come from the same tree. Test a clean installation, the sample PDF workflow and removal on a separate Mac or clean user account.
3. Publish the final DMG and its `.dmg.sha256` alongside the source archive, Linux and Windows packages and `SHA256SUMS`. For an existing release, preserve its tag and previously published assets. Keep previews, intermediate files, signing material and Apple submission logs private.
4. Download the published files without signing in. Verify the checksums and Gatekeeper assessment, then update the README and installation instructions with the verified download links.
