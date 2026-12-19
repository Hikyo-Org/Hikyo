#!/bin/sh
# Drives vouch-sync.sh against a stub gh that serves fixture files, keeps the
# branch, pull request and blob state it is asked to write, and records every call
# with the token it used. Reads must use the workflow token and writes the App token.
set -eu

script="$(CDPATH='' cd -- "$(dirname "$0")" && pwd)/vouch-sync.sh"
work=$(mktemp -d "${TMPDIR:-/tmp}/hikyo-vouch-sync-fixture.XXXXXX")
trap 'rm -rf "$work"' EXIT HUP INT TERM
tab=$(printf '\t')
main=$(printf 'f%.0s' $(seq 40))
tree0=$(printf '1%.0s' $(seq 40))

mkdir "$work/bin"
cat >"$work/bin/gh" <<'STUB'
#!/bin/sh
# Serves $FX. State written by the script lives in $FX/branch, $FX/open, $FX/blob.
set -eu
if [ "$1" = workflow ]; then
	printf '%s|workflow %s\n' "$GH_TOKEN" "$*" >>"$FX/calls"
	case "$*" in *"${STUB_FAIL_WORKFLOW:-//none//}"*) exit 1 ;; esac
	exit 0
fi
[ "$1" = api ] || exit 9
shift
filter=. method=GET url= input=false
while [ $# -gt 0 ]; do
	case $1 in
	--paginate) ;;
	--jq) filter=$2; shift ;;
	--input) input=true; shift ;;
	-X) method=$2; shift ;;
	-f | -F) printf '%s\n' "$2" >>"$FX/fields"; shift ;;
	*) url=$1 ;;
	esac
	shift
done
body=
if [ "$input" = true ]; then body=$(cat); fi
fail() { printf 'gh: %s\n' "$1" >&2; exit 1; }
hash() { printf '%s' "$1" | git hash-object --stdin; }
reply() { printf '%s' "$1" | jq -r "$filter"; }
printf '%s|%s %s\n' "$GH_TOKEN" "$method" "$url" >>"$FX/calls"
repo=repos/o/r
if [ "$method" = GET ]; then
	[ "$GH_TOKEN" = read ] || fail "read with $GH_TOKEN"
	case $url in
	$repo/git/ref/heads/main) reply "{\"object\":{\"sha\":\"$MAIN\"}}" ;;
	$repo/git/ref/heads/automation/vouched)
		[ -f "$FX/branch" ] || fail 'Not Found (HTTP 404)'
		reply "{\"object\":{\"sha\":\"$(cat "$FX/branch")\"}}"
		;;
	$repo/git/commits/$MAIN) reply "{\"tree\":{\"sha\":\"$TREE0\"}}" ;;
	$repo/git/commits/*)
		IFS="$TAB" read -r tree parent <"$FX/commit-${url##*/}"
		jq -n --arg t "$tree" --arg p "$parent" '{tree: {sha: $t}, parents: [$p | split(",")[] | {sha: .}]}' | jq -r "$filter"
		;;
	"$repo/issues?state=all&labels=vouched&"*)
		while read -r n; do
			[ -n "$n" ] || continue
			cut -f4 "$FX/pr-$n" | jq -R --arg n "$n" '{number: ($n | tonumber), pull_request: {}, user: {login: .}}'
		done <"$FX/numbers" | jq -s . | jq -r "$filter"
		;;
	$repo/pulls/*)
		if [ -f "$FX/open" ] && [ "${url##*/}" = "$(cat "$FX/open")" ]; then
			jq -n --rawfile t "$FX/title" --rawfile b "$FX/body" '{title: ($t | rtrimstr("\n")), body: $b}' | jq -r "$filter"
			exit 0
		fi
		jq -Rn --arg n "${url##*/}" 'input | split("\t") | {number: ($n | tonumber), state: .[0], base: {ref: .[1]}, head: {repo: (if .[2] == "-" then null else {full_name: .[2]} end)}, user: {login: .[3], id: (.[4] | tonumber), type: .[5]}}' <"$FX/pr-${url##*/}" | jq -r "$filter"
		;;
	$repo/issues/*/events*)
		n=${url#"$repo"/issues/}
		n=${n%%/*}
		page=${url##*page=}
		if [ -f "$FX/events-$n" ]; then
			sed -n "$(((page - 1) * 100 + 1)),$((page * 100))p" "$FX/events-$n" | jq -Rn '[inputs | split("\t") | {event: .[0], label: {name: "vouched"}, actor: (if .[1] == "-" then null else {login: .[1], id: (.[2] | tonumber)} end), created_at: .[3]}]' | jq -r "$filter"
		else
			reply '[]'
		fi
		;;
	$repo/collaborators/*/permission)
		login=${url#"$repo"/collaborators/}
		login=${login%/permission}
		[ -f "$FX/perm-$login" ] || fail 'Not Found (HTTP 404)'
		IFS="$TAB" read -r perm id <"$FX/perm-$login"
		reply "{\"permission\":\"$perm\",\"user\":{\"id\":$id}}"
		;;
	"$repo/contents/.github/VOUCHED.td?ref=automation/vouched")
		[ -f "$FX/branch" ] || fail 'Not Found (HTTP 404)'
		reply "{\"content\":\"$(base64 <"$FX/commit-blob-$(cat "$FX/branch")" | tr -d '\n')\"}"
		;;
	"$repo/contents/.github/VOUCHED.td?ref=$MAIN")
		reply "{\"content\":\"$(base64 <"$FX/vouched.td" | tr -d '\n')\"}"
		;;
	"$repo/pulls?state=open&base=main&head=o:automation/vouched&"*)
		if [ -f "$FX/open" ]; then
			reply "[{\"number\":$(cat "$FX/open"),\"head\":{\"ref\":\"automation/vouched\",\"repo\":{\"full_name\":\"o/r\"}}}]"
		else
			reply '[]'
		fi
		;;
	users/app%5Bbot%5D) reply '{"id":777}' ;;
	*) fail "unexpected read $url" ;;
	esac
	exit 0
