#!/bin/sh
# Drives nightly-backmerge.sh with a stub gh that records every call. Reads must
# use the workflow token and every write the App token.
# shellcheck disable=SC2089,SC2090 # The stub reads these JSON documents from the environment.
set -eu

script=${NIGHTLY_BACKMERGE_SCRIPT:-"$(CDPATH='' cd -- "$(dirname "$0")" && pwd)/nightly-backmerge.sh"}
work=$(mktemp -d "${TMPDIR:-/tmp}/hikyo-nightly-backmerge-fixture.XXXXXX")
trap 'rm -rf "$work"' EXIT HUP INT TERM
main=$(printf 'f%.0s' $(seq 40))
dev=$(printf 'a%.0s' $(seq 40))
merged=$(printf 'd%.0s' $(seq 40))
done_sha=$(printf 'c%.0s' $(seq 40))
other=$(printf 'e%.0s' $(seq 40))
branch=backmerge/auto-20261124-fffffff
old=backmerge/auto-20261120-1234567
now=1793600000
merge='{"parents":[{},{}]}'
plain='{"parents":[{}]}'
content="{\"status\":\"diverged\",\"total_commits\":2,\"commits\":[$merge,$plain]}"
docs='https://github.com/o/r/blob/main/docs/development/branching.md#manual-back-merge'

cat >"$work/gh" <<'STUB'
#!/bin/sh
case "$1" in
api) shift ;;
pr)
	shift
	printf '%s|pr %s\n' "$GH_TOKEN" "$*" >>"$CALLS"
	[ -z "${ARM_FAIL:-}" ] || exit 1
	exit 0
	;;
*) exit 9 ;;
esac
filter=
method=GET
fields=
url=
while [ "$#" -gt 0 ]; do
	case "$1" in
	--paginate) ;;
	--jq) filter=$2; shift ;;
	-X) method=$2; shift ;;
	-f)
		case "$2" in
		body=*) printf '%s' "${2#body=}" >"$BODY"; fields="$fields body=..." ;;
		*) fields="$fields $2" ;;
		esac
		shift
		;;
	*) url=$1 ;;
	esac
	shift
done
fail_with() {
	printf 'gh: %s\n' "$1" >&2
	exit 1
}
if [ "$method" != GET ]; then
	printf '%s|%s %s%s\n' "$GH_TOKEN" "$method" "$url" "$fields" >>"$CALLS"
	case "$method $url" in
	'POST repos/o/r/pulls') printf '{"number":88}' | jq -r "$filter" ;;
	'POST repos/o/r/git/refs') printf '%s' "$DEV_REF" >"$BRANCH_FILE" ;;
	'POST repos/o/r/merges')
		case "$MERGE" in
		409) fail_with 'Merge conflict (HTTP 409)' ;;
		# The first $MISSING_BASE attempts see a ref that has not propagated yet.
		missing)
			count=$(($(cat "$MISSING_FILE") + 1))
			printf '%s' "$count" >"$MISSING_FILE"
			if [ "$count" -le "$MISSING_BASE" ]; then fail_with 'Base does not exist (HTTP 404)'; fi
			printf '%s' "$MERGED" >"$BRANCH_FILE"
			;;
		500) fail_with 'Server Error (HTTP 500)' ;;
		201) printf '%s' "$MERGED" >"$BRANCH_FILE" ;;
		# An existing branch already holds main; a fresh one at dev stays there.
		204) ;;
		esac
		;;
	'DELETE '*)
		[ -z "${DELETE_REFUSED:-}" ] || fail_with 'Repository rule violations found (HTTP 422)'
		if [ -n "${DELETE_MISSING:-}" ]; then
			printf '404' >"$BRANCH_FILE"
			fail_with 'Reference does not exist (HTTP 422)'
		fi
		# The fixture has one branch to remember: a delete forgets it, unless it names
		# another branch.
		[ "$url" = "repos/o/r/git/refs/heads/${OTHER_BRANCH:-}" ] || printf '404' >"$BRANCH_FILE"
		;;
	esac
	exit 0
