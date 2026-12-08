#!/bin/sh
# Offline refusal fixtures: a stub `go` stands in for the VCS origin.
set -eu

script=$(CDPATH='' cd -- "$(dirname "$0")" && pwd)/verify-module-origins.sh
work=$(mktemp -d "${TMPDIR:-/tmp}/hikyo-origins-fixture.XXXXXX")
trap 'rm -rf "$work"' EXIT HUP INT TERM

mkdir "$work/bin" "$work/repo"
cat >"$work/bin/go" <<'STUB'
#!/bin/sh
if [ "$1" = env ]; then
	dirname "$(dirname "$0")"
	exit 0
fi
# Refuse any invocation that could consult a proxy or the checksum database.
[ "$GOPROXY" = direct ] && [ "$GOSUMDB" = off ] && [ "$GOENV" = off ] || exit 9
# No ambient Git rewrite may redirect an origin.
[ "$GIT_CONFIG_GLOBAL" = /dev/null ] && [ "$GIT_CONFIG_NOSYSTEM" = 1 ] || exit 9
[ -z "$(git config --get-regexp '^url\.')" ] || exit 9
# Nothing outside the allowlist; the shell itself adds the last four.
for name in $(env | sed -n 's/^\([A-Za-z_][A-Za-z0-9_]*\)=.*/\1/p'); do
	case $name in
		PATH | HOME | TMPDIR | GIT_CONFIG_GLOBAL | GIT_CONFIG_NOSYSTEM) ;;
		GOENV | GOWORK | GOTOOLCHAIN | GOFLAGS | GOPROXY | GOSUMDB | GONOPROXY) ;;
		GONOSUMDB | GOPRIVATE | GOINSECURE | GOPATH | GOMODCACHE) ;;
		PWD | OLDPWD | SHLVL | _) ;;
		*) exit 9 ;;
	esac
done
# A repository go creates must not pick up a template's rewrite.
probe=$(mktemp -d "$TMPDIR/probe.XXXXXX")
git init -q --bare "$probe"
rewrites=$(git --git-dir="$probe" config --get-regexp '^url\.' || :)
rm -rf "$probe"
[ -z "$rewrites" ] || exit 9
# Only -x shows a fetch that went through a module proxy.
[ "$3" = -x ] || exit 9
[ "$5" != example.com/unreachable@v1.0.0 ] || exit 1
printf '# get https://example.com/new?go-get=1\n' >&2
if [ "$5" = example.com/mirrored@v1.0.0 ]; then
	printf '# get https://proxy.invalid/example.com/mirrored/@v/v1.0.0.info\n' >&2
fi
printf '{"Sum":"h1:zip","GoModSum":"h1:mod"}\n'
STUB
printf '#!/bin/sh\n' >"$work/bin/sleep"
chmod +x "$work/bin/go" "$work/bin/sleep"

repo=$work/repo
git -C "$repo" init -q
git -C "$repo" config user.name 'Fixture Author'
git -C "$repo" config user.email 'fixture@example.com'
git -C "$repo" config commit.gpgsign false
mkdir "$repo/tool"
printf 'example.com/old v1.0.0 h1:never-refetched\n' >"$repo/go.sum"
git -C "$repo" add go.sum
git -C "$repo" commit -q -m base
base=$(git -C "$repo" rev-parse HEAD)

run() {
	(cd "$repo" && git add -A && git commit -q --allow-empty -m head &&
		PATH="$work/bin:$PATH" "$script" "$base" 2>&1)
}
expect_refusal() {
	if output=$(run); then
		printf 'module origins fixture: accepted %s\n%s\n' "$1" "$output" >&2
		exit 1
	fi
	printf '%s\n' "$output" | grep -F "$2" >/dev/null || {
		printf 'module origins fixture: %s refused for another reason:\n%s\n' "$1" "$output" >&2
		exit 1
	}
}

run | grep -F '0 new or changed pins' >/dev/null
printf 'example.com/new v1.0.0 h1:zip\n' >"$repo/tool/go.sum"
(export GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=url.https://evil.invalid/.insteadOf GIT_CONFIG_VALUE_0=https://example.com/
	run) | grep -F '1 new or changed pins' >/dev/null
