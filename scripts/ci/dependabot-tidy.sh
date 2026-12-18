#!/bin/sh
# Commits `go -C desktop mod tidy` to open Dependabot Go pull requests.
#
# desktop/ is its own module built against the root one (replace => ../), so a
# root bump changes desktop/go.mod and go.sum too. Dependabot does not tidy a
# module it has no update for, and its pull request then fails fast feedback's
# `go -C desktop mod tidy -diff` (#1770, #1946).
#
# go runs only in plan, which holds no write token, with an allowlisted
# environment: modules come from the proxy, checksum-verified, never from version
# control, and tidy runs none of their code. GOTOOLCHAIN=auto follows the pull
# request's go line as CI does; a toolchain is verified the same way. apply makes
# API calls only and reads nothing from plan but desktop/go.mod and go.sum.
#
# Reads use GH_TOKEN (the workflow token); every write uses APP_TOKEN, because a
# push with the workflow token starts no CI and a commit the App creates through
# the API is signed by GitHub. The commit's DCO trailer names the App's bot
# identity, which is also its author, as in vouch-sync.sh.
#
# Once the App commits, Dependabot no longer rebases that pull request on its
# own; `@dependabot recreate` rebuilds it and the next run tidies it again.
#
# Usage: dependabot-tidy.sh plan|apply
#   plan   read-only: for each open Dependabot Go pull request whose desktop
#          module is not tidy, store the tidied files in $TIDY_DIR/<number>/ and
#          publish `prs`, lines of "<number> <head sha> <branch>", to GITHUB_OUTPUT.
#   apply  for each line of $PRS, commit $TIDY_DIR/<number>/ on top of that head.
#          A branch that moved since plan is left to the next run.
# A pull request that fails is reported and the others still run; the exit
# status is then 1.
set -eu

: "${GH_REPO:?}" "${GH_TOKEN:?}" "${TIDY_DIR:?}"
GH_BIN=${GH_BIN:-gh}
mode=${1:-}
remote=${TIDY_REMOTE:-https://github.com/$GH_REPO.git}
work=$(mktemp -d "${TMPDIR:-/tmp}/hikyo-dependabot-tidy.XXXXXX")
trap 'chmod -R u+w "$work" 2>/dev/null; rm -rf "$work"' EXIT HUP INT TERM
failed=0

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
is_branch() { printf '%s\n' "$1" | grep -Eq '^dependabot/go_modules/[A-Za-z0-9._/-]+$' && ! printf '%s\n' "$1" | grep -Fq '..'; }
check_pr() {
	if ! is_number "$1" || ! is_sha "$2" || ! is_branch "$3"; then die "invalid pull request '$1 $2 $3'"; fi
}
write() { GH_TOKEN=${APP_TOKEN:?} "$GH_BIN" "$@"; }
# Each pull request runs in a subshell with errexit, between set +e and
# set -e, so a failure is reported without stopping the others. An if, && or
# || around that subshell would switch errexit off inside it.
report() {
	if [ "$1" -ne 0 ]; then
		note "dependabot-tidy: #$2 failed; see the log."
		failed=1
	fi
}

plan_one() {
	check_pr "$@"
	git init -q "$work/$2"
	git -C "$work/$2" fetch -q --depth=1 "$remote" "$2"
	git -C "$work/$2" checkout -q --detach FETCH_HEAD
	(cd "$work/$2/desktop" && env -i PATH="$PATH" HOME="$work/home" TMPDIR="${TMPDIR:-/tmp}" \
		GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 \
		GOENV=off GOWORK=off GOFLAGS=-modcacherw GOTOOLCHAIN=auto GOVCS='*:off' \
		GOPROXY="${TIDY_GOPROXY:-https://proxy.golang.org}" GOSUMDB="${TIDY_GOSUMDB:-sum.golang.org}" \
		GOPATH="$work/gopath" GOCACHE="$work/gocache" \
		go mod tidy)
	git -C "$work/$2" status --porcelain >"$work/status"
	cut -c4- "$work/status" >"$work/changed"
	if [ ! -s "$work/changed" ]; then
		note "dependabot-tidy: #$1 is tidy."
		return 0
	fi
	while read -r path; do
		case "$path" in desktop/go.mod | desktop/go.sum) ;; *) die "#$1: tidy changed $path" ;; esac
		mkdir -p "$TIDY_DIR/$1/desktop"
		cp "$work/$2/$path" "$TIDY_DIR/$1/$path"
	done <"$work/changed"
	printf '%s %s %s\n' "$1" "$2" "$3" >>"$work/prs"
	note "dependabot-tidy: #$1 needs go -C desktop mod tidy."
}

