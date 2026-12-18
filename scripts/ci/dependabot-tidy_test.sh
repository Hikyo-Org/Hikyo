#!/bin/sh
# Drives dependabot-tidy.sh with real git and go against a local remote, a local
# module proxy and a stub gh that records every call with the token it used.
# Reads must use the workflow token and writes the App token.
set -eu

script="$(CDPATH='' cd -- "$(dirname "$0")" && pwd)/dependabot-tidy.sh"
work=$(mktemp -d "${TMPDIR:-/tmp}/hikyo-dependabot-tidy-fixture.XXXXXX")
trap 'chmod -R u+w "$work" 2>/dev/null; rm -rf "$work"' EXIT HUP INT TERM
fail() {
	printf 'dependabot-tidy_test: %s\n' "$*" >&2
	exit 1
}
commit() { git -C "$1" add -A && git -C "$1" -c user.name=t -c user.email=t@t commit -qm "$2" && git -C "$1" rev-parse HEAD; }
fixture_go() { (cd "$1" && env GOENV=off GOWORK=off GOFLAGS=-modcacherw GOTOOLCHAIN=local GOPROXY="file://$work/proxy" GOSUMDB=off GOPATH="$work/gopath" GOCACHE="$work/gocache" go mod tidy); }

# example.com/dep v1.0.0, served by a file proxy.
mkdir -p "$work/dep" "$work/proxy/example.com/dep/@v"
printf 'module example.com/dep\n\ngo 1.24\n' >"$work/dep/go.mod"
printf 'package dep\n' >"$work/dep/dep.go"
git init -q "$work/dep"
commit "$work/dep" dep >/dev/null
v=$work/proxy/example.com/dep/@v
printf 'v1.0.0\n' >"$v/list"
printf '{"Version":"v1.0.0","Time":"2026-01-01T00:00:00Z"}\n' >"$v/v1.0.0.info"
cp "$work/dep/go.mod" "$v/v1.0.0.mod"
git -C "$work/dep" archive --format=zip --prefix=example.com/dep@v1.0.0/ -o "$v/v1.0.0.zip" HEAD

# A root module that needs dep, and a desktop module built against the root one
# whose go.mod and go.sum lack what that implies, as Dependabot leaves them.
remote=$work/remote
mkdir -p "$remote/desktop"
git init -q "$remote"
git -C "$remote" config uploadpack.allowAnySHA1InWant true
printf 'module example.com/root\n\ngo 1.24\n' >"$remote/go.mod"
printf 'package root\n\nimport _ "example.com/dep"\n' >"$remote/root.go"
printf 'package main\n\nimport _ "example.com/root"\n\nfunc main() {}\n' >"$remote/desktop/main.go"
fixture_go "$remote"
printf 'module example.com/root/desktop\n\ngo 1.24\n\nreplace example.com/root => ../\n' >"$remote/desktop/go.mod"
untidy=$(commit "$remote" untidy)
fixture_go "$remote/desktop"
cp "$remote/desktop/go.mod" "$work/tidy.mod"
cp "$remote/desktop/go.sum" "$work/tidy.sum"
tidy=$(commit "$remote" tidy)
# A head whose go line needs a toolchain no proxy serves: tidy cannot run.
printf 'module example.com/root/desktop\n\ngo 1.99\n\nreplace example.com/root => ../\n' >"$remote/desktop/go.mod"
broken=$(commit "$remote" broken)

mkdir "$work/bin"
cat >"$work/bin/gh" <<'STUB'
#!/bin/sh
set -eu
[ "$1" = api ] || exit 9
shift
filter=. method=GET url= input=
while [ $# -gt 0 ]; do
	case $1 in
	--paginate) ;;
	--jq) filter=$2; shift ;;
	--input) input=$2; shift ;;
	-X) method=$2; shift ;;
	-f | -F) printf '%s\n' "$2" >>"$FX/fields"; shift ;;
	*) url=$1 ;;
	esac
	shift
