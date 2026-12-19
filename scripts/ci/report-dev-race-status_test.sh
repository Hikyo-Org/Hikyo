#!/bin/sh
# Drives report-dev-race-status.sh with a stub gh that records the writes it would make.
# shellcheck disable=SC2089,SC2090 # The stub reads these JSON documents from the environment.
set -eu

script="$(CDPATH='' cd -- "$(dirname "$0")" && pwd)/report-dev-race-status.sh"
work=$(mktemp -d "${TMPDIR:-/tmp}/hikyo-dev-race-status-fixture.XXXXXX")
trap 'rm -rf "$work"' EXIT HUP INT TERM
head=$(printf 'a%.0s' $(seq 40))
red=$(printf 'c%.0s' $(seq 40))

# Serves fixture JSON and applies --jq with jq as gh does, so real selectors run.
cat >"$work/gh" <<'STUB'
#!/bin/sh
[ "$1" = api ] || exit 9
shift
filter=
method=GET
fields=
while [ "$#" -gt 0 ]; do
	case "$1" in
	--paginate) ;;
	--jq) filter=$2; shift ;;
	-X) method=$2; shift ;;
	-f) fields="$fields $2"; shift ;;
	*) url=$1 ;;
	esac
	shift
done
if [ "$method" != GET ]; then
	printf '%s %s %s\n' "$method" "$url" "$fields" >>"$CALLS"
	exit 0
