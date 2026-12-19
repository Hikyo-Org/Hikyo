#!/bin/sh
set -eu

repo_root=$(CDPATH='' cd -- "$(dirname "$0")/../.." && pwd)
script="$repo_root/scripts/release/nightly-changelog.sh"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT HUP INT TERM
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null
export GIT_AUTHOR_NAME=Fixture GIT_AUTHOR_EMAIL=fixture@example.test
export GIT_COMMITTER_NAME=Fixture GIT_COMMITTER_EMAIL=fixture@example.test
export GITHUB_REPOSITORY=example/hikyo GITHUB_SERVER_URL=https://github.com

commit() {
	git -c commit.gpgsign=false commit -q --allow-empty "$@"
}

fail() {
	printf 'nightly changelog: %s\n' "$1" >&2
	exit 1
}

number=0
# pr TITLE [HEAD] merges a pull request from head branch HEAD into the current branch
# and records it as gh pr list prints it.
pr() {
	number=$((number + 1))
	into=$(git branch --show-current)
	git checkout -q -b "pr-$number"
	commit -m "work for $1"
	git checkout -q "$into"
	git -c commit.gpgsign=false merge -q --no-ff -m "Merge pull request #$number" "pr-$number"
	record "$number" "$1" "${2:-pr-$number}" "$into" "$(git rev-parse HEAD)"
}

# record NUMBER TITLE HEAD BASE MERGE_COMMIT
record() {
	jq -n --argjson number "$1" --arg title "$2" --arg head "$3" --arg base "$4" --arg oid "$5" \
		'{number: $number, title: $title, headRefName: $head, baseRefName: $base, mergeCommit: {oid: $oid}}' >>"$tmp/pulls.jsonl"
}

# notes PREVIOUS CURRENT runs the changelog over every recorded pull request.
notes() {
	jq -s . "$tmp/pulls.jsonl" | "$script" "$@"
}

bullets() {
	sed -E 's/ \(#[0-9]+\)$//' | grep -E '^(Suggested SemVer|### |- )'
}

mkdir "$tmp/bin"
: >"$tmp/pulls.jsonl"
git init -q -b main "$tmp/repo"
cd "$tmp/repo"
commit -m 'root'
pr 'old change'
previous=$(git rev-parse HEAD)
pr 'feat: new nightly feature'
current=$(git rev-parse HEAD)
pr 'later change'

out=$(notes "$previous" "$current")
printf '%s\n' "$out" | grep -F -- '- new nightly feature (#2)' >/dev/null || fail 'the pull request is missing'
printf '%s\n' "$out" | grep -F 'Merged pull requests: 1. Commits: 1.' >/dev/null || fail 'wrong counts'
printf '%s\n' "$out" | grep -F "https://github.com/example/hikyo/compare/$previous...$current" >/dev/null
if printf '%s\n' "$out" | grep -E 'old change|later change' >/dev/null; then
	fail 'pull requests outside the release range are listed'
fi
notes '' "$current" | grep -F 'old change' >/dev/null || fail 'the first nightly misses history'
empty=$(notes "$current" "$current")
printf '%s\n' "$empty" | grep -F 'No merged pull requests.' >/dev/null
if printf '%s\n' "$empty" | grep -E 'SemVer|^- ' >/dev/null; then
	fail 'an empty range still reports changes'
fi
if notes missing "$current" >/dev/null 2>&1; then
	fail 'a missing predecessor is accepted'
fi
if notes "$previous" missing >/dev/null 2>&1; then
	fail 'a missing current commit is accepted'
fi
for input in '' '{}' '[] []' '[{"number": 1}]' '[{"number": 1, "title": "a", "headRefName": "b", "mergeCommit": {"oid": "c"}}]' '[{"number": 1, "title": "a", "headRefName": "b", "baseRefName": "main", "mergeCommit": null}]' 'not json'; do
	if printf '%s\n' "$input" | "$script" "$previous" "$current" >/dev/null 2>&1; then
		fail "malformed pull requests are accepted: $input"
	fi
done

# Oldest pull request first, deliberately out of section order.
base=$(git rev-parse HEAD)
pr 'not a conventional subject'
pr 'wibble: an unknown type stays whole'
pr 'wibble!: an unknown type can still break'
pr 'build-v2!: a hyphenated type can still break'
pr 'fix(api):'
pr 'feat(*): an odd scope stays plain'
pr 'FEAT(Web): an uppercase type still counts'
pr 'other: cannot claim the unclassified section'
pr 'breaking: cannot claim the major section'
pr 'style: format the sources'
pr 'chore(deps): bump a dependency'
pr 'build: pin the toolchain'
pr 'ci: tune the runners'
pr 'docs: describe the groups'
pr 'test(web): cover the page'
pr 'refactor: split the module'
pr 'Revert "feat: old idea"'
pr 'perf(api): cache the lookup'
pr 'fix(cli): keep the flag'
pr 'feat(web): add the page'
pr 'feat(api)!: drop the old route'
last=$(git rev-parse HEAD)
actual=$(notes "$base" "$last" | bullets)
expected=$(cat <<'NOTES'
Suggested SemVer bump from pull request titles: **major**. The nightly version itself stays on the latest stable base.
### Breaking changes (major)
- **api:** drop the old route
- build-v2!: a hyphenated type can still break
- wibble!: an unknown type can still break
### Features (minor)
- **web:** add the page
- **Web:** an uppercase type still counts
- *: an odd scope stays plain
### Fixes (patch)
- **cli:** keep the flag
- fix(api):
### Performance (patch)
- **api:** cache the lookup
### Reverts (patch)
- Revert "feat: old idea"
### Refactoring (no bump)
- split the module
### Tests (no bump)
- **web:** cover the page
### Documentation (no bump)
- describe the groups
### CI (no bump)
- tune the runners
### Build (no bump)
- pin the toolchain
### Chores (no bump)
- **deps:** bump a dependency
### Style (no bump)
- format the sources
### Other (unclassified)
- breaking: cannot claim the major section
- other: cannot claim the unclassified section
- wibble: an unknown type stays whole
- not a conventional subject
NOTES
)
[ "$actual" = "$expected" ] || fail "unexpected grouping:
$actual"

