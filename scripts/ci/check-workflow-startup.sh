#!/bin/sh
set -eu

# Fails when a workflow's latest pull_request_target run ended in
# startup_failure. Such a run has no jobs and posts no check, so nothing else
# reports it (#1697). Asks for each workflow that names the trigger
# separately, so a quiet workflow that fails alone is still seen, and fails
# closed on any workflow it cannot assess. A workflow with no runs has not
# failed. TestStartupWatchdogCoversEveryPullRequestTargetWorkflow keeps the
# match a superset of the triggers GitHub parses.
# shortcut: only the latest run counts, so while main and dev hold different
# copies of a workflow a failure on one base can be masked by a pass on the
# other; read per base branch if that ever matters.
# Usage: check-workflow-startup.sh [--list] [workflow-dir]

list=false
if [ "${1:-}" = --list ]; then
	list=true
	shift
fi
dir=${1:-.github/workflows}

workflows=''
for path in "$dir"/*.yml "$dir"/*.yaml; do
	[ -e "$path" ] || continue
	# The event as a mapping key, a list item or scalar under `on:`, or inside a
	# flow collection on the `on:` line, each optionally followed by a comment.
	rc=0
	grep -qE "^[[:space:]]*(-[[:space:]]*)?[\"']?pull_request_target[\"']?[[:space:]]*(:.*)?([[:space:]]+#.*)?\$|^[\"']?on[\"']?[[:space:]]*:.*[^A-Za-z0-9_]pull_request_target([^A-Za-z0-9_]|\$)" "$path" || rc=$?
	case "$rc" in
	0) workflows="$workflows${path##*/}
" ;;
	1) ;;
	*)
		printf 'check-workflow-startup: cannot read %s\n' "$path" >&2
		exit 2
		;;
	esac
done
if [ -z "$workflows" ]; then
	printf 'check-workflow-startup: no pull_request_target workflow found in %s\n' "$dir" >&2
	exit 2
fi
if "$list"; then
	printf '%s' "$workflows"
	exit 0
fi

repo=${GH_REPO:?GH_REPO names the repository}
failed='' unknown=''
for file in $workflows; do
	if listing=$(gh api "repos/$repo/actions/workflows/$file/runs?event=pull_request_target&per_page=1") &&
		latest=$(printf '%s\n' "$listing" | jq -er '
			if (.workflow_runs | type) != "array" then error("no workflow_runs") else . end
			| if .workflow_runs == [] then "none "
			  # A run in progress has conclusion null; a run that is not an object, or whose
			  # conclusion is missing or neither a string nor null, is unreadable.
			  elif .workflow_runs[0] | has("conclusion") and (.conclusion | type | . == "string" or . == "null")
			  then .workflow_runs[0] | "\(.conclusion) \(.html_url // "")"
			  else error("unreadable run") end
		'); then
		case "$latest" in
		'startup_failure '*) failed="$failed- $file ${latest#startup_failure }
" ;;
		esac
	else
		unknown="$unknown- $file
"
	fi
done

report=''
if [ -n "$failed" ]; then
	report="Workflows whose latest pull_request_target run failed to start:
$failed"
fi
if [ -n "$unknown" ]; then
	report="${report}Workflows whose latest pull_request_target run could not be read:
$unknown"
fi
if [ -z "$report" ]; then
	exit 0
fi
printf '%s' "$report" >&2
if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
	printf '%s' "$report" >>"$GITHUB_STEP_SUMMARY"
fi
exit 1
