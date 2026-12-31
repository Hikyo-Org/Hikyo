#!/bin/sh
set -eu

if [ "$#" -ne 1 ] || { [ "$1" != "--files" ] && [ "$1" != "--all" ]; }; then
	printf 'usage: %s --files | --all\n' "$0" >&2
	exit 2
fi

mode=$1

script_dir=$(CDPATH='' cd -- "$(dirname "$0")" && pwd)
registry=${CI_JOB_REGISTRY:-$script_dir/ci-job-registry.json}
if ! jq -e '
	.version == 2 and
	(.path_classes | type == "object") and
	(.path_classes.full | type == "array" and length > 0)
' "$registry" >/dev/null; then
	printf 'changed-path classifier: invalid CI job registry %s\n' "$registry" >&2
	exit 1
fi

classes=
saw_path=false

# Race and fuzz remain blocking for Go and SQL changes. Their jobs shard the
# complete package and target sets, so path selection does not narrow coverage.
select_class() {
	classes="${classes}${1}
"
}

all_jobs() {
	select_class full
}

if [ "$mode" = "--all" ]; then
	all_jobs
	saw_path=true
else
	while IFS= read -r path; do
		[ -n "$path" ] || continue
		saw_path=true
		case "$path" in
		cmd/hikyo/* | cmd/bench-scan/* | internal/admission/* | internal/crypto/* | internal/service/* | internal/store/* | internal/app/* | internal/operator/* | internal/scanning/* | internal/bench/* | internal/isolation/floor_bench_test.go | scripts/bench/* | scripts/ci/operator-floor.sh | scripts/operator-floor/* | chart/* | docs/release/measurements/derate.json)
			select_class floor-bench
			;;
		esac
		case "$path" in
		install/compose/demo/* | scripts/compose-demo.sh | internal/cli/compose.go | internal/cli/run*.go | internal/compose/* | internal/service/delivery.go | api/* | go.mod)
			select_class compose
			;;
		esac
		case "$path" in
		cmd/hikyo/main.go | cmd/hikyo/rootkey_stage.go | internal/crypto/rootkey_stage.go | internal/crypto/rootkey_stage_test.go | internal/securefile/atomic.go | internal/securefile/atomic_test.go)
			select_class chart-runtime
			;;
		esac
		# Data the supply-chain-checks fixtures read from the real tree. Their own
		# classes (api, floor-bench) do not run that job, so select
		# it here in addition.
		case "$path" in
		api/openapi.yaml | api/parity.yaml | docs/release/measurements/derate.json | docs/operations/security-maintenance.md | \
			desktop/build/darwin/Info.plist | desktop/build/darwin/entitlements.plist | web/e2e/fixtures/instance.ts | web/e2e/fixtures/mail.ts | web/e2e/flows/* | \
			api/testdata/freeze/delete-deprecated-endpoint-fails/* | chart/hikyo/* | install/gitops/* | release/trust/*)
			select_class supply-chain-data
			;;
		esac
		case "$path" in
		# No root lane builds the nested module, but its pins reach the released
		# desktop app, so the queue still checks them against their origins.
		desktop/go.mod | desktop/go.sum)
			select_class module-pins
			;;
		# Only the nightly-desktop workflow builds this nested module; no root lane can.
		desktop/*)
			;;
		.github/workflows/*)
			all_jobs
			;;
		# Site tooling can also validate other applications: test-csp.mjs is
		# invoked by web's build:demo. Keep executable helpers on the full plan.
		docs/site/scripts/*)
			all_jobs
			;;
		# These documents are executable test inputs owned by
		# api/acceptance_ledger_test.go, internal/config/variables_test.go,
		# internal/cli/help_reference_test.go, scripts/ci (the CI guide),
		# web/src/api/rotations.test.ts and web/e2e/stories/*.test.ts,
		# not only site content.
		docs/adr/mvp-boundary.md | docs/adr/saml-sp.md | docs/adr/scim-provisioning.md | docs/adr/secret-scanning.md | docs/release/acceptance-1.0.md | \
			docs/development/ci.md | docs/site/src/content/docs/docs/cli-reference.mdx | docs/site/src/content/docs/docs/rotation.mdx | \
			docs/site/src/content/docs/docs/first-project.mdx | docs/site/src/content/docs/docs/installation.mdx | README.md | \
			docs/reports/self-configuration/variable-inventory.json)
			all_jobs
			;;
		# Dependency manifests and build/tool configuration can affect more than
		# their owning directory, so keep them on the full integration backstop.
		go.mod | go.sum | sqlc.yaml | .goreleaser.yaml | \
			web/package.json | web/pnpm-lock.yaml | web/pnpm-workspace.yaml | web/tsconfig*.json | web/*.config.* | \
			clients/ts/package.json | clients/ts/pnpm-lock.yaml | clients/ts/pnpm-workspace.yaml | clients/ts/tsconfig*.json | clients/ts/*.config.* | \
			docs/site/package.json | docs/site/pnpm-lock.yaml | docs/site/pnpm-workspace.yaml | docs/site/tsconfig*.json | docs/site/*.config.*)
			all_jobs
			;;
		LICENSE)
			select_class license
			;;
		release/repository/main-ci-gate.json)
			select_class release-policy
			;;
		scripts/ci/verify-docs.sh | scripts/ci/check-docs-live*.sh | scripts/ci/check-docs-pwa*.sh | scripts/ci/check-fallback-channel-test*.sh | scripts/ci/check-oss-policy*.sh)
			select_class docs-ci
			;;
		release/repository/fallback-channel-test.json)
			select_class release-policy
			;;
		# The preflight freshness check rebuilds this report (#1692).
		docs/reports/self-configuration/*)
			select_class self-config-report
			;;
		docs/* | CONTRIBUTING.md | GOVERNANCE.md | SECURITY.md | SUPPORT.md | TRADEMARK.md)
			select_class docs
			;;
		web/*)
			select_class web
			;;
		api/*)
			select_class api
			;;
		clients/ts/*)
			select_class client
			;;
		# The operator (Go under test by the kind e2e) and the kind e2e test
		# itself carry the *.go integration set PLUS the k8s_e2e job. The rotation
		# rollout subtest reuses the two rotation fixtures below.
		internal/operator/* | internal/isolation/k8s_* | internal/isolation/rotation_e2e_test.go | internal/isolation/rotation_executor_e2e_test.go)
			select_class operator
			;;
		# Generated CRDs feed the generated-freshness diff and chart validation,
		# and are applied by the kind e2e.
		chart/hikyo/crds/*)
			select_class crds
			;;
		# The kind e2e runner (shellcheck'd by lint like every scripts/ci/*.sh).
		scripts/ci/k8s-e2e.sh)
			select_class k8s-e2e-script
			;;
		scripts/ci/check_gitops_kind.py | scripts/deploy/* | install/gitops/*)
			select_class gitops
			;;
		scripts/ci/chart-kind.sh | scripts/ci/chart-network-policy.sh | scripts/ci/chartfixture/* | scripts/ci/hybridget/* | scripts/ci/networkpolicyfixture/* | internal/isolation/network_policy_cleanup_test.go)
			select_class chart-kind-script
			;;
		chart/*)
			select_class chart
			;;
		Dockerfile.release | .dockerignore | scripts/release/prepare-image-root.sh | scripts/release/prepare-image-root_test.sh)
			select_class image
			;;
		# The docs site renders the published stable version recorded here.
		release/trust/metadata.json)
			select_class release
			select_class docs
			;;
		release/* | scripts/release/* | scripts/lib/* | install/*)
			select_class release
			;;
		*.go | *.sql)
			select_class core
			;;
			*)
				all_jobs
				;;
		esac
	done
fi

if [ "$saw_path" = false ]; then
	all_jobs
fi

jq -cn \
	--slurpfile registry "$registry" \
	--arg classes "$classes" '
		($registry[0]) as $registry |
		($classes | split("\n") | map(select(length > 0))) as $classes |
		($registry.path_classes.full |
			map({key: ., value: false}) | from_entries) |
		reduce $classes[] as $class (.;
			reduce $registry.path_classes[$class][] as $job (.;
				.[$job] = true
			)
		)
	'
