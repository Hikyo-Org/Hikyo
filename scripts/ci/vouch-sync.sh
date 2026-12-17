#!/bin/sh
# Keeps ONE pull request to main that adds maintainer-vouched fork authors to
# .github/VOUCHED.td, and (dispatch mode) nudges the PR gates so a labeled PR is
# admitted promptly. A maintainer vouches for an author by adding the `vouched`
# label to one of that author's pull requests; pr-gate honours the label itself
# (scripts/ci/pr-gate currentVouch), so this script only makes the grant durable.
#
# Authority: pr-gate decides admission (scripts/ci/pr-gate main.go: currentVouch,
# labelVouched, trustdownVouched). This script mirrors their rules (labeler must
# have admin or write now and own the latest `vouched` label event; Trustdown
# parsing is as strict; event history is bounded the same way) but is advisory:
# it only proposes a file change, and a human reviews and merges it.
#
# One sync pull request, by construction: every run rebuilds the SAME branch
# (automation/vouched) as main's head plus one commit holding every qualifying
# author, and a branch has at most one open pull request to main. The workflow's
# concurrency group serialises runs. Two labeled pull requests, from one author
# or from several, therefore land in one file change on one pull request, never
# in competing branches. vouch-sync_test.sh holds this.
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
branch=automation/vouched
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
owner=${GH_REPO%%/*}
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
	# Only fork PRs and non-bot authors are persisted here. A fork author with write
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

# 4. The existing sync pull request, if any.
repo_head="$owner:$branch"
"$GH_BIN" api "repos/$GH_REPO/pulls?state=open&base=main&head=$repo_head&per_page=100" --jq \
	".[] | select(.head.ref == \"$branch\" and ((.head.repo.full_name // \"\") | ascii_downcase) == \"$repo_lower\") | .number" >"$work/open"
open_pr=$(head -n 1 "$work/open")
if [ -n "$open_pr" ]; then is_number "$open_pr" || die 'invalid sync pull request number'; fi
branch_head=$(branch_sha "$branch")

# 5. What the branch and pull request should hold. With no new authors that is
# nothing; otherwise main's header and entries plus github:<login> lines, sorted
# case-insensitively as the file header asks.
need=false branch_ok=false pr_ok=false
if [ ! -s "$work/new" ]; then
	if [ -n "$open_pr" ] || [ -n "$branch_head" ]; then need=true; fi
else
	awk '/^[ \t]*($|#)/ && !e { print; next } { e = 1 }' "$work/vouched.td" >"$work/header"
	awk '/^[ \t]*$/ { next } /^[ \t]*#/ { if (e) bad = 1; next } { e = 1 } END { exit bad }' "$work/vouched.td" ||
		die "$file has comments after its first entry; keep them in the header"
	{
		awk '/^[ \t]*($|#)/ && !e { next } { e = 1; print }' "$work/vouched.td" | grep -v '^[ \t]*$' || true
		cut -f2 "$work/new" | sort -u | sed 's/^/github:/'
	} | awk '{ h = tolower($1); sub(/^-/, "", h); sub(/^github:/, "", h); print h "\t" $0 }' |
		LC_ALL=C sort -t "$tab" -k1,1 -s | cut -f2- >"$work/entries"
	cat "$work/header" "$work/entries" >"$work/new.td"

	# Per-author summary for the commit message and the pull request body.
	logins=$(awk -F '\t' '!seen[$2]++ { print $2 }' "$work/new" | paste -s -d, - | sed 's/,/, /g')
	awk -F '\t' '{ k = $2; if (!(k in prs)) order[++n] = k; prs[k] = prs[k] (prs[k] == "" ? "" : ", ") "#" $3; if (index(" " lab[k] " ", " " $4 " ") == 0) lab[k] = lab[k] (lab[k] == "" ? "" : ", ") $4 }
	END { for (i = 1; i <= n; i++) printf "- github:%s: %s (labeled by %s)\n", order[i], prs[order[i]], lab[order[i]] }' "$work/new" >"$work/list"
	# PR titles are capped at 256 characters, so long author lists stay in the body.
	title="chore(vouch): vouch $logins"
	[ "${#title}" -le 120 ] || title="chore(vouch): vouch $(awk -F '\t' '!seen[$2]++' "$work/new" | wc -l | tr -d ' ') fork authors"
	{
		# shellcheck disable=SC2016 # Backticks are Markdown.
		printf 'Adds fork authors a maintainer vouched for by labeling a pull request `%s` to `.github/VOUCHED.td`, so their later pull requests need no label.\n\n' "$label"
		cat "$work/list"
		# shellcheck disable=SC2016 # Backticks are Markdown.
		printf '\nMaintained by `scripts/ci/vouch-sync.sh`: this one branch is rebuilt from main on every run, so label changes update this pull request instead of opening another. Review the entries, then merge. Closing this pull request does not reject an entry: remove the `%s` label from the source pull request, or add a `-github:<login>` denouncement on main.\n' "$label"
	} >"$work/body"

	# Compare by content, not by building objects: the branch is current when it
	# has a single parent and its file equals the new one. Its parent need not be
	# main's head, so a main merge that leaves VOUCHED.td alone causes no rebuild.
	if [ -n "$branch_head" ]; then
		is_sha "$branch_head" || die "invalid $branch commit"
		parents=$("$GH_BIN" api "repos/$GH_REPO/git/commits/$branch_head" --jq '.parents | map(.sha) | join(",")')
		: >"$work/branch.td"
		fetch_file "$branch" "$work/branch.td" || true
		if is_sha "$parents" && cmp -s "$work/branch.td" "$work/new.td"; then branch_ok=true; fi
	fi
	if [ -n "$open_pr" ]; then
		"$GH_BIN" api "repos/$GH_REPO/pulls/$open_pr" --jq '.title' >"$work/cur.title"
		"$GH_BIN" api "repos/$GH_REPO/pulls/$open_pr" --jq '.body // ""' | tr -d '\r' >"$work/cur.body"
		# Command substitution drops trailing newlines, which GitHub may trim.
		if [ "$title" = "$(cat "$work/cur.title")" ] && [ "$(cat "$work/body")" = "$(cat "$work/cur.body")" ]; then pr_ok=true; fi
	fi
	if [ "$branch_ok" = false ] || [ "$pr_ok" = false ]; then need=true; fi
fi

if [ "$mode" = plan ]; then
	if [ -n "${GITHUB_OUTPUT:-}" ]; then printf 'changed=%s\n' "$need" >>"$GITHUB_OUTPUT"; fi
	note "vouch-sync: plan: changed=$need."
	exit 0
fi
if [ "$need" = false ]; then
	note 'vouch-sync: nothing to change.'
	exit 0
fi

if [ ! -s "$work/new" ]; then
	if [ -n "$open_pr" ]; then
		write api -X POST "repos/$GH_REPO/issues/$open_pr/comments" \
			-f 'body=No eligible unlisted author remains (the entries are on main, or their vouched labels were removed), so vouch-sync closes this pull request.' >/dev/null
		write api -X PATCH "repos/$GH_REPO/pulls/$open_pr" -f state=closed >/dev/null
		note "vouch-sync: closed #$open_pr, because no eligible unlisted author remains."
	fi
	if [ -n "$branch_head" ]; then
		write api -X DELETE "repos/$GH_REPO/git/refs/heads/$branch" >/dev/null
		note "vouch-sync: deleted $branch."
	fi
	note 'vouch-sync: no new vouched authors.'
	exit 0
fi

# 6. The commit, only when the branch is not already current (a new SHA would
# restart CI on every run).
if [ "$branch_ok" = true ]; then
	note "vouch-sync: $branch already holds this change."
else
	printf '%s\n' "$APP_SLUG" | grep -Eq '^[a-z0-9-]+$' || die 'invalid app slug'
	app_id=$("$GH_BIN" api "users/$APP_SLUG%5Bbot%5D" --jq '.id | tostring')
	is_number "$app_id" || die 'invalid app user id'
	identity="${APP_SLUG}[bot] <${app_id}+${APP_SLUG}[bot]@users.noreply.github.com>"
	{
		printf 'chore(vouch): vouch %s\n\nVouched by a maintainer label on the author'"'"'s pull request:\n\n' "$logins"
		cat "$work/list"
		printf '\nSigned-off-by: %s\n' "$identity"
	} >"$work/message"

	base_tree=$("$GH_BIN" api "repos/$GH_REPO/git/commits/$main_sha" --jq '.tree.sha')
	is_sha "$base_tree" || die 'invalid main tree'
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
		# Force: the branch is machine-owned and always main plus one commit.
		write api -X PATCH "repos/$GH_REPO/git/refs/heads/$branch" -f "sha=$commit" -F force=true >/dev/null
	else
		write api -X POST "repos/$GH_REPO/git/refs" -f "ref=refs/heads/$branch" -f "sha=$commit" >/dev/null
	fi
	note "vouch-sync: $branch now holds $commit."
fi

# 7. The pull request: created once, updated only when it differs, never auto-merged.
if [ -z "$open_pr" ]; then
	open_pr=$(jq -n --arg t "$title" --rawfile b "$work/body" --arg head "$branch" \
		'{title: $t, body: $b, head: $head, base: "main"}' |
		write api -X POST "repos/$GH_REPO/pulls" --input - --jq '.number')
	is_number "$open_pr" || die 'invalid new pull request number'
	note "vouch-sync: opened $server/$GH_REPO/pull/$open_pr for $logins."
elif [ "$pr_ok" = false ]; then
	jq -n --arg t "$title" --rawfile b "$work/body" '{title: $t, body: $b}' |
		write api -X PATCH "repos/$GH_REPO/pulls/$open_pr" --input - >/dev/null
	note "vouch-sync: updated $server/$GH_REPO/pull/$open_pr for $logins."
fi
