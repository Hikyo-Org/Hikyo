#!/bin/sh
# Trusted merge gate for untrusted pull-request validation (#813). trusted-ci runs this from
# the base branch under pull_request_target; it never checks out or executes PR
# code. The fork's validation ran untrusted under pull_request (ci-fork.yml),
# from YAML in the PR's merge ref. Accept that result only when:
#   1. the PR head is still HEAD_SHA (a newer push gets its own gate),
#   2. .github/ is untouched, or a same-repository PR has an independent,
#      currently authorized maintainer's latest approval on this exact head,
#      or is authored by the pinned BDFL who still has maintainer permission,
#      or is a nightly promotion of a PR merge result on protected dev,
#      or is the release app's main-to-dev back-merge whose .github/ tree keeps
#      dev's copies and takes only main's copies that main's current tip still has,
#   3. fork-ci's latest run for this PR (run title "fork-ci #N") and HEAD_SHA
#      completed, and its aggregate gate ("validation / ci-required")
#      succeeded. Another PR sharing the commit may target a different base,
#      so a run is never borrowed across PRs.
# Anything else fails closed.
set -eu

: "${GH_REPO:?}" "${PR_NUMBER:?}" "${HEAD_SHA:?}"
timeout_seconds=${FORK_GATE_TIMEOUT_SECONDS:-5400}
poll_seconds=${FORK_GATE_POLL_SECONDS:-30}
# Completion-driven controllers assess once and keep the required check pending
# while validation runs. Existing trusted bases retain their polling behavior.
gate_once=${PR_GATE_ONCE:-0}
gate_job='validation / ci-required'
# Repository policy, loaded from the trusted base, never from PR input or env.
# Dunky13's immutable GitHub user ID survives account renames.
bdfl_author_id=991668
# hikyo-nightly-release[bot]'s immutable user ID, the only nightly promotion author.
promotion_author_id=320493937

# Retries apply only to read-only API transport failures. Policy checks and
# malformed responses are never retried or turned into acceptance.
api_work=$(mktemp -d "${TMPDIR:-/tmp}/hikyo-fork-api.XXXXXX")
trap 'rm -rf "$api_work"' EXIT HUP INT TERM
run_url=

summary() {
	[ -n "${GITHUB_STEP_SUMMARY:-}" ] || return 0
	printf '%s\n' "$1" >>"$GITHUB_STEP_SUMMARY"
}

fail() {
	category=${2:-policy-refusal}
	printf 'PR validation gate [%s]: %s\n' "$category" "$1" >&2
	summary "### PR validation gate: $category"
	summary "$1"
	[ -z "$run_url" ] || summary "Validation run: $run_url"
	exit 1
}

pending() {
	printf 'PR validation gate [pending]: %s\n' "$1" >&2
	summary '### PR validation gate: pending'
	summary "$1"
	summary "Exact head: $HEAD_SHA"
	[ -z "$run_url" ] || summary "Validation run: $run_url"
	exit 75
}

# gh supports --paginate and --slurp but not --slurp with --jq. Keep the
# transport and JSON filtering separate, and require actual JSON even when an
# HTTP proxy returns a successful HTML/text response.
gh_read() (
	filter=.
	url=$1
	shift
	paginate=false
	slurp=false
	while [ "$#" -gt 0 ]; do
		case "$1" in
			--paginate) paginate=true ;;
			--slurp) slurp=true ;;
			--jq) filter=$2; shift ;;
			*) fail 'unsupported read-only API option' api-failure ;;
		esac
		shift
	done
	set -- api "$url"
	[ "$paginate" = false ] || set -- "$@" --paginate
	[ "$slurp" = false ] || set -- "$@" --slurp
	attempt=1
	while :; do
		if gh "$@" >"$api_work/body" 2>"$api_work/error"; then
			# jq empty accepts an empty stream; require at least one JSON value.
			jq -e -s 'length > 0' "$api_work/body" >/dev/null 2>&1 ||
				fail "malformed API response from $url" api-failure
			jq -r "$filter" "$api_work/body" ||
				fail "invalid API data from $url" api-failure
			exit 0
		fi
		# HTTP codes from gh and specific network transport failures only.
		if [ "$attempt" -ge 3 ] || ! grep -Ei 'HTTP (429|5[0-9][0-9])|dial tcp|TLS handshake timeout|connection reset|i/o timeout|unexpected EOF|temporary failure in name resolution' "$api_work/error" >/dev/null; then
			fail "read-only API request failed for $url (attempt $attempt)" api-failure
		fi
		printf 'PR validation gate: retrying transient API failure (%s/3) for %s\n' "$attempt" "$url" >&2
		sleep "${FORK_GATE_API_RETRY_SECONDS:-2}"
		attempt=$((attempt + 1))
	done
)

