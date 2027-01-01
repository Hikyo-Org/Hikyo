#!/usr/bin/env bash
# Developer feedback only. Full current-main candidate CI remains the merge gate.
# Node dependencies must already be installed; no source fixes or generation.
# Go checks may download modules/toolchains and populate normal Go caches.
set -euo pipefail

working_tree=false
plan_only=false
lane=all
go_scope=all
for argument in "$@"; do
	case "$argument" in
		--working-tree) working_tree=true ;;
		--plan) plan_only=true ;;
		--lane=*) lane=${argument#--lane=} ;;
		--go-scope=*) go_scope=${argument#--go-scope=} ;;
		*) printf 'usage: %s [--working-tree] [--plan] [--lane=all|go|frontend] [--go-scope=all|application|tooling]\n' "$0" >&2; exit 2 ;;
	esac
done

fail() { printf 'fast-feedback: %s\n' "$*" >&2; exit 1; }
need() { command -v "$1" >/dev/null 2>&1 || fail "missing $1; prepare the pinned contributor toolchain first"; }
case "$lane" in
	all | go | frontend) ;;
	*) fail 'invalid lane; expected all, go or frontend' ;;
esac
case "$go_scope" in
	all | application | tooling) ;;
	*) fail 'invalid Go scope; expected all, application or tooling' ;;
esac
[ "$lane" != frontend ] || [ "$go_scope" = all ] || fail 'frontend lane cannot select a Go scope'
# Planning code belongs to the immutable helper, even when the current working
# directory is a different, older or candidate-controlled source checkout.
feedback_tooling_dir=$(CDPATH='' cd -- "${FAST_FEEDBACK_TOOLS_DIR:-$(dirname "${BASH_SOURCE[0]}")}" && pwd)
[ -r "$feedback_tooling_dir/feedback-plan.sh" ] || fail 'missing feedback planning module in tooling checkout'
# shellcheck source=scripts/ci/feedback-plan.sh
source "$feedback_tooling_dir/feedback-plan.sh"

# CI supplies one absolute deadline before setup. Local feedback without that
# timestamp keeps its existing tool requirements and has no imposed deadline.
supervised=false
timeout_tool=''
if [ "${FAST_FEEDBACK_DEADLINE+x}" = x ]; then
	[[ "$FAST_FEEDBACK_DEADLINE" =~ ^[1-9][0-9]{0,10}$ ]] || fail 'invalid FAST_FEEDBACK_DEADLINE; expected a positive epoch timestamp'
	remaining=$((FAST_FEEDBACK_DEADLINE - $(date +%s)))
	[ "$remaining" -gt 0 ] || fail 'deadline exhausted before checks; selected checks did not complete'
	if [ "$plan_only" = false ]; then
		timeout_tool=$(command -v timeout || command -v gtimeout) || fail 'CI deadline needs GNU timeout (or gtimeout)'
		((BASH_VERSINFO[0] > 5 || (BASH_VERSINFO[0] == 5 && BASH_VERSINFO[1] >= 1))) || fail 'CI deadline needs Bash 5.1 or newer'
		group=$(ps -o pgid= -p "$BASHPID" | tr -d ' ')
		if [ "${FAST_FEEDBACK_SUPERVISOR_PID:-}" != "$PPID" ] || [ "$group" != "$PPID" ]; then
			# GNU timeout owns an isolated process group. Both parallel lanes and
			# their descendants stay in it, including on a failed lane or timeout.
			status=0
			# shellcheck disable=SC2016 # Expanded in the supervised child.
			"$timeout_tool" --kill-after=5s "${remaining}s" "$BASH" -c \
				'export FAST_FEEDBACK_SUPERVISOR_PID=$PPID; exec "$@"' _ \
				"$BASH" "$0" "$@" &
			supervisor_pid=$!
			wait "$supervisor_pid" || status=$?
			deadline_expired=false
			# Attribute the result before cleanup spends time escalating descendants.
			if { [ "$status" -eq 124 ] || [ "$status" -eq 137 ]; } && [ "$(date +%s)" -ge "$FAST_FEEDBACK_DEADLINE" ]; then
				deadline_expired=true
			fi
			if [ "$status" -ne 0 ]; then
				# The wrapper is outside the monitor's isolated group. Escalate
				# here even if a TERM handler already made the monitor exit.
				kill -TERM -- "-$supervisor_pid" 2>/dev/null || true
				sleep 1
				kill -KILL -- "-$supervisor_pid" 2>/dev/null || true
			fi
			if [ "$deadline_expired" = true ]; then
				fail 'deadline exhausted; incomplete selected checks cannot pass'
			fi
			exit "$status"
		fi
		supervised=true
	fi
