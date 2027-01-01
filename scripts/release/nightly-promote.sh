#!/bin/sh
# Lands an eligible dev commit on main through the merge queue, so the
# nightly can build it from main with main's signing identity. Runs from main's
# own checkout: nothing from dev is executed, only its commit id is read.
#
# Reads use GH_TOKEN (the workflow token). Every write uses APP_TOKEN, because
# a pull request opened with the workflow token starts no CI. A failure here
# leaves main untouched.
set -eu

: "${GH_REPO:?}" "${GITHUB_SHA:?}" "${GH_TOKEN:?}" "${APP_TOKEN:?}"
GH_BIN=${GH_BIN:-gh}
GO_BIN=${GO_BIN:-go}
server=${GITHUB_SERVER_URL:-https://github.com}
max_age=10800
# REST lists a commit's check runs from its newest 1,000 suites only. Keep this equal
# to checksuites.Margin so suites added during a read cannot push a head over unnoticed.
suite_margin=900
repo_root=$(CDPATH='' cd -- "$(dirname "$0")/../.." && pwd)
work=$(mktemp -d "${TMPDIR:-/tmp}/hikyo-nightly-promote.XXXXXX")
trap 'rm -rf "$work"' EXIT HUP INT TERM

note() {
	printf '%s\n' "$*"
	if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then printf '%s\n' "$*" >>"$GITHUB_STEP_SUMMARY"; fi
}
die() {
	printf 'nightly-promote: %s\n' "$*" >&2
	exit 1
}
write() { GH_TOKEN=$APP_TOKEN "$GH_BIN" "$@"; }
# Prints nothing for a missing branch. Any other failure stops the run.
branch_sha() {
	if sha=$("$GH_BIN" api "repos/$GH_REPO/git/ref/heads/$1" --jq '.object.sha' 2>"$work/err"); then
		printf '%s\n' "$sha"
	elif grep -F '(HTTP 404)' "$work/err" >/dev/null; then
		return 0
	else
		cat "$work/err" >&2
		return 1
	fi
}
arm() { write pr merge "$1" --repo "$GH_REPO" --auto --merge --match-head-commit "$commit"; }

printf '%s\n' "$GH_REPO" | grep -Eq '^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$' || die 'invalid repository'
printf '%s\n' "$GITHUB_SHA" | grep -Eq '^[0-9a-f]{40}$' || die 'invalid main commit'
printf '%s\n' "${GITHUB_REPOSITORY_ID:-}" | grep -Eq '^[1-9][0-9]*$' || die 'invalid repository id'
date_utc=${PROMOTE_DATE:-$(date -u +%Y%m%d)}
printf '%s\n' "$date_utc" | grep -Eq '^[0-9]{8}$' || die 'invalid date'

# NIGHTLY_PROMOTION_PAUSED holds main at a rehearsed commit before a stable release. Only
# this step stops: the back-merge of main into dev is a step of its own.
case "${PROMOTION_PAUSED:-}" in
'') ;;
true)
	# A promotion that is already open could still land, and it is not this pause's to close.
	still_open=$("$GH_BIN" api --paginate "repos/$GH_REPO/pulls?state=open&base=main&per_page=100" --jq \
		'.[] | select(.head.repo.id == .base.repo.id and (.head.ref | startswith("release/nightly-"))) | "#\(.number)"') ||
		die 'promotion is paused, but the open promotions cannot be read'
	[ -z "$still_open" ] || die "promotion is paused, but an open promotion can still land; close it by hand: $(printf '%s' "$still_open" | tr '\n' ' ')"
	note 'nightly-promote: PAUSED on purpose. The repository variable NIGHTLY_PROMOTION_PAUSED is true, so no dev commit goes to main. Delete the variable to resume.'
	exit 0
	;;
*) die 'the repository variable NIGHTLY_PROMOTION_PAUSED must be true or absent; nothing was promoted' ;;
esac

dev_sha=$(branch_sha dev)
if [ -z "$dev_sha" ]; then
	note 'nightly-promote: dev does not exist yet, so there is nothing to promote.'
	exit 0
fi

if [ "${CI_QUEUE_FIRST:-}" = true ]; then
	commit=$dev_sha
	printf '%s\n' "$commit" | grep -Eq '^[0-9a-f]{40}$' || die 'invalid dev tip'
	"$GO_BIN" -C "$repo_root" run -p 2 ./scripts/ci/source-proof \
		--repository "$GH_REPO" --mode dev --commit "$commit" --authority-commit "$GITHUB_SHA" --candidate-only ||
		die 'dev tip is not eligible for the main queue'
