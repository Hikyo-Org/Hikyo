#!/bin/sh
# Keeps one pull request to main per maintainer-vouched fork author, each adding
# that author to .github/VOUCHED.td, and (dispatch mode) nudges the PR gates so a
# labeled PR is admitted promptly. A maintainer vouches for an author by adding
# the `vouched` label to one of that author's pull requests; pr-gate honours the
# label itself (scripts/ci/pr-gate currentVouch), so this script only makes the
# grant durable.
#
# Authority: pr-gate decides admission (scripts/ci/pr-gate main.go: currentVouch,
# labelVouched, trustdownVouched). This script mirrors their rules (labeler must
# have admin or write now and own the latest `vouched` label event; Trustdown
# parsing is as strict; event history is bounded the same way) but is advisory:
# it only proposes a file change, and a human reviews and merges it.
#
# One sync pull request per author, by construction: each author's own branch
# (automation/vouch/<lowercase login>) is one commit on a main revision adding
# that author alone, and a branch has at most one open pull request to main. The
# workflow's concurrency group serialises runs. Several labeled pull requests by
# one author land in one pull request; authors never share one, so each can be
# reviewed, merged or left open on its own. A branch is rebuilt on main's head
# only when it is not exactly that one commit, its pull request conflicts, or it
# has no open pull request (so no CI to restart), so merging one author does not
# restart the others' CI. Branches and pull requests
# of authors that no longer qualify, and the retired single branch
# automation/vouched, are closed and deleted. vouch-sync_test.sh holds this.
#
# Reads use GH_TOKEN (the workflow token); every write uses APP_TOKEN, because a
# pull request opened with the workflow token starts no CI and a commit created
# by the App through the API is signed by GitHub. The commit's DCO trailer names
# the App's bot identity, which is also the commit's author.
#
# Usage: vouch-sync.sh [plan|sync|dispatch]
#   plan      read-only (GH_TOKEN only): compute what the sync would write and
#             publish `changed` (true|false) and `admit` (lines of "<pr> <base>")
#             to GITHUB_OUTPUT. The workflow runs the App-token job only when
#             changed is true, so an idle run mints no token.
#   sync      the same computation, then only the writes that differ from what
#             the branch and pull request already hold.
#   dispatch  run the gate for each line of $ADMIT.
set -eu

: "${GH_REPO:?}" "${GH_TOKEN:?}"
GH_BIN=${GH_BIN:-gh}
mode=${1:-sync}
server=${GITHUB_SERVER_URL:-https://github.com}
prefix=automation/vouch/
legacy=automation/vouched
label=vouched
file=.github/VOUCHED.td
login_re='^[A-Za-z0-9-]+$'
tab=$(printf '\t')
work=$(mktemp -d "${TMPDIR:-/tmp}/hikyo-vouch-sync.XXXXXX")
trap 'rm -rf "$work"' EXIT HUP INT TERM

note() {
	printf '%s\n' "$*"
	if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then printf '%s\n' "$*" >>"$GITHUB_STEP_SUMMARY"; fi
}
die() {
	printf 'vouch-sync: %s\n' "$*" >&2
	exit 1
}
is_sha() { printf '%s\n' "$1" | grep -Eq '^[0-9a-f]{40}$'; }
is_number() { printf '%s\n' "$1" | grep -Eq '^[1-9][0-9]*$'; }
is_login() { printf '%s\n' "$1" | grep -Eq "$login_re"; }
lower() { printf '%s' "$1" | tr '[:upper:]' '[:lower:]'; }

printf '%s\n' "$GH_REPO" | grep -Eq '^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$' || die 'invalid repository'
repo_lower=$(lower "$GH_REPO")

if [ "$mode" = dispatch ]; then
	# Acceleration only: the gates also read the label on their own schedule.
	# One failed request does not stop the rest; the run still fails afterwards.
	failed=0
	while read -r number base; do
		[ -n "$number" ] || continue
		is_number "$number" || die 'invalid pull request number'
		case "$base" in
		main) workflow=ci-queue-gate.yml ;;
		dev) workflow=ci-dev-gate.yml ;;
		*) die "unexpected base branch for #$number" ;;
		esac
		if "$GH_BIN" workflow run "$workflow" -R "$GH_REPO" -f "pr_number=$number"; then
			note "vouch-sync: asked $workflow to reassess #$number."
		else
			failed=1
			printf 'vouch-sync: could not ask %s to reassess #%s\n' "$workflow" "$number" >&2
		fi
	done <<ADMIT
