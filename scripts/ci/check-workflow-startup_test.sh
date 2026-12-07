#!/bin/sh
set -eu

# Fixture for check-workflow-startup.sh: a stub `gh` on PATH answers each
# workflow's latest-run query from STARTUP_STUB, a space-separated list of
# `file=conclusion` (`none` for no runs, `error` for a failed request,
# `garbage` for an unreadable answer, `null` for a run in progress, `empty`
# for a run object without a conclusion, `scalar` for a run that is not an object,
# `object` and `false` for a conclusion that is neither a string nor null).
# Unlisted workflows are an API error.

script_dir=$(CDPATH='' cd -- "$(dirname "$0")" && pwd)
checker="$script_dir/check-workflow-startup.sh"

work=$(mktemp -d "${TMPDIR:-/tmp}/hikyo-startup-fixture.XXXXXX")
trap 'rm -rf "$work"' EXIT HUP INT TERM

fail() {
	printf 'check-workflow-startup: %s\n' "$1" >&2
	exit 1
}

mkdir "$work/bin" "$work/workflows" "$work/none"
cat >"$work/bin/gh" <<'STUB'
#!/bin/sh
set -eu
[ "$1" = api ] || { printf 'stub gh: unexpected subcommand %s\n' "$1" >&2; exit 64; }
file=${2#repos/Hikyo-Org/Hikyo/actions/workflows/}
file=${file%%/runs\?event=pull_request_target&per_page=1}
for pair in $STARTUP_STUB; do
	[ "${pair%%=*}" = "$file" ] || continue
	case "${pair#*=}" in
	none) printf '{"total_count":0,"workflow_runs":[]}\n' ;;
	error) printf 'stub gh: HTTP 502\n' >&2; exit 1 ;;
	garbage) printf '{"message":"Bad credentials"}\n' ;;
	empty) printf '{"total_count":1,"workflow_runs":[{}]}\n' ;;
	scalar) printf '{"total_count":1,"workflow_runs":[null]}\n' ;;
	object) printf '{"total_count":1,"workflow_runs":[{"conclusion":{}}]}\n' ;;
	false) printf '{"total_count":1,"workflow_runs":[{"conclusion":false}]}\n' ;;
	null) printf '{"total_count":1,"workflow_runs":[{"conclusion":null,"html_url":"https://example.invalid/%s"}]}\n' "$file" ;;
	*) printf '{"total_count":1,"workflow_runs":[{"conclusion":"%s","html_url":"https://example.invalid/%s"}]}\n' "${pair#*=}" "$file" ;;
	esac
	exit 0
done
printf 'stub gh: no answer for %s\n' "$2" >&2
exit 1
STUB
chmod +x "$work/bin/gh"

printf 'on:\n  pull_request_target:\n    types: [closed]\n' >"$work/workflows/busy.yml"
printf 'on:\n  pull_request_target:\n' >"$work/workflows/quiet.yaml"
printf 'on: [push, pull_request_target]\n' >"$work/workflows/inline.yml"
printf '"on":\n  - push\n  - "pull_request_target"\n' >"$work/workflows/listed.yml"
printf 'on:\n  workflow_run:\n    workflows: [ci]\n# pull_request_target: only mentioned in a comment\n' >"$work/workflows/other.yml"
printf 'on:\n  push:\n    branches: [pull_request_target_backup]\n' >"$work/workflows/lookalike.yml"
printf 'on:\n  workflow_dispatch:\njobs:\n  a:\n    if: github.event_name == '"'"'pull_request_target'"'"'\n    steps:\n      - name: Check pull_request_target runs\n' >"$work/workflows/mention.yml"
printf 'on:\n  pull_request_target\n' >"$work/workflows/scalar.yml"
printf 'on:\n  - push\n  - pull_request_target  # trusted base\n' >"$work/workflows/commented.yml"

[ "$(GH_REPO=unused "$checker" --list "$work/workflows" | sort | tr '\n' ' ')" = 'busy.yml commented.yml inline.yml listed.yml quiet.yaml scalar.yml ' ] ||
	fail "the workflows naming the trigger were not listed exactly: $("$checker" --list "$work/workflows" | tr '\n' ' ')"

check() {
	STARTUP_STUB=$1 GH_REPO=Hikyo-Org/Hikyo PATH="$work/bin:$PATH" "$checker" "${2:-$work/workflows}"
}

check 'busy.yml=success quiet.yaml=none inline.yml=skipped listed.yml=success scalar.yml=none commented.yml=none' >/dev/null ||
	fail 'healthy workflows were reported'
check 'busy.yml=success quiet.yaml=null inline.yml=cancelled listed.yml=success scalar.yml=none commented.yml=none' >/dev/null ||
	fail 'a run still in progress was reported'

if out=$(check 'busy.yml=success quiet.yaml=startup_failure inline.yml=success listed.yml=success scalar.yml=none commented.yml=none' 2>&1); then
	fail 'a quiet workflow that failed alone was accepted'