else
	# A failure here is the signal: no green dev commit, or a CI definition on main
	# that dev has not taken back yet.
	proof=$("$GO_BIN" -C "$repo_root" run -p 2 ./scripts/ci/source-proof \
		--repository "$GH_REPO" --mode dev --latest --authority-commit "$GITHUB_SHA") ||
		die 'no verified green dev commit to promote'
	commit=$(printf '%s' "$proof" | jq -er '.commit')
	run_id=$(printf '%s' "$proof" | jq -er '.run_id')
	printf '%s\n' "$commit" | grep -Eq '^[0-9a-f]{40}$' || die 'invalid dev commit from source proof'
	printf '%s\n' "$run_id" | grep -Eq '^[1-9][0-9]*$' || die 'invalid source proof run'
fi

# Commits the dev commit has that main lacks. Main carries merge commits dev
# lacks, so diverged is the ordinary case.
compare=$("$GH_BIN" api "repos/$GH_REPO/compare/main...$commit")
status=$(printf '%s' "$compare" | jq -er '.status')
case "$status" in
behind | identical)
	note "nightly-promote: main already contains $commit."
	exit 0
	;;
ahead | diverged) ;;
*) die "unexpected compare status '$status' for $commit" ;;
esac
# The queue's DCO check skips merge commits and refuses an empty range, so a dev
# tip with only merges (a backmerge) can never be admitted. A truncated list may
# hide a real commit, so it counts as content.
if printf '%s' "$compare" | jq -e '(.commits | length) as $listed | .total_commits == $listed and all(.commits[]; (.parents | length) > 1)' >/dev/null; then
	note "nightly-promote: $commit adds only merge commits to main, so there is nothing to promote."
	exit 0
fi

repo_lower=$(printf '%s' "$GH_REPO" | tr '[:upper:]' '[:lower:]')
open=$("$GH_BIN" api --paginate "repos/$GH_REPO/pulls?state=open&base=main&per_page=100" --jq \
	".[] | select(((.head.repo.full_name // \"\") | ascii_downcase) == \"$repo_lower\" and (.head.ref | startswith(\"release/nightly-\"))) | [.number, ((.head.sha // \"\") | if . == \"\" then \"-\" else . end), .head.ref, (.auto_merge != null), ((.created_at | fromdateiso8601?) // \"-\")] | @tsv")
