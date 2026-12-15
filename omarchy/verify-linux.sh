#!/usr/bin/env bash
# Copyright 2026 Matthew Rogers
# SPDX-License-Identifier: Apache-2.0
# Reproduce the Linux executable without ever running the supplied file.
set -euo pipefail

if [[ $# != 2 || ! -f $2 ]]; then
  echo "Usage: bash verify-linux.sh amd64|arm64 /path/to/cyberdata" >&2
  exit 2
fi
arch=$1
binary=$2
commit=de8a0a341536850f8071d479b65165e875e83684
case "$arch" in
  amd64) expected=925531b41fd239fa5fa396c1eced2ce0bb4d2eb6319287c4d3375eb6b97605ff ;;
  arm64) expected=4503a345ae93a670af4eb6935f598a33dd78431e23ae10c26cc79adec332e358 ;;
  *) echo "Expected amd64 or arm64" >&2; exit 2 ;;
esac

check_hash() {
  local digest
  if command -v sha256sum >/dev/null; then
    digest=$(sha256sum < "$1")
  else
    digest=$(shasum -a 256 < "$1")
  fi
  if [[ ${digest%% *} != "$expected" ]]; then
    echo "SHA-256 mismatch for $1. Do not run this executable." >&2
    exit 1
  fi
}

check_hash "$binary"
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
(
  cd "$tmp"
  # The release was built before the tag existed. Tags change Go's embedded version.
  git init -q source
  cd source
  git fetch -q --no-tags --depth=1 https://github.com/RamboRogers/CyberData.git "$commit"
  git checkout -q --detach "$commit"
  [[ $(git rev-parse HEAD) == "$commit" ]]
  export GOENV=off GOWORK=off GOFLAGS='' GOTOOLCHAIN=go1.27.5
  export CGO_ENABLED=0 GOOS=linux GOARCH="$arch" GOAMD64=v1 GOARM64=v8.0
  unset GOEXPERIMENT
  [[ $(go env GOVERSION) == go1.27.5 ]]
  go build -mod=readonly -trimpath -ldflags='-s -w' -o ../rebuilt ./cmd/cyberdata
  go mod verify
)
check_hash "$tmp/rebuilt"
cmp -- "$binary" "$tmp/rebuilt"
echo "Verified CyberData 2.2.4 linux/$arch against $commit ($expected)"
