#!/usr/bin/env bash
# The independent rebuild's Go toolchain and module source (DEC-26). The archive
# must match both the committed pin and go.dev's published checksum. The modules
# are fetched here from their VCS origins into an empty cache, and every later
# step builds from that cache alone. go.sum and -mod=readonly still enforce the
# module pins.
set -euo pipefail

die() {
	printf 'install-pinned-go: %s\n' "$1" >&2
	exit 1
}

[[ $# -eq 1 ]] || die 'usage: install-pinned-go.sh <empty-directory>'
dest=$1
cd "$(dirname -- "${BASH_SOURCE[0]}")/../.."

version=$(awk '$1 == "toolchain" { toolchain = $2 } $1 == "go" { go = "go" $2 } END { print toolchain ? toolchain : go }' go.mod)
archive=$version.linux-amd64.tar.gz
pin=scripts/ci/pinned-tools/go-linux-amd64.pin
grep -Fxq "url=https://go.dev/dl/$archive" "$pin" || die "$pin does not pin $archive, the version in go.mod"
sha=$(sed -n 's/^sha256=//p' "$pin")

published=$(curl --fail --location --proto '=https' --tlsv1.2 --silent --show-error \
	--retry 5 --retry-all-errors --max-time 120 'https://go.dev/dl/?mode=json&include=all' |
	jq -r --arg name "$archive" '[.[].files[] | select(.filename == $name) | .sha256] | if length == 1 then .[0] else "" end')
[[ -n $sha && $published == "$sha" ]] || die "go.dev publishes '$published' for $archive, the pin says '$sha'"

mkdir -p "$dest"
# Refuses an archive that does not hash to the pin.
./scripts/ci/fetch-pinned-tool.sh go-linux-amd64 "$dest/$archive"
tar -xzf "$dest/$archive" -C "$dest"
[[ $(GOTOOLCHAIN=local "$dest/go/bin/go" env GOVERSION) == "$version" ]] || die "installed toolchain is not $version"

export GOENV=off GOTOOLCHAIN=local GOSUMDB=off GOMODCACHE="$RUNNER_TEMP/modcache"
PATH="$dest/go/bin:$PATH" GOPROXY=direct ./scripts/ci/prefetch-release-modules.sh

printf '%s\n' "$dest/go/bin" >>"$GITHUB_PATH"
printf '%s\n' GOENV=off GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off \
	"GOMODCACHE=$GOMODCACHE" >>"$GITHUB_ENV"
