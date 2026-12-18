#!/bin/sh
# Drives dependabot-desktop-tidy.sh against a local origin, a stub go whose tidy
# rewrites desktop/go.mod only where the fixture says it is stale, and a stub gh
# that serves pull requests and records every call with the token it used. Reads
# must use the workflow token and writes the App token.
set -eu

script="$(CDPATH='' cd -- "$(dirname "$0")" && pwd)/dependabot-desktop-tidy.sh"
work=$(mktemp -d "${TMPDIR:-/tmp}/hikyo-desktop-tidy-fixture.XXXXXX")
trap 'rm -rf "$work"' EXIT HUP INT TERM
fail() { printf 'dependabot-desktop-tidy_test: %s\n' "$*" >&2; exit 1; }

export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@example.com GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@example.com
git init --quiet "$work/origin"
# Fixture commits must not depend on the machine's signing setup.
git -C "$work/origin" config commit.gpgsign false
mkdir "$work/origin/desktop"
printf 'module desktop\n' >"$work/origin/desktop/go.mod"
: >"$work/origin/desktop/go.sum"
git -C "$work/origin" add -A
git -C "$work/origin" commit --quiet -m clean
clean=$(git -C "$work/origin" rev-parse HEAD)
touch "$work/origin/desktop/stale"
git -C "$work/origin" add -A
git -C "$work/origin" commit --quiet -m stale
stale=$(git -C "$work/origin" rev-parse HEAD)
touch "$work/origin/desktop/broken"
git -C "$work/origin" add -A
git -C "$work/origin" commit --quiet -m broken
broken=$(git -C "$work/origin" rev-parse HEAD)
git clone --quiet --depth=1 "file://$work/origin" "$work/main"

mkdir "$work/bin"
cat >"$work/bin/go" <<'STUB'
#!/bin/sh
# go -C DIR mod tidy: a stale fixture gains a requirement; a broken one fails.
set -eu
[ "$1 $3 $4" = '-C mod tidy' ] || exit 9
[ -z "${GH_TOKEN:-}" ] || exit 8
printf '%s\n' "$2" >>"$FX/tidied"
if [ -f "$2/broken" ]; then exit 1; fi
if [ -f "$2/stale" ]; then printf 'require example.com/x v1.0.0\n' >>"$2/go.mod"; fi
STUB
cat >"$work/bin/gh" <<'STUB'
#!/bin/sh
set -eu
[ "$1" = api ] || exit 9
shift
filter=. method=GET url=
while [ $# -gt 0 ]; do
	case $1 in
	--paginate) ;;
	--jq) filter=$2; shift ;;
	--input) cat >>"$FX/bodies"; shift ;;
	-X) method=$2; shift ;;
	-f | -F) printf '%s\n' "$2" >>"$FX/fields"; shift ;;
	*) url=$1 ;;
	esac
	shift
done
printf '%s|%s %s\n' "$GH_TOKEN" "$method" "$url" >>"$FX/calls"
reply() { printf '%s' "$1" | jq -r "$filter"; }
pr() { printf '{"number":%s,"state":"open","user":{"login":"%s"},"base":{"ref":"%s"},"head":{"repo":{"full_name":"%s"},"ref":"%s","sha":"%s"}}' "$1" "$2" "${6:-dev}" "$3" "$4" "$5"; }
repo=repos/o/r
if [ "$method" = GET ]; then
	[ "$GH_TOKEN" = read ] || { echo "read with $GH_TOKEN" >&2; exit 1; }
	case $url in
	"$repo/pulls?state=open&per_page=100")
		reply "[$(pr 7 'dependabot[bot]' o/r dependabot/go_modules/dev/go-group-7 "$BROKEN"),$(pr 1 'dependabot[bot]' o/r dependabot/go_modules/dev/go-group-1 "$STALE"),$(pr 2 'dependabot[bot]' o/r dependabot/go_modules/dev/go-group-2 "$CLEAN"),$(pr 3 someone o/r dependabot/go_modules/dev/x "$STALE"),$(pr 4 'dependabot[bot]' o/r dependabot/npm_and_yarn/web/x "$STALE"),$(pr 5 'dependabot[bot]' fork/r dependabot/go_modules/dev/x "$STALE"),$(pr 6 'dependabot[bot]' o/r dependabot/go_modules/x "$STALE" main)]" ;;
	"$repo/pulls/9") reply "$(pr 9 'dependabot[bot]' o/r dependabot/go_modules/dev/go-group-9 "$STALE")" ;;
	"$repo/pulls/1") reply "$(pr 1 'dependabot[bot]' o/r "${PR1_REF:-dependabot/go_modules/dev/go-group-1}" "${PR1_HEAD:-$STALE}")" ;;
	'users/app%5Bbot%5D') reply '{"id":777}' ;;
	"$repo/git/commits/$STALE") reply '{"tree":{"sha":"1111111111111111111111111111111111111111"}}' ;;
	*) echo "unexpected GET $url" >&2; exit 1 ;;
	esac
	exit 0
