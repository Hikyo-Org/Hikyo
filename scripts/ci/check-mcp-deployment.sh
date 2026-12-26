#!/bin/sh
set -eu
"$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)/configure-docker-mirror.sh"

root=$(CDPATH='' cd -- "$(dirname "$0")/../.." && pwd)
compose="$root/deploy/mcp/compose.yaml"
proxy="$root/deploy/mcp/nginx.conf"
tmp=$(mktemp -d "${TMPDIR:-/tmp}/hikyo-mcp-deployment.XXXXXX")
stage_volume="hikyo-mcp-deployment-$$_staged"

cleanup() {
	docker volume rm "$stage_volume" >/dev/null 2>&1 || true
	rm -rf "$tmp"
}
trap cleanup EXIT HUP INT TERM

fail() {
	printf 'MCP deployment check: %s\n' "$1" >&2
	exit 1
}

command -v docker >/dev/null 2>&1 || fail "docker is required"
docker compose version >/dev/null 2>&1 || fail "docker compose is required"
command -v python3 >/dev/null 2>&1 || fail "python3 is required"
python3 -c 'import yaml' >/dev/null 2>&1 || fail "python3 with PyYAML is required"
command -v openssl >/dev/null 2>&1 || fail "openssl is required"

touch "$tmp/root-key" "$tmp/tls-cert" "$tmp/tls-key" "$tmp/backend-cert" "$tmp/backend-key"
chmod 600 "$tmp/root-key" "$tmp/tls-key" "$tmp/backend-key"
chmod 644 "$tmp/tls-cert"
export HIKYO_IMAGE='ghcr.io/hikyo-org/hikyo@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa'
export HIKYO_DB='postgres://hikyo@database:5432/hikyo'
export HIKYO_EXTERNAL_ORIGIN='https://hikyo.example.com'
export HIKYO_COMPOSE_SUBNET='172.30.0.0/24'
export HIKYO_ROOT_KEY_FILE="$tmp/root-key"
export HIKYO_TLS_CERT_FILE="$tmp/tls-cert"
export HIKYO_TLS_KEY_FILE="$tmp/tls-key"
export HIKYO_BACKEND_TLS_CA_FILE="$tmp/backend-cert"
export HIKYO_BACKEND_TLS_CERT_FILE="$tmp/backend-cert"
export HIKYO_BACKEND_TLS_KEY_FILE="$tmp/backend-key"
mkdir -p "$tmp/public/bundle" "$tmp/installation"
chmod 700 "$tmp/installation"
touch "$tmp/public/operator.pub" "$tmp/public/bundle/index.json"
export HIKYO_UPGRADE_PUBLIC_DIR="$tmp/public"
export HIKYO_UPGRADE_INSTALLATION_DIR="$tmp/installation"
export HIKYO_UPGRADE_EVIDENCE=''
export HIKYO_UPGRADE_BACKUP=''
export HIKYO_UPGRADE_TARGET_MANIFEST=''
export HIKYO_UPGRADE_LEGACY_WRITERS_STOPPED=false

"$root/scripts/mcp-compose-preflight.sh" >/dev/null
if HIKYO_IMAGE='ghcr.io/hikyo-org/hikyo:latest' "$root/scripts/mcp-compose-preflight.sh" >/dev/null 2>&1; then
	fail "operator preflight accepted a mutable Hikyo image tag"
fi
if HIKYO_ROOT_KEY_FILE="$tmp/missing-root-key" "$root/scripts/mcp-compose-preflight.sh" >/dev/null 2>&1; then
	fail "operator preflight accepted a missing root-key file"
fi
if HIKYO_TLS_CERT_FILE="$tmp" "$root/scripts/mcp-compose-preflight.sh" >/dev/null 2>&1; then
	fail "operator preflight accepted a directory as the TLS certificate"
fi
chmod 640 "$tmp/root-key"
if "$root/scripts/mcp-compose-preflight.sh" >/dev/null 2>&1; then
	fail "operator preflight accepted a group-readable root-key file"
