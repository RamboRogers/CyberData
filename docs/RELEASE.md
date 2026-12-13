# CyberData 0.1.0 for macOS

CyberData 0.1.0 is licensed under the [Apache License, Version 2.0](../LICENSE). The first release targets Apple silicon and macOS 13 or later. It includes the menu bar app, local service, dashboard and PDF reader. The optional CyberData Search skill has its own version, 1.0.0.

## Install from a release

Download the [signed and notarized DMG](https://github.com/RamboRogers/CyberData/releases/download/v0.1.0/CyberData-0.1.0-macOS-arm64.dmg) and its [SHA-256 checksum](https://github.com/RamboRogers/CyberData/releases/download/v0.1.0/CyberData-0.1.0-macOS-arm64.dmg.sha256). Run the following in the download directory.

```sh
shasum -a 256 -c CyberData-0.1.0-macOS-arm64.dmg.sha256
```

Open the disk image, drag CyberData into Applications, eject the image and open the installed app. Choose **Start Local Service** if needed. See the [operating guide](GUIDE.md#start-cyberdata) for setup and the [upgrade instructions](GUIDE.md#upgrading-an-existing-installation) for an existing index.

## Prepare the source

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

The preview is for local testing. The script tests helper lifecycle, PDF processing and the mounted image. The packaged helper uses the WebAssembly interpreter under the hardened runtime. Standalone builds retain the default runtime.

## Sign and notarize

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

## Release checklist

1. Check that the source archive and the app's `Contents/Resources/Legal` directory contain the same `LICENSE`, [NOTICE](../NOTICE), `THIRD_PARTY_NOTICES.md` and `licenses/`. Review the [PDFium and font notices](../THIRD_PARTY_NOTICES.md#release-verification) when dependencies change. Rebuild and sign again after changing any bundled file.
2. Compare `git rev-parse 'v0.1.0^{tree}'` with `dist/CyberData-0.1.0-macOS-arm64.tree`. Create the source archive from that same tree. Test a clean installation, the sample PDF workflow and removal on a separate Mac or clean user account.
3. Attach the final DMG, source archive and matching SHA-256 files to the GitHub release. Keep previews, intermediate files, signing material and Apple submission logs private.
4. Download the published files without signing in. Verify the checksums and Gatekeeper assessment, then update the README and installation instructions with the verified download links.
