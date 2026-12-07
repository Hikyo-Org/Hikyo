#!/bin/sh
set -eu

# Fails when a workflow's latest pull_request_target run ended in
# startup_failure. Such a run has no jobs and posts no check, so nothing else
# reports it (#1697). Asks for each workflow that names the trigger
# separately, so a quiet workflow that fails alone is still seen, and fails
# closed on any workflow it cannot assess. A workflow with no runs has not
# failed. TestStartupWatchdogCoversEveryPullRequestTargetWorkflow holds the
# list equal to the workflows whose parsed `on` names the trigger.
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

python3 -c 'import yaml' 2>/dev/null || {
	printf 'check-workflow-startup: python3 with PyYAML is required\n' >&2
	exit 2
}
# A YAML parser, not a line match, so flow collections split across lines are
# read the way GitHub reads them. A file that cannot be read or parsed fails closed.
# shellcheck disable=SC2016 # Python source, not shell.
workflows=$(python3 -c '
import glob, os, sys, yaml
for path in sorted(glob.glob(os.path.join(sys.argv[1], "*.yml")) + glob.glob(os.path.join(sys.argv[1], "*.yaml"))):
    try:
        with open(path) as f:
            doc = yaml.safe_load(f)
    except (OSError, yaml.YAMLError) as e:
        sys.exit("check-workflow-startup: cannot read %s: %s" % (path, e))
    if not isinstance(doc, dict):
        sys.exit("check-workflow-startup: %s is not a workflow mapping" % path)
    # YAML 1.1 reads a bare `on` key as the boolean true.
    on = doc.get(True, doc.get("on"))
    if on == "pull_request_target" or isinstance(on, (list, dict)) and "pull_request_target" in on:
        print(os.path.basename(path))
' "$dir") || exit 2
if [ -z "$workflows" ]; then
	printf 'check-workflow-startup: no pull_request_target workflow found in %s\n' "$dir" >&2
	exit 2
fi
if "$list"; then
	printf '%s\n' "$workflows"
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
