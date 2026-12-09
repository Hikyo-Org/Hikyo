#!/bin/sh
# Regenerate the self-configuration report from the checkout in the current
# directory and fail when a committed output is stale (#1692). build.mjs itself
# fails when a server input has no coverage row.
set -eu
dir=docs/reports/self-configuration
go run ./scripts/self-config-inventory >"$dir/variable-inventory.json"
node "$dir/build.mjs"
git diff --exit-code --stat -- "$dir/variable-inventory.json" "$dir/index.html" || {
	printf 'self-config report is stale: run %s and commit the result\n' scripts/ci/check-self-config-report.sh >&2
	exit 1
}
# git diff misses untracked files
untracked=$(git ls-files --others --exclude-standard -- "$dir")
[ -z "$untracked" ] || { printf 'untracked self-config report files:\n%s\n' "$untracked" >&2; exit 1; }
