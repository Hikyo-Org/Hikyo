#!/bin/sh
# GitHub expressions and embedded shell snippets below are literal fixture text.
# shellcheck disable=SC2016
set -eu

script_dir=$(CDPATH='' cd -- "$(dirname "$0")" && pwd)
repo_root=$(CDPATH='' cd -- "$script_dir/../.." && pwd)
workflow="$repo_root/.github/workflows/ci.yml"
workflows_dir="$repo_root/.github/workflows"
tool_modules="$repo_root/scripts/ci/go-tool-modules.txt"

fail() {
	printf 'cache policy fixture failed: %s\n' "$1" >&2
	exit 1
}

require_line() {
	file=$1
	expected=$2
	grep -F -- "$expected" "$file" >/dev/null ||
		fail "missing $expected in $(basename "$file")"
}

workflow_job_block() {
	file=$1
	job=$2
	awk -v header="  $job:" '
		$0 == header { found = 1 }
		found && $0 != header && $0 ~ /^  [A-Za-z0-9_-]+:/ { exit }
		found { print }
	' "$file"
}

set --
for candidate in "$workflows_dir"/*.yml "$workflows_dir"/*.yaml; do
	[ -f "$candidate" ] || continue
	set -- "$@" "$candidate"
done
[ "$#" -gt 0 ] || fail 'no GitHub workflow files found'
# Never import from the working directory: a checkout's own yaml.py must not judge it. PYTHONPATH
# can name it too, so compare resolved paths. Every python3 run below starts with this.
no_checkout_imports='import os, sys
sys.path = [p for p in sys.path if os.path.realpath(p or ".") != os.path.realpath(os.getcwd())]'
python3 -c "$no_checkout_imports
import yaml" 2>/dev/null || fail 'python3 needs PyYAML'

# Ordinary CI uses the free GitHub-hosted pool. Explicit measurement and Apple
# signing lanes have closed runner policies, so other labels cannot slip in.
# Blacksmith is the one exception: ci.yml's changes job picks it for the slowest
# jobs, ci-blacksmith-watchdog.yml reports its availability, and the three macOS test
# workflows name it for attempt 3 only, after GitHub had no Mac twice.
for file in "$@"; do
	if grep -iE 'buildjet|self-hosted' "$file" >/dev/null; then
		fail "non-GitHub runner reference in $(basename "$file")"
	fi
	case $(basename "$file") in
		ci.yml | ci-blacksmith-watchdog.yml) ;;
		*)
			# The runner checks below refuse a macOS fallback line in any other workflow.
			if grep -Ev "^    runs-on: \\$\{\{ github\.run_attempt == 3 && .*'blacksmith-6vcpu-macos-(15|latest)' \|\| " "$file" |
				grep -i 'blacksmith' >/dev/null; then
				fail "non-GitHub runner reference in $(basename "$file")"
			fi
			;;
	esac
	expected_runner=ubuntu-latest
	desktop_lint=false
	case $(basename "$file") in
		ci-golangci-desktop.yml)
			# The advisory desktop lint (#1215) builds cgo and darwin-only files: one
			# pinned macOS runner, no shared caches, and no cache action at all.
			expected_runner="\${{ github.run_attempt == 3 && 'blacksmith-6vcpu-macos-15' || 'macos-15' }}"
			if grep -E 'actions/cache(@|/)|cache: true' "$file" >/dev/null; then
				fail 'desktop lint must not use shared caches'
			fi
			require_line "$file" '          cache: false'
			# One cheap Linux pre-job decides whether the module exists before any paid
			# macOS minutes; every other job stays on the pinned macOS runner.
			[ "$(grep -c '^    runs-on: ubuntu-latest$' "$file")" = 1 ] ||
				fail 'desktop lint must have exactly one ubuntu-latest module pre-job'
			grep -Fx "    if: \${{ needs.module.outputs.present == 'true' }}" "$file" >/dev/null ||
				fail 'desktop lint must run on macOS only where the module exists'
			desktop_lint=true
			;;
		nightly-desktop.yml)
			# Nightly desktop validation (owner decision 2026-11-25): the head resolver
			# picks each leg's runner, macos-15 only where desktop/go.mod exists, so the
			# legs take it from the resolver's outputs. No cache; the resolver, the dev-run waiter, the
			# shim check and the issue reporter are the only fixed Linux jobs.
			expected_runner=macos-15
			if grep -E 'actions/cache(@|/)|cache: true' "$file" >/dev/null; then
				fail 'nightly desktop must not use shared caches'
			fi
			require_line "$file" '          cache: false'
			[ "$(grep -c '^    runs-on: ubuntu-latest$' "$file")" = 4 ] ||
				fail 'nightly desktop must have exactly four fixed ubuntu-latest jobs (heads, dev-run, shim and report)'
			for leg in dev main; do
				leg_runner="needs.heads.outputs.${leg}_runner"
				workflow_job_block "$file" "desktop-$leg" |
					grep -Fx "    runs-on: \${{ github.run_attempt == 3 && $leg_runner == 'macos-15' && 'blacksmith-6vcpu-macos-15' || $leg_runner }}" >/dev/null ||
					fail "desktop-$leg must take the resolved runner, and Blacksmith only on attempt 3"
			done
			require_line "$file" 'echo macos-15'
			require_line "$file" 'echo ubuntu-latest'
			if grep -F 'macos-latest' "$file" >/dev/null; then
				fail 'nightly desktop must use the pinned macos-15 runner'
			fi
			desktop_lint=true
			;;
		macos-scan.yml)
			# The daily macOS tests that left scan-xplat (docs/adr/ci-coverage-cuts.md, cut 5):
			# one free GitHub Mac, no cache, and two fixed Linux jobs around it.
			expected_runner="\${{ github.run_attempt == 3 && 'blacksmith-6vcpu-macos-latest' || 'macos-latest' }}"
			if grep -E 'actions/cache(@|/)|cache: true' "$file" >/dev/null; then
				fail 'the daily macOS run must not use shared caches'
			fi
			require_line "$file" '          cache: false'
			workflow_job_block "$file" scan | grep -Fx "    runs-on: $expected_runner" >/dev/null ||
				fail 'the daily macOS run must use the free macos-latest runner except on attempt 3'
			[ "$(grep -c '^    runs-on: ubuntu-latest$' "$file")" = 2 ] ||
				fail 'the daily macOS run must have exactly two ubuntu-latest jobs (dispatch-dev and report)'
			desktop_lint=true
			;;
		ops-floor.yml)
			# The secret-free operations lane measures both native CPU floors.
			# Keep its matrix closed to these two GitHub-hosted architectures.
			expected_runner='${{ matrix.runner }}'
			runners=$(sed -n 's/^[[:space:]]*runner:[[:space:]]*//p' "$file" | sort)
			[ "$runners" = "$(printf '%s\n' ubuntu-24.04 ubuntu-24.04-arm)" ] ||
				fail 'operations floor runner matrix must contain exactly the native GitHub pair'
			require_line "$file" '          cache: false'
			if grep -E 'actions/cache(@|/)' "$file" >/dev/null; then
				fail 'operations floor workflow must not use shared caches'
			fi
			;;
		floor-bench.yml)
			expected_runner=ubuntu-24.04-arm
			require_line "$file" '          cache: false'
			if grep -E 'actions/cache(@|/)' "$file" >/dev/null; then
				fail 'required floor bench must not use shared caches'
			fi
			;;
		release-acceptance.yml)
			# Native arm64 acceptance is an explicit release obligation. These
			# manual jobs never share the ordinary x86 build caches.
			expected_runner=ubuntu-24.04-arm
			require_line "$file" '  workflow_dispatch:'
			awk '
				/^on:/ { active = 1; if ($0 != "on:") bad = 1; next }
				active && /^[^[:space:]#]/ { active = 0 }
				active && /^  [^ #]/ { if ($0 != "  workflow_dispatch:") bad = 1; else manual = 1 }
				END { if (bad || !manual) exit 1 }
			' "$file" || fail "release floor workflow must be manual-only"
			require_line "$file" '          cache: false'
			if grep -E 'actions/cache(@|/)' "$file" >/dev/null; then
				fail "release floor workflow must not use shared caches"
			fi
			;;
	esac
	runner_source=$file
	if [ "$desktop_lint" = true ]; then
		runner_source=$(mktemp)
		grep -v -e '^    runs-on: ubuntu-latest$' -e '^    runs-on: \${{ github.run_attempt == 3 && needs.heads.outputs.[a-z]*_runner == .* }}$' "$file" >"$runner_source"
	fi
	case $(basename "$file") in
		nightly.yml | release.yml)
			# Credential-isolated signing and native acceptance require macOS.
			# Every other job in either release workflow remains Ubuntu-only.
			desktop_app=false
			apple_jobs='apple-sign apple-notarize'
			if [ "$(basename "$file")" = release.yml ]; then
				# The desktop app (#1215) is the one extra native job and gets the
				# same runner, environment and cache checks as the signing jobs.
				desktop_app=true
				apple_jobs='apple-sign apple-notarize desktop-app'
			fi
			for apple_job in $apple_jobs; do
				[ "$(grep -c "^  $apple_job:\$" "$file")" = 1 ] ||
					fail "release workflows must declare exactly one $apple_job job"
				apple=$(workflow_job_block "$file" "$apple_job")
				printf '%s\n' "$apple" | grep -Fx '    runs-on: macos-15' >/dev/null ||
					fail 'Apple signing must use the approved macos-15 runner'
				[ "$(printf '%s\n' "$apple" | grep -c 'runs-on:')" = 1 ] ||
					fail 'Apple signing must declare exactly one runner'
				printf '%s\n' "$apple" | grep -Fx '    environment: apple-signing' >/dev/null ||
					fail 'Apple signing must bind its protected credential environment'
				[ "$(printf '%s\n' "$apple" | grep -c 'environment:')" = 1 ] ||
					fail 'Apple signing must declare exactly one environment'
				if printf '%s\n' "$apple" | grep -E 'actions/cache(@|/)' >/dev/null; then
					fail 'Apple signing must not use shared caches'
				fi
				printf '%s\n' "$apple" | awk '
					function validate() {
						if (index(step, "actions/setup-go@") > 0 && !go_cache_disabled) bad = 1
						if (index(step, "actions/setup-node@") > 0 && !node_cache_disabled) bad = 1
					}
					/^      - / { validate(); step = ""; go_cache_disabled = 0; node_cache_disabled = 0; with = 0 }
					/^        [^ ]/ { with = 0 }
					/^        with:$/ { with = 1 }
					with && /^          cache: false$/ { go_cache_disabled = 1 }
					with && /^          package-manager-cache: false$/ { node_cache_disabled = 1 }
					/^[[:space:]]+(cache|package-manager-cache):/ && $2 != "false" { bad = 1 }
					{ step = step $0 "\n" }
					END { validate(); if (bad) exit 1 }
				' || fail 'Apple signing must disable setup action caches'
			done
			native_acceptance=false
			if [ "$(basename "$file")" = nightly.yml ]; then
				native_acceptance=true
				[ "$(grep -c '^  apple-acceptance:$' "$file")" = 1 ] ||
					fail 'nightly must declare exactly one native Apple acceptance job'
				apple=$(workflow_job_block "$file" apple-acceptance)
				printf '%s\n' "$apple" | grep -Fx '    runs-on: ${{ matrix.runner }}' >/dev/null ||
					fail 'native Apple acceptance must use its closed runner matrix'
				[ "$(printf '%s\n' "$apple" | grep -c 'runs-on:')" = 1 ] ||
					fail 'native Apple acceptance must declare exactly one runner'
				pairs=$(printf '%s\n' "$apple" | awk '
					/^          - arch:/ { arch = $3; architectures++ }
					/^            runner:/ { print arch ":" $2; runners++ }
					END { if (architectures != 2 || runners != 2) exit 1 }
				') || fail 'native Apple acceptance must contain exactly two architecture/runner pairs'
				[ "$pairs" = "$(printf '%s\n' arm64:macos-15 x86_64:macos-15-intel)" ] ||
					fail 'native Apple acceptance must use the approved ARM and Intel runner pair'
				printf '%s\n' "$apple" | grep -Fx '    environment: apple-signing' >/dev/null ||
					fail 'native Apple acceptance must retain its protected environment'
				if printf '%s\n' "$apple" | grep -E 'secrets\.|actions/cache(@|/)|actions/setup-(go|node)@|^[[:space:]]+[a-z-]+:[[:space:]]+write' >/dev/null; then
					fail 'native Apple acceptance must not receive credentials, shared caches or write authority'
				fi
			fi
			runner_source=$(mktemp)
			awk -v native_acceptance="$native_acceptance" -v desktop_app="$desktop_app" '
				$0 == "  apple-sign:" || $0 == "  apple-notarize:" || (desktop_app == "true" && $0 == "  desktop-app:") || (native_acceptance == "true" && $0 == "  apple-acceptance:") { skip = 1; next }
				skip && $0 ~ /^  [A-Za-z0-9_-]+:/ { skip = 0 }
				!skip { print }
			' "$file" >"$runner_source"
			;;
	esac
	if [ "$(basename "$file")" = release-acceptance.yml ]; then
		# Routing uses an ordinary runner; measured acceptance stays native ARM.
		route=$(workflow_job_block "$file" route)
		printf '%s\n' "$route" | grep -Fx '    runs-on: ubuntu-latest' >/dev/null ||
			fail 'release acceptance routing must use an ordinary GitHub runner'
		if printf '%s\n' "$route" | grep -E 'secrets\.|actions/cache(@|/)' >/dev/null; then
			fail 'release acceptance routing must not receive custody or shared caches'
		fi
		runner_source=$(mktemp)
		awk '
			$0 == "  route:" { skip = 1; next }
			skip && $0 ~ /^  [A-Za-z0-9_-]+:/ { skip = 0 }
			!skip { print }
		' "$file" >"$runner_source"
	fi
	if [ "$(basename "$file")" = codspeed.yml ] || [ "$(basename "$file")" = pr-benchmark.yml ]; then
		# Only the daily/manual main job and the explicitly requested, read-only
		# PR job may use Macro. Other jobs stay in the GitHub-hosted pool.
		macro=$(workflow_job_block "$file" benchmarks)
		printf '%s\n' "$macro" | grep -Fx '    runs-on: codspeed-macro-arm64-graviton-ubuntu-22-04' >/dev/null ||
			fail 'CodSpeed main benchmarks must use the approved Graviton Macro runner'
		[ "$(printf '%s\n' "$macro" | grep -c 'runs-on:')" = 1 ] ||
			fail 'CodSpeed main benchmarks must declare exactly one runner'
		if [ "$(basename "$file")" = codspeed.yml ]; then
			printf '%s\n' "$macro" | grep -Fx "    if: (github.event_name == 'schedule' || github.event_name == 'workflow_dispatch') && github.ref == 'refs/heads/main' && needs.budget.outputs.allowed == 'true'" >/dev/null ||
				fail 'CodSpeed main Macro runner must require daily/manual main budget admission'
		else
			printf '%s\n' "$macro" | grep -Fx "    if: github.event_name == 'pull_request' && needs.request.outputs.allowed == 'true' && needs.request.outputs.go == 'true'" >/dev/null ||
				fail 'PR Macro runner must require an explicit unprivileged PR request'
			if grep -E '^[[:space:]]+(id-token|pull-requests|contents|actions):[[:space:]]+write|secrets\.' "$file" >/dev/null; then
				fail 'PR Macro runner must not receive secrets or write authority'
			fi
		fi
		printf '%s\n' "$macro" | grep -Fx '    timeout-minutes: 15' >/dev/null ||
			fail 'CodSpeed Macro timeout must fit the reserved job allowance'
		printf '%s\n' "$macro" | grep -Fx '          cache: false' >/dev/null ||
			fail 'CodSpeed Macro runner must disable shared Go caches'
		if printf '%s\n' "$macro" | grep -E 'actions/cache(@|/)|^[[:space:]]+cache:[[:space:]]+true' >/dev/null; then
			fail 'CodSpeed Macro runner must not use shared caches'
		fi
		runner_source=$(mktemp)
		awk '
			$0 == "  benchmarks:" { skip = 1; next }
			skip && $0 ~ /^  [A-Za-z0-9_-]+:/ { skip = 0 }
			!skip { print }
		' "$file" >"$runner_source"
	fi
	if [ "$(basename "$file")" = ci.yml ]; then
		# The local secret scanner (#153) is the one non-Linux lane: a closed
		# matrix of exactly GitHub-hosted Windows, with no shared caches. macOS runs
		# daily in macos-scan.yml: a missing Mac must not fail this graph. Every other ci.yml job stays on ubuntu-latest, except
		# the slowest jobs, which take the changes job's closed pair below.
		scan_xplat=$(workflow_job_block "$file" scan-xplat)
		[ -n "$scan_xplat" ] || fail 'ci.yml has no scan-xplat job'
		printf '%s\n' "$scan_xplat" | grep -Fx '    runs-on: ${{ matrix.os }}' >/dev/null ||
			fail 'scan-xplat must run on its closed OS matrix'
		[ "$(printf '%s\n' "$scan_xplat" | grep -c 'runs-on:')" = 1 ] ||
			fail 'scan-xplat must declare exactly one runner'
		printf '%s\n' "$scan_xplat" | grep -Fx '        os: [windows-latest]' >/dev/null ||
			fail 'scan-xplat OS matrix must be exactly windows-latest'
		if printf '%s\n' "$scan_xplat" | grep -E 'actions/cache(@|/)' >/dev/null; then
			fail 'scan-xplat must not use shared caches'
		fi
		# The slowest jobs take the changes job's linux output: a closed pair of
		# ubuntu-latest or one Blacksmith label (docs/development/ci.md).
		runner_job=$(workflow_job_block "$file" changes)
		[ -n "$runner_job" ] || fail 'ci.yml has no changes job'
		printf '%s\n' "$runner_job" | grep -Fx '          linux=ubuntu-latest' >/dev/null &&
			printf '%s\n' "$runner_job" | grep -Fx '            linux=blacksmith-4vcpu-ubuntu-2404' >/dev/null &&
			printf '%s\n' "$runner_job" | grep -Fx "          printf 'linux=%s\\n' \"\$linux\" >>\"\$GITHUB_OUTPUT\"" >/dev/null &&
			[ "$(printf '%s\n' "$runner_job" | grep -c 'linux=')" = 3 ] ||
			fail 'changes job must pick exactly ubuntu-latest or blacksmith-4vcpu-ubuntu-2404'
		# A failed-jobs rerun keeps the changes job's output, so only the first attempt may use it.
		linux_runner="    runs-on: \${{ github.run_attempt == 1 && needs.changes.outputs.linux || 'ubuntu-latest' }}"
		[ "$(grep -Fxc "$linux_runner" "$file")" = 5 ] ||
			fail 'exactly five slowest ci.yml jobs take the changes job runner directly'
		# release-snapshot publishes the public development snapshot: it takes that runner
		# only when it does not publish (a PR or merge group), never on main dispatch or schedule.
		release_runner="    runs-on: \${{ (github.event_name == 'workflow_dispatch' || github.event_name == 'schedule' || github.event_name == 'repository_dispatch') && github.ref == 'refs/heads/main' && 'ubuntu-latest' || github.run_attempt == 1 && needs.changes.outputs.linux || 'ubuntu-latest' }}"
		workflow_job_block "$file" release-snapshot | grep -Fx "$release_runner" >/dev/null ||
			fail 'release-snapshot must stay on ubuntu-latest for main dispatch and schedule runs'
		# A hung job on a paid runner bills until the 360-minute default, so every job on that
		# runner needs its own timeout-minutes of at most 60: raising one is a reviewed policy change.
		linux_jobs=$(awk '
			/^  [A-Za-z0-9_-]+:/ { job = $1; sub(/:$/, "", job) }
			/^    runs-on:.*needs\.changes\.outputs\.linux/ { print job }
		' "$file")
		[ -n "$linux_jobs" ] || fail 'no ci.yml job takes the changes job runner'
		while IFS= read -r linux_job; do
			timeout_minutes=$(workflow_job_block "$file" "$linux_job" | sed -n 's/^    timeout-minutes: \([0-9][0-9]*\)$/\1/p')
			{ [ -n "$timeout_minutes" ] && [ "$timeout_minutes" -le 60 ]; } ||
				fail "$linux_job runs on the changes job runner and needs a timeout-minutes of at most 60"
		done <<EOF2
$linux_jobs
EOF2
		# The changes job trusts the watchdog's step and its pause artifact by name.
		watchdog="$workflows_dir/ci-blacksmith-watchdog.yml"
		if ! { printf '%s\n' "$runner_job" | grep -F 'select(.name == "Blacksmith available")' >/dev/null &&
			printf '%s\n' "$runner_job" | grep -F 'artifacts?name=blacksmith-pause&' >/dev/null &&
			grep -Fx '      - name: Blacksmith available' "$watchdog" >/dev/null &&
			grep -Fx '          name: blacksmith-pause' "$watchdog" >/dev/null; }; then
			fail 'changes job and ci-blacksmith-watchdog.yml must agree on the step and artifact names'
		fi
		! grep -E 'actions/checkout|^  (pull_request|pull_request_target|push):' "$watchdog" >/dev/null ||
			fail 'ci-blacksmith-watchdog.yml must check nothing out and take no PR or push trigger'
		# Its exact triggers, workflow_run included, and job guards are pinned in blacksmith_watchdog_test.go.
		# Every caller of ci.yml can route to Blacksmith, so the watchdog scans and replays each one,
		# except a race_only caller: ci.yml's changes job never picks Blacksmith for it, and scanning
		# its runs would only keep the watchdog chain ticking with nothing to rescue.
		# Callers are classified from the parsed YAML, so no quoting, indentation, alias or flow spelling
		# hides a call; one line per caller: "<mode><TAB><file>". A job is race_only only when its own `with:`
		# sets race_only to the literal true, so an expression (a matrix leg) counts as ordinary.
		# BaseLoader keeps every scalar a string and ignores tags, so `on:`/`yes:` job IDs stay distinct
		# keys and `!!set` cannot drop a job, as in GitHub's own parser.
		callers=$({ printf '%s\n' "$no_checkout_imports" && cat; } <<'PY' | python3 - "$@"
import json
import re
import yaml

classified = {}
watchdog = None
unreadable = False
for path in sys.argv[1:]:
    name = os.path.basename(path)
    try:
        with open(path, encoding="utf-8") as workflow:
            document = yaml.load(workflow, yaml.BaseLoader)
    except yaml.YAMLError:
        # The cache-policy parse at the end of this script always runs and refuses it by name; until then
        # the callers are incomplete, so the watchdog is not judged against them.
        unreadable = True
        continue
    if name == "ci-blacksmith-watchdog.yml":
        watchdog = document
    jobs = document.get("jobs") if isinstance(document, dict) else None
    modes = set()
    for job in (jobs.values() if isinstance(jobs, dict) else ()):
        uses = job.get("uses") if isinstance(job, dict) else None
        if not isinstance(uses, str) or "workflows/ci.yml" not in uses.lower():
            continue
        if uses != "./.github/workflows/ci.yml":
            sys.exit(f"{name}: call ci.yml as ./.github/workflows/ci.yml, not {uses!r}")
        inputs = job.get("with")
        race = isinstance(inputs, dict) and inputs.get("race_only") in ("true", "True", "TRUE")
        modes.add("race_only" if race else "ordinary")
    if modes:
        if "\t" in name or "\n" in name:
            sys.exit(f"{name!r}: a caller of ci.yml needs a file name without tabs or newlines")
        if len(modes) > 1:
            sys.exit(f"{name} mixes race_only and ordinary ci.yml jobs: the watchdog scans by file, "
                     "so split them into separate workflows")
        classified[name] = next(iter(modes))
        print(classified[name], name, sep="\t")

# The watchdog's scan and replay filters are both in one step: bind to it by job and step name, read
# each `split("@")[0] | IN(...)` list as quoted strings, and require each to be exactly the ordinary
# callers. Whitespace is free, and a filter anywhere else is refused rather than counted.
WATCHDOG, JOB, STEP = "ci-blacksmith-watchdog.yml", "rescue", "Find runs stuck in the Blacksmith queue"
FILTER = re.compile(r'split\(\s*"@"\s*\)\s*\[\s*0\s*\]\s*\|\s*IN\s*\(')
STRING = r'"(?:[^"\\]|\\.)*"'
LIST = re.compile(r"\s*(" + STRING + r"(?:\s*,\s*" + STRING + r")*)\s*\)")
if unreadable:
    sys.exit(0)
if not isinstance(watchdog, dict) or not isinstance(watchdog.get("jobs"), dict):
    sys.exit(f"{WATCHDOG}: missing or has no jobs")
runs = {}
for job_id, job in watchdog["jobs"].items():
    steps = job.get("steps") if isinstance(job, dict) else None
    for step in (steps if isinstance(steps, list) else ()):
        if isinstance(step, dict) and isinstance(step.get("run"), str):
            runs.setdefault((job_id, step.get("name")), []).append(step["run"])
if len(runs.get((JOB, STEP), ())) != 1:
    sys.exit(f"{WATCHDOG}: needs exactly one step {STEP!r} in job {JOB!r}, which holds the scan and replay filters")
for (job_id, step_name), bodies in runs.items():
    if (job_id, step_name) != (JOB, STEP) and any(re.search(r'split\(\s*"@"', body) for body in bodies):
        sys.exit(f"{WATCHDOG}: step {step_name!r} in job {job_id!r} has a split(\"@\") filter; only {STEP!r} may")
run = re.sub(r"(?m)^\s*#.*$", "", runs[(JOB, STEP)][0])  # A commented-out filter is no filter.
if len(re.findall(r'split\(\s*"@"', run)) != 2 or len(FILTER.findall(run)) != 2:
    sys.exit(f"{WATCHDOG}: step {STEP!r} needs exactly two split(\"@\")[0] | IN(...) filters, scan then replay")
want = {".github/workflows/" + name for name, mode in classified.items() if mode == "ordinary"}
race = {".github/workflows/" + name for name, mode in classified.items() if mode == "race_only"}
for which, match in zip(("scan", "replay"), FILTER.finditer(run)):
    listed = LIST.match(run, match.end())
    if not listed:
        sys.exit(f"{WATCHDOG}: the {which} filter in step {STEP!r} must list only quoted paths")
    paths = [json.loads(token) for token in re.findall(STRING, listed.group(1))]
    where = f"the {which} filter in step {STEP!r}"
    for path in sorted(set(p for p in paths if paths.count(p) > 1)):
        sys.exit(f"{WATCHDOG}: {where} lists {path} more than once")
    for path in sorted(set(paths) & race):
        sys.exit(f"ci-blacksmith-watchdog.yml must not scan or replay {path[len('.github/workflows/'):]} "
                 f"(race_only runs never use Blacksmith): listed in {where}")
    for path in sorted(want - set(paths)):
        sys.exit(f"ci-blacksmith-watchdog.yml must scan and replay {path[len('.github/workflows/'):]} "
                 f"(it calls ci.yml): missing from {where}")
    for path in sorted(set(paths) - want - race):
        sys.exit(f"{WATCHDOG}: {where} lists {path}, which is not an ordinary caller of ci.yml")
PY
		) || fail 'could not classify the callers of ci.yml'
		[ -n "$callers" ] || fail 'no workflow calls ci.yml'
		# Tab-separated: a space-split read would strip a leading space and check another file's entries.
		while IFS='	' read -r mode name; do
			if [ "$mode" = race_only ]; then
				grep -Fq '"$RACE_ONLY" != true' "$workflows_dir/ci.yml" ||
					fail "ci.yml must keep race_only runs off Blacksmith ($name calls it with race_only)"
			fi
		done <<CALLERS
$callers
CALLERS
		runner_source=$(mktemp)
		awk -v release_runner="$release_runner" -v linux_runner="$linux_runner" '
			$0 == "  scan-xplat:" { skip = 1; next }
			skip && $0 ~ /^  [A-Za-z0-9_-]+:/ { skip = 0 }
			$0 == linux_runner { next }
			$0 == release_runner { next }
			!skip { print }
		' "$file" >"$runner_source"
		# Desktop validation (owner decision 2026-11-25) and the macOS leg of scan-xplat
		# (cut 5) left ci.yml, so no macOS job remains here.
		[ -z "$(workflow_job_block "$file" desktop)" ] || fail 'ci.yml must not have a desktop job'
	fi
	if grep -E '^[[:space:]]+runs-on:' "$runner_source" |
		sed 's/^[[:space:]]*runs-on:[[:space:]]*//' |
		grep -Fxv "$expected_runner" >/dev/null; then
		fail "runner other than $expected_runner in $(basename "$file")"
	fi
	if [ "$runner_source" != "$file" ]; then
		rm -f "$runner_source"
	fi
done

# Run IDs make every immutable Actions cache an exact miss and force a fresh
# archive upload. Artifact and concurrency names may still use run IDs.
if grep -E '^[[:space:]]+key: go-.*github\.(run_id|run_attempt)' \
	"$@" >/dev/null; then
	fail 'Go cache key contains a run ID or run attempt'
fi

# Validate every cache reader by policy rather than mirroring a fixed reader
# count or every job name. A newly added reader is covered automatically.
grep -F 'path: ~/go/pkg/mod/cache/download' "$@" >/dev/null || fail 'no Go module cache reader found'
# Only the download cache is archived: the extracted tree is rebuilt from it on first use, which
# keeps the entry about 44% smaller (docs/development/ci.md).
! grep -E "path: [\"']?~/go/pkg/mod[\"']?\$" "$@" >/dev/null || fail 'a Go module cache reader archives the whole module tree'
grep -F 'path: ~/.cache/go-build' "$@" >/dev/null || fail 'no Go build cache reader found'
for file in "$@"; do
	feedback_cache=false
	[ "$(basename "$file")" != ci-feedback.yml ] || feedback_cache=true
	compact_cache=false
	case $(basename "$file") in
		ci-feedback.yml | ci-feedback-backend-cache.yml) compact_cache=true ;;
	esac
	main_validation=false
	[ "$(basename "$file")" != ci.yml ] || main_validation=true
	awk -v feedback_cache="$feedback_cache" -v main_validation="$main_validation" -v compact_cache="$compact_cache" '
		function validate() {
			if (index(block, "actions/cache/restore@") == 0) return
			if (index(block, "path: ~/go/pkg/mod") > 0) {
				# Whole-line match: a prefix or a trailing slash is a different path,
				# hence a different cache version, hence a silent miss on every restore.
				path_ok = 0
				path_lines = split(block, path_rows, "\n")
				for (row = 1; row <= path_lines; row++) {
					path_row = path_rows[row]
					sub(/^[[:space:]]+/, "", path_row)
					if (path_row == "path: ~/go/pkg/mod/cache/download") path_ok = 1
				}
				if (!path_ok) bad = 1
				module_key = "key: go-mod-v2-${{ runner.os }}-${{ hashFiles(\047go.mod\047, \047go.sum\047, \047scripts/ci/go-tool-modules.txt\047) }}"
                if (feedback_cache == "true") {
                    # Feedback tools run from a separate immutable merge checkout.
                    # Its module/tool manifest is the compatibility owner.
                    module_key = "key: go-mod-v2-${{ runner.os }}-${{ hashFiles(\047feedback-tools/go.mod\047, \047feedback-tools/go.sum\047, \047feedback-tools/scripts/ci/go-tool-modules.txt\047) }}"
                }
                if (index(block, module_key) == 0 ||
                    index(block, "restore-keys: go-mod-v2-${{ runner.os }}-") == 0) bad = 1
			}
			if (index(block, "path: ~/.cache/go-build") > 0) {
                    build_hash = "hashFiles(\047go.mod\047, \047go.sum\047"
                    if (feedback_cache == "true") build_hash = "hashFiles(\047feedback-tools/go.mod\047, \047feedback-tools/go.sum\047"
				# The generation belongs to the key line itself; restore-keys or
				# comments elsewhere in the step must not satisfy it.
				# The first version segment is the generation, so go-x-v1-v2- fails.
				key_line = ""
				line_count = split(block, step_lines, "\n")
				for (line = 1; line <= line_count; line++) {
					if (step_lines[line] ~ /^[[:space:]]+key: go-/) {
						key_line = step_lines[line]
						sub(/^[[:space:]]+/, "", key_line)
						break
					}
				}
				generation = ""
				if (match(key_line, /-v[0-9]+-/)) generation = substr(key_line, RSTART, RLENGTH)
				if (index(block, "key: go-") == 0 || generation != "-v2-" ||
					index(block, "${{ runner.os }}") == 0 ||
					index(block, "${{ runner.arch }}") == 0 ||
					index(block, "${{ steps.runner-cache-abi.outputs.value }}") == 0 ||
					index(block, build_hash) == 0 ||
					index(block, "restore-keys:") == 0) bad = 1
			}
            if (index(block, "path: .ci-cache/go-feedback") > 0) {
                prefix = "go-feedback-v1-"
                expected_path = "path: .ci-cache/go-feedback"
                if (compact_cache == "true") {
                    prefix = "go-feedback-v2-"
                    expected_path = "path: .ci-cache/go-feedback-compact"
                }
                build_hash = "hashFiles(\047source/go.mod\047, \047source/go.sum\047, \047source/scripts/ci/go-tool-modules.txt\047)"
                mode = "lookup-only: true"
                if (feedback_cache == "true") {
                    build_hash = "hashFiles(\047feedback-tools/go.mod\047, \047feedback-tools/go.sum\047, \047feedback-tools/scripts/ci/go-tool-modules.txt\047)"
                    mode = "restore-keys: " prefix "${{ runner.os }}-${{ runner.arch }}-${{ steps.runner-cache-abi.outputs.value }}-"
                }
                if (main_validation == "true") {
                    # The source-artifact consumer uses the same bounded seed
                    # from its immutable root checkout, with no publishing.
                    build_hash = "hashFiles(\047go.mod\047, \047go.sum\047, \047scripts/ci/go-tool-modules.txt\047)"
                    mode = "restore-keys: go-feedback-v1-${{ runner.os }}-${{ runner.arch }}-${{ steps.runner-cache-abi.outputs.value }}-"
                }
                if (index(block, expected_path) == 0 || index(block, "key: " prefix "${{ runner.os }}-${{ runner.arch }}-${{ steps.runner-cache-abi.outputs.value }}-") == 0 ||
                    index(block, build_hash) == 0 || index(block, mode) == 0) bad = 1
            }
		}
		/^[[:space:]]+-([[:space:]]|$)/ { validate(); block = "" }
		{ block = block $0 "\n" }
		END { validate(); if (bad) exit 1 }
	' "$file" || fail "incompatible Go cache reader in $(basename "$file")"
done

require_line "$tool_modules" 'github.com/rhysd/actionlint@v1.7.12'
require_line "$tool_modules" 'golang.org/x/vuln@v1.10.0'
populate_script="$repo_root/scripts/ci/populate-go-module-cache.sh"
require_line "$populate_script" 'done <"$repo_root/scripts/ci/go-tool-modules.txt"'
require_line "$populate_script" 'go mod download all'
require_line "$workflow" 'run: ./scripts/ci/populate-go-module-cache.sh'
require_line "$workflow" 'run: ./scripts/ci/run-go-tool.sh actionlint'
require_line "$workflow" './scripts/ci/run-go-tool.sh govulncheck -mode=binary'
require_line "$workflow" 'run: ./scripts/ci/export-runner-cache-abi.sh'
require_line "$workflow" 'id: fuzz-cache-generation'
require_line "$workflow" 'run: echo "value=$(date -u +%G-W%V)" >>"$GITHUB_OUTPUT"'
grep -F 'key: go-fuzz-v2-' "$workflow" |
	grep -F 'steps.fuzz-cache-generation.outputs.value' >/dev/null ||
	fail 'fuzz cache does not rotate by weekly generation'
# The release snapshot's Go build cache gave its budget to the lint driver seed.
if grep -F -e 'go-release-snapshot-' -e 'release-snapshot-go-cache' "$@" >/dev/null; then
	fail 'release-snapshot Go build cache remains'
fi
require_line "$repo_root/.github/workflows/reliability.yml" 'name: Restore race Go cache'

# One shared race build cache has a single trusted writer, ci-race-cache.yml.
# The merge-gate race shards and reliability race isolation read its exact key;
# no race shard writes or keys a cache of its own.
race_cache_workflow="$workflows_dir/ci-race-cache.yml"
race_prefix='go-race-v2-${{ runner.os }}-${{ runner.arch }}-${{ steps.runner-cache-abi.outputs.value }}-'
race_key=$(printf 'key: %s${{ hashFiles(\047go.mod\047, \047go.sum\047) }}' "$race_prefix")
require_line "$race_cache_workflow" "$race_key"
require_line "$race_cache_workflow" "restore-keys: $race_prefix"
require_line "$race_cache_workflow" 'lookup-only: true'
require_line "$race_cache_workflow" 'key: ${{ steps.race-seed.outputs.cache-primary-key }}'
require_line "$workflow" "$race_key"
require_line "$workflow" "restore-keys: $race_prefix"
require_line "$workflows_dir/reliability.yml" "$race_key"
if grep -F -e 'name: Save race Go cache' -e 'go-race-v2-shard-' "$@" >/dev/null; then
	fail 'a per-shard race cache writer or key remains'
fi
if workflow_job_block "$workflow" race_shard | grep -F 'actions/cache/save' >/dev/null; then
	fail 'race_shard must not write a cache'
fi

# One lint driver build cache has a single trusted writer, ci-lint-cache.yml.
# Its key follows modules, toolchain ABI and the ISO week. test_core_serial and
# the advisory lint-driver job read it by module prefix, then runner prefix; no
# job that names the family writes any cache.
lint_cache_workflow="$workflows_dir/ci-lint-cache.yml"
lint_runner_prefix='go-lintdriver-v2-${{ runner.os }}-${{ runner.arch }}-${{ steps.runner-cache-abi.outputs.value }}-'
lint_module_prefix="$lint_runner_prefix\${{ hashFiles('go.mod', 'go.sum', 'scripts/ci/go-tool-modules.txt') }}-"
lint_key="key: $lint_module_prefix\${{ steps.lint-cache-generation.outputs.value }}"
require_line "$lint_cache_workflow" "$lint_key"
require_line "$lint_cache_workflow" "restore-keys: $lint_runner_prefix"
require_line "$lint_cache_workflow" 'run: echo "value=$(date -u +%G-W%V)-exportonly" >>"$GITHUB_OUTPUT"'
require_line "$lint_cache_workflow" 'lookup-only: true'
require_line "$lint_cache_workflow" 'key: ${{ steps.lint-driver-seed.outputs.cache-primary-key }}'
[ "$(grep -c 'actions/cache/save@' "$lint_cache_workflow")" = 1 ] ||
	fail 'the lint driver seed must have exactly one writer step'
for reader in "$workflow:test_core_serial" "$workflows_dir/ci-invariants.yml:lint-driver"; do
	block=$(workflow_job_block "${reader%:*}" "${reader##*:}")
	# Readers prefix-match the weekly seed, then fall back to any seed for the ABI.
	if ! printf '%s\n' "$block" | grep -Fx -A1 "          key: $lint_module_prefix" |
		grep -Fx "          restore-keys: $lint_runner_prefix" >/dev/null; then
		fail "${reader##*:} must read the lint driver module prefix, then the runner prefix"
	fi
done
for file in "$@"; do
	# Every go-lintdriver line is the seed key, one of the two reader lines or the headroom job's lane and skip key.
	grep -F 'go-lintdriver' "$file" | sed 's/^[[:space:]]*//' |
		grep -Fxv -e "$lint_key" -e "key: $lint_module_prefix" -e "restore-keys: $lint_runner_prefix" -e "HEADROOM_PREFIXES: go-lintdriver-v2-\${{ runner.os }}-\${{ runner.arch }}- go-feedback-v1-\${{ runner.os }}-\${{ runner.arch }}-" \
			-e "HEADROOM_SKIP_KEY: $lint_module_prefix\${{ steps.lint-cache-generation.outputs.value }}" >/dev/null &&
		fail "unexpected lint driver cache key or prefix in $(basename "$file")"
	[ "$(basename "$file")" != ci-lint-cache.yml ] || continue
	awk '
		function finish() { if (lint && save) bad = 1; lint = 0; save = 0 }
		/^  [A-Za-z0-9_-]+:/ { finish() }
		/go-lintdriver/ { lint = 1 }
		/actions\/cache(\/save)?@/ && !/actions\/cache\/restore@/ { save = 1 }
		END { finish(); if (bad) exit 1 }
	' "$file" || fail "a lint driver cache reader writes a cache in $(basename "$file")"
done

# Browser jobs run inside the exact Playwright image matching both lockfiles.
# No live apt mirror belongs on the critical path.
web_playwright=$(jq -r '.devDependencies["@playwright/test"]' "$repo_root/web/package.json")
docs_playwright=$(jq -r '.devDependencies["@playwright/test"]' "$repo_root/docs/site/package.json")
[ "$web_playwright" = "$docs_playwright" ] ||
	fail 'web and docs Playwright versions differ'
playwright_image="mcr.microsoft.com/playwright:v${web_playwright}-noble@sha256:dcc5531e97840b9b5e794f2814476b21571c5124a3fca2267d73041f56e7580e"
ci_docs_block=$(workflow_job_block "$workflow" docs)
ci_web_block=$(workflow_job_block "$workflow" web)
pages_docs_block=$(workflow_job_block "$repo_root/.github/workflows/docs.yml" build)
release_docs_block=$(workflow_job_block "$repo_root/.github/workflows/release.yml" docs)
for block in "$ci_docs_block" "$pages_docs_block" "$release_docs_block"; do
	printf '%s\n' "$block" | grep -F "image: $playwright_image" >/dev/null ||
		fail 'a verify-docs job does not own the exact digest-pinned Playwright image'
	printf '%s\n' "$block" | grep -F 'run: ./scripts/ci/verify-docs.sh' >/dev/null ||
		fail 'expected verify-docs invocation is outside its pinned-image job'
done
printf '%s\n' "$ci_web_block" | grep -F "image: $playwright_image" >/dev/null ||
	fail 'web browser job does not own the exact digest-pinned Playwright image'
printf '%s\n' "$release_docs_block" | grep -F 'contents: read' >/dev/null ||
	fail 'release docs validation inherited workflow write permissions'
if grep -F 'playwright install-deps' "$@" >/dev/null ||
	grep -F 'playwright install --with-deps' "$repo_root/scripts/ci/verify-docs.sh" >/dev/null; then
	fail 'live Playwright OS dependency installation remains on the CI path'
fi

# Every cache writer must be trusted-main-only and must skip an upload after an
# exact hit. This covers Go, module, and Playwright writers alike. The one exception
# is the feedback seed, which also publishes its dev-family entries from dev pushes;
# its restore side is held to the family split by feedback_cache_trust_test.go.
# The whole `if:` of the save step is compared, not searched for a substring, so a guard
# that merely contains the trusted one (`<guard> || <anything>`) fails.
# The workflows are parsed, not read line by line, so every YAML spelling of a step
# (flow, quoted key, anchor or alias) is judged by that step's own `if:` (#1657).
# A file the parser cannot read fails.
# One interpreter judges every file: a start per file cost most of the script's run time (#1922).
{ printf '%s\n' "$no_checkout_imports" && cat <<'PY'; } | python3 - "$@" || exit 1
import re
import yaml

MAIN = ("(github.event_name == 'workflow_dispatch' || github.event_name == 'schedule' || "
        "github.event_name == 'repository_dispatch') && github.ref == 'refs/heads/main'")
DEV = "(github.event_name == 'workflow_dispatch' || github.event_name == 'push') && github.ref == 'refs/heads/dev'"


def guarded(condition, dev_seed):
    condition = " ".join(str(condition).split())
    hit = re.search(r"steps\.[A-Za-z0-9_-]+\.outputs\.cache-hit != 'true'", condition)
    if not hit:
        return False
    hit = hit.group()
    if dev_seed:
        return condition == f"success() && {hit} && ({MAIN} || {DEV})"
    return condition in (f"success() && {hit} && {MAIN}", f"success() && {MAIN} && {hit}")


# Aliases share containers, so walking every path to one is exponential. The answer depends only on
# the node itself and its file, never on how it was reached, so each is judged once.
def unguarded(node, dev_seed, seen):
    if not isinstance(node, (dict, list)) or id(node) in seen:
        return False
    seen.add(id(node))
    if isinstance(node, list):
        return any(unguarded(child, dev_seed, seen) for child in node)
    # GitHub resolves action names without regard to case.
    uses = str(node.get("uses", "")).strip().lower()
    # The combined action saves in its post step, so it is refused outright.
    if uses.startswith("actions/cache@"):
        print("use actions/cache/restore and actions/cache/save separately, not actions/cache", file=sys.stderr)
        return True
    if uses.startswith("actions/cache/save@") and not guarded(node.get("if", ""), dev_seed):
        return True
    return any(unguarded(child, dev_seed, seen) for child in node.values())


class Loader(yaml.SafeLoader):
    # PyYAML expands nested merge keys exponentially while loading; GitHub Actions has no merge keys.
    def flatten_mapping(self, node):
        if any(key.tag == "tag:yaml.org,2002:merge" for key, _ in node.value):
            sys.exit("merge keys (<<) are not supported in workflows")
        super().flatten_mapping(node)


for path in sys.argv[1:]:
    name = os.path.basename(path)
    passed = False
    try:
        with open(path, encoding="utf-8") as workflow:
            document = yaml.load(workflow, Loader)
        passed = not unguarded(document, name == "ci-feedback-backend-cache.yml", set())
    finally:
        # Also on a parse error or a refused merge key, so every refusal names its file.
        if not passed:
            print(f"cache policy fixture failed: cache writer without trusted-main exact-miss guard in {name}",
                  file=sys.stderr, flush=True)
    if not passed:
        sys.exit(1)
PY

printf 'cache policy fixture: approved runner lanes, stable Go keys, and trusted exact-miss writers verified\n'
