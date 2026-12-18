#!/usr/bin/env bash
# Merges the flow run logs of exactly the named legs (<project>-<group>) from
# LOGS_DIRECTORY/flow-log-<leg>/pinned.log. The closure verdict must rest on a
# complete, expected set: a missing leg fails by name, and so does an unexpected
# or empty artifact directory. A leg's artifact is uploaded with overwrite, so a
# re-run replaces its earlier log instead of leaving a stale one to fall back to.
set -euo pipefail

if [ "$#" -lt 3 ]; then
	printf 'usage: %s LOGS_DIRECTORY MERGED_LOG LEG...\n' "$0" >&2
	exit 2
fi
dir=$1
out=$2
shift 2

fail() {
	printf 'merge-flow-logs: %s\n' "$1" >&2
	exit 1
}

for d in "$dir"/flow-log-*/; do
	[ -d "$d" ] || continue # an unmatched glob stays literal; the per-leg check names the gap
	name=$(basename "$d")
	known=0
	for leg in "$@"; do [ "$name" = "flow-log-$leg" ] && known=1; done
	[ "$known" -eq 1 ] || fail "unexpected artifact $name"
done

: >"$out"
for leg in "$@"; do
	log="$dir/flow-log-$leg/pinned.log"
	[ -f "$log" ] || fail "leg $leg has no flow-log-$leg/pinned.log"
	cat "$log" >>"$out"
done
