#!/bin/sh
# Copyright 2026 Matthew Rogers
# SPDX-License-Identifier: Apache-2.0

# Build an Apple silicon disk image from the reviewed Git index.
set -eu
cd "$(dirname "$0")/.."
fail() { echo "$*" >&2; exit 1; }
mode=${1:-}
case "$mode" in
    preview|sign|notarize) ;;
    *) fail "Usage: ./macos/release.sh preview|sign|notarize" ;;
esac
[ "$(uname -sm)" = "Darwin arm64" ] || fail "Run this on an Apple silicon Mac."
[ ! -L dist ] || fail "dist must be a directory in this checkout."
git diff --quiet -- || fail "Review and stage all changes to tracked files first."
python3 scripts/check-public.py
tree=$(git write-tree)
version=$(plutil -extract CFBundleShortVersionString raw macos/Info.plist)
bundle=$(plutil -extract CFBundleIdentifier raw macos/Info.plist)
stem="CyberData-$version-macOS-arm64"
mkdir -p dist
dest="$PWD/dist"
work=$(mktemp -d "$dest/.build.XXXXXXXX")
mounted=
cleanup() {
    if [ -n "$mounted" ]; then
        hdiutil detach "$mounted" -quiet || return 1
    fi
    rm -rf "$work"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM
export COPYFILE_DISABLE=1 GOWORK=off GOTOOLCHAIN=local
unset GOFLAGS GOARCH GOOS
verify_developer_id() {
    details=$(codesign -dv --verbose=4 "$1" 2>&1)
    echo "$details" | grep -q '^Authority=Developer ID Application:' || fail "Missing Developer ID signature on $1"
    echo "$details" | grep -q '^Timestamp=' || fail "Missing secure timestamp on $1"
    if [ "$2" = code ]; then
        echo "$details" | grep -q 'flags=.*runtime' || fail "Hardened runtime missing on $1"
    fi
}
verify_image() {
    hdiutil verify -quiet "$image"
    if [ "$mode" != preview ]; then
        codesign --verify --strict "$image"
        verify_developer_id "$image" image
    fi
    mkdir "$work/mnt"
    hdiutil attach -readonly -nobrowse -noautoopen -mountpoint "$work/mnt" "$image" -quiet
    mounted="$work/mnt"
    app="$mounted/CyberData.app"
    helper="$app/Contents/Helpers/cyberdata"
    [ "$(readlink "$mounted/Applications")" = /Applications ] || fail "Missing Applications shortcut."
    codesign --verify --deep --strict "$app"
    codesign --verify --strict "$helper"
    if [ "$mode" != preview ]; then
        verify_developer_id "$app" code
        verify_developer_id "$helper" code
    fi
    [ "$(plutil -extract CFBundleIdentifier raw "$app/Contents/Info.plist")" = "$bundle" ]
    [ "$(plutil -extract CFBundleShortVersionString raw "$app/Contents/Info.plist")" = "$version" ]
    legal="$app/Contents/Resources/Legal"
    for file in LICENSE NOTICE THIRD_PARTY_NOTICES.md licenses/*.txt; do
        cmp "$file" "$legal/$file" || fail "Missing or stale $file in the app."
    done
    [ "$("$helper" --version)" = "cyberdata $version" ]
    if [ "$mode" = notarize ]; then
        spctl --assess --type execute --verbose=2 "$app"
    fi
    hdiutil detach "$mounted" -quiet
    mounted=
    rmdir "$work/mnt" 2>/dev/null || true
}

if [ "$mode" = notarize ]; then
    # Only this explicit command sends an existing signed image to Apple.
    name="$stem.dmg"
    [ ! -e "$dest/$name" ] || fail "A final image already exists. Preserve the released version."
    [ "$(cat "$dest/$stem-signed.tree")" = "$tree" ] || fail "Staged source has changed. Sign it again."
    (cd "$dest" && shasum -a 256 -c "$stem-signed.dmg.sha256")
    image="$work/$name"
    cp "$dest/$stem-signed.dmg" "$image"
    codesign --verify --strict "$image"
    verify_developer_id "$image" image
    result="$dest/$stem-notary.json"
    xcrun notarytool submit "$image" --keychain-profile "${NOTARY_PROFILE:-AppleNotary}" \
        --wait --output-format json > "$result"
    [ "$(plutil -extract status raw "$result")" = Accepted ] || fail "Apple did not accept this image. Review $result."
    xcrun stapler staple "$image"
    xcrun stapler validate "$image"
    spctl --assess --type open --context context:primary-signature --verbose=2 "$image"
else
    if [ "$mode" = preview ]; then
        identity=-
        name="$stem-preview.dmg"
        echo "Local preview only. No Developer ID signature or notarization."
    else
        # An exact identity or fingerprint is required when multiple teams are available.
        identity=${CODE_SIGN_IDENTITY:-}
        if [ -z "$identity" ]; then
            identity=$(security find-identity -v -p codesigning | awk '/"Developer ID Application:/ { print $2 }')
        fi
        [ -n "$identity" ] && [ "$identity" != "-" ] || fail "Install a Developer ID Application identity and its private key."
        [ "$(printf '%s\n' "$identity" | wc -l)" -eq 1 ] || fail "Select one Developer ID Application with CODE_SIGN_IDENTITY."
        name="$stem-signed.dmg"
    fi
    mkdir "$work/src" "$work/volume"
    git archive --format=tar "$tree" > "$work/source.tar"
    tar -xf "$work/source.tar" -C "$work/src"
    (
        cd "$work/src"
        go mod verify
        python3 scripts/check-licenses.py
        CODE_SIGN_IDENTITY="$identity" ./macos/build.sh
        python3 macos/tests/service.py
        python3 macos/tests/pdf.py
        python3 macos/tests/pdf_pipeline.py
    )
    mv "$work/src/bin/CyberData.app" "$work/volume/"
    ln -s /Applications "$work/volume/Applications"
    image="$work/$name"
    hdiutil create -quiet -format UDZO -fs HFS+ -volname "CyberData $version" -srcfolder "$work/volume" "$image"
    if [ "$mode" = sign ]; then
        codesign --sign "$identity" --timestamp --identifier "$bundle.dmg" "$image"
    fi
fi
verify_image
mv "$image" "$dest/$name"
printf '%s\n' "$tree" > "$dest/${name%.dmg}.tree"
(cd "$dest" && shasum -a 256 "$name" > "$name.sha256" && shasum -a 256 -c "$name.sha256")
printf 'Verified %s/%s\n' "$dest" "$name"
