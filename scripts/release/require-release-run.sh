#!/bin/sh
# Refuse unless the newest release workflow run for exactly TAG at COMMIT succeeded.
set -eu
: "${GH_BIN:=gh}"
[ "$#" -eq 3 ] || { printf 'usage: %s REPOSITORY TAG COMMIT\n' "$0" >&2; exit 2; }
repository=$1 tag=$2 commit=$3
runs=$("$GH_BIN" api "repos/$repository/actions/workflows/release.yml/runs?event=push&head_sha=$commit&per_page=100")
printf '%s\n' "$runs" | \
  jq -e --arg tag "$tag" --arg commit "$commit" '
    [.workflow_runs[] | select(.head_sha == $commit and .head_branch == $tag)] |
    sort_by(.run_number,.run_attempt) | last | .status == "completed" and .conclusion == "success"
  ' >/dev/null || { printf 'publication: exact tag build must succeed\n' >&2; exit 1; }
