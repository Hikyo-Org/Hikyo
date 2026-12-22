#!/bin/sh
# Drives vouch-sync.sh against a stub gh that serves fixture files, keeps the
# branch, pull request and blob state it is asked to write, and records every call
# with the token it used. Reads must use the workflow token and writes the App token.
# Branch heads live in $FX/refs/<branch>; an open pull request <n> in
# $FX/pulls/<n> (its head branch), $FX/title-<n> and $FX/body-<n>.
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
# Serves $FX. State written by the script lives in $FX/refs, $FX/pulls, $FX/blob.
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
	$repo/git/matching-refs/heads/automation/vouch)
		(cd "$FX/refs" && find . -type f | sed 's|^\./||' | sort) | while read -r ref; do
			case $ref in automation/vouch*) jq -n --arg r "refs/heads/$ref" --rawfile s "$FX/refs/$ref" '{ref: $r, object: {sha: $s}}' ;; esac
		done | jq -s . | jq -r "$filter"
		;;
	$repo/git/commits/$MAIN) reply "{\"tree\":{\"sha\":\"$TREE0\"}}" ;;
	$repo/compare/*)
		# Main revisions are MAIN, the fixture's first main, and any with a main-<sha>.td.
		# $FX/files-<sha> overrides the files a branch commit changes.
		head=${url##*...}
		[ ! -f "$FX/compare-error" ] || fail "$(cat "$FX/compare-error")"
		[ ! -f "$FX/unrelated-$head" ] || fail 'No common ancestor between main and the branch (HTTP 404)'
		IFS="$TAB" read -r _ parents <"$FX/commit-$head"
		first=${parents%%,*}
		base=$(printf '0%.0s' $(seq 40))
		if [ "$first" = "$MAIN" ] || [ "$first" = "$MAIN0" ] || [ -f "$FX/main-$first.td" ]; then base=$first; fi
		files=$(cat "$FX/files-$head" 2>/dev/null || printf '.github/VOUCHED.td')
		jq -n --arg b "$base" --arg p "$parents" --arg f "$files" \
			'{ahead_by: 1, merge_base_commit: {sha: $b}, commits: [{parents: [$p | split(",")[] | {sha: .}]}], files: [$f | split(",")[] | {filename: .}]}' | jq -r "$filter"
		;;
	"$repo/issues?state=all&labels=vouched&"*)
		while read -r n; do
			[ -n "$n" ] || continue
			cut -f4 "$FX/pr-$n" | jq -R --arg n "$n" '{number: ($n | tonumber), pull_request: {}, user: {login: .}}'
		done <"$FX/numbers" | jq -s . | jq -r "$filter"
		;;
	$repo/pulls/*)
		if [ -f "$FX/pulls/${url##*/}" ]; then
			jq -n --rawfile t "$FX/title-${url##*/}" --rawfile b "$FX/body-${url##*/}" --arg c "$([ ! -f "$FX/conflict-${url##*/}" ] || echo 1)" \
				'{title: ($t | rtrimstr("\n")), body: $b, mergeable: (if $c == "" then null else false end)}' | jq -r "$filter"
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
	"$repo/contents/.github/VOUCHED.td?ref="*)
		# A branch commit, main, or an earlier main (main-<sha>.td when its file differed).
		ref=${url#*ref=}
		if [ -f "$FX/commit-blob-$ref" ]; then
			from=$FX/commit-blob-$ref
		elif [ -f "$FX/main-$ref.td" ] && [ "$ref" != "$MAIN" ]; then
			from=$FX/main-$ref.td
		elif [ "$ref" = "$MAIN" ] || [ "$ref" = "$MAIN0" ]; then
			from=$FX/vouched.td
		else
			fail 'Not Found (HTTP 404)'
		fi
		reply "{\"content\":\"$(base64 <"$from" | tr -d '\n')\"}"
		;;
	"$repo/pulls?state=open&base=main&per_page=100")
		# A fork pull request whose branch is named like ours is never touched.
		{
			for f in "$FX"/pulls/*; do
				[ -f "$f" ] || continue
				jq -n --arg n "${f##*/}" --rawfile h "$f" '{number: ($n | tonumber), head: {ref: $h, repo: {full_name: "o/r"}}}'
			done
			jq -n '{number: 3, head: {ref: "automation/vouch/alice", repo: {full_name: "fork/r"}}}'
		} | jq -s . | jq -r "$filter"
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
	ref=$(sed -n 's|^ref=refs/heads/||p' "$FX/fields" | tail -n 1)
	case $ref in automation/vouch/*) ;; *) fail "ref create for an unexpected branch $ref" ;; esac
	[ ! -f "$FX/refs/$ref" ] || fail "ref create for an existing branch $ref"
	mkdir -p "$(dirname "$FX/refs/$ref")"
	sed -n 's/^sha=//p' "$FX/fields" | tail -n 1 | tr -d '\n' >"$FX/refs/$ref"
	;;
"PATCH $repo/git/refs/heads/"*)
	ref=${url#"$repo"/git/refs/heads/}
	[ -f "$FX/refs/$ref" ] || fail "ref update for a missing branch $ref"
	sed -n 's/^sha=//p' "$FX/fields" | tail -n 1 | tr -d '\n' >"$FX/refs/$ref"
	;;
"DELETE $repo/git/refs/heads/"*)
	ref=${url#"$repo"/git/refs/heads/}
	[ -f "$FX/refs/$ref" ] || fail "ref delete for a missing branch $ref"
	rm "$FX/refs/$ref"
	;;
"POST $repo/pulls")
	head=$(printf '%s' "$body" | jq -r .head)
	case "$head $(printf '%s' "$body" | jq -r .base)" in "automation/vouch/"*" main") ;; *) fail 'pull request create with an unexpected head or base' ;; esac
	[ -f "$FX/refs/$head" ] || fail 'pull request create before its head branch exists'
	for f in "$FX"/pulls/*; do [ ! -f "$f" ] || [ "$(cat "$f")" != "$head" ] || fail "second open pull request for $head"; done
	n=$(($(cat "$FX/pull-count" 2>/dev/null || echo 87) + 1))
	printf '%s' "$n" >"$FX/pull-count"
	printf '%s' "$head" >"$FX/pulls/$n"
	printf '%s' "$body" | jq -r .title >"$FX/title-$n"
	printf '%s' "$body" | jq -r .body >"$FX/body-$n"
	reply "{\"number\":$n}"
	;;
"PATCH $repo/pulls/"*)
	n=${url##*/}
	[ -f "$FX/pulls/$n" ] || fail "update of a pull request that is not open: $n"
	if [ "$input" = true ]; then
		printf '%s' "$body" | jq -r .title >"$FX/title-$n"
		printf '%s' "$body" | jq -r .body >"$FX/body-$n"
	else
		rm "$FX/pulls/$n"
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
	mkdir -p "$FX/refs" "$FX/pulls"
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
		env PATH="$work/bin:$PATH" GH_BIN="$work/bin/gh" FX="$FX" MAIN="${SYNC_MAIN:-$main}" MAIN0="$main" TREE0="$tree0" TAB="$tab" GH_REPO=o/r APP_SLUG=app \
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
		env PATH="$work/bin:$PATH" GH_BIN="$work/bin/gh" FX="$FX" MAIN="${PLAN_MAIN:-$main}" MAIN0="$main" TREE0="$tree0" TAB="$tab" GH_REPO=o/r \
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
# branch_head_of <login>: the head of that author's sync branch.
branch_head_of() { cat "$FX/refs/automation/vouch/$1"; }
# open_pr_of <login>: the number of that author's open sync pull request.
open_pr_of() {
	for f in "$FX"/pulls/*; do
		[ -f "$f" ] && [ "$(cat "$f")" = "automation/vouch/$1" ] && printf '%s' "${f##*/}" && return 0
	done
	return 1
}
# expect_branch <login> <content>: the trust list on that author's branch.
expect_branch() {
	[ -f "$FX/refs/automation/vouch/$1" ] || fail "$name: no branch for $1"
	expect_file "commit-blob-$(branch_head_of "$1")" "$2"
}
no_state() { [ -z "$(find "$FX/refs" "$FX/pulls" -type f)" ]; }
expect_nothing_written() {
	no_state || fail "$name: expected no branch or pull request"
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
expect_branch alice "${header}github:alice
github:valentinhl
"
expect_count 'POST repos/o/r/git/commits' 1
expect_count 'POST repos/o/r/pulls$' 1
grep -q '^Signed-off-by: app\[bot\] <777+app\[bot\]@users.noreply.github.com>$' "$FX/message" || fail 'same-author: missing DCO trailer'
grep -q 'github:alice: #5, #6 (labeled by maint)' "$FX/body-88" || fail 'same-author: body does not list both pull requests'
expect_file title-88 'chore(vouch): vouch alice
'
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

# Two authors: one branch and one pull request each, each adding only its author.
case_start two-authors
labeled 7 bob 12
labeled 5 alice 11
labeled 9 zed 13 triager 902
expect_ok
expect_branch alice "${header}github:alice
github:valentinhl
"
expect_branch bob "${header}github:bob
github:valentinhl
"
[ ! -f "$FX/refs/automation/vouch/zed" ] || fail 'two-authors: a non-writer label got a branch'
expect_count 'POST repos/o/r/git/commits' 2
expect_count 'POST repos/o/r/pulls$' 2
expect_count 'GET users/app' 1
a=$(open_pr_of alice) || fail 'two-authors: no pull request for alice'
b=$(open_pr_of bob) || fail 'two-authors: no pull request for bob'
expect_file "title-$a" 'chore(vouch): vouch alice
'
expect_file "title-$b" 'chore(vouch): vouch bob
'
grep -q 'github:alice: #5' "$FX/body-$a" || fail 'two-authors: alice body lacks alice'
if grep -q bob "$FX/body-$a"; then fail 'two-authors: alice body names bob'; fi
grep -q 'github:bob: #7' "$FX/body-$b" || fail 'two-authors: bob body lacks bob'
# Merging alice's pull request lists her on main and removes her branch. Bob's
# branch still adds only bob to its own parent, so it is left alone (a rebuild
# would restart its CI) until GitHub reports a conflict; then it is rebuilt on
# the new main, keeping its pull request.
cp "$FX/vouched.td" "$FX/main-$main.td"
printf 'github:alice\n' >>"$FX/vouched.td"
rm "$FX/refs/automation/vouch/alice" "$FX/pulls/$a"
SYNC_MAIN=$(printf 'e%.0s' $(seq 40))
export SYNC_MAIN
expect_ok
expect_count 'PATCH repos/o/r/git/refs' 0
expect_count 'POST repos/o/r/git/commits' 2
: >"$FX/conflict-$b"
PLAN_MAIN=$SYNC_MAIN run_plan
expect_changed true
expect_ok
# Once on main's head, a conflict GitHub still reports is not rebuilt again.
expect_ok
rm "$FX/conflict-$b"
expect_branch bob "${header}github:alice
github:bob
github:valentinhl
"
expect_count 'PATCH repos/o/r/git/refs/heads/automation/vouch/bob' 1
expect_count 'POST repos/o/r/pulls$' 2
expect_count "PATCH repos/o/r/pulls/$b" 0
expect_ok
expect_count 'POST repos/o/r/git/commits' 3
unset SYNC_MAIN

# A new label by the same author updates that author's pull request only.
case_start update-open
labeled 5 alice 11
labeled 6 bob 12
expect_ok
a=$(open_pr_of alice)
labeled 7 alice 11
expect_ok
expect_count 'POST repos/o/r/pulls$' 2
expect_count 'POST repos/o/r/git/commits' 2
expect_count "PATCH repos/o/r/pulls/$a" 1
expect_count 'PATCH repos/o/r/pulls/' 1
grep -q 'github:alice: #5, #7' "$FX/body-$a" || fail 'update-open: body not updated'

# Plan: new authors with nothing open need a write; each way the branch or pull
# request can drift from the computed result needs one too; a settled state and a
# state with nothing to add and nothing left open do not.
case_start plan
labeled 5 alice 11
run_plan
expect_changed true
expect_ok
branch_sha=$(branch_head_of alice)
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
printf '%s\t%s,%s\n' "$tree0" "$main" "$main" >"$FX/commit-$(branch_head_of alice)"
run_plan
expect_changed true
expect_ok
run_plan
expect_changed false
printf 'edited by hand' >"$FX/title-88"
run_plan
expect_changed true
expect_ok
run_plan
expect_changed false
rm "$FX/pulls/88"
run_plan
expect_changed true
expect_ok
expect_count 'POST repos/o/r/pulls$' 2
rm "$FX/refs/automation/vouch/alice"
run_plan
expect_changed true
case_start plan-idle
labeled 5 valentinhl 12
run_plan
expect_changed false
mkdir -p "$FX/refs/automation/vouch"
printf 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa' >"$FX/refs/automation/vouch/zed"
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
expect_branch bob "${header}github:bob
github:valentinhl
"

# Branches and pull requests no qualifying author owns are closed and deleted:
# the retired combined branch, and an author already listed on main. Other names
# under the prefix are not ours and stay; a qualifying author still gets a pull request.
case_start stale
labeled 5 valentinhl 12
labeled 6 alice 11
mkdir -p "$FX/refs/automation/vouch"
printf 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa' >"$FX/refs/automation/vouched"
printf 'automation/vouched' >"$FX/pulls/80"
printf 'old\n' >"$FX/title-80"
printf 'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb' >"$FX/refs/automation/vouch/valentinhl"
printf 'automation/vouch/valentinhl' >"$FX/pulls/81"
printf 'cccccccccccccccccccccccccccccccccccccccc' >"$FX/refs/automation/vouch/Not_Ours"
printf 'dddddddddddddddddddddddddddddddddddddddd' >"$FX/refs/automation/voucher"
printf '87' >"$FX/pull-count"
expect_ok
[ ! -f "$FX/pulls/80" ] && [ ! -f "$FX/refs/automation/vouched" ] || fail 'stale: combined pull request or branch left behind'
[ ! -f "$FX/pulls/81" ] && [ ! -f "$FX/refs/automation/vouch/valentinhl" ] || fail 'stale: listed author pull request or branch left behind'
[ -f "$FX/refs/automation/vouch/Not_Ours" ] && [ -f "$FX/refs/automation/voucher" ] || fail 'stale: deleted a branch that is not ours'
expect_count 'POST repos/o/r/issues/80/comments' 1
expect_count 'POST repos/o/r/issues/81/comments' 1
expect_count 'repos/o/r/pulls/3$' 0
expect_branch alice "${header}github:alice
github:valentinhl
"
open_pr_of alice >/dev/null || fail 'stale: no pull request for alice'

# A branch whose parent is not a main revision, or whose commit touches another
# file, is not current even when its file is that parent's file plus the author:
# it is rebuilt on main, so a sync pull request carries only its author's entry.
case_start foreign-parent
labeled 5 alice 11
expect_ok
p=$(printf '9%.0s' $(seq 40))
x=$(printf '8%.0s' $(seq 40))
printf '%s\t%s\n' "$tree0" "$p" >"$FX/commit-$x"
printf '%sgithub:alice\ngithub:evil\ngithub:valentinhl\n' "$header" >"$FX/commit-blob-$x"
printf '%sgithub:evil\ngithub:valentinhl\n' "$header" >"$FX/commit-blob-$p"
printf '%s' "$x" >"$FX/refs/automation/vouch/alice"
expect_ok
expect_branch alice "${header}github:alice
github:valentinhl
"
expect_count 'PATCH repos/o/r/git/refs/heads/automation/vouch/alice' 1
printf '.github/VOUCHED.td,a.txt' >"$FX/files-$(branch_head_of alice)"
run_plan
expect_changed true
expect_ok
expect_count 'PATCH repos/o/r/git/refs/heads/automation/vouch/alice' 2
# A branch left on an older main whose pull request was closed by hand moves to
# main's head before a new pull request opens.
case_start closed-stale
labeled 5 alice 11
expect_ok
cp "$FX/vouched.td" "$FX/main-$main.td"
printf 'github:carl\n' >>"$FX/vouched.td"
rm "$FX/pulls/88"
SYNC_MAIN=$(printf 'e%.0s' $(seq 40))
export SYNC_MAIN
expect_ok
unset SYNC_MAIN
expect_branch alice "${header}github:alice
github:carl
github:valentinhl
"
open_pr_of alice >/dev/null || fail 'closed-stale: no new pull request'

# A branch with no common ancestor with main is rebuilt; any other compare
# failure, a plain 404 included, stops the run before that branch is rewritten.
case_start unrelated
labeled 5 alice 11
expect_ok
: >"$FX/unrelated-$(branch_head_of alice)"
run_plan
expect_changed true
expect_ok
expect_count 'PATCH repos/o/r/git/refs/heads/automation/vouch/alice' 1
printf 'stale\n' >"$FX/commit-blob-$(branch_head_of alice)"
for err in 'Server Error (HTTP 500)' 'Not Found (HTTP 404)'; do
	printf '%s' "$err" >"$FX/compare-error"
	if run_sync; then fail "unrelated: a failed compare was accepted: $err"; fi
	if (
		cd "$work"
		env PATH="$work/bin:$PATH" GH_BIN="$work/bin/gh" FX="$FX" MAIN="$main" MAIN0="$main" TREE0="$tree0" TAB="$tab" GH_REPO=o/r \
			VOUCH_NOW=1797422400 GH_TOKEN=read sh "$script" plan
	) >/dev/null 2>&1; then fail "unrelated: plan accepted a failed compare: $err"; fi
done
expect_count 'PATCH repos/o/r/git/refs/heads/automation/vouch/alice' 1
# Logins that awk would read as equal numbers stay separate authors.
case_start numeric-logins
labeled 5 1e2 11
labeled 6 1E02 12
expect_ok
expect_branch 1e2 "${header}github:1e2
github:valentinhl
"
expect_branch 1e02 "${header}github:1E02
github:valentinhl
"
n=$(open_pr_of 1e2)
grep -q 'github:1e2: #5 (labeled' "$FX/body-$n" || fail 'numeric-logins: body does not cite only #5'
# A ref nested under an author's branch name blocks only that author.
case_start nested-ref
labeled 5 alice 11
labeled 6 bob 12
mkdir -p "$FX/refs/automation/vouch/alice"
printf 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa' >"$FX/refs/automation/vouch/alice/manual"
expect_ok
grep -q 'automation/vouch/alice cannot be created' "$FX/out" || fail 'nested-ref: no warning'
[ -f "$FX/refs/automation/vouch/alice/manual" ] || fail 'nested-ref: the nested branch was touched'
expect_branch bob "${header}github:bob
github:valentinhl
"
open_pr_of alice >/dev/null && fail 'nested-ref: alice got a pull request'

# A branch named exactly automation/vouch blocks every author branch: plan
# reports no change and sync writes nothing, not even the stale cleanup.
case_start namespace-blocked
labeled 5 alice 11
mkdir -p "$FX/refs/automation"
printf 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa' >"$FX/refs/automation/vouched"
printf 'automation/vouched' >"$FX/pulls/80"
printf 'old\n' >"$FX/title-80"
printf 'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb' >"$FX/refs/automation/vouch"
run_plan
expect_changed false
grep -q 'automation/vouch blocks every' "$FX/out" || fail 'namespace-blocked: no warning'
expect_ok
[ -f "$FX/pulls/80" ] && [ -f "$FX/refs/automation/vouched" ] && [ -f "$FX/refs/automation/vouch" ] || fail 'namespace-blocked: a ref or pull request changed'
expect_count 'POST repos/o/r/' 0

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
no_state || fail 'identity: branch moved after an identity mismatch'
case_start unsigned
labeled 5 alice 11
STUB_VERIFIED=false
export STUB_VERIFIED
if run_sync; then fail 'unsigned: accepted an unverified commit'; fi
unset STUB_VERIFIED
no_state || fail 'unsigned: branch moved for an unverified commit'

# Deleted accounts: a ghost author, a ghost labeler, and a 404 permission read
# skip the pull request instead of aborting the run.
case_start deleted
labeled 5 ghost 10
labeled 6 bob 12 ghost 10
labeled 7 carol 13 gone 904
labeled 8 dave 14
expect_ok
expect_branch dave "${header}github:dave
github:valentinhl
"
[ "$(find "$FX/refs" -type f | wc -l | tr -d ' ')" = 1 ] || fail 'deleted: a skipped author got a branch'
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
expect_branch alice "${header}github:alice
github:valentinhl
"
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
	no_state || fail 'malformed: branch written'
done
# CRLF line endings stop the run: a CR on a denouncement would sort it after a
# positive entry for the same login once the file is rebuilt.
case_start crlf
labeled 5 alice 11
printf -- '-github:alice\r\ngithub:alice\n' >>"$FX/vouched.td"
if run_sync; then fail 'crlf: accepted a CRLF trust list'; fi
no_state || fail 'crlf: branch written'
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

# Mixed-case logins keep their case in the entry and title, and the branch is lowercase.
case_start mixed-case
labeled 5 AlIcE 11
expect_ok
expect_branch alice "${header}github:AlIcE
github:valentinhl
"
expect_file title-88 'chore(vouch): vouch AlIcE
'

# One failed gate dispatch does not stop the others, and the run still fails.
case_start dispatch-failure
if (
	cd "$work"
	env PATH="$work/bin:$PATH" GH_BIN="$work/bin/gh" FX="$FX" GH_REPO=o/r GH_TOKEN=gate STUB_FAIL_WORKFLOW=ci-queue-gate.yml \
		ADMIT="$(printf '5 main\n6 dev\n')" sh "$script" dispatch
) >/dev/null 2>&1; then fail 'dispatch-failure: a failed request was not reported'; fi
expect_count 'workflow run ci-dev-gate.yml -R o/r -f pr_number=6' 1
printf 'vouch-sync fixture passed\n'
