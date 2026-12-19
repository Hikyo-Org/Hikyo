#!/bin/sh
# Run one docker CLI call under a hard deadline. The docker CLI sets no request
# deadline, so a daemon that accepts the socket but never answers would hang the job.
#
# Usage: docker-bounded.sh <seconds> <docker arguments...>
# HIKYO_DOCKER_CLI_SECONDS, when set, replaces <seconds> for every call. When
# ISOLATION_DEADLINE (epoch seconds, set by the isolation_shard job) is set, the
# bound is also clamped to the time left before it, so a stuck call fails by name
# instead of being killed with the job.
set -eu

command -v timeout >/dev/null 2>&1 || {
	printf 'docker-bounded.sh needs GNU timeout, which is not on PATH; on macOS install coreutils (brew install coreutils) and put its gnubin directory on PATH\n' >&2
	exit 1
}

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
if [ -n "${ISOLATION_DEADLINE:-}" ]; then
	case $ISOLATION_DEADLINE in
	*[!0-9]*)
		printf 'ISOLATION_DEADLINE must be epoch seconds, got "%s"\n' "$ISOLATION_DEADLINE" >&2
		exit 2
		;;
	esac
	left=$((ISOLATION_DEADLINE - $(date +%s)))
	if [ "$left" -le 0 ]; then
		printf 'docker %s not started: the job deadline has already passed\n' "$*" >&2
		exit 124
	fi
	[ "$left" -ge "$limit" ] || limit=$left
fi
# The inner shell records docker's own exit status; a timeout kills it first, so
# an empty marker means the supervisor expired, whatever code timeout returned.
marker=$(mktemp)
trap 'rm -f "$marker"' EXIT
status=0
# Run in the background and wait: sh only runs a trap once a foreground child
# ends, so a signal would otherwise sit unhandled until the whole bound passed.
# shellcheck disable=SC2016 # the inner shell, not this one, expands $@ and $?
timeout --kill-after=5 "$limit" sh -c 'docker "$@"; echo $? >"$0"' "$marker" "$@" &
child=$!
trap 'kill "$child" 2>/dev/null; exit 129' HUP
trap 'kill "$child" 2>/dev/null; exit 130' INT
trap 'kill "$child" 2>/dev/null; exit 143' TERM
wait "$child" || status=$?
if [ -s "$marker" ]; then
	read -r status <"$marker"
	exit "$status"
fi
printf 'docker %s did not finish within %ss; the Docker daemon accepts connections but does not answer\n' "$*" "$limit" >&2
exit 124
