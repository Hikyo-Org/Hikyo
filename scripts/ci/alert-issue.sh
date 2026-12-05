#!/bin/sh
set -eu

# Keeps one alert issue per title: `open` creates it, or comments the new
# failure on the one the workflow already has open, and `close` comments on and
# closes it once the condition clears. Only issues github-actions[bot] opened count, because the
# repository is public and anyone else's issue with the same title must neither
# silence the alert nor receive its updates.
# Usage: alert-issue.sh open|close <title> <body>

[ $# -eq 3 ] || { printf 'usage: alert-issue.sh open|close <title> <body>\n' >&2; exit 64; }
mode=$1 title=$2 body=$3
repo=${GITHUB_REPOSITORY:?GITHUB_REPOSITORY names the repository}
case "$mode" in open | close) ;; *) printf 'alert-issue: unknown mode %s\n' "$mode" >&2; exit 64 ;; esac

listing=$(gh api --paginate --slurp "repos/$repo/issues?state=open&creator=github-actions%5Bbot%5D&per_page=100")
# The creator filter is applied again here, so the result never depends on the
# server honouring it. The bot is bound by its user id and type, as in reliability.yml.
numbers=$(printf '%s\n' "$listing" | jq -er --arg title "$title" '
	[.[][] | select(.pull_request == null and .user.type == "Bot" and .user.id == 41898282 and .title == $title) | .number]
	| map(tostring) | join(" ")
')

if [ "$mode" = open ]; then
	if [ -z "$numbers" ]; then
		gh issue create --repo "$repo" --title "$title" --body "$body"
	fi
	for number in $numbers; do
		gh issue comment "$number" --repo "$repo" --body "$body"
	done
	exit 0
fi
for number in $numbers; do
	gh issue close "$number" --repo "$repo" --comment "$body"
done