# Sets suites_problem to why commit $1's check suite count cannot vouch for a
# listing by commit: unreadable, foreign, or above the margin. Empty means usable.
# It never stops the run: a head that cannot be read is a stuck reason, so a
# superseded promotion is still closed and replaced.
suites_problem=
# First line of the last failed read, as plain printable text.
first_line() { head -n 1 "$work/err" | tr -cd '[:print:]' | cut -c1-200 | sed 's/##\[/## [/g'; }
count_suites() {
	suites_problem=
	# shellcheck disable=SC2016 # GraphQL variables, not shell ones.
	if ! count=$("$GH_BIN" api graphql -f 'query=query($o:String!,$n:String!,$c:GitObjectID!){repository(owner:$o,name:$n){databaseId object(oid:$c){... on Commit{oid checkSuites{totalCount}}}}}' \
		-f "o=${GH_REPO%%/*}" -f "n=${GH_REPO#*/}" -f "c=$1" \
		--jq ".data.repository | select(.databaseId == $GITHUB_REPOSITORY_ID and .object.oid == \"$1\") | .object.checkSuites.totalCount" 2>"$work/err"); then
		suites_problem="the check suite count cannot be read: $(first_line)"
	elif ! printf '%s\n' "$count" | grep -Eq '^[0-9]{1,9}$'; then
		suites_problem='the check suite count is incomplete or belongs to another commit or repository'
	elif [ "$count" -gt "$suite_margin" ]; then
		suites_problem="$count check suites, above $suite_margin"
	fi
}
# A refused or failed admission, or a PR that has sat for hours, means this promotion
# cannot land.
stuck_reason() {
	check='{}'
	reason=
	# Bad data on one promotion must not stop the run before it is closed and replaced.
	if ! printf '%s\n' "$1" | grep -Eq '^[0-9a-f]{40}$' || ! printf '%s\n' "$2" | grep -Eq '^(0|[1-9][0-9]{0,11})$'; then
		reason='its head commit or age is invalid, so its ci-queue-required check cannot be read'
		return 0
	fi
	# This count saves a REST read of a head that cannot be listed; the one after
	# the read is what proves the listing was complete.
	count_suites "$1"
	if [ -z "$suites_problem" ]; then
		# Without pipefail a failed read piped into jq would pass for an empty list, so
		# collect the exit status of the read itself first.
		if "$GH_BIN" api --paginate "repos/$GH_REPO/commits/$1/check-runs?check_name=ci-queue-required&per_page=100" \
			--jq '.check_runs[] | select(.app.id == 15368 and .app.slug == "github-actions")' >"$work/runs" 2>"$work/err"; then
			check=$(jq -s 'max_by(.id) // {}' "$work/runs") || suites_problem='the check run listing is not valid JSON'
		else
			suites_problem="the check runs cannot be read: $(first_line)"
		fi
		# Suites only grow, so a count within the margin now bounds the listing above.
		[ -n "$suites_problem" ] || count_suites "$1"
	fi
	if [ -n "$suites_problem" ]; then
		check='{}'
		reason="its ci-queue-required check cannot be read reliably ($suites_problem)"
		return 0
	fi
	state=$(printf '%s' "$check" | jq -r '"\(.status // "none")/\(.conclusion // "none")"')
	case "$state" in
	none/* | queued/* | in_progress/* | completed/success) ;;
	*) reason="the ci-queue-required check is $state" ;;
	esac
	if [ -z "$reason" ] && [ $((now - $2)) -gt "$max_age" ]; then
		reason="it has not landed after more than $((max_age / 3600)) hours"
	fi
}
# The check text is untrusted. Keep it in the log only, as plain printable lines that
# cannot begin or embed a workflow command.
quote_check() { printf '%s' "$check" | jq -r "$1 // \"\"" | tr -cd '[:print:]\n' | head -n 20 | cut -c1-300 | sed 's/##\[/## [/g; s/^/    | /'; }
report_stuck() {
	{
		printf 'nightly-promote: %s #%s (%s/%s/pull/%s) is stuck: %s.\n' "${2:-promotion}" "$1" "$server" "$GH_REPO" "$1" "$reason"
		printf '  Check title:\n%s\n  Check summary:\n%s\n' "$(quote_check .output.title)" "$(quote_check .output.summary)"
		printf '  Read the check and the merge queue run, fix the cause, and run nightly-promote again.\n'
	} >&2
}

now=${PROMOTE_NOW:-$(date +%s)}
printf '%s\n' "$now" | grep -Eq '^[0-9]+$' || die 'invalid clock'
stuck=false
same=
same_armed=false
same_created=0
tab=$(printf '\t')
if [ "${CI_QUEUE_FIRST:-}" = true ]; then
	# An armed hotfix lands first, but only while it can: past max_age or with a
	# refused or unreadable check it is stuck, and holding promotion for it
	# silently would leave main stopped behind a green run. Report it and fail.
	hotfixes=$("$GH_BIN" api --paginate "repos/$GH_REPO/pulls?state=open&base=main&per_page=100" --jq \
		".[] | select(((.head.repo.full_name // \"\") | ascii_downcase) == \"$repo_lower\" and (.head.ref | startswith(\"hotfix/\")) and .auto_merge != null and .draft != true) | [.number, ((.head.sha // \"\") | if . == \"\" then \"-\" else . end), ((.created_at | fromdateiso8601?) // \"-\")] | @tsv")
	deferring=false
	while IFS=$tab read -r number head created; do
		[ -n "$number" ] || continue
		printf '%s\n' "$number" | grep -Eq '^[1-9][0-9]*$' || die 'invalid hotfix pull request number'
		# Only an eligible (vouched, unrevoked) hotfix may hold promotion: an ineligible
		# one is neither prioritized nor reported, and an unverifiable one is skipped.
		if eligibility=$("$GO_BIN" -C "$repo_root" run -p 2 ./scripts/ci/pr-gate \
			--vouch-pr "$number" --expected-head "$head"); then
			[ "$eligibility" = 'allowed=true' ] || continue
		else
			note "nightly-promote: cannot verify eligibility for hotfix #$number."
			continue
		fi
		stuck_reason "$head" "$created"
		if [ -n "$reason" ]; then
			report_stuck "$number" hotfix
			stuck=true
		else
			deferring=true
		fi
	done <<EOF
$hotfixes
EOF
	[ "$stuck" = false ] || exit 1
	if [ "$deferring" = true ]; then
		note 'nightly-promote: prioritizing a hotfix with auto-merge enabled.'
		exit 0
	fi
fi
while IFS=$tab read -r number head ref armed created; do
	[ -n "$number" ] || continue
	printf '%s\n' "$number" | grep -Eq '^[1-9][0-9]*$' || die 'invalid pull request number'
	printf '%s\n' "$ref" | grep -Eq '^release/nightly-[0-9]{8}-[0-9a-f]{7}$' ||
		die "pull request #$number is a release/nightly- branch this workflow did not create; close it by hand"
	if [ "$head" = "$commit" ]; then
		same=$number
		same_armed=$armed
		same_created=$created
		continue
	fi
	# Replacing a promotion that could not land must not hide why main stopped moving.
	stuck_reason "$head" "$created"
	# Queue-first keeps a healthy armed promotion and reconciles the newest dev tip
	# when it lands. A failed merge group dequeues the PR and disarms it, so an
	# unarmed one is dead, not waiting, and is replaced like any other.
	if [ "${CI_QUEUE_FIRST:-}" = true ] && [ "$armed" = true ] && [ -z "$reason" ]; then
		note "nightly-promote: #$number is active. Reconcile the newest dev tip when it lands."
		# An earlier superseded promotion that was stuck keeps its failing exit.
		[ "$stuck" = false ] || exit 1
		exit 0
	fi
	[ -z "$reason" ] || { report_stuck "$number"; stuck=true; }
	write api -X POST "repos/$GH_REPO/issues/$number/comments" \
		-f "body=A newer eligible dev commit exists, so nightly-promote.yml replaces this promotion." >/dev/null
	write api -X PATCH "repos/$GH_REPO/pulls/$number" -f state=closed >/dev/null
	if ! write api -X DELETE "repos/$GH_REPO/git/refs/heads/$ref" >/dev/null 2>"$work/err"; then
		grep -E 'Reference does not exist|\(HTTP 404\)' "$work/err" >/dev/null || { cat "$work/err" >&2; exit 1; }
	fi
	note "nightly-promote: closed superseded promotion #$number."
done <<EOF
$open
EOF

# A transient queue failure disarms the PR, so arm it again. An old PR still reports,
# so a promotion that fails every night cannot stay green while main stops moving.
if [ -n "$same" ]; then
	if [ "$same_armed" != true ]; then
		arm "$same"
		note "nightly-promote: queued promotion #$same again for $commit."
	fi
	stuck_reason "$commit" "$same_created"
	[ -z "$reason" ] || { report_stuck "$same"; stuck=true; }
	[ "$stuck" = false ] || exit 1
	note "nightly-promote: promotion #$same already carries $commit and is queued."
	exit 0
fi

short=$(printf '%.7s' "$commit")
branch="release/nightly-$date_utc-$short"
existing=$(branch_sha "$branch")
if [ -z "$existing" ]; then
	write api -X POST "repos/$GH_REPO/git/refs" -f "ref=refs/heads/$branch" -f "sha=$commit" >/dev/null
elif [ "$existing" != "$commit" ]; then
	die "$branch already exists at $existing, not $commit"
fi

if [ "${CI_QUEUE_FIRST:-}" = true ]; then
	body=$(printf 'Promotes dev commit %s. Full validation is pending on the exact merge group.\n\nOpened and queued by nightly-promote.yml. Do not push to this branch.\n' "$commit")
else
	body=$(printf 'Promotes the last complete green dev commit %s to main, so the next nightly is built and signed from main.\n\nSource proof: %s/%s/actions/runs/%s\n\nOpened and queued by nightly-promote.yml. Do not push to this branch.\n' \
		"$commit" "$server" "$GH_REPO" "$run_id")
fi
number=$(write api -X POST "repos/$GH_REPO/pulls" -f "title=chore(release): promote dev $short to main for the nightly" \
	-f "head=$branch" -f base=main -f "body=$body" --jq '.number')
printf '%s\n' "$number" | grep -Eq '^[1-9][0-9]*$' || die 'invalid pull request number from GitHub'
arm "$number"
note "nightly-promote: opened and queued promotion #$number for $commit."
[ "$stuck" = false ] || exit 1