fi
repo_root=$(git rev-parse --show-toplevel)
cd "$repo_root"
base=$(git rev-parse --verify "${FAST_FEEDBACK_BASE:-hikyo-upstream/main}^{commit}") || fail 'missing comparison base; fetch canonical main using CONTRIBUTING.md'
head=$(git rev-parse --verify "${FAST_FEEDBACK_HEAD:-HEAD}^{commit}") || fail 'invalid feedback revision'
comparison=$(git merge-base "$base" "$head") || fail 'base and revision have no merge base'
[ "$(git rev-parse HEAD)" = "$head" ] || fail 'checkout differs from requested revision; use a detached checkout of that revision'
if [ "$working_tree" = false ]; then
	[ -z "$(git status --porcelain --untracked-files=normal)" ] || fail 'checkout is dirty; use --working-tree for explicitly local feedback'
fi

work=$(mktemp -d "${TMPDIR:-/tmp}/hikyo-fast-feedback.XXXXXX")
lane_pids=()
whitespace_status=0
cleanup() {
	local status=$?
	trap - EXIT TERM INT
	# Here, because a failed lane exits before the end of the script.
	[ "$whitespace_status" -eq 0 ] || printf 'fast-feedback: the whitespace check failed; see its output above\n' >&2
	if [ "${#lane_pids[@]}" -gt 0 ]; then
		for lane in go frontend; do
			[ -f "$work/$lane.done" ] || printf 'fast-feedback: %s lane incomplete\n' "$lane" >&2
		done
	fi
	rm -rf "$work"
	exit "$status"
}
trap cleanup EXIT
trap 'exit 124' TERM
trap 'exit 130' INT
if [ "$working_tree" = true ]; then
	# Preserve both owners of a cross-package rename as deletion and addition.
	git diff --no-renames --name-only -z "$comparison" >"$work/changed"
	git ls-files --others --exclude-standard -z >"$work/untracked"
	cat "$work/untracked" >>"$work/changed"
else
	git diff --no-renames --name-only -z "$comparison" "$head" >"$work/changed"
fi

# The merge base, not the candidate, says whether the invariant 12 sweep exists.
if [ -n "$(git ls-tree --name-only "$comparison" -- internal/isolation/cache_discipline_test.go)" ]; then
	feedback_sweep_trusted=true
else
	feedback_sweep_trusted=false
fi
feedback_plan_build "$work/changed"

if [ "$plan_only" = true ]; then
	feedback_plan_json "$go_scope"
	exit 0
fi

started=$SECONDS
run() {
	local check_started=$SECONDS
	printf 'fast-feedback: running %s\n' "$*"
	if [ "$supervised" = true ]; then
		local remaining=$((FAST_FEEDBACK_DEADLINE - $(date +%s)))
		[ "$remaining" -gt 0 ] || fail "deadline exhausted before $*"
		# Keep descendants in the outer supervisor's group. The outer timeout
		# kills the entire group; this one also names the interrupted command.
		local status=0
		"$timeout_tool" --foreground --kill-after=5s "${remaining}s" "$@" || status=$?
		if { [ "$status" -eq 124 ] || [ "$status" -eq 137 ]; } && [ "$(date +%s)" -ge "$FAST_FEEDBACK_DEADLINE" ]; then
			fail "deadline exhausted during $*"
		fi
		if [ "$status" -ne 0 ]; then
			printf 'fast-feedback: check failed (exit %s): %s\n' "$status" "$*" >&2
			return "$status"
		fi
	else
		# set -e is off inside a "run ... || fail" caller, so return explicitly.
		"$@" || return
	fi
	printf 'fast-feedback: completed in %ss\n' "$((SECONDS - check_started))"
}
printf 'fast-feedback: base=%s revision=%s working-tree=%s lane=%s\n' "$base" "$head" "$working_tree" "$lane"
# Run a command with errexit on and leave its status in attempt_status, so that a
# failure does not stop the caller. Call it plainly: inside a condition Bash
# ignores errexit in the subshell too.
attempt() {
	set +e
	(
		trap - EXIT TERM
		# A child that handles the interrupt itself must not let the later checks go on.
		trap 'exit 130' INT
		set -e
		"$@"
	)
	attempt_status=$?
	set -e
}

check_whitespace() {
	local path status differs=false
	if [ "$working_tree" = true ]; then
		run git diff --check "$comparison" || differs=true
		while IFS= read -r -d '' path; do
			[ -f "$path" ] || continue
			status=0
			git diff --no-index --check -- /dev/null "$path" >"$work/whitespace" || status=$?
			[ "$status" -le 1 ] || [ -s "$work/whitespace" ] || fail "cannot check untracked file $path"
			[ -s "$work/whitespace" ] || continue
			cat "$work/whitespace" >&2
			printf 'fast-feedback: untracked file whitespace differs: %s\n' "$path" >&2
			differs=true
		done <"$work/untracked"
		[ "$differs" = false ] || exit 1
	else
		# In a blobless checkout --check fetches each old blob alone, about 0.6 s a file.
		# --numstat fetches them in one batch first. A failed fetch is reported by the check.
		git diff --no-renames --numstat "$comparison" "$head" >/dev/null 2>&1 ||
			git diff --no-renames --numstat "$comparison" "$head" >/dev/null 2>&1 || :
		run git diff --check "$comparison" "$head"
	fi
}
# A whitespace error fails the run at the end, after the checks it would hide.
attempt check_whitespace
whitespace_status=$attempt_status

