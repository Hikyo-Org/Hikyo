#!/bin/sh
# Start the isolated AWS-compatible harness for the AWS Secrets Manager
# adapter's emulator leg (#158): a digest-pinned moto server on HTTPS with a
# throwaway self-signed certificate, reachable on 127.0.0.1:5443. The adapter
# refuses plaintext HTTP, so the harness must speak TLS like AWS does.
#
# Usage: start-aws-emulator.sh <certificate-directory>
# Prints the environment assignments the isolation test reads.
set -eu
"$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)/configure-docker-mirror.sh" >&2

MOTO_IMAGE='motoserver/moto@sha256:91fd602a21f49cf9eb82fdf474015a3c131d40104c8297ea6a2ca920708ae32c'
PORT=${HIKYO_TEST_MOTO_PORT:-5443}

if [ "$#" -ne 1 ]; then
	printf 'usage: %s <certificate-directory>\n' "$0" >&2
	exit 2
fi
cert_dir=$1
mkdir -p "$cert_dir"
openssl req -x509 -newkey rsa:2048 -nodes -days 1 \
	-keyout "$cert_dir/key.pem" -out "$cert_dir/cert.pem" \
	-subj '/CN=127.0.0.1' \
	-addext 'subjectAltName=IP:127.0.0.1' \
	-addext 'basicConstraints=critical,CA:TRUE' >/dev/null 2>&1
# The container runs as its own user; the key is throwaway and test-only.
chmod 0644 "$cert_dir/key.pem"
# Remove only a stopped leftover this launcher created (matching name and label): a
# foreign container of that name, or a running fixture, stays and the launch reports the taken name.
stale=$("$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)/docker-bounded.sh" 30 ps --all --quiet --filter 'name=^hikyo-aws-emulator$' --filter 'label=org.hikyo.ci-launcher=start-aws-emulator.sh' --filter status=created --filter status=exited --filter status=dead || :)
# shellcheck disable=SC2086 # container ids are hex words
[ -z "$stale" ] || "$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)/docker-bounded.sh" 30 rm $stale >/dev/null || :
# 600s: the first run pulls the image, which a slow registry mirror can stretch well past a minute.
"$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)/docker-bounded.sh" 600 run --detach --rm --name hikyo-aws-emulator \
	--label 'org.hikyo.ci-launcher=start-aws-emulator.sh' \
	--publish "127.0.0.1:$PORT:$PORT" \
	--volume "$cert_dir:/certs:ro" \
	"$MOTO_IMAGE" -H 0.0.0.0 -p "$PORT" -s -c /certs/cert.pem -k /certs/key.pem >/dev/null
"$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)/wait-emulator-ready.sh" hikyo-aws-emulator "$PORT" /moto-api/ "$cert_dir/cert.pem"
printf 'HIKYO_TEST_AWS_ENDPOINT=https://127.0.0.1:%s\n' "$PORT"
printf 'HIKYO_TEST_AWS_ACCOUNT=123456789012\n'
printf 'HIKYO_TEST_AWS_REGION=us-east-1\n'
printf 'HIKYO_TEST_AWS_ALLOWED_CIDR=127.0.0.1/32\n'
printf 'HIKYO_TEST_AWS_CA_FILE=%s/cert.pem\n' "$cert_dir"
printf 'HIKYO_TEST_AWS_EMULATOR_REQUIRED=1\n'
