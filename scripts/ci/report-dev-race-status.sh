#!/bin/sh
# Keeps one issue open while the daily race run of the dev tip is red. A dev push
# no longer runs the race detector, so this run is the only early warning before
# promotion, and a red run otherwise only appears in Actions. ci-dev-race.yml runs
# this from its own jobs, with the verdict in VERDICT: a run started with the
# workflow token triggers no workflow_run reporter, so the run reports itself.
# A second issue says the daily run could not be dispatched at all. Each issue has
# its own marker: report-dev-status.sh owns "Dev integration is red" and must not
# close either of them.
#
# VERDICT is success, failure, cancelled or dispatch_failed. A cancelled run says
# nothing about the code: it opens no issue, leaves an open red issue's body alone and
# adds one comment per run attempt. The issue names jobs only: commit text is
# attacker-controlled and never reaches the body.
set -eu

: "${GH_REPO:?}" "${VERDICT:?}" "${RUN_URL:?}"
GH_BIN=${GH_BIN:-gh}
# shellcheck source=scripts/ci/report-issue.sh
. "$(CDPATH='' cd -- "$(dirname "$0")" && pwd)/report-issue.sh"
red_marker='<!-- hikyo-dev-race-red'
dispatch_marker='<!-- hikyo-dev-race-dispatch'

# close_issue NUMBER COMMENT
close_issue() {
	$GH_BIN api -X POST "repos/$GH_REPO/issues/$1/comments" -f "body=$2" >/dev/null
	$GH_BIN api -X PATCH "repos/$GH_REPO/issues/$1" -f state=closed >/dev/null
}

# A dispatch happened, so the "could not be dispatched" issue is stale, unless this run
# was created before the failed dispatch: run IDs only grow, and the issue records the
# failed run's ID.
close_dispatch_issue() {
	found=$(open_issue "$dispatch_marker")
	[ -n "$found" ] || return 0
	failed_run=$(printf '%s' "$found" | sed -n 's/.* run=\([0-9]\{1,\}\).*/\1/p')
	[ -z "$failed_run" ] || [ "$RUN_ID" -gt "$failed_run" ] || return 0
	close_issue "$(issue_number "$found")" "The daily dev race run was dispatched again: $RUN_URL"
}

case "$VERDICT" in
dispatch_failed)
	: "${RUN_ID:?}"
	case "$RUN_ID" in *[!0-9]* | '') printf 'dev race status: invalid run\n' >&2; exit 2 ;; esac
	found=$(open_issue "$dispatch_marker")
	number=$(issue_number "$found")
	body="$dispatch_marker run=$RUN_ID -->
The daily race run of the dev tip could not be dispatched, so dev has had no race run today. Dev pushes skip the race detector: the merge queue runs it again on the promotion.

Run: $RUN_URL

This issue updates on each failed dispatch and closes when a dispatched race run starts again."
	upsert_issue "$number" 'Dev race run could not be dispatched' "$body"
	# A race report in its own concurrency group may have closed the issue since it was read.
	[ -z "$number" ] || $GH_BIN api -X PATCH "repos/$GH_REPO/issues/$number" -f state=open >/dev/null
	exit 0
	;;
success | failure | cancelled) ;;
*) printf 'dev race status: no verdict (%s)\n' "$VERDICT" >&2; exit 1 ;;
esac

: "${RUN_ID:?}" "${RUN_ATTEMPT:?}" "${HEAD_SHA:?}"
printf '%s' "$HEAD_SHA" | grep -Eq '^[0-9a-f]{40}$' || { printf 'dev race status: invalid head\n' >&2; exit 2; }
case "$RUN_ID$RUN_ATTEMPT" in *[!0-9]* | '') printf 'dev race status: invalid run\n' >&2; exit 2 ;; esac

# The race verdict is published first, so a failed dispatch-issue cleanup cannot
# hold it back; the cleanup failure still fails the job.
report_race() {
	found=$(open_issue "$red_marker")
	number=$(issue_number "$found")
	red=$(issue_red_sha "$found")

	if [ "$VERDICT" = cancelled ]; then
		[ -n "$number" ] || return 0
		note="<!-- hikyo-dev-race-cancelled run=$RUN_ID.$RUN_ATTEMPT -->"
		comments=$($GH_BIN api --paginate "repos/$GH_REPO/issues/$number/comments?per_page=100" \
			--jq ".[] | select(.user.login == \"github-actions[bot]\" and ((.body // \"\") | startswith(\"$note\"))) | .id")
		seen=$(printf '%s\n' "$comments" | head -n 1)
		[ -z "$seen" ] || return 0
		$GH_BIN api -X POST "repos/$GH_REPO/issues/$number/comments" -f "body=$note
The race run at $RUN_URL was cancelled, so it did not re-check this issue." >/dev/null
		return 0
	fi

	if [ "$VERDICT" = success ]; then
		[ -n "$number" ] || return 0
		printf '%s' "$red" | grep -Eq '^[0-9a-f]{40}$' || { printf 'dev race status: issue has no red commit\n' >&2; exit 1; }
		# A rerun of an older green commit says nothing about the newer red one.
		status=$(compare_status "$red" "$HEAD_SHA") || return 1
		case "$status" in ahead | identical) ;; *) return 0 ;; esac
		close_issue "$number" "The dev race run is green again at $HEAD_SHA: $RUN_URL"
		return 0
	fi

	# Never move the issue back to a commit older than the one it already names.
	if [ -n "$red" ]; then
		status=$(compare_status "$red" "$HEAD_SHA") || return 1
		[ "$status" != behind ] || return 0
	fi

	# A rerun of a commit older than the last green one says nothing about current dev,
	# and that green run closed the issue: do not open it again. A red run at the green
	# commit itself still reports, since a race can fail where it once passed.
	green=$($GH_BIN api "repos/$GH_REPO/actions/workflows/ci-dev-race.yml/runs?branch=dev&status=success&per_page=1" \
		--jq '.workflow_runs[0].head_sha // ""')
	if printf '%s' "$green" | grep -Eq '^[0-9a-f]{40}$'; then
		status=$(compare_status "$green" "$HEAD_SHA") || return 1
		[ "$status" != behind ] || return 0
	fi

	jobs=$(failed_job_names "$RUN_ID" "$RUN_ATTEMPT")
	body="$red_marker red_sha=$HEAD_SHA -->
The daily race run of the dev tip is red at $HEAD_SHA. Dev pushes skip the race detector, so fix or revert it before the next promotion: the merge queue runs it again on the promotion.

Run: $RUN_URL

Failed jobs:
${jobs:-- None listed. See the run.}

Commit: https://github.com/$GH_REPO/commit/$HEAD_SHA

This issue updates on each red run and closes when the dev race run is green again."

	upsert_issue "$number" 'Dev race run is red' "$body"
}

report_race
close_dispatch_issue
