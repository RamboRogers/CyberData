#!/bin/sh
# Copyright 2026 Matthew Rogers
# SPDX-License-Identifier: Apache-2.0

set -eu
cd "$(dirname "$0")"
export COPYFILE_DISABLE=1
mkdir -p ../bin
work=$(mktemp -d ../bin/.menubar.XXXXXXXX)
trap 'rm -rf "$work"' EXIT
app="$work/CyberData.app"
output=../bin/CyberData.app
mkdir -p "$app/Contents/MacOS" "$app/Contents/Helpers" "$app/Contents/Resources" "$work/CyberData.iconset"
cp Info.plist "$app/Contents/"
plutil -lint "$app/Contents/Info.plist"
bundle_id=$(plutil -extract CFBundleIdentifier raw Info.plist)
version=$(plutil -extract CFBundleShortVersionString raw Info.plist)
identity=${CODE_SIGN_IDENTITY:--}
timestamp=--timestamp
if [ "$identity" = "-" ]; then timestamp=--timestamp=none; fi
xcrun swiftc -swift-version 6 -parse-as-library -warnings-as-errors -DRENDER_ICON Cube.swift -o "$work/icon"
"$work/icon" "$work/CyberData.iconset"
iconutil -c icns -o "$app/Contents/Resources/CyberData.icns" "$work/CyberData.iconset"
legal="$app/Contents/Resources/Legal"
mkdir -p "$legal/licenses"
cp ../LICENSE ../NOTICE ../THIRD_PARTY_NOTICES.md "$legal/"
cp ../licenses/GO-NOTICES.txt ../licenses/PDFIUM-NOTICES.txt \
   ../licenses/JetBrainsMono-OFL.txt ../licenses/SpaceGrotesk-OFL.txt "$legal/licenses/"
helper="$app/Contents/Helpers/cyberdata"
CGO_ENABLED=0 go build -mod=readonly -buildvcs=false -trimpath -tags cyberdata_nojit -ldflags="-s -w" -o "$helper" ../cmd/cyberdata
codesign --force --sign "$identity" "$timestamp" --options runtime --identifier "$bundle_id.helper" "$helper"
if [ "$("$helper" --version)" != "cyberdata $version" ]; then
    echo "The Go version and macOS bundle version must match." >&2
    exit 1
fi
xcrun swiftc -swift-version 6 -parse-as-library -warnings-as-errors -O \
    -target "$(uname -m)-apple-macosx13.0" Cube.swift Dashboard.swift LocalService.swift ConnectionWindow.swift MenuBar.swift \
    -o "$app/Contents/MacOS/CyberData"
codesign --force --sign "$identity" "$timestamp" --options runtime "$app"
codesign --verify --deep --strict "$app"
if [ -e "$output" ]; then
    test "$(plutil -extract CFBundleIdentifier raw "$output/Contents/Info.plist")" = "$bundle_id"
    mv "$output" "$work/old.app"
fi
if ! mv "$app" "$output"; then
    if [ -d "$work/old.app" ]; then mv "$work/old.app" "$output"; fi
    exit 1
fi
printf 'Built %s/bin/CyberData.app\n' "$(cd .. && pwd)"
