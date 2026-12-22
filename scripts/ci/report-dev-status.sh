#!/bin/sh
# Keeps one issue open while dev integration is red. Coalesced dev runs can cover
# several PRs, and a red run otherwise only appears in Actions. fuzz-report.yml
# runs this from the default branch; nothing from dev is executed.
#
# The issue names jobs and PR numbers only. Commit text is attacker-controlled
# and never reaches the body.
set -eu

: "${GH_REPO:?}" "${RUN_ID:?}" "${RUN_ATTEMPT:?}" "${RUN_URL:?}" "${HEAD_SHA:?}" "${CONCLUSION:?}"
GH_BIN=${GH_BIN:-gh}
# shellcheck source=scripts/ci/report-issue.sh
. "$(CDPATH='' cd -- "$(dirname "$0")" && pwd)/report-issue.sh"
marker='<!-- hikyo-dev-red'

printf '%s' "$HEAD_SHA" | grep -Eq '^[0-9a-f]{40}$' || { printf 'dev status: invalid head\n' >&2; exit 2; }
case "$RUN_ID$RUN_ATTEMPT" in *[!0-9]* | '') printf 'dev status: invalid run\n' >&2; exit 2 ;; esac

found=$(open_issue "$marker")
number=$(issue_number "$found")

case "$CONCLUSION" in
success)
	[ -n "$number" ] || exit 0
	red=$(issue_red_sha "$found")
	printf '%s' "$red" | grep -Eq '^[0-9a-f]{40}$' || { printf 'dev status: issue has no red commit\n' >&2; exit 1; }
	# A rerun of an older green commit says nothing about the newer red one.
	status=$(compare_status "$red" "$HEAD_SHA") || exit 1
	case "$status" in ahead | identical) ;; *) exit 0 ;; esac
	# A replaced pending report can leave a rerun of an older green commit to run here.
	tip=$($GH_BIN api "repos/$GH_REPO/git/ref/heads/dev" --jq '.object.sha')
	[ "$tip" = "$HEAD_SHA" ] || exit 0
	$GH_BIN api -X POST "repos/$GH_REPO/issues/$number/comments" -f "body=Dev is green again at $HEAD_SHA: $RUN_URL" >/dev/null
	$GH_BIN api -X PATCH "repos/$GH_REPO/issues/$number" -f state=closed >/dev/null
	exit 0
	;;
failure | timed_out | startup_failure) ;;
*) exit 0 ;; # A cancelled or skipped run reached no verdict.
esac

# A rerun of an older commit says nothing about current dev: never report it once
# a newer commit went green, and never move the issue back to it.
red=$(issue_red_sha "$found")
if [ -n "$red" ]; then
	status=$(compare_status "$red" "$HEAD_SHA") || exit 1
	[ "$status" != behind ] || exit 0
fi

green=$($GH_BIN api "repos/$GH_REPO/actions/workflows/ci-dev.yml/runs?branch=dev&event=push&status=success&per_page=1" \
	--jq '.workflow_runs[0].head_sha // ""')
if printf '%s' "$green" | grep -Eq '^[0-9a-f]{40}$'; then
	compare=$($GH_BIN api "repos/$GH_REPO/compare/$green...$HEAD_SHA")
	case "$(printf '%s' "$compare" | jq -r '.status')" in behind | identical) exit 0 ;; esac
	pulls=$(printf '%s' "$compare" |
		jq -r '.commits[] | select(.commit.committer.name == "GitHub" and (.parents | length) == 2) | .commit.message | split("\n")[0]' |
		sed -n 's/^Merge pull request #\([1-9][0-9]*\) .*/- #\1/p')
	scope="PRs merged since the [last green commit](https://github.com/$GH_REPO/commit/$green):"
	[ -n "$pulls" ] || pulls='- None listed. See the commit range.'
	range="If that green run checked only docs, an earlier docs PR can also be the cause.

Compare: https://github.com/$GH_REPO/compare/$green...$HEAD_SHA"
	# The compare API lists a limited number of commits.
	if printf '%s' "$compare" | jq -e '.total_commits > (.commits | length)' >/dev/null; then
		range="This list may be partial. $range"
	fi
else
	scope='No green dev commit exists yet.'
	pulls=
	range=
fi

# A failed jobs read must not silence the alert: write the issue, then fail the run.
jobs_unread=
jobs=$(failed_job_names "$RUN_ID" "$RUN_ATTEMPT") || jobs_unread=1
[ -z "$jobs_unread" ] || jobs='- Job list unavailable (jobs API read failed). See the run.'
body="$marker red_sha=$HEAD_SHA -->
Dev integration is red at $HEAD_SHA. Fix or revert it before the next promotion.

Run: $RUN_URL

Failed jobs:
${jobs:-- None listed. See the run.}

$scope
$pulls

$range

This issue updates on each red run and closes when dev is green again."

upsert_issue "$number" 'Dev integration is red' "$body"
[ -z "$jobs_unread" ] || { printf 'dev status: jobs API read failed\n' >&2; exit 1; }