fi
[ "$GH_TOKEN" = write ] || fail "write with $GH_TOKEN"
case "$method $url" in
"POST $repo/git/blobs")
	printf '%s' "$body" | jq -j .content >"$FX/blob"
	reply "{\"sha\":\"$(hash "$(cat "$FX/blob")")\"}"
	;;
"POST $repo/git/trees")
	blob=$(printf '%s' "$body" | jq -r '.tree[0].sha')
	reply "{\"sha\":\"$(hash "tree $blob")\"}"
	;;
"POST $repo/git/commits")
	count=$(($(cat "$FX/commit-count" 2>/dev/null || echo 0) + 1))
	printf '%s' "$count" >"$FX/commit-count"
	tree=$(printf '%s' "$body" | jq -r .tree)
	parent=$(printf '%s' "$body" | jq -r '.parents[0]')
	printf '%s' "$body" | jq -r .message >"$FX/message"
	sha=$(hash "commit $count")
	printf '%s\t%s\n' "$tree" "$parent" >"$FX/commit-$sha"
	cp "$FX/blob" "$FX/commit-blob-$sha"
	reply "{\"sha\":\"$sha\",\"author\":{\"name\":\"app[bot]\",\"email\":\"${STUB_EMAIL:-777+app[bot]@users.noreply.github.com}\"},\"verification\":{\"verified\":${STUB_VERIFIED:-true}}}"
	;;
"POST $repo/git/refs")
	[ "$(sed -n 's/^ref=//p' "$FX/fields" | tail -n 1)" = refs/heads/automation/vouched ] || fail 'ref create for an unexpected branch'
	sed -n 's/^sha=//p' "$FX/fields" | tail -n 1 >"$FX/branch"
	;;
"PATCH $repo/git/refs/heads/automation/vouched") sed -n 's/^sha=//p' "$FX/fields" | tail -n 1 >"$FX/branch" ;;
"DELETE $repo/git/refs/heads/automation/vouched") rm -f "$FX/branch" ;;
"POST $repo/pulls")
	[ "$(printf '%s' "$body" | jq -r '.head + " " + .base')" = 'automation/vouched main' ] || fail 'pull request create with an unexpected head or base'
	[ -f "$FX/branch" ] || fail 'pull request create before its head branch exists'
	printf '%s' "$body" | jq -r .title >"$FX/title"
	printf '%s' "$body" | jq -r .body >"$FX/body"
	printf '88' >"$FX/open"
	reply '{"number":88}'
	;;
