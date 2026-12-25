#!/bin/sh
set -eu

script_dir=$(CDPATH='' cd -- "$(dirname "$0")" && pwd)
checker="$script_dir/check-required-jobs.sh"

if ! "$checker" --supports-plan-v2; then
	printf 'required-jobs fixture failed: plan-v2 capability was not reported\n' >&2
	exit 1
fi

expect_accept() {
	label=$1
	event=$2
	results=$3
	plan=$4
	if ! "$checker" "$event" "$results" "$plan" >/dev/null; then
		printf 'required-jobs fixture failed: %s was rejected\n' "$label" >&2
		exit 1
	fi
}

expect_reject() {
	label=$1
	event=$2
	results=$3
	plan=$4
	if "$checker" "$event" "$results" "$plan" >/dev/null 2>&1; then
		printf 'required-jobs fixture failed: %s was accepted\n' "$label" >&2
		exit 1
	fi
}

all_plan='{
	"client":true,
	"compose-demo":true,
	"docs":true,
	"floor-bench":true,
	"freeze-guard":true,
	"fuzz":true,
	"generated":true,
	"headline-guarantee":true,
	"k8s-e2e":true,
	"lint":true,
	"race":true,
	"release-snapshot":true,
	"supply-chain-checks":true,
	"test":true,
	"web":true,
	"web-go":true
}'

all_success='{
	"changes":{"result":"success"},
	"client":{"result":"success"},
	"compose-demo":{"result":"success"},
	"docs":{"result":"success"},
	"floor-bench":{"result":"success"},
	"fuzz_shard":{"result":"success"},
	"headline-guarantee":{"result":"success"},
	"isolation_shard":{"result":"success"},
	"k8s-e2e":{"result":"success"},
	"lint":{"result":"success"},
	"preflight":{"result":"success"},
	"race_shard":{"result":"success"},
	"release-snapshot":{"result":"success"},
	"scan-xplat":{"result":"success"},
	"supply-chain-checks":{"result":"success"},
	"test_core":{"result":"success"},
	"test_core_serial":{"result":"success"},
	"web":{"result":"success"},
	"web-closure":{"result":"success"},
	"web-go":{"result":"success"},
	"source-artifact-security":{"result":"success"}
}'

