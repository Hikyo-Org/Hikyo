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
#   apply  for each line of $PRS, commit $TIDY_DIR/<number>/ on top of that head,
#          only while the pull request is open and its branch still at that head.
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
	# anywhere but the planned head; these reads skip such a pull request quietly.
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
	: >"$work/additions"
	for path in desktop/go.mod desktop/go.sum; do
		[ -f "$TIDY_DIR/$1/$path" ] || continue
		jq -n --arg path "$path" --rawfile c "$TIDY_DIR/$1/$path" '{path: $path, contents: ($c | @base64)}' >>"$work/additions"
	done
	[ -s "$work/additions" ] || die "#$1: plan stored no files"
	printf 'desktop/ builds against the root module (replace => ../), so the root\nbump changes its go.mod and go.sum as well.\n\nSigned-off-by: %s\n' "$identity" >"$work/body"
	# createCommitOnBranch commits only while the branch still points at the
	# planned head (expectedHeadOid), so no rewind or rebase after the reads
	# above can take the commit. GitHub authors and signs it as the App.
	jq -s --arg repo "$GH_REPO" --arg branch "$3" --arg head "$2" --rawfile body "$work/body" '{
		query: "mutation($input: CreateCommitOnBranchInput!) { createCommitOnBranch(input: $input) { commit { oid author { name email } signature { isValid } } } }",
		variables: {input: {
			branch: {repositoryNameWithOwner: $repo, branchName: $branch},
			expectedHeadOid: $head,
			message: {headline: "fix(deps): tidy the desktop module for the Dependabot bump", body: $body},
			fileChanges: {additions: .}
		}}
	}' "$work/additions" >"$work/mutation.json"
	if ! write api graphql --input "$work/mutation.json" \
		--jq '.data.createCommitOnBranch.commit | .oid, .author.name, .author.email, (.signature.isValid | tostring)' >"$work/commit" 2>"$work/err"; then
		cat "$work/err" >&2
		die "#$1: could not commit to $3; a branch that moved since the reads above is left to the next run"
	fi
	{
		read -r commit
		read -r c_name
		read -r c_email
		read -r c_verified
	} <"$work/commit"
	is_sha "$commit" || die "#$1: invalid commit"
	# The commit is on the branch now; these fail the run loudly, and the DCO and
	# signature checks keep such a commit from merging.
	[ "$c_name <$c_email>" = "$identity" ] || die "#$1: commit $commit author '$c_name <$c_email>' differs from '$identity'"
	[ "$c_verified" = true ] || die "#$1: GitHub did not sign commit $commit"
	note "dependabot-tidy: #$1 now holds $commit."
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
