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
# Setup first, so nothing runs between sampling the clock and launching docker.
# The inner shell records docker's own exit status; a timeout kills it first, so
# an empty marker with timeout's own 124/137 means the bound expired.
marker=$(mktemp)
trap 'rm -f "$marker"' EXIT
if [ -n "${ISOLATION_DEADLINE:-}" ]; then
	case $ISOLATION_DEADLINE in
	*[!0-9]*)
		printf 'ISOLATION_DEADLINE must be epoch seconds, got "%s"\n' "$ISOLATION_DEADLINE" >&2
		exit 2
		;;
	esac
	# Keep room for the 5s kill-after grace and 1s of whole-second rounding, so
	# even a docker that ignores TERM is gone before the job deadline.
	left=$((ISOLATION_DEADLINE - $(date +%s) - 6))
	if [ "$left" -le 0 ]; then
		printf 'docker %s not started: the job deadline has already passed or leaves no time to stop it\n' "$*" >&2
		exit 124
	fi
	[ "$left" -ge "$limit" ] || limit=$left
fi
status=0
# A backgrounded command reads /dev/null, so hand docker our stdin on fd 3.
exec 3<&0
# On interruption, stop docker now: uutils timeout forwards a signal only to the
# inner shell, which outlives TERM. KILL timeout's whole group, or timeout alone
# if it has not made that group yet; once timeout is reaped, sweep the group
# again in case it started docker in between. A signal that lands before timeout
# is launched is held until its pid is known. Failed kills are fine: the child
# may already be gone.
child=
pending=
# shellcheck disable=SC2329 # the traps below invoke it
interrupted() {
	if [ -z "$child" ]; then
		pending=$1
		return
	fi
	kill -KILL -"$child" 2>/dev/null || kill -KILL "$child" 2>/dev/null || :
	wait "$child" 2>/dev/null || :
	kill -KILL -"$child" 2>/dev/null || :
	exit "$1"
}
trap 'interrupted 129' HUP
trap 'interrupted 130' INT
trap 'interrupted 143' TERM
# Run in the background and wait: sh only runs a trap once a foreground child
# ends, so a signal would otherwise sit unhandled until the whole bound passed.
# The inner shell stays alive until docker is gone, so timeout keeps supervising
# through --kill-after (a TERM that killed the shell would let timeout return
# while a docker ignoring TERM still held our stdout). It records docker's status
# only when no TERM arrived; the no-op handler is reset by exec, unlike trap ''.
# shellcheck disable=SC2016 # the inner shell, not this one, expands the variables
timeout --kill-after=5 "$limit" sh -c 'trap "termed=1" TERM
docker "$@" 0<&3 3<&- &
pid=$!
while :; do
	wait "$pid"
	code=$?
	kill -0 "$pid" 2>/dev/null || break
done
[ -n "${termed:-}" ] || echo "$code" >"$0"' "$marker" "$@" 0<&3 &
child=$!
[ -z "$pending" ] || interrupted "$pending"
wait "$child" || status=$?
# GNU timeout ends with a KILL to its whole process group, but uutils timeout
# (the default on Ubuntu 26.04) kills only the inner shell, leaving a docker that
# ignored TERM alive and holding our stdout. timeout leads its own group either
# way, so sweep that group once it has returned.
kill -KILL -"$child" 2>/dev/null || :
if [ -s "$marker" ]; then
	read -r status <"$marker"
	exit "$status"
fi
# 124 is timeout expiring; 137 is the kill after a docker that ignored TERM.
if [ "$status" -eq 124 ] || [ "$status" -eq 137 ]; then
	printf 'docker %s did not finish within %ss; the Docker daemon accepts connections but does not answer\n' "$*" "$limit" >&2
	exit 124
fi
# Anything else is timeout failing to run docker (125 to 127) or dying on a
# signal. A 0 here means docker's result was never recorded (the inner shell saw
# an outside TERM), so it must not read as success.
[ "$status" -ne 0 ] || status=1
printf 'timeout could not supervise docker %s (exit %s)\n' "$*" "$status" >&2
exit "$status"
