#!/usr/bin/env bash
# Builds the release archives for macOS, Linux and Windows into dist/, with a SHA256SUMS file.
# Usage: scripts/build-release.sh <version>
set -euo pipefail

version="${1:?usage: scripts/build-release.sh <version>}"
rm -rf dist && mkdir -p dist

for target in darwin/amd64 darwin/arm64 linux/amd64 linux/arm64 windows/amd64 windows/arm64; do
  os="${target%/*}" arch="${target#*/}"
  name="lakeview-export_${version}_${os}_${arch}"
  bin="lakeview-export"
  [ "$os" = windows ] && bin="lakeview-export.exe"
  mkdir -p "dist/$name"
  CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" \
    go build -trimpath -ldflags "-s -w -X main.version=$version" -o "dist/$name/$bin" .
  cp README.md "dist/$name/"
  if [ "$os" = windows ]; then
    (cd dist && zip -qr "$name.zip" "$name")
  else
    tar -C dist -czf "dist/$name.tar.gz" "$name"
  fi
  rm -rf "dist/$name"
done

(cd dist && shasum -a 256 ./*.tar.gz ./*.zip | sed 's# \./# #' > SHA256SUMS)
