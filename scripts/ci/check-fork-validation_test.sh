#!/bin/sh
# Drives check-fork-validation.sh against a stub gh that serves fixture JSON per
# endpoint and applies the --jq filter with jq, as gh does.
set -eu

script="$(CDPATH='' cd -- "$(dirname "$0")" && pwd)/check-fork-validation.sh"
work=$(mktemp -d "${TMPDIR:-/tmp}/hikyo-fork-gate-fixture.XXXXXX")
trap 'rm -rf "$work"' EXIT HUP INT TERM

mkdir "$work/bin"
cat >"$work/bin/gh" <<'EOF'
#!/bin/sh
set -eu
url= filter=. slurp=false jq_filter=false
while [ $# -gt 0 ]; do
	case $1 in
	api | --paginate) ;;
	--slurp) slurp=true ;;
	--jq) filter=$2; jq_filter=true; shift ;;
	*) url=$1 ;;
	esac
	shift
done
if [ "$slurp" = true ] && [ "$jq_filter" = true ]; then
	printf 'the `--slurp` option is not supported with `--jq`\n' >&2
	exit 1
fi
bump() {
	count=0
	if [ -f "$FIXTURES/$1-calls" ]; then count=$(cat "$FIXTURES/$1-calls"); fi
	count=$((count + 1))
	printf '%s\n' "$count" >"$FIXTURES/$1-calls"
}
# Simulate transport and malformed-body failures before any jq processing.
if [ "$url" = repos/o/r/pulls/7 ] && [ -n "${API_ERROR:-}" ]; then
	bump api
	if [ "$count" -le "${API_ERRORS_BEFORE_SUCCESS:-99}" ]; then
		printf '%s\n' "$API_ERROR" >&2
		exit 1
	fi
fi
if [ "$url" = repos/o/r/pulls/7 ] && [ "${MALFORMED_API:-false}" = true ]; then
	bump api
	printf '<html>upstream unavailable</html>\n'
	exit 0
fi
case $url in
*/compare/*)
	fixture=compare
	range=${url##*/compare/}
	[ ! -f "$FIXTURES/compare-$range.json" ] || fixture=compare-$range
	;;
*/git/ref/heads/*) fixture=ref-${url##*/} ;;
*/git/commits/*) fixture=commit-${url##*/} ;;
*/git/trees/*) tree=${url##*/}; fixture=tree-${tree%%\?*} ;;
*/pulls/7/files*) fixture=files ;;
*/pulls/7/reviews*)
	[ "${REVIEWS_ERROR:-false}" = false ] || exit 1
	bump reviews
	fixture=reviews
	if [ "$count" -ge "${REVIEWS_CHANGE_AT:-99999}" ]; then fixture=reviews-later; fi
	;;
*/collaborators/*/permission)
	bump permission
	[ "${PERMISSION_ERROR:-false}" = false ] || exit 1
	fixture=permission
	if [ "$count" -ge "${PERMISSION_REMOVED_AT:-99999}" ]; then fixture=permission-later; fi
	;;
*/rules/branches/release%2Fnightly-20261103-abcdef0) fixture=promotion-rules ;;
*/rules/branches/dev) fixture=dev-rules ;;
*/pulls\?state=closed\&base=dev\&*) fixture=head-pulls ;;
*/pulls/7)
	bump pr
	if [ "${HEAD_MOVES_AFTER_PERMISSION:-false}" = true ] && [ -f "$FIXTURES/permission-calls" ]; then
		jq -r --arg sha fedcba9876543210fedcba9876543210fedcba98 ".head.sha = \$sha | $filter" "$FIXTURES/pr.json"
		exit 0
	fi
	if [ "$count" -ge "${HEAD_MOVES_AT:-99999}" ]; then
		jq -r --arg sha fedcba9876543210fedcba9876543210fedcba98 ".head.sha = \$sha | $filter" "$FIXTURES/pr.json"
		exit 0
	fi
	if [ "$count" -ge "${MERGEABLE_RESOLVES_AT:-99999}" ]; then
		jq -r ".mergeable = true | $filter" "$FIXTURES/pr.json"
		exit 0
	fi
	if [ "$count" -ge "${MERGEABLE_PENDING_AT:-99999}" ]; then
		jq -r ".mergeable = null | $filter" "$FIXTURES/pr.json"
		exit 0
	fi
	fixture=pr
	;;
*/workflows/ci-fork.yml/runs*)
	# The API filters by commit server-side; the gate must ask for exactly
	# this head so an older head's passing run can never be selected.
	case $url in
	*"head_sha=$HEAD_SHA&"* | *"head_sha=$HEAD_SHA") ;;
	*) printf 'stub gh: runs query lacks head_sha=%s: %s\n' "$HEAD_SHA" "$url" >&2; exit 1 ;;
	esac
	fixture=runs
	;;
*/runs/41/jobs*) fixture=jobs-older ;;
*/runs/42/jobs*) fixture=jobs ;;
*) printf 'stub gh: unexpected %s\n' "$url" >&2; exit 1 ;;
esac
jq -r "$filter" "$FIXTURES/$fixture.json"
EOF
chmod +x "$work/bin/gh"

head=0123456789abcdef0123456789abcdef01234567

# fixture <changed_files> <files-json> <runs-json> <gate-conclusion>
fixture() {
	printf '{"head":{"sha":"%s","repo":{"id":2,"full_name":"fork/r"}},"base":{"repo":{"id":1,"full_name":"o/r"}},"user":{"id":10,"login":"author"},"changed_files":%s,"mergeable":true}\n' "$head" "$1" >"$work/pr.json"
	printf '%s\n' "$2" >"$work/files.json"
	printf '%s\n' "$3" >"$work/runs.json"
	printf '{"jobs":[]}\n' >"$work/jobs-older.json"
	printf '{"jobs":[{"name":"validation / changes","conclusion":"success"},{"name":"validation / ci-required","conclusion":"%s"}]}\n' "$4" >"$work/jobs.json"
	printf '[[]]\n' >"$work/reviews.json"
	printf '[[]]\n' >"$work/reviews-later.json"
	printf '{"permission":"write"}\n' >"$work/permission.json"
	printf '{"permission":"none"}\n' >"$work/permission-later.json"
	rm -f "$work/pr-calls" "$work/reviews-calls" "$work/permission-calls" "$work/api-calls"
}

same_repo() {
	jq '.head.repo = .base.repo' "$work/pr.json" >"$work/pr-new.json"
	mv "$work/pr-new.json" "$work/pr.json"
}

