#!/usr/bin/env bash
# Provision ephemeral kind clusters and run both the operator suite and the
# real Helm install/readiness suite. Keeping both behind the existing k8s-e2e
# required job lets trusted base-branch CI execute a PR-head chart gate even in
# the same PR that introduces or changes the gate. The `kind`
# binary comes from PATH; the node image is digest-pinned to the Kubernetes 1.36
# image published for the pinned kind release (v0.33.0, whose default is 1.37),
# so the API-server version is reproducible.
#
# The cluster is created fresh and deleted in a trap. It never adopts or deletes
# a pre-existing `hikyo-e2e` cluster: a parallel session might own it, and
# deleting something this script did not create is the one move that is never
# safe.
set -euo pipefail
lane=${1:-all}
case "$lane" in
	all | operator | chart | replacements) ;;
	*) echo "unknown k8s lane: $lane" >&2; exit 2 ;;
esac
"$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)/configure-docker-mirror.sh"

cd "$(git rev-parse --show-toplevel)"

CLUSTER=hikyo-e2e
# kindest/node for kind v0.33.0 (kubernetes-sigs/kind v0.33.0 release notes).
# Digest-pinned: the tag alone is not a stable identity for a given kind build.
NODE_IMAGE="kindest/node:v1.36.4@sha256:099e049362a1526b2db71494e1947aae99bd16290d7c895f2b7ea312e3cbfaed"

if ! command -v kind >/dev/null 2>&1; then
	echo "k8s-e2e: kind not found on PATH" >&2
	exit 1
fi

# Refuse to touch a cluster we did not create.
if kind get clusters 2>/dev/null | grep -qx "$CLUSTER"; then
	echo "k8s-e2e: a kind cluster named '$CLUSTER' already exists; refusing to reuse or delete it" >&2
	exit 1
fi

kubeconfig="$(mktemp -t hikyo-e2e-kubeconfig.XXXXXX)"
config="$(mktemp -t hikyo-e2e-kind.XXXXXX)"
image_root="$(mktemp -d -t hikyo-e2e-image.XXXXXX)"
created=false
# shellcheck source=scripts/ci/k8s-native-registry.sh
source ./scripts/ci/k8s-native-registry.sh
cleanup() {
	native_registry_cleanup
	if [ "$created" = true ]; then
		kind delete cluster --name "$CLUSTER" >/dev/null 2>&1 || true
	fi
	rm -f "$kubeconfig" "$config"
	rm -rf "$image_root"
}
trap cleanup EXIT HUP INT TERM

operator_suite() {
cat >"$config" <<'EOF'
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
nodes:
  - role: control-plane
EOF

echo "k8s-e2e: creating kind cluster '$CLUSTER' ($NODE_IMAGE)"
kind create cluster --name "$CLUSTER" --image "$NODE_IMAGE" \
	--config "$config" --kubeconfig "$kubeconfig" --wait 120s
created=true

export HIKYO_K8S_E2E_KUBECONFIG="$kubeconfig"
native_registry_setup "$CLUSTER"

echo "k8s-e2e: building local Hikyo server image"
CGO_ENABLED=0 GOOS=linux go build -trimpath -o "$image_root/hikyo" ./cmd/hikyo
cat >"$image_root/Dockerfile" <<'EOF'
FROM scratch
COPY --chown=65532:65532 hikyo /hikyo
USER 65532:65532
ENTRYPOINT ["/hikyo"]
EOF
export HIKYO_K8S_E2E_SERVER_IMAGE="hikyo-k8s-e2e:local"
docker build -q -t "$HIKYO_K8S_E2E_SERVER_IMAGE" "$image_root" >/dev/null
kind load docker-image --name "$CLUSTER" "$HIKYO_K8S_E2E_SERVER_IMAGE" >/dev/null

echo "k8s-e2e: running operator and server-probe kind e2e suite"
go test -count=1 -tags k8se2e -run 'TestK8sOperator' ./internal/isolation/ -timeout 25m

# Release the first cluster before chart-kind creates its separately named
# cluster. Two simultaneous control planes add memory pressure without adding
# coverage, and each runner owns only the cluster it created.
kind delete cluster --name "$CLUSTER" >/dev/null
created=false
}

if [[ "$lane" == operator || "$lane" == all ]]; then operator_suite; fi
if [[ "$lane" == operator ]]; then exit 0; fi

echo "k8s-e2e: building release-shaped UI binary for Helm readiness and authenticated doctor gate"
if [ "$(uname -s)" = Linux ]; then
	# This compatibility bridge runs inside the existing base-controlled job,
	# which predates setup-node/setup-helm for the chart gate. Install both
	# exact toolchains from pinned official archives before executing PR code.
	tool_dir="$image_root/tools"
	mkdir -p "$tool_dir"
	node_archive="$tool_dir/node.tar.xz"
	./scripts/ci/fetch-pinned-tool.sh node-linux-x64 "$node_archive"
	mkdir -p "$tool_dir/node"
	tar -xJf "$node_archive" -C "$tool_dir/node" --strip-components=1
	export PATH="$tool_dir/node/bin:$PATH"
	node --version

	helm_archive="$tool_dir/helm.tar.gz"
	./scripts/ci/fetch-pinned-tool.sh helm-linux-amd64 "$helm_archive"
	tar -xzf "$helm_archive" -C "$tool_dir"
	export PATH="$tool_dir/linux-amd64:$PATH"
fi
./scripts/ci/install-corepack.sh
./scripts/ci/build-spa.sh --verify
chart_suite() {
HIKYO_CHART_FIXTURE_OUTPUT="$image_root/chart-fixture" \
	HIKYO_CHART_FIXTURE_COMMIT="$(git rev-parse HEAD)" \
	go test -count=1 -run '^TestWriteChartFixture$' ./scripts/ci/chartfixture
chart_ldflags=$(cat "$image_root/chart-fixture/ldflags")
CGO_ENABLED=0 GOOS=linux go build -trimpath -tags ui \
	-ldflags "$chart_ldflags" \
	-o "$image_root/hikyo-ui" ./cmd/hikyo
HIKYO_CHART_KIND_BINARY="$image_root/hikyo-ui" \
	HIKYO_CHART_KIND_PUBLIC_DIR="$image_root/chart-fixture/public" ./scripts/ci/chart-kind.sh
}

if [[ "$lane" == chart || "$lane" == all ]]; then chart_suite; fi
if [[ "$lane" == chart ]]; then exit 0; fi

# Reuse the signed Linux fixture across sequential Docker and singleton chart
# replacement checks. chart-kind has already removed its owned cluster, so only
# one Kubernetes control plane is resident at any time.
export HIKYO_UNATTENDED_FIXTURE_OUTPUT="$image_root/unattended-fixture"
echo "k8s-e2e: building authenticated unattended replacement fixtures"
go test -count=1 -run '^TestWriteUnattendedContainerFixture$' ./scripts/ci/unattendedfixture
echo "k8s-e2e: checking actual Docker SQLite image replacements"
./scripts/ci/unattended-docker.sh
echo "k8s-e2e: checking operator commands inside admitted SQLite and PostgreSQL containers"
./scripts/ci/unattended-operator.sh sqlite
./scripts/ci/unattended-operator.sh postgres
echo "k8s-e2e: checking actual singleton Kubernetes PostgreSQL replacements"
./scripts/ci/unattended-kind.sh
