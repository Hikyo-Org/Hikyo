#!/usr/bin/env bash
# Second source for new go.sum pins (DEC-26). go.sum holds SHA-256, but a pin
# that is new or changed is only as good as the checksum database, which signs
# its tree heads with Ed25519. Fetch each such module version from its own VCS
# origin, without proxy or checksum database, and require the same h1: hash.
set -euo pipefail

[ "$#" -eq 1 ] || {
	printf 'usage: %s BASE_COMMIT\n' "$0" >&2
	exit 2
}
base=$1
cd "$(git rev-parse --show-toplevel)"
git cat-file -e "$base^{commit}"
# Resolve the toolchain go.mod pins here, because the downloads run outside the
# module with toolchain switching disabled.
gobin=$(go env GOROOT)/bin/go

tmp=$(mktemp -d "${TMPDIR:-/tmp}/module-origins.XXXXXX")
trap 'chmod -R u+w "$tmp" 2>/dev/null; rm -rf "$tmp"' EXIT
mkdir "$tmp/work" "$tmp/results"

# Every go.sum record of a commit, never of the working tree, which an earlier
# job step could have rewritten. Go accepts CRLF and an unterminated last line.
# go follows a symlinked go.sum while git shows only the link text, so anything
# but a regular file is refused, here and in the working tree.
irregular() {
	printf 'module origins: %s is not a regular file\n' "$1" >&2
	exit 1
}
git ls-files -z >"$tmp/index"
while IFS= read -r -d '' file; do
	case "$file" in
		go.sum | */go.sum)
			if [ -L "$file" ] || [ ! -f "$file" ]; then irregular "working tree $file"; fi
			;;
	esac
done <"$tmp/index"
pins() {
	git ls-tree -r -z "$1" >"$tmp/tree"
	: >"$tmp/raw"
	while IFS= read -r -d '' entry; do
		file=${entry#*$'\t'}
		case "$file" in
			go.sum | */go.sum)
				case "${entry%% *}" in
					100644 | 100755) ;;
					*) irregular "$1:$file (mode ${entry%% *})" ;;
				esac
				git show "$1:$file" >>"$tmp/raw"
				printf '\n' >>"$tmp/raw"
				;;
		esac
	done <"$tmp/tree"
	tr -d '\r' <"$tmp/raw" | LC_ALL=C sort -u
}

# A pin already present in any base go.sum is not new, wherever it moves to.
pins "$base" >"$tmp/base"
pins HEAD >"$tmp/head"
LC_ALL=C comm -13 "$tmp/base" "$tmp/head" >"$tmp/new"

# Run from an empty directory with every ambient Go setting that could reroute
# or skip the fetch overridden. The module cache starts empty.
# Command-scope Git config (an insteadOf, say) outranks the null config files
# below, so drop every variable that carries it.
gitconfig=(-u GIT_CONFIG_COUNT -u GIT_CONFIG_PARAMETERS)
while IFS= read -r name; do
	case "$name" in
		GIT_CONFIG_KEY_* | GIT_CONFIG_VALUE_*) gitconfig+=(-u "$name") ;;
	esac
done < <(compgen -e)
download() {
	(cd "$tmp/work" && env "${gitconfig[@]}" \
		GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 \
		GOENV=off GOWORK=off GOTOOLCHAIN=local GOFLAGS=-modcacherw \
		GOPROXY=direct GOSUMDB=off GONOPROXY= GONOSUMDB= GOPRIVATE= GOINSECURE= \
		GOPATH="$tmp/gopath" GOMODCACHE="$tmp/modcache" \
		"$gobin" mod download -x -json "$1")
}

checked=0
failed=0
while read -r module version want extra <&3; do
	[ -n "$module" ] || continue
	if [ "${module#-}" != "$module" ] || [ -z "$want" ] || [ -n "$extra" ] || [ "${want#h1:}" = "$want" ]; then
		printf 'module origins: malformed go.sum line: %s %s %s %s\n' "$module" "$version" "$want" "$extra" >&2
		exit 1
	fi
	field=Sum
	if [ "${version%/go.mod}" != "$version" ]; then
		field=GoModSum
		version=${version%/go.mod}
	fi
	query="$module@$version"
	result="$tmp/results/$(printf '%s' "$query" | git hash-object --stdin)"
	if [ ! -f "$result" ]; then
		attempt=1
		# An unreachable origin fails the check: unverified is not verified.
		while :; do
			status=0
			download "$query" >"$result.partial" 2>"$tmp/trace" || status=$?
			# direct mode follows a `mod` go-import tag to a module proxy. -json
			# Origin comes from that proxy, so judge by the requests go itself logs.
			if grep -E '^# get .*/@(v/|latest)' "$tmp/trace" >&2; then
				printf 'module origins: the origin of %s sends go to a module proxy\n' "$query" >&2
				exit 1
			fi
			[ "$status" -ne 0 ] || break
			if [ "$attempt" -ge 3 ]; then
				printf 'module origins: cannot fetch %s from its origin\n' "$query" >&2
				tail -n 20 "$tmp/trace" >&2
				cat "$result.partial" >&2
				exit 1
			fi
			attempt=$((attempt + 1))
			sleep 5
		done
		mv "$result.partial" "$result"
	fi
	got=$(jq -r --arg field "$field" '.[$field] // ""' "$result")
	checked=$((checked + 1))
	if [ "$got" != "$want" ]; then
		printf 'module origins: MISMATCH %s %s: go.sum has %s, origin gives %s\n' "$query" "$field" "$want" "${got:-nothing}" >&2
		failed=$((failed + 1))
	else
		printf 'module origins: ok %s %s\n' "$query" "$field"
	fi
done 3<"$tmp/new"

if [ "$failed" -ne 0 ]; then
	printf 'module origins: %s of %s new or changed pins disagree with their origin\n' "$failed" "$checked" >&2
	exit 1
fi
printf 'module origins: %s new or changed pins match their origin\n' "$checked"