fi
case "$url" in
*/issues\?*) [ -z "${FAIL_ISSUES:-}" ] || exit 1; json=$ISSUES ;;
*/jobs\?*) [ -z "${FAIL_JOBS:-}" ] || exit 1; json='{"jobs":[{"name":"race-run / race shard (8)","conclusion":"failure"},{"name":"race-run / `lint` @everyone","conclusion":"timed_out"},{"name":"race-run / docs","conclusion":"success"}]}' ;;
*/comments\?*) [ -z "${FAIL_COMMENTS:-}" ] || exit 1; json=${COMMENTS:-[]} ;;
*/actions/workflows/ci-dev-race.yml/runs\?branch=dev\&status=success\&per_page=1) json=$RUNS ;;
*/compare/"$GREEN"...*) json=$COMPARE_GREEN ;;
*/compare/*) json=$COMPARE ;;
*) exit 8 ;;
esac
if [ -n "$filter" ]; then
	printf '%s' "$json" | jq -r "$filter"
else
	printf '%s' "$json"
fi
STUB
chmod +x "$work/gh"

fail() {
	printf 'dev race status fixture failed: %s\n' "$1" >&2
	exit 1
}
run() {
	: >"$work/calls"
	GH_BIN=$work/gh CALLS=$work/calls GH_REPO=o/r RUN_ID=5 RUN_ATTEMPT=1 RUN_URL=https://example.test/5 \
		HEAD_SHA=$head VERDICT=$1 "$script" >/dev/null
}

green=$(printf 'b%.0s' $(seq 40))
export ISSUES='[]' COMPARE='{"status":"ahead"}' RUNS='{"workflow_runs":[]}' GREEN="$green" COMPARE_GREEN='{"status":"ahead"}'
run failure
grep -F 'POST repos/o/r/issues ' "$work/calls" >/dev/null || fail 'red run opened no issue'
grep -F 'title=Dev race run is red' "$work/calls" >/dev/null || fail 'issue lost its own title'
grep -F 'Dev integration is red' "$work/calls" >/dev/null && fail 'issue reused the dev integration title'
grep -F '<!-- hikyo-dev-race-red red_sha='"$head" "$work/calls" >/dev/null || fail 'issue lost its marker or red commit'
grep -F -- '- race-run / race shard (8)' "$work/calls" >/dev/null || fail 'failed job missing'
grep -F 'race-run / docs' "$work/calls" >/dev/null && fail 'passing job listed'
grep -F '`' "$work/calls" >/dev/null && fail 'job name markup reached the issue'

# The dev integration issue has another marker: it is neither updated nor closed here.
export ISSUES="[{\"number\":7,\"user\":{\"login\":\"github-actions[bot]\"},\"body\":\"<!-- hikyo-dev-red red_sha=$red -->\nold\"}]"
run failure
grep -F 'POST repos/o/r/issues ' "$work/calls" >/dev/null || fail 'the dev integration issue was taken for the race issue'
run success
[ ! -s "$work/calls" ] || fail 'green race run touched the dev integration issue'

export ISSUES="[{\"number\":12,\"user\":{\"login\":\"github-actions[bot]\"},\"body\":\"<!-- hikyo-dev-race-red red_sha=$red -->\nold\"},{\"number\":13,\"user\":{\"login\":\"someone\"},\"body\":\"<!-- hikyo-dev-race-red red_sha=$red -->\"}]"
run failure
grep -F 'PATCH repos/o/r/issues/12 ' "$work/calls" >/dev/null || fail 'second red run did not update the issue'
grep -F 'POST repos/o/r/issues ' "$work/calls" >/dev/null && fail 'duplicate issue opened'
run success
grep -F 'PATCH repos/o/r/issues/12  state=closed' "$work/calls" >/dev/null || fail 'first green run did not close the issue'

export COMPARE='{"status":"behind"}'
run success
[ ! -s "$work/calls" ] || fail 'rerun of an older commit closed the issue'
run failure
[ ! -s "$work/calls" ] || fail 'red rerun of an older commit moved the issue back'

# A cancelled run opens no issue and never rewrites a red issue: it adds one comment per attempt.
export COMPARE='{"status":"ahead"}' ISSUES='[]'
run cancelled
[ ! -s "$work/calls" ] || fail 'cancelled run without an issue wrote'
export ISSUES="[{\"number\":31,\"user\":{\"login\":\"github-actions[bot]\"},\"body\":\"<!-- hikyo-dev-race-red red_sha=$red -->\nold\"}]"
run cancelled
grep -F 'POST repos/o/r/issues/31/comments ' "$work/calls" >/dev/null || fail 'cancelled run left no comment'
grep -F 'https://example.test/5' "$work/calls" >/dev/null || fail 'comment lost the run link'
[ "$(grep -c '^[A-Z]* repos' "$work/calls")" = 1 ] || fail 'cancelled run wrote more than one call'
grep -F 'PATCH' "$work/calls" >/dev/null && fail 'cancelled run rewrote the red issue'
export COMMENTS='[{"id":1,"user":{"login":"github-actions[bot]"},"body":"<!-- hikyo-dev-race-cancelled run=5.1 -->\nnote"}]'
run cancelled
[ ! -s "$work/calls" ] || fail 'rerun of the same cancelled attempt commented twice'
unset COMMENTS
export ISSUES='[]'
for verdict in skipped '' bogus; do
	if (: >"$work/calls"; GH_BIN=$work/gh CALLS=$work/calls GH_REPO=o/r RUN_ID=5 RUN_ATTEMPT=1 RUN_URL=u \
		HEAD_SHA=$head VERDICT=$verdict "$script" >/dev/null 2>&1); then
		fail "verdict '$verdict' passed"
	fi
	[ ! -s "$work/calls" ] || fail "verdict '$verdict' wrote"
done

export ISSUES='[]'
run success
[ ! -s "$work/calls" ] || fail 'green run without an issue wrote'

# Dispatch failure: its own issue and title, updated in place. Only the scheduled run on
# main writes it: a dispatched run closes it, the race verdicts never touch it.
export ISSUES='[]'
run dispatch_failed
grep -F 'POST repos/o/r/issues ' "$work/calls" >/dev/null || fail 'failed dispatch opened no issue'
grep -F 'title=Dev race run could not be dispatched' "$work/calls" >/dev/null || fail 'dispatch issue lost its title'
grep -F '<!-- hikyo-dev-race-dispatch -->' "$work/calls" >/dev/null || fail 'dispatch issue lost its marker'
grep -F 'closes when a scheduled dispatch succeeds again.' "$work/calls" >/dev/null || fail 'dispatch issue lost its closing sentence'
export ISSUES="[{\"number\":21,\"user\":{\"login\":\"github-actions[bot]\"},\"body\":\"<!-- hikyo-dev-race-dispatch -->\nold\"},{\"number\":22,\"user\":{\"login\":\"github-actions[bot]\"},\"body\":\"<!-- hikyo-dev-race-red red_sha=$red -->\nold\"}]"
run dispatch_failed
grep -F 'PATCH repos/o/r/issues/21 ' "$work/calls" >/dev/null || fail 'second failed dispatch did not update the issue'
grep -F 'POST repos/o/r/issues ' "$work/calls" >/dev/null && fail 'duplicate dispatch issue opened'
grep -F 'issues/22' "$work/calls" >/dev/null && fail 'dispatch failure touched the race issue'
run dispatched
grep -F 'POST repos/o/r/issues/21/comments ' "$work/calls" >/dev/null || fail 'dispatched run left no comment on the dispatch issue'
grep -F 'https://example.test/5' "$work/calls" >/dev/null || fail 'dispatch comment lost the run link'
grep -F 'PATCH repos/o/r/issues/21  state=closed' "$work/calls" >/dev/null || fail 'dispatched run left the dispatch issue open'
grep -F 'issues/22' "$work/calls" >/dev/null && fail 'dispatched run touched the race issue'
[ "$(grep -c '^[A-Z]* repos' "$work/calls")" = 2 ] || fail 'dispatched run wrote more than the comment and the close'
for verdict in success failure cancelled; do
	run "$verdict"
	grep -F 'issues/21' "$work/calls" >/dev/null && fail "$verdict run touched the dispatch issue"
done
export ISSUES='[]'
run dispatched
[ ! -s "$work/calls" ] || fail 'dispatched run without a dispatch issue wrote'
export ISSUES="[{\"number\":22,\"user\":{\"login\":\"github-actions[bot]\"},\"body\":\"<!-- hikyo-dev-race-red red_sha=$red -->\nold\"}]"
run dispatched
[ ! -s "$work/calls" ] || fail 'dispatched run touched the race issue'

# A rerun of an older red commit after a newer green run (which closed the issue)
# opens nothing; a red run at or after the last green commit still opens the issue.
export ISSUES='[]' RUNS="{\"workflow_runs\":[{\"head_sha\":\"$green\"}]}"
COMPARE_GREEN='{"status":"behind"}' run failure
[ ! -s "$work/calls" ] || fail 'red rerun of a commit older than the last green one reopened the issue'
for fresh in identical ahead diverged; do
	COMPARE_GREEN="{\"status\":\"$fresh\"}" run failure
	grep -F 'POST repos/o/r/issues ' "$work/calls" >/dev/null || fail "red run $fresh the last green commit opened no issue"
done
: >"$work/calls"
if (RUNS='not json' run failure 2>/dev/null); then fail 'red run passed with an unreadable green run list'; fi
[ ! -s "$work/calls" ] || fail 'red run wrote after a failed green run read'
export RUNS='{"workflow_runs":[]}'

# A failed issues read is not "no issue": no write, non-zero exit.
export ISSUES='[]'
for verdict in failure success cancelled dispatch_failed dispatched; do
	: >"$work/calls"
	if (FAIL_ISSUES=1 run "$verdict" 2>/dev/null); then fail "$verdict run passed with an unreadable issue list"; fi
	[ ! -s "$work/calls" ] || fail "$verdict run wrote after a failed issues read"
done

# A failed jobs read still writes the issue, saying the list is missing, and then fails the run.
export ISSUES='[]'
: >"$work/calls"
if (FAIL_JOBS=1 run failure 2>/dev/null); then fail 'red run passed with an unreadable job list'; fi
grep -F 'POST repos/o/r/issues ' "$work/calls" >/dev/null || fail 'a failed jobs read silenced the red issue'
grep -F 'Job list unavailable (jobs API read failed)' "$work/calls" >/dev/null || fail 'issue does not say the job list is missing'

# A failed comments read on the cancelled path posts nothing.
export ISSUES="[{\"number\":31,\"user\":{\"login\":\"github-actions[bot]\"},\"body\":\"<!-- hikyo-dev-race-red red_sha=$red -->\nold\"}]"
: >"$work/calls"
if (FAIL_COMMENTS=1 run cancelled 2>/dev/null); then fail 'cancelled run passed with an unreadable comment list'; fi
[ ! -s "$work/calls" ] || fail 'cancelled run commented after a failed comments read'

printf 'dev race status fixture: red, repeat, green, stale rerun, no-verdict and dispatch failures behaved\n'
