#!/bin/sh
set -eu

# Reads the repository's merged pull requests on stdin, as printed by
# gh pr list --state merged --json number,title,headRefName,baseRefName,mergeCommit
# and lists those whose merge commit is in PREVIOUS_COMMIT..CURRENT_COMMIT.
[ "$#" -eq 2 ] || {
	printf 'usage: merged pull requests JSON | %s PREVIOUS_COMMIT CURRENT_COMMIT\n' "$0" >&2
	exit 2
}

previous=$1
current=$(git rev-parse --verify --end-of-options "$2^{commit}")
if [ -n "$previous" ]; then
	previous=$(git rev-parse --verify --end-of-options "$previous^{commit}")
	range="$previous..$current"
else
	range=$current
fi

# Promotions to main and back-merges into dev only carry pull requests that are
# listed on their own. Back-merges use backmerge/ branches (nightly-backmerge.sh)
# or head main; the two named branches are the back-merges from before that rule. A hotfix to main that merely names a back-merge is listed.
pulls=$(jq -rs '
  if length != 1 or (.[0] | type) != "array" or any(.[0][];
    (.number | type) != "number" or (.title | type) != "string" or
    (.headRefName | type) != "string" or (.baseRefName | type) != "string" or
    (.mergeCommit.oid | type) != "string")
  then error("expected one array of merged pull requests with number, title, headRefName, baseRefName and mergeCommit.oid")
  else
    .[0][] | select(
      (.baseRefName == "dev" and (.headRefName | startswith("backmerge/") or IN("main", "chore/backmerge-main-to-dev-serial-core", "dunky13/backmerge-main-to-dev"))) or
      (.title | startswith("chore(release): promote dev ")) | not
    ) | "\(.mergeCommit.oid) #\(.number) \(.title | gsub("[\r\n]"; " "))"
  end')
commits=$(git rev-list --count --no-merges "$range" --)
revisions=$(git rev-list "$range" --)
# The pull requests come first, then "--", then the range newest first.
changes=$(printf '%s\n--\n%s\n' "$pulls" "$revisions" | awk '
!listed && $0 == "--" { listed = 1; next }
!listed { if ($0 != "") pull[$1] = pull[$1] substr($0, length($1) + 2) "\n"; next }
$1 in pull { printf "%s", pull[$1] }')

if [ -n "$previous" ]; then
	printf '\n## Changes since the previous nightly\n\n'
	if [ -n "${GITHUB_REPOSITORY:-}" ]; then
		printf '[Full comparison](%s/%s/compare/%s...%s)\n\n' \
			"${GITHUB_SERVER_URL:-https://github.com}" "$GITHUB_REPOSITORY" "$previous" "$current"
	fi
else
	printf '\n## Changes in the first nightly\n\n'
	printf 'No previous published nightly exists; listing reachable history.\n\n'
fi
count=$(printf '%s' "$changes" | awk 'END { print NR }')
printf 'Merged pull requests: %s. Commits: %s.\n' "$count" "$commits"
if [ -z "$changes" ]; then
	printf '\nNo merged pull requests.\n'
	exit 0
fi

printf '%s\n' "$changes" | awk '
BEGIN {
	# "!" and "?" cannot be commit types, so a "breaking:" or "other:" title cannot claim them.
	sections = split("! feat fix perf revert refactor test docs ci build chore style ?", order, " ")
	title["!"] = "Breaking changes (major)"
	title["feat"] = "Features (minor)"
	title["fix"] = "Fixes (patch)"
	title["perf"] = "Performance (patch)"
	title["revert"] = "Reverts (patch)"
	title["refactor"] = "Refactoring (no bump)"
	title["test"] = "Tests (no bump)"
	title["docs"] = "Documentation (no bump)"
	title["ci"] = "CI (no bump)"
	title["build"] = "Build (no bump)"
	title["chore"] = "Chores (no bump)"
	title["style"] = "Style (no bump)"
	title["?"] = "Other (unclassified)"
}
{
	number = $1
	text = substr($0, length(number) + 2)
	type = "?"
	scope = ""
	bang = 0
	if (match(text, /^[A-Za-z][A-Za-z0-9_-]*(\([^)]*\))?!?: */)) {
		prefix = substr(text, 1, RLENGTH)
		candidate = prefix
		sub(/[(!:].*/, "", candidate)
		candidate = tolower(candidate)
		bang = prefix ~ /!: *$/
		if (candidate in title) {
			type = candidate
			# A title with nothing after its prefix keeps the prefix, so its bullet is not blank.
			if (length(text) > RLENGTH) {
				text = substr(text, RLENGTH + 1)
				if (match(prefix, /\([^)]*\)/)) scope = substr(prefix, RSTART + 1, RLENGTH - 2)
			}
		}
	} else if (text ~ /^Revert /) {
		type = "revert"
	}
	if (bang) type = "!"
	# A scope such as "*" would break the bold markup.
	if (scope != "") text = (scope ~ /^[A-Za-z0-9_#.\/-]+$/ ? "**" scope ":** " : scope ": ") text
	items[type] = items[type] "- " text " (" number ")\n"
}
END {
	if ("!" in items) bump = "major"
	else if ("feat" in items) bump = "minor"
	else if ("fix" in items || "perf" in items || "revert" in items) bump = "patch"
	else if ("?" in items) bump = "unknown"
	else bump = "none"
	printf "\nSuggested SemVer bump from pull request titles: **%s**. The nightly version itself stays on the latest stable base.\n", bump
	for (i = 1; i <= sections; i++) {
		if (order[i] in items) printf "\n### %s\n\n%s", title[order[i]], items[order[i]]
	}
}'