fi
printf '%s|GET %s\n' "$GH_TOKEN" "$url" >>"$READS"
case "$url" in *"${GET_FAIL:-no-such-url}"*) fail_with 'Server Error (HTTP 500)' ;; esac
case "$url" in
repos/o/r/git/ref/heads/dev)
	[ "$DEV_REF" != 404 ] || fail_with 'Not Found (HTTP 404)'
	json="{\"object\":{\"sha\":\"$DEV_REF\"}}"
	;;
repos/o/r/git/ref/heads/main) json="{\"object\":{\"sha\":\"$MAIN\"}}" ;;
repos/o/r/git/ref/heads/backmerge/auto-*)
	sha=$(cat "$BRANCH_FILE")
	[ "$sha" != 404 ] || fail_with 'Not Found (HTTP 404)'
	json="{\"object\":{\"sha\":\"$sha\"}}"
	;;
repos/o/r/git/matching-refs/heads/backmerge/auto-) json=$REFS ;;
repos/o/r/git/commits/*) json="{\"parents\":$PARENTS}" ;;
repos/o/r/compare/dev...$MAIN) json=$COMPARE ;;
repos/o/r/compare/dev...$DONE) json='{"status":"behind"}' ;;
repos/o/r/compare/dev...*) json='{"status":"ahead"}' ;;
repos/o/r/pulls\?state=closed\&base=dev\&sort=created\&direction=desc\&per_page=100) json=$CLOSED ;;
# Any other closed listing (e.g. the 20 most recently updated) misses the predecessor.
repos/o/r/pulls\?state=closed*) json=${CLOSED_PAGES:-[]} ;;
repos/o/r/issues/*/comments*) json=$COMMENTS ;;
repos/o/r/pulls\?*) json=$PULLS ;;
repos/o/r/pulls/*) json=$PULL ;;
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
	printf 'nightly backmerge fixture failed: %s\n' "$1" >&2
	exit 1
}
# Defaults describe an ordinary back-merge; each case overrides what it tests.
reset() {
	DEV_REF=$dev COMPARE=$content PULLS='[]' PULL='{}' REFS='[]' CLOSED='[]' COMMENTS='[]' MERGE=201 DELETE_MISSING='' DATE=20261124
	MAIN=$main DONE=$done_sha MERGED=$merged RUN_SHA=$main ARM_FAIL='' MISSING_BASE=0
	# An open back-merge's head: one merge of dev's tip and main's.
	PARENTS="[{\"sha\":\"$dev\"},{\"sha\":\"$main\"}]"
	printf '0' >"$work/missing"
	export RUN_SHA ARM_FAIL MISSING_BASE
	printf '404' >"$work/branch"
	OTHER_BRANCH='' DELETE_REFUSED='' GET_FAIL='' CLOSED_PAGES='[]'
	export GET_FAIL CLOSED_PAGES
	export CLOSED COMMENTS DEV_REF COMPARE PULLS PULL REFS MERGE DELETE_MISSING MAIN DONE MERGED PARENTS OTHER_BRANCH DELETE_REFUSED
}
run() {
	for log in calls reads; do : >"$work/$log"; done
	status=0
	GH_BIN=$work/gh CALLS=$work/calls READS=$work/reads BODY=$work/body BRANCH_FILE=$work/branch \
		GH_REPO=o/r GITHUB_SHA=$RUN_SHA GH_TOKEN=read-token APP_TOKEN=app-token \
		BACKMERGE_NOW=$now BACKMERGE_DATE=$DATE BACKMERGE_RETRY_DELAY=0 MISSING_FILE=$work/missing GITHUB_STEP_SUMMARY=$work/summary \
		"$script" >"$work/out" 2>"$work/err" || status=$?
	if grep -v '^read-token|' "$work/reads" >/dev/null; then fail 'a read used the App token'; fi
	if grep -v '^app-token|' "$work/calls" >/dev/null; then fail 'a write used the workflow token'; fi
}
expect_ok() {
	run
	[ "$status" -eq 0 ] || fail "$1 exited $status: $(cat "$work/err")"
}
expect_calls() {
	if [ -n "$2" ]; then printf '%s\n' "$2"; fi >"$work/want"
	cmp -s "$work/want" "$work/calls" || fail "$1 made the wrong writes:
$(cat "$work/calls")"
}
# Fails the run: $2 are the writes made before it stopped, $3 must be on stderr.
expect_stuck() {
	run
	[ "$status" -ne 0 ] || fail "$1 was accepted"
	expect_calls "$1" "$2"
	grep -F -- "$3" "$work/err" >/dev/null || fail "$1 did not say '$3': $(cat "$work/err")"
}
expect_refused() { expect_stuck "$1" '' "$2"; }
# Arguments: number, head ref, repository, author id (the release App by default), base.
pulls() { printf '[{"number":%s,"user":{"id":%s},"base":{"ref":"%s"},"head":{"ref":"%s","sha":"%s","repo":{"full_name":"%s"}}}]' "$1" "${4:-320493937}" "${5:-dev}" "$2" "$other" "${3:-O/R}"; }
# Arguments: mergeable, mergeable_state, auto_merge, age in seconds, marker age in seconds (optional).
detail() {
	body=Merges
	[ -z "${5:-}" ] || body="Merges\\n\\nDev first lacked main at: $((now - $5))"
	created=$(date -u -r $((now - ${4:-60})) +%Y-%m-%dT%H:%M:%SZ 2>/dev/null || date -u -d "@$((now - ${4:-60}))" +%Y-%m-%dT%H:%M:%SZ)
	printf '{"mergeable":%s,"mergeable_state":"%s","auto_merge":%s,"created_at":"%s","body":"%s","head":{"sha":"%s"}}' "$1" "$2" "$3" "$created" "$body" "$other"
}

create_ref="app-token|POST repos/o/r/git/refs ref=refs/heads/$branch sha=$dev"
merge_call="app-token|POST repos/o/r/merges base=$branch head=$main commit_message=Merge main fffffff into dev"
open_call="app-token|POST repos/o/r/pulls title=chore(release): back-merge main into dev head=$branch base=dev body=..."
retire="app-token|POST repos/o/r/issues/70/comments body=...
app-token|PATCH repos/o/r/pulls/70 state=closed
app-token|DELETE repos/o/r/git/refs/heads/$old"
# A head merging main into an older back-merge (#1998), or an older dev or main.
stacked="[{\"sha\":\"$other\"},{\"sha\":\"$main\"}]"
arm_new="app-token|pr merge 88 --repo o/r --auto --merge --match-head-commit $merged"
fresh="$create_ref
$merge_call
$open_call
$arm_new"

reset
expect_ok 'new back-merge'
expect_calls 'new back-merge' "$fresh"
grep -F "$docs" "$work/body" >/dev/null || fail 'PR body lacks the manual route'
grep -F 'never main' "$work/body" >/dev/null || fail 'PR body lacks the head rule'

# A branch left over without an open pull request is deleted, then recreated.
reset
REFS="[{\"ref\":\"refs/heads/$branch\",\"object\":{\"sha\":\"$other\"}}]"
printf '%s' "$other" >"$work/branch"
expect_ok 'orphan of the same name'
expect_calls 'orphan of the same name' "app-token|DELETE repos/o/r/git/refs/heads/$branch
$create_ref
$merge_call
$open_call
$arm_new"

# A branch that cleanup did not remove is unexpected: stop before touching it.
reset
printf '%s' "$other" >"$work/branch"
expect_refused 'an existing branch' "$branch already exists at $other"

# A just-created ref can briefly read as missing: the merge is retried.
reset
MERGE=missing MISSING_BASE=2
expect_ok 'a ref that propagates late'
expect_calls 'a ref that propagates late' "$create_ref
$merge_call
$merge_call
$merge_call
$open_call
$arm_new"
# It is not retried forever.
reset
MERGE=missing MISSING_BASE=9
expect_stuck 'a ref that never appears' "$create_ref
$merge_call
$merge_call
$merge_call
$merge_call
$merge_call" 'Base does not exist'

# 204 on a fresh branch leaves it at dev: there is nothing to propose.
reset
MERGE=204
expect_stuck 'merge 204 on a fresh branch' "$create_ref
$merge_call" 'left it at dev'

# An open back-merge of dev's tip and main's tip is current: nothing to write.
reset
PULLS=$(pulls 70 "$old")
printf '%s' "$merged" >"$work/branch"
PULL=$(detail true clean '{"x":1}')
expect_ok 'a current open back-merge'
expect_calls 'a current open back-merge' ''

# A re-run keeps its old GITHUB_SHA; main's live tip is what counts.
reset
RUN_SHA=$done_sha
expect_ok 'a re-run of an older main commit'
expect_calls 'a re-run of an older main commit' "$fresh"

# A pattern branch heading a pull request into another base is in use: keep it.
reset
COMPARE='{"status":"identical","total_commits":0,"commits":[]}'
PULLS=$(pulls 75 "$old" O/R 320493937 main)
REFS="[{\"ref\":\"refs/heads/$old\",\"object\":{\"sha\":\"$other\"}}]"
expect_ok 'a branch used by a pull request into main'
expect_calls 'a branch used by a pull request into main' ''

# A failed re-arm still reports an overdue back-merge's recovery route.
reset
PULLS=$(pulls 70 "$old")
printf '%s' "$merged" >"$work/branch"
PULL=$(detail true blocked null 30000)
ARM_FAIL=1
expect_stuck 'a failed re-arm of an overdue back-merge' "app-token|pr merge 70 --repo o/r --auto --merge --match-head-commit $merged" 'branching.md#manual-back-merge'
# A younger one reports the re-arm failure itself.
PULL=$(detail true blocked null)
expect_stuck 'a failed re-arm' "app-token|pr merge 70 --repo o/r --auto --merge --match-head-commit $merged" 'could not be queued again'

reset
MERGE=409
expect_stuck 'a conflict on a new branch' "$create_ref
$merge_call" "https://github.com/o/r/tree/$branch"
grep -F "$docs" "$work/err" >/dev/null || fail 'conflict lacks the manual route'
MERGE=500
printf '404' >"$work/branch"
expect_stuck 'a failing merge' "$create_ref
$merge_call" 'Server Error (HTTP 500)'

reset
COMPARE='{"status":"surprise","total_commits":1,"commits":[]}'
expect_refused 'an unknown compare status' 'unexpected compare status'
DEV_REF=404
expect_ok 'missing dev'
expect_calls 'missing dev' ''
grep -F 'dev does not exist' "$work/out" >/dev/null || fail 'missing dev not reported'

for s in identical behind; do
	reset
	COMPARE="{\"status\":\"$s\",\"total_commits\":0,\"commits\":[]}"
	expect_ok "$s"
	expect_calls "$s" ''
done

# Dev took main another way: an open automatic back-merge is closed, not left behind.
reset
COMPARE='{"status":"identical","total_commits":0,"commits":[]}'
PULLS=$(pulls 70 "$old")
expect_ok 'a redundant back-merge'
expect_calls 'a redundant back-merge' "app-token|POST repos/o/r/issues/70/comments body=...
app-token|PATCH repos/o/r/pulls/70 state=closed"

reset
COMPARE="{\"status\":\"ahead\",\"total_commits\":2,\"commits\":[$merge,$merge]}"
expect_ok 'merges only'
expect_calls 'merges only' ''
# A truncated list may hide a real commit.
COMPARE="{\"status\":\"ahead\",\"total_commits\":300,\"commits\":[$merge,$merge]}"
printf '404' >"$work/branch"
expect_ok 'truncated merges'
expect_calls 'truncated merges' "$fresh"

# Any other open head is closed and rebuilt from dev's tip, never merged into again:
# the dev gate needs its first parent on dev.
for parents in "$stacked" "[{\"sha\":\"$other\"},{\"sha\":\"$done_sha\"}]" "[{\"sha\":\"$dev\"}]" \
	"[{\"sha\":\"$main\"},{\"sha\":\"$dev\"}]" "[{\"sha\":\"$dev\"},{\"sha\":\"$main\"},{\"sha\":\"$other\"}]"; do
	reset
	PULLS=$(pulls 70 "$old")
	printf '%s' "$merged" >"$work/branch"
	PULL=$(detail true clean '{"x":1}')
	PARENTS=$parents
	expect_ok "a stale back-merge $parents"
	expect_calls "a stale back-merge $parents" "$retire
$fresh"
done
# A stale branch already gone still lets the rebuild proceed.
reset
PULLS=$(pulls 70 "$old")
printf '%s' "$merged" >"$work/branch"
PULL=$(detail true clean '{"x":1}')
PARENTS=$stacked
DELETE_MISSING=1
expect_ok 'a stale back-merge whose branch vanished'
expect_calls 'a stale back-merge whose branch vanished' "$retire
$fresh"
# Any other delete failure stops before a rebuild.
reset
PULLS=$(pulls 70 "$old")
printf '%s' "$merged" >"$work/branch"
PULL=$(detail true clean '{"x":1}')
PARENTS=$stacked
DELETE_REFUSED=1
expect_stuck 'a refused delete of a stale branch' "$retire" 'Repository rule violations'
# An overdue stale back-merge is rebuilt, and the run still reports it stuck.
reset
PULLS=$(pulls 70 "$old")
printf '%s' "$merged" >"$work/branch"
PULL=$(detail true blocked '{"x":1}' 21601)
PARENTS=$stacked
expect_stuck 'an overdue stale back-merge' "$retire
$fresh" 'replaces back-merge #70, which had not landed after more than 6 hours'
grep -F 'https://github.com/o/r/pull/88' "$work/err" >/dev/null || fail 'overdue rebuild does not name the new pull request'
# One within the limit is rebuilt quietly.
PULL=$(detail true blocked '{"x":1}' 21600)
printf '%s' "$merged" >"$work/branch"
expect_ok 'a stale back-merge at the age limit'
# A rebuild chain never restarts the clock: this one was built an hour ago but carries
# the time dev first lacked main, seven hours back.
PULL=$(detail true blocked '{"x":1}' 3600 25200)
printf '%s' "$merged" >"$work/branch"
expect_stuck 'a rebuild chain' "$retire
$fresh" 'replaces back-merge #70, which had not landed after more than 6 hours'
grep -F "Dev first lacked main at: $((now - 25200))" "$work/body" >/dev/null || fail 'rebuilt PR body does not carry the first time forward'
# A body edited in the web UI is stored with CRLF line endings; the marker still counts.
PULL=$(detail true blocked '{"x":1}' 3600 25200 | sed 's/\\n/\\r\\n/g; s/","head"/\\r\\n","head"/')
printf '%s' "$merged" >"$work/branch"
expect_stuck 'a rebuild chain with CRLF lines' "$retire
$fresh" 'replaces back-merge #70, which had not landed after more than 6 hours'
# A marker with a leading zero (octal in shell arithmetic) is ignored.
PULL=$(detail true blocked '{"x":1}' 3600 25200 | sed 's/at: /at: 0/')
printf '%s' "$merged" >"$work/branch"
expect_ok 'a rebuild chain whose marker has a leading zero'
# A fresh back-merge marks its own start.
reset
expect_ok 'new back-merge'
grep -F "Dev first lacked main at: $now" "$work/body" >/dev/null || fail 'new PR body lacks the start marker'
# A rebuild whose replacement failed to open left no open back-merge; the next run
# recovers the carried age from the pull request the rebuild closed.
rebuilt='[{"user":{"id":320493937},"body":"Dev or main moved since this back-merge was built, so nightly-backmerge closes it and opens a fresh one from dev'"'"'s tip."}]'
reset
CLOSED=$(pulls 70 "$old")
COMMENTS=$rebuilt
PULL=$(detail true blocked '{"x":1}' 3600 25200)
expect_stuck 'a retried rebuild' "$fresh" 'replaces back-merge #70, which had not landed after more than 6 hours'
grep -F "Dev first lacked main at: $((now - 25200))" "$work/body" >/dev/null || fail 'retried rebuild lost the carried age'
# Dev already holding the predecessor's main tip (a manual back-merge) closes its gap:
# the age is not carried, from either an open or a closed predecessor.
reset
CLOSED=$(pulls 70 "$old")
COMMENTS=$rebuilt
PULL=$(detail true blocked '{"x":1}' 3600 25200)
PARENTS="[{\"sha\":\"$dev\"},{\"sha\":\"$done_sha\"}]"
expect_ok 'a retried rebuild whose main tip dev already holds'
grep -F "Dev first lacked main at: $now" "$work/body" >/dev/null || fail 'closed predecessor carried a closed gap'
reset
PULLS=$(pulls 70 "$old")
printf '%s' "$merged" >"$work/branch"
PULL=$(detail true blocked '{"x":1}' 25200)
PARENTS="[{\"sha\":\"$dev\"},{\"sha\":\"$done_sha\"}]"
expect_ok 'a stale open back-merge whose main tip dev already holds'
grep -F "Dev first lacked main at: $now" "$work/body" >/dev/null || fail 'open predecessor carried a closed gap'
# A failed history read stops the run instead of restarting the age clock.
for url in 'state=closed' '/comments'; do
	reset
	CLOSED=$(pulls 70 "$old")
	COMMENTS=$rebuilt
	GET_FAIL=$url
	expect_stuck "a failed $url read" '' 'HTTP 500'
done
# A history with no automatic back-merge in its newest 1000 starts the age now.
reset
CLOSED=$(jq -cn '[range(100) | {number: (. + 1000), user: {id: 1}, base: {ref: "dev"}, head: {ref: "feature", repo: {full_name: "o/r"}}}]')
CLOSED_PAGES=$CLOSED
expect_ok 'a fresh back-merge after 1000 unrelated closed pull requests'
grep -F "Dev first lacked main at: $now" "$work/body" >/dev/null || fail 'a deep history did not start the age now'
grep -F 'no automatic back-merge within the last 1000' "$work/out" >/dev/null || fail 'a deep history was not reported'
for case in 'COMMENTS=[]' "CLOSED=$(pulls 70 "$old" | sed 's/"number"/"merged_at":"x","number"/')"; do
	reset
	CLOSED=$(pulls 70 "$old")
	COMMENTS=$rebuilt
	PULL=$(detail true blocked '{"x":1}' 3600 25200)
	export "${case?}"
	expect_ok 'a fresh back-merge after an unrelated closed one'
	grep -F "Dev first lacked main at: $now" "$work/body" >/dev/null || fail "$case restarted from a stale age"
done
# The current head of such a chain is reported too.
reset
PULLS=$(pulls 70 "$old")
printf '%s' "$merged" >"$work/branch"
PULL=$(detail true blocked '{"x":1}' 3600 25200)
expect_stuck 'a current back-merge of a rebuild chain' '' 'more than 6 hours'
# The rebuild can take the stale branch's own name: it is deleted first.
reset
PULLS=$(pulls 70 "$branch")
printf '%s' "$merged" >"$work/branch"
PULL=$(detail true clean '{"x":1}')
PARENTS=$stacked
expect_ok 'a stale back-merge under the same name'
expect_calls 'a stale back-merge under the same name' "app-token|POST repos/o/r/issues/70/comments body=...
app-token|PATCH repos/o/r/pulls/70 state=closed
app-token|DELETE repos/o/r/git/refs/heads/$branch
$fresh"
# A conflicting rebuild is stuck on its new branch.
reset
PULLS=$(pulls 70 "$old")
printf '%s' "$merged" >"$work/branch"
PULL=$(detail true clean '{"x":1}')
PARENTS=$stacked
MERGE=409
expect_stuck 'a conflicting rebuild' "$retire
$create_ref
$merge_call" "https://github.com/o/r/tree/$branch"

reset
PULLS=$(pulls 70 "$old")
printf '%s' "$merged" >"$work/branch"
PULL=$(detail true blocked null)
expect_ok 'disarmed back-merge'
expect_calls 'disarmed back-merge' "app-token|pr merge 70 --repo o/r --auto --merge --match-head-commit $merged"

# GitHub has not computed mergeability yet: unknown, not stuck.
PULL=$(detail null unknown '{"x":1}')
expect_ok 'unknown mergeability'
expect_calls 'unknown mergeability' ''


reset
PULLS=$(pulls 70 "$old")
printf '%s' "$merged" >"$work/branch"
PULL=$(detail false dirty '{"x":1}')
expect_stuck 'a dirty back-merge' '' 'https://github.com/o/r/pull/70'
PULL=$(detail true dirty null)
expect_stuck 'a dirty state' '' 'conflicts with dev'

# The re-arm comes before the age check.
reset
PULLS=$(pulls 70 "$old")
printf '%s' "$merged" >"$work/branch"
PULL=$(detail true blocked null 21601)
expect_stuck 'an old disarmed back-merge' "app-token|pr merge 70 --repo o/r --auto --merge --match-head-commit $merged" 'more than 6 hours'
PULL=$(detail true blocked '{"x":1}' 21601)
expect_stuck 'an old armed back-merge' '' 'more than 6 hours'
PULL=$(detail true blocked '{"x":1}' 21600)
expect_ok 'a back-merge at the age limit'

# Cleanup: every exact-pattern auto branch that no open pull request uses.
del_old="app-token|DELETE repos/o/r/git/refs/heads/$old"
del_nov="app-token|DELETE repos/o/r/git/refs/heads/backmerge/auto-20261101-abcdef0"
refs="[{\"ref\":\"refs/heads/$old\",\"object\":{\"sha\":\"$done_sha\"}},{\"ref\":\"refs/heads/backmerge/auto-20261101-abcdef0\",\"object\":{\"sha\":\"$other\"}},{\"ref\":\"refs/heads/backmerge/auto-notes\",\"object\":{\"sha\":\"$done_sha\"}}]"
reset
REFS=$refs
expect_ok 'cleanup with a new back-merge'
expect_calls 'cleanup with a new back-merge' "$del_old
$del_nov
$fresh"
reset
REFS=$refs
DELETE_MISSING=1
expect_ok 'cleanup of a vanished branch'
reset
REFS=$refs
COMPARE='{"status":"identical","total_commits":0,"commits":[]}'
expect_ok 'cleanup after the back-merge landed'
expect_calls 'cleanup after the back-merge landed' "$del_old
$del_nov"
# The open pull request's own branch is kept.
reset
REFS=$refs
PULLS=$(pulls 70 "$old")
printf '%s' "$merged" >"$work/branch"
PULL=$(detail true clean '{"x":1}')
OTHER_BRANCH=backmerge/auto-20261101-abcdef0
expect_ok 'cleanup keeps the open branch'
expect_calls 'cleanup keeps the open branch' "$del_nov"
# A pattern-matching branch from anyone else is ignored, and its branch kept.
reset
REFS=$refs
PULLS=$(pulls 93 "$old" o/r 5)
expect_ok 'a pull request from another author'
expect_calls 'a pull request from another author' "$del_nov
$fresh"
grep -F "$old" "$work/out" >/dev/null && fail 'the foreign branch was touched'

# A human back-merge, or an unrelated pull request into dev.
reset
PULLS=$(pulls 90 backmerge/main-into-dev-20261124)
expect_ok 'human back-merge'
expect_calls 'human back-merge' ''
PULLS=$(pulls 91 feature/x)
printf '404' >"$work/branch"
expect_ok 'unrelated pull request'
expect_calls 'unrelated pull request' "$fresh"
# A fork's branch of the same name is not ours.
PULLS=$(pulls 92 "$old" someone/r)
printf '404' >"$work/branch"
expect_ok 'fork branch'
expect_calls 'fork branch' "$fresh"

# Invalid API values stop the run.
reset
DEV_REF=nothex
expect_refused 'an invalid dev commit' 'invalid dev commit'
reset
DATE=2026-11-24
expect_refused 'an invalid date' 'invalid date'
reset
PULLS='[{"number":"x","user":{"id":320493937},"base":{"ref":"dev"},"head":{"ref":"backmerge/auto-20261120-1234567","sha":"","repo":{"full_name":"o/r"}}}]'
expect_refused 'an invalid number' 'invalid pull request number'
reset
PULLS=$(pulls 70 "$old")
printf '%s' "$merged" >"$work/branch"
PULL=$(detail true '##[error]x' null)
expect_stuck 'an invalid merge state' '' 'invalid merge state'
PULL='{"mergeable":true,"mergeable_state":"clean","auto_merge":null,"created_at":"yesterday","head":{"sha":"'$merged'"}}'
expect_stuck 'an invalid timestamp' '' 'invalid creation time'
printf 'nothex' >"$work/branch"
expect_stuck 'an invalid head commit' '' 'invalid head commit'
reset
PULLS="[{\"number\":70,\"user\":{\"id\":320493937},\"base\":{\"ref\":\"dev\"},\"head\":{\"ref\":\"$old\",\"sha\":\"$other\",\"repo\":{\"full_name\":\"o/r\"}}},{\"number\":71,\"user\":{\"id\":320493937},\"base\":{\"ref\":\"dev\"},\"head\":{\"ref\":\"backmerge/auto-20261121-7654321\",\"sha\":\"$other\",\"repo\":{\"full_name\":\"o/r\"}}}]"
expect_refused 'two automatic back-merges' 'are both automatic back-merges'

printf 'nightly backmerge fixture passed\n'
