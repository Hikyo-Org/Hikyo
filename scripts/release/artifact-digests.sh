#!/bin/sh
# Digest list of the bytes GoReleaser builds: six archives and eight native
# packages. The independent rebuild (DEC-26) compares these lists. `final`
# omits Darwin, whose published bytes carry an Apple signature added later.
set -eu

usage() {
	printf 'usage: %s DIST built|final\n' "$0" >&2
	exit 2
}
[ "$#" -eq 2 ] || usage
case "$2" in
	built | final) ;;
	*) usage ;;
esac
cd "$1"
list=
count=0
for file in hikyo[_-]*.tar.gz hikyo[_-]*.zip hikyo[_-]*.deb hikyo[_-]*.rpm hikyo[_-]*.apk hikyo[_-]*.pkg.tar.zst; do
	[ -f "$file" ] || continue
	case "$2:$file" in
		final:*_Darwin_*) continue ;;
	esac
	line=$(sha256sum "$file")
	list="$list$line
"
	count=$((count + 1))
done
expected=14
[ "$2" = built ] || expected=12
[ "$count" -eq "$expected" ] || {
	printf 'artifact digests: found %s artifacts, want %s\n' "$count" "$expected" >&2
	exit 1
}
printf '%s' "$list" | LC_ALL=C sort -k2
