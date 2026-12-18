#!/bin/sh
# Tidies desktop/ on open Dependabot Go pull requests (#1962). desktop/ replaces
# the root module with ../, so a root bump changes desktop's module graph without
# touching desktop's own requirements, and Dependabot, which updates each
# directory on its own, leaves desktop/go.mod and desktop/go.sum stale. The
# `go -C desktop mod tidy -diff` feedback check then fails (#1599).
#
# Usage: dependabot-desktop-tidy.sh tidy OUT | push IN
#   tidy  read-only (GH_TOKEN only): for each open same-repository Dependabot
#         go_modules PR, run `go -C desktop mod tidy` on its head and, when that
#         changes anything, write OUT/<pr>/{head,go.mod,go.sum}. Publishes
#         `changed` (true|false) to GITHUB_OUTPUT. Never executes PR code: tidy
#         only resolves and downloads modules.
#   push  for each IN/<pr> whose PR is still open, Dependabot's and at the same
#         head, add one commit on top that holds the tidied files. Reads use
#         GH_TOKEN; writes use APP_TOKEN, so GitHub signs the commit as the App
#         and the push starts CI. The DCO trailer names the App's bot identity,
#         which is also the commit's author.
set -eu

: "${GH_REPO:?}" "${GH_TOKEN:?}"
GH_BIN=${GH_BIN:-gh}
GO_BIN=${GO_BIN:-go}
mode=${1:?usage: dependabot-desktop-tidy.sh tidy OUT | push IN}
dir=${2:?usage: dependabot-desktop-tidy.sh tidy OUT | push IN}
tab=$(printf '\t')
work=$(mktemp -d "${TMPDIR:-/tmp}/hikyo-desktop-tidy.XXXXXX")
trap 'rm -rf "$work"' EXIT HUP INT TERM

note() {
	printf '%s\n' "$*"
	if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then printf '%s\n' "$*" >>"$GITHUB_STEP_SUMMARY"; fi
}
die() {
	printf 'dependabot-desktop-tidy: %s\n' "$*" >&2
	exit 1
}
is_sha() { printf '%s\n' "$1" | grep -Eq '^[0-9a-f]{40}$'; }
is_number() { printf '%s\n' "$1" | grep -Eq '^[1-9][0-9]*$'; }
is_ref() { printf '%s\n' "$1" | grep -Eq '^dependabot/go_modules/[A-Za-z0-9._/-]+$'; }
write() { GH_TOKEN=$APP_TOKEN "$GH_BIN" "$@"; }

# Prints "<state> <ref> <sha>" for a PR that is Dependabot's, from this
# repository and on a go_modules branch, and nothing for any other PR.
pr_filter='select(.user.login == "dependabot[bot]" and .head.repo.full_name == "'"$GH_REPO"'" and (.head.ref | startswith("dependabot/go_modules/")))'

case $mode in
tidy)
	mkdir -p "$dir"
	"$GH_BIN" api --paginate "repos/$GH_REPO/pulls?state=open&per_page=100" \
		--jq ".[] | $pr_filter | [(.number | tostring), .head.sha] | @tsv" >"$work/prs"
	changed=false
	while IFS=$tab read -r pr sha; do
		{ is_number "$pr" && is_sha "$sha"; } || die "invalid pull request line: $pr $sha"
		git fetch --quiet --no-tags --depth=1 origin "$sha"
		git worktree add --quiet --detach "$work/$pr" "$sha"
		"$GO_BIN" -C "$work/$pr/desktop" mod tidy || die "go mod tidy failed in desktop/ for #$pr"
		if git -C "$work/$pr" diff --quiet -- desktop/go.mod desktop/go.sum; then
			note "dependabot-desktop-tidy: #$pr ($sha) already has a tidy desktop/."
		else
			mkdir "$dir/$pr"
			printf '%s\n' "$sha" >"$dir/$pr/head"
			cp "$work/$pr/desktop/go.mod" "$work/$pr/desktop/go.sum" "$dir/$pr/"
			changed=true
			note "dependabot-desktop-tidy: #$pr ($sha) needs a desktop/ tidy."
		fi
		git worktree remove --force "$work/$pr"
	done <"$work/prs"
	if [ -n "${GITHUB_OUTPUT:-}" ]; then printf 'changed=%s\n' "$changed" >>"$GITHUB_OUTPUT"; fi
	;;