fi
chmod 600 "$tmp/root-key"
chmod 604 "$tmp/tls-key"
if "$root/scripts/mcp-compose-preflight.sh" >/dev/null 2>&1; then
	fail "operator preflight accepted a world-readable TLS key file"
fi
chmod 600 "$tmp/tls-key"
if HIKYO_UPGRADE_INSTALLATION_DIR="$tmp/missing-installation" "$root/scripts/mcp-compose-preflight.sh" >/dev/null 2>&1; then
	fail "operator preflight accepted missing installation custody"
fi
chmod 755 "$tmp/installation"
if "$root/scripts/mcp-compose-preflight.sh" >/dev/null 2>&1; then
	fail "operator preflight accepted public installation custody"
fi
chmod 700 "$tmp/installation"
ln -s "$tmp/public" "$tmp/public-link"
if HIKYO_UPGRADE_PUBLIC_DIR="$tmp/public-link" "$root/scripts/mcp-compose-preflight.sh" >/dev/null 2>&1; then
	fail "operator preflight accepted a symlinked public directory"
fi
docker compose -f "$compose" config >"$tmp/rendered.yaml"

python3 - "$tmp/rendered.yaml" "$proxy" <<'PY'
import re
import sys
import yaml

rendered_path, proxy_path = sys.argv[1:]
with open(rendered_path, encoding="utf-8") as stream:
    rendered = yaml.safe_load(stream)
with open(proxy_path, encoding="utf-8") as stream:
    proxy = stream.read()

def fail(message):
    print(f"MCP deployment check: {message}", file=sys.stderr)
    raise SystemExit(1)

services = rendered.get("services", {})
if set(services) != {"hikyo", "proxy", "root-key-stage"}:
    fail(f"unexpected Compose services: {sorted(services)}")
hikyo = services["hikyo"]
proxy_service = services["proxy"]
root_key_stage = services["root-key-stage"]
for service_name, service in services.items():
    image = service.get("image", "")
    if not re.fullmatch(r"[^@]+@sha256:[0-9a-f]{64}", image):
        fail(f"{service_name} image is not digest-pinned")
if hikyo.get("command") != [
    "server",
    "--listen=0.0.0.0:8080",
    "--operational-listen=0.0.0.0:8081",
    "--root-key-file=/run/hikyo-root-key/root-key",
    "--auto-migrate=false",
]:
    fail("Hikyo command drifted")
environment = hikyo.get("environment", {})
want_environment = {
    "HIKYO_DB": "postgres://hikyo@database:5432/hikyo",
    "HIKYO_DB_RUNTIME": "",
    "HIKYO_EXTERNAL_ORIGIN": "https://hikyo.example.com",
    "HIKYO_MCP_ALLOWED_ORIGINS": "",
    "HIKYO_MCP_ENABLED": "true",
    "HIKYO_TLS_CERT_FILE": "/run/hikyo-root-key/backend.crt",
    "HIKYO_TLS_KEY_FILE": "/run/hikyo-root-key/backend.key",
    "HIKYO_TLS_PROFILE": "strict",
    "HIKYO_TRUSTED_PROXY_CIDRS": "172.30.0.0/24",
    "HIKYO_UPGRADE_BUNDLE": "/run/hikyo-upgrade/bundle",
    "HIKYO_UPGRADE_OPERATOR_PUBLIC_KEY": "/run/hikyo-upgrade/operator.pub",
    "HIKYO_UPGRADE_STATE_DIR": "/var/lib/hikyo-installation",
    "HIKYO_UPGRADE_EVIDENCE": "",
    "HIKYO_UPGRADE_BACKUP": "",
    "HIKYO_UPGRADE_TARGET_MANIFEST": "",
    "HIKYO_UPGRADE_LEGACY_WRITERS_STOPPED": "false",
}
if environment != want_environment:
    fail(f"Hikyo environment drifted: {environment}")
if hikyo.get("stop_grace_period") != "30s":
    fail("Hikyo stop_grace_period must remain 30s")
