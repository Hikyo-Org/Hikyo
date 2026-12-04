#!/bin/sh
# Installer verifiers published with a stable release. One script, so the
# publishing job and the independent rebuild (DEC-26) cannot drift apart.
set -eu

[ "$#" -eq 1 ] || {
	printf 'usage: %s OUTPUT_DIRECTORY\n' "$0" >&2
	exit 2
}
for goos in linux darwin windows; do
	for goarch in amd64 arm64; do
		case "$goos" in linux) platform=Linux ;; darwin) platform=Darwin ;; windows) platform=Windows ;; esac
		arch=$goarch
		if [ "$goarch" = amd64 ]; then arch=x86_64; fi
		suffix=
		if [ "$goos" = windows ]; then suffix=.exe; fi
		CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" go build -trimpath -buildvcs=false \
			-ldflags=-buildid= \
			-o "$1/hikyo-release-verifier_${platform}_${arch}${suffix}" ./scripts/release/stable
	done
done