bdfl_author() {
	jq '.user = {id:991668,login:"Dunky13"}' "$work/pr.json" >"$work/pr-new.json"
	mv "$work/pr-new.json" "$work/pr.json"
	printf '{"user":{"id":991668},"permission":"admin"}\n' >"$work/permission.json"
	printf '{"user":{"id":991668},"permission":"none"}\n' >"$work/permission-later.json"
}

promotion() {
	same_repo
	jq '.user = {id:320493937,login:"hikyo-nightly-release[bot]"} | .head.ref = "release/nightly-20261103-abcdef0" | .base.ref = "main"' "$work/pr.json" >"$work/pr-new.json"
	mv "$work/pr-new.json" "$work/pr.json"
	printf '[{"type":"creation"},{"type":"update"}]\n' >"$work/promotion-rules.json"
	printf '[{"type":"pull_request"},{"type":"non_fast_forward"},{"type":"deletion"},{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"ci-dev-required","integration_id":15368}]}}]\n' >"$work/dev-rules.json"
	jq -n --arg head "$head" '[{base:{ref:"dev",repo:{full_name:"o/r"}},merged_at:"2026-11-03T00:00:00Z",merge_commit_sha:$head}]' >"$work/head-pulls.json"
}

# The release app's main-to-dev back-merge: the head merges main side $main_side
# into dev side $dev_side (dev's tip) over merge base $merge_base, and main has since
# moved to $main_tip. Since the base, dev added dev-only.yml; main changed ci.yml,
# added main-added.td and moved old.yml out of .github/. The head keeps dev's copies and
# takes main's.
dev_side=dddddddddddddddddddddddddddddddddddddddd
main_side=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
main_tip=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
merge_base=cccccccccccccccccccccccccccccccccccccccc
base_github='{"workflows/ci.yml":"7","workflows/old.yml":"3"}'
dev_github='{"workflows/ci.yml":"7","workflows/old.yml":"3","workflows/dev-only.yml":"8"}'
main_github='{"workflows/ci.yml":"9","main-added.td":"b"}'
head_github='{"workflows/ci.yml":"9","workflows/dev-only.yml":"8","main-added.td":"b"}'
# github_tree <commit> <hex digit> <entries>: the commit's .github/ holds entries
# {path: digit}, blobs whose SHA repeats the digit, under a per-commit directory tree.
github_tree() {
	root=eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee$2
	jq -n --arg root "$root" '{tree: {sha: $root}, parents: []}' >"$work/commit-$1.json"
	jq -n --arg sub "fffffffffffffffffffffffffffffffffffffff$2" '{truncated: false, tree: [
		{path: ".github", mode: "040000", type: "tree", sha: $sub},
		{path: "go.mod", mode: "100644", type: "blob", sha: ("5" * 40)}]}' >"$work/tree-$root.json"
	jq -n --arg n "$2" --argjson entries "$3" '{truncated: false, tree: (
		[{path: "workflows", mode: "040000", type: "tree", sha: (("6" * 39) + $n)}] +
		($entries | to_entries | map({path: .key, mode: "100644", type: "blob", sha: (.value * 40)})))}' \
		>"$work/tree-fffffffffffffffffffffffffffffffffffffff$2.json"
}
backmerge_head() {
	github_tree "$head" 1 "$1"
	jq --arg dev "$dev_side" --arg main "$main_side" '.parents = [{sha: $dev}, {sha: $main}]' "$work/commit-$head.json" >"$work/commit-new.json"
	mv "$work/commit-new.json" "$work/commit-$head.json"
}
# backmerge <files>: a fresh fixture for a back-merge PR listing files.
backmerge() {
	fixture "$(printf '%s\n' "$1" | jq length)" "$1" "$done_run" success
	same_repo
	jq '.user = {id:320493937,login:"hikyo-nightly-release[bot]"} | .head.ref = "backmerge/auto-20261217-5067542" | .base.ref = "dev"' "$work/pr.json" >"$work/pr-new.json"
	mv "$work/pr-new.json" "$work/pr.json"
	github_tree "$merge_base" 5 "$base_github"
	github_tree "$dev_side" 2 "$dev_github"
	github_tree "$main_side" 3 "$main_github"
	github_tree "$main_tip" 4 "$main_github"
	backmerge_head "$head_github"
	printf '{"ref":"refs/heads/dev","object":{"type":"commit","sha":"%s"}}\n' "$dev_side" >"$work/ref-dev.json"
	printf '{"ref":"refs/heads/main","object":{"type":"commit","sha":"%s"}}\n' "$main_tip" >"$work/ref-main.json"
	printf '{"status":"identical"}\n' >"$work/compare-$dev_side...$dev_side.json"
	printf '{"status":"behind"}\n' >"$work/compare-$main_tip...$main_side.json"
	printf '{"status":"diverged","merge_base_commit":{"sha":"%s"}}\n' "$merge_base" >"$work/compare-$dev_side...$main_side.json"
}

# A promotion that misses the exemption gets the ordinary requirement, not acceptance.
expect_ordinary_review() {
	expect_reject "$1"
	grep -F 'workflow edits require an independent current maintainer approval' "$work/stderr" >/dev/null ||
		{ printf 'promotion fixture: %s was refused for another reason\n' "$1" >&2; exit 1; }
}

approval() {
	printf '[[{"id":20,"user":{"id":11,"login":"maintainer"},"state":"APPROVED","commit_id":"%s","submitted_at":"2026-10-01T00:00:00Z"}]]\n' "$head" >"$work/reviews.json"
}

gate() {
	: >"$work/summary"
	PATH="$work/bin:$PATH" FIXTURES=$work GH_REPO=o/r PR_NUMBER=7 HEAD_SHA=${1:-$head} \
		GITHUB_STEP_SUMMARY="$work/summary" FORK_GATE_API_RETRY_SECONDS=0 FORK_GATE_TIMEOUT_SECONDS=${TEST_GATE_TIMEOUT_SECONDS:-0} FORK_GATE_POLL_SECONDS=0 "$script" >"$work/stdout" 2>"$work/stderr"
}

# expect_pending <description>: rejected only by the deadline, never as a result.
expect_pending() {
	if gate; then
		printf 'fork gate fixture failed: accepted %s\n' "$1" >&2
		exit 1
	fi
	grep -F 'no completed PR validation run' "$work/stderr" >/dev/null || {
		printf 'fork gate fixture failed: treated %s as a result: %s\n' "$1" "$(cat "$work/stderr")" >&2
		exit 1
	}
}

expect_accept() {
	gate || { printf 'fork gate fixture failed: rejected %s\n' "$1" >&2; exit 1; }
}

