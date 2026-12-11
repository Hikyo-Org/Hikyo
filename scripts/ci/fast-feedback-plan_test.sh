#!/usr/bin/env bash
# Exercise the planning interface without executing checks or bootstrapping tools.
set -euo pipefail
script_dir=$(CDPATH='' cd -- "$(dirname "$0")" && pwd)
# The planner skips the sweep when its file is absent; a rename here must not do that.
[ -f "$script_dir/../../internal/isolation/cache_discipline_test.go" ] || { printf 'feedback plan fixture: invariant 12 sweep file is missing\n' >&2; exit 1; }
work=$(mktemp -d "${TMPDIR:-/tmp}/hikyo-feedback-plan.XXXXXX")
trap 'rm -rf "$work"' EXIT
fail() { printf 'feedback plan fixture: %s\n' "$*" >&2; exit 1; }
# shellcheck source=scripts/ci/feedback-plan.sh
source "$script_dir/feedback-plan.sh"
mkdir -p "$work/repo with spaces/app" "$work/repo with spaces/scripts/tool" "$work/repo with spaces/internal/config" "$work/bin"
cd "$work/repo with spaces"
printf 'package app\n' >app/owner.go
printf 'package config\n' >internal/config/variables.go
printf 'package tool\n' >scripts/tool/owner.go
printf 'package scripts\n' >scripts/owner.go
printf 'package tool\n' >"scripts/tool/line
break.go"
printf '#!/bin/sh\n' >'-space name.sh'
printf '#!/bin/sh\n' >"line
break.sh"
real_jq=$(command -v jq)
# A planning-only invocation must never ask runtime/dependency tools for data.
for tool in go node pnpm jq; do
	printf '#!/bin/sh\nprintf "planning invoked runtime tool\\n" >&2\nexit 91\n' >"$work/bin/$tool"
	chmod +x "$work/bin/$tool"
done
plan() {
	local scope=$1
	shift
	: >"$work/changed"
	if [ "$#" -gt 0 ]; then printf '%s\0' "$@" >"$work/changed"; fi
	PATH="$work/bin:$PATH" feedback_plan_build "$work/changed"
	PATH="$work/bin:$PATH" feedback_plan_json "$scope" >"$work/plan"
	# Every lane's prerequisites must be exactly the union required by its
	# ordered checks, with no omitted dependency or unrelated setup request.
	"$real_jq" -e '
		.lanes | keys == ["frontend", "go", "tooling"]' "$work/plan" >/dev/null
	"$real_jq" -e '
		all(.lanes[];
			([.checks[].prerequisites[]] | unique) ==
			([.prerequisites | to_entries[] | select(.value).key] | sort)) and
		(.lanes.go | .lane == "go" and .goScope == "application") and
		(.lanes.tooling | .lane == "go" and .goScope == "tooling") and
		(.lanes.frontend | .lane == "frontend" and .goScope == "all")' "$work/plan" >/dev/null
	# Independent contract: a producer cannot omit a dependency from both
	# check details and the lane union and still satisfy the consistency test.
	# shellcheck disable=SC2016 # jq resolves the required argument, not Bash.
	"$real_jq" -e --argjson required '{
		"audit-collector": ["python"], "docs-impact": [],
		"release-admission": ["python", "releaseDependencies"],
		"go-format": ["go"], "go-imports": ["go"], "go-mod-verify": ["go"], "go-mod-tidy": ["go"], "go-compile": ["go"], "desktop-compile": ["go"], "cache-sweep": ["go"],
		"shellcheck": ["shellcheck"], "actionlint": ["go", "shellcheck"],
		"docs": ["node"], "self-config-report": ["go", "node"], "static-invariants": ["go"],
		"client-generated": ["clientDependencies", "node", "pnpm", "jq"],
		"client-typecheck": ["clientDependencies", "node", "pnpm", "jq"],
		"client-test": ["clientDependencies", "node", "pnpm", "jq"],
		"web-typecheck": ["clientDependencies", "webDependencies", "node", "pnpm", "jq"],
		"web-lint": ["clientDependencies", "webDependencies", "node", "pnpm", "jq"],
		"web-test": ["clientDependencies", "webDependencies", "node", "pnpm", "jq"]
	}' 'all(.lanes[].checks[]; .prerequisites == $required[.id])' "$work/plan" >/dev/null
}
expect() { "$real_jq" -e "$1" "$work/plan" >/dev/null || { cat "$work/plan" >&2; fail "$1"; }; }
plan all
expect '([del(.lanes)[]] | all(. == false)) and all(.lanes[]; .checks == [])'
plan all app/owner.go
# A Go-only change cannot stale the generated client: the frontend lane stays empty.
expect '.lanes.frontend.checks == []'
expect '.go and (.lanes.go.checks | map(.id)) == ["go-format", "go-imports", "go-compile"] and (.lanes.tooling.checks | map(.id)) == ["static-invariants"] and .lanes.go.prerequisites.go'
plan application scripts/tool/owner.go
expect '.go == false and .lanes.go.checks == [] and (.lanes.tooling.checks | map(.id)) == ["go-format", "go-imports", "go-compile", "static-invariants"]'
plan tooling app/owner.go
expect '.go == false and (.lanes.go.checks | map(.id)) == ["go-format", "go-imports", "go-compile"] and (.lanes.tooling.checks | map(.id)) == ["static-invariants"]'
plan application scripts/owner.go
expect '.go == false and .lanes.go.checks == [] and (.lanes.tooling.checks | map(.id)) == ["go-format", "go-imports", "go-compile", "static-invariants"]'
feedback_plan_select go tooling
[ "${#go_packages[@]}" -eq 1 ] && [ "${go_packages[0]}" = ./scripts ]
plan tooling go.mod
expect '.go and (.lanes.tooling.checks | map(.id)) == ["static-invariants"] and (.lanes.go.checks | map(.id)) == ["go-mod-tidy", "go-mod-verify"]'
expect '.lanes.frontend.checks == []'
plan all .github/workflows/check.yml
expect '.workflows and (.lanes.tooling.checks | map(.id)) == ["actionlint"] and .lanes.tooling.prerequisites.go and .lanes.tooling.prerequisites.shellcheck and (.lanes.go.prerequisites.go | not)'
for report_input in docs/reports/self-configuration/build.mjs internal/config/variables.go scripts/self-config-inventory/main.go; do
	plan all "$report_input"
	expect '(.lanes.go.checks | map(.id) | index("self-config-report")) != null and .lanes.go.prerequisites.node'
