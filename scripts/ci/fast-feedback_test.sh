#!/usr/bin/env bash
# Isolated synthetic history exercises feedback without contributor commits.
set -euo pipefail
script_dir=$(CDPATH='' cd -- "$(dirname "$0")" && pwd)
script="$script_dir/fast-feedback.sh"
work=$(mktemp -d "${TMPDIR:-/tmp}/hikyo-fast-feedback-test.XXXXXX")
trap 'rm -rf "$work"' EXIT
repo="$work/repo"
git init -q "$repo"
cd "$repo"
export GIT_AUTHOR_NAME='Feedback Fixture' GIT_AUTHOR_EMAIL='fixture@example.invalid'
export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
# Caller revision/tooling variables refer to another repository. Fixture cases
# provide their own explicit values instead of inheriting the CI workflow pair.
unset FAST_FEEDBACK_HEAD FAST_FEEDBACK_TOOLS_DIR
commit_fixture() {
	local tree revision
	git add .
	tree=$(git write-tree)
	if git rev-parse --verify HEAD >/dev/null 2>&1; then
		revision=$(printf 'feedback fixture\n' | git commit-tree "$tree" -p HEAD)
	else
		revision=$(printf 'feedback fixture\n' | git commit-tree "$tree")
	fi
	git update-ref HEAD "$revision"
}
printf '# Fixture\n' >README.md
printf '26.7.0\n' >.nvmrc
printf '{"packageManager":"pnpm@12.21.0"}\n' >package.json
printf 'module example.invalid/feedback-fixture\n\ngo 1.27.2\n' >go.mod
# Keep the imported library unchanged relative to base: changed-file linting
# must follow it even when it is not listed as a changed ShellCheck input.
# Its incomplete function deliberately fails parsing only when followed.
mkdir -p scripts/ci
cat >scripts/ci/source-fixture.sh <<'EOF'
#!/usr/bin/env bash
fixture_message() { printf 'source fixture reached\n'; }
fixture_invalid() {
EOF
# The packages static-invariants.sh runs. Its selection is exact: the numbered
# TestInvariant<N> tests in isolation run and lint gets the changed packages; a test outside
# those (an unnumbered invariant, a database suite, the whole-module vet pass) must stay unselected.
mkdir -p internal/boundary internal/isolation internal/lint
printf 'package boundary\n\nimport "testing"\n\nfunc TestBoundary(t *testing.T) {}\n' >internal/boundary/boundary_test.go
cat >internal/isolation/invariants_test.go <<'EOF'
package isolation

import "testing"

func TestInvariant01Fixture(t *testing.T) {}

func TestInvariantUnnumberedFixture(t *testing.T) { t.Fatal("unnumbered invariants stay in the full runs") }

func TestDatabaseSuiteFixture(t *testing.T) { t.Fatal("database suites must not run in feedback") }
EOF
cat >internal/lint/vetdriver_test.go <<'EOF'
package lint

import (
	"fmt"
	"os"
	"testing"
)

func TestVetDriverChangedPackages(t *testing.T) {
	fmt.Printf("vet packages: %s\n", os.Getenv("HIKYO_VET_PACKAGES"))
}

func TestVetDriverRepo(t *testing.T) { t.Fatal("the whole-module vet pass must not run in feedback") }
EOF
commit_fixture
base=$(git rev-parse HEAD)
export FAST_FEEDBACK_BASE="$base"
run_feedback() { bash "$script" "$@" >"$work/output" 2>&1; }
refuse() {
	local expected=$1
	shift
	if run_feedback "$@"; then
		printf 'fast-feedback fixture: unexpectedly accepted %s\n' "$expected" >&2
		exit 1
	fi
	grep -F "$expected" "$work/output" >/dev/null || { cat "$work/output" >&2; exit 1; }
}

run_feedback
grep -F 'selected checks passed' "$work/output" >/dev/null
# A candidate copy cannot replace policy loaded beside the immutable driver.
printf 'printf "candidate planning module executed\\n" >&2; exit 91\n' >scripts/ci/feedback-plan.sh
run_feedback --working-tree --plan
jq -e '.shell and (.lanes.tooling.checks | map(.id) | index("shellcheck") != null)' "$work/output" >/dev/null
rm scripts/ci/feedback-plan.sh
FAST_FEEDBACK_BASE=missing-feedback-ref refuse 'missing comparison base'
printf 'uncommitted\n' >dirty.txt
refuse 'checkout is dirty'
run_feedback --working-tree
printf 'untracked whitespace \n' >dirty.txt
cp dirty.txt dirty2.txt
refuse 'untracked file whitespace differs: dirty.txt' --working-tree
grep -F 'untracked file whitespace differs: dirty2.txt' "$work/output" >/dev/null
rm dirty.txt dirty2.txt

cat >scripts/ci/import-fixture.sh <<'EOF'
#!/usr/bin/env bash
# shellcheck source=scripts/ci/source-fixture.sh
source ./scripts/ci/source-fixture.sh
fixture_message
EOF
commit_fixture
refuse 'SC1094 (warning): Parsing of sourced file failed.'
# ShellCheck attaches sourced-file parse failures to the importing statement.
# Require that statement and its diagnostic together, not just any failure.
grep -F -A1 'source ./scripts/ci/source-fixture.sh' "$work/output" |
	grep -F 'SC1094 (warning): Parsing of sourced file failed.' >/dev/null
rm scripts/ci/import-fixture.sh
commit_fixture

printf 'whitespace \n' >README.md
commit_fixture
printf 'package fixture\n\nvar value=1\n' >unformatted.go
printf 'package fixture\n\nfunc {\n' >unparsed.go
commit_fixture
refuse 'trailing whitespace'
# Neither the whitespace error nor the file gofmt cannot parse hides the unformatted one.
grep -Fx './unformatted.go' "$work/output" >/dev/null
grep -F 'checks failed in the go lane: go-format' "$work/output" >/dev/null
# A failed lane exits early, and the whitespace error is still named at the end.
refuse 'the whitespace check failed' --lane=go
grep -F 'checks failed in the go lane: go-format' "$work/output" >/dev/null
rm unformatted.go unparsed.go
commit_fixture
refuse 'the whitespace check failed'
printf '# Good again\n' >README.md
commit_fixture
run_feedback
FAST_FEEDBACK_HEAD="$base" refuse 'checkout differs from requested revision'
FAST_FEEDBACK_HEAD="$base" refuse 'checkout differs from requested revision' --working-tree

printf 'package fixture\n\nvar value=1\n' >'space name.go'
commit_fixture
refuse 'changed Go files need gofmt'
gofmt -w 'space name.go'
commit_fixture
run_feedback
grep -F 'Go formatting passed (1 files)' "$work/output" >/dev/null
# A Go change also runs the static invariants, and a failing one fails feedback.
grep -F 'static-invariants.sh' "$work/output" >/dev/null
# Lint is handed exactly the changed packages (here the root package).
grep -Fx 'vet packages: ./.' "$work/output" >/dev/null
# With under 120 s of the deadline left after the build, vet is deferred, named in GITHUB_OUTPUT and reported (#1881).
: >"$work/gh-output" # the runner creates this file before the step
GITHUB_OUTPUT="$work/gh-output" FAST_FEEDBACK_DEADLINE=$(($(date +%s) + 60)) HIKYO_VET_PACKAGES=./. bash "$script_dir/static-invariants.sh" >"$work/output" 2>&1
grep -F 'scoped vet deferred to the next job step' "$work/output" >/dev/null
grep -Fx 'vet packages: ' "$work/output" >/dev/null
grep -Fx 'vet_deferred=./.' "$work/gh-output" >/dev/null
# Without a writable GITHUB_OUTPUT nothing can take the deferred scope, so the vet runs inline.
env -u GITHUB_OUTPUT FAST_FEEDBACK_DEADLINE=$(($(date +%s) + 60)) HIKYO_VET_PACKAGES=./. bash "$script_dir/static-invariants.sh" >"$work/output" 2>&1
grep -Fx 'vet packages: ./.' "$work/output" >/dev/null
if grep -F 'deferred' "$work/output" >/dev/null; then exit 1; fi
FAST_FEEDBACK_DEADLINE=$(($(date +%s) + 600)) HIKYO_VET_PACKAGES=./. bash "$script_dir/static-invariants.sh" >"$work/output" 2>&1
grep -Fx 'vet packages: ./.' "$work/output" >/dev/null
printf 'package isolation\n\nimport "testing"\n\nfunc TestInvariant01Fixture(t *testing.T) { t.Fatal("static invariant broken") }\n' >internal/isolation/invariants_test.go
commit_fixture
refuse 'static invariant broken'
# A suite that does not compile fails the check without hiding what the others report.
printf 'package isolation\n\nvar _ int = "does not compile"\n' >internal/isolation/broken_test.go
printf 'package boundary\n\nimport "testing"\n\nfunc TestBoundary(t *testing.T) { t.Fatal("boundary broken") }\n' >internal/boundary/boundary_test.go
commit_fixture
refuse 'internal/isolation was not built, so its checks did NOT run'
grep -F 'broken_test.go:3' "$work/output" >/dev/null
grep -F 'boundary broken' "$work/output" >/dev/null
grep -Fx 'vet packages: ./internal/boundary ./internal/isolation ./.' "$work/output" >/dev/null
# A failed build still hands a vet it cannot fit to the later step, which runs after a failure too.
: >"$work/gh-output"
if GITHUB_OUTPUT="$work/gh-output" FAST_FEEDBACK_DEADLINE=$(($(date +%s) + 60)) HIKYO_VET_PACKAGES=./. bash "$script_dir/static-invariants.sh" >"$work/output" 2>&1; then exit 1; fi
grep -F 'boundary broken' "$work/output" >/dev/null
grep -Fx 'vet_deferred=./.' "$work/gh-output" >/dev/null
# An interrupt during the build starts no suite, also when go handles it and exits 1. The run gets
# its own process group, and the default SIGINT that a background job lacks.
mkdir "$work/interrupt-bin"
printf '#!/bin/sh\n"%s" "$@"\ntrap "" INT\nkill -INT 0\nexit 1\n' "$(command -v go)" >"$work/interrupt-bin/go"
chmod +x "$work/interrupt-bin/go"
status=0
PATH="$work/interrupt-bin:$PATH" python3 -c 'import os, signal, sys
os.setpgid(0, 0)
signal.signal(signal.SIGINT, signal.SIG_DFL)
os.execvp(sys.argv[1], sys.argv[1:])' bash "$script_dir/static-invariants.sh" >"$work/output" 2>&1 || status=$?
[ "$status" -eq 130 ] || { cat "$work/output" >&2; exit 1; }
if grep -F 'boundary broken' "$work/output" >/dev/null; then exit 1; fi
rm internal/isolation/broken_test.go
printf 'package boundary\n\nimport "testing"\n\nfunc TestBoundary(t *testing.T) {}\n' >internal/boundary/boundary_test.go
printf 'package isolation\n\nimport "testing"\n\nfunc TestInvariant01Fixture(t *testing.T) {}\n\nfunc TestDatabaseSuiteFixture(t *testing.T) { t.Fatal("database suites must not run in feedback") }\n' >internal/isolation/invariants_test.go
commit_fixture
run_feedback

# gofmt accepts a repository import inside the standard-library block (#1721);
# the import check does not, and leaves generated files to their generator.
mkdir lib
printf 'package lib\n\nconst Value = 1\n' >lib/lib.go
printf 'package fixture\n\nimport (\n\t"errors"\n\t"example.invalid/feedback-fixture/lib"\n\t"fmt"\n)\n\nvar _ = fmt.Sprint(errors.New(""), lib.Value)\n' >imports.go
[ -z "$(gofmt -l imports.go)" ]
commit_fixture
refuse 'Go import formatting differs'
grep -Fx './imports.go' "$work/output" >/dev/null
{ printf '// Code generated by fixture. DO NOT EDIT.\n\n'; cat imports.go; } >"$work/generated.go"
mv "$work/generated.go" imports.go
commit_fixture
run_feedback
rm -r lib imports.go
commit_fixture

cat >compile_test.go <<'EOF'
package fixture

import "testing"

func TestCompilation(t *testing.T) { missing(t) }
EOF
commit_fixture
refuse 'undefined: missing'
rm compile_test.go
commit_fixture
run_feedback

# Archive export can accept unresolved external targets. Feedback must still
# link every selected test binary, even when discarded debug data is omitted.
cat >link_test.go <<'EOF'
package fixture

import (
	"testing"
	_ "unsafe"
)

//go:linkname missingLinkTarget example.invalid/missing.linkTarget
func missingLinkTarget()

func TestLinkerProof(t *testing.T) { missingLinkTarget() }
EOF
commit_fixture
refuse 'relocation target example.invalid/missing.linkTarget not defined'
rm link_test.go
commit_fixture
run_feedback

# An unchanged file moved between packages can break the old package. Both
# rename owners must be compiled, even when the destination compiles cleanly.
mkdir old new
printf 'package fixture\n\nconst Value = 1\n' >old/definition.go
printf 'package fixture\n\nfunc consumer() int { return Value }\n' >old/consumer.go
commit_fixture
rename_base=$(git rev-parse HEAD)
mv old/definition.go new/definition.go
FAST_FEEDBACK_BASE="$rename_base" refuse 'undefined: Value' --working-tree
commit_fixture
FAST_FEEDBACK_BASE="$rename_base" refuse 'undefined: Value'
rm -r old new
commit_fixture

# Module integrity stays in the bounded lane. Full unchanged-consumer checks
# have their own dependency compatibility workflow and regression fixtures.
printf '\n// Updated dependency selection.\n' >>go.mod
commit_fixture
run_feedback --lane=go
grep -F 'running go mod verify' "$work/output" >/dev/null

# Changing source and dependencies together must still compile the changed owner.
printf 'package fixture\n\nvar brokenOwner = missingDependencyOwner\n' >dependency_owner.go
commit_fixture
refuse 'undefined: missingDependencyOwner' --lane=go
rm dependency_owner.go
commit_fixture

mkdir web
printf 'export const value = 1;\n' >web/fixture.ts
commit_fixture
run_feedback --plan
jq -e '.web == true and .client == false and .go == true' "$work/output" >/dev/null
refuse 'client dependencies missing'

# Frontend package commands are reused and their failures cannot become green.
mkdir -p clients/ts/node_modules web/node_modules "$work/bin"
cat >"$work/bin/pnpm" <<'EOF'
#!/bin/sh
if [ "$1" = --version ]; then printf '12.21.0\n'; exit 0; fi
if [ "$4" = test ]; then printf 'frontend unit failure\n'; exit 43; fi
EOF
chmod +x "$work/bin/pnpm"
cat >"$work/bin/node" <<'EOF'
#!/bin/sh
test "$1" = --version
printf 'v26.7.0\n'
EOF
chmod +x "$work/bin/node"
PATH="$work/bin:$PATH" refuse 'frontend unit failure' --working-tree
rm -r clients web/node_modules

# Deletions remain range-whitespace checked but are not handed to formatters.
rm web/fixture.ts
rmdir web
commit_fixture
run_feedback

# Deleting a file that existed on the comparison base still selects its owner.
mkdir -p web
printf 'export const before = 1;\n' >web/before.ts
commit_fixture
deletion_base=$(git rev-parse HEAD)
rm web/before.ts
commit_fixture
FAST_FEEDBACK_BASE="$deletion_base" refuse 'client dependencies missing'
rmdir web

mkdir -p .github/workflows scripts/ci
printf 'name: fixture\n' >.github/workflows/fixture.yml
cat >scripts/ci/run-go-tool.sh <<'EOF'
#!/bin/sh
test "$1" = actionlint
printf 'pinned actionlint invoked\n'
exit 23
EOF
chmod +x scripts/ci/run-go-tool.sh
commit_fixture
# The workflow check's failure must propagate after changed-shell validation.
refuse 'pinned actionlint invoked'

# A workflow-only change needs pinned ShellCheck for actionlint's inline
# shell analysis, even though no standalone shell script changed.
workflow_only_base=$(git rev-parse HEAD)
printf '# workflow-only update\n' >>.github/workflows/fixture.yml
commit_fixture
FAST_FEEDBACK_BASE="$workflow_only_base" run_feedback --plan
jq -e '.workflows == true and .shell == false' "$work/output" >/dev/null
cat >"$work/bin/shellcheck" <<'EOF'
#!/bin/sh
printf 'version: 0.10.0\n'
EOF
chmod +x "$work/bin/shellcheck"
FAST_FEEDBACK_BASE="$workflow_only_base" PATH="$work/bin:$PATH" refuse 'ShellCheck 0.11.0 is required'
if grep -F 'pinned actionlint invoked' "$work/output"; then exit 1; fi
rm "$work/bin/shellcheck"

# Tooling can come from a separate immutable checkout while workflow inputs
# remain the tested checkout. Verify both the owner working directory and data.
mkdir -p "$work/tooling/scripts/ci"
FAST_FEEDBACK_TOOLS_DIR="$work/tooling/scripts/ci" refuse 'missing feedback planning module in tooling checkout' --plan
cp "$script_dir/feedback-plan.sh" "$script_dir/check-go-imports.sh" "$work/tooling/scripts/ci/"
cat >"$work/tooling/scripts/ci/run-go-tool.sh" <<'EOF'
#!/bin/sh
test "$1" = actionlint
test "$PWD" = "$FIXTURE_TOOLS_ROOT"
test "$2" = "$FIXTURE_SOURCE_ROOT/.github/workflows/fixture.yml"
printf 'separate tooling owner and exact source workflow verified\n'
exit 24
EOF
chmod +x "$work/tooling/scripts/ci/run-go-tool.sh"
FIXTURE_TOOLS_ROOT="$work/tooling" FIXTURE_SOURCE_ROOT="$repo" \
	FAST_FEEDBACK_TOOLS_DIR="$work/tooling/scripts/ci" \
	refuse 'separate tooling owner and exact source workflow verified'

# Docs-only inputs use the real checker from the tooling owner against source.
rm -rf .github scripts/ci
cp "$script_dir/../../.nvmrc" .nvmrc
# A consumed docs input present at the base, so only the later loop changes it.
mkdir -p internal/cli/testdata
printf '# Fixture\n\nContent\n' >internal/cli/testdata/help.txt
commit_fixture
docs_base=$(git rev-parse HEAD)
for path in SECURITY.md SUPPORT.md GOVERNANCE.md TRADEMARK.md CONTRIBUTING.md LICENSE docs/status/README.md docs/release/signing.md docs/release/online-signing.md docs/release/apple-signing.md docs/release/legacy-offline-signing.md install/upgrade-nightly.sh; do
	mkdir -p "$(dirname "$path")"
	printf '# Fixture\n\nContent\n' >"$path"
done
printf '#!/bin/sh\nexit 0\n' >install/upgrade-nightly.sh
mkdir -p docs/site/scripts
printf 'throw new Error("source generator executed");\n' >docs/site/scripts/prepare-content.mjs
printf '# Contributing\n\n[Feedback](scripts/dev/README.md)\n' >CONTRIBUTING.md
commit_fixture
FAST_FEEDBACK_BASE="$docs_base" run_feedback --plan
jq -e '.docs == true and .web == false and .client == false' "$work/output" >/dev/null
FAST_FEEDBACK_BASE="$docs_base" FAST_FEEDBACK_TOOLS_DIR="$script_dir" run_feedback
[ ! -e docs/site/public ] && [ ! -e docs/site/src ]
printf '# Contributing\n\n[Broken](missing.md)\n' >CONTRIBUTING.md
commit_fixture
FAST_FEEDBACK_BASE="$docs_base" FAST_FEEDBACK_TOOLS_DIR="$script_dir" refuse 'relative links have no site mapping'
[ ! -e docs/site/public ] && [ ! -e docs/site/src ]
# Each consumed policy/site/runtime input, including deletions, selects docs.
selection_base=$(git rev-parse HEAD)
for path in SECURITY.md SUPPORT.md GOVERNANCE.md TRADEMARK.md CONTRIBUTING.md LICENSE internal/cli/testdata/help.txt docs/status/README.md docs/release/signing.md docs/release/online-signing.md docs/release/apple-signing.md docs/release/legacy-offline-signing.md install/upgrade-nightly.sh docs/site/scripts/prepare-content.mjs .nvmrc package.json pnpm-lock.yaml pnpm-workspace.yaml; do
	if [ -f "$path" ]; then
		mv "$path" "$work/input-backup"
		FAST_FEEDBACK_BASE="$selection_base" run_feedback --working-tree --plan
		mv "$work/input-backup" "$path"
	else
		printf 'fixture\n' >"$path"
		FAST_FEEDBACK_BASE="$selection_base" run_feedback --working-tree --plan
		rm "$path"
	fi
	jq -e '.docs == true' "$work/output" >/dev/null
done

# New Python contracts select their finite owner suite and propagate failure.
release_admission_base=$(git rev-parse HEAD)
mkdir -p scripts/ci/release-admission
cat >scripts/ci/release-admission/run_checks.py <<'EOF'
raise SystemExit('fixture release admission failure')
EOF
FAST_FEEDBACK_BASE="$release_admission_base" run_feedback --working-tree --plan
jq -e '.releaseAdmission == true and .web == false and .client == false and .go == false' "$work/output" >/dev/null
FAST_FEEDBACK_BASE="$release_admission_base" refuse 'fixture release admission failure' --working-tree --lane=go
FAST_FEEDBACK_BASE="$release_admission_base" refuse 'fixture release admission failure' --working-tree --lane=go --go-scope=tooling
FAST_FEEDBACK_BASE="$release_admission_base" run_feedback --working-tree --lane=go --go-scope=application
rm -r scripts/ci/release-admission

# The external collector owns a finite Python suite in the tooling lane.
collector_base=$(git rev-parse HEAD)
mkdir -p scripts/ops/audit-collector
cat >scripts/ops/audit-collector/test_receiver.py <<'EOF'
import unittest
class CollectorFixture(unittest.TestCase):
    def test_receiver(self):
        self.fail('fixture collector failure')
EOF
FAST_FEEDBACK_BASE="$collector_base" run_feedback --working-tree --plan
jq -e '.auditCollector == true and .web == false and .client == false and .go == false' "$work/output" >/dev/null
FAST_FEEDBACK_BASE="$collector_base" refuse 'fixture collector failure' --working-tree --lane=go --go-scope=tooling
FAST_FEEDBACK_BASE="$collector_base" run_feedback --working-tree --lane=go --go-scope=application
rm -r scripts/ops

printf 'fast-feedback fixture: clean/ref/dirty/whitespace/Go/filename/dependency/deletion/workflow/docs failure cases passed\n'

bash "$script_dir/fast-feedback-lanes_test.sh"
bash "$script_dir/fast-feedback-plan_test.sh"
sh "$script_dir/check-docs-impact_test.sh"
bash "$script_dir/check-self-config-report_test.sh"
bash "$script_dir/fast-feedback-deadline_test.sh"
bash "$script_dir/dependency-compatibility_test.sh"
bash "$script_dir/check-client-generated_test.sh"