done
body=
if [ "$input" = - ]; then body=$(cat); elif [ -n "$input" ]; then body=$(cat "$input"); fi
printf '%s|%s %s\n' "$GH_TOKEN" "$method" "$url" >>"$FX/calls"
reply() { printf '%s' "$1" | jq -r "$filter"; }
sha() { printf "$1%.0s" $(seq 40); }
want() { [ "$GH_TOKEN" = "$1" ] || { printf 'gh: %s %s with %s\n' "$method" "$url" "$GH_TOKEN" >&2; exit 1; }; }
case "$method $url" in
"GET repos/o/r/pulls?"*) want read; reply "$(cat "$FX/pulls.json")" ;;
"GET users/hikyo-bot%5Bbot%5D") want read; reply '{"id": 42}' ;;
"GET repos/o/r/pulls/"*)
	want read
	jq -n --arg s "${STUB_STATE:-open}" --arg r "$(jq -r --arg n "${url##*/}" '.[] | select(.number == ($n | tonumber)) | .head.ref' "$FX/pulls.json")" \
		'{state: $s, user: {login: "dependabot[bot]"}, head: {ref: $r}}' | jq -r "$filter"
	;;
"GET repos/o/r/git/ref/heads/"*)
	want read
	case ${STUB_HEAD:-planned} in
	planned) jq -r --arg r "${url#repos/o/r/git/ref/heads/}" '.[] | select(.head.ref == $r) | {object: {sha: .head.sha}}' "$FX/pulls.json" | jq -r "$filter" ;;
	gone) printf 'gh: Not Found (HTTP 404)\n' >&2; exit 1 ;;
	*) reply "{\"object\": {\"sha\": \"$(sha 5)\"}}" ;;
	esac
	;;
*" graphql")
	want app
	printf '%s' "$body" >"$FX/mutation"
	case ${STUB_COMMIT:-ok} in
	ok) reply "{\"data\": {\"createCommitOnBranch\": {\"commit\": {\"oid\": \"$(sha 4)\", \"author\": {\"name\": \"${STUB_AUTHOR:-hikyo-bot[bot]}\", \"email\": \"42+hikyo-bot[bot]@users.noreply.github.com\"}, \"signature\": {\"isValid\": ${STUB_VERIFIED:-true}}}}}}" ;;
	*) printf 'gh: Expected branch to point to "%s" but it did not. Pull and try again.\n' "$(sha 5)" >&2; exit 1 ;;
	esac
	;;
*) printf 'gh: unexpected %s %s\n' "$method" "$url" >&2; exit 1 ;;
esac
STUB
chmod +x "$work/bin/gh"

pr() { # number sha ref login head-repo
	jq -n --arg n "$1" --arg s "$2" --arg r "$3" --arg l "$4" --arg h "$5" \
		'{number: ($n | tonumber), head: {sha: $s, ref: $r, repo: {full_name: $h}}, base: {repo: {full_name: "o/r"}}, user: {login: $l}}'
}
fx=$work/fx
reset() {
	rm -rf "$fx"
	mkdir -p "$fx/tidy"
	{
		pr 1 "$untidy" dependabot/go_modules/dev/a 'dependabot[bot]' o/r
		pr 2 "$tidy" dependabot/go_modules/dev/b 'dependabot[bot]' o/r
		pr 3 "$untidy" feature 'someone' o/r
		pr 4 "$untidy" dependabot/npm_and_yarn/web/c 'dependabot[bot]' o/r
		pr 5 "$untidy" dependabot/go_modules/dev/d 'dependabot[bot]' fork/r
		if [ "${1:-}" = broken ]; then pr 6 "$broken" dependabot/go_modules/dev/e 'dependabot[bot]' o/r; fi
	} | jq -s 'sort_by(-.number)' >"$fx/pulls.json"
}
run() {
	FX=$fx PATH="$work/bin:$PATH" GH_REPO=o/r GH_TOKEN=read APP_TOKEN=app APP_SLUG=hikyo-bot \
		TIDY_REMOTE="file://$remote" TIDY_GOPROXY="file://$work/proxy" TIDY_GOSUMDB=off \
		TIDY_DIR="$fx/tidy" GITHUB_OUTPUT="$fx/output" PRS="${PRS:-}" sh "$script" "$@" >"$fx/log" 2>&1
}
apply_pr1() { PRS="1 $untidy dependabot/go_modules/dev/a" run apply; }

# plan stores both tidied files for the one same-repository Dependabot Go pull
# request that is not tidy, and writes nothing to GitHub.
reset
run plan || fail "plan failed: $(cat "$fx/log")"
[ "$(cat "$fx/output")" = "$(printf 'prs<<PRS\n1 %s dependabot/go_modules/dev/a\nPRS' "$untidy")" ] || fail "plan output: $(cat "$fx/output")"
cmp -s "$fx/tidy/1/desktop/go.mod" "$work/tidy.mod" || fail 'plan stored the wrong go.mod'
cmp -s "$fx/tidy/1/desktop/go.sum" "$work/tidy.sum" || fail 'plan stored the wrong go.sum'
[ "$(find "$fx/tidy" -type f | wc -l | tr -d ' ')" = 2 ] || fail "plan stored: $(find "$fx/tidy" -type f)"
! grep -v '^read|' "$fx/calls" >/dev/null || fail "plan wrote: $(cat "$fx/calls")"