prepare_prerequisite() {
	case "$1" in
		go) need go ;;
		python) need python3 ;;
		node)
			need node
			node_version=$(node --version) || fail 'cannot determine Node version'
			[ "$node_version" = "v$(tr -d '\r\n' <.nvmrc)" ] || fail 'Node differs from .nvmrc; select the pinned contributor toolchain'
			;;
		pnpm) need pnpm ;;
		jq)
			need jq
			expected_pnpm=$(jq -er '.packageManager | select(startswith("pnpm@")) | ltrimstr("pnpm@")' package.json)
			pnpm_version=$(pnpm --version) || fail 'cannot determine pnpm version'
			[ "$pnpm_version" = "$expected_pnpm" ] || fail 'pnpm differs from packageManager; select the pinned contributor toolchain'
			;;
		shellcheck)
			need shellcheck
			shellcheck --version | grep -Fx 'version: 0.11.0' >/dev/null || fail 'ShellCheck 0.11.0 is required, matching CI'
			;;
		clientDependencies) [ -d clients/ts/node_modules ] || fail 'client dependencies missing; run pnpm --dir clients/ts install --frozen-lockfile before feedback' ;;
		webDependencies) [ -d web/node_modules ] || fail 'web dependencies missing; run pnpm --dir web install --frozen-lockfile before feedback' ;;
		# Hosted setup installs these; local Python imports fail if not prepared.
		releaseDependencies) : ;;
		*) fail "unknown feedback prerequisite: $1" ;;
	esac
}

