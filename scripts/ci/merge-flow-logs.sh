#!/usr/bin/env bash
# Merges the flow run logs the web legs uploaded as flow-log-<project>-<group>-<attempt>.
# A re-run leg uploads again under a higher attempt, so only each leg's highest
# attempt is merged: the superseded log must not supply a claim the re-run missed.
# Project and group names may contain dashes; only the trailing -<digits> is the attempt.
set -euo pipefail

if [ "$#" -ne 2 ]; then
	printf 'usage: %s LOGS_DIRECTORY MERGED_LOG\n' "$0" >&2
	exit 2
fi
dir=$1
out=$2

latest=$(
	for d in "$dir"/flow-log-*/; do
		[ -d "$d" ] || continue # an unmatched glob stays literal; the no-artifacts guard reports it
		name=$(basename "$d")
		if [[ ! $name =~ ^flow-log-(.+)-([0-9]+)$ ]]; then
			printf 'merge-flow-logs: %s does not end in -<run attempt>\n' "$name" >&2
			exit 1
		fi
		[ -f "$d/pinned.log" ] || {
			printf 'merge-flow-logs: %s has no pinned.log\n' "$name" >&2
			exit 1
		}
		printf '%s\t%s\t%s\n' "${BASH_REMATCH[1]}" "${BASH_REMATCH[2]}" "${d%/}"
	done | sort -t "$(printf '\t')" -k1,1 -k2,2n | awk -F '\t' '{ last[$1] = $3 } END { for (k in last) print last[k] }'
)
[ -n "$latest" ] || {
	printf 'merge-flow-logs: no flow-log-* artifacts under %s\n' "$dir" >&2
	exit 1
}
: >"$out"
while IFS= read -r d; do cat "$d/pinned.log" >>"$out"; done <<<"$latest"