# Blank lines around headings are what make the sections render as Markdown.
before=$(git rev-parse HEAD)
pr 'fix: the second section'
pr 'feat: the first section'
actual=$(notes "$before" HEAD | sed '1,/^\[Full comparison\]/d')
expected=$(cat <<NOTES

Merged pull requests: 2. Commits: 2.

Suggested SemVer bump from pull request titles: **minor**. The nightly version itself stays on the latest stable base.

### Features (minor)

- the first section (#$number)

### Fixes (patch)

- the second section (#$((number - 1)))
NOTES
)
[ "$actual" = "$expected" ] || fail "unexpected layout:
$actual"

# Promotions to main and back-merges into dev carry no entry of their own; a commit
# that is no pull request's merge commit is not listed; stacked and carried pull
# requests are, and so are a hotfix to main and a dev feature that only name a back-merge.
before=$(git rev-parse HEAD)
git checkout -q -b dev
pr 'chore(release): back-merge main into dev' backmerge/auto-1
pr 'chore: backmerge main into dev' main
pr 'Backmerge main to dev' chore/backmerge-main-to-dev-serial-core
pr 'feat: a dev change'
pr 'feat: a back-merge helper' feat/backmerge-main-to-dev-helper
git checkout -q main
git -c commit.gpgsign=false merge -q --no-ff -m 'Promote dev' dev
number=$((number + 1))
record "$number" 'chore(release): promote dev abc to main for the nightly' release/nightly-x main "$(git rev-parse HEAD)"
pr 'fix(release): retry a back-merge' hotfix/backmerge-retry
commit -m 'feat: a direct commit'
git checkout -q -b umbrella
pr 'feat: a stacked change'
git checkout -q main
git -c commit.gpgsign=false merge -q --no-ff -m 'Merge the umbrella' umbrella
number=$((number + 1))
record "$number" 'feat: the umbrella' umbrella main "$(git rev-parse HEAD)"
record 900 'fix: carried by the umbrella' carried main "$(git rev-parse HEAD)"
out=$(notes "$before" HEAD)
actual=$(printf '%s\n' "$out" | grep -E '^(Merged|- )')
expected=$(cat <<NOTES
Merged pull requests: 6. Commits: 8.
- the umbrella (#$number)
- a stacked change (#$((number - 1)))
- a back-merge helper (#$((number - 4)))
- a dev change (#$((number - 5)))
- carried by the umbrella (#900)
- **release:** retry a back-merge (#$((number - 2)))
NOTES
)
[ "$actual" = "$expected" ] || fail "unexpected plumbing handling:
$out"

for case in 'feat: a|minor' 'fix: a|patch' 'perf: a|patch' 'Revert "x"|patch' 'revert: a|patch' 'docs: a|none' 'plain|unknown'; do
	before=$(git rev-parse HEAD)
	pr "${case%|*}"
	notes "$before" HEAD | grep -F "from pull request titles: **${case##*|}**" >/dev/null || fail "wrong bump for: ${case%|*}"
done

# An unclassified title is unknown only when nothing typed outranks it.
for case in 'docs: a|unknown' 'fix: a|patch' 'feat: a|minor'; do
	before=$(git rev-parse HEAD)
	pr 'plain'
	pr "${case%|*}"
	notes "$before" HEAD | grep -F "from pull request titles: **${case##*|}**" >/dev/null || fail "wrong precedence for: ${case%|*}"
done

# A failed step must fail the workflow step, not publish truncated notes.
jq -s . "$tmp/pulls.jsonl" >"$tmp/pulls.json"
for tool in awk jq; do
	printf '#!/bin/sh\nexit 1\n' >"$tmp/bin/$tool"
	chmod +x "$tmp/bin/$tool"
	if PATH="$tmp/bin:$PATH" "$script" "$base" "$last" <"$tmp/pulls.json" >/dev/null 2>&1; then
		fail "a failed $tool still succeeds"
	fi
	rm "$tmp/bin/$tool"
done
real_git=$(command -v git)
for pattern in 'rev-parse*' '"rev-list --count"*' '"rev-list "[0-9a-f]*'; do
	printf '#!/bin/sh\ncase "$*" in %s) exit 1 ;; esac\nexec "%s" "$@"\n' "$pattern" "$real_git" >"$tmp/bin/git"
	chmod +x "$tmp/bin/git"
	if PATH="$tmp/bin:$PATH" "$script" "$base" "$last" <"$tmp/pulls.json" >/dev/null 2>&1; then
		fail "a failed git $pattern still succeeds"
	fi
done
printf 'nightly changelog: exact range, first release, empty range, invalid refs and input, grouping, layout, plumbing, bumps and failures passed\n'