if root_key_stage.get("command") != [
    "sh", "-ceu",
    "install -m 0400 -o 65532 -g 65532 /run/secrets/hikyo-root-key /staged/root-key; "
    "install -m 0444 /run/secrets/backend-cert /staged/backend.crt; "
    "install -m 0400 -o 65532 -g 65532 /run/secrets/backend-key /staged/backend.key",
]:
    fail("root-key staging must install an owner-only file for the nonroot Hikyo process")
if hikyo.get("depends_on", {}).get("root-key-stage", {}).get("condition") != "service_completed_successfully":
    fail("Hikyo must wait for root-key staging")
if hikyo.get("secrets"):
    fail("Hikyo must not consume Compose's group-readable file-backed secret directly")
mounts = hikyo.get("volumes", [])
if len(mounts) != 3 or mounts[0].get("target") != "/run/hikyo-root-key" or not mounts[0].get("read_only"):
    fail(f"Hikyo staged root-key mount drifted: {mounts}")
by_target = {mount["target"]: mount for mount in mounts}
for target, readonly in [("/run/hikyo-upgrade", True), ("/var/lib/hikyo-installation", False)]:
    mount = by_target.get(target, {})
    if mount.get("type") != "bind" or bool(mount.get("read_only")) != readonly or mount.get("bind", {}).get("create_host_path", False):
        fail(f"upgrade mount must preserve preprovisioned custody: {target}")
if hikyo.get("ports") != [{"mode": "ingress", "target": 8081, "published": "8081", "protocol": "tcp", "host_ip": "127.0.0.1"}]:
    fail(f"operational port exposure drifted: {hikyo.get('ports')}")
if proxy_service.get("ports") != [{"mode": "ingress", "target": 443, "published": "443", "protocol": "tcp"}]:
    fail(f"public HTTPS exposure drifted: {proxy_service.get('ports')}")
network_configs = [network.get("ipam", {}).get("config", []) for network in rendered.get("networks", {}).values()]
if network_configs != [[{"subnet": "172.30.0.0/24"}]]:
    fail(f"trusted proxy network drifted: {network_configs}")

required = [
    r"(?m)^\s*resolver 127\.0\.0\.11 valid=10s ipv6=off;$",
    r"(?m)^\s*upstream hikyo_backend \{$",
    r"(?m)^\s*zone hikyo_backend 64k;$",
    r"(?m)^\s*server hikyo:8080 resolve;$",
    r"(?m)^\s*listen 443 ssl;$",
    r"(?m)^\s*location ~ \^/mcp\(/codex\)\?\$ \{$",
    r"(?m)^\s*client_max_body_size 256k;$",
    r"(?m)^\s*ssl_protocols TLSv1\.3;$",
    r"(?m)^\s*ssl_ecdh_curve X25519MLKEM768;$",
    r"(?m)^\s*proxy_pass https://hikyo_backend;$",
    r"(?m)^\s*proxy_ssl_protocols TLSv1\.3;$",
    r"(?m)^\s*proxy_ssl_conf_command Groups X25519MLKEM768;$",
    r"(?m)^\s*proxy_ssl_verify on;$",
    r"(?m)^\s*proxy_ssl_verify_depth 4;$",
    r"(?m)^\s*proxy_ssl_name hikyo;$",
    r"(?m)^\s*proxy_set_header Host \$host;$",
    r"(?m)^\s*proxy_set_header X-Forwarded-Host \$host;$",
    r"(?m)^\s*proxy_set_header X-Forwarded-Proto https;$",
    r"(?m)^\s*proxy_set_header X-Forwarded-For \$proxy_add_x_forwarded_for;$",
    r"(?m)^\s*proxy_set_header Authorization \$http_authorization;$",
    r"(?m)^\s*proxy_set_header Mcp-Protocol-Version \$http_mcp_protocol_version;$",
    r"(?m)^\s*proxy_set_header Mcp-Method \$http_mcp_method;$",
    r"(?m)^\s*proxy_set_header Mcp-Name \$http_mcp_name;$",
]
for pattern in required:
    if re.search(pattern, proxy) is None:
        fail(f"proxy contract missing pattern {pattern}")