# GitHub can report the workflow as queued while individual jobs are already
# running. At the deadline show actual job progress and any root failures.
report_run_progress() {
	[ -n "$run_url" ] || return 0
	progress_jobs=$(gh_read "repos/$GH_REPO/actions/runs/$run_id/jobs?filter=latest&per_page=100" --paginate) ||
		fail 'cannot read validation progress at the deadline' api-failure
	printf '%s\n' "$progress_jobs" | jq -e -s 'all(.[]; (.jobs | type) == "array")' >/dev/null ||
		fail 'invalid validation progress response' api-failure
	progress=$(printf '%s\n' "$progress_jobs" | jq -rs '
		[.[] | .jobs[]] as $jobs |
		"Validation jobs: \([$jobs[] | select(.status == "completed")] | length) completed, \([$jobs[] | select(.status == "in_progress")] | length) running, \([$jobs[] | select(.status == "queued" or .status == "waiting" or .status == "pending" or .status == "requested")] | length) queued (\($jobs | length) total)."')
	printf '%s\n' "$progress" >&2
	summary "$progress"
	progress_roots=$(printf '%s\n' "$progress_jobs" | jq -r --arg gate "$gate_job" --arg url "$run_url" '
		.jobs[] | select(.name != $gate and (.conclusion == "failure" or .conclusion == "timed_out" or .conclusion == "startup_failure")) |
		"- \(.name): \(.conclusion) (\($url)/job/\(.id))"')
	[ -z "$progress_roots" ] || { printf '%s\n' "$progress_roots" >&2; summary "Failing validation jobs:"; summary "$progress_roots"; }
}

check_current_pr() {
	pr=$(gh_read "repos/$GH_REPO/pulls/$PR_NUMBER" --jq '[.head.sha, (.changed_files | tostring),
		(if .head.repo.id != null and .head.repo.id == .base.repo.id and .head.repo.full_name == .base.repo.full_name then .head.repo.full_name else "fork" end),
		.user.login, (.user.id | tostring), (.mergeable | tostring)] | join(" ")') || fail 'cannot read current PR metadata' api-failure
	current_head=${pr%% *}
	printf '%s\n' "$pr" | grep -Eq '^[0-9a-f]{40} [0-9]+ [^ ]+ [a-zA-Z0-9-]+(\[bot\])? [0-9]+ (true|false|null)$' ||
		fail 'invalid PR metadata from API' api-failure
	[ "$current_head" = "$HEAD_SHA" ] ||
		fail "PR head moved from $HEAD_SHA to $current_head; the newer run decides" superseded
	fields=${pr#* }
	changed_files=${fields%% *}
	fields=${fields#* }
	head_repository=${fields%% *}
	fields=${fields#* }
	pr_author=${fields%% *}
	fields=${fields#* }
	pr_author_id=${fields%% *}
	mergeable=${fields#* }
	# pull_request validation cannot start while GitHub reports conflicts.
	# null means GitHub is still computing mergeability; keep polling then.
	[ "$mergeable" != false ] ||
		fail 'PR has merge conflicts; resolve them before pull_request validation can start' merge-conflict
}

# A promotion needs no second review when its head is the merge result of a PR merged
# into protected dev, because that PR passed this same check at dev admission. Only the
# release app can write release/nightly-* branches, so the head cannot be swapped. The
# gate's token cannot read bypass actors, so activation owns that part. Any unmet
# condition keeps the ordinary review requirement.
promotion_already_reviewed() {
	[ "$pr_author_id" = "$promotion_author_id" ] || return 1
	refs=$(gh_read "repos/$GH_REPO/pulls/$PR_NUMBER" --jq '[.head.ref, .base.ref] | join(" ")') ||
		fail 'cannot read promotion refs' api-failure
	printf '%s\n' "$refs" | grep -Eq '^release/nightly-[0-9]{8}-[0-9a-f]{7} main$' || return 1
	head_ref=${refs%% *}
	guarded=$(gh_read "repos/$GH_REPO/rules/branches/release%2F${head_ref#release/}" \
		--jq '[.[].type] | (index("creation") != null) and (index("update") != null)') ||
		fail 'cannot verify promotion branch protection' api-failure
	[ "$guarded" = true ] || return 1
	# shellcheck disable=SC2016 # jq variables, not shell ones.
	dev_protected=$(gh_read "repos/$GH_REPO/rules/branches/dev" --jq '
		[.[].type] as $types |
		[.[] | select(.type == "required_status_checks") | .parameters.required_status_checks[]] as $checks |
		($types | index("pull_request") != null) and ($types | index("non_fast_forward") != null) and
		($types | index("deletion") != null) and
		any($checks[]; .context == "ci-dev-required" and .integration_id == 15368)') ||
		fail 'cannot verify dev protection' api-failure
	[ "$dev_protected" = true ] || return 1
	# A green tip merged recently. commits/{sha}/pulls can omit merged PRs for commits
	# off the default branch. An older head falls back to the ordinary review.
	merged=$(gh_read "repos/$GH_REPO/pulls?state=closed&base=dev&sort=updated&direction=desc&per_page=100" \
		--jq "[.[] | select(.base.ref == \"dev\" and .base.repo.full_name == \"$GH_REPO\" and .merged_at != null and .merge_commit_sha == \"$HEAD_SHA\")] | length") ||
		fail 'cannot read the dev pull request that merged the promotion head' api-failure
	case "$merged" in '' | 0 | *[!0-9]*) return 1 ;; esac
}

# The back-merge exemption only ever withholds admission, so its failed reads are a
# fallback to the ordinary review, not a gate failure: keep them out of the verdict.
exemption_read() (
	GITHUB_STEP_SUMMARY=
	gh_read "$@" 2>/dev/null && exit 0
	printf 'PR validation gate: back-merge exemption skipped: cannot read %s\n' "$1" >&2
	exit 1
)

# Writes $api_work/entries-$1: a JSON object of every non-tree entry under .github/
# at commit $1, keyed by path, valued "<mode> <sha>". Trees are implied by their files.
github_entries() {
	[ ! -f "$api_work/entries-$1" ] || return 0
	tree=$(exemption_read "repos/$GH_REPO/git/commits/$1" --jq '.tree.sha') || return 1
	printf '%s\n' "$tree" | grep -Eq '^[0-9a-f]{40}$' || return 1
	sub=$(exemption_read "repos/$GH_REPO/git/trees/$tree" --jq '
		if .truncated != false or (.tree | type) != "array" then error("incomplete root tree") else
		[.tree[] | select(.path == ".github")] | if length == 0 then "absent"
		elif length == 1 and .[0].type == "tree" then .[0].sha else error("unexpected .github entry") end end') || return 1
	if [ "$sub" = absent ]; then
		printf '{}\n' >"$api_work/entries-$1"
		return 0
	fi
	printf '%s\n' "$sub" | grep -Eq '^[0-9a-f]{40}$' || return 1
	exemption_read "repos/$GH_REPO/git/trees/$sub?recursive=1" --jq '
		if .truncated != false or (.tree | type) != "array" then error("incomplete .github tree") else
		[.tree[] | select(.type != "tree") | {key: (".github/" + .path), value: "\(.mode) \(.sha)"}] | from_entries end' \
		>"$api_work/entries-$1.new" || return 1
	mv "$api_work/entries-$1.new" "$api_work/entries-$1"
}

# Prints the status of compare/$1...$2 when it shows $2 on $1's history.
on_history() {
	status=$(exemption_read "repos/$GH_REPO/compare/$1...$2" --jq '.status') || return 1
	case "$status" in behind | identical) ;; *) return 1 ;; esac
}

# The release app's main-to-dev back-merge carries main's reviewed .github/ files.
# backmerge/* branches have no ruleset, so neither the name nor the author is
# trusted, nor the PR's file list. The head must be a two-parent merge of a dev-side
# parent on dev and a main-side parent on main (the merges API's order), and every
# path in the whole .github/ tree must either keep the dev side's copy, or take the
# main side's copy that main's tip still has where dev left the merge base's copy.
# Dev's tip must hold exactly the dev side's .github/ files: with an older dev side,
# a criss-cross merge into dev could let that side's copy override one dev already
# took from main. A crafted merge therefore cannot revert or delete dev's own .github/
# changes, add its own, or bring a main copy other than main's tip's. It does carry
# main's reviewed changes, deletions included: a file dev kept at the merge base's
# copy and main's side and tip both removed is removed. Any unmet condition or failed
# read keeps the ordinary review.
# Limit: this holds when the gate runs. Dev's .github/ can still change before this
# PR merges, through another back-merge or a maintainer-reviewed workflow edit (dev
# admission refuses only the CI definitions in devPolicyPaths outright). Such a dev
# push routes open release-app PRs into dev for reassessment (discover-dev-prs.sh).
backmerge_already_reviewed() {
	[ "$pr_author_id" = "$promotion_author_id" ] || return 1
	refs=$(exemption_read "repos/$GH_REPO/pulls/$PR_NUMBER" --jq '[.head.ref, .base.ref] | join(" ")') || return 1
	printf '%s\n' "$refs" | grep -Eq '^backmerge/auto-[0-9]{8}-[0-9a-f]{7} dev$' || return 1
	parents=$(exemption_read "repos/$GH_REPO/git/commits/$HEAD_SHA" --jq '[(.parents | length | tostring), .parents[].sha] | join(" ")') ||
		return 1
	printf '%s\n' "$parents" | grep -Eq '^2 [0-9a-f]{40} [0-9a-f]{40}$' || return 1
	parents=${parents#2 }
	dev_side=${parents% *}
	main_side=${parents#* }
	dev_tip=$(exemption_read "repos/$GH_REPO/git/ref/heads/dev" --jq '.object.sha') || return 1
	main_tip=$(exemption_read "repos/$GH_REPO/git/ref/heads/main" --jq '.object.sha') || return 1
	merge_base=$(exemption_read "repos/$GH_REPO/compare/$dev_side...$main_side" --jq '.merge_base_commit.sha') || return 1
	printf '%s\n' "$dev_tip" "$main_tip" "$merge_base" | grep -Evq '^[0-9a-f]{40}$' && return 1
	on_history "$dev_tip" "$dev_side" || return 1
	on_history "$main_tip" "$main_side" || return 1
	for commit in "$HEAD_SHA" "$dev_side" "$dev_tip" "$main_side" "$main_tip" "$merge_base"; do
		github_entries "$commit" || return 1
	done
	# shellcheck disable=SC2016 # jq variables, not shell ones.
	jq -n -e --slurpfile head "$api_work/entries-$HEAD_SHA" --slurpfile dev "$api_work/entries-$dev_side" \
		--slurpfile main "$api_work/entries-$main_side" --slurpfile tip "$api_work/entries-$main_tip" \
		--slurpfile base "$api_work/entries-$merge_base" --slurpfile dev_tip "$api_work/entries-$dev_tip" '
		$dev_tip[0] == $dev[0] and
		([$head[0], $dev[0], $main[0], $tip[0]] | map(keys) | add | unique |
		all(.[]; $head[0][.] == $dev[0][.] or
			($head[0][.] == $main[0][.] and $head[0][.] == $tip[0][.] and $dev[0][.] == $base[0][.])))' >/dev/null
}

require_workflow_review() {
	check_current_pr
	[ "$head_repository" = "$GH_REPO" ] ||
		fail 'a fork PR that changes .github/ needs a maintainer to land it from a branch in this repository'
	if promotion_already_reviewed || backmerge_already_reviewed; then
		[ "${PR_GATE_POLICY_ONLY:-0}" = 1 ] || check_current_pr
		return
	fi
	if [ "$pr_author_id" = "$bdfl_author_id" ]; then
		case "$pr_author" in '' | *[!a-zA-Z0-9-]*) fail 'invalid BDFL author identity' ;; esac
		authority=$(gh_read "repos/$GH_REPO/collaborators/$pr_author/permission" \
			--jq '[(.user.id | tostring), .permission] | join(" ")') ||
			fail 'cannot verify current BDFL maintainer permission' api-failure
		[ "${authority%% *}" = "$bdfl_author_id" ] ||
			fail 'BDFL permission lookup returned a different user identity'
		case "${authority#* }" in
			write | maintain | admin) ;;
			*) fail 'BDFL workflow exemption requires current maintainer permission' ;;
		esac
		# Policy-only mode performs the same final read immediately on return.
		[ "${PR_GATE_POLICY_ONLY:-0}" = 1 ] || check_current_pr
		return
	fi
	# API review author_association is historical, not current authority. Use
	# the latest review per immutable reviewer id and check current permissions.
	reviews=$(gh_read "repos/$GH_REPO/pulls/$PR_NUMBER/reviews?per_page=100" --paginate --slurp) ||
		fail 'cannot fetch workflow approval reviews' api-failure
	# gh rejects --slurp together with --jq. Fetch every page first, then
	# filter locally; keeping the fetch separate also preserves API failures.
	reviewers=$(printf '%s\n' "$reviews" | jq -r \
		--arg head "$HEAD_SHA" --arg author "$pr_author" --argjson author_id "$pr_author_id" '
		[.[][] | select(.user.id != null and .user.type != "Bot")] | group_by(.user.id) |
		map(max_by([(.submitted_at // ""), .id])) | .[] |
		select(.state == "APPROVED" and .commit_id == $head and
		.user.id != $author_id and .user.login != $author) | .user.login') ||
		fail 'cannot verify exact-head workflow approval' api-failure
	approved=false
	for reviewer in $reviewers; do
		case "$reviewer" in '' | *[!a-zA-Z0-9-]*) fail 'invalid reviewer identity' ;; esac
		permission=$(gh_read "repos/$GH_REPO/collaborators/$reviewer/permission" --jq '.permission') ||
			fail 'cannot verify current maintainer permission' api-failure
		case "$permission" in write | maintain | admin) approved=true; break ;; esac
	done
	[ "$approved" = true ] ||
		fail 'workflow edits require an independent current maintainer approval on this exact PR head'
	[ "${PR_GATE_POLICY_ONLY:-0}" = 1 ] || check_current_pr
}

check_current_pr

if [ -n "${PR_GATE_FILES_BASE:-}" ]; then
	# A layer of a stack merges into dev with every lower layer, so its own file
	# list (which starts at the layer below) is not the range under review. The
	# publisher passes the dev tip it resolved, and the Go policy reads the same
	# tuple. Compare lists at most 300 files; a longer list fails closed.
	printf '%s\n' "$PR_GATE_FILES_BASE" | grep -Eq '^[0-9a-f]{40}$' ||
		fail 'invalid stacked file-list base' api-failure
	files=$(gh_read "repos/$GH_REPO/compare/$PR_GATE_FILES_BASE...$HEAD_SHA" \
		--jq 'if (.status | IN("ahead", "diverged", "identical") | not) or (.files | type) != "array" or (.files | length) >= 300 or any(.files[]; (.filename | type) != "string" or .filename == "" or (.previous_filename != null and (.previous_filename | type) != "string")) then error("invalid or incomplete changed files") else .files[] | [.filename, (.previous_filename // "")] | @tsv end') ||
		fail 'cannot read a complete dev...head file list' api-failure
else
	# The files endpoint lists at most 3000 entries. A shorter list than
	# changed_files could hide a workflow change, so it fails closed.
	files=$(gh_read "repos/$GH_REPO/pulls/$PR_NUMBER/files?per_page=100" --paginate \
		--jq 'if type != "array" or any(.[]; (.filename | type) != "string" or .filename == "" or (.previous_filename != null and (.previous_filename | type) != "string")) then error("invalid changed files") else .[] | [.filename, (.previous_filename // "")] | @tsv end') || fail 'cannot read changed files' api-failure
	listed=$(printf '%s\n' "$files" | grep -c . || true)
	[ "$listed" -ge "$changed_files" ] ||
		fail "listed $listed of $changed_files changed files; cannot prove .github/ is untouched"
fi
workflow_changed=false
if printf '%s\n' "$files" | tr '\t' '\n' | grep '^\.github/' >&2; then
	workflow_changed=true
	require_workflow_review
fi

# The completion publisher proves run, attempt and immutable integration source
# independently. Its verifier only owns current PR/workflow-edit authority;
# legacy polling remains isolated until the shadow check is activated.
if [ "${PR_GATE_POLICY_ONLY:-0}" = 1 ]; then
	check_current_pr
	# Completion controllers independently prove immutable integration.
	# GitHub's lazy mergeability calculation is not an authority decision.
	printf '{"workflow_change_authorized":%s}\n' "$workflow_changed"
	exit 0
fi

deadline=$(($(date +%s) + timeout_seconds))
while :; do
	check_current_pr
	# Runs created in the same second can arrive in either API order. Match the
	# reconciler's newest-ID selection so an older cancellation cannot win.
	run=$(gh_read "repos/$GH_REPO/actions/workflows/ci-fork.yml/runs?event=pull_request&head_sha=$HEAD_SHA&per_page=100" \
		--jq "[.workflow_runs[] | select(.display_title == \"fork-ci #$PR_NUMBER\")] | max_by(.id) // empty | \"\\(.id) \\(.status) \\(.conclusion)\"") || fail 'cannot read validation runs' api-failure
	if [ -n "$run" ]; then
		printf '%s\n' "$run" | grep -Eq '^[0-9]+ (queued|in_progress|completed|waiting|pending|requested) [a-z_]+$' ||
			fail 'invalid validation run metadata' api-failure
	fi
	run_id=${run%% *}
	run_url=
	[ -z "$run" ] || run_url="${GITHUB_SERVER_URL:-https://github.com}/$GH_REPO/actions/runs/$run_id"
	state=${run#* }
	wait_reason='no run has started'
	[ -z "$run" ] || wait_reason="run $run_id is ${state% *}"
	if [ "${state#* }" = action_required ]; then
		wait_reason="run $run_id needs maintainer approval"
	fi
	# A run awaiting maintainer approval reports completed/action_required
	# with no jobs yet; it is still pending, not a result.
	if [ -n "$run" ] && [ "${state% *}" = completed ] && [ "${state#* }" != action_required ]; then
		run_url="${GITHUB_SERVER_URL:-https://github.com}/$GH_REPO/actions/runs/$run_id"
		jobs=$(gh_read "repos/$GH_REPO/actions/runs/$run_id/jobs?filter=latest&per_page=100" --paginate) ||
			fail 'cannot read validation jobs' api-failure
		printf '%s\n' "$jobs" | jq -e -s 'all(.[]; (.jobs | type) == "array")' >/dev/null ||
			fail 'invalid validation jobs response' api-failure
		conclusion=$(printf '%s\n' "$jobs" | jq -r --arg gate "$gate_job" '.jobs[] | select(.name == $gate) | .conclusion')
		if [ "$conclusion" != success ]; then
			category=validation-failure
			# Report every upstream failure; aggregate and cancelled sibling jobs
			# are consequences, not necessarily the root cause.
			roots=$(printf '%s\n' "$jobs" | jq -r --arg gate "$gate_job" --arg url "$run_url" '
				.jobs[] | select(.name != $gate and (.conclusion == "failure" or .conclusion == "timed_out" or .conclusion == "startup_failure")) |
				"- \(.name): \(.conclusion) (\($url)/job/\(.id))"')
			[ -z "$roots" ] || { printf '%s\n' "$roots" >&2; summary "Failing validation jobs:"; summary "$roots"; }
			if printf '%s\n' "$jobs" | jq -e '.jobs[] | select(.conclusion == "timed_out")' >/dev/null; then
				category=timeout
			fi
			case "${state#* }/$conclusion" in
				cancelled/* | */cancelled) category=cancelled ;;
				timed_out/* | */timed_out) category=timeout ;;
				*) ;;
			esac
			fail "PR validation run $run_id: '$gate_job' concluded '${conclusion:-missing}'" "$category"
		fi
		# Polling may outlive a push, a dismissed review, or collaborator removal.
		# Re-prove workflow-edit authority and the head immediately before passing.
		if [ "$workflow_changed" = true ]; then require_workflow_review; fi
		check_current_pr
		if [ "$mergeable" = true ]; then
			summary "### PR validation gate: success"
			summary "Exact head: $HEAD_SHA. Validation run: $run_url"
			printf 'PR validation gate: run %s passed on %s\n' "$run_id" "$HEAD_SHA"
			exit 0
		fi
		# A completed run does not resolve GitHub's pending mergeability.
		if [ "$gate_once" = 1 ]; then
			pending 'PR mergeability is still pending; reassess once GitHub resolves it'
		fi
		[ "$(date +%s)" -lt "$deadline" ] ||
			fail "PR mergeability is still pending after ${timeout_seconds}s; re-run once GitHub resolves it" timeout
	fi
	if [ "$gate_once" = 1 ]; then
		pending "PR validation is pending for $HEAD_SHA ($wait_reason)"
	fi
	if [ "$(date +%s)" -ge "$deadline" ]; then
		report_run_progress
		fail "no completed PR validation run for $HEAD_SHA within ${timeout_seconds}s ($wait_reason); re-run this job once it finishes" timeout
	fi
	printf 'PR validation gate: waiting for validation on %s (%s)\n' "$HEAD_SHA" "${run:-no run yet}"
	sleep "$poll_seconds"
done
