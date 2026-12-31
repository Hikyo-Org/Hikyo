#!/bin/sh
# Prints the nightly version that follows a stable release: the next patch version, so
# every SemVer tool sorts the nightly after that release.
set -eu

script_dir=$(CDPATH='' cd -- "$(dirname "$0")" && pwd)
# shellcheck disable=SC1091
. "$script_dir/../lib/release.sh"

[ "$#" -eq 4 ] || {
	printf 'usage: %s STABLE_VERSION YYYYMMDD RUN_NUMBER COMMIT\n' "$0" >&2
	exit 2
}

stable=${1#v}
date=$2
run=$3
commit=$4

# is_semver accepts leading zeros, which the arithmetic below would read as octal.
if ! is_semver "$stable" || [ "${stable%%[-+]*}" != "$stable" ] || printf '%s\n' "$stable" | grep -Eq '(^|\.)0[0-9]'; then
	printf 'next nightly version: %s is not a stable SemVer version\n' "$1" >&2
	exit 2
fi
exec "$script_dir/nightly-version.sh" \
	"${stable%.*}.$((${stable##*.} + 1))" "$date" "$run" "$commit"
