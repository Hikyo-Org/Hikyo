#!/usr/bin/env bash
# In a merge group, run only the immutable base's copy, alongside its classifier
# and registry. A dev push (DEVELOPMENT=true) runs its own merged copy.
# It narrows docs/site changes, and in a merge group a nightly promotion whose
# exact tree already passed complete ci-dev, and the race detector for a change to
# CI files, scripts and docs. Other backend impact is advisory.
set -euo pipefail

tools_dir=$(CDPATH='' cd -- "$(dirname "$0")" && pwd)
classifier="$tools_dir/classify-changed-paths.sh"
registry=${CI_JOB_REGISTRY:-$tools_dir/ci-job-registry.json}
full=$(CI_JOB_REGISTRY="$registry" bash "$classifier" --all)
# The plan's race means every package. race_packages lists the import paths to race
# in a plan without it.
emit() {
	jq -cn --arg mode "$1" --arg reason "$2" --argjson plan "$3" --argjson race "${4:-[]}" \
		'{mode: $mode, reason: $reason, plan: $plan, race_packages: $race}'
}
fallback() { emit full "$1" "$full"; exit 0; }

# Prints the commit of the last complete green ci-dev run before this one. A run
# can cover several merges, so the previous commit proves nothing. The newest
# earlier verdict must be green, or a docs-only run would hide a red dev.
dev_base() {
	local runs run attempt sha conclusion core
	# shortcut: one page of runs, so 30 pushes without a complete run plan a full one.
	runs=$(gh api "repos/$GITHUB_REPOSITORY/actions/workflows/ci-dev.yml/runs?branch=dev&event=push&per_page=30" \
		--jq ".workflow_runs[] | select(.id < $GITHUB_RUN_ID) | \"\(.id) \(.run_attempt) \(.head_sha) \(.conclusion)\"") || return 1
	while read -r run attempt sha conclusion; do
		# Superseded, so without a verdict: its changes stay in the compared range.
		# A cancelled rerun can hide an earlier red attempt.
		[[ $conclusion != cancelled || $attempt != 1 ]] || continue
		[[ $conclusion = success ]] || return 1
		# A narrowed run is green without test_core. Only a complete one is a base.
		# GitHub answers 502 when some reruns list 100 jobs at once, so page by 50.
		core=$(gh api "repos/$GITHUB_REPOSITORY/actions/runs/$run/attempts/$attempt/jobs?per_page=50" \
			--jq '.jobs[] | select(.name == "validation / test_core") | .conclusion' --paginate) || return 1
		case "$core" in
		success) printf '%s\n' "$sha"; return ;;
		skipped) ;;
		*) return 1 ;;
		esac
	done <<<"$runs"
	return 1
}

[[ ${GITHUB_REPOSITORY:-} =~ ^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$ ]] ||
	fallback 'Missing repository identity.'
if [[ ${DEVELOPMENT:-} = true ]]; then
	[[ ${GITHUB_EVENT_NAME:-} = push && ${GITHUB_REF:-} = refs/heads/dev && ${GITHUB_RUN_ID:-} =~ ^[1-9][0-9]*$ ]] ||
		fallback 'Unsupported dev push context.'
	BASE_SHA=$(dev_base) || fallback 'The last dev verdict is not green, no complete green run was found, or the runs could not be read.'
fi
[[ ${BASE_SHA:-} =~ ^[0-9a-f]{40}$ && ${SOURCE_REVISION:-} =~ ^[0-9a-f]{40}$ ]] ||
	fallback 'Missing immutable base or candidate identity.'
if [[ ${DEVELOPMENT:-} = true ]]; then
	git merge-base --is-ancestor "$BASE_SHA" "$SOURCE_REVISION" ||
		fallback 'The last complete dev run is not an ancestor of this push.'
else
	[[ ${GITHUB_REF:-} =~ ^refs/heads/gh-readonly-queue/main/pr-([1-9][0-9]*)-([0-9a-f]{40})$ ]] ||
		fallback 'Unsupported queue topology.'
	pr=${BASH_REMATCH[1]}
	[[ ${BASH_REMATCH[2]} = "$BASE_SHA" ]] || fallback 'Queue branch base differs from the event base.'
	parents=$(git show -s --format=%P "$SOURCE_REVISION")
	[[ $parents =~ ^$BASE_SHA\ ([0-9a-f]{40})$ ]] || fallback 'Queue candidate is not a single PR on its event base.'
	pr_head=${BASH_REMATCH[1]}
