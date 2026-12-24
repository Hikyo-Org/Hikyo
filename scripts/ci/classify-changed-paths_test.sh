#!/bin/sh
set -eu

script_dir=$(CDPATH='' cd -- "$(dirname "$0")" && pwd)
classifier="$script_dir/classify-changed-paths.sh"
registry="$script_dir/ci-job-registry.json"
all_jobs=$(jq -c '.path_classes.full | sort' "$registry")

expect_plan() {
	label=$1
	selected=$2
	shift 2
	actual=$(printf '%s\n' "$@" | "$classifier" --files)
	expected=$(jq -cn --argjson all "$all_jobs" --argjson selected "$selected" '
		$all | map(. as $job |
			{key: $job, value: ($selected | index($job) != null)}) | from_entries
	')
	if ! jq -en --argjson actual "$actual" --argjson expected "$expected" \
		'$actual == $expected' >/dev/null; then
		printf 'changed-path classifier fixture failed: %s plan was wrong\n' "$label" >&2
		printf 'actual: %s\nexpected: %s\n' "$actual" "$expected" >&2
		exit 1
	fi
}

expect_selected() {
	label=$1
	job=$2
	path=$3
	actual=$(printf '%s\n' "$path" | "$classifier" --files)
	if ! jq -e --arg job "$job" '.[$job] == true' <<EOF >/dev/null
$actual
EOF
	then
		printf 'changed-path classifier fixture failed: %s did not select %s\n' \
			"$label" "$job" >&2
		exit 1
	fi
}

expect_plan 'docs-only' '["docs"]' \
	'docs/site/src/content/docs/docs/getting-started.mdx' 'SUPPORT.md'
for report_input in index.html build.mjs server-variable-coverage.json report-data.json; do
	expect_plan "self-config $report_input" '["docs","generated"]' \
		"docs/reports/self-configuration/$report_input"
done
for report_source in internal/config/variables.go scripts/self-config-inventory/main.go; do
	expect_selected "self-config source $report_source" generated "$report_source"
done
expect_plan 'web-only' '["release-snapshot","web","web-go"]' 'web/src/routes/Values.tsx'
expect_plan 'core' \
	'["client","floor-bench","fuzz","generated","headline-guarantee","race","release-snapshot","test","web-go"]' \
	'internal/service/values.go'
expect_plan 'API' \
	'["client","compose-demo","freeze-guard","generated","headline-guarantee","release-snapshot","supply-chain-checks","test","web-go"]' \
	'api/openapi.yaml'
# The desktop module is built only by nightly-desktop.yml (owner decision 2026-11-25):
# neither it nor the root packages it imports select any ci.yml job of their own.
expect_plan 'desktop shell' '[]' 'desktop/internal/shell/proxy.go'
expect_plan 'desktop module manifest' '["supply-chain-checks"]' 'desktop/go.mod' 'desktop/go.sum'
expect_plan 'desktop readme' '[]' 'desktop/README.md'
expect_plan 'desktop macOS source' '[]' 'desktop/native_darwin.m'
for imported in internal/clientauth/login.go internal/clienttrust/trust.go internal/clienterr/err.go internal/crypto/seal.go; do
	expect_selected "desktop import $imported keeps core" test "$imported"
done
expect_plan 'desktop with unrelated docs' '["docs"]' 'desktop/README.md' 'docs/adr/desktop-app.md'
expect_plan 'client' '["client","release-snapshot","web-go"]' \
	'clients/ts/src/generated/types.gen.ts'
expect_plan 'release' '["lint","release-snapshot","supply-chain-checks"]' \
	'scripts/release/check-tag.sh'
expect_plan 'release trust' '["docs","lint","release-snapshot","supply-chain-checks"]' \
	'release/trust/metadata.json'
expect_plan 'chart' '["floor-bench","k8s-e2e","lint","release-snapshot","supply-chain-checks"]' \
	'chart/hikyo/values.yaml'
expect_plan 'release image' '["k8s-e2e","lint","release-snapshot","supply-chain-checks"]' \
	'Dockerfile.release'
expect_plan 'LICENSE' '["docs","release-snapshot"]' 'LICENSE'
expect_plan 'main CI gate' \
	'["docs","lint","release-snapshot","supply-chain-checks"]' \
	'release/repository/main-ci-gate.json'

for docs_script in \
	'scripts/ci/check-docs-live.sh' \
	'scripts/ci/check-docs-pwa.sh'; do
	expect_plan "$docs_script" '["docs","lint","supply-chain-checks"]' "$docs_script"
done

all_actual=$("$classifier" --all)
if ! jq -en --argjson actual "$all_actual" --argjson jobs "$all_jobs" '
	($actual | keys | sort) == $jobs and all($actual[]; . == true)
' >/dev/null; then
	printf 'changed-path classifier fixture failed: full plan was wrong\n' >&2
	exit 1
fi

for code_path in \
	'internal/service/values.go' \
	'internal/store/query.sql' \
	'internal/operator/reconciler.go' \
	'internal/isolation/k8s_operator_e2e_test.go'; do
	expect_selected "$code_path" fuzz "$code_path"
	expect_selected "$code_path" race "$code_path"
done

for scoped_path in \
	'api/openapi.yaml' \
	'web/src/routes/Values.tsx' \
	'docs/site/src/content/docs/docs/index.mdx'; do
	scoped_actual=$(printf '%s\n' "$scoped_path" | "$classifier" --files)
	if ! jq -e '.fuzz == false and .race == false' <<EOF >/dev/null
$scoped_actual
EOF
	then
		printf 'changed-path classifier fixture failed: %s unexpectedly selected race/fuzz\n' \
			"$scoped_path" >&2
		exit 1
	fi
done

for dependency_or_config in \
	'docs/site/scripts/test-csp.mjs' \
	'docs/site/scripts/new-build-helper.mjs' \
	'docs/adr/mvp-boundary.md' \
	'docs/adr/saml-sp.md' \
	'docs/adr/scim-provisioning.md' \
	'docs/adr/secret-scanning.md' \
	'docs/release/acceptance-1.0.md' \
	'docs/development/ci.md' \
	'docs/site/src/content/docs/docs/cli-reference.mdx' \
	'docs/site/src/content/docs/docs/rotation.mdx' \
	'docs/site/src/content/docs/docs/first-project.mdx' \
	'docs/site/src/content/docs/docs/installation.mdx' \
	'README.md' \
	'docs/reports/self-configuration/variable-inventory.json' \
	'go.sum' \
	'web/pnpm-lock.yaml' \
	'web/pnpm-workspace.yaml' \
	'clients/ts/package.json' \
	'clients/ts/pnpm-workspace.yaml' \
	'docs/site/package.json' \
	'docs/site/pnpm-workspace.yaml' \
	'.goreleaser.yaml'; do
	expect_plan "$dependency_or_config" "$all_jobs" "$dependency_or_config"
done

expect_plan 'fallback channel' \
	'["docs","lint","release-snapshot","supply-chain-checks"]' \
	'release/repository/fallback-channel-test.json'
expect_plan 'mixed docs and web' '["docs","release-snapshot","web","web-go"]' \
	'docs/site/src/content/docs/docs/index.mdx' 'web/src/routes/Login.tsx'

expect_plan 'operator' \
	'["floor-bench","fuzz","generated","headline-guarantee","k8s-e2e","race","release-snapshot","test","web-go"]' \
	'internal/operator/reconciler.go'
expect_plan 'operator isolation' \
	'["fuzz","generated","headline-guarantee","k8s-e2e","race","release-snapshot","test","web-go"]' \
	'internal/isolation/k8s_operator_e2e_test.go'

for rotation_fixture in \
	'internal/isolation/rotation_e2e_test.go' \
	'internal/isolation/rotation_executor_e2e_test.go'; do
	expect_plan "$rotation_fixture" \
		'["fuzz","generated","headline-guarantee","k8s-e2e","race","release-snapshot","test","web-go"]' \
		"$rotation_fixture"
done

expect_plan 'generated CRD' \
	'["floor-bench","generated","k8s-e2e","lint","release-snapshot","supply-chain-checks"]' \
	'chart/hikyo/crds/hikyo.dev_hikyosecrets.yaml'
expect_plan 'k8s e2e runner' '["k8s-e2e","lint","supply-chain-checks"]' 'scripts/ci/k8s-e2e.sh'
expect_plan 'chart kind runner' '["k8s-e2e","lint","supply-chain-checks"]' 'scripts/ci/chart-kind.sh'
expect_plan 'derate data the floor fixture reads' '["docs","floor-bench","supply-chain-checks"]' 'docs/release/measurements/derate.json'
expect_plan 'API parity registry the parity fixture reads' \
	'["client","compose-demo","freeze-guard","generated","headline-guarantee","release-snapshot","supply-chain-checks","test","web-go"]' \
	'api/parity.yaml'
expect_plan 'runbook the unattended chart fixture reads (docs fast path ends)' '["docs","supply-chain-checks"]' 'docs/operations/security-maintenance.md'
expect_plan 'desktop plist the app build fixture reads' '["supply-chain-checks"]' 'desktop/build/darwin/Info.plist'
expect_plan 'desktop entitlements the app build fixture reads' '["supply-chain-checks"]' 'desktop/build/darwin/entitlements.plist'
expect_plan 'web e2e instance fixture the artifact-reuse fixture reads' '["release-snapshot","supply-chain-checks","web","web-go"]' 'web/e2e/fixtures/instance.ts'
expect_plan 'web e2e mail fixture the artifact-reuse fixture reads' '["release-snapshot","supply-chain-checks","web","web-go"]' 'web/e2e/fixtures/mail.ts'
expect_plan 'API freeze fixture base the freeze script reads' \
	'["client","compose-demo","freeze-guard","generated","headline-guarantee","release-snapshot","supply-chain-checks","test","web-go"]' \
	'api/testdata/freeze/delete-deprecated-endpoint-fails/base.yaml'
expect_plan 'API freeze fixture revision the freeze script reads' \
	'["client","compose-demo","freeze-guard","generated","headline-guarantee","release-snapshot","supply-chain-checks","test","web-go"]' \
	'api/testdata/freeze/delete-deprecated-endpoint-fails/revised.yaml'
expect_plan 'Flux template' '["k8s-e2e","lint","supply-chain-checks"]' 'install/gitops/flux.yaml'
expect_plan 'Argo CD template' '["k8s-e2e","lint","supply-chain-checks"]' 'install/gitops/argo-cd.yaml'
expect_plan 'GitOps trust generator' '["k8s-e2e","lint","supply-chain-checks"]' 'scripts/deploy/render_gitops.py'
expect_plan 'GitOps controller qualification' '["k8s-e2e","lint","supply-chain-checks"]' 'scripts/ci/check_gitops_kind.py'
expect_plan 'chart strict TLS probe' '["k8s-e2e","lint","supply-chain-checks"]' 'scripts/ci/hybridget/main.go'
expect_plan 'chart network policy runner' '["k8s-e2e","lint","supply-chain-checks"]' 'scripts/ci/chart-network-policy.sh'
expect_plan 'chart synthetic network destination' '["k8s-e2e","lint","supply-chain-checks"]' 'scripts/ci/networkpolicyfixture/main.go'
expect_plan 'chart functional cleanup fixture' '["k8s-e2e","lint","supply-chain-checks"]' 'internal/isolation/network_policy_cleanup_test.go'
expect_plan 'chart production trust fixture' '["k8s-e2e","lint","supply-chain-checks"]' 'scripts/ci/chartfixture/fixture_test.go'
expect_plan 'root-key staging runtime' \
	'["client","floor-bench","fuzz","generated","headline-guarantee","k8s-e2e","race","release-snapshot","test","web-go"]' \
	'internal/crypto/rootkey_stage.go'

for non_web_app_path in \
	'internal/service/values.go' \
	'api/openapi.yaml' \
	'clients/ts/src/generated/types.gen.ts'; do
	non_web_app_actual=$(printf '%s\n' "$non_web_app_path" | "$classifier" --files)
	if ! jq -e '.web == false and .["web-go"] == true' <<EOF >/dev/null
$non_web_app_actual
EOF
	then
		printf 'changed-path classifier fixture failed: %s selected browser matrix or skipped release app checks\n' \
			"$non_web_app_path" >&2
		exit 1
	fi
done

for fail_closed_input in \
	'' \
	'future/product/file.new' \
	'.github/workflows/ci.yml' \
	'.github/workflows/ci-control.yml' \
	'.github/workflows/docs.yml' \
	'.github/workflows/release.yml' \
	'scripts/ci/ci-job-registry.json' \
	'scripts/ci/classify-changed-paths.sh' \
	'scripts/ci/check-required-jobs.sh'; do
	expect_plan "${fail_closed_input:-empty input}" "$all_jobs" "$fail_closed_input"
done

for compose_path in \
	'install/compose/demo/compose.yaml' \
	'scripts/compose-demo.sh' \
	'internal/cli/compose.go' \
	'internal/cli/run.go' \
	'internal/compose/doctor.go' \
	'internal/service/delivery.go'; do
	expect_selected "$compose_path" compose-demo "$compose_path"
done

if "$classifier" --unsupported >/dev/null 2>&1; then
	printf 'changed-path classifier fixture failed: unsupported mode was accepted\n' >&2
	exit 1
fi

printf 'changed-path classifier fixture: exact plan keys and fail-closed plans passed\n'

for floor_path in internal/crypto/password.go internal/admission/admission.go internal/service/publish.go internal/operator/reconciler.go internal/bench/floor_test.go internal/isolation/floor_bench_test.go docs/release/measurements/derate.json scripts/bench/floor.sh go.mod go.sum; do
	expect_selected "$floor_path" floor-bench "$floor_path"
done

# A rename out of a measured directory must retain the deleted source path.
# Exercise Git's real rename detection with trees; no unsigned fixture commits.
floor_repo=$(mktemp -d)
trap 'rm -rf "$floor_repo"' EXIT HUP INT TERM
git -C "$floor_repo" init -q
mkdir -p "$floor_repo/internal/crypto" "$floor_repo/docs"
printf 'floor rename fixture\n' >"$floor_repo/internal/crypto/password.go"
git -C "$floor_repo" add .
floor_before=$(git -C "$floor_repo" write-tree)
mv "$floor_repo/internal/crypto/password.go" "$floor_repo/docs/archived-password.md"
git -C "$floor_repo" add -A
floor_after=$(git -C "$floor_repo" write-tree)
floor_detected=$(git -C "$floor_repo" diff -M --name-only "$floor_before" "$floor_after")
[ "$floor_detected" = docs/archived-password.md ] || {
	echo 'floor rename fixture did not exercise real Git rename detection' >&2; exit 1;
}
floor_plan=$(git -C "$floor_repo" diff --no-renames --name-only "$floor_before" "$floor_after" | "$classifier" --files)
printf '%s' "$floor_plan" | jq -e '.["floor-bench"] == true' >/dev/null
git -C "$floor_repo" read-tree --empty
floor_empty=$(git -C "$floor_repo" write-tree)
floor_plan=$(git -C "$floor_repo" diff --no-renames --name-only "$floor_before" "$floor_empty" | "$classifier" --files)
printf '%s' "$floor_plan" | jq -e '.["floor-bench"] == true' >/dev/null
# Pin the workflow's extraction boundary as well as the classifier itself.
# shellcheck disable=SC2016
grep -F 'plan=$(CI_JOB_REGISTRY="$trusted_registry" "$trusted_classifier" --all)' "$script_dir/../../.github/workflows/ci.yml" >/dev/null

# Benchmark smoke is a blocking step of test_core. Select its existing test
# plan for every measured package, Go dependency, generated API and embedded
# fixture. An unknown path remains a full-plan backstop.
for benchmark_path in \
	internal/crypto/envelope_benchmark_test.go \
	internal/dotenv/dotenv_benchmark_test.go \
	internal/scanning/corpus_test.go \
	internal/server/admission_benchmark_test.go \
	internal/service/workflows_benchmark_test.go \
	internal/service/mail_templates/signup.txt \
	internal/service/common-passwords.txt \
	internal/securefile/atomic.go \
	internal/store/query.sql \
	api/apigen/apigen.gen.go \
	api/openapi.yaml \
	scripts/ci/go-tool-modules.txt \
	go.mod go.sum; do
	expect_selected "$benchmark_path" test "$benchmark_path"
done