mkdir "$work/template"
printf '[url "https://evil.invalid/"]\n\tinsteadOf = https://example.com/\n' >"$work/template/config"
execpath=$(git --exec-path)
(export GIT_TEMPLATE_DIR="$work/template" GIT_EXEC_PATH="$execpath" \
	HTTPS_PROXY=http://evil.invalid GIT_SSL_NO_VERIFY=1 SSL_CERT_FILE=/dev/null NETRC=/dev/null
	run) | grep -F '1 new or changed pins' >/dev/null
(export GIT_CONFIG_PARAMETERS="'url.https://evil.invalid/.insteadOf'='https://example.com/'"
	run) | grep -F '1 new or changed pins' >/dev/null
printf 'example.com/new v1.0.0 h1:zip\nexample.com/new v1.0.0/go.mod h1:mod\n' >"$repo/tool/go.sum"
run | grep -F '2 new or changed pins' >/dev/null
printf 'example.com/new v1.0.0 h1:forged\n' >"$repo/tool/go.sum"
expect_refusal 'a forged zip hash' 'MISMATCH example.com/new@v1.0.0 Sum'
printf 'example.com/new v1.0.0/go.mod h1:forged\n' >"$repo/tool/go.sum"
expect_refusal 'a forged go.mod hash' 'MISMATCH example.com/new@v1.0.0 GoModSum'
printf 'example.com/old v1.0.0 h1:changed\n' >"$repo/go.sum"
rm "$repo/tool/go.sum"
expect_refusal 'a changed existing pin' 'MISMATCH example.com/old@v1.0.0 Sum'
printf 'example.com/unreachable v1.0.0 h1:zip\n' >"$repo/go.sum"
expect_refusal 'an unreachable origin' 'cannot fetch'
printf 'example.com/mirrored v1.0.0 h1:zip\n' >"$repo/go.sum"
expect_refusal 'an origin that names a module proxy' 'sends go to a module proxy'
printf 'example.com/new v1.0.0\n' >"$repo/go.sum"
expect_refusal 'a malformed line' 'malformed go.sum line'
printf '%s\n' '-example.com/flag v1.0.0 h1:zip' >"$repo/go.sum"
expect_refusal 'a flag-like module path' 'malformed go.sum line'
mkdir -p "$repo/tool"
printf 'example.com/old v1.0.0 h1:never-refetched' >"$repo/go.sum"
printf 'example.com/new v1.0.0 h1:zip\r\n' >"$repo/tool/go.sum"
run | grep -F '1 new or changed pins' >/dev/null
# A working tree edit cannot hide a committed pin.
printf 'example.com/new v1.0.0 h1:forged\n' >"$repo/tool/go.sum"
run >/dev/null 2>&1 || true
: >"$repo/tool/go.sum"
if (cd "$repo" && PATH="$work/bin:$PATH" "$script" "$base" >/dev/null 2>&1); then
	printf 'module origins fixture: judged the working tree\n' >&2
	exit 1
fi
git -C "$repo" checkout -q -- tool/go.sum
run >/dev/null 2>&1 || true
rm "$repo/tool/go.sum"
printf 'example.com/new v1.0.0 h1:forged\n' >"$repo/tool/ "
ln -s ' ' "$repo/tool/go.sum"
expect_refusal 'a symlinked go.sum' 'is not a regular file'
symlinked=$(git -C "$repo" rev-parse HEAD)
# Replaced in the working tree only, and then only at the candidate commit.
rm "$repo/tool/go.sum"
: >"$repo/tool/go.sum"
refuses() {
	if output=$(cd "$repo" && PATH="$work/bin:$PATH" "$script" "$1" 2>&1); then
		printf 'module origins fixture: accepted %s\n%s\n' "$2" "$output" >&2
		exit 1
	fi
	printf '%s\n' "$output" | grep -F "$3" >/dev/null || {
		printf 'module origins fixture: %s refused for another reason:\n%s\n' "$2" "$output" >&2
		exit 1
	}
}
refuses "$base" 'a symlinked go.sum at the candidate commit' 'HEAD:tool/go.sum (mode 120000)'
git -C "$repo" add -A
git -C "$repo" commit -q -m regular
refuses "$symlinked" 'a symlinked go.sum at the base commit' "$symlinked:tool/go.sum (mode 120000)"
rm "$repo/tool/go.sum"
ln -s ' ' "$repo/tool/go.sum"
refuses "$base" 'a symlinked go.sum in the working tree' 'working tree tool/go.sum'
printf 'module origins fixtures passed\n'