if re.search(r"(?i)\b(ip_hash|sticky|session_affinity|proxy_cookie_path)\b", proxy):
    fail("proxy must not configure session stickiness")
if re.search(r"(?m)^\s*(limit_except|deny)\b", proxy):
    fail("proxy must pass methods through so Hikyo owns the exact 405 response")
if len(re.findall(r"(?m)^\s*ssl_ecdh_curve\b", proxy)) != 1:
    fail("proxy must set exactly one client-leg curve list")
if "proxy_pass https://hikyo_backend/" in proxy:
    fail("proxy_pass must preserve the exact /mcp path")
PY

# The restricted database login must reach the server in every PostgreSQL Compose file: without
# it the server keeps serving as the owner of the schema, and nothing says so.
export HIKYO_SERVER_IMAGE="$HIKYO_IMAGE" HIKYO_TRUSTED_PROXY_CIDRS="$HIKYO_COMPOSE_SUBNET"
export HIKYO_SERVER_DATA_DIR="$tmp/installation" HIKYO_SERVER_ROOT_KEY_FILE="$tmp/root-key"
for file in "$compose" "$root/install/compose/server.yaml"; do
	for runtime in '' 'postgres://hikyo_runtime@database:5432/hikyo'; do
		HIKYO_DB_RUNTIME="$runtime" docker compose -f "$file" config >"$tmp/runtime.yaml"
		python3 - "$tmp/runtime.yaml" "$runtime" <<'PY' || fail "${file#"$root"/} does not pass HIKYO_DB_RUNTIME on"
import sys
import yaml

with open(sys.argv[1], encoding="utf-8") as stream:
    services = yaml.safe_load(stream)["services"].values()
servers = [s["environment"] for s in services if "HIKYO_DB" in s.get("environment", {})]
sys.exit(not servers or any(e.get("HIKYO_DB_RUNTIME") != sys.argv[2] for e in servers))
PY
	done
done

stage_image=$(python3 -c 'import sys,yaml; print(yaml.safe_load(open(sys.argv[1], encoding="utf-8"))["services"]["root-key-stage"]["image"])' "$tmp/rendered.yaml")
proxy_image=$(python3 -c 'import sys,yaml; print(yaml.safe_load(open(sys.argv[1], encoding="utf-8"))["services"]["proxy"]["image"])' "$tmp/rendered.yaml")
docker volume create "$stage_volume" >/dev/null
docker run --rm \
	-v "$tmp/root-key:/run/secrets/hikyo-root-key:ro" \
	-v "$tmp/backend-cert:/run/secrets/backend-cert:ro" \
	-v "$tmp/backend-key:/run/secrets/backend-key:ro" \
	-v "$stage_volume:/staged" \
	"$stage_image" sh -ceu \
	'install -m 0400 -o 65532 -g 65532 /run/secrets/hikyo-root-key /staged/root-key; test "$(stat -c "%a %u %g" /staged/root-key)" = "400 65532 65532"; cmp /run/secrets/hikyo-root-key /staged/root-key' \
	>/dev/null

openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj '/CN=hikyo.example.com' \
	-keyout "$tmp/tls-key" -out "$tmp/tls-cert" >/dev/null 2>&1
chmod 600 "$tmp/tls-key"
docker run --rm --add-host hikyo:127.0.0.1 \
	-v "$proxy:/etc/nginx/nginx.conf:ro" \
	-v "$tmp/tls-cert:/run/secrets/tls-cert:ro" \
	-v "$tmp/tls-key:/run/secrets/tls-key:ro" \
	-v "$tmp/tls-cert:/run/secrets/backend-ca:ro" \
	"$proxy_image" nginx -t >/dev/null

printf 'MCP deployment check: digest-pinned Compose, init, and exact HTTPS proxy contract passed\n'
