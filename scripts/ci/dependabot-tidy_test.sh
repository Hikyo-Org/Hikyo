#!/bin/sh
# Drives dependabot-tidy.sh with real git and go against a local remote and a
# stub gh that records every call with the token it used. Reads must use the
# workflow token and writes the App token.
set -eu

script="$(CDPATH='' cd -- "$(dirname "$0")" && pwd)/dependabot-tidy.sh"
work=$(mktemp -d "${TMPDIR:-/tmp}/hikyo-dependabot-tidy-fixture.XXXXXX")
trap 'rm -rf "$work"' EXIT HUP INT TERM
fail() {
	printf 'dependabot-tidy_test: %s\n' "$*" >&2
	exit 1
}

# A root module and a desktop module built against it, as in the repository.
remote=$work/remote
git init -q "$remote"
git -C "$remote" config uploadpack.allowAnySHA1InWant true
mkdir "$remote/desktop"
printf 'module example.com/root\n\ngo 1.24\n' >"$remote/go.mod"
printf 'package root\n' >"$remote/root.go"
printf 'package main\n\nimport _ "example.com/root"\n\nfunc main() {}\n' >"$remote/desktop/main.go"
printf 'module example.com/root/desktop\n\ngo 1.24\n\nreplace example.com/root => ../\n' >"$remote/desktop/go.mod"
git -C "$remote" add -A
git -C "$remote" -c user.name=t -c user.email=t@t commit -qm untidy
untidy=$(git -C "$remote" rev-parse HEAD)
(cd "$remote/desktop" && GOFLAGS=-mod=mod GOPROXY=off go mod tidy)
cp "$remote/desktop/go.mod" "$work/tidy.mod"
git -C "$remote" add -A
git -C "$remote" -c user.name=t -c user.email=t@t commit -qm tidy
tidy=$(git -C "$remote" rev-parse HEAD)
[ "$(cat "$work/tidy.mod")" != "$(git -C "$remote" show "$untidy:desktop/go.mod")" ] || fail 'fixture is already tidy'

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
"GET repos/o/r/git/commits/"*) want read; reply "{\"tree\": {\"sha\": \"$(sha 1)\"}}" ;;
"POST repos/o/r/git/blobs") want app; printf '%s' "$body" >"$FX/blob"; reply "{\"sha\": \"$(sha 2)\"}" ;;
"POST repos/o/r/git/trees") want app; printf '%s' "$body" >"$FX/tree"; reply "{\"sha\": \"$(sha 3)\"}" ;;
"POST repos/o/r/git/commits")
	want app
	printf '%s' "$body" >"$FX/commit"
	reply "{\"sha\": \"$(sha 4)\", \"author\": {\"name\": \"${STUB_AUTHOR:-hikyo-bot[bot]}\", \"email\": \"42+hikyo-bot[bot]@users.noreply.github.com\"}, \"verification\": {\"verified\": true}}"
	;;
"PATCH repos/o/r/git/refs/heads/"*)
	want app
	case ${STUB_PATCH:-ok} in
	ok) reply '{}' ;;
	moved) printf 'gh: Update is not a fast forward (HTTP 422)\n' >&2; exit 1 ;;
	*) printf 'gh: Resource not accessible by integration (HTTP 403)\n' >&2; exit 1 ;;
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
	mkdir "$fx"
	{
		pr 1 "$untidy" dependabot/go_modules/dev/a 'dependabot[bot]' o/r
		pr 2 "$tidy" dependabot/go_modules/dev/b 'dependabot[bot]' o/r
		pr 3 "$untidy" feature 'someone' o/r
		pr 4 "$untidy" dependabot/npm_and_yarn/web/c 'dependabot[bot]' o/r
		pr 5 "$untidy" dependabot/go_modules/dev/d 'dependabot[bot]' fork/r
	} | jq -s . >"$fx/pulls.json"
}
run() {
	FX=$fx PATH="$work/bin:$PATH" GH_REPO=o/r GH_TOKEN=read APP_TOKEN=app APP_SLUG=hikyo-bot \
		TIDY_REMOTE="file://$remote" GOPROXY=off GOFLAGS=-mod=mod GITHUB_OUTPUT="$fx/output" \
		PRS="${PRS:-}" sh "$script" "$@" >"$fx/log" 2>&1
}

# plan names only the same-repository Dependabot Go pull request that is not tidy.
reset
run plan || fail "plan failed: $(cat "$fx/log")"
[ "$(cat "$fx/output")" = "$(printf 'prs<<PRS\n1 %s dependabot/go_modules/dev/a\nPRS' "$untidy")" ] || fail "plan output: $(cat "$fx/output")"
! grep -v '^read|' "$fx/calls" >/dev/null || fail "plan wrote: $(cat "$fx/calls")"

# apply commits the tidied file as the App, signed off by its bot identity, without force.
reset
PRS="1 $untidy dependabot/go_modules/dev/a" run apply || fail "apply failed: $(cat "$fx/log")"
[ "$(jq -r .content "$fx/blob")" = "$(cat "$work/tidy.mod")" ] || fail "blob: $(cat "$fx/blob")"
[ "$(jq -c '.tree | map(.path)' "$fx/tree")" = '["desktop/go.mod"]' ] || fail "tree: $(cat "$fx/tree")"
[ "$(jq -r '.parents[0]' "$fx/commit")" = "$untidy" ] || fail "parent: $(cat "$fx/commit")"
jq -r .message "$fx/commit" | grep -Fx 'Signed-off-by: hikyo-bot[bot] <42+hikyo-bot[bot]@users.noreply.github.com>' >/dev/null || fail "message: $(cat "$fx/commit")"
grep -Fx 'app|PATCH repos/o/r/git/refs/heads/dependabot/go_modules/dev/a' "$fx/calls" >/dev/null || fail "no ref update: $(cat "$fx/calls")"
grep -Fx 'force=false' "$fx/fields" >/dev/null || fail "forced: $(cat "$fx/fields")"

# A tidy head is left alone.
reset
PRS="2 $tidy dependabot/go_modules/dev/b" run apply || fail "tidy apply failed: $(cat "$fx/log")"
! grep -v '^read|' "$fx/calls" >/dev/null || fail "tidy head written: $(cat "$fx/calls")"

# A branch that moved since plan is skipped; any other ref failure fails the run.
reset
PRS="1 $untidy dependabot/go_modules/dev/a" STUB_PATCH=moved run apply || fail "moved branch failed: $(cat "$fx/log")"
grep -F 'moved since plan' "$fx/log" >/dev/null || fail "moved: $(cat "$fx/log")"
reset
! PRS="1 $untidy dependabot/go_modules/dev/a" STUB_PATCH=denied run apply || fail 'denied ref update passed'
grep -F 'could not update' "$fx/log" >/dev/null || fail "denied: $(cat "$fx/log")"

# An author that differs from the sign-off stops before the ref moves.
reset
! PRS="1 $untidy dependabot/go_modules/dev/a" STUB_AUTHOR=someone run apply || fail 'author mismatch passed'
grep -F 'differs from' "$fx/log" >/dev/null || fail "mismatch: $(cat "$fx/log")"
! grep -F PATCH "$fx/calls" >/dev/null || fail 'ref moved despite author mismatch'

# Malformed plan lines are refused.
reset
! PRS="1 $untidy feature" run apply || fail 'non-Dependabot branch accepted'
grep -F 'invalid pull request' "$fx/log" >/dev/null || fail "malformed: $(cat "$fx/log")"

printf 'dependabot-tidy fixture: ok\n'