docs_plan=$(printf '%s' "$all_plan" | jq 'map_values(false) | .docs = true')
docs_success=$(printf '%s' "$all_success" | jq '
	.client.result = "skipped" |
	.["compose-demo"].result = "skipped" |
	.["floor-bench"].result = "skipped" |
	.fuzz_shard.result = "skipped" |
	.["headline-guarantee"].result = "skipped" |
	.isolation_shard.result = "skipped" |
	.["k8s-e2e"].result = "skipped" |
	.lint.result = "skipped" |
	.race_shard.result = "skipped" |
	.["release-snapshot"].result = "skipped" |
	.["scan-xplat"].result = "skipped" |
	.["supply-chain-checks"].result = "skipped" |
	.test_core.result = "skipped" |
	.test_core_serial.result = "skipped" |
	.web.result = "skipped" |
	.["web-closure"].result = "skipped" |
	.["web-go"].result = "skipped" |
	.["source-artifact-security"].result = "skipped"
')

app_plan=$(printf '%s' "$all_plan" | jq 'map_values(false) | .["web-go"] = true')
app_success=$(printf '%s' "$docs_success" | jq '
	.docs.result = "skipped" |
	.["web-go"].result = "success" |
	.["source-artifact-security"].result = "success"
')

expect_accept 'successful full pull request' pull_request "$all_success" "$all_plan"
expect_accept 'successful docs-only pull request' pull_request "$docs_success" "$docs_plan"
expect_accept 'successful non-web app pull request' pull_request "$app_success" "$app_plan"
expect_accept 'successful base-controlled pull request' pull_request_target \
	"$all_success" "$all_plan"
for result in failure cancelled skipped; do
	expect_reject "base-controlled pull request with $result client" pull_request_target \
		"$(printf '%s' "$all_success" | jq --arg result "$result" '.client.result = $result')" \
		"$all_plan"
done
expect_accept 'main push' push "$all_success" "$all_plan"

for job in client compose-demo fuzz_shard isolation_shard preflight race_shard scan-xplat source-artifact-security test_core test_core_serial; do
	for result in failure cancelled skipped; do
		expect_reject "selected $job with $result result" pull_request \
			"$(printf '%s' "$all_success" | jq --arg job "$job" --arg result "$result" '.[ $job ].result = $result')" \
			"$all_plan"
	done
done

# Cross-platform proof is a direct gate even when independent Linux tests pass.
for result in failure cancelled skipped; do
	expect_reject "cross-platform $result while Linux tests pass" pull_request_target \
		"$(printf '%s' "$all_success" | jq --arg result "$result" '.["scan-xplat"].result = $result')" \
		"$all_plan"
done
expect_reject 'missing cross-platform proof while Linux tests pass' pull_request \
	"$(printf '%s' "$all_success" | jq 'del(.["scan-xplat"])')" "$all_plan"
expect_reject 'unplanned cross-platform proof ran' pull_request \
	"$(printf '%s' "$docs_success" | jq '.["scan-xplat"].result = "success"')" "$docs_plan"

# Desktop validation moved to nightly-desktop.yml (owner decision 2026-11-25): it is
# no longer a gate, and a stray desktop result is a shape mismatch, not an extra pass.
expect_reject 'retired desktop job result present' pull_request \
	"$(printf '%s' "$all_success" | jq '.desktop.result = "success"')" "$all_plan"
expect_reject 'retired desktop plan key present' pull_request \
	"$all_success" "$(printf '%s' "$all_plan" | jq '.desktop = true')"

expect_reject 'unselected web job unexpectedly ran' pull_request \
	"$(printf '%s' "$docs_success" | jq '.web.result = "success"')" "$docs_plan"
expect_reject 'unselected web job failed instead of skipping' pull_request \
	"$(printf '%s' "$docs_success" | jq '.web.result = "failure"')" "$docs_plan"
expect_reject 'non-web app pull request ran browser matrix' pull_request \
	"$(printf '%s' "$app_success" | jq '.web.result = "success"')" "$app_plan"
expect_reject 'main push used a selective plan' push "$docs_success" "$docs_plan"
# floor-bench runs everywhere it is planned except the merge queue (cut 3).
queue_success=$(printf '%s' "$all_success" | jq '.["floor-bench"].result = "skipped"')
expect_accept 'merge queue group' merge_group "$queue_success" "$all_plan"
expect_reject 'merge queue group measured the floor' merge_group "$all_success" "$all_plan"
expect_reject 'merge queue group failed the floor' merge_group \
	"$(printf '%s' "$all_success" | jq '.["floor-bench"].result = "failure"')" "$all_plan"
expect_reject 'main push skipped the floor' push "$queue_success" "$all_plan"
expect_reject 'merge queue group used a selective plan' merge_group "$docs_success" "$docs_plan"
expect_accept 'independently authenticated docs queue' merge_group_docs "$docs_success" "$docs_plan"
expect_reject 'docs queue attempted to narrow backend' merge_group_docs "$app_success" "$app_plan"
expect_reject 'docs queue claimed full validation' merge_group_docs "$all_success" "$all_plan"
expect_reject 'docs queue skipped site checks' merge_group_docs \
	"$(printf '%s' "$docs_success" | jq '.docs.result = "skipped"')" "$docs_plan"
expect_reject 'docs queue failed site checks' merge_group_docs \
	"$(printf '%s' "$docs_success" | jq '.docs.result = "failure"')" "$docs_plan"
expect_reject 'merge queue group with a failed client' merge_group \
	"$(printf '%s' "$queue_success" | jq '.client.result = "failure"')" "$all_plan"
expect_reject 'classifier failed' pull_request \
	"$(printf '%s' "$all_success" | jq '.changes.result = "failure"')" "$all_plan"
expect_reject 'main push with skipped preflight' push \
	"$(printf '%s' "$all_success" | jq '.preflight.result = "skipped"')" "$all_plan"
expect_reject 'unsupported event' workflow_dispatch "$all_success" "$all_plan"
expect_reject 'empty job set' pull_request '{}' "$all_plan"
expect_reject 'missing required job' pull_request \
	"$(printf '%s' "$all_success" | jq 'del(.web)')" "$all_plan"
expect_reject 'unknown job' pull_request \
	"$(printf '%s' "$all_success" | jq '.unexpected.result = "success"')" "$all_plan"
expect_reject 'malformed results' pull_request 'not-json' "$all_plan"
expect_reject 'missing plan entry' pull_request "$all_success" \
	"$(printf '%s' "$all_plan" | jq 'del(.web)')"
expect_reject 'unknown plan entry' pull_request "$all_success" \
	"$(printf '%s' "$all_plan" | jq '.unexpected = true')"
expect_reject 'non-boolean plan entry' pull_request "$all_success" \
	"$(printf '%s' "$all_plan" | jq '.web = "true"')"
expect_reject 'malformed plan' pull_request "$all_success" 'not-json'

printf 'required-jobs fixture: planned success/skip accepted; drift and failures refused\n'

expect_reject 'planned floor bench skipped' push "$(printf '%s' "$all_success" | jq '.["floor-bench"].result="skipped"')" "$all_plan"
expect_reject 'floor bench failed' push "$(printf '%s' "$all_success" | jq '.["floor-bench"].result="failure"')" "$all_plan"
expect_reject 'floor bench missing' push "$(printf '%s' "$all_success" | jq 'del(.["floor-bench"])')" "$all_plan"

expect_reject 'missing source campaign while Go checks pass' pull_request \
  "$(printf '%s' "$app_success" | jq 'del(.["source-artifact-security"])')" "$app_plan"
expect_reject 'source campaign omitted on non-web app plan' pull_request \
  "$(printf '%s' "$app_success" | jq '.["source-artifact-security"].result = "skipped"')" "$app_plan"
expect_reject 'unplanned source campaign ran on docs-only plan' pull_request \
  "$(printf '%s' "$docs_success" | jq '.["source-artifact-security"].result = "success"')" "$docs_plan"

# A complete dev push plans every domain except race (a docs-only one is checked as
# merge_group_docs): race_shard skips there, runs daily on the dev
# tip (race_only) and in every merge-queue and main run. Only the dev push relaxes.
dev_plan=$(printf '%s' "$all_plan" | jq '.race = false')
dev_success=$(printf '%s' "$all_success" | jq '.race_shard.result = "skipped"')
expect_accept 'dev push without race' push_dev "$dev_success" "$dev_plan"
expect_reject 'dev push with the full plan' push_dev "$all_success" "$all_plan"
expect_reject 'dev push planning race but skipping it' push_dev "$dev_success" "$all_plan"
expect_reject 'dev push that ran race against a no-race plan' push_dev "$all_success" "$dev_plan"
expect_reject 'dev push with a failed race shard' push_dev \
	"$(printf '%s' "$all_success" | jq '.race_shard.result = "failure"')" "$dev_plan"
expect_reject 'dev push with a selective plan' push_dev "$docs_success" "$docs_plan"
for job in client fuzz_shard isolation_shard preflight test_core web; do
	for result in failure cancelled skipped; do
		expect_reject "dev push with $result $job" push_dev \
			"$(printf '%s' "$dev_success" | jq --arg job "$job" --arg result "$result" '.[ $job ].result = $result')" \
			"$dev_plan"
	done
done
expect_reject 'main push still requires race' push "$dev_success" "$dev_plan"
expect_reject 'main push still requires race shards to run' push "$dev_success" "$all_plan"
expect_reject 'merge queue group still requires race' merge_group "$dev_success" "$dev_plan"
expect_reject 'merge queue group still requires race shards to run' merge_group "$dev_success" "$all_plan"
expect_reject 'pull request skipping a planned race shard' pull_request "$dev_success" "$all_plan"

race_only_plan=$(printf '%s' "$all_plan" | jq 'map_values(false) | .race = true')
race_only_success=$(printf '%s' "$docs_success" | jq '.docs.result = "skipped" | .race_shard.result = "success"')
expect_accept 'daily dev race run' race_only "$race_only_success" "$race_only_plan"
expect_reject 'daily dev race run with a failed race shard' race_only \
	"$(printf '%s' "$race_only_success" | jq '.race_shard.result = "failure"')" "$race_only_plan"
expect_reject 'daily dev race run with a skipped race shard' race_only \
	"$(printf '%s' "$race_only_success" | jq '.race_shard.result = "skipped"')" "$race_only_plan"
expect_reject 'daily dev race run that also ran lint' race_only \
	"$(printf '%s' "$race_only_success" | jq '.lint.result = "success"')" \
	"$(printf '%s' "$race_only_plan" | jq '.lint = true')"
expect_reject 'daily dev race run with the full plan' race_only "$all_success" "$all_plan"
expect_reject 'daily dev race run with the dev push plan' race_only "$dev_success" "$dev_plan"
expect_reject 'daily dev race run with a failed classifier' race_only \
	"$(printf '%s' "$race_only_success" | jq '.changes.result = "failure"')" "$race_only_plan"
expect_reject 'race-only plan on main push' push "$race_only_success" "$race_only_plan"
expect_reject 'race-only plan on merge queue' merge_group "$race_only_success" "$race_only_plan"
expect_reject 'race-only plan on the docs queue' merge_group_docs "$race_only_success" "$race_only_plan"
# A nightly promotion whose tree passed ci-dev keeps race, the domain with the
# merge-group-only module origin check and the one that scans the shipped binary
# (cut 7), and nothing else.
promotion_plan=$(printf '%s' "$race_only_plan" | jq '.["supply-chain-checks"] = true | .["web-go"] = true')
promotion_success=$(printf '%s' "$race_only_success" | jq '
	(.["supply-chain-checks"], .["web-go"], .["source-artifact-security"]).result = "success"')
expect_accept 'proved promotion' merge_group_promotion "$promotion_success" "$promotion_plan"
expect_reject 'proved promotion with a failed race shard' merge_group_promotion \
	"$(printf '%s' "$promotion_success" | jq '.race_shard.result = "failure"')" "$promotion_plan"
expect_reject 'proved promotion with a skipped race shard' merge_group_promotion \
	"$(printf '%s' "$promotion_success" | jq '.race_shard.result = "skipped"')" "$promotion_plan"
expect_reject 'proved promotion with skipped supply-chain checks' merge_group_promotion \
	"$(printf '%s' "$promotion_success" | jq '.["supply-chain-checks"].result = "skipped"')" "$promotion_plan"
expect_reject 'proved promotion with a skipped vulnerability scan' merge_group_promotion \
	"$(printf '%s' "$promotion_success" | jq '.["web-go"].result = "skipped"')" "$promotion_plan"
expect_reject 'proved promotion with a failed preflight' merge_group_promotion \
	"$(printf '%s' "$promotion_success" | jq '.preflight.result = "failure"')" "$promotion_plan"
for domain in supply-chain-checks web-go; do
	# The results match the smaller plan, so only the plan itself is refused.
	expect_reject "proved promotion without $domain" merge_group_promotion \
		"$(printf '%s' "$promotion_success" | jq --arg domain "$domain" '
			.[$domain].result = "skipped" | if $domain == "web-go" then .["source-artifact-security"].result = "skipped" else . end')" \
		"$(printf '%s' "$promotion_plan" | jq --arg domain "$domain" '.[$domain] = false')"
done
expect_reject 'proved promotion with the docs plan' merge_group_promotion "$docs_success" "$docs_plan"
expect_reject 'proved promotion with the full plan' merge_group_promotion "$queue_success" "$all_plan"
expect_reject 'promotion plan on a full merge queue group' merge_group "$promotion_success" "$promotion_plan"
expect_reject 'promotion plan on the docs queue' merge_group_docs "$promotion_success" "$promotion_plan"
# A queue run that races only affected packages (cut 8) skips race when no package is
# affected. Every other domain, fuzzing included, stays planned and must pass.
unraced_plan=$(printf '%s' "$all_plan" | jq '.race = false')
unraced_success=$(printf '%s' "$queue_success" | jq '.race_shard.result = "skipped"')
expect_accept 'affected race' merge_group_affected "$queue_success" "$all_plan"
expect_accept 'affected race without a package' merge_group_affected "$unraced_success" "$unraced_plan"
expect_reject 'affected race with a skipped race shard' merge_group_affected "$unraced_success" "$all_plan"
expect_reject 'affected race with skipped plain tests' merge_group_affected \
	"$(printf '%s' "$queue_success" | jq '.test_core.result = "skipped"')" "$all_plan"
expect_reject 'affected race with failed app tests' merge_group_affected \
	"$(printf '%s' "$queue_success" | jq '.test_core_serial.result = "failure"')" "$all_plan"
expect_reject 'affected race without fuzzing' merge_group_affected \
	"$(printf '%s' "$queue_success" | jq '.fuzz_shard.result = "skipped"')" "$(printf '%s' "$all_plan" | jq '.fuzz = false')"
expect_reject 'plan without race on a full merge queue group' merge_group "$unraced_success" "$unraced_plan"
printf 'required-jobs fixture: dev push relaxes race only; race-only mode accepts only the race plan\n'
