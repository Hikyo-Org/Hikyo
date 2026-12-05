#!/usr/bin/env bash
# Fetch every module the independent rebuild compiles, from its VCS origin, and
# refuse an origin that sends go to a module proxy instead (DEC-26). The caller
# then sets GOPROXY=off, so a package missed here fails the rebuild.
set -euo pipefail
cd "$(dirname -- "${BASH_SOURCE[0]}")/../.."
modcache=${GOMODCACHE:?set GOMODCACHE to the module cache to fill}
tmp=$(mktemp -d "${TMPDIR:-/tmp}/prefetch-modules.XXXXXX")
trap 'chmod -R u+w "$tmp" 2>/dev/null; rm -rf "$tmp"' EXIT
mkdir "$tmp/home"
trace=$tmp/trace

# -e because the embedded SPA is not built yet.
fetch() {
	local status=0 name
	local -a target=()
	for name in GOOS GOARCH CGO_ENABLED; do
		[[ -z ${!name+x} ]] || target+=("$name=${!name}")
	done
	# The same allowlisted environment as verify-module-origins.sh.
	env -i \
		PATH="$PATH" HOME="$tmp/home" TMPDIR="${TMPDIR:-/tmp}" \
		GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 \
		GOENV=off GOWORK=off GOTOOLCHAIN=local GOFLAGS=-modcacherw \
		GOPROXY=direct GOSUMDB=off GONOPROXY= GONOSUMDB= GOPRIVATE= GOINSECURE= \
		GOPATH="$tmp/gopath" GOMODCACHE="$modcache" ${target[@]+"${target[@]}"} \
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
