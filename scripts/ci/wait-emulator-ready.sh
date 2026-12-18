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
deadline=$(($(date +%s) + ${HIKYO_EMULATOR_READY_SECONDS:-60}))
code=0
while :; do
	curl --silent --fail --connect-timeout 1 --max-time 2 --cacert "$cacert" "https://127.0.0.1:$port$path" >/dev/null 2>&1 && exit 0
	code=$?
	[ "$(date +%s)" -lt "$deadline" ] || break
	sleep 1
done
docker logs "$container" >&2 || true
printf 'emulator readiness probe https://127.0.0.1:%s%s of container %s never succeeded within %ss (last curl exit %s; 28 means the endpoint accepted but never answered)\n' \
	"$port" "$path" "$container" "${HIKYO_EMULATOR_READY_SECONDS:-60}" "$code" >&2
exit 1