fi
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# GitHub answers a read with 502 now and then. The gate repeats the plan at the end
# of the run, so one such answer would fail a healthy merge group.
github() {
	local answer
	answer=$(gh api "$@") || { sleep 3; answer=$(gh api "$@"); } || return 1
	printf '%s\n' "$answer"
}

no_reuse() { echo "No reuse of a dev proof: $1" >&2; return 1; }

# A nightly promotion of a dev commit whose tree is the candidate's runs what that
# commit's ci-dev push run did not prove, and scans the shipped binary again
# (docs/adr/ci-coverage-cuts.md, cut 7). Sets dev_run. Any doubt, including an API error, returns nonzero and
# keeps the full plan. The PR read authenticates the promotion App by its
# immutable user ID. The base's own source-proof authenticates the run and
# requires the definitions that plan, schedule and check the graph to match the base.
promotion_proved() {
	local tree head_tree proof
	tree=$(git rev-parse --verify "$SOURCE_REVISION^{tree}") || return 1
	head_tree=$(git rev-parse --verify "$pr_head^{tree}") || return 1
	[[ $tree = "$head_tree" ]] || { no_reuse 'the candidate tree differs from the PR head.'; return; }
	github "repos/$GITHUB_REPOSITORY/pulls/$pr" >"$work/promotion.json" || return 1
	jq -e --argjson number "$pr" --arg repo "$GITHUB_REPOSITORY" --arg head "$pr_head" \
		--arg id "${GITHUB_REPOSITORY_ID:-}" '
		.number == $number and .state == "open" and
		.base.ref == "main" and .base.repo.full_name == $repo and (.base.repo.id | tostring) == $id and
		.head.sha == $head and .head.repo.id == .base.repo.id and
		(.head.ref | test("^release/nightly-[0-9]{8}-" + $head[0:7] + "$")) and
		.user.id == 320493937 and .user.type == "Bot" and
		(.labels | type == "array") and
		all(.labels[]; (.name | type == "string") and .name != "ci:full")
	' "$work/promotion.json" >/dev/null || { no_reuse "not the nightly App's promotion of this head, or labelled ci:full."; return; }
	# Nightly and stable prove the landed commit with its own source-proof, which also
	# requires the queue's caller to be unchanged. If either differs, that proof could
	# refuse what this one accepts.
	git diff --quiet "$BASE_SHA" "$SOURCE_REVISION" -- .github/workflows/ci-merge-group.yml \
		'scripts/ci/source-proof/*.go' ':!*_test.go' ||
		{ no_reuse 'ci-merge-group.yml or source-proof differs from the queue base.'; return; }
	mkdir "$work/base" || return 1
	# Not a pipe: tar may stop reading at the end marker and fail git archive.
	git archive -o "$work/base.tar" "$BASE_SHA" go.mod go.sum internal/jsonwire scripts/ci/source-proof || return 1
	tar -xf "$work/base.tar" -C "$work/base" || return 1
	# The verifier imports only the standard library and this module.
	proof=$(GOPROXY=off go -C "$work/base" run ./scripts/ci/source-proof \
		--repository "$GITHUB_REPOSITORY" --mode dev --commit "$pr_head" --authority-commit "$BASE_SHA") || return 1
	dev_run=$(jq -er '.run_id' <<<"$proof")
}
if [[ ${DEVELOPMENT:-} != true ]] && promotion_proved; then
	plan=$(jq -ce 'with_entries(.value = (.key | IN("race", "supply-chain-checks", "web-go")))' <<<"$full")
	emit promotion "Dev commit $pr_head has this exact tree and passed complete ci-dev run $dev_run; race, the merge-group-only checks and web-go with its vulnerability scan remain required." "$plan"
	exit 0
fi

