#!/bin/sh
# Run one docker CLI call under a hard deadline. The docker CLI sets no request
# deadline, so a daemon that accepts the socket but never answers would hang the job.
#
# Usage: docker-bounded.sh <seconds> <docker arguments...>
# HIKYO_DOCKER_CLI_SECONDS, when set, replaces <seconds> for every call.
set -eu

if [ "$#" -lt 2 ]; then
	printf 'usage: %s <seconds> <docker arguments...>\n' "$0" >&2
	exit 2
fi
limit=${HIKYO_DOCKER_CLI_SECONDS:-$1}
shift
case $limit in
'' | *[!0-9]* | 0?* | 0)
	printf 'docker CLI timeout must be a positive whole number of seconds, got "%s"\n' "$limit" >&2
	exit 2
	;;
esac
status=0
timeout --kill-after=5 "$limit" docker "$@" || status=$?
# 124 is timeout expiring; 137 is the kill after a docker that ignored TERM.
if [ "$status" -eq 124 ] || [ "$status" -eq 137 ]; then
	printf 'docker %s did not finish within %ss; the Docker daemon accepts connections but does not answer\n' "$*" "$limit" >&2
	exit 124
fi
exit "$status"