${ADMIT:-}
ADMIT
	exit "$failed"
fi
case "$mode" in plan | sync) ;; *) die "unknown mode '$mode'" ;; esac
if [ "$mode" = sync ]; then : "${APP_TOKEN:?}" "${APP_SLUG:?}"; fi
now=${VOUCH_NOW:-$(date +%s)}
window=${VOUCH_WINDOW:-900}
printf '%s\n%s\n' "$now" "$window" | grep -Eq '^[0-9]+$' || die 'invalid clock or window'

write() { GH_TOKEN=${APP_TOKEN:?} "$GH_BIN" "$@"; }
# Prints nothing for a missing branch. Any other failure stops the run.
branch_sha() {
	if sha=$("$GH_BIN" api "repos/$GH_REPO/git/ref/heads/$1" --jq '.object.sha' 2>"$work/err"); then
		printf '%s\n' "$sha"
	elif grep -F '(HTTP 404)' "$work/err" >/dev/null; then
		return 0
	else
		cat "$work/err" >&2
		return 1
	fi
}
# permission <login> <id>: the login's permission, or "-" when the response does
# not describe that account or the account no longer exists (HTTP 404).
permission() {
	if out=$("$GH_BIN" api "repos/$GH_REPO/collaborators/$1/permission" --jq \
		"if (.user.id | tostring) == \"$2\" then .permission else \"-\" end" 2>"$work/err"); then
		printf '%s\n' "$out"
	elif grep -F '(HTTP 404)' "$work/err" >/dev/null; then
		printf -- '-\n'
	else
		cat "$work/err" >&2
		return 1
	fi
}
# fetch_file <ref> <out>: decodes the trust list at a ref. Returns 2 for a
# missing file; any other failure, an empty body or invalid base64 stops the run.
fetch_file() {
	if ! "$GH_BIN" api "repos/$GH_REPO/contents/$file?ref=$1" --jq '.content' >"$work/b64" 2>"$work/err"; then
		if grep -F '(HTTP 404)' "$work/err" >/dev/null; then return 2; fi
		cat "$work/err" >&2
		die "could not read $file at $1"
	fi
	tr -d '\n' <"$work/b64" >"$work/b64.flat"
	[ -s "$work/b64.flat" ] || die "$file at $1 has no content"
	base64 -d <"$work/b64.flat" >"$2" 2>/dev/null || die "$file at $1 is not valid base64"
}
can_write() { [ "$1" = admin ] || [ "$1" = write ]; }
# sync_ref <file>: keeps the "<branch>\t..." lines naming a branch this script
# owns, an author branch or the retired single branch; other names are left alone.
sync_ref() { awk -F '\t' -v p="$prefix" -v l="$legacy" '$1 == l || (index($1, p) == 1 && substr($1, length(p) + 1) ~ /^[a-z0-9-]+$/)' "$1"; }
# lookup <key> <file>: the second field of the first line keyed <key>. Keys are
# compared as strings: awk would compare logins such as 1e2 and 1E02 as numbers.
lookup() { awk -F '\t' -v k="$1" '$1 "" == k "" { print $2; exit }' "$2"; }
# with_author <trust list> <login> <out>: the list's header and entries plus
# github:<login>, sorted case-insensitively as the file header asks.
with_author() {
	awk '/^[ \t]*($|#)/ && !e { print; next } { e = 1 }' "$1" >"$3"
	{
		awk '/^[ \t]*($|#)/ && !e { next } { e = 1; print }' "$1" | grep -v '^[ \t]*$' || true
		printf 'github:%s\n' "$2"
	} | awk '{ h = tolower($1); sub(/^-/, "", h); sub(/^github:/, "", h); print h "\t" $0 }' |
		LC_ALL=C sort -t "$tab" -k1,1 -s | cut -f2- >>"$3"
}

