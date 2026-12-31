#!/usr/bin/env bash
# Records and checks the local review score of a branch (the coderabbit-preflight
# skill). The pre-push hook refuses a branch whose diff has no score of 9 or more.
# The key is a hash of the diff without its line numbers, so a reworded commit, or
# a rebase that leaves the ten lines around the change alone, keeps the score. Any
# other edit needs a new one.
# shortcut: a line moved between places with the same ten lines on both sides keeps
# the score; key on the file blobs instead if that ever hides a change.
# Usage: review-score.sh record BASE HEAD MAJOR MINOR TRIVIAL
#        review-score.sh check BASE HEAD
set -euo pipefail

usage() {
	printf 'usage: %s record BASE HEAD MAJOR MINOR TRIVIAL | check BASE HEAD\n' "$0" >&2
	exit 2
}

(($# >= 3)) || usage
command=$1 base=$2 head=$3
shift 3
merge_base=$(git merge-base "$base" "$head")
# diff-tree is plumbing: the user's diff settings cannot change the key. A text
# file's blob ids change with any edit elsewhere in it, so only a binary file, whose
# diff shows nothing else, keeps its index line.
key=''
if ! git diff-tree --quiet "$merge_base" "$head"; then
	# LC_ALL=C: macOS awk stops at bytes that are not UTF-8.
	key=$(git diff-tree -p -U10 --full-index "$merge_base" "$head" | LC_ALL=C awk '
		/^index / { index_line = $0; next }
		/^Binary files / { print index_line }
		/^@@ / { print "@@"; next }
		{ print }
	' | git hash-object --stdin)
fi
scores=$(git rev-parse --path-format=absolute --git-common-dir)/hikyo-review-scores

case "$command" in
record)
	(($# == 3)) || usage
	for count in "$@"; do
		[[ $count =~ ^(0|[1-9][0-9]{0,3})$ ]] || usage
	done
	[[ -n $key ]] || { printf 'review-score: %s adds nothing to %s\n' "$head" "$base" >&2; exit 1; }
	score=$((10 - 4 * $1 - 2 * $2 - $3))
	((score >= 0)) || score=0
	printf '%s %s\n' "$key" "$score" >>"$scores"
	printf 'review-score: %s/10 recorded for %s..%s\n' "$score" "$merge_base" "$head"
	((score >= 9)) || { printf 'review-score: the pre-push hook needs 9/10; fix the open findings and review the new diff\n' >&2; exit 1; }
	;;
check)
	(($# == 0)) || usage
	[[ -n $key ]] || exit 0
	# The newest record for this diff decides.
	score=''
	[[ ! -f $scores ]] || score=$(awk -v key="$key" '$1 == key { score = $2 } END { print score }' "$scores")
	description='no recorded review score'
	if [[ -n $score ]]; then
		((score < 9)) || exit 0
		description="a recorded score of $score/10"
	fi
	printf 'review-score: %s has %s; the hook needs 9/10\n' "$head" "$description" >&2
	exit 1
	;;
*) usage ;;
esac