fi
case "$out" in
*'quiet.yaml https://example.invalid/quiet.yaml'*) ;;
*) fail "the failing workflow was not named: $out" ;;
esac
case "$out" in
*busy.yml* | *inline.yml* | *listed.yml* | *other.yml* | *lookalike.yml* | *mention.yml* | *scalar.yml* | *commented.yml*) fail "a healthy or untriggered workflow was named: $out" ;;
esac

if out=$(check 'busy.yml=success quiet.yaml=success inline.yml=startup_failure listed.yml=success scalar.yml=none commented.yml=none' 2>&1); then
	fail 'an inline-triggered workflow that failed was accepted'
fi
case "$out" in *inline.yml*) ;; *) fail "the inline workflow was not named: $out" ;; esac

if out=$(check 'busy.yml=success quiet.yaml=error inline.yml=success listed.yml=success scalar.yml=none commented.yml=none' 2>&1); then
	fail 'a workflow that could not be assessed was accepted'
fi
case "$out" in *quiet.yaml*) ;; *) fail "the unassessed workflow was not named: $out" ;; esac
if check 'busy.yml=success quiet.yaml=garbage inline.yml=success listed.yml=success scalar.yml=none commented.yml=none' >/dev/null 2>&1; then
	fail 'an unreadable answer was accepted'
fi
if check 'busy.yml=success quiet.yaml=empty inline.yml=success listed.yml=success scalar.yml=none commented.yml=none' >/dev/null 2>&1; then
	fail 'a run without a conclusion was accepted'
fi
if check 'busy.yml=success quiet.yaml=scalar inline.yml=success listed.yml=success scalar.yml=none commented.yml=none' >/dev/null 2>&1; then
	fail 'a run that is not an object was accepted'
fi
for odd in object false; do
	if check "busy.yml=success quiet.yaml=$odd inline.yml=success listed.yml=success scalar.yml=none commented.yml=none" >/dev/null 2>&1; then
		fail "a conclusion that is $odd was accepted"
	fi
done
if check 'busy.yml=success quiet.yaml=success inline.yml=success scalar.yml=none commented.yml=none' >/dev/null 2>&1; then
	fail 'a workflow with no answer was accepted'
fi
if out=$(check 'busy.yml=success quiet.yaml=success inline.yml=success listed.yml=startup_failure scalar.yml=none commented.yml=none' 2>&1); then
	fail 'a workflow with a quoted, listed trigger that failed was accepted'
fi
summary="$work/summary.md"
: >"$summary"
GITHUB_STEP_SUMMARY=$summary check 'busy.yml=startup_failure quiet.yaml=success inline.yml=success listed.yml=success scalar.yml=none commented.yml=none' >/dev/null 2>&1 || true
grep -q 'busy.yml https://example.invalid/busy.yml' "$summary" || fail 'the job summary did not name the failing workflow'
mkdir "$work/unreadable" && cp "$work/workflows/busy.yml" "$work/unreadable/" && mkdir "$work/unreadable/dir.yml"
if check 'busy.yml=success' "$work/unreadable" >/dev/null 2>&1; then
	fail 'a workflow file that could not be read was skipped'
fi
# Flow collections split across lines, next to a block-mapped workflow.
mkdir "$work/flow"
printf 'on: [push,\n  pull_request_target]\n' >"$work/flow/flowseq.yml"
printf 'on: {push: {},\n  pull_request_target: {types: [opened]}}\n' >"$work/flow/flowmap.yml"
cp "$work/workflows/busy.yml" "$work/flow/"
[ "$("$checker" --list "$work/flow" | sort | tr '\n' ' ')" = 'busy.yml flowmap.yml flowseq.yml ' ] ||
	fail "multi-line flow triggers were not listed exactly: $("$checker" --list "$work/flow" | tr '\n' ' ')"
check 'busy.yml=success flowseq.yml=success flowmap.yml=none' "$work/flow" >/dev/null ||
	fail 'healthy flow-triggered workflows were reported'
for broken in flowseq.yml flowmap.yml; do
	if out=$(check "$broken=startup_failure busy.yml=success flowseq.yml=success flowmap.yml=success" "$work/flow" 2>&1); then
		fail "a multi-line flow-triggered workflow that failed was accepted: $broken"
	fi
	case "$out" in *"$broken https://example.invalid/$broken"*) ;; *) fail "the failing $broken was not named: $out" ;; esac
	case "$out" in *busy.yml*) fail "the healthy workflow was named: $out" ;; esac
done
mkdir "$work/unparsable" && cp "$work/workflows/busy.yml" "$work/unparsable/"
printf 'on: [push,\n' >"$work/unparsable/broken.yml"
if check 'busy.yml=success broken.yml=success' "$work/unparsable" >/dev/null 2>&1; then
	fail 'a workflow file that could not be parsed was skipped'
fi
if check '' "$work/none" >/dev/null 2>&1; then
	fail 'a directory without pull_request_target workflows was accepted'
fi

printf 'check-workflow-startup fixture: per-workflow detection and fail-closed reads passed\n'
