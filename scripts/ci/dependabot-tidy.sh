#!/bin/sh
# Commits `go -C desktop mod tidy` to open Dependabot Go pull requests.
#
# desktop/ is its own module built against the root one (replace => ../), so a
# root bump changes desktop/go.mod and go.sum too. Dependabot does not tidy a
# module it has no update for, and its pull request then fails fast feedback's
# `go -C desktop mod tidy -diff` (#1770, #1946).
#
# Reads use GH_TOKEN (the workflow token); every write uses APP_TOKEN, because a
# push with the workflow token starts no CI and a commit the App creates through
# the API is signed by GitHub. The commit's DCO trailer names the App's bot
# identity, which is also its author, as in vouch-sync.sh.
#
# go runs on the pull request's files with GOTOOLCHAIN=local and neither token in
# its environment. Tidy resolves and checksum-verifies modules but runs none of
# their code.
#
# Usage: dependabot-tidy.sh plan|apply
#   plan   read-only: publish `prs`, lines of "<number> <head sha> <branch>" for
#          each open Dependabot Go pull request whose desktop module is not tidy,
#          to GITHUB_OUTPUT. The App-token job runs only when it is non-empty.
#   apply  for each line of $PRS, commit the tidied files on top of that head.
#          A branch that moved since plan is left to the next run.
set -eu

: "${GH_REPO:?}" "${GH_TOKEN:?}"
GH_BIN=${GH_BIN:-gh}
mode=${1:-}
remote=${TIDY_REMOTE:-https://github.com/$GH_REPO.git}
work=$(mktemp -d "${TMPDIR:-/tmp}/hikyo-dependabot-tidy.XXXXXX")
trap 'rm -rf "$work"' EXIT HUP INT TERM

note() {
	printf '%s\n' "$*"
	if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then printf '%s\n' "$*" >>"$GITHUB_STEP_SUMMARY"; fi
}
die() {
	printf 'dependabot-tidy: %s\n' "$*" >&2
	exit 1
}
is_sha() { printf '%s\n' "$1" | grep -Eq '^[0-9a-f]{40}$'; }
is_number() { printf '%s\n' "$1" | grep -Eq '^[1-9][0-9]*$'; }
is_branch() { printf '%s\n' "$1" | grep -Eq '^dependabot/go_modules/[A-Za-z0-9._/-]+$'; }
write() { GH_TOKEN=${APP_TOKEN:?} "$GH_BIN" "$@"; }

# checkout <sha>: fetches that commit alone into a fresh repository.
checkout() {
	git init -q "$work/$1"
	git -C "$work/$1" fetch -q --depth=1 "$remote" "$1"
	git -C "$work/$1" checkout -q --detach FETCH_HEAD
}
# tidy <sha> [flags]: go mod tidy in that checkout's desktop module.
tidy() {
	dir=$work/$1
	shift
	env -u GH_TOKEN -u APP_TOKEN GOTOOLCHAIN=local go -C "$dir/desktop" mod tidy "$@"
}

case "$mode" in
plan)
	: "${GITHUB_OUTPUT:?}"
	"$GH_BIN" api --paginate "repos/$GH_REPO/pulls?state=open&per_page=100" --jq '.[]
		| select(.user.login == "dependabot[bot]" and .head.repo.full_name == .base.repo.full_name and (.head.ref | startswith("dependabot/go_modules/")))
		| "\(.number) \(.head.sha) \(.head.ref)"' >"$work/candidates"
	: >"$work/prs"
	while read -r number sha branch; do
		is_number "$number" && is_sha "$sha" && is_branch "$branch" || die "invalid pull request '$number $sha $branch'"
		checkout "$sha"
		# -diff also fails when tidy cannot run; apply then reports that error.
		if tidy "$sha" -diff >/dev/null 2>&1; then
			note "dependabot-tidy: #$number is tidy."
		else
			note "dependabot-tidy: #$number needs go -C desktop mod tidy."
			printf '%s %s %s\n' "$number" "$sha" "$branch" >>"$work/prs"
		fi
	done <"$work/candidates"
	{
		printf 'prs<<PRS\n'
		cat "$work/prs"
		printf 'PRS\n'
	} >>"$GITHUB_OUTPUT"
	;;
