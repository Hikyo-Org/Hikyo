#!/usr/bin/env bash
# Fetch every module the independent rebuild compiles, from its VCS origin, and
# refuse an origin that sends go to a module proxy instead (DEC-26). The caller
# then sets GOPROXY=off, so a package missed here fails the rebuild.
set -euo pipefail
cd "$(dirname -- "${BASH_SOURCE[0]}")/../.."
trace=$(mktemp "${TMPDIR:-/tmp}/prefetch-modules.XXXXXX")
trap 'rm -f "$trace"' EXIT

# -e because the embedded SPA is not built yet.
fetch() {
	local status=0
	go list -e -x -deps -f '{{with .Error}}{{.}}{{end}}' "$@" 2>"$trace" || status=$?
	if grep -E '^# get .*/@(v/|latest)' "$trace" >&2; then
		printf 'prefetch modules: a module origin sends go to a module proxy\n' >&2
		exit 1
	fi
	if [[ $status -ne 0 ]]; then
		tail -n 20 "$trace" >&2
		exit "$status"
	fi
}

# The targets of .goreleaser.yaml and build-installer-verifiers.sh.
for goos in linux darwin windows; do
	for goarch in amd64 arm64; do
		CGO_ENABLED=0 GOOS=$goos GOARCH=$goarch fetch -tags=ui ./cmd/hikyo ./scripts/release/stable
	done
done
# The tools the rebuild runs with `go run` on its own platform.
fetch ./scripts/release/stable ./scripts/release/compatibility ./scripts/release/embed-compatibility