# Authorship comes from GitHub, never the rerun actor or git author headers.
# API failure, a changed PR head, force-full label or ambiguous metadata all
# retain the full suite. The required gate independently repeats this plan.
contributor_pr() {
	local metadata
	metadata=$(github "repos/$GITHUB_REPOSITORY/pulls/$pr") || return 1
	jq -e --argjson number "$pr" --arg repo "$GITHUB_REPOSITORY" --arg head "$pr_head" '
		.number == $number and .state == "open" and
		.base.ref == "main" and .base.repo.full_name == $repo and
		.head.sha == $head and (.head.repo.id | type == "number" and . > 0) and
		(.head.ref | type == "string" and length > 0 and (startswith("release/") | not)) and
		(.user.id | type == "number" and . > 0) and .user.type == "User" and
		(.user.login | type == "string" and length > 0) and .user.login != "dependabot[bot]" and
		(.labels | type == "array") and
		all(.labels[]; (.name | type == "string") and .name != "ci:full")
	' <<<"$metadata" >/dev/null
}

# Succeeds when BASE..REV changes only CI files, scripts and docs, and none of the
# files that decide what a merge group runs, set up its race shards or make source
# proof. Returns 1 for any other change and 2 when git cannot tell.
ci_only() {
	local path
	git diff --no-renames --name-only -z "$1" "$2" >"$work/ci-paths" || return 2
	while IFS= read -r -d '' path; do
		case "$path" in
			.github/workflows/ci.yml | .github/workflows/ci-merge-group.yml | .github/workflows/ci-main.yml | \
				.github/workflows/floor-bench.yml | \
				scripts/ci/ci-job-registry.json | scripts/ci/check-required-jobs.sh | \
				scripts/ci/classify-changed-paths.sh | scripts/ci/plan-merge-group.sh | \
				scripts/ci/go-affected-packages.sh | scripts/ci/test-race-packages.sh | \
				scripts/ci/test-core-packages.sh | scripts/ci/analysis-shards-go/* | \
				scripts/ci/source-proof/* | scripts/release/prepare-image-root.sh) return 1 ;;
			scripts/ci/start-ci-postgres.sh | scripts/ci/start-old-postgres.sh | \
				scripts/ci/configure-docker-mirror.sh | scripts/ci/docker-bounded.sh | \
				scripts/ci/export-runner-cache-abi.sh | scripts/ci/prepare-go-cache-disk.sh) return 1 ;;
			*/package.json | */*lock* | */pnpm-workspace.yaml | scripts/ci/go-tool-modules.txt) return 1 ;;
			.github/* | scripts/* | docs/*) ;;
			*/*) return 1 ;;
			*.md) ;;
			*) return 1 ;;
		esac
	done <"$work/ci-paths"
}

full_race() { echo "Race stays full: $1" >&2; return 1; }