apply)
	: "${APP_TOKEN:?}" "${APP_SLUG:?}"
	printf '%s\n' "$APP_SLUG" | grep -Eq '^[a-z0-9-]+$' || die 'invalid app slug'
	app_id=$("$GH_BIN" api "users/$APP_SLUG%5Bbot%5D" --jq '.id | tostring')
	is_number "$app_id" || die 'invalid app user id'
	identity="${APP_SLUG}[bot] <${app_id}+${APP_SLUG}[bot]@users.noreply.github.com>"
	printf '%s\n' "${PRS:-}" >"$work/prs"
	while read -r number sha branch; do
		[ -n "$number" ] || continue
		is_number "$number" && is_sha "$sha" && is_branch "$branch" || die "invalid pull request '$number $sha $branch'"
		checkout "$sha"
		tidy "$sha"
		changed=$(git -C "$work/$sha" status --porcelain | cut -c4-)
		if [ -z "$changed" ]; then
			note "dependabot-tidy: #$number is already tidy."
			continue
		fi
		for path in $changed; do
			case "$path" in desktop/go.mod | desktop/go.sum) ;; *) die "#$number: tidy changed $path" ;; esac
		done
		base_tree=$("$GH_BIN" api "repos/$GH_REPO/git/commits/$sha" --jq '.tree.sha')
		is_sha "$base_tree" || die "#$number: invalid tree"
		for path in $changed; do
			blob=$(jq -n --rawfile c "$work/$sha/$path" '{content: $c, encoding: "utf-8"}' |
				write api -X POST "repos/$GH_REPO/git/blobs" --input - --jq '.sha')
			is_sha "$blob" || die "#$number: invalid blob"
			jq -n --arg path "$path" --arg blob "$blob" '{path: $path, mode: "100644", type: "blob", sha: $blob}'
		done | jq -s --arg base "$base_tree" '{base_tree: $base, tree: .}' >"$work/tree.json"
		tree=$(write api -X POST "repos/$GH_REPO/git/trees" --input "$work/tree.json" --jq '.sha')
		is_sha "$tree" || die "#$number: invalid tree"
		printf 'fix(deps): tidy the desktop module for the Dependabot bump\n\ndesktop/ builds against the root module (replace => ../), so the root\nbump changes its go.mod and go.sum as well.\n\nSigned-off-by: %s\n' "$identity" >"$work/message"
		# author and committer are omitted so GitHub signs the commit as the App.
		commit=$(jq -n --rawfile m "$work/message" --arg tree "$tree" --arg parent "$sha" \
			'{message: $m, tree: $tree, parents: [$parent]}' |
			write api -X POST "repos/$GH_REPO/git/commits" --input - --jq '[.sha, .author.name, .author.email, (.verification.verified | tostring)] | join("\t")') ||
			die "#$number: could not create the commit"
		IFS=$(printf '\t') read -r commit c_name c_email c_verified <<COMMIT
$commit
COMMIT
		is_sha "$commit" || die "#$number: invalid commit"
		# The DCO check wants Signed-off-by to equal the author exactly, and the
		# signature rule wants a verified commit.
		[ "$c_name <$c_email>" = "$identity" ] || die "#$number: commit author '$c_name <$c_email>' differs from '$identity'"
		[ "$c_verified" = true ] || die "#$number: GitHub did not sign the commit"
		# Not forced: a branch Dependabot rebased since plan keeps its new head.
		if write api -X PATCH "repos/$GH_REPO/git/refs/heads/$branch" -f "sha=$commit" -F force=false >/dev/null 2>"$work/err"; then
			note "dependabot-tidy: #$number now holds $commit."
		elif grep -F 'not a fast forward' "$work/err" >/dev/null; then
			note "dependabot-tidy: #$number moved since plan; the next run tidies it."
		else
			cat "$work/err" >&2
			die "#$number: could not update $branch"
		fi
	done <"$work/prs"
	;;
*) die "usage: dependabot-tidy.sh plan|apply" ;;
esac