expect_policy_stdout() {
	expect_accept "$1"
	printf '%s\n' "$2" >"$work/expected-stdout"
	cmp -s "$work/expected-stdout" "$work/stdout" || {
		printf 'fork gate fixture failed: policy stdout differs for %s\n' "$1" >&2
		cat "$work/stdout" >&2
		exit 1
	}
}

expect_policy_silent() {
	[ ! -s "$work/stdout" ] || {
		printf 'fork gate fixture failed: non-success policy emitted authority\n' >&2
		exit 1
	}
}

expect_reject() {
	if gate "${2:-}"; then
		printf 'fork gate fixture failed: accepted %s\n' "$1" >&2
		exit 1
	fi
}

docs='[{"filename":"docs/site/index.mdx"}]'
done_run='{"workflow_runs":[{"id":42,"status":"completed","display_title":"fork-ci #7"}]}'

fixture 1 "$docs" "$done_run" success
expect_accept 'a docs-only fork PR whose fork-ci gate passed'
expect_reject 'a PR head that moved since the event' fedcba9876543210fedcba9876543210fedcba98

# GitHub App authors have a literal [bot] suffix, but this does not grant
# workflow-edit authority or relax the reviewer/BDFL identity checks.
fixture 1 "$docs" "$done_run" success
jq '.user.login = "dependabot[bot]"' "$work/pr.json" >"$work/pr-new.json"
mv "$work/pr-new.json" "$work/pr.json"
expect_accept 'valid Dependabot author metadata on a docs-only passing PR'
fixture 1 '[{"filename":".github/workflows/ci.yml"}]' "$done_run" success
same_repo
jq '.user.login = "dependabot[bot]"' "$work/pr.json" >"$work/pr-new.json"
mv "$work/pr-new.json" "$work/pr.json"
expect_reject 'bot workflow edits still require independent maintainer approval'
grep -F 'workflow edits require an independent current maintainer approval' "$work/stderr" >/dev/null
approval
expect_accept 'bot workflow edits with independent exact-head maintainer approval'
# A PR merge result on protected dev, on a branch only the release app can write.
promotion_files='[{"filename":".github/workflows/ci.yml"}]'
fixture 1 "$promotion_files" "$done_run" success
promotion
expect_accept 'a promotion on a branch only the release app can write'
for mutation in \
	'.user.id = 320493938' \
	'.head.ref = "release/1.1.0"' \
	'.head.ref = "release/nightly-oops"' \
	'.base.ref = "dev"'; do
	fixture 1 "$promotion_files" "$done_run" success
	promotion
	jq "$mutation" "$work/pr.json" >"$work/pr-new.json"
	mv "$work/pr-new.json" "$work/pr.json"
	expect_ordinary_review "a promotion with $mutation"
done
for rules in '[{"type":"creation"}]' '[{"type":"update"}]' '[]'; do
	fixture 1 "$promotion_files" "$done_run" success
	promotion
	printf '%s\n' "$rules" >"$work/promotion-rules.json"
	expect_ordinary_review "a promotion when the branch rules are $rules"
done
for rules in \
	'[.[] | select(.type != "pull_request")]' \
	'[.[] | select(.type != "non_fast_forward")]' \
	'[.[] | select(.type != "deletion")]' \
	'[.[] | select(.type != "required_status_checks")]' \
	'(.[] | select(.type == "required_status_checks").parameters.required_status_checks[0].context) = "ci-queue-required"' \
	'(.[] | select(.type == "required_status_checks").parameters.required_status_checks[0].integration_id) = 1' \
	'(.[] | select(.type == "required_status_checks").parameters.required_status_checks[0]) |= del(.integration_id)'; do
	fixture 1 "$promotion_files" "$done_run" success
	promotion
	jq "$rules" "$work/dev-rules.json" >"$work/dev-rules-new.json"
	mv "$work/dev-rules-new.json" "$work/dev-rules.json"
	expect_ordinary_review "a promotion when dev protection has $rules"
done
# A commit inside a merged PR, or merged into another base, is not a merge result on dev.
for pulls in \
	'[]' \
	'[.[0] | .merge_commit_sha = "fedcba9876543210fedcba9876543210fedcba98"]' \
	'[.[0] | .merged_at = null]' \
	'[.[0] | .base.ref = "main"]' \
	'[.[0] | .base.repo.full_name = "fork/r"]'; do
	fixture 1 "$promotion_files" "$done_run" success
	promotion
	jq "$pulls" "$work/head-pulls.json" >"$work/head-pulls-new.json"
	mv "$work/head-pulls-new.json" "$work/head-pulls.json"
	expect_ordinary_review "a promotion when the dev pull request list is $pulls"
done
# The ordinary route still works when the exemption does not apply.
fixture 1 "$promotion_files" "$done_run" success
promotion
printf '[]\n' >"$work/promotion-rules.json"
approval
expect_accept 'a promotion on an unguarded branch with independent maintainer approval'
fixture 1 "$promotion_files" "$done_run" success
promotion
jq '.head.repo = {id:2,full_name:"fork/r"}' "$work/pr.json" >"$work/pr-new.json"
mv "$work/pr-new.json" "$work/pr.json"
expect_reject 'a fork head claiming the promotion author'
# A back-merge needs no second review only when its whole .github/ tree keeps the dev
# side's copies or takes the main side's copies main's tip still has, where dev left
# the merge base's copy.
backmerge_files='[{"filename":".github/workflows/ci.yml"},{"filename":".github/main-added.td"},{"filename":"docs/old.yml","previous_filename":".github/workflows/old.yml"}]'
backmerge "$backmerge_files"
expect_accept 'a back-merge that keeps dev and takes main'
backmerge '[{"filename":"docs/old.yml","previous_filename":".github/workflows/old.yml"}]'
expect_accept 'a back-merge listing only a rename out of .github/ that main made'
backmerge "$backmerge_files"
printf '{"ref":"refs/heads/main","object":{"type":"commit","sha":"%s"}}\n' "$main_side" >"$work/ref-main.json"
printf '{"status":"identical"}\n' >"$work/compare-$main_side...$main_side.json"
rm "$work/commit-$main_tip.json"
expect_accept 'a back-merge whose main side is main itself'
backmerge "$backmerge_files"
printf '{"ref":"refs/heads/dev","object":{"type":"commit","sha":"%s"}}\n' 4444444444444444444444444444444444444444 >"$work/ref-dev.json"
printf '{"status":"behind"}\n' >"$work/compare-4444444444444444444444444444444444444444...$dev_side.json"
github_tree 4444444444444444444444444444444444444444 7 "$dev_github"
expect_accept 'a back-merge whose dev side dev has since moved past without changing .github/'
# An older dev side whose copy dev's tip has since replaced with main's: in the
# criss-cross merge into dev that older copy would win. Dev's tip must match the dev side.
for dev_tip_github in \
	'{"workflows/ci.yml":"9","workflows/old.yml":"3","workflows/dev-only.yml":"8"}' \
	'{"workflows/ci.yml":"7","workflows/old.yml":"3","workflows/dev-only.yml":"8","workflows/later.yml":"1"}' \
	'{"workflows/ci.yml":"7","workflows/old.yml":"3"}'; do
	backmerge "$backmerge_files"
	backmerge_head '{"workflows/ci.yml":"7","workflows/old.yml":"3","workflows/dev-only.yml":"8","main-added.td":"b"}'
	printf '{"ref":"refs/heads/dev","object":{"type":"commit","sha":"%s"}}\n' 4444444444444444444444444444444444444444 >"$work/ref-dev.json"
	printf '{"status":"behind"}\n' >"$work/compare-4444444444444444444444444444444444444444...$dev_side.json"
	github_tree 4444444444444444444444444444444444444444 7 "$dev_tip_github"
	expect_ordinary_review "a back-merge whose dev tip .github/ is $dev_tip_github, not the dev side's"