push)
	: "${APP_TOKEN:?}" "${APP_SLUG:?}"
	printf '%s\n' "$APP_SLUG" | grep -Eq '^[a-z0-9-]+$' || die 'invalid app slug'
	app_id=$("$GH_BIN" api "users/$APP_SLUG%5Bbot%5D" --jq '.id | tostring')
	is_number "$app_id" || die 'invalid app user id'
	identity="${APP_SLUG}[bot] <${app_id}+${APP_SLUG}[bot]@users.noreply.github.com>"
	failed=0
	for path in "$dir"/*/; do
		[ -d "$path" ] || continue
		pr=$(basename "$path")
		is_number "$pr" || die "invalid pull request directory: $pr"
		head=$(cat "$path/head")
		is_sha "$head" || die "invalid head for #$pr"
		# A PR that moved, closed or changed hands since the tidy job is left for
		# the next run, which tidies its current head.
		current=$("$GH_BIN" api "repos/$GH_REPO/pulls/$pr" --jq "$pr_filter | [.state, .head.ref, .head.sha] | @tsv")
		IFS=$tab read -r state ref sha <<CURRENT || true
$current
CURRENT
		if [ "${state:-}" != open ] || [ "${sha:-}" != "$head" ]; then
			note "dependabot-desktop-tidy: #$pr changed since the tidy ran; skipped."
			continue
		fi
		is_ref "$ref" || die "invalid branch for #$pr: $ref"

		base_tree=$("$GH_BIN" api "repos/$GH_REPO/git/commits/$head" --jq '.tree.sha')
		is_sha "$base_tree" || die "invalid tree for #$pr"
		for file in go.mod go.sum; do
			blob=$(jq -n --rawfile c "$path/$file" '{content: $c, encoding: "utf-8"}' |
				write api -X POST "repos/$GH_REPO/git/blobs" --input - --jq '.sha')
			is_sha "$blob" || die "invalid blob for #$pr desktop/$file"
			printf '%s\n' "$blob" >"$work/$file.blob"
		done
		tree=$(jq -n --arg base "$base_tree" --rawfile mod "$work/go.mod.blob" --rawfile sum "$work/go.sum.blob" \
			'{base_tree: $base, tree: [
				{path: "desktop/go.mod", mode: "100644", type: "blob", sha: ($mod | rtrimstr("\n"))},
				{path: "desktop/go.sum", mode: "100644", type: "blob", sha: ($sum | rtrimstr("\n"))}]}' |
			write api -X POST "repos/$GH_REPO/git/trees" --input - --jq '.sha')
		is_sha "$tree" || die "invalid tree for #$pr"
		printf 'fix(deps): tidy the desktop module for the Go bump\n\ndesktop/ replaces the root module with ../, so this bump changes its module\ngraph too. Generated by go -C desktop mod tidy (#1962).\n\nSigned-off-by: %s\n' "$identity" >"$work/message"
		# author and committer are omitted so GitHub signs the commit as the App.
		commit=$(jq -n --rawfile m "$work/message" --arg tree "$tree" --arg parent "$head" \
			'{message: $m, tree: $tree, parents: [$parent]}' |
			write api -X POST "repos/$GH_REPO/git/commits" --input - --jq '[.sha, .author.name, .author.email, (.verification.verified | tostring)] | @tsv') ||
			die "could not create the commit for #$pr"
		IFS=$tab read -r commit c_name c_email c_verified <<COMMIT
$commit
COMMIT
		is_sha "$commit" || die "invalid commit for #$pr"
		# The DCO check wants Signed-off-by to equal the author exactly, and the
		# signature rule wants a verified commit: stop before either can fail.
		[ "$c_name <$c_email>" = "$identity" ] || die "commit author '$c_name <$c_email>' differs from the sign-off identity '$identity'"
		[ "$c_verified" = true ] || die 'GitHub did not sign the commit'
		# Fast-forward only: a Dependabot push in between wins, and the next run
		# tidies its new head.
		if write api -X PATCH "repos/$GH_REPO/git/refs/heads/$ref" -f "sha=$commit" -F force=false >/dev/null; then
			note "dependabot-desktop-tidy: #$pr ($ref) now holds $commit."
		else
			note "dependabot-desktop-tidy: #$pr ($ref) moved before the push; the next run retries."
			failed=1
		fi
	done
	exit "$failed"
	;;
*) die "unknown mode $mode" ;;
esac