fi
[ "$GH_TOKEN" = app ] || { echo "write with $GH_TOKEN" >&2; exit 1; }
case "$method $url" in
"POST $repo/git/blobs") reply '{"sha":"2222222222222222222222222222222222222222"}' ;;
"POST $repo/git/trees") reply '{"sha":"3333333333333333333333333333333333333333"}' ;;
"POST $repo/git/commits") reply '{"sha":"4444444444444444444444444444444444444444","author":{"name":"app[bot]","email":"777+app[bot]@users.noreply.github.com"},"verification":{"verified":true}}' ;;
"PATCH $repo/git/refs/heads/dependabot/go_modules/dev/go-group-"[19]) [ -z "${STUB_FAIL_PATCH:-}" ] || exit 1 ;;
*) echo "unexpected $method $url" >&2; exit 1 ;;
esac
STUB
chmod +x "$work/bin/go" "$work/bin/gh"

fx() { rm -rf "$work/fx" && mkdir "$work/fx"; }
run() {
	(cd "$work/main" && FX="$work/fx" STALE=$stale CLEAN=$clean BROKEN=$broken GH_REPO=o/r GH_TOKEN=read APP_TOKEN=app APP_SLUG=app \
		GH_BIN="$work/bin/gh" GO_BIN="$work/bin/go" GITHUB_OUTPUT="$work/fx/output" "$script" "$@")
}

# tidy: only the same-repository Dependabot go_modules PRs into dev are tidied,
# without the workflow token, and only the stale one is written out. The broken
# one fails the run after the others ran.
fx
if run tidy "$work/out" >/dev/null; then fail 'a failed tidy passed'; fi
[ "$(wc -l <"$work/fx/tidied")" -eq 3 ] || fail "tidied $(cat "$work/fx/tidied")"
[ "$(ls "$work/out")" = 1 ] || fail "wrote $(ls "$work/out")"
[ "$(cat "$work/out/1/head")" = "$stale" ] || fail 'wrong head recorded'
grep -q '^require example.com/x' "$work/out/1/go.mod" || fail 'tidied go.mod not written'
[ -f "$work/out/1/go.sum" ] || fail 'go.sum not written'
grep -qx 'changed=true' "$work/fx/output" || fail 'changed not published'
[ -z "$(git -C "$work/main" worktree list | sed 1d)" ] || fail 'worktree left behind'

# push: one signed-off commit on the PR head, fast-forward only, written with the App token.
fx
run push "$work/out" >/dev/null || fail 'push failed'
grep -q '^app|POST repos/o/r/git/commits$' "$work/fx/calls" || fail 'no commit'
grep -q '^app|PATCH repos/o/r/git/refs/heads/dependabot/go_modules/dev/go-group-1$' "$work/fx/calls" || fail 'no ref update'
grep -qx 'force=false' "$work/fx/fields" || fail 'ref update may force'
jq -e --arg p "$stale" 'select(.parents) | .parents == [$p] and (.message | test("\nSigned-off-by: app\\[bot\\] <777\\+app\\[bot\\]@users.noreply.github.com>\n$"))' \
	"$work/fx/bodies" >/dev/null || fail 'commit parent or sign-off wrong'
jq -e 'select(.tree | type == "array") | [.tree[].path] == ["desktop/go.mod", "desktop/go.sum"]' "$work/fx/bodies" >/dev/null || fail 'tree paths wrong'

# push: an unexpected branch name skips that PR (#1, handled first), the later
# one is still pushed, and the run fails.
fx
cp -R "$work/out/1" "$work/out/9"
if PR1_REF='dependabot/go_modules/dev/bad name' run push "$work/out" >/dev/null; then fail 'bad branch passed'; fi
grep -q '^app|PATCH repos/o/r/git/refs/heads/dependabot/go_modules/dev/go-group-9$' "$work/fx/calls" || fail 'bad branch stopped the other PR'
! grep -q 'bad name' "$work/fx/calls" || fail 'wrote to a bad branch'
rm -r "$work/out/9"

# push: a PR that moved since the tidy is skipped without any write.
fx
PR1_HEAD=$clean run push "$work/out" >/dev/null || fail 'moved PR failed the run'
! grep -q '^app|' "$work/fx/calls" || fail 'wrote to a moved PR'

# push: a lost fast-forward race fails the run.
fx
if STUB_FAIL_PATCH=1 run push "$work/out" >/dev/null; then fail 'lost race passed'; fi

printf 'dependabot-desktop-tidy_test: ok\n'