done
for mutation in \
	'.user.id = 320493938' \
	'.head.ref = "backmerge/main-into-dev-20261217"' \
	'.head.ref = "backmerge/auto-20261217-5067542x"' \
	'.head.ref = "release/nightly-20261217-5067542"' \
	'.base.ref = "main"'; do
	backmerge "$backmerge_files"
	jq "$mutation" "$work/pr.json" >"$work/pr-new.json"
	mv "$work/pr-new.json" "$work/pr.json"
	expect_ordinary_review "a back-merge with $mutation"
done
backmerge "$backmerge_files"
jq '.head.repo = {id:2,full_name:"fork/r"}' "$work/pr.json" >"$work/pr-new.json"
mv "$work/pr-new.json" "$work/pr.json"
expect_reject 'a fork head claiming the back-merge author'
grep -F 'a fork PR that changes .github/' "$work/stderr" >/dev/null
# A crafted head: dev's change reverted to main's copy, a dev-only file deleted (also
# when listed only as a rename out of .github/), an edit of its own, a new file, a
# changed mode, and main's older copy where main's tip has since changed it.
for scenario in \
	'dev changed a file, head took main'"'"'s copy:dev:{"workflows/ci.yml":"c","workflows/old.yml":"3","workflows/dev-only.yml":"8"}' \
	'a dev-only file deleted:head:{"workflows/ci.yml":"9","main-added.td":"b"}' \
	'an edit smuggled into the merge:head:{"workflows/ci.yml":"0","workflows/dev-only.yml":"8","main-added.td":"b"}' \
	'a file of its own:head:{"workflows/ci.yml":"9","workflows/dev-only.yml":"8","main-added.td":"b","workflows/evil.yml":"0"}' \
	'main'"'"'s tip changed the copy since:tip:{"workflows/ci.yml":"a","main-added.td":"b"}'; do
	name=${scenario%%:*}
	rest=${scenario#*:}
	backmerge "$backmerge_files"
	case ${rest%%:*} in
	dev) github_tree "$dev_side" 2 "${rest#*:}" ;;
	head) backmerge_head "${rest#*:}" ;;
	tip) github_tree "$main_tip" 4 "${rest#*:}" ;;
	esac
	expect_ordinary_review "a back-merge where $name"
done
backmerge '[{"filename":"docs/dev-only.yml","previous_filename":".github/workflows/dev-only.yml"}]'
backmerge_head '{"workflows/ci.yml":"9","main-added.td":"b"}'
expect_ordinary_review 'a back-merge listing only a rename of a dev-only file out of .github/'
for change in \
	'(.tree[] | select(.path == "workflows/ci.yml")).mode = "100755"' \
	'.truncated = true' \
	'.tree = null'; do
	backmerge "$backmerge_files"
	jq "$change" "$work/tree-fffffffffffffffffffffffffffffffffffffff1.json" >"$work/tree-new.json"
	mv "$work/tree-new.json" "$work/tree-fffffffffffffffffffffffffffffffffffffff1.json"
	expect_ordinary_review "a back-merge whose head .github/ tree has $change"
done
for change in \
	'(.tree[] | select(.path == ".github")).type = "blob"' \
	'.tree += [{path: ".github", mode: "040000", type: "tree", sha: ("f" * 40)}]' \
	'.tree |= map(select(.path != ".github"))'; do
	backmerge "$backmerge_files"
	jq "$change" "$work/tree-eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee1.json" >"$work/tree-new.json"
	mv "$work/tree-new.json" "$work/tree-eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee1.json"
	expect_ordinary_review "a back-merge whose head root tree has $change"
done
for status in ahead diverged; do
	backmerge "$backmerge_files"
	printf '{"status":"%s"}\n' "$status" >"$work/compare-$main_tip...$main_side.json"
	expect_ordinary_review "a back-merge whose main side is $status of main"
	backmerge "$backmerge_files"
	printf '{"status":"%s"}\n' "$status" >"$work/compare-$dev_side...$dev_side.json"
	expect_ordinary_review "a back-merge whose dev side is $status of dev"
done
for parents in \
	'.parents = [.parents[1]]' \
	'.parents += [{sha:"9999999999999999999999999999999999999999"}]' \
	'.parents[0].sha = "dev"' \
	'.parents[1].sha = "main"'; do
	backmerge "$backmerge_files"
	jq "$parents" "$work/commit-$head.json" >"$work/commit-new.json"
	mv "$work/commit-new.json" "$work/commit-$head.json"
	expect_ordinary_review "a back-merge head with $parents"
done
# A failed or malformed read never admits, and it is a fallback, not an API failure.
for missing in "commit-$head" "commit-$dev_side" "commit-$main_side" "commit-$main_tip" "commit-$merge_base" \
	ref-dev ref-main "compare-$dev_side...$dev_side" "compare-$main_tip...$main_side" "compare-$dev_side...$main_side" \
	tree-eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee1 tree-fffffffffffffffffffffffffffffffffffffff5; do
	backmerge "$backmerge_files"
	printf 'not json\n' >"$work/$missing.json"
	expect_ordinary_review "a back-merge when $missing cannot be read"
	grep -F 'back-merge exemption skipped: cannot read' "$work/stderr" >/dev/null
	if grep -F 'api-failure' "$work/stderr" "$work/summary" >/dev/null; then
		printf 'fork gate fixture failed: a back-merge fallback reported an API failure for %s\n' "$missing" >&2
		exit 1
	fi
	approval
	expect_accept "a back-merge when $missing cannot be read, with independent maintainer approval"