"PATCH $repo/pulls/"*)
	if [ "$input" = true ]; then
		printf '%s' "$body" | jq -r .title >"$FX/title"
		printf '%s' "$body" | jq -r .body >"$FX/body"
	else
		rm -f "$FX/open"
	fi
	;;
"POST $repo/issues/"*/comments) ;;
*) fail "unexpected write $method $url" ;;
esac
STUB
chmod +x "$work/bin/gh"

fail() {
	printf 'vouch-sync fixture failed: %s\n' "$1" >&2
	exit 1
}
# Case helpers. Each case starts from main's file and no PRs.
case_start() {
	name=$1
	FX="$work/$name"
	mkdir "$FX"
	: >"$FX/numbers"
	: >"$FX/calls"
	: >"$FX/fields"
	printf '# Trust list.\n# Keep entries sorted alphabetically.\ngithub:valentinhl\n' >"$FX/vouched.td"
	printf 'write\t901\n' >"$FX/perm-maint"
	printf 'read\t902\n' >"$FX/perm-triager"
	printf 'write\t903\n' >"$FX/perm-writer"
}
# labeled <pr> <author> <id> [labeler] [labeler-id] [state] [base] [head-repo]
labeled() {
	printf '%s\n' "$1" >>"$FX/numbers"
	printf '%s\t%s\t%s\t%s\t%s\t%s\n' "${6:-open}" "${7:-main}" "${8:-fork/r}" "$2" "$3" User >"$FX/pr-$1"
	printf 'labeled\t%s\t%s\t%s\n' "${4:-maint}" "${5:-901}" "${LABELED_AT:-2026-12-16T11:55:00Z}" >"$FX/events-$1"
	case $2 in */*) return 0 ;; esac
	[ -f "$FX/perm-$2" ] || printf 'read\t%s\n' "$3" >"$FX/perm-$2"
}
run_sync() {
	(
		cd "$work"
		env PATH="$work/bin:$PATH" GH_BIN="$work/bin/gh" FX="$FX" MAIN="$main" TREE0="$tree0" TAB="$tab" GH_REPO=o/r APP_SLUG=app \
			GITHUB_OUTPUT="$FX/output" VOUCH_NOW=1797422400 \
			GH_TOKEN=read APP_TOKEN=write sh "$script"
	) >"$FX/out" 2>"$FX/err"
}
# plan runs read-only: no App token, so any write call fails in the stub.
run_plan() {
	: >"$FX/output"
	seen=$(wc -l <"$FX/calls")
	(
		cd "$work"
		env PATH="$work/bin:$PATH" GH_BIN="$work/bin/gh" FX="$FX" MAIN="${PLAN_MAIN:-$main}" TREE0="$tree0" TAB="$tab" GH_REPO=o/r \
			GITHUB_OUTPUT="$FX/output" VOUCH_NOW=1797422400 GH_TOKEN=read sh "$script" plan
	) >"$FX/out" 2>"$FX/err" || { cat "$FX/err" >&2; fail "$name: plan failed"; }
	if tail -n +"$((seen + 1))" "$FX/calls" | grep -v '^read|GET ' | grep -q .; then fail "$name: plan made a non-read call"; fi
}
expect_changed() { grep -qx "changed=$1" "$FX/output" || { cat "$FX/output" >&2; fail "$name: expected changed=$1"; }; }
expect_ok() { run_sync || { cat "$FX/err" >&2; fail "$name: sync failed"; }; }
count() { grep -c -- "$1" "$FX/calls" || true; }
expect_count() { [ "$(count "$1")" = "$2" ] || { cat "$FX/calls" >&2; fail "$name: expected $2 of '$1', saw $(count "$1")"; }; }
expect_file() {
	printf '%s' "$2" | cmp -s - "$FX/$1" || { printf 'got:\n' >&2; cat "$FX/$1" >&2; fail "$name: unexpected $1"; }
}
expect_nothing_written() {
	[ ! -f "$FX/branch" ] && [ ! -f "$FX/open" ] || fail "$name: expected no branch or pull request"
	expect_count 'POST repos/o/r/git/commits' 0
	expect_count 'POST repos/o/r/pulls' 0
}

header='# Trust list.
# Keep entries sorted alphabetically.
'

# Two labeled pull requests by one author: one entry, one commit, one pull request.
case_start same-author
labeled 5 alice 11
labeled 6 alice 11
expect_ok
expect_file blob "${header}github:alice
github:valentinhl
"
expect_count 'POST repos/o/r/git/commits' 1
expect_count 'POST repos/o/r/pulls$' 1
grep -q '^Signed-off-by: app\[bot\] <777+app\[bot\]@users.noreply.github.com>$' "$FX/message" || fail 'same-author: missing DCO trailer'
grep -q 'github:alice: #5, #6 (labeled by maint)' "$FX/body" || fail 'same-author: body does not list both pull requests'
# Every read used the workflow token and every write the App token (the stub fails otherwise).
# A second run finds the branch already holding the change: no new commit, no new pull request.
expect_ok
expect_count 'POST repos/o/r/git/commits' 1
expect_count 'POST repos/o/r/pulls$' 1
expect_count 'PATCH repos/o/r/pulls/88' 0
expect_count 'PATCH repos/o/r/git/refs' 0
expect_count 'POST repos/o/r/git/blobs' 1
# Planning an idle state reports no change and makes no write call.
run_plan
expect_changed false

# Two authors: one pull request with both, sorted around the existing entry.
case_start two-authors
labeled 7 bob 12
labeled 5 alice 11
labeled 9 zed 13 triager 902
expect_ok
expect_file blob "${header}github:alice
github:bob
github:valentinhl
"
expect_count 'POST repos/o/r/git/commits' 1
expect_count 'POST repos/o/r/pulls$' 1
grep -q 'github:alice: #5' "$FX/body" || fail 'two-authors: body lacks alice'
grep -q 'github:bob: #7' "$FX/body" || fail 'two-authors: body lacks bob'
if grep -q zed "$FX/body"; then fail 'two-authors: a non-writer label was listed'; fi

# An already-open sync pull request is updated, never duplicated, and the branch
# is force-reset when main's file or the label set changes.
case_start update-open
labeled 5 alice 11
expect_ok
labeled 7 bob 12
expect_ok
expect_count 'POST repos/o/r/pulls$' 1
expect_count 'POST repos/o/r/git/commits' 2
expect_count 'PATCH repos/o/r/git/refs/heads/automation/vouched' 1
expect_count 'PATCH repos/o/r/pulls/88' 1
expect_file blob "${header}github:alice
github:bob
github:valentinhl
"
case "$(cat "$FX/title")" in *'alice, bob'*) ;; *) fail 'update-open: title not updated' ;; esac

# Plan: new authors with nothing open need a write; each way the branch or pull
# request can drift from the computed result needs one too; a settled state and a
# state with nothing to add and nothing left open do not.
case_start plan
labeled 5 alice 11
run_plan
expect_changed true
expect_ok
branch_sha=$(cat "$FX/branch")
run_plan
expect_changed false
printf 'stale\n' >"$FX/commit-blob-$branch_sha"
run_plan
expect_changed true
expect_ok
run_plan
expect_changed false
# Main advancing without a VOUCHED.td change does not rebuild the branch.
PLAN_MAIN=$(printf 'e%.0s' $(seq 40)) run_plan
expect_changed false
# A branch commit with two parents is not ours: rebuild.
printf '%s\t%s,%s\n' "$tree0" "$main" "$main" >"$FX/commit-$(cat "$FX/branch")"
run_plan
expect_changed true
expect_ok
run_plan
expect_changed false
printf 'edited by hand' >"$FX/title"
run_plan
expect_changed true
expect_ok
run_plan
expect_changed false
rm -f "$FX/open"
run_plan
expect_changed true
expect_ok
expect_count 'POST repos/o/r/pulls$' 2
rm -f "$FX/branch"
run_plan
expect_changed true
case_start plan-idle
labeled 5 valentinhl 12
run_plan
expect_changed false
printf 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa' >"$FX/branch"
run_plan
expect_changed true

# Listed, denounced, bot and same-repository authors are skipped.
case_start skipped
printf '%s\n' '-github:eve spam' >>"$FX/vouched.td"
labeled 5 valentinhl 12
labeled 6 EVE 13
labeled 9 insider 15 maint 901 open main o/r
labeled 10 dependabot 16
sed -i.bak 's/User$/Bot/' "$FX/pr-10" && rm -f "$FX/pr-10.bak"
expect_ok
expect_nothing_written

# A fork author with write access has no exemption: a maintainer's label persists the grant.
case_start writer-fork
labeled 5 writer 903
expect_ok
expect_file blob "${header}github:valentinhl
github:writer
"

# Labeling one's own pull request does not vouch for it, even with write access.
case_start self-label
labeled 5 writer 903 writer 903
expect_ok
expect_nothing_written

# A label by a maintainer who lacks write access, an unlabel after the label, and
# a label event of another actor kind are all ignored.
case_start not-vouched
labeled 5 alice 11 triager 902
labeled 6 bob 12
printf 'unlabeled\tmaint\t901\t2026-12-16T11:56:00Z\n' >>"$FX/events-6"
labeled 7 carol 13 ghost 999
printf 'write\t998\n' >"$FX/perm-ghost"
expect_ok
expect_nothing_written
# A later label by a writer restores the grant.
printf 'labeled\tmaint\t901\t2026-12-16T11:57:00Z\n' >>"$FX/events-6"
expect_ok
expect_file blob "${header}github:bob
github:valentinhl
"

# Nothing to do closes a stale sync pull request and deletes its branch.
case_start stale
labeled 5 valentinhl 12
printf 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa' >"$FX/branch"
printf '88' >"$FX/open"
expect_ok
[ ! -f "$FX/open" ] && [ ! -f "$FX/branch" ] || fail 'stale: pull request or branch left behind'
expect_count 'POST repos/o/r/issues/88/comments' 1
expect_count 'DELETE repos/o/r/git/refs/heads/automation/vouched' 1

# Gate dispatch: only open pull requests of new authors labeled inside the window.
case_start dispatch
labeled 5 alice 11
labeled 6 bob 12 maint 901 open dev
LABELED_AT=2026-12-16T09:00:00Z labeled 7 carol 13
labeled 8 dave 14 maint 901 closed
run_plan
expect_file output 'admit<<VOUCH_SYNC_EOF
5 main
6 dev
VOUCH_SYNC_EOF
changed=true
'
(
	cd "$work"
	env PATH="$work/bin:$PATH" GH_BIN="$work/bin/gh" FX="$FX" GH_REPO=o/r GH_TOKEN=gate ADMIT="$(printf '5 main\n6 dev\n')" sh "$script" dispatch
) >"$FX/out" 2>"$FX/err" || { cat "$FX/err" >&2; fail 'dispatch failed'; }
expect_count 'workflow run ci-queue-gate.yml -R o/r -f pr_number=5' 1
expect_count 'workflow run ci-dev-gate.yml -R o/r -f pr_number=6' 1
if (
	cd "$work"
	env PATH="$work/bin:$PATH" GH_BIN="$work/bin/gh" FX="$FX" GH_REPO=o/r GH_TOKEN=gate ADMIT='5 main; id' sh "$script" dispatch
) >/dev/null 2>&1; then fail 'dispatch accepted a malformed line'; fi

# The sign-off must equal the commit's author and GitHub must sign it; otherwise
# the branch is never moved.
case_start identity
labeled 5 alice 11
STUB_EMAIL=other@example.com
export STUB_EMAIL
if run_sync; then fail 'identity: accepted a commit whose author differs from the sign-off'; fi
unset STUB_EMAIL
[ ! -f "$FX/branch" ] || fail 'identity: branch moved after an identity mismatch'
case_start unsigned
labeled 5 alice 11
STUB_VERIFIED=false
export STUB_VERIFIED
if run_sync; then fail 'unsigned: accepted an unverified commit'; fi
unset STUB_VERIFIED
[ ! -f "$FX/branch" ] || fail 'unsigned: branch moved for an unverified commit'

# Deleted accounts: a ghost author, a ghost labeler, and a 404 permission read
# skip the pull request instead of aborting the run.
case_start deleted
labeled 5 ghost 10
labeled 6 bob 12 ghost 10
labeled 7 carol 13 gone 904
labeled 8 dave 14
expect_ok
expect_file blob "${header}github:dave
github:valentinhl
"
case_start deleted-author
labeled 5 erin 15
rm -f "$FX/perm-erin"
expect_ok
expect_nothing_written

# Listed authors cost no per-PR read: only the listing and the file are read.
case_start steady
labeled 5 valentinhl 12
expect_ok
if grep -q 'pulls/5\|events' "$FX/calls"; then fail 'steady: a listed author caused per-PR reads'; fi

# Event history spans pages: the latest vouched event is on page 2.
case_start paging
labeled 5 alice 11
: >"$FX/events-5"
for _ in $(seq 99); do printf 'labeled\tmaint\t901\t2026-12-16T11:00:00Z\n' >>"$FX/events-5"; done
printf 'labeled\ttriager\t902\t2026-12-16T11:00:01Z\n' >>"$FX/events-5"
printf 'labeled\tmaint\t901\t2026-12-16T11:55:00Z\n' >>"$FX/events-5"
expect_ok
expect_file blob "${header}github:alice
github:valentinhl
"
printf 'unlabeled\tmaint\t901\t2026-12-16T11:56:00Z\n' >>"$FX/events-5"
case_start paging-unlabel
labeled 5 alice 11
: >"$FX/events-5"
for _ in $(seq 100); do printf 'labeled\tmaint\t901\t2026-12-16T11:00:00Z\n' >>"$FX/events-5"; done
printf 'unlabeled\tmaint\t901\t2026-12-16T11:56:00Z\n' >>"$FX/events-5"
expect_ok
expect_nothing_written
case_start paging-bound
labeled 5 alice 11
: >"$FX/events-5"
for _ in $(seq 3000); do printf 'labeled\tmaint\t901\t2026-12-16T11:00:00Z\n' >>"$FX/events-5"; done
if run_sync; then fail 'paging-bound: accepted a history past 30 pages'; fi

# A malformed trust-list entry, or a failed read of it, stops the run before
# anything is written; it never reads as an empty list.
n=0
# The last case is a denouncement behind a no-break space, which pr-gate trims
# and awk would not: any non-ASCII byte stops the run.
for bad in 'github:a:b' ':x' 'github:' 'github:-x' "github:x$(printf '\t')y" "$(printf '\302\240')-github:alice"; do
	n=$((n + 1))
	case_start "malformed-$n"
	labeled 5 alice 11
	printf '%s\n' "$bad" >>"$FX/vouched.td"
	if run_sync; then fail "malformed: accepted '$bad'"; fi
	[ ! -f "$FX/branch" ] || fail 'malformed: branch written'
done
# CRLF line endings stop the run: a CR on a denouncement would sort it after a
# positive entry for the same login once the file is rebuilt.
case_start crlf
labeled 5 alice 11
printf -- '-github:alice\r\ngithub:alice\n' >>"$FX/vouched.td"
if run_sync; then fail 'crlf: accepted a CRLF trust list'; fi
[ ! -f "$FX/branch" ] || fail 'crlf: branch written'
case_start read-failure
labeled 5 alice 11
rm "$FX/vouched.td"
if run_sync; then fail 'read-failure: a failed read of main was accepted'; fi
expect_nothing_written

# A malformed login never reaches a path, file or branch.
case_start bad-login
labeled 5 'a/b' 11
expect_ok
expect_nothing_written

# A long author list keeps the pull request title under GitHub's 256 limit.
case_start long-title
long=abcdefghijklmnopqrstuvwxyz0123456789ab
labeled 5 "a$long" 11
labeled 6 "b$long" 12
labeled 7 "c$long" 13
labeled 8 "d$long" 14
expect_ok
expect_file title 'chore(vouch): vouch 4 fork authors
'
grep -q "github:d$long: #8" "$FX/body" || fail 'long-title: body lacks an author'

# One failed gate dispatch does not stop the others, and the run still fails.
case_start dispatch-failure
if (
	cd "$work"
	env PATH="$work/bin:$PATH" GH_BIN="$work/bin/gh" FX="$FX" GH_REPO=o/r GH_TOKEN=gate STUB_FAIL_WORKFLOW=ci-queue-gate.yml \
		ADMIT="$(printf '5 main\n6 dev\n')" sh "$script" dispatch
) >/dev/null 2>&1; then fail 'dispatch-failure: a failed request was not reported'; fi
expect_count 'workflow run ci-dev-gate.yml -R o/r -f pr_number=6' 1
printf 'vouch-sync fixture passed\n'
