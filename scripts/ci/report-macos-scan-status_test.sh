#!/bin/sh
# Drives report-macos-scan-status.sh with a stub gh that records the writes it would make.
# shellcheck disable=SC2016,SC2089,SC2090 # Markdown backticks stay literal, and the stub reads JSON from the environment.
set -eu

script="$(CDPATH='' cd -- "$(dirname "$0")" && pwd)/report-macos-scan-status.sh"
work=$(mktemp -d "${TMPDIR:-/tmp}/hikyo-macos-scan-status-fixture.XXXXXX")
trap 'rm -rf "$work"' EXIT HUP INT TERM

# Serves fixture JSON and applies --jq with jq as gh does, so the real selectors run.
cat >"$work/gh" <<'STUB'
#!/bin/sh
[ "$1" = api ] || exit 9
shift
filter=
method=GET
fields=
while [ "$#" -gt 0 ]; do
	case "$1" in
	--paginate) ;;
	--jq) filter=$2; shift ;;
	-X) method=$2; shift ;;
	-f) fields="$fields $2"; shift ;;
	*) url=$1 ;;
	esac
	shift
done
if [ "$method" != GET ]; then
	printf '%s %s %s\n' "$method" "$url" "$fields" >>"$CALLS"
	exit 0
fi
run() { printf '{"workflow_runs":[{"id":%s,"run_attempt":2,"html_url":"https://example.test/%s","name":"macos-scan %s"}]}' "$1" "$1" "$2"; }
case "$url" in
*/issues\?*) [ -z "${FAIL_ISSUES:-}" ] || exit 1; json=$ISSUES ;;
*/actions/workflows/macos-scan.yml/runs\?branch=main\&event=schedule\&per_page=1) json=$(run 1 mainsha) ;;
*/actions/workflows/macos-scan.yml/runs\?branch=dev\&event=workflow_dispatch\&actor=github-actions%5Bbot%5D\&per_page=1)
	json=$(run 2 devsha); [ -z "${NO_DEV_RUN:-}" ] || json='{"workflow_runs":[]}' ;;
*/actions/runs/1/attempts/2/jobs\?per_page=100) [ -z "${FAIL_JOBS:-}" ] || exit 1; json=$MAIN ;;
*/actions/runs/2/attempts/2/jobs\?per_page=100) json=$DEV ;;
*) exit 8 ;;
esac
printf '%s' "$json" | jq -r "$filter"
STUB
chmod +x "$work/gh"

fail() {
	printf 'macOS scan status fixture failed: %s\n' "$1" >&2
	cat "$work/calls" >&2
	exit 1
}
report() {
	: >"$work/calls"
	GH_BIN=$work/gh CALLS=$work/calls GH_REPO=o/r RUN_URL=https://example.test/run DISPATCH="${DISPATCH:-success}" "$script" >/dev/null
}
has() { grep -F -- "$1" "$work/calls" >/dev/null || fail "$2"; }
lacks() { if grep -F -- "$1" "$work/calls" >/dev/null; then fail "$2"; fi; }
quiet() { [ ! -s "$work/calls" ] || fail "$1"; }

# jobs CONCLUSION RUNNER [FAILED STEP]: the jobs of one run, next to jobs that never decide.
jobs() {
	jq -nc --arg conclusion "$1" --arg runner "$2" --arg step "${3:-}" '{jobs:[
		{name:"report",status:"in_progress",conclusion:null,runner_name:"x",steps:[]},
		{name:"dispatch-dev",status:"completed",conclusion:"failure",runner_name:"x",steps:[]},
		{name:"scan",status:(if $conclusion == "" then "in_progress" else "completed" end),conclusion:$conclusion,runner_name:$runner,
		 steps:[{name:"Set up job",conclusion:"success"}, (if $step == "" then empty else {name:$step,conclusion:"failure"} end), {name:"Later",conclusion:"skipped"}]}]}'
}
passed=$(jobs success 'GitHub Actions 1')
no_mac=$(jobs cancelled '')
red=$(jobs failure 'GitHub Actions 1' 'File synchronization tests')
running=$(jobs '' '')
open='[{"number":3,"user":{"login":"someone"},"body":"<!-- hikyo-macos-scan -->"},{"number":4,"user":{"login":"github-actions[bot]"},"body":"<!-- hikyo-dev-race-red -->"},{"number":7,"user":{"login":"github-actions[bot]"},"body":"<!-- hikyo-macos-scan -->\nold"}]'
export ISSUES='[]' MAIN="$passed" DEV="$passed"

