#!/bin/sh
set -eu
: "${GH_BIN:=gh}"

# Exit 0: the latest strict rehearsal of COMMIT is green. Exit 1: it is missing,
# unfinished or red. Exit 4: GitHub could not be read. Exit 2: bad usage.
[ "$#" -eq 2 ] || { printf 'usage: %s OWNER/REPO COMMIT\n' "$0" >&2; exit 2; }
repository=$1 commit=$2
printf '%s\n' "$repository" | grep -Eq '^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$' || { printf 'rehearsal: invalid repository %s\n' "$repository" >&2; exit 2; }
printf '%s\n' "$commit" | grep -Eq '^[0-9a-f]{40}$' || { printf 'rehearsal: commit must be a full lowercase SHA-1\n' >&2; exit 2; }

# Only runs of the main workflow definition count, and their title names the
# tested revision (head_sha is only the main head at dispatch time).
workflow=config-rollout-rehearsal.yml
runs=$("$GH_BIN" api "repos/$repository/actions/workflows/$workflow/runs?branch=main&event=workflow_dispatch&per_page=100") || {
	printf 'rehearsal: could not read GitHub; nothing is decided\n' >&2
	exit 4
}
latest=$(printf '%s\n' "$runs" | jq -r --arg title "config-rollout rehearsal $commit" '
  [.workflow_runs[] | select(.head_branch == "main" and .event == "workflow_dispatch" and .display_title == $title)]
  | max_by(.run_number) | if . == null then "missing among the newest 100 main dispatches" else "\(.status)/\(.conclusion) \(.head_sha) \(.html_url)" end') || {
	printf 'rehearsal: unreadable run list; nothing is decided\n' >&2
	exit 4
}
case $latest in
'completed/success '*)
	read -r _ head url <<EOF
$latest
EOF
	# A tag named main also reports head_branch "main": the definition that ran
	# must be in the main branch's history.
	relation=$("$GH_BIN" api "repos/$repository/compare/$head...refs/heads/main" --jq .status) || {
		printf 'rehearsal: could not read GitHub; nothing is decided\n' >&2
		exit 4
	}
	case $relation in
	ahead | identical) printf 'rehearsal: strict config-rollout rehearsal of %s passed: %s\n' "$commit" "$url" ;;
	*) printf 'rehearsal: %s ran a workflow definition that is not on main\n' "$url" >&2; exit 1 ;;
	esac
	;;
*)
	printf 'rehearsal: latest strict rehearsal of %s is %s; run and wait for: gh workflow run %s --repo %s --ref main -f revision=%s\n' \
		"$commit" "$latest" "$workflow" "$repository" "$commit" >&2
	exit 1
	;;
esac
