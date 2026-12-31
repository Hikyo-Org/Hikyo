#!/bin/sh
set -eu

script=$(dirname "$0")/next-nightly-version.sh
nightly_script=$(dirname "$0")/nightly-version.sh
commit=176e6e67379d0675e6211f0491dc965cee4f1c5c

[ "$("$nightly_script" 0.0.1 20260824 1 "$commit")" = \
	'0.0.1-nightly.20260824.1.g176e6e67' ]
[ "$("$script" 1.0.0 20260824 42 "$commit")" = \
	'1.0.1-nightly.20260824.42.g176e6e67' ]
[ "$("$script" v1.0.9 20261231 7 "$commit")" = \
	'1.0.10-nightly.20261231.7.g176e6e67' ]
[ "$("$script" 1.0.100 20260824 42 "$commit")" = \
	'1.0.101-nightly.20260824.42.g176e6e67' ]
[ "$("$script" 2.14.3 20260824 1001 "$commit")" = \
	'2.14.4-nightly.20260824.1001.g176e6e67' ]

expect_reject() {
	label=$1
	shift
	if output=$("$script" "$@" 2>&1); then
		printf 'next nightly version fixture failed: %s accepted\n' "$label" >&2
		exit 1
	fi
}

for version in 1.1.0-rc.1 1.1.0-rc.2 1.1.0+build.2 1.0. 1.0.010 01.0.0 1.0; do
	expect_reject "base $version" "$version" 20260824 42 "$commit"
	[ "$output" = "next nightly version: $version is not a stable SemVer version" ] || {
		printf 'next nightly version fixture failed: %s: %s\n' "$version" "$output" >&2
		exit 1
	}
done
expect_reject invalid-date 1.0.0 2026824 42 "$commit"
expect_reject invalid-run 1.0.0 20260824 run-42 "$commit"
expect_reject short-commit 1.0.0 20260824 42 deadbeef

if "$nightly_script" 0.0.1-rc.1 20260824 1 "$commit" >/dev/null 2>&1; then
	printf 'next nightly version fixture failed: prerelease initial version accepted\n' >&2
	exit 1
fi

printf 'next nightly version fixture: initial and next-patch versions are deterministic\n'