report
quiet 'two passed runs without an issue must write nothing'

# No Mac and failing tests need different action, so the issue says which one it is.
MAIN=$no_mac
report
has 'POST repos/o/r/issues ' 'a run without a Mac opened no issue'
has 'assignees[]=Dunky13' 'the issue is not assigned to the owner'
has 'body=<!-- hikyo-macos-scan -->' 'the issue lost its marker'
has '- main at `mainsha`: **no Mac was available.**' 'a missing Mac is not named'
has 'https://example.test/1' 'the run is not linked'
has '- dev at `devsha`: passed' 'the other branch is not reported'
lacks 'the tests failed' 'a missing Mac was reported as failing tests'

MAIN=$passed DEV=$red
report
has '- dev at `devsha`: **the tests failed** (File synchronization tests)' 'failing tests are not named'
lacks 'no Mac was available' 'failing tests were reported as a missing Mac'

# Neither tests nor a missing Mac: a setup failure or a timeout.
DEV=$(jobs failure 'GitHub Actions 1' 'Check out `the` revision')
report
has '**the job ended without a test result** (failure, Check out the revision)' 'a setup failure was misreported or kept markup'

DEV=$(jobs failure 'GitHub Actions 1' 'Scanner tests')
report
has '**the tests failed** (Scanner tests)' 'failing scanner tests are not named'

# A run whose definition lost the scan job proved nothing.
DEV='{"jobs":[{"name":"report","status":"in_progress"}]}'
report
has '**the scan job is missing**' 'a run without a scan job was taken as passed'

# One issue: later runs comment on it, and only the marker of the bot counts.
ISSUES=$open DEV=$no_mac
report
has 'POST repos/o/r/issues/7/comments ' 'the open issue got no comment'
lacks 'POST repos/o/r/issues ' 'a second issue was opened'
lacks 'state=closed' 'a red day closed the issue'

DEV=$passed
report
has 'POST repos/o/r/issues/7/comments ' 'closing left no comment'
has 'PATCH repos/o/r/issues/7  state=closed' 'a green day did not close the issue'
lacks 'issues/4' 'another issue was touched'
lacks 'issues/3' 'the issue of a person was touched'

# While the other branch still runs, a pass decides nothing and a failure is reported at once.
DEV=$running
report
quiet 'a pass closed the issue before the other branch finished'
# A job that still waits for a Mac has no runner either, but GitHub has not given up on it.
DEV='{"jobs":[{"name":"scan","status":"queued","conclusion":null,"runner_name":null,"steps":[]}]}'
report
quiet 'a job waiting for a Mac was reported or closed the issue'
MAIN=$no_mac
report
has 'issues/7/comments' 'a failure waited for the other branch'

# A dev run that never started must not hide behind the last green one.
MAIN=$passed DEV=$passed DISPATCH=failure
report
has "today's run could not be started" 'a failed dispatch was hidden'
lacks 'state=closed' 'a failed dispatch closed the issue'
DISPATCH=skipped
report
has 'state=closed' 'the dev run itself, which dispatches nothing, could not close the issue'
unset DISPATCH
NO_DEV_RUN=1
export NO_DEV_RUN
report
has 'no daily run exists' 'a branch without any run was taken as passed'
unset NO_DEV_RUN

# A failed read fails the job and writes nothing.
for broken in FAIL_ISSUES FAIL_JOBS; do
	export "$broken=1"
	if report; then fail "$broken was ignored"; fi
	quiet "$broken still wrote"
	unset "$broken"
done
printf 'macOS scan status fixtures passed\n'
