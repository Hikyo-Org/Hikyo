#!/bin/sh
# Sourced by report-dev-status.sh, report-dev-race-status.sh and
# report-macos-scan-status.sh, which own the wording and the branches. The caller sets GH_REPO and GH_BIN and runs `set -eu`.
#
# Every gh read is captured in a variable before it is processed: without pipefail
# a failed read piped into head or sed would look like "no issue" and open a duplicate.

# GH_BIN is deliberately unquoted below: the tests may set it to a stub command.

# open_issue MARKER: prints "number<TAB>first body line" of the bot's first open issue with that marker.
open_issue() {
	_issues=$($GH_BIN api --paginate "repos/$GH_REPO/issues?state=open&per_page=100" \
		--jq ".[] | select(.user.login == \"github-actions[bot]\" and (.pull_request == null) and ((.body // \"\") | startswith(\"$1\"))) | [.number, (.body | split(\"\n\")[0])] | @tsv") || return 1
	printf '%s\n' "$_issues" | head -n 1
}

# issue_number FOUND, issue_red_sha FOUND: fields of an open_issue result.
issue_number() {
	printf '%s' "$1" | cut -f1
}
issue_red_sha() {
	printf '%s' "$1" | sed -n 's/.*red_sha=\([0-9a-f]\{40\}\).*/\1/p'
}

# compare_status RED HEAD: prints how HEAD relates to RED (ahead, identical, behind, diverged);
# non-zero when the read fails. The caller decides on the early exit, so it shows in the caller.
compare_status() {
	$GH_BIN api "repos/$GH_REPO/compare/$1...$2" --jq '.status'
}

# failed_job_names RUN_ID RUN_ATTEMPT: "- name" lines. Job names come from the workflow
# definition, so keep only plain characters. Pages of 50: GitHub can answer 502 for 100 (#2158).
failed_job_names() {
	_jobs=$($GH_BIN api --paginate "repos/$GH_REPO/actions/runs/$1/attempts/$2/jobs?per_page=50" \
		--jq '.jobs[] | select(.conclusion == "failure" or .conclusion == "timed_out") | .name') || return 1
	[ -z "$_jobs" ] || printf '%s\n' "$_jobs" | LC_ALL=C sed 's/[^A-Za-z0-9 ._()\/-]//g; s/^/- /'
}

# upsert_issue NUMBER TITLE BODY: updates issue NUMBER, or opens one when NUMBER is empty.
upsert_issue() {
	if [ -n "$1" ]; then
		$GH_BIN api -X PATCH "repos/$GH_REPO/issues/$1" -f "body=$3" >/dev/null
	else
		$GH_BIN api -X POST "repos/$GH_REPO/issues" -f "title=$2" -f "body=$3" >/dev/null
	fi
}