done
# Dev has moved, so its tip's .github/ is a read of its own, not the dev side's cache.
for missing in commit-4444444444444444444444444444444444444444 tree-eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee7 tree-fffffffffffffffffffffffffffffffffffffff7; do
	backmerge "$backmerge_files"
	printf '{"ref":"refs/heads/dev","object":{"type":"commit","sha":"%s"}}\n' 4444444444444444444444444444444444444444 >"$work/ref-dev.json"
	printf '{"status":"behind"}\n' >"$work/compare-4444444444444444444444444444444444444444...$dev_side.json"
	github_tree 4444444444444444444444444444444444444444 7 "$dev_github"
	( PR_GATE_POLICY_ONLY=1 PR_GATE_ONCE=1 expect_accept 'a back-merge on a moved dev, before its tip read fails' )
	printf 'not json\n' >"$work/$missing.json"
	expect_ordinary_review "a back-merge on a moved dev when $missing cannot be read"
	grep -F 'back-merge exemption skipped: cannot read' "$work/stderr" >/dev/null
	if grep -F 'api-failure' "$work/stderr" "$work/summary" >/dev/null; then
		printf 'fork gate fixture failed: a moved-dev fallback reported an API failure for %s\n' "$missing" >&2
		exit 1
	fi
done
backmerge "$backmerge_files"
printf '{"status":"diverged"}\n' >"$work/compare-$dev_side...$main_side.json"
expect_ordinary_review 'a back-merge without a merge base'
# A head that moves after the exemption is superseded by the final re-read.
backmerge "$backmerge_files"
( PR_GATE_POLICY_ONLY=1 PR_GATE_ONCE=1 expect_accept 'policy-only back-merge' )
grep -Fx '{"workflow_change_authorized":true}' "$work/stdout" >/dev/null
reads=$(cat "$work/pr-calls")
backmerge "$backmerge_files"
( PR_GATE_POLICY_ONLY=1 PR_GATE_ONCE=1 HEAD_MOVES_AT=$reads expect_reject 'a back-merge whose head moved after the exemption' )
grep -F 'PR head moved' "$work/stderr" >/dev/null
for login in '[bot]' 'dependabot[other]' 'dependabot[bot][bot]' 'dependabot[bot]suffix' 'dependabot bot'; do
	fixture 1 "$docs" "$done_run" success
	jq --arg login "$login" '.user.login = $login' "$work/pr.json" >"$work/pr-new.json"
	mv "$work/pr-new.json" "$work/pr.json"
	expect_reject "malformed bot author login $login"
	grep -F 'invalid PR metadata from API' "$work/stderr" >/dev/null
done

fixture 1 "$docs" "$done_run" success
jq '.mergeable = null' "$work/pr.json" >"$work/pr-new.json"
mv "$work/pr-new.json" "$work/pr.json"
expect_reject 'completed validation while mergeability remains unknown'
grep -F 'PR mergeability is still pending' "$work/stderr" >/dev/null
rm -f "$work/pr-calls"
( MERGEABLE_RESOLVES_AT=4 TEST_GATE_TIMEOUT_SECONDS=10 expect_accept 'completed validation after a later poll resolves mergeability' )
[ "$(cat "$work/pr-calls")" -ge 5 ] || {
	printf 'fork gate fixture failed: mergeability was not checked on a later poll\n' >&2
	exit 1
}
fixture 1 "$docs" "$done_run" success
( MERGEABLE_PENDING_AT=3 expect_reject 'mergeability becomes unknown immediately before accepting validation' )
grep -F 'PR mergeability is still pending' "$work/stderr" >/dev/null

fixture 1 "$docs" "$done_run" failure
expect_reject 'a failed fork-ci gate'
fixture 1 "$docs" "$done_run" skipped
expect_reject 'a skipped fork-ci gate'

# GitHub can list an older cancelled run first when two events create runs in
# the same second. The newest run ID, not response order, owns the verdict.
tied_runs='{"workflow_runs":[{"id":41,"status":"completed","conclusion":"cancelled","display_title":"fork-ci #7","created_at":"2026-10-10T19:05:24Z"},{"id":42,"status":"queued","conclusion":null,"display_title":"fork-ci #7","created_at":"2026-10-10T19:05:24Z"},{"id":99,"status":"completed","conclusion":"success","display_title":"fork-ci #8"}]}'
fixture 1 "$docs" "$tied_runs" success
expect_pending 'newer validation behind a cancelled run with the same timestamp'
jq '.workflow_runs |= reverse' "$work/runs.json" >"$work/runs-new.json"
mv "$work/runs-new.json" "$work/runs.json"
expect_pending 'newer validation regardless of API response order'
jq '(.workflow_runs[] | select(.id == 42)) |= (.status = "completed" | .conclusion = "success")' "$work/runs.json" >"$work/runs-new.json"
mv "$work/runs-new.json" "$work/runs.json"
expect_accept 'newest successful validation with older cancellation and unrelated newer PR'

fixture 1 "$docs" "$tied_runs" failure
printf '{"jobs":[{"name":"validation / ci-required","conclusion":"success"}]}\n' >"$work/jobs-older.json"
jq '(.workflow_runs[] | select(.id == 41 or .id == 42)) |= (.status = "completed" | .conclusion = (if .id == 41 then "success" else "failure" end))' "$work/runs.json" >"$work/runs-new.json"
mv "$work/runs-new.json" "$work/runs.json"
expect_reject 'newer failed validation despite an older successful run'
grep -F 'validation-failure' "$work/summary" >/dev/null

