#!/bin/sh
# Rebuild the self-configuration report from the checkout in the current
# directory, in a temporary copy of its directory, and fail when a committed
# output differs (#1692). Nothing in the checkout is written, so a stale failure
# leaves the tree clean and --working-tree feedback keeps a developer's files.
# build.mjs itself fails when a server input has no coverage row.
set -eu
dir=docs/reports/self-configuration
work=$(mktemp -d "${TMPDIR:-/tmp}/hikyo-self-config.XXXXXX")
trap 'rm -rf "$work"' EXIT
cp -R "$dir/." "$work/"
go run ./scripts/self-config-inventory >"$work/variable-inventory.json"
node "$work/build.mjs" >/dev/null
stale=''
for output in variable-inventory.json index.html; do
	cmp -s "$work/$output" "$dir/$output" || stale="$stale $output"
done
if [ -n "$stale" ]; then
	printf 'self-config report is stale (%s): regenerate with the commands in %s/README.md and commit the result\n' "${stale# }" "$dir" >&2
	exit 1
fi
# A file the report directory does not track is left out of review.
untracked=$(git ls-files --others --exclude-standard -- "$dir")
[ -z "$untracked" ] || { printf 'untracked self-config report files:\n%s\n' "$untracked" >&2; exit 1; }
