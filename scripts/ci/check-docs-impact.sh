#!/bin/sh
# Usage: check-docs-impact.sh COMPARISON HEAD CHANGED_LIST_FILE
# Fails when a user-visible surface changed without a user docs change or an
# explicit "Docs-Impact: none - <reason>" trailer on a non-merge commit in
# COMPARISON..HEAD. CHANGED_LIST_FILE is the NUL-separated list that
# fast-feedback.sh produces. Run from inside the repository being checked.
set -eu

[ "$#" -eq 3 ] || { printf 'usage: %s COMPARISON HEAD CHANGED_LIST_FILE\n' "$0" >&2; exit 2; }
comparison=$1 head=$2 list=$3

# shortcut: a path containing a newline splits into two entries; none exist in these trees.
changed=$(tr '\0' '\n' <"$list")

if printf '%s\n' "$changed" | grep -Eq '^(docs/site/src/content/docs/|docs/operations/)'; then
	printf 'docs-impact: user docs changed\n'
	exit 0
fi

hints=''
add_hint() {
	if printf '%s\n' "$changed" | grep -Fxq "$1"; then
		hints="$hints  $1 changed: update $2
"
	fi
}
add_hint internal/cli/testdata/help.txt 'docs/site/src/content/docs/docs/cli-reference.mdx and the page for the feature'
add_hint api/openapi.yaml 'the page for the feature (docs/site/src/content/docs/docs/http-api.mdx only for contract-wide rules)'
add_hint internal/config/variables.go 'docs/site/src/content/docs/docs/configuration.mdx'
# The desktop shell documents itself: its wire routes in the protocol spec, its
# launch environment in its README. A change to either document satisfies these two.
if ! printf '%s\n' "$changed" | grep -Eq '^(desktop/README\.md|docs/spec/desktop-shell-protocol\.md)$'; then
	add_hint desktop/internal/shell/shellroutes.go 'docs/spec/desktop-shell-protocol.md (the /__shell routes and their errors)'
	add_hint desktop/main_darwin.go 'desktop/README.md (the launch environment and build)'
fi

if [ -z "$hints" ]; then
	printf 'docs-impact: no user-visible surface changed\n'
	exit 0
fi

if git log --no-merges --format='%(trailers:key=Docs-Impact,valueonly,unfold)' "$comparison..$head" |
	grep -Eiq '^none - [^[:space:]]'; then
	printf 'docs-impact: opted out with a Docs-Impact trailer\n'
	exit 0
fi

# A Docs-Impact line outside the final trailer block is the usual near miss:
# name the commits so the author moves the line instead of guessing.
misplaced=''
for commit in $(git rev-list --no-merges "$comparison..$head"); do
	if git show -s --format=%B "$commit" | grep -Eq '^Docs-Impact:' &&
		[ -z "$(git show -s --format='%(trailers:key=Docs-Impact,valueonly)' "$commit")" ]; then
		misplaced="$misplaced  $(git show -s --format='%h %s' "$commit")
"
	fi
done

{
	printf 'docs-impact: a user-visible surface changed without a user docs update.\n'
	if [ -n "$misplaced" ]; then
		printf 'These commits hold a Docs-Impact line that is not in the final trailer block,\n'
		printf 'so git does not read it as a trailer; move it next to Signed-off-by:\n%s' "$misplaced"
	fi
	printf '%s' "$hints"
	printf 'Update the page in this PR (any change under docs/site/src/content/docs/ or docs/operations/ satisfies the check).\n'
	printf 'If no docs change is needed, add this trailer to a commit in the PR, in the\n'
	printf 'final trailer block next to Signed-off-by (git ignores trailers elsewhere):\n'
	printf '  Docs-Impact: none - <reason>\n'
	printf 'Trailers exist only on commits. With fast-feedback.sh --working-tree, uncommitted\n'
	printf 'changes are checked, so change the docs page or commit with the trailer.\n'
} >&2
exit 1