fixture 1 "$docs" '{"workflow_runs":[{"id":42,"status":"completed","display_title":"fork-ci #8"}]}' success
expect_reject 'a passing run that belongs to another PR on the same commit'
fixture 1 "$docs" '{"workflow_runs":[{"id":42,"status":"in_progress","display_title":"fork-ci #7"}]}' success
expect_pending 'an unfinished fork-ci run'
fixture 1 "$docs" '{"workflow_runs":[{"id":42,"status":"queued","display_title":"fork-ci #7"}]}' success
printf '{"jobs":[{"id":1,"name":"validation / done","status":"completed","conclusion":"success"},{"id":2,"name":"validation / running","status":"in_progress","conclusion":null},{"id":3,"name":"validation / queued","status":"queued","conclusion":null}]}\n' >"$work/jobs.json"
expect_pending 'workflow queued while individual jobs are running'
grep -F 'Validation jobs: 1 completed, 1 running, 1 queued (3 total).' "$work/summary" >/dev/null
grep -F 'https://github.com/o/r/actions/runs/42' "$work/summary" >/dev/null
jq '.jobs[0].conclusion="failure"' "$work/jobs.json" >"$work/jobs-new.json"
mv "$work/jobs-new.json" "$work/jobs.json"
expect_pending 'unfinished validation with an already failing job'
grep -F 'validation / done: failure (https://github.com/o/r/actions/runs/42/job/1)' "$work/summary" >/dev/null
fixture 1 "$docs" '{"workflow_runs":[{"id":42,"status":"completed","conclusion":"action_required","display_title":"fork-ci #7"}]}' success
expect_pending 'a fork-ci run awaiting maintainer approval'
fixture 1 "$docs" '{"workflow_runs":[]}' success
expect_pending 'no fork-ci run at all'
jq '.mergeable = false' "$work/pr.json" >"$work/pr-new.json"
mv "$work/pr-new.json" "$work/pr.json"
expect_reject 'a conflicted PR whose validation cannot start'
grep -F 'PR has merge conflicts' "$work/stderr" >/dev/null || {
	printf 'fork gate fixture failed: conflicted PR did not fail immediately\n' >&2
	exit 1
}

fixture 2 '[{"filename":"docs/a.md"},{"filename":".github/workflows/ci-fork.yml"}]' "$done_run" success
expect_reject 'a fork PR that edits a workflow'
fixture 1 '[{"filename":"scripts/x.yml","previous_filename":".github/workflows/ci.yml"}]' "$done_run" success
expect_reject 'a fork PR that renames a workflow away'
fixture 3001 "$docs" "$done_run" success
expect_reject 'a truncated file list'

workflow='[{"filename":".github/workflows/ci-fork.yml"}]'
fixture 1 "$workflow" "$done_run" success
same_repo
bdfl_author
expect_accept 'the pinned BDFL with current maintainer permission and no reviews'
for permission in write maintain; do
	printf '{"user":{"id":991668},"permission":"%s"}\n' "$permission" >"$work/permission.json"
	expect_accept "BDFL with current $permission permission"
done
for permission in read triage none; do
	printf '{"user":{"id":991668},"permission":"%s"}\n' "$permission" >"$work/permission.json"
	expect_reject "BDFL without maintainer permission ($permission)"
done
printf '{"user":{"id":991668},"permission":"admin"}\n' >"$work/permission.json"
( PERMISSION_ERROR=true expect_reject 'BDFL permission API failure' )
rm -f "$work/permission-calls"
( PERMISSION_REMOVED_AT=2 expect_reject 'BDFL permission revoked before validation is accepted' )
[ "$(cat "$work/permission-calls")" -eq 2 ]
rm -f "$work/pr-calls"
( HEAD_MOVES_AT=3 expect_reject 'BDFL head moved while checking current permission' )
[ "$(cat "$work/pr-calls")" -eq 3 ]
printf '{"user":{"id":10},"permission":"admin"}\n' >"$work/permission.json"
expect_reject 'BDFL permission lookup returned another account'
bdfl_author
jq '.user.login = "renamed-owner"' "$work/pr.json" >"$work/pr-new.json"
mv "$work/pr-new.json" "$work/pr.json"
expect_accept 'BDFL identity survives an account rename'
fixture 1 "$workflow" "$done_run" success
same_repo
jq '.user.login = "Dunky13"' "$work/pr.json" >"$work/pr-new.json"
mv "$work/pr-new.json" "$work/pr.json"
expect_reject 'another user copying the BDFL login without the pinned ID'
fixture 1 "$workflow" "$done_run" success
bdfl_author
expect_reject 'BDFL exemption cannot authorize fork-controlled workflows'
fixture 1 "$workflow" "$done_run" failure
same_repo
bdfl_author
expect_reject 'BDFL still needs successful exact-head validation'

fixture 1 "$workflow" "$done_run" success
same_repo
expect_reject 'same-repo workflow edits without independent approval'
approval
expect_accept 'same-repo workflow edits with exact-head independent maintainer approval'
jq '.[0] = [.[0][0] | .user = {id:1,login:"reviewer[bot]",type:"Bot"}]' "$work/reviews.json" >"$work/reviews-new.json"
mv "$work/reviews-new.json" "$work/reviews.json"
expect_reject 'a bot approval without an independent maintainer'
grep -F 'workflow edits require an independent current maintainer approval' "$work/stderr" >/dev/null
bot_review=$(cat "$work/reviews.json")
approval
jq --argjson bot "$bot_review" '.[0] = $bot[0] + .[0]' "$work/reviews.json" >"$work/reviews-new.json"
mv "$work/reviews-new.json" "$work/reviews.json"
expect_accept 'bot review preceding a valid independent maintainer approval'
approval
( REVIEWS_ERROR=true expect_reject 'review API failure despite an approved fixture' )
for permission in admin maintain; do
	printf '{"permission":"%s"}\n' "$permission" >"$work/permission.json"
	expect_accept "current $permission maintainer approval"
done
printf '{"permission":"write"}\n' >"$work/permission.json"
( PERMISSION_ERROR=true expect_reject 'failed collaborator permission lookup' )
for permission in read triage none; do
	printf '{"permission":"%s"}\n' "$permission" >"$work/permission.json"
	expect_reject "reviewer with only $permission permission"
done
printf '{"permission":"write"}\n' >"$work/permission.json"
jq '.[0][0].user = {id:10,login:"author"}' "$work/reviews.json" >"$work/reviews-new.json"
mv "$work/reviews-new.json" "$work/reviews.json"
expect_reject 'PR author self-approval'
approval
jq '.[0][0].commit_id = "older-head"' "$work/reviews.json" >"$work/reviews-new.json"
mv "$work/reviews-new.json" "$work/reviews.json"
expect_reject 'approval of a stale head'
approval
jq '.[0] += [.[0][0] | .id = 21 | .state = "DISMISSED" | .submitted_at = "2026-10-01T00:01:00Z"]' "$work/reviews.json" >"$work/reviews-new.json"
mv "$work/reviews-new.json" "$work/reviews.json"
expect_reject 'latest reviewer state dismissed an earlier approval'
jq '[.[0][0:1], .[0][1:]]' "$work/reviews.json" >"$work/reviews-new.json"
mv "$work/reviews-new.json" "$work/reviews.json"
expect_reject 'latest review on a later API page dismissed an earlier approval'
approval
jq '.head.repo.id = 2' "$work/pr.json" >"$work/pr-new.json"
mv "$work/pr-new.json" "$work/pr.json"
expect_reject 'fork spoofing same-repository name despite a maintainer approval'
fixture 1 "$workflow" "$done_run" success
approval
expect_reject 'approved fork workflow changes'
fixture 1 "$workflow" "$done_run" success
same_repo
approval
( HEAD_MOVES_AT=3 expect_reject 'head moved while checking maintainer approval' )
fixture 1 "$workflow" "$done_run" success
same_repo
approval
( REVIEWS_CHANGE_AT=2 expect_reject 'approval dismissed before the completed gate is accepted' )
fixture 1 "$workflow" "$done_run" success
same_repo
approval
( PERMISSION_REMOVED_AT=2 expect_reject 'collaborator removed while validation ran' )
fixture 1 "$docs" "$done_run" success
( HEAD_MOVES_AT=3 expect_reject 'head moved after checking completed validation jobs' )

