#!/usr/bin/env bash
#
# Cut a release from this machine: run every check, build the archives and
# publish them as a GitHub release. Nothing runs on GitHub.
# Usage: scripts/release.sh <version>   e.g. scripts/release.sh 0.1.0 publishes v0.1.0
#
# Run it from a clean checkout of main. Nothing is published when a check fails.
# gh creates the tag v<version> on the commit you are releasing. A version with
# a suffix (0.2.0-rc1) is published as a pre-release, so "latest" stays stable.
set -euo pipefail

cd "$(git rev-parse --show-toplevel)"
die() { echo "release: $*" >&2; exit 1; }

version="${1:-}"
[[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$ ]] || die "usage: scripts/release.sh <version>, such as 0.1.0 or 0.2.0-rc1"
tag="v$version"

# The checks test the working tree and the tag names a commit, so the two must
# be the same thing, and that thing must be what main holds on GitHub.
git fetch -q origin main
[ -z "$(git status --porcelain)" ] || die "the tree is dirty; release from a clean checkout of main."
sha="$(git rev-parse HEAD)"
[ "$sha" = "$(git rev-parse origin/main)" ] || die "HEAD is not origin/main; check out origin/main first."
gh release view "$tag" >/dev/null 2>&1 && die "$tag is already released."

test -z "$(gofmt -l .)" || { gofmt -l .; die "run gofmt -w .; $tag was not published."; }
go vet ./... || die "go vet failed; $tag was not published."
go test -race ./... || die "a test failed; $tag was not published."

scripts/build-release.sh "$tag"

pre=()
case "$version" in *-*) pre=(--prerelease) ;; esac
gh release create "$tag" dist/*.tar.gz dist/*.zip dist/SHA256SUMS --target "$sha" --generate-notes --title "$tag" ${pre[@]+"${pre[@]}"}
echo "release: published $tag at ${sha:0:7}"