main_sha=$(branch_sha main)
is_sha "$main_sha" || die 'invalid main commit'

# 1. Authors main's list already names, vouched or denounced, are skipped. The
# parse mirrors pr-gate's trustdownVouched: platformless handles are github,
# matching is case-insensitive, a leading "-" denounces, and a malformed entry
# stops the run instead of being skipped (a skipped denouncement would turn a
# denounced author into a new one).
# The file and the sync commit's parent must describe the same main revision.
fetch_file "$main_sha" "$work/vouched.td" || die "$file is missing on main"
[ "$(tr -d '\000' <"$work/vouched.td" | wc -c)" = "$(wc -c <"$work/vouched.td")" ] || die "$file contains a NUL byte"
# pr-gate trims Unicode whitespace (strings.TrimSpace) that awk does not, and a
# CR would change how a rebuilt entry sorts: refuse any non-ASCII byte and any
# control byte but tab, so both readers see the same entries in the same order.
if LC_ALL=C grep -q "$(printf '[^\t -~]')" "$work/vouched.td"; then die "$file contains a non-ASCII byte or a control byte other than tab"; fi
awk 'function bad() { exit 3 }
{
	line = $0; gsub(/^[ \t\r\n]+|[ \t\r\n]+$/, "", line)
	if (line == "" || line ~ /^#/) next
	if (line ~ /^-/) line = substr(line, 2)
	i = index(line, " "); h = (i ? substr(line, 1, i - 1) : line)
	if (h ~ /[\t\r]/) bad()
	n = split(tolower(h), p, ":")
	if (n > 2) bad()
	if (n == 2) { plat = p[1]; user = p[2] } else { plat = "github"; user = p[1] }
	if (plat == "" || user == "" || substr(user, 1, 1) == "-") bad()
	if (plat == "github") print user
}' "$work/vouched.td" >"$work/listed.raw" || die "$file has a malformed entry"
sort -u "$work/listed.raw" >"$work/listed"

# 2. Pull requests carrying the label now (open and closed). Listed authors are
# dropped from the listing itself, before any per-PR read. One line per
# qualifying author pull request:
# lowercase-login, login, number, labeler, state, base, labeled-at epoch.
"$GH_BIN" api --paginate "repos/$GH_REPO/issues?state=all&labels=$label&per_page=100&sort=created&direction=asc" \
	--jq '.[] | select(.pull_request != null) | [.number, .user.login] | @tsv' >"$work/numbers"
: >"$work/found"
while IFS=$tab read -r number listed_login; do
	[ -n "$number" ] || continue
	is_number "$number" || die 'invalid pull request number'
	if grep -Fxq -- "$(lower "$listed_login")" "$work/listed"; then continue; fi
	"$GH_BIN" api "repos/$GH_REPO/pulls/$number" --jq \
		'[.state, .base.ref, (.head.repo.full_name // "-"), .user.login, (.user.id | tostring), .user.type] | @tsv' >"$work/pr"
	IFS=$tab read -r state base head_repo author author_id author_type <"$work/pr"
	# Only non-bot authors of fork PRs are persisted here. A fork author with write
	# access is persisted too: writers have no exemption. A deleted account (ghost,
	# or a permission read of 404) is never vouched.
	[ "$(lower "$head_repo")" != "$repo_lower" ] || continue
	[ "$author_type" != Bot ] || continue
	[ "$author" != ghost ] || continue
	is_login "$author" || continue
	is_number "$author_id" || continue
	perm=$(permission "$author" "$author_id")
	[ "$perm" != - ] || continue
	# The latest label event decides, as in pr-gate: an unlabel after the label,
	# or a labeler without write access, means the pull request is not vouched.
	# History is bounded as in pr-gate: 30 pages of 100, then the run stops.
	: >"$work/events"
	page=1
	while :; do
		"$GH_BIN" api "repos/$GH_REPO/issues/$number/events?per_page=100&page=$page" --jq \
			"(length | tostring), (.[] | select((.event == \"labeled\" or .event == \"unlabeled\") and .label.name == \"$label\") | [.event, (.actor.login // \"-\"), ((.actor.id // 0) | tostring), (.created_at | fromdateiso8601 | tostring)] | @tsv)" >"$work/page"
		count=$(head -n 1 "$work/page")
		printf '%s\n' "$count" | grep -Eq '^[0-9]+$' || die "invalid event page for #$number"
		tail -n +2 "$work/page" >>"$work/events"
		[ "$count" -ge 100 ] || break
		[ "$page" -lt 30 ] || die "vouch label history of #$number is too long to read"
		page=$((page + 1))
	done
	[ -s "$work/events" ] || continue
	IFS=$tab read -r event labeler labeler_id labeled_at <<EVENT
$(tail -n 1 "$work/events")
EVENT
	[ "$event" = labeled ] || continue
	[ "$labeler_id" != "$author_id" ] || continue
	[ "$labeler" != ghost ] || continue
	is_login "$labeler" || continue
	is_number "$labeler_id" || continue
	is_number "$labeled_at" || continue
	perm=$(permission "$labeler" "$labeler_id")
	can_write "$perm" || continue
	printf '%s\n' "$base" | grep -Eq '^[A-Za-z0-9._/-]+$' || continue
	printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\n' "$(lower "$author")" "$author" "$number" "$labeler" "$state" "$base" "$labeled_at" >>"$work/found"
done <"$work/numbers"
# A login that became listed between the two reads is dropped here too.
: >"$work/new"
while IFS=$tab read -r key rest; do
	grep -Fxq -- "$key" "$work/listed" || printf '%s\t%s\n' "$key" "$rest" >>"$work/new"
done <"$work/found"
LC_ALL=C sort -t "$tab" -k1,1 -k3,3n -o "$work/new" "$work/new"

# 3. Dispatch candidates: open pull requests of new authors labeled recently.
# The window is 15 minutes (two sync periods at most); older ones are left to the gates' schedules.
if [ "$mode" = plan ] && [ -n "${GITHUB_OUTPUT:-}" ]; then
	{
		printf 'admit<<VOUCH_SYNC_EOF\n'
		awk -F '\t' -v now="$now" -v window="$window" '$5 == "open" && (now - $7) <= window && ($6 == "main" || $6 == "dev") { print $3, $6 }' "$work/new"
		printf 'VOUCH_SYNC_EOF\n'
	} >>"$GITHUB_OUTPUT"
fi

# 4. Existing sync branches and open sync pull requests: "<branch>\t<sha>" and
# "<branch>\t<number>". The prefix match also returns the retired single branch;
# any other name under it is not this script's and is left alone.
"$GH_BIN" api --paginate "repos/$GH_REPO/git/matching-refs/heads/${prefix%/}" --jq \
	'.[] | [(.ref | ltrimstr("refs/heads/")), .object.sha] | @tsv' >"$work/refs.raw"
sync_ref "$work/refs.raw" >"$work/branches"
# A branch named exactly automation/vouch keeps Git from creating any author
# branch under it: change nothing (the retired branch and its pull request stay
# too) and leave it for an operator, instead of starting a sync that must fail.
if awk -F '\t' -v b="${prefix%/}" '$1 == b { f = 1 } END { exit !f }' "$work/refs.raw"; then
	note "::warning::vouch-sync: a branch named ${prefix%/} blocks every ${prefix}<login> branch; rename or delete it."
	if [ "$mode" = plan ] && [ -n "${GITHUB_OUTPUT:-}" ]; then printf 'changed=false\n' >>"$GITHUB_OUTPUT"; fi
	exit 0
fi
"$GH_BIN" api --paginate "repos/$GH_REPO/pulls?state=open&base=main&per_page=100" --jq \
	".[] | select(((.head.repo.full_name // \"\") | ascii_downcase) == \"$repo_lower\") | [.head.ref, .number] | @tsv" >"$work/open.raw"
sync_ref "$work/open.raw" >"$work/open"
while IFS=$tab read -r _ sha; do is_sha "$sha" || die 'invalid sync branch commit'; done <"$work/branches"
while IFS=$tab read -r _ number; do is_number "$number" || die 'invalid sync pull request number'; done <"$work/open"
cut -f1 "$work/new" | uniq >"$work/keys"
sed "s|^|$prefix|" "$work/keys" >"$work/wanted"
need=false identity='' base_tree=''

# 5. Branches and pull requests no qualifying author owns (merged onto main,
# label removed, or the retired single branch): closed and deleted.
cut -f1 "$work/branches" "$work/open" | sort -u >"$work/refs"
while read -r ref; do
	if grep -Fxq -- "$ref" "$work/wanted"; then continue; fi
	need=true
	[ "$mode" = sync ] || continue
	pr=$(lookup "$ref" "$work/open")
	if [ -n "$pr" ]; then
		if [ "$ref" = "$legacy" ]; then
			reason='vouch-sync now opens one pull request per vouched author, so it closes this combined one.'
		else
			reason='No eligible unlisted author remains for this branch (the entry is on main, or the vouched labels were removed), so vouch-sync closes this pull request.'
		fi
		write api -X POST "repos/$GH_REPO/issues/$pr/comments" -f "body=$reason" >/dev/null
		write api -X PATCH "repos/$GH_REPO/pulls/$pr" -f state=closed >/dev/null
		note "vouch-sync: closed #$pr ($ref)."
	fi
	if [ -n "$(lookup "$ref" "$work/branches")" ]; then
		write api -X DELETE "repos/$GH_REPO/git/refs/heads/$ref" >/dev/null
		note "vouch-sync: deleted $ref."
	fi
done <"$work/refs"

# 6. Per author: the branch adds github:<login> to a main revision's file, and
# the pull request names that author's labeled pull requests. Sync writes only
# what differs.
if [ -s "$work/new" ]; then
	awk '/^[ \t]*$/ { next } /^[ \t]*#/ { if (e) bad = 1; next } { e = 1 } END { exit bad }' "$work/vouched.td" ||
		die "$file has comments after its first entry; keep them in the header"
fi
while read -r key; do
	branch=$prefix$key
	# A ref nested under the author's branch name (not ours, so never listed or
	# touched) keeps Git from creating it: skip this author, keep the others.
	if awk -F '\t' -v b="$branch/" 'index($1, b) == 1 { f = 1 } END { exit !f }' "$work/refs.raw"; then
		note "::warning::vouch-sync: $branch cannot be created while a branch named $branch/... exists; rename or delete that branch."
		continue
	fi
	login=$(lookup "$key" "$work/new")
	with_author "$work/vouched.td" "$login" "$work/new.td"

	awk -F '\t' -v k="$key" '$1 "" == k "" { prs = prs (prs == "" ? "" : ", ") "#" $3; if (index(" " lab " ", " " $4 " ") == 0) lab = lab (lab == "" ? "" : ", ") $4; login = $2 }
	END { printf "- github:%s: %s (labeled by %s)\n", login, prs, lab }' "$work/new" >"$work/list"
	# Logins are at most 39 characters, well inside GitHub's 256-character title limit.
	title="chore(vouch): vouch $login"
	{
		# shellcheck disable=SC2016 # Backticks are Markdown.
		printf 'Adds a fork author a maintainer vouched for by labeling a pull request `%s` to `.github/VOUCHED.td`, so their later pull requests need no label.\n\n' "$label"
		cat "$work/list"
		# shellcheck disable=SC2016 # Backticks are Markdown.
		printf '\nMaintained by `scripts/ci/vouch-sync.sh`, one pull request per author: label changes update this pull request instead of opening another, and the branch is rebuilt from main when it conflicts. Review the entry, then merge. Closing this pull request does not reject the entry: remove the `%s` label from the source pull request, or add a `-github:<login>` denouncement on main.\n' "$label"
	} >"$work/body"

	# Compare by content, not by building objects: the branch is current when it
	# is one single-parent commit on a main revision (its parent is the merge base
	# with main) that changes only the trust list, to that revision's file plus
	# this author. The parent need not be main's head, so merging another author
	# rebuilds (and re-queues) this one only when GitHub reports a conflict.
	branch_head=$(lookup "$branch" "$work/branches")
	open_pr=$(lookup "$branch" "$work/open")
	branch_ok=false pr_ok=false parent=-
	if [ -n "$branch_head" ]; then
		# A branch with no common ancestor with main is a 404 saying so: not current,
		# rebuilt. Any other failure, another 404 included, stops the run before this
		# branch is rewritten (plan writes nothing; sync may already have cleaned up
		# or synced other branches, which the next run leaves as they are).
		if ! parent=$("$GH_BIN" api "repos/$GH_REPO/compare/$main_sha...$branch_head" --jq \
			"if .ahead_by == 1 and (.commits | length) == 1 and (.commits[0].parents | map(.sha)) == [.merge_base_commit.sha] and (.files | map(.filename)) == [\"$file\"] then .merge_base_commit.sha else \"-\" end" 2>"$work/err"); then
			grep -F 'No common ancestor' "$work/err" | grep -F '(HTTP 404)' >/dev/null || { cat "$work/err" >&2; die "could not compare $branch with main"; }
			parent=-
		fi
		if is_sha "$parent" && fetch_file "$branch_head" "$work/branch.td" && fetch_file "$parent" "$work/parent.td"; then
			with_author "$work/parent.td" "$login" "$work/expected.td"
			if cmp -s "$work/branch.td" "$work/expected.td"; then branch_ok=true; fi
		fi
		# Without a pull request no CI runs on the branch, so it may as well move to main.
		if [ -z "$open_pr" ] && [ "$parent" != "$main_sha" ]; then branch_ok=false; fi
	fi
	if [ -n "$open_pr" ]; then
		"$GH_BIN" api "repos/$GH_REPO/pulls/$open_pr" --jq '{title, body: (.body // ""), mergeable}' >"$work/cur.json"
		jq -r .title "$work/cur.json" >"$work/cur.title"
		jq -r .body "$work/cur.json" >"$work/cur.raw"
		tr -d '\r' <"$work/cur.raw" >"$work/cur.body"
		# Command substitution drops trailing newlines, which GitHub may trim.
		if [ "$title" = "$(cat "$work/cur.title")" ] && [ "$(cat "$work/body")" = "$(cat "$work/cur.body")" ]; then pr_ok=true; fi
		# null while GitHub computes it: decided on a later run. A branch already on
		# main's head cannot lose a conflict by a rebuild.
		if [ "$(jq -r .mergeable "$work/cur.json")" = false ] && [ "$parent" != "$main_sha" ]; then branch_ok=false; fi
	fi
	if [ "$branch_ok" = true ] && [ "$pr_ok" = true ]; then continue; fi
	need=true
	[ "$mode" = sync ] || continue

	# The commit, only when the branch is not already current (a new SHA would
	# restart CI on every run).
	if [ "$branch_ok" = true ]; then
		note "vouch-sync: $branch already holds this change."
	else
		if [ -z "$identity" ]; then
			printf '%s\n' "$APP_SLUG" | grep -Eq '^[a-z0-9-]+$' || die 'invalid app slug'
			app_id=$("$GH_BIN" api "users/$APP_SLUG%5Bbot%5D" --jq '.id | tostring')
			is_number "$app_id" || die 'invalid app user id'
			identity="${APP_SLUG}[bot] <${app_id}+${APP_SLUG}[bot]@users.noreply.github.com>"
			base_tree=$("$GH_BIN" api "repos/$GH_REPO/git/commits/$main_sha" --jq '.tree.sha')
			is_sha "$base_tree" || die 'invalid main tree'
		fi
		{
			printf 'chore(vouch): vouch %s\n\nVouched by a maintainer label on the author'"'"'s pull request:\n\n' "$login"
			cat "$work/list"
			printf '\nSigned-off-by: %s\n' "$identity"
		} >"$work/message"

		blob=$(jq -n --rawfile c "$work/new.td" '{content: $c, encoding: "utf-8"}' | write api -X POST "repos/$GH_REPO/git/blobs" --input - --jq '.sha')
		is_sha "$blob" || die 'invalid blob'
		tree=$(jq -n --arg base "$base_tree" --arg path "$file" --arg blob "$blob" \
			'{base_tree: $base, tree: [{path: $path, mode: "100644", type: "blob", sha: $blob}]}' |
			write api -X POST "repos/$GH_REPO/git/trees" --input - --jq '.sha')
		is_sha "$tree" || die 'invalid tree'
		# author and committer are omitted so GitHub signs the commit as the App.
		commit=$(jq -n --rawfile m "$work/message" --arg tree "$tree" --arg parent "$main_sha" \
			'{message: $m, tree: $tree, parents: [$parent]}' |
			write api -X POST "repos/$GH_REPO/git/commits" --input - --jq '[.sha, .author.name, .author.email, (.verification.verified | tostring)] | @tsv') ||
			die 'could not create the commit'
		IFS=$tab read -r commit c_name c_email c_verified <<COMMIT
$commit
COMMIT
		is_sha "$commit" || die 'invalid commit'
		# The DCO check wants Signed-off-by to equal the author exactly, and the
		# signature rule wants a verified commit: stop before either can fail on main.
		[ "$c_name <$c_email>" = "$identity" ] || die "commit author '$c_name <$c_email>' differs from the sign-off identity '$identity'"
		[ "$c_verified" = true ] || die 'GitHub did not sign the commit'
		if [ -n "$branch_head" ]; then
			# Force: the branch is machine-owned and always a main revision plus one commit.
			write api -X PATCH "repos/$GH_REPO/git/refs/heads/$branch" -f "sha=$commit" -F force=true >/dev/null
		else
			write api -X POST "repos/$GH_REPO/git/refs" -f "ref=refs/heads/$branch" -f "sha=$commit" >/dev/null
		fi
		note "vouch-sync: $branch now holds $commit."
	fi

	# The pull request: created once, updated only when it differs, never auto-merged.
	if [ -z "$open_pr" ]; then
		open_pr=$(jq -n --arg t "$title" --rawfile b "$work/body" --arg head "$branch" \
			'{title: $t, body: $b, head: $head, base: "main"}' |
			write api -X POST "repos/$GH_REPO/pulls" --input - --jq '.number')
		is_number "$open_pr" || die 'invalid new pull request number'
		note "vouch-sync: opened $server/$GH_REPO/pull/$open_pr for $login."
	elif [ "$pr_ok" = false ]; then
		jq -n --arg t "$title" --rawfile b "$work/body" '{title: $t, body: $b}' |
			write api -X PATCH "repos/$GH_REPO/pulls/$open_pr" --input - >/dev/null
		note "vouch-sync: updated $server/$GH_REPO/pull/$open_pr for $login."
	fi
done <"$work/keys"

if [ "$mode" = plan ]; then
	if [ -n "${GITHUB_OUTPUT:-}" ]; then printf 'changed=%s\n' "$need" >>"$GITHUB_OUTPUT"; fi
	note "vouch-sync: plan: changed=$need."
elif [ "$need" = false ]; then
	note 'vouch-sync: nothing to change.'
fi