# Transport retry boundaries and actionable summaries must fail closed.
for error in 'HTTP 429: Too Many Requests' 'HTTP 503: Service Unavailable' 'dial tcp: i/o timeout'; do
	fixture 1 "$docs" "$done_run" success
	( API_ERROR="$error" API_ERRORS_BEFORE_SUCCESS=2 expect_accept "transient $error" )
	[ "$(cat "$work/api-calls")" -eq 5 ]
done
fixture 1 "$docs" "$done_run" success
( API_ERROR='HTTP 503: Service Unavailable' expect_reject 'exhausted transient retries' )
[ "$(cat "$work/api-calls")" -eq 3 ]
grep -F 'api-failure' "$work/summary" >/dev/null
for error in 'HTTP 403: Forbidden' 'HTTP 404: Not Found' 'unknown API error'; do
	fixture 1 "$docs" "$done_run" success
	( API_ERROR="$error" expect_reject "permanent $error" )
	[ "$(cat "$work/api-calls")" -eq 1 ]
done
fixture 1 "$docs" '{"workflow_runs":[{"id":null,"status":"completed","display_title":"fork-ci #7"}]}' success
expect_reject 'invalid validation run identity'
grep -F 'api-failure' "$work/summary" >/dev/null
fixture 1 "$docs" "$done_run" success
( MALFORMED_API=true expect_reject 'successful HTTP response with non-JSON body' )
[ "$(cat "$work/api-calls")" -eq 1 ]
grep -F 'malformed API response' "$work/stderr" >/dev/null
fixture 1 '[{"filename":null}]' "$done_run" success
expect_reject 'missing changed filename could conceal workflow edits'
grep -F 'api-failure' "$work/summary" >/dev/null
fixture 1 "$docs" "$done_run" success
jq 'del(.user.id)' "$work/pr.json" >"$work/pr-new.json"
mv "$work/pr-new.json" "$work/pr.json"
expect_reject 'syntactically valid but malformed PR metadata'
grep -F 'api-failure' "$work/summary" >/dev/null
fixture 1 "$docs" "$done_run" failure
jq '.jobs += [{id:123,name:"validation / web-go",conclusion:"failure"}]' "$work/jobs.json" >"$work/jobs-new.json"
mv "$work/jobs-new.json" "$work/jobs.json"
expect_reject 'underlying web-go failure'
grep -F 'validation / web-go: failure (https://github.com/o/r/actions/runs/42/job/123)' "$work/summary" >/dev/null
grep -F 'validation-failure' "$work/summary" >/dev/null
fixture 1 "$docs" '{"workflow_runs":[{"id":42,"status":"completed","conclusion":"cancelled","display_title":"fork-ci #7"}]}' cancelled
expect_reject 'cancelled validation'
grep -F 'cancelled' "$work/summary" >/dev/null
fixture 1 "$docs" "$done_run" failure
jq '.jobs += [{id:124,name:"validation / go-race",conclusion:"timed_out"}]' "$work/jobs.json" >"$work/jobs-new.json"
mv "$work/jobs-new.json" "$work/jobs.json"
expect_reject 'upstream timeout behind a failed aggregate'
grep -F 'PR validation gate: timeout' "$work/summary" >/dev/null
fixture 1 "$docs" "$done_run" success
expect_reject 'superseded head summary' fedcba9876543210fedcba9876543210fedcba98
grep -F 'superseded' "$work/summary" >/dev/null
fixture 1 "$workflow" "$done_run" success
same_repo
expect_reject 'policy refusal summary'
grep -F 'policy-refusal' "$work/summary" >/dev/null

# The event-driven controller distinguishes unfinished validation from failure.
# Trap every sleep: pending decisions must release their runner immediately,
# even when the legacy timeout is zero or the queue takes hours.
cat >"$work/bin/sleep" <<'EOF'
#!/bin/sh
printf 'unexpected sleep\n' >>"$FIXTURES/sleeps"
exit 1
EOF
chmod +x "$work/bin/sleep"
export PR_GATE_ONCE=1
expect_once_pending() {
	result=0
	gate || result=$?
	[ "$result" -eq 75 ] || {
		printf 'one-shot gate returned %s for %s: %s\n' "$result" "$1" "$(cat "$work/stderr")" >&2
		exit 1
	}
	grep -F 'PR validation gate [pending]' "$work/stderr" >/dev/null
	[ ! -f "$work/sleeps" ] || { printf 'one-shot gate slept\n' >&2; exit 1; }
}
for state in queued in_progress waiting pending requested; do
	fixture 1 "$docs" "{\"workflow_runs\":[{\"id\":42,\"status\":\"$state\",\"display_title\":\"fork-ci #7\"}]}" success
	expect_once_pending "$state validation"