# A head tidy cannot handle fails the run, after the others are planned.
reset broken
! run plan || fail 'broken head passed'
grep -F '#6 failed' "$fx/log" >/dev/null || fail "broken: $(cat "$fx/log")"
grep -F "1 $untidy" "$fx/output" >/dev/null || fail "broken head blocked #1: $(cat "$fx/output")"

# apply commits plan's files as the App, signed off by its bot identity, only
# while the branch still points at the planned head.
reset
run plan
apply_pr1 || fail "apply failed: $(cat "$fx/log")"
input() { jq -r ".variables.input | $1" "$fx/mutation"; }
[ "$(input .expectedHeadOid)" = "$untidy" ] || fail "expected head: $(cat "$fx/mutation")"
[ "$(input .branch.branchName)" = dependabot/go_modules/dev/a ] || fail "branch: $(cat "$fx/mutation")"
[ "$(input '.fileChanges.additions | map(.path) | join(",")')" = desktop/go.mod,desktop/go.sum ] || fail "paths: $(cat "$fx/mutation")"
[ "$(input '.fileChanges.additions[0].contents | @base64d')" = "$(cat "$work/tidy.mod")" ] || fail 'go.mod contents'
[ "$(input '.fileChanges.additions[1].contents | @base64d')" = "$(cat "$work/tidy.sum")" ] || fail 'go.sum contents'
input .message.body | grep -Fx 'Signed-off-by: hikyo-bot[bot] <42+hikyo-bot[bot]@users.noreply.github.com>' >/dev/null || fail "message: $(cat "$fx/mutation")"

# A pull request closed, or a branch moved or rewound, since plan is skipped
# before anything is written.
for case in 'STUB_STATE=closed:no longer an open' 'STUB_HEAD=rewound:moved since plan' 'STUB_HEAD=gone:lost its branch'; do
	setting=${case%%:*}
	reset
	run plan
	export "${setting?}"
	apply_pr1 || fail "$setting failed: $(cat "$fx/log")"
	unset "${setting%%=*}"
	grep -F "${case#*:}" "$fx/log" >/dev/null || fail "$setting: $(cat "$fx/log")"
	! grep -v '^read|' "$fx/calls" >/dev/null || fail "$setting wrote: $(cat "$fx/calls")"
done

# A failing pull request fails the run after the others are committed, and apply
# never runs go. Plan stored nothing for #6, whose head tidy cannot handle.
reset broken
run plan || :
mkdir "$work/nogo"
printf '#!/bin/sh\nexit 99\n' >"$work/nogo/go"
chmod +x "$work/nogo/go"
! PATH="$work/nogo:$PATH" PRS="$(printf '6 %s dependabot/go_modules/dev/e\n1 %s dependabot/go_modules/dev/a' "$broken" "$untidy")" run apply || fail 'failed #6 passed'
grep -F '#6 failed' "$fx/log" >/dev/null || fail "#6: $(cat "$fx/log")"
[ "$(input .branch.branchName)" = dependabot/go_modules/dev/a ] || fail "#6 blocked #1: $(cat "$fx/calls")"

# A branch that moves between those reads and the commit, an unexpected author
# and an unsigned commit fail the run.
for case in 'STUB_COMMIT=moved:could not commit' 'STUB_AUTHOR=someone:differs from' 'STUB_VERIFIED=false:did not sign'; do
	setting=${case%%:*}
	reset
	run plan
	export "${setting?}"
	! apply_pr1 || fail "$setting passed"
	unset "${setting%%=*}"
	grep -F "${case#*:}" "$fx/log" >/dev/null || fail "$setting: $(cat "$fx/log")"
done

# Malformed plan lines are refused.
reset
for line in "1 $untidy feature" "1 $untidy dependabot/go_modules/../main"; do
	! PRS=$line run apply || fail "accepted '$line'"
	grep -F 'invalid pull request' "$fx/log" >/dev/null || fail "malformed: $(cat "$fx/log")"
done

printf 'dependabot-tidy fixture: ok\n'
