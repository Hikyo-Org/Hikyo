#!/bin/sh
# Text rules taken from findings that recurred in PR review, on the lines a
# branch adds. Usage: scripts/ci/review-lint.sh BASE [HEAD]
set -eu
script_dir=$(CDPATH='' cd -- "$(dirname "$0")" && pwd)
exec go run "$script_dir/review-lint" "$@"