done
fixture 1 "$docs" '{"workflow_runs":[]}' success
expect_once_pending 'validation not yet created'
fixture 1 "$docs" '{"workflow_runs":[{"id":42,"status":"completed","conclusion":"action_required","display_title":"fork-ci #7"}]}' success
expect_once_pending 'validation awaiting approval'
fixture 1 "$docs" "$done_run" success
jq '.mergeable = null' "$work/pr.json" >"$work/pr-new.json"
mv "$work/pr-new.json" "$work/pr.json"
expect_once_pending 'mergeability still being calculated'
fixture 1 "$docs" "$done_run" success
expect_accept 'completed validation in one-shot mode'
fixture 1 "$docs" "$done_run" failure
result=0
gate || result=$?
[ "$result" -eq 1 ] || { printf 'one-shot failure was not a refusal\n' >&2; exit 1; }
fixture 1 "$workflow" "$done_run" success
same_repo
result=0
gate || result=$?
[ "$result" -eq 1 ] || { printf 'one-shot mode bypassed workflow approval\n' >&2; exit 1; }
export PR_GATE_POLICY_ONLY=1
fixture 1 "$docs" '{"workflow_runs":[]}' failure
expect_policy_stdout 'policy-only verification does not trust or wait for validation results' '{"workflow_change_authorized":false}'
fixture 1 "$workflow" '{"workflow_runs":[]}' success
same_repo
expect_reject 'policy-only verification retains workflow authority'
expect_policy_silent
approval
expect_policy_stdout 'policy-only workflow authority is independent of result publication' '{"workflow_change_authorized":true}'
# Run the canonical verifier for both authority paths. The retained final read
# must reject movement after the permission lookup, with no cached authority
# across the controller's separate verifier invocations.
for authority in bdfl reviewer; do
	fixture 1 "$workflow" '{"workflow_runs":[]}' success
	same_repo
	if [ "$authority" = bdfl ]; then bdfl_author; else approval; fi
	expect_policy_stdout "policy-only $authority workflow authority" '{"workflow_change_authorized":true}'
	[ "$(cat "$work/pr-calls")" -eq 3 ] || {
		printf 'fork gate fixture failed: policy-only %s must use one final post-authority PR read, got %s PR reads\n' "$authority" "$(cat "$work/pr-calls")" >&2
		exit 1
	}
	( PERMISSION_REMOVED_AT=2 expect_reject "policy-only $authority permission revoked between verifier invocations" )
	expect_policy_silent
	fixture 1 "$workflow" '{"workflow_runs":[]}' success
	same_repo
	if [ "$authority" = bdfl ]; then bdfl_author; else approval; fi
	( HEAD_MOVES_AFTER_PERMISSION=true expect_reject "policy-only $authority head moved after authority lookup" )
	grep -F 'PR head moved' "$work/stderr" >/dev/null
	[ "$(cat "$work/permission-calls")" -eq 1 ]
	[ "$(cat "$work/pr-calls")" -eq 3 ]
	expect_policy_silent
	# Legacy polling keeps its helper's post-authority reads, including the
	# second authority proof just before completed validation is accepted.
	fixture 1 "$workflow" "$done_run" success
	same_repo
	if [ "$authority" = bdfl ]; then bdfl_author; else approval; fi
	( PR_GATE_POLICY_ONLY=0 PR_GATE_ONCE=0 HEAD_MOVES_AT=6 expect_reject "legacy $authority head moved after final authority lookup" )
	grep -F 'PR head moved' "$work/stderr" >/dev/null
	[ "$(cat "$work/permission-calls")" -eq 2 ]
	[ "$(cat "$work/pr-calls")" -eq 6 ]
done
fixture 1 "$workflow" '{"workflow_runs":[]}' success
same_repo
approval
expect_policy_stdout 'initial independent policy-only approval' '{"workflow_change_authorized":true}'
( REVIEWS_CHANGE_AT=2 expect_reject 'policy-only approval dismissed between verifier invocations' )
expect_policy_silent
fixture 1 "$docs" '{"workflow_runs":[]}' success
jq '.mergeable = null' "$work/pr.json" >"$work/pr-new.json"
mv "$work/pr-new.json" "$work/pr.json"
expect_policy_stdout 'policy-only authority is independent of asynchronous mergeability' '{"workflow_change_authorized":false}'
expect_reject 'policy-only superseded head' fedcba9876543210fedcba9876543210fedcba98
expect_policy_silent

# A layer of a stack on dev is judged over dev-tip...head, which carries the lower
# layers. Its own file list (pulls/N/files) starts at the layer below and would hide
# a lower layer's .github edit. The publisher names the tip in PR_GATE_FILES_BASE.
tip=dddddddddddddddddddddddddddddddddddddddd
compare() { printf '{"status":"%s","files":%s}\n' "$1" "$2" >"$work/compare.json"; }
lower='[{"filename":".github/workflows/lower.yml"},{"filename":"docs/site/index.mdx"}]'
export PR_GATE_FILES_BASE=$tip
fixture 1 "$docs" '{"workflow_runs":[]}' success
same_repo
compare ahead "$docs"
expect_policy_stdout 'a stacked layer whose dev range is docs only' '{"workflow_change_authorized":false}'
compare ahead "$lower"
expect_reject 'a lower layer .github edit that only the dev range lists'
grep -F 'workflow edits require an independent current maintainer approval' "$work/stderr" >/dev/null
expect_policy_silent
approval
expect_policy_stdout 'a lower layer .github edit with independent approval' '{"workflow_change_authorized":true}'
fixture 1 "$docs" '{"workflow_runs":[]}' success
same_repo
bdfl_author
compare ahead "$lower"
expect_policy_stdout 'the BDFL exemption on a stacked layer' '{"workflow_change_authorized":true}'
fixture 1 "$docs" '{"workflow_runs":[]}' success
same_repo
compare diverged "$docs"
expect_accept 'a diverged dev range, as any PR on a moved dev has'
compare identical '[]'
expect_accept 'an identical dev range'
jq -n '[range(0; 300) | {filename: "docs/f\(.).md"}]' >"$work/many.json"
compare ahead "$(cat "$work/many.json")"
expect_reject 'a dev range at the compare file limit'
compare ahead "$(jq -c '.[1:]' "$work/many.json")"
expect_accept 'a dev range just under the compare file limit'
compare behind "$docs"
expect_reject 'a dev range whose compare is behind'
printf '{"status":"ahead"}\n' >"$work/compare.json"
expect_reject 'a compare without a file list'
printf '{"status":"ahead","files":null}\n' >"$work/compare.json"
expect_reject 'a compare with a null file list'
printf '{"status":"ahead","files":"x"}\n' >"$work/compare.json"
expect_reject 'a compare with a malformed file list'
compare ahead '[{"filename":""}]'
expect_reject 'a compare entry without a file name'
compare ahead "$docs"
( PR_GATE_FILES_BASE=main expect_reject 'a non-SHA stacked file-list base' )
( PR_GATE_FILES_BASE=DDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDD expect_reject 'an upper-case stacked file-list base' )
unset PR_GATE_FILES_BASE
# Without the base, a PR is judged by its own file list, unchanged.
fixture 1 "$docs" '{"workflow_runs":[]}' success
same_repo
expect_policy_stdout 'a direct PR keeps the pulls files list' '{"workflow_change_authorized":false}'

unset PR_GATE_ONCE PR_GATE_POLICY_ONLY

printf 'PR gate fixture: exact-head validation, independent workflow authority, and runner-free pending decisions\n'
