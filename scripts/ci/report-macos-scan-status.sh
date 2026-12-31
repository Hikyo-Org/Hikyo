#!/bin/sh
# Keeps one issue, assigned to the owner, open while a daily macos-scan run did not pass
# (docs/adr/ci-coverage-cuts.md, cut 5). Nothing on the dev or merge-queue path runs these
# tests on macOS any more, so this issue is the only early warning. macos-scan.yml runs this
# from the daily run on main and from the dev run that it dispatched. Each looks at the newest
# daily run of both branches, so whichever finishes last closes the issue, and a re-run of an
# old run changes nothing.
#
# It separates "GitHub had no Mac" from "the tests failed": the first needs a re-run, the
# second a fix. GitHub cancels a job it finds no runner for, and that job has no runner name.
# shellcheck disable=SC2016 # Markdown backticks and jq variables stay literal.
set -eu

: "${GH_REPO:?}" "${DISPATCH:?}" "${RUN_URL:?}"
GH_BIN=${GH_BIN:-gh}
# shellcheck source=scripts/ci/report-issue.sh
. "$(CDPATH='' cd -- "$(dirname "$0")" && pwd)/report-issue.sh"
owner=Dunky13
marker='<!-- hikyo-macos-scan'

# leg BRANCH QUERY: prints "- BRANCH: STATE ..." for the newest daily run of BRANCH, where
# STATE is "passed", "running" or, for a run without a pass, what to do about it.
leg() {
	_run=$($GH_BIN api "repos/$GH_REPO/actions/workflows/macos-scan.yml/runs?branch=$1&$2&per_page=1" \
		--jq '.workflow_runs[0] // empty | "\(.id) \(.run_attempt) \(.html_url) \(.name | ltrimstr("macos-scan "))"') || return 1
	[ -n "$_run" ] || { printf -- '- %s: **no daily run exists**\n' "$1"; return 0; }
	read -r _id _attempt _url _sha <<RUN
$_run
RUN
	# Step names come from the workflow definition: keep only plain characters.
	_state=$($GH_BIN api "repos/$GH_REPO/actions/runs/$_id/attempts/$_attempt/jobs?per_page=100" --jq '
		[.jobs[] | select(.name == "scan")][0] |
		if . == null then "**the scan job is missing**"
		elif .status != "completed" then "running"
		elif .conclusion == "success" then "passed"
		elif (.runner_name // "") == "" then "**no Mac was available.** The tests did not run. Nothing to fix: ci-macos-retry.yml reruns it up to attempt 3, which uses Blacksmith. After that, wait for the next daily run."
		else ([.steps[]? | select(.conclusion == "failure") | .name | gsub("[^A-Za-z0-9 ._()/-]"; "")]) as $failed |
			if any($failed[]; . == "Scanner tests" or . == "File synchronization tests")
			then "**the tests failed** (\($failed | join(", "))). Fix or revert the change: no other required check runs them on macOS."
			else "**the job ended without a test result** (\([.conclusion] + $failed | join(", "))). See the run." end
		end') || return 1
	printf -- '- %s at `%s`: %s %s\n' "$1" "$_sha" "$_state" "$_url"
}

main=$(leg main event=schedule)
case "$DISPATCH" in
# The dev run does not dispatch. Any other result means that dev had no run today.
success | skipped) dev=$(leg dev 'event=workflow_dispatch&actor=github-actions%5Bbot%5D') ;;
*) dev="- dev: **today's run could not be started** ($DISPATCH). See $RUN_URL" ;;
esac

found=$(open_issue "$marker")
number=$(issue_number "$found")
failing=false
running=false
for state in "$main" "$dev"; do
	case "$state" in
	*': passed '*) ;;
	*': running '*) running=true ;;
	*) failing=true ;;
	esac
done

if [ "$failing" = false ]; then
	# The run that is still going reports again when it ends.
	if [ "$running" = false ] && [ -n "$number" ]; then
		$GH_BIN api -X POST "repos/$GH_REPO/issues/$number/comments" -f "body=The daily macOS tests passed on both branches.

$main
$dev" >/dev/null
		$GH_BIN api -X PATCH "repos/$GH_REPO/issues/$number" -f state=closed >/dev/null
	fi
	exit 0
fi

detail="A daily macOS test run did not pass.

$main
$dev"
if [ -n "$number" ]; then
	# A comment, not an edit: only a comment notifies the owner that the reason changed.
	$GH_BIN api -X POST "repos/$GH_REPO/issues/$number/comments" -f "body=$detail" >/dev/null
else
	$GH_BIN api -X POST "repos/$GH_REPO/issues" -f 'title=ci: daily macOS tests did not pass' -f "assignees[]=$owner" -f "body=$marker -->
$detail

This blocks no merge and no nightly. A stable release needs a passed macOS run of its own commit. Each daily run that ends while a branch has no pass adds a comment here. The issue closes when both branches pass." >/dev/null
fi
