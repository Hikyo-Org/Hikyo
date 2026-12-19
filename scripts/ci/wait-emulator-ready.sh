#!/bin/sh
# Wait for an emulator's HTTPS readiness endpoint, bounded in total time.
#
# Usage: wait-emulator-ready.sh <container> <port> <path> <cacert>
set -eu

if [ "$#" -ne 4 ]; then
	printf 'usage: %s <container> <port> <path> <cacert>\n' "$0" >&2
	exit 2
fi
container=$1
port=$2
path=$3
cacert=$4
window=${HIKYO_EMULATOR_READY_SECONDS:-60}
case $window in
'' | *[!0-9]* | 0?*)
	printf 'HIKYO_EMULATOR_READY_SECONDS must be a whole number of seconds, got "%s"\n' "$window" >&2
	exit 2
	;;
esac
start=$(date +%s)
deadline=$((start + window))
# Never outlast the job: stop waiting at ISOLATION_DEADLINE (epoch seconds) if it is earlier.
if [ -n "${ISOLATION_DEADLINE:-}" ]; then
	case $ISOLATION_DEADLINE in
	'' | *[!0-9]*)
		printf 'ISOLATION_DEADLINE must be epoch seconds, got "%s"\n' "$ISOLATION_DEADLINE" >&2
		exit 2
		;;
	esac
	[ "$ISOLATION_DEADLINE" -ge "$deadline" ] || deadline=$ISOLATION_DEADLINE
	[ "$deadline" -gt "$start" ] || {
		printf 'emulator readiness probe of container %s not started: the job deadline has already passed\n' "$container" >&2
		exit 1
	}
	window=$((deadline - start))
fi
code='none, no probe ran'
while :; do
	now=$(date +%s)
	[ "$now" -lt "$deadline" ] || break
	# Each probe gets at most the time left, so none runs past the window.
	budget=$((deadline - now))
	[ "$budget" -le 2 ] || budget=2
	if curl --silent --fail --connect-timeout 1 --max-time "$budget" --cacert "$cacert" "https://127.0.0.1:$port$path" >/dev/null 2>&1; then
		# date has whole-second resolution, so a success in the deadline second may be late.
		[ "$(date +%s)" -ge "$deadline" ] || exit 0
		code='0 after the window'
		break
	else
		code=$?
	fi
	[ "$(date +%s)" -lt "$deadline" ] || break
	sleep 1
done
"$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)/docker-bounded.sh" 30 logs "$container" >&2 || true
printf 'emulator readiness probe https://127.0.0.1:%s%s of container %s never succeeded within %ss (last curl exit %s; 28 means the probe timed out connecting or waiting for an answer)\n' \
	"$port" "$path" "$container" "$window" "$code" >&2
exit 1
