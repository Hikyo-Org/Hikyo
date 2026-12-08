#!/bin/sh
set -eu

# Closes, with a comment, the open alert issue with this title once its condition
# clears. Only issues this workflow's bot opened count, bound by user id and type as
# in the open steps: the repository is public, so anyone else's issue with the same
# title must not be closed. The open steps stay inline in each workflow because they
# must run when the checkout that provides this script failed.
# Usage: close-alert-issue.sh <title> <comment>

[ $# -eq 2 ] || { printf 'usage: close-alert-issue.sh <title> <comment>\n' >&2; exit 64; }
title=$1 comment=$2
repo=${GITHUB_REPOSITORY:?GITHUB_REPOSITORY names the repository}

listing=$(gh api --paginate --slurp "repos/$repo/issues?state=open&creator=github-actions%5Bbot%5D&per_page=100")
numbers=$(printf '%s\n' "$listing" | jq -r --arg title "$title" \
	'.[][] | select(.pull_request == null and .user.type == "Bot" and .user.id == 41898282 and .title == $title) | .number')
for number in $numbers; do
	gh issue close "$number" --repo "$repo" --comment "$comment"
done