apply_one() {
	check_pr "$@"
	# Plan's choice is stale once the pull request closed or its branch points
	# anywhere but the planned head: a rewound branch would take the commit as a
	# fast-forward. The non-forced update covers a move after these reads.
	state=$("$GH_BIN" api "repos/$GH_REPO/pulls/$1" --jq '[.state, .user.login, .head.ref] | join(" ")')
	if [ "$state" != "open dependabot[bot] $3" ]; then
		note "dependabot-tidy: #$1 is no longer an open Dependabot pull request on $3; nothing to tidy."
		return 0
	fi
	if ! head=$("$GH_BIN" api "repos/$GH_REPO/git/ref/heads/$3" --jq '.object.sha' 2>"$work/err"); then
		grep -F '(HTTP 404)' "$work/err" >/dev/null || { cat "$work/err" >&2; die "#$1: could not read $3"; }
		note "dependabot-tidy: #$1 lost its branch since plan; nothing to tidy."
		return 0
	fi
	if [ "$head" != "$2" ]; then
		note "dependabot-tidy: #$1 moved since plan; the next run tidies it."
		return 0
	fi
	base_tree=$("$GH_BIN" api "repos/$GH_REPO/git/commits/$2" --jq '.tree.sha')
	is_sha "$base_tree" || die "#$1: invalid tree"
	: >"$work/entries"
	for path in desktop/go.mod desktop/go.sum; do
		[ -f "$TIDY_DIR/$1/$path" ] || continue
		blob=$(jq -n --rawfile c "$TIDY_DIR/$1/$path" '{content: $c, encoding: "utf-8"}' |
			write api -X POST "repos/$GH_REPO/git/blobs" --input - --jq '.sha')
		is_sha "$blob" || die "#$1: invalid blob"
		jq -n --arg path "$path" --arg blob "$blob" '{path: $path, mode: "100644", type: "blob", sha: $blob}' >>"$work/entries"
	done
	[ -s "$work/entries" ] || die "#$1: plan stored no files"
	jq -s --arg base "$base_tree" '{base_tree: $base, tree: .}' "$work/entries" >"$work/tree.json"
	tree=$(write api -X POST "repos/$GH_REPO/git/trees" --input "$work/tree.json" --jq '.sha')
	is_sha "$tree" || die "#$1: invalid tree"
	printf 'fix(deps): tidy the desktop module for the Dependabot bump\n\ndesktop/ builds against the root module (replace => ../), so the root\nbump changes its go.mod and go.sum as well.\n\nSigned-off-by: %s\n' "$identity" >"$work/message"
	# author and committer are omitted so GitHub signs the commit as the App.
	jq -n --rawfile m "$work/message" --arg tree "$tree" --arg parent "$2" \
		'{message: $m, tree: $tree, parents: [$parent]}' >"$work/commit.json"
	write api -X POST "repos/$GH_REPO/git/commits" --input "$work/commit.json" \
		--jq '.sha, .author.name, .author.email, (.verification.verified | tostring)' >"$work/commit"
	{
		read -r commit
		read -r c_name
		read -r c_email
		read -r c_verified
	} <"$work/commit"
	is_sha "$commit" || die "#$1: invalid commit"
	# The DCO check wants Signed-off-by to equal the author exactly, and the
	# signature rule wants a verified commit.
	[ "$c_name <$c_email>" = "$identity" ] || die "#$1: commit author '$c_name <$c_email>' differs from '$identity'"
	[ "$c_verified" = true ] || die "#$1: GitHub did not sign the commit"
	# Not forced: a branch Dependabot rebased since plan keeps its new head.
	if write api -X PATCH "repos/$GH_REPO/git/refs/heads/$3" -f "sha=$commit" -F force=false >/dev/null 2>"$work/err"; then
		note "dependabot-tidy: #$1 now holds $commit."
	elif grep -F 'not a fast forward' "$work/err" >/dev/null; then
		note "dependabot-tidy: #$1 moved since plan; the next run tidies it."
	elif grep -F 'Reference does not exist' "$work/err" >/dev/null; then
		note "dependabot-tidy: #$1 lost its branch since plan; nothing to tidy."
	else
		cat "$work/err" >&2
		die "#$1: could not update $3"
	fi
}

case "$mode" in
plan)
	: "${GITHUB_OUTPUT:?}"
	"$GH_BIN" api --paginate "repos/$GH_REPO/pulls?state=open&per_page=100" --jq '.[]
		| select(.user.login == "dependabot[bot]" and .head.repo.full_name == .base.repo.full_name and (.head.ref | startswith("dependabot/go_modules/")))
		| "\(.number) \(.head.sha) \(.head.ref)"' >"$work/candidates"
	: >"$work/prs"
	while read -r number sha branch; do
		set +e
		(
			set -e
			plan_one "$number" "$sha" "$branch"
		) </dev/null
		report $? "$number"
		set -e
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
		set +e
		(
			set -e
			apply_one "$number" "$sha" "$branch"
		) </dev/null
		report $? "$number"
		set -e
	done <"$work/prs"
	;;
*) die "usage: dependabot-tidy.sh plan|apply" ;;
esac
exit "$failed"