execute_check() {
	case "$1" in
		audit-collector) run python3 -I -B -m unittest discover -s scripts/ops/audit-collector -p 'test_*.py' ;;
		docs-impact) run sh "$feedback_tooling_dir/check-docs-impact.sh" "$comparison" "$head" "$work/changed" ;;
		self-config-report) run sh "$feedback_tooling_dir/check-self-config-report.sh" ;;
		release-admission) run python3 -B scripts/ci/release-admission/run_checks.py --unit ;;
		go-format)
			gofmt="$(go env GOROOT)/bin/gofmt"
			# A file gofmt cannot parse makes it exit non-zero; it still lists the others.
			gofmt_status=0
			unformatted=$("$gofmt" -l "${go_files[@]}") || gofmt_status=$?
			[ -z "$unformatted" ] || { printf '%s\n' "$unformatted" >&2; fail 'changed Go files need gofmt'; }
			[ "$gofmt_status" -eq 0 ] || fail "gofmt failed (exit $gofmt_status); see the error above"
			printf 'fast-feedback: Go formatting passed (%s files)\n' "${#go_files[@]}"
			;;
		# The tooling copy, so a candidate cannot replace its own checker.
		go-imports) run bash "$feedback_tooling_dir/check-go-imports.sh" "${go_files[@]}" ;;
		# Full unchanged-consumer compatibility belongs to candidate CI.
		go-mod-verify) run go mod verify ;;
		go-compile)
			# Share a single build graph and link discarded binaries, including
			# duplicate package basenames. No test/init/TestMain executes. Omit
			# DWARF and dependency vet; full validation still runs go vet ./...
			run go test -c -vet=off -gcflags=all=-dwarf=false -ldflags=-w -o /dev/null "${go_packages[@]}"
			;;
		# A single-file build: only the sweep and its imports, not the isolation suite.
		cache-sweep)
			[ -f internal/isolation/cache_discipline_test.go ] || fail 'invariant 12 sweep file is missing from the candidate but exists on the base'
			run go test -count=1 -vet=off -gcflags=all=-dwarf=false -ldflags=-w ./internal/isolation/cache_discipline_test.go
			;;
		# -diff reports and never writes. desktop/ replaces the root module with ../,
		# so a root dependency bump leaves its go.mod or go.sum stale (#1599).
		go-mod-tidy)
			tidy=true
			run go mod tidy -diff || {
				printf 'fast-feedback: %s\n' 'root go.mod or go.sum is not tidy or could not be checked (see the error above); run "go mod tidy" at the repository root and commit the result' >&2
				tidy=false
			}
			if [ -f desktop/go.mod ]; then
				run go -C desktop mod tidy -diff || {
					printf 'fast-feedback: %s\n' 'desktop/go.mod or desktop/go.sum is not tidy or could not be checked (see the error above); run "go mod tidy" in desktop/ and commit the result' >&2
					tidy=false
				}
			fi
			[ "$tidy" = true ] || exit 1
			;;
		# desktop/ is its own module. Its darwin-only files compile only on macOS;
		# elsewhere this covers the shared shell logic and the stub main.
		desktop-compile) run go -C desktop test -c -vet=off -gcflags=all=-dwarf=false -ldflags=-w -o /dev/null ./... ;;
		shellcheck) run shellcheck -x -- "${shell_files[@]}" ;;
		actionlint)
			# Run immutable tooling against source workflow paths as data.
			tools_dir=$(CDPATH='' cd -- "${FAST_FEEDBACK_TOOLS_DIR:-$repo_root/scripts/ci}" && pwd)
			workflow_files=()
			for path in "$repo_root"/.github/workflows/*.yml "$repo_root"/.github/workflows/*.yaml; do
				[ -f "$path" ] && workflow_files+=("$path")
			done
			[ "${#workflow_files[@]}" -gt 0 ] || fail 'no workflows remain to validate'
			(cd "$tools_dir/../.."; run "$tools_dir/run-go-tool.sh" actionlint "${workflow_files[@]}")
			;;
		docs)
			# An older source checkout may have a generation-only checker.
			docs_checker="$feedback_tooling_dir/../../docs/site/scripts/prepare-content.mjs"
			run node "$docs_checker" --check --source-root "$repo_root"
			;;
		static-invariants) run env HIKYO_VET_PACKAGES="${feedback_go_packages[*]-}" bash "$feedback_tooling_dir/static-invariants.sh" ;;
		client-generated) run bash "$feedback_tooling_dir/check-client-generated.sh" ;;
		client-typecheck) run pnpm --dir clients/ts run typecheck ;;
		client-test) run pnpm --dir clients/ts run test ;;
		web-typecheck) run pnpm --dir web run typecheck ;;
		web-lint) run pnpm --dir web run lint ;;
		web-test) run pnpm --dir web run test ;;
		*) fail "unknown feedback check: $1" ;;
	esac
}

# Every selected check of the lane runs, also after a failure: one error must not
# hide what the later checks would report. The lane exits with the first failing
# status. Two lanes under one deadline still stop together; CI runs one per job.
execute_lane() {
	local check prerequisite lane_status=0
	local failed=()
	feedback_plan_select "$1" "$go_scope"
	for prerequisite in ${feedback_prerequisites[@]+"${feedback_prerequisites[@]}"}; do
		prepare_prerequisite "$prerequisite"
	done
	for check in ${feedback_checks[@]+"${feedback_checks[@]}"}; do
		attempt execute_check "$check"
		[ "$attempt_status" -ne 0 ] || continue
		failed+=("$check")
		[ "$lane_status" -ne 0 ] || lane_status=$attempt_status
	done
	if [ "$lane_status" -ne 0 ]; then
		printf 'fast-feedback: %s of %s checks failed in the %s lane: %s\n' "${#failed[@]}" "${#feedback_checks[@]}" "$1" "${failed[*]}" >&2
		exit "$lane_status"
	fi
}

go_checks() { execute_lane go; }
frontend_checks() { execute_lane frontend; }

if [ "$lane" = go ]; then
	go_checks
elif [ "$lane" = frontend ]; then
	frontend_checks
elif [ "$supervised" = true ]; then
	# The lanes share no generated files: client commands precede web commands
	# inside their lane, while Go compilation and read-only tooling overlap it.
	(trap - EXIT TERM INT; go_checks; touch "$work/go.done") &
	lane_pids+=("$!")
	(trap - EXIT TERM INT; frontend_checks; touch "$work/frontend.done") &
	lane_pids+=("$!")
	for ((completed = 0; completed < 2; completed++)); do
		status=0
		finished=''
		wait -n -p finished "${lane_pids[@]}" || status=$?
		[ "$status" -eq 0 ] || fail "selected lane failed (exit $status); all lanes must pass"
		pending=()
		for pid in "${lane_pids[@]}"; do
			[ "$pid" = "$finished" ] || pending+=("$pid")
		done
		lane_pids=("${pending[@]}")
	done
	lane_pids=()
else
	attempt go_checks
	go_status=$attempt_status
	attempt frontend_checks
	[ "$go_status" -eq 0 ] || exit "$go_status"
	[ "$attempt_status" -eq 0 ] || exit "$attempt_status"
fi
[ "$whitespace_status" -eq 0 ] || exit "$whitespace_status"
printf 'fast-feedback: selected checks passed in %ss (lane=%s); full candidate CI remains required\n' "$((SECONDS - started))" "$lane"