# A change that reaches only packages under scripts/ keeps every test, but runs the
# race detector for those packages alone (docs/adr/ci-coverage-cuts.md, cut 8). The
# other packages were raced by an earlier queue run with the same Go code and embedded
# files, so the base needs a green one that ran tests. source-proof follows that chain
# back over at most 5 narrowed runs, so one of the last 5 commits must have needed a
# full one. Sets race_packages. Any doubt returns nonzero.
affected_only() {
	local commit status anchored='' run red jobs module
	[[ ${DEVELOPMENT:-} != true ]] || return 1
	ci_only "$BASE_SHA" "$SOURCE_REVISION" ||
		{ full_race 'the change reaches beyond scripts, CI files and docs, or changes what CI runs.'; return; }
	for commit in $(git rev-list --first-parent -n 5 "$BASE_SHA"); do
		status=0
		ci_only "$commit^1" "$commit" || status=$?
		[[ $status != 2 ]] || return 1
		[[ $status = 0 ]] || { anchored=true; break; }
	done
	[[ $anchored ]] || { full_race 'the last 5 main commits changed only scripts, CI files and docs.'; return; }
	contributor_pr || { full_race 'a bot, release or ci:full pull request, or unreadable metadata.'; return; }
	run=$(github "repos/$GITHUB_REPOSITORY/actions/workflows/ci-merge-group.yml/runs?head_sha=$BASE_SHA&event=merge_group&per_page=1" \
		--jq '.workflow_runs[0] | select(.conclusion == "success") | .id') || return 1
	[[ $run =~ ^[1-9][0-9]*$ ]] || { full_race "the queue base's newest queue run is not green."; return; }
	# source-proof takes the base's newest full run, so a red ci-main counts against it.
	# So does an unfinished one, but it is ignored here: a run that starts or turns green
	# while the merge group runs would make the two planning jobs differ and fail the group.
	red=$(github "repos/$GITHUB_REPOSITORY/actions/workflows/ci-main.yml/runs?head_sha=$BASE_SHA&status=completed&per_page=1" \
		--jq '.workflow_runs[0].conclusion // "success" | select(. != "success")') || return 1
	[[ -z $red ]] || { full_race "ci-main on the queue base ended as $red."; return; }
	# A docs-only run is green too, but ran neither.
	jobs=$(github "repos/$GITHUB_REPOSITORY/actions/runs/$run/jobs?per_page=50" --paginate \
		--jq '.jobs[] | select(.conclusion == "success") | .name') || return 1
	grep -qxE 'validation / (test_core|race shard \(0\))' <<<"$jobs" || { full_race "the queue base's run $run ran no tests."; return; }
	git show "$BASE_SHA:scripts/ci/go-affected-packages.sh" >"$work/selector.sh" || return 1
	sh "$work/selector.sh" "$BASE_SHA" "$SOURCE_REVISION" >"$work/affected" ||
		{ full_race 'the package selector failed.'; return; }
	module=$(go list -m) || return 1
	race_packages=$(jq -Rsce --arg scripts "$module/scripts/" \
		'split("\n")[:-1] | if all(.[]; startswith($scripts)) then . else error("a product package is affected") end' "$work/affected")
}

# Every path beyond the docs rule ends here.
not_docs() {
	if affected_only; then
		plan=$(jq -ce '.race = false' <<<"$full")
		emit affected "Only CI files, scripts and docs changed. Every test runs without the race detector, which covers only the packages whose code or embedded files the change reaches: $(jq length <<<"$race_packages")." "$plan" "$race_packages"
		exit 0
	fi
	fallback "$1"
}

paths_file="$work/paths"
git diff --no-renames --name-only -z "$BASE_SHA" "$SOURCE_REVISION" >"$paths_file"
paths=()
while IFS= read -r -d '' path; do
	[[ $path != *$'\n'* && $path != *$'\r'* ]] || fallback 'Unsupported path encoding.'
	# File extensions alone are not an ownership boundary. Images or fixtures
	# outside the documentation tree can be embedded in the application.
	case "$path" in
		*/package.json | */*lock* | */pnpm-workspace.yaml | *.go | *.sql)
			not_docs 'Dependencies or backend inputs require full validation.' ;;
		README.md | CONTRIBUTING.md | GOVERNANCE.md | SECURITY.md | SUPPORT.md | TRADEMARK.md | \
			docs/site/* | docs/assets/* | docs/*.md | docs/*.mdx | docs/*.txt | docs/*.html) ;;
		*) not_docs 'Changes extend beyond the docs and landing-page boundary.' ;;
	esac
	entry=$(git ls-tree "$SOURCE_REVISION" -- "$path")
	[[ -n $entry ]] || not_docs 'A test can require a deleted or renamed document.'
	[[ $entry = '100644 blob '* || $entry = '100755 blob '* ]] ||
		not_docs 'Special file modes require full validation.'
	paths+=("$path")
done <"$paths_file"
[[ ${#paths[@]} -gt 0 ]] || fallback 'Empty change set requires full validation.'
plan=$(printf '%s\n' "${paths[@]}" | CI_JOB_REGISTRY="$registry" bash "$classifier" --files)
jq -e '.docs == true and all(to_entries[]; .value == (.key == "docs"))' <<<"$plan" >/dev/null ||
	not_docs 'The trusted classifier selected shared or non-docs domains.'

if [[ ${DEVELOPMENT:-} = true ]]; then
	emit docs "Only docs and landing-page paths changed since the complete green dev run on $BASE_SHA." "$plan"
	exit 0
fi

contributor_pr || fallback 'PR metadata is unavailable or uncertain, its head changed, or a bot or ci:full asked for the full suite.'
emit docs 'Only docs and landing-page paths changed; site verification remains required.' "$plan"