done
plan all CONTRIBUTING.md
expect '.docs and (.lanes.tooling.checks | map(.id)) == ["docs"] and .lanes.tooling.prerequisites.node and (.lanes.tooling.prerequisites.pnpm | not)'
plan all web/file.ts
expect '.web and (.client | not) and (.lanes.frontend.checks | map(.id)) == ["web-typecheck", "web-lint", "web-test"] and .lanes.frontend.prerequisites.clientDependencies and .lanes.frontend.prerequisites.webDependencies'
plan all internal/cli/testdata/help.txt
expect '(.lanes.go.checks | map(.id)) == ["docs-impact"] and .docs and (.lanes.tooling.checks | map(.id)) == ["docs"] and .lanes.go.prerequisites.go == false'
plan all internal/config/variables.go
expect '(.lanes.go.checks | map(.id)) == ["go-format", "go-imports", "go-compile", "docs-impact", "self-config-report"]'
plan tooling internal/cli/testdata/help.txt scripts/owner.go
expect '(.lanes.go.checks | map(.id)) == ["docs-impact"] and (.lanes.tooling.checks | map(.id)) == ["go-format", "go-imports", "go-compile", "docs", "static-invariants"]'
plan all api/openapi.yaml
# desktop/ does not exist yet on this tree (main, dev before the shell lands): even
# root packages the module imports select no desktop check.
expect '.client and .web and (.desktop | not) and (.lanes.go.checks | map(.id)) == ["docs-impact"] and (.lanes.frontend.checks | map(.id)) == ["client-generated", "client-typecheck", "client-test", "web-typecheck", "web-lint", "web-test"]'
# The contract and the generator's own inputs select the freshness check; web-only and
# toolchain-only changes do not.
plan all clients/ts/openapi-ts.config.ts
expect '(.lanes.frontend.checks | map(.id)) == ["client-generated", "client-typecheck", "client-test", "web-typecheck", "web-lint", "web-test"]'
plan all clients/ts/scripts/generate-operations.ts
expect '(.lanes.frontend.checks | map(.id)) | index("client-generated") == 0'
plan all web/file.ts
expect '(.lanes.frontend.checks | map(.id)) | index("client-generated") == null'
plan all pnpm-lock.yaml
expect '(.lanes.frontend.checks | map(.id)) | index("client-generated") == null'
# From here on the nested module exists.
mkdir -p desktop
: >desktop/go.mod
plan all api/openapi.yaml
expect '(.lanes.go.checks | map(.id)) == ["desktop-compile", "docs-impact"] and .desktop and .client and .web'
plan all docs/operations/audit-collector.md scripts/ci/release-admission/test_release_records.py
expect '.auditCollector and .releaseAdmission and (.lanes.tooling.checks | map(.id)) == ["audit-collector", "release-admission"] and .lanes.tooling.prerequisites.python and .lanes.tooling.prerequisites.releaseDependencies'
plan all app/owner.go scripts/tool/owner.go "scripts/tool/line
break.go" go.sum '-space name.sh' "line
break.sh" .github/workflows/check.yml scripts/ci/release-admission/run_checks.py docs/site/a.md clients/ts/a.ts docs/operations/audit-collector.md desktop/probes/driven/main.go
expect 'all(del(.lanes)[]; . == true) and (.lanes.go.checks | map(.id)) == ["go-format", "go-imports", "go-mod-tidy", "go-mod-verify", "go-compile", "desktop-compile"] and (.lanes.tooling.checks | map(.id)) == ["audit-collector", "release-admission", "go-format", "go-imports", "go-compile", "shellcheck", "actionlint", "docs", "static-invariants"]'
feedback_plan_select go tooling
[ "${#go_files[@]}" -eq 2 ] && [ "${#go_packages[@]}" -eq 1 ] && [ "${#shell_files[@]}" -eq 2 ]
[ "${go_files[1]}" = "./scripts/tool/line
break.go" ]
# A deleted file still selects its remaining owner; a fully removed package
# selects neither formatting nor compilation.
plan all app/deleted.go removed/final.go
expect '.go and (.lanes.go.checks | map(.id)) == ["go-compile"]'
feedback_plan_select go application
[ "${#go_files[@]}" -eq 0 ] && [ "${#go_packages[@]}" -eq 1 ] && [ "${go_packages[0]}" = ./app ]
# Packages go list ./... skips are formatted but never compiled by path.
mkdir -p internal/lint/testdata/fixture .hidden/pkg _scratch
printf '//go:build ignore\n\npackage fixture\n' >internal/lint/testdata/fixture/ignored.go
printf 'package pkg\n' >.hidden/pkg/a.go
printf 'package scratch\n' >_scratch/a.go
plan all internal/lint/testdata/fixture/ignored.go .hidden/pkg/a.go _scratch/a.go
expect '.go == false and (.lanes.go.checks | map(.id)) == ["go-format", "go-imports"]'
feedback_plan_select go application
[ "${#go_files[@]}" -eq 3 ] && [ "${#go_packages[@]}" -eq 0 ]
plan all app/owner.go
feedback_plan_select go application
[ "${#go_packages[@]}" -eq 1 ] && [ "${go_packages[0]}" = ./app ]
# desktop/ is a nested module: its Go files are formatted from the root but compiled
# only by the desktop check, never by the root go-compile, which cannot load them.
mkdir -p desktop/internal/shell internal/crypto
printf 'package shell\n' >desktop/internal/shell/proxy.go
printf 'package main\n' >desktop/main_darwin.go
printf 'package shell\n' >desktop/internal/shell/shellroutes.go
printf 'package crypto\n' >internal/crypto/seal.go
plan all desktop/internal/shell/proxy.go
expect '.desktop and (.go | not) and (.lanes.go.checks | map(.id)) == ["go-format", "go-imports", "desktop-compile"] and (.lanes.tooling.checks | length) == 0 and .lanes.go.prerequisites.go'
feedback_plan_select go application
[ "${#go_files[@]}" -eq 1 ] && [ "${#go_packages[@]}" -eq 0 ]
# A root package the desktop module imports checks both modules.
plan all internal/crypto/seal.go
expect '.desktop and .go and (.lanes.go.checks | map(.id)) == ["go-format", "go-imports", "go-compile", "desktop-compile"]'
plan all desktop/main_darwin.go
expect '.desktop and (.lanes.go.checks | map(.id)) == ["go-format", "go-imports", "desktop-compile", "docs-impact"]'
plan all desktop/README.md
expect '.desktop and (.lanes.go.checks | map(.id)) == ["desktop-compile"]'
# Either module's manifests select the tidy check, and only those.
for manifest in desktop/go.mod desktop/go.sum; do
	plan all "$manifest"
	expect '(.lanes.go.checks | map(.id)) == ["go-mod-tidy", "desktop-compile"] and .lanes.go.prerequisites.go'
done
plan all go.mod
expect '(.lanes.go.checks | map(.id)) == ["go-mod-tidy", "go-mod-verify"] and (.lanes.tooling.checks | map(.id)) == ["static-invariants"]'
plan all app/owner.go
expect '(.desktop | not) and (.lanes.go.checks | map(.id)) == ["go-format", "go-imports", "go-compile"]'
# Without desktop/go.mod (main before the shell lands) the same paths select nothing for it.
rm desktop/go.mod
plan all internal/crypto/seal.go
expect '(.desktop | not) and .go and (.lanes.go.checks | map(.id)) == ["go-format", "go-imports", "go-compile"]'
# The desktop shell'"'"'s wire contract and launch environment are documented surfaces.
plan all desktop/main_darwin.go
expect '.lanes.go.checks | map(.id) | index("docs-impact") != null'
plan all desktop/internal/shell/shellroutes.go
expect '.lanes.go.checks | map(.id) | index("docs-impact") != null'
# The static registry suites read Go sources and the store's query files. They run on the
# tooling runner only, so the application lane's critical path never carries them.
plan all internal/store/migrations/0001_init.sql
expect '(.lanes.tooling.checks | map(.id)) == ["static-invariants"] and .lanes.tooling.prerequisites.go and .lanes.go.checks == []'
plan all internal/lint/testdata/fixture/want.txt
expect '.lanes.tooling.checks == [] and .lanes.go.checks == []'
plan all removed/final.go
expect '(.lanes.tooling.checks | map(.id)) == ["static-invariants"]'
plan all go.sum
expect '(.lanes.tooling.checks | map(.id)) == ["static-invariants"] and (.lanes.go.checks | map(.id)) == ["go-mod-tidy", "go-mod-verify"]'
plan all README.md docs/guide.md internal/cli/testdata/help.txt web/file.ts
expect '(.lanes.tooling.checks | map(.id) | index("static-invariants")) == null and (.lanes.go.checks | map(.id) | index("static-invariants")) == null'
plan application app/owner.go
feedback_plan_select go application
[ "${#feedback_checks[@]}" -eq 3 ] && [ "${feedback_checks[2]}" = go-compile ]
# Where the sweep file exists, any Go change, scripts/ included, selects it once,
# in the application lane.
mkdir -p internal/isolation
printf 'package isolation\n' >internal/isolation/cache_discipline_test.go
plan all app/owner.go
expect '(.lanes.go.checks | map(.id)) == ["go-format", "go-imports", "go-compile", "cache-sweep"] and (.lanes.tooling.checks | map(.id)) == ["static-invariants"]'
plan all scripts/tool/owner.go
expect '(.lanes.go.checks | map(.id)) == ["cache-sweep"] and .lanes.go.prerequisites.go and (.lanes.tooling.checks | map(.id)) == ["go-format", "go-imports", "go-compile", "static-invariants"]'
plan all removed/final.go
expect '(.lanes.go.checks | map(.id)) == ["cache-sweep"]'
plan all CONTRIBUTING.md
expect '.lanes.go.checks == []'
# desktop/ is a nested module the sweep skips.
plan all desktop/main.go
expect '.lanes.go.checks | map(.id) | index("cache-sweep") == null'
# The driver's verdict from the merge base wins over the candidate's files, both ways.
feedback_sweep_trusted=false
plan all app/owner.go
expect '.lanes.go.checks | map(.id) | index("cache-sweep") == null'
feedback_sweep_trusted=true
rm internal/isolation/cache_discipline_test.go
plan all app/owner.go
expect '.lanes.go.checks | map(.id) | index("cache-sweep") != null'
unset feedback_sweep_trusted
plan all app/owner.go
expect '.lanes.go.checks | map(.id) | index("cache-sweep") == null'
# Unknown declarative identifiers must never become silent successful no-ops.
if (feedback_check_prerequisites unknown) >"$work/output" 2>&1; then fail 'accepted unknown check'; fi
if (feedback_plan_hosted_lane unknown) >"$work/output" 2>&1; then fail 'accepted unknown hosted lane'; fi
printf 'fast-feedback plan fixtures: domain compatibility, ordered checks, prerequisites, scopes and path conservation passed\n'
