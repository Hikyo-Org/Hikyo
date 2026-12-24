#!/bin/sh
# Fails the nightly run while nightly-promote.yml is failing or has stopped
# running, so publishing from a stale main cannot report a misleading success.
# Reads only, with the workflow token. Runs from main's own checkout.
set -eu

: "${GH_REPO:?}" "${GH_TOKEN:?}"
GH_BIN=${GH_BIN:-gh}
server=${GITHUB_SERVER_URL:-https://github.com}
# 36 hours, not 24: GitHub starts scheduled runs 4 to 10 hours late, and one
# promote-to-nightly gap measured 30h53m.
window=129600
work=$(mktemp -d "${TMPDIR:-/tmp}/hikyo-promotion-health.XXXXXX")
trap 'rm -rf "$work"' EXIT HUP INT TERM

# Workflow commands are read from stdout; only validated values reach them.
fail() {
	printf '::error::%s\n' "$*"
	exit 1
}

printf '%s\n' "$GH_REPO" | grep -Eq '^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$' || fail 'invalid repository'
now=${PROMOTION_HEALTH_NOW:-$(date +%s)}
printf '%s\n' "$now" | grep -Eq '^[0-9]{1,12}$' || fail 'invalid clock'
since=$((now - window))

# The newest completed run per promoting event, straight from the API: no listing
# window can drop a run that queued for long, and the landing trigger's runs
# (pull_request_target) are not promotions.
: >"$work/runs"
for event in schedule workflow_dispatch; do
	"$GH_BIN" api "repos/$GH_REPO/actions/workflows/nightly-promote.yml/runs?branch=main&event=$event&status=completed&per_page=1" --jq \
		'.workflow_runs[] | [.created_at, .id, (.conclusion // "-"), ((.updated_at | fromdateiso8601?) // "-")] | @tsv' \
		>>"$work/runs" 2>"$work/err" || {
		# gh's reason, kept from being read as a workflow command.
		head -n 5 "$work/err" | tr -cd '[:print:]\n' | sed 's/::/: :/g' >&2
		fail 'nightly-promote.yml runs cannot be read, so promotion health is unknown'
	}
done
# The latest promotion is the newest by creation, whatever its outcome.
latest=$(sort "$work/runs" | tail -n 1)
[ -n "$latest" ] || fail 'nightly-promote.yml has no completed scheduled or manual run on main, so promotion is not running.'
tab=$(printf '\t')
IFS=$tab read -r _ run_id conclusion completed <<EOF
$latest
EOF
printf '%s\n' "$run_id" | grep -Eq '^[1-9][0-9]*$' || fail 'nightly-promote.yml returned an unexpected run record.'
printf '%s\n' "$conclusion" | grep -Eq '^[a-z_-]+$' || fail 'nightly-promote.yml returned an unexpected run record.'
url="$server/$GH_REPO/actions/runs/$run_id"
printf '%s\n' "$completed" | grep -Eq '^[0-9]{1,12}$' || fail 'nightly-promote.yml returned an unexpected run record.'
[ "$completed" -ge "$since" ] || fail "The latest nightly-promote.yml run finished more than 36 hours ago, so promotion has stopped running: $url"
[ "$conclusion" = success ] || fail "The latest nightly-promote.yml run ended '$conclusion', so main has stopped taking dev, or dev has stopped taking main: $url"
# An intended pause is not a fault, but it must not pass for a healthy promotion either.
# Everything above still applies: the paused run also carries the back-merge. This reads the
# variable as it is now, so right after its removal the last paused run counts as healthy.
if [ "${PROMOTION_PAUSED:-}" = true ]; then
	printf '::warning::Promotion of dev to main is paused on purpose: the repository variable NIGHTLY_PROMOTION_PAUSED is true. The latest nightly-promote.yml run succeeded: %s\n' "$url"
	exit 0
fi
printf 'Promotion is healthy: %s\n' "$url"
