#!/bin/sh
set -eu

# Structured chart check: renders the operator chart across modes and asserts the
# RBAC rules, security contexts, container args and env EXACTLY, by parsing the
# rendered YAML per document (python3 + PyYAML) rather than substring-grepping —
# a substring check passes a chart whose verbs, resourceNames or env drifted.

if [ "$#" -gt 1 ]; then
	printf 'usage: %s [CHART]\n' "$0" >&2
	exit 2
fi

chart=${1:-chart/hikyo}
tmp=$(mktemp -d "${TMPDIR:-/tmp}/hikyo-chart-check.XXXXXX")
trap 'rm -rf "$tmp"' EXIT HUP INT TERM

if ! python3 -c 'import yaml' >/dev/null 2>&1; then
	printf 'Chart check: python3 with PyYAML is required\n' >&2
	exit 2
fi

fail() {
	printf 'Chart check: %s\n' "$1" >&2
	exit 1
}

render_mode() {
	name=$1
	shift
	helm lint "$chart" \
		--set database.existingSecret=fixture \
		--set rootKey.existingSecret=fixture-root-key \
		--set upgrade.existingClaim=fixture-upgrade-public \
		--set upgrade.stateExistingClaim=fixture-upgrade-state \
		--set externalOrigin=https://hikyo.example.com \
		--set 'network.trustedProxyCIDRs={10.42.0.0/16}' \
		--set operator.enabled=true \
		"$@" >/dev/null
	helm template fixture "$chart" \
		--set database.existingSecret=fixture \
		--set rootKey.existingSecret=fixture-root-key \
		--set upgrade.existingClaim=fixture-upgrade-public \
		--set upgrade.stateExistingClaim=fixture-upgrade-state \
		--set externalOrigin=https://hikyo.example.com \
		--set 'network.trustedProxyCIDRs={10.42.0.0/16}' \
		--set operator.enabled=true \
		"$@" >"$tmp/$name.yaml"
}

render_mode cluster-wide \
	--set 'operator.designatedServiceAccounts.ns-a={sa-a,sa-shared}' \
	--set 'operator.designatedServiceAccounts.ns-b={sa-b,sa-shared}'
# Helm --reuse-values replaces new chart defaults with the old coalesced map.
# Exercise that map shape, rather than merging an old values file into new defaults.
cp -R "$chart" "$tmp/legacy-chart"
python3 - "$tmp/legacy-chart/values.yaml" <<'PY'
import sys, yaml
from pathlib import Path
path = Path(sys.argv[1])
values = yaml.safe_load(path.read_text())
values.pop("networkPolicy", None)
path.write_text(yaml.safe_dump(values, sort_keys=False))
PY
current_chart=$chart
chart="$tmp/legacy-chart"
render_mode network-legacy-reused
chart=$current_chart
render_mode network-restricted \
	--set networkPolicy.ingress.restricted=true \
	--set-json 'networkPolicy.ingress.from=[{"namespaceSelector":{"matchLabels":{"kubernetes.io/metadata.name":"ingress-nginx"}},"podSelector":{"matchLabels":{"app.kubernetes.io/name":"ingress-nginx"}}}]' \
	--set networkPolicy.egress.restricted=true \
	--set-json 'networkPolicy.egress.datastore.to=[{"ipBlock":{"cidr":"10.20.0.15/32"}}]' \
	--set-json 'networkPolicy.egress.identityProviders.to=[{"ipBlock":{"cidr":"0.0.0.0/0","except":["10.0.0.0/8","169.254.0.0/16"]}}]' \
	--set-json 'networkPolicy.egress.extraRules=[{"to":[{"ipBlock":{"cidr":"192.0.2.10/32"}}],"ports":[{"protocol":"TCP","port":10250}]}]'
render_mode network-restricted-no-operator \
	--set operator.enabled=false \
	--set networkPolicy.ingress.restricted=true \
	--set-json 'networkPolicy.ingress.from=[{"ipBlock":{"cidr":"10.42.0.0/16"}}]'
render_mode network-example --values "$chart/examples/restricted-network.yaml"
render_mode network-operator-only --set networkPolicy.ingress.restricted=true
render_mode network-egress-only \
	--set networkPolicy.egress.restricted=true \
	--set-json 'networkPolicy.egress.datastore.to=[{"podSelector":{"matchExpressions":[{"key":"app","operator":"In","values":["postgres"]}]}}]' \
	--set-json 'networkPolicy.egress.extraRules=[{"to":[{"ipBlock":{"cidr":"2001:db8::/32"}}],"ports":[{"protocol":"TCP","port":8000,"endPort":8010},{"protocol":"TCP","port":"smtp"}]}]'
if render_mode network-no-peers --set operator.enabled=false \
	--set networkPolicy.ingress.restricted=true >/dev/null 2>&1; then
	fail 'restricted ingress accepted no peers with the operator disabled'
fi

python3 - "$tmp/cluster-wide.yaml" "$tmp/network-restricted.yaml" "$tmp/network-restricted-no-operator.yaml" "$tmp/network-operator-only.yaml" "$tmp/network-egress-only.yaml" "$tmp/network-legacy-reused.yaml" <<'PY' || exit 1
import sys, yaml

def policy(path):
    with open(path) as stream:
        docs = [doc for doc in yaml.safe_load_all(stream) if doc and doc.get("kind") == "NetworkPolicy"]
    assert len(docs) == 1, f"{path}: expected exactly one NetworkPolicy, found {len(docs)}"
    assert docs[0]["metadata"]["name"] == "fixture-hikyo-server"
    spec = docs[0]["spec"]
    assert spec["podSelector"] == {"matchLabels": {"app.kubernetes.io/name": "hikyo", "app.kubernetes.io/instance": "fixture"}}
    return spec

APP_PORT = [{"protocol": "TCP", "port": 8080}]
OPERATOR = {"podSelector": {"matchLabels": {"app.kubernetes.io/name": "hikyo-operator", "app.kubernetes.io/instance": "fixture"}}}
INGRESS_CONTROLLER = {
    "namespaceSelector": {"matchLabels": {"kubernetes.io/metadata.name": "ingress-nginx"}},
    "podSelector": {"matchLabels": {"app.kubernetes.io/name": "ingress-nginx"}},
}
DNS = {
    "to": [{
        "namespaceSelector": {"matchLabels": {"kubernetes.io/metadata.name": "kube-system"}},
        "podSelector": {"matchLabels": {"k8s-app": "kube-dns"}},
    }],
    "ports": [{"protocol": "UDP", "port": 53}, {"protocol": "TCP", "port": 53}],
}

legacy = policy(sys.argv[1])
assert legacy["policyTypes"] == ["Ingress"], "default must keep the ingress-only policy"
assert legacy["ingress"] == [{"ports": APP_PORT}], "default must keep the legacy port 8080 rule"
assert "egress" not in legacy, "default must not limit egress"
assert policy(sys.argv[6]) == legacy, "reused pre-networkPolicy defaults must preserve legacy behavior"

restricted = policy(sys.argv[2])
assert restricted["policyTypes"] == ["Ingress", "Egress"]
assert restricted["ingress"] == [{"ports": APP_PORT, "from": [INGRESS_CONTROLLER, OPERATOR]}], \
    f"restricted ingress = {restricted['ingress']}"
assert restricted["egress"] == [
    DNS,
    {"to": [{"ipBlock": {"cidr": "10.20.0.15/32"}}], "ports": [{"protocol": "TCP", "port": 5432}]},
    {"to": [{"ipBlock": {"cidr": "0.0.0.0/0", "except": ["10.0.0.0/8", "169.254.0.0/16"]}}],
     "ports": [{"protocol": "TCP", "port": 443}]},
    {"to": [{"ipBlock": {"cidr": "192.0.2.10/32"}}], "ports": [{"protocol": "TCP", "port": 10250}]},
], f"restricted egress = {restricted['egress']}"

no_operator = policy(sys.argv[3])
assert no_operator["policyTypes"] == ["Ingress"]
assert no_operator["ingress"] == [{"ports": APP_PORT, "from": [{"ipBlock": {"cidr": "10.42.0.0/16"}}]}], \
    "a disabled operator must not add an operator peer"

operator_only = policy(sys.argv[4])
assert operator_only["ingress"] == [{"ports": APP_PORT, "from": [OPERATOR]}]
assert operator_only["policyTypes"] == ["Ingress"]

egress_only = policy(sys.argv[5])
assert egress_only["ingress"] == [{"ports": APP_PORT}]
assert egress_only["policyTypes"] == ["Ingress", "Egress"]
assert egress_only["egress"][-1] == {
    "to": [{"ipBlock": {"cidr": "2001:db8::/32"}}],
    "ports": [{"protocol": "TCP", "port": 8000, "endPort": 8010}, {"protocol": "TCP", "port": "smtp"}],
}
PY

for invalid_policy in \
	'networkPolicy.ingress={"restricted":true,"from":[],"allowOperator":false}' \
	'networkPolicy.egress.restricted=true' \
	'networkPolicy.ingress.from=[{"ipBlock":{"cidr":"10.0.0.0/8"},"podSelector":{}}]' \
	'networkPolicy.ingress.from=[{}]' \
	'networkPolicy.egress.datastore.ports=[{"protocol":"ICMP","port":5432}]' \
	'networkPolicy.egress.extraRules=[{}]' \
	'networkPolicy.egress.extraRules=[{"to":[]}]' \
	'networkPolicy.egress.extraRules=[{"ports":[]}]' \
	'networkPolicy.egress.extraRules=[{"to":[],"ports":[{"protocol":"TCP","port":443}]}]' \
	'networkPolicy.egress.extraRules=[{"to":[{"podSelector":{}}],"ports":[]}]' \
	'networkPolicy.egress.collector={"to":[{"podSelector":{}}],"ports":[]}' \
	'networkPolicy.egress.datastore.ports=[{"protocol":"TCP"}]' \
	'networkPolicy.egress.datastore.ports=[{"protocol":"TCP","port":"5432"}]' \
	'networkPolicy.egress.datastore.ports=[{"protocol":"TCP","port":"postgres","endPort":5500}]' \
	'networkPolicy.egress.datastore.ports=[{"protocol":"TCP","port":5432,"endPort":5400}]' \
	'networkPolicy.ingress.from=[{"podSelector":{"matchExpressions":[{"key":"app","operator":"In"}]}}]' \
	'networkPolicy.ingress.from=[{"podSelector":{"matchExpressions":[{"key":"app","operator":"Exists","values":["x"]}]}}]' \
	'networkPolicy.egress.allowAll=true'; do
	if render_mode invalid-network-policy --set-json "$invalid_policy" >/dev/null 2>&1; then
		fail "chart accepted invalid network policy: $invalid_policy"
	fi
done

render_mode namespaced \
	--set 'operator.namespaces={ns-a,ns-b}' \
	--set 'operator.designatedServiceAccounts.ns-a={sa-a,sa-shared}' \
	--set 'operator.designatedServiceAccounts.ns-b={sa-b}'
render_mode no-rollouts --set operator.triggerRollouts=false
render_mode no-status-reporting --set operator.statusReporting=false
if render_mode invalid-status-reporting --set-string operator.statusReporting=yes >/dev/null 2>&1; then
	fail "chart accepted a non-boolean operator.statusReporting"
fi
render_mode storage-monitoring --namespace database-app \
	--set database.storageMonitoring.enabled=true \
	--set database.storageMonitoring.kubeletURL=https://192.0.2.10:10250 \
	--set database.storageMonitoring.node=database-node \
	--set database.storageMonitoring.pvc=postgres-data
render_mode storage-monitoring-other-namespace --namespace database-app \
	--set database.storageMonitoring.enabled=true \
	--set database.storageMonitoring.kubeletURL=https://192.0.2.10:10250 \
	--set database.storageMonitoring.node=database-node \
	--set database.storageMonitoring.namespace=database \
	--set database.storageMonitoring.pvc=postgres-data

python3 - "$tmp/storage-monitoring.yaml" "$tmp/storage-monitoring-other-namespace.yaml" "$tmp/cluster-wide.yaml" <<'PY' || exit 1
import sys, yaml

for path, expected_namespace in zip(sys.argv[1:3], ["database-app", "database"]):
    with open(path) as stream:
        docs = [doc for doc in yaml.safe_load_all(stream) if doc]
    def named(kind, name):
        return next(doc for doc in docs if doc["kind"] == kind and doc["metadata"]["name"] == name)
    account = "fixture-hikyo-storage"
    cluster_name = "database-app-" + account
    assert named("ClusterRole", cluster_name)["rules"] == [{
        "apiGroups": [""], "resources": ["nodes/stats"],
        "resourceNames": ["database-node"], "verbs": ["get"],
    }], "storage permission must remain node-scoped and read-only"
    binding = named("ClusterRoleBinding", cluster_name)
    assert binding["roleRef"]["name"] == cluster_name
    assert binding["subjects"] == [{"kind": "ServiceAccount", "name": account, "namespace": "database-app"}]
    assert named("ServiceAccount", account)["automountServiceAccountToken"] is False
    pod = named("Deployment", "fixture-hikyo")["spec"]["template"]["spec"]
    assert pod["serviceAccountName"] == account
    assert pod["automountServiceAccountToken"] is False
    server = pod["containers"][0]
    env = {item["name"]: item.get("value") for item in server["env"]}
    assert {key: value for key, value in env.items() if key.startswith("HIKYO_PG_STORAGE_")} == {
        "HIKYO_PG_STORAGE_KUBELET_URL": "https://192.0.2.10:10250",
        "HIKYO_PG_STORAGE_NODE": "database-node",
        "HIKYO_PG_STORAGE_NAMESPACE": expected_namespace,
        "HIKYO_PG_STORAGE_PVC": "postgres-data",
    }
    token_path = "/var/run/secrets/kubernetes.io/serviceaccount"
    assert [mount for mount in server["volumeMounts"] if mount["mountPath"] == token_path] == [
        {"name": "storage-api-token", "mountPath": token_path, "readOnly": True}
    ]
    volume = next(volume for volume in pod["volumes"] if volume["name"] == "storage-api-token")
    assert volume["projected"]["defaultMode"] == 0o440
    assert volume["projected"]["sources"][0] == {"serviceAccountToken": {"path": "token", "expirationSeconds": 3600}}
    for container in pod.get("initContainers", []) + pod["containers"][1:]:
        assert not any(mount["mountPath"] == token_path for mount in container.get("volumeMounts", []))
with open(sys.argv[3]) as stream:
    docs = [doc for doc in yaml.safe_load_all(stream) if doc]
assert not any(doc["metadata"]["name"].endswith("-storage") for doc in docs), "disabled mode must not grant storage access"
PY

for override in \
	database.storageMonitoring.kubeletURL= \
	database.storageMonitoring.kubeletURL=http://192.0.2.10:10250 \
	database.storageMonitoring.kubeletURL=https://192.0.2.10:70000 \
	database.storageMonitoring.node= \
	database.storageMonitoring.pvc= \
	database.storageMonitoring.namespace=invalid_namespace \
	database.storageMonitoring.enabled=false; do
	if render_mode invalid-storage \
		--set database.storageMonitoring.enabled=true \
		--set database.storageMonitoring.kubeletURL=https://192.0.2.10:10250 \
		--set database.storageMonitoring.node=database-node \
		--set database.storageMonitoring.pvc=postgres-data \
		--set "$override" >/dev/null 2>&1; then
		fail "chart accepted invalid storage monitoring: $override"
	fi
done
render_mode native-secrets --set operator.nativeSecretTypes=true
render_mode native-secrets-namespaced --set operator.nativeSecretTypes=true --set 'operator.namespaces={ns-a,ns-b}'
render_mode native-tls \
	--set 'network.trustedProxyCIDRs={}' \
	--set tls.existingSecret=fixture-tls
render_mode mcp-enabled \
	--set mcp.enabled=true \
	--set mcp.writeEnabled=true \
	--set 'mcp.allowedOrigins={https://assistant.example.com,http://localhost:6274}'
render_mode populated-upgrade \
	--set upgrade.evidence=true \
	--set upgrade.legacyWritersStopped=true \
	--set-string upgrade.targetManifestSHA256=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
render_mode keyless-admission \
	--set releaseTrust.admissionPolicy.enabled=true \
	--set releaseTrust.admissionPolicy.mode=keyless

python3 - "$tmp/keyless-admission.yaml" "$chart/Chart.yaml" <<'PY' || exit 1
import sys, yaml

with open(sys.argv[1]) as stream:
    policies = [doc for doc in yaml.safe_load_all(stream) if doc and doc.get("kind") == "ClusterPolicy"]
with open(sys.argv[2]) as stream:
    version = yaml.safe_load(stream)["appVersion"]
assert len(policies) == 1, "expected exactly one signature admission policy"
spec = policies[0]["spec"]
assert spec["validationFailureAction"] == "Enforce", "signature admission must enforce"
rules = spec["rules"]
assert len(rules) == 1, "unexpected signature admission rules"
verification = rules[0]["verifyImages"]
assert len(verification) == 1, "unexpected image verification entries"
assert verification[0]["required"] is True and verification[0]["verifyDigest"] is True
assert verification[0]["attestors"] == [{"entries": [{"keyless": {
    "issuer": "https://token.actions.githubusercontent.com",
    "subject": f"https://github.com/Hikyo-Org/Hikyo/.github/workflows/release.yml@refs/tags/v{version}",
    "rekor": {"url": "https://rekor.sigstore.dev"},
}}]}], "keyless admission must require exact workflow/tag identity and transparency proof"
PY

python3 - "$tmp/cluster-wide.yaml" "$tmp/namespaced.yaml" "$tmp/no-rollouts.yaml" "$tmp/native-tls.yaml" "$tmp/mcp-enabled.yaml" "$tmp/native-secrets.yaml" "$tmp/native-secrets-namespaced.yaml" "$tmp/no-status-reporting.yaml" <<'PY' || exit 1
import sys, yaml

cluster_wide, namespaced, no_rollouts, native_tls, mcp_enabled = sys.argv[1], sys.argv[2], sys.argv[3], sys.argv[4], sys.argv[5]

def load(path):
    with open(path) as f:
        return [d for d in yaml.safe_load_all(f) if d]

def fail(msg):
    print(f"Chart check: {msg}", file=sys.stderr)
    sys.exit(1)

def by(docs, kind, name=None, namespace=None):
    out = []
    for d in docs:
        if d.get("kind") != kind:
            continue
        m = d.get("metadata", {})
        if name is not None and m.get("name") != name:
            continue
        if namespace is not None and m.get("namespace") != namespace:
            continue
        out.append(d)
    return out

def one(docs, kind, name=None, namespace=None):
    m = by(docs, kind, name, namespace)
    if len(m) != 1:
        fail(f"expected exactly one {kind} name={name} ns={namespace}, found {len(m)}")
    return m[0]

OP = "fixture-hikyo-operator"

# Exact rule model: normalize each rendered rule to a canonical, order-independent
# tuple, then compare the WHOLE rule set of every operator (Cluster)Role to an
# expected list per mode. A set comparison — not per-rule spot checks — is what
# catches a stray rule, a widened verb, or a dropped restriction; nothing may be
# present that is not expected, and nothing expected may be missing.
def norm(r):
    return (
        tuple(sorted(r.get("apiGroups", []))),
        tuple(sorted(r.get("resources", []))),
        tuple(sorted(r.get("verbs", []))),
        tuple(sorted(r.get("resourceNames", []))),
    )

def rule(groups, resources, verbs, names=()):
    return (tuple(sorted(groups)), tuple(sorted(resources)), tuple(sorted(verbs)), tuple(sorted(names)))

def expect_rules(rules, expected, where):
    got = sorted(norm(r) for r in rules)
    want = sorted(expected)
    if got != want:
        missing = [r for r in want if r not in got]
        extra = [r for r in got if r not in want]
        fail(f"{where}: RBAC rule set mismatch; missing={missing} extra={extra}")

# Rule building blocks (the operator's full ADR verb surface, § 0.10).
INSTANCES = rule(["hikyo.dev"], ["hikyoinstances"], ["get", "list", "watch"])
CRD = rule(["apiextensions.k8s.io"], ["customresourcedefinitions"], ["get"],
           ["hikyoinstances.hikyo.dev", "hikyosecrets.hikyo.dev"])
HIKYOSECRETS = rule(["hikyo.dev"], ["hikyosecrets"], ["get", "list", "watch", "patch"])
STATUS = rule(["hikyo.dev"], ["hikyosecrets/status"], ["update", "patch"])
FINALIZERS = rule(["hikyo.dev"], ["hikyosecrets/finalizers"], ["update"])
EVENTS = rule([""], ["events"], ["create", "patch"])
SECRETS = rule([""], ["secrets"], ["get", "create", "update", "patch"])
NATIVE_SECRETS = rule([""], ["secrets"], ["get", "create", "update", "patch", "delete"])
WORKLOAD = rule(["apps"], ["deployments", "statefulsets", "daemonsets"], ["get", "list", "watch", "patch"])
SERVICEACCOUNTS = rule([""], ["serviceaccounts"], ["get"])
# Status reporting's cluster id: get on exactly the kube-system Namespace.
CLUSTER_ID = rule([""], ["namespaces"], ["get"], ["kube-system"])

# Cluster-scoped reads that always live on the ClusterRole (status reporting on,
# the default).
CLUSTER_READS = [INSTANCES, CRD, CLUSTER_ID]
# Per-CR converge rules; native mode alone adds Secret delete (never list/watch).
CONVERGE = [HIKYOSECRETS, STATUS, FINALIZERS, EVENTS, SECRETS, SERVICEACCOUNTS]

def assert_rbac_inventory(docs, expected, mode):
    # Closure over WHICH RBAC objects exist, not only their rules: a brand-new
    # stray Role/ClusterRole (e.g. a rogue secrets list/watch grant under an
    # unexpected name) passes every per-role rule check because nothing looks at it.
    # Compare the full (kind, name, namespace) inventory to the expected set.
    got = set()
    for d in docs:
        if d.get("kind") in ("Role", "ClusterRole"):
            m = d.get("metadata", {})
            got.add((d["kind"], m.get("name"), m.get("namespace")))
    want = set(expected)
    if got != want:
        fail(f"{mode}: RBAC object inventory mismatch; missing={sorted(want - got)} extra={sorted(got - want)}")

def assert_leader_election(docs, mode):
    le = one(docs, "Role", f"{OP}-leader-election", "default")
    expect_rules(le["rules"], [
        rule(["coordination.k8s.io"], ["leases"], ["get", "create", "update"]),
    ], f"{mode} leader-election Role")

def assert_token_role(docs, ns, want_names):
    role = one(docs, "Role", f"{OP}-token", ns)
    rules = role["rules"]
    if len(rules) != 1:
        fail(f"token Role {ns}: expected exactly one rule, got {len(rules)}")
    r = rules[0]
    if r.get("resources") != ["serviceaccounts/token"] or r.get("verbs") != ["create"]:
        fail(f"token Role {ns}: rule = {r}")
    if sorted(r.get("resourceNames", [])) != sorted(want_names):
        fail(f"token Role {ns}: resourceNames = {r.get('resourceNames')}, want {want_names}")
    # Bound to the operator SA in the release namespace.
    rb = one(docs, "RoleBinding", f"{OP}-token", ns)
    subj = rb["subjects"][0]
    if subj["namespace"] != "default" or subj["name"] != OP:
        fail(f"token RoleBinding {ns}: subject = {subj}")

def assert_hardened(docs, mode):
    deploys = by(docs, "Deployment")
    if len(deploys) != 2:
        fail(f"{mode}: expected 2 Deployments, got {len(deploys)}")
    op = None
    for d in deploys:
        pod = d["spec"]["template"]["spec"]
        psc = pod.get("securityContext", {})
        if not psc.get("runAsNonRoot"):
            fail(f"{mode}: a pod securityContext is not runAsNonRoot")
        if psc.get("seccompProfile", {}).get("type") != "RuntimeDefault":
            fail(f"{mode}: a pod is missing seccompProfile RuntimeDefault")
        c = pod["containers"][0]
        csc = c.get("securityContext", {})
        if not csc.get("readOnlyRootFilesystem"):
            fail(f"{mode}: a container is not readOnlyRootFilesystem")
        if csc.get("allowPrivilegeEscalation") is not False:
            fail(f"{mode}: a container allows privilege escalation")
        if csc.get("capabilities", {}).get("drop") != ["ALL"]:
            fail(f"{mode}: a container does not drop ALL capabilities")
        if c["name"] == "operator":
            op = c
    if op is None:
        fail(f"{mode}: no operator container")
    if op.get("args") != ["operator"]:
        fail(f"{mode}: operator args = {op.get('args')}, want [operator]")
    assert_env_allowlist(op, mode)
    env = {e["name"]: e.get("value") for e in op.get("env", [])}
    expected_native = "true" if mode.startswith("native-secrets") else "false"
    if env.get("HIKYO_OPERATOR_NATIVE_SECRET_TYPES") != expected_native:
        fail(f"{mode}: native Secret type runtime gate differs from RBAC")
    expected_reporting = "false" if mode == "no-status-reporting" else "true"
    if env.get("HIKYO_OPERATOR_STATUS_REPORTING") != expected_reporting:
        fail(f"{mode}: status reporting runtime gate differs from RBAC")
    return op

def assert_server_network(docs, mode, tls):
    server = None
    deployment = None
    for d in by(docs, "Deployment"):
        for c in d["spec"]["template"]["spec"]["containers"]:
            if c["name"] == "server":
                deployment, server = d, c
    if server is None:
        fail(f"{mode}: no server container")
    want_args = [
        "server",
        "--listen=0.0.0.0:8080",
        "--operational-listen=0.0.0.0:8081",
        "--root-key-file=/run/hikyo-root-key/root-key",
    ]
    if tls:
        want_args += ["--tls-cert-file=/run/hikyo-tls/tls.crt", "--tls-key-file=/run/hikyo-tls/tls.key"]
    if server.get("args") != want_args:
        fail(f"{mode}: server args = {server.get('args')}, want {want_args}")
    ports = {p["name"]: p["containerPort"] for p in server.get("ports", [])}
    if ports != {"http": 8080, "ops": 8081}:
        fail(f"{mode}: server ports = {ports}")
    liveness = server.get("livenessProbe", {})
    if liveness != {
        "httpGet": {"path": "/healthz", "port": "ops"},
        "initialDelaySeconds": 5,
        "periodSeconds": 10,
        "failureThreshold": 3,
    }:
        fail(f"{mode}: liveness probe = {liveness}")
    readiness = server.get("readinessProbe", {})
    if readiness != {
        "httpGet": {"path": "/readyz", "port": "ops"},
        "periodSeconds": 5,
        "failureThreshold": 3,
    }:
        fail(f"{mode}: readiness probe = {readiness}")
    startup = server.get("startupProbe", {})
    if startup != {
        "httpGet": {"path": "/healthz", "port": "ops"},
        "periodSeconds": 5,
        "failureThreshold": 30,
    }:
        fail(f"{mode}: startup probe = {startup}")
    env_names = {e["name"] for e in server.get("env", [])}
    env = {e["name"]: e.get("value") for e in server.get("env", [])}
    for name, path in {
        "HIKYO_ROOT_KEY_FILE": "/run/hikyo-root-key/root-key",
        "HIKYO_UPGRADE_BUNDLE": "/run/hikyo-upgrade/bundle",
        "HIKYO_UPGRADE_OPERATOR_PUBLIC_KEY": "/run/hikyo-upgrade/operator.pub",
        "HIKYO_UPGRADE_STATE_DIR": "/var/lib/hikyo-upgrade/operator-custody",
    }.items():
        if env.get(name) != path:
            fail(f"{mode}: mandatory public upgrade input {name} differs")
    if deployment["spec"].get("strategy") != {"type": "Recreate"}:
        fail(f"{mode}: upgrade strategy must retain full-stop default")
    if "HIKYO_UPGRADE_EVIDENCE" in env_names or "HIKYO_UPGRADE_BACKUP" in env_names:
        fail(f"{mode}: fresh/restart fixture unexpectedly requires populated evidence")
    if "HIKYO_EXTERNAL_ORIGIN" not in env_names or "HIKYO_ROOT_KEY" in env_names:
        fail(f"{mode}: server origin/root-key env boundary = {env_names}")
    if ("HIKYO_TRUSTED_PROXY_CIDRS" in env_names) == tls:
        fail(f"{mode}: trusted-proxy env presence does not match transport mode: {env_names}")
    mounts = {m["name"]: m for m in server.get("volumeMounts", [])}
    if mounts.get("root-key", {}).get("mountPath") != "/run/hikyo-root-key" or not mounts["root-key"].get("readOnly"):
        fail(f"{mode}: staged root-key mount = {mounts.get('root-key')}")
    if mounts.get("tmp", {}).get("mountPath") != "/tmp":
        fail(f"{mode}: writable tmp mount = {mounts.get('tmp')}")
    pod = deployment["spec"]["template"]["spec"]
    volumes = {v["name"]: v for v in pod.get("volumes", [])}
    if mounts.get("upgrade-public") != {"name": "upgrade-public", "mountPath": "/run/hikyo-upgrade", "readOnly": True}:
        fail(f"{mode}: public upgrade artifacts must mount read-only")
    if mounts.get("upgrade-state") != {"name": "upgrade-state", "mountPath": "/var/lib/hikyo-upgrade"}:
        fail(f"{mode}: installation state must mount separately writable")
    if volumes.get("upgrade-public", {}).get("persistentVolumeClaim") != {"claimName": "fixture-upgrade-public", "readOnly": True}:
        fail(f"{mode}: public upgrade PVC differs")
    if volumes.get("upgrade-state", {}).get("persistentVolumeClaim") != {"claimName": "fixture-upgrade-state"}:
        fail(f"{mode}: installation state must survive pod replacement")
    root_source = volumes.get("root-key-source", {}).get("secret", {})
    if root_source.get("secretName") != "fixture-root-key" or root_source.get("defaultMode") != 0o400:
        fail(f"{mode}: root-key source volume = {root_source}")
    if root_source.get("items") != [{"key": "root-key", "path": "root-key"}]:
        fail(f"{mode}: root-key source item = {root_source.get('items')}")
    if volumes.get("root-key", {}).get("emptyDir") != {"medium": "Memory", "sizeLimit": "64Ki"}:
        fail(f"{mode}: staged root-key emptyDir = {volumes.get('root-key')}")
    if volumes.get("tmp", {}).get("emptyDir") != {}:
        fail(f"{mode}: writable tmp emptyDir = {volumes.get('tmp')}")
    if pod.get("securityContext", {}).get("fsGroup") != 65532:
        fail(f"{mode}: Secret sources are not readable through fsGroup")
    if pod.get("securityContext", {}).get("fsGroupChangePolicy") != "OnRootMismatch":
        fail(f"{mode}: recursive fsGroup changes can invalidate private installation custody")
    root_init = {c["name"]: c for c in pod.get("initContainers", [])}.get("root-key-stage", {})
    if root_init.get("args") != ["__hikyo-stage-root-key"]:
        fail(f"{mode}: root-key staging init args = {root_init.get('args')}")
    if tls:
        if mounts.get("tls", {}).get("mountPath") != "/run/hikyo-tls" or not mounts["tls"].get("readOnly"):
            fail(f"{mode}: TLS mount = {mounts.get('tls')}")
        secret = volumes.get("tls-source", {}).get("secret", {})
        if secret.get("secretName") != "fixture-tls" or secret.get("defaultMode") != 0o400:
            fail(f"{mode}: TLS volume = {secret}")
        if volumes.get("tls", {}).get("emptyDir") != {"medium": "Memory", "sizeLimit": "1Mi"}:
            fail(f"{mode}: staged TLS emptyDir = {volumes.get('tls')}")
        init = {c["name"]: c for c in pod.get("initContainers", [])}.get("tls-stage", {})
        if init.get("args") != ["__hikyo-stage-tls", "--once"]:
            fail(f"{mode}: TLS staging init args = {init.get('args')}")
        watcher = None
        for c in pod.get("containers", []):
            if c.get("name") == "tls-stage-watch":
                watcher = c
        if watcher is None or watcher.get("args") != ["__hikyo-stage-tls"]:
            fail(f"{mode}: TLS staging watcher missing or misconfigured")
        tls_resources = {
            "requests": {"cpu": "5m", "memory": "16Mi"},
            "limits": {"cpu": "50m", "memory": "128Mi"},
        }
        if init.get("resources") != tls_resources or watcher.get("resources") != tls_resources:
            fail(f"{mode}: TLS helpers lost the measured no-swap startup budget")

# The operator container's env is an EXACT allowlist: only the operator's own
# scoping/config vars, never database or listener config. Set equality catches
# both an extra variable (leak) and a missing one (drift).
ALLOWED_ENV = {
    "HIKYO_OPERATOR_NAMESPACES",
    "HIKYO_OPERATOR_TRIGGER_ROLLOUTS",
    "HIKYO_OPERATOR_NATIVE_SECRET_TYPES",
    "HIKYO_OPERATOR_STATUS_REPORTING",
    "HIKYO_OPERATOR_NAMESPACE",
    "POD_NAMESPACE",
}

def assert_env_allowlist(op, mode):
    names = [e["name"] for e in op.get("env", [])]
    if len(names) != len(set(names)):
        fail(f"{mode}: duplicate operator env names: {names}")
    if set(names) != ALLOWED_ENV:
        fail(f"{mode}: operator env = {sorted(names)}, want exactly {sorted(ALLOWED_ENV)}")

# ---- cluster-wide ----
# The single ClusterRole carries cluster reads + all converge rules + workload.
cw = load(cluster_wide)
assert_rbac_inventory(cw, [
    ("ClusterRole", OP, None),
    ("Role", f"{OP}-token", "ns-a"),
    ("Role", f"{OP}-token", "ns-b"),
    ("Role", f"{OP}-leader-election", "default"),
], "cluster-wide")
cr = one(cw, "ClusterRole", OP)
expect_rules(cr["rules"], CLUSTER_READS + CONVERGE + [WORKLOAD], "cluster-wide ClusterRole")
# TokenRequest is per-namespace even under cluster-wide watch.
assert_token_role(cw, "ns-a", ["sa-a", "sa-shared"])
assert_token_role(cw, "ns-b", ["sa-b", "sa-shared"])
# No stamp-root Role in cluster-wide mode (the ClusterRole covers Secrets).
if by(cw, "Role", f"{OP}-stamp-root"):
    fail("cluster-wide: unexpected stamp-root Role (ClusterRole already covers Secrets)")
assert_leader_election(cw, "cluster-wide")
assert_hardened(cw, "cluster-wide")
assert_server_network(cw, "cluster-wide", False)

# ---- namespaced ----
# The ClusterRole is cluster-scoped reads ONLY; each per-namespace Role carries the
# converge rules + workload (no cluster reads, no token rule).
ns = load(namespaced)
assert_rbac_inventory(ns, [
    ("ClusterRole", OP, None),
    ("Role", OP, "ns-a"),
    ("Role", OP, "ns-b"),
    ("Role", f"{OP}-token", "ns-a"),
    ("Role", f"{OP}-token", "ns-b"),
    ("Role", f"{OP}-stamp-root", "default"),
    ("Role", f"{OP}-leader-election", "default"),
], "namespaced")
cr = one(ns, "ClusterRole", OP)
expect_rules(cr["rules"], CLUSTER_READS, "namespaced ClusterRole")
for n in ("ns-a", "ns-b"):
    role = one(ns, "Role", OP, n)
    expect_rules(role["rules"], CONVERGE + [WORKLOAD], f"namespaced Role {n}")
assert_token_role(ns, "ns-a", ["sa-a", "sa-shared"])
assert_token_role(ns, "ns-b", ["sa-b"])
# Stamp-root Role lives in the release namespace: name-restricted get/update on the
# fixed stamp-root Secret + an unrestricted create, and NOTHING else.
sr = one(ns, "Role", f"{OP}-stamp-root", "default")
expect_rules(sr["rules"], [
    rule([""], ["secrets"], ["get", "update"], ["hikyo-operator-stamp-root"]),
    rule([""], ["secrets"], ["create"]),
], "stamp-root Role")
assert_leader_election(ns, "namespaced")
op = assert_hardened(ns, "namespaced")
env = {e["name"]: e.get("value") for e in op.get("env", [])}
if env.get("HIKYO_OPERATOR_NAMESPACES") != "ns-a,ns-b":
    fail(f"operator watch env = {env.get('HIKYO_OPERATOR_NAMESPACES')}, want ns-a,ns-b")

# ---- no-rollouts ----
# triggerRollouts=false drops the workload rule ENTIRELY and nothing else changes.
nr = load(no_rollouts)
assert_rbac_inventory(nr, [
    ("ClusterRole", OP, None),
    ("Role", f"{OP}-leader-election", "default"),
], "no-rollouts")
cr = one(nr, "ClusterRole", OP)
expect_rules(cr["rules"], CLUSTER_READS + CONVERGE, "no-rollouts ClusterRole")
assert_leader_election(nr, "no-rollouts")
assert_hardened(nr, "no-rollouts")
assert_server_network(nr, "no-rollouts", False)

# ---- no-status-reporting ----
# statusReporting=false drops the kube-system Namespace get and nothing else.
nsr = load(sys.argv[8])
assert_rbac_inventory(nsr, [
    ("ClusterRole", OP, None),
    ("Role", f"{OP}-leader-election", "default"),
], "no-status-reporting")
expect_rules(one(nsr, "ClusterRole", OP)["rules"], [INSTANCES, CRD] + CONVERGE + [WORKLOAD], "no-status-reporting ClusterRole")
assert_hardened(nsr, "no-status-reporting")

native_converge = [r for r in CONVERGE if r != SECRETS] + [NATIVE_SECRETS]
nt = load(sys.argv[6])
expect_rules(one(nt, "ClusterRole", OP)["rules"], CLUSTER_READS + native_converge + [WORKLOAD], "native-secrets ClusterRole")
assert_hardened(nt, "native-secrets")
ntns = load(sys.argv[7])
expect_rules(one(ntns, "ClusterRole", OP)["rules"], CLUSTER_READS, "native-secrets-namespaced ClusterRole")
for n in ("ns-a", "ns-b"):
    expect_rules(one(ntns, "Role", OP, n)["rules"], native_converge + [WORKLOAD], f"native-secrets-namespaced Role {n}")
assert_hardened(ntns, "native-secrets-namespaced")

tls_docs = load(native_tls)
assert_hardened(tls_docs, "native-tls")
assert_server_network(tls_docs, "native-tls", True)

mcp_docs = load(mcp_enabled)
assert_hardened(mcp_docs, "mcp-enabled")
assert_server_network(mcp_docs, "mcp-enabled", False)
mcp_server = next(c for d in by(mcp_docs, "Deployment") for c in d["spec"]["template"]["spec"]["containers"] if c["name"] == "server")
mcp_env = {e["name"]: e.get("value") for e in mcp_server.get("env", [])}
if mcp_env.get("HIKYO_MCP_ENABLED") != "true":
    fail(f"mcp-enabled: HIKYO_MCP_ENABLED = {mcp_env.get('HIKYO_MCP_ENABLED')}")
if mcp_env.get("HIKYO_MCP_ALLOWED_ORIGINS") != "https://assistant.example.com,http://localhost:6274":
    fail(f"mcp-enabled: HIKYO_MCP_ALLOWED_ORIGINS = {mcp_env.get('HIKYO_MCP_ALLOWED_ORIGINS')}")
if mcp_env.get("HIKYO_MCP_WRITE_ENABLED") != "true":
    fail(f"mcp-enabled: HIKYO_MCP_WRITE_ENABLED = {mcp_env.get('HIKYO_MCP_WRITE_ENABLED')}")
for mode_name, docs in (("cluster-wide", load(cluster_wide)), ("namespaced", load(namespaced))):
    server = next(c for d in by(docs, "Deployment") for c in d["spec"]["template"]["spec"]["containers"] if c["name"] == "server")
    env_names = {e["name"] for e in server.get("env", [])}
    if env_names & {"HIKYO_MCP_ENABLED", "HIKYO_MCP_WRITE_ENABLED", "HIKYO_MCP_ALLOWED_ORIGINS"}:
        fail(f"{mode_name}: MCP env present while mcp.enabled is false")

print("Chart check: every RBAC rule set, TokenRequest scope, stamp-root grant, cluster-id read, hardening, MCP config, args and the exact env allowlist asserted")
PY

python3 - "$tmp/populated-upgrade.yaml" <<'PY'
import sys, yaml
with open(sys.argv[1]) as source:
    documents = list(yaml.safe_load_all(source))
deployment = next(d for d in documents if d and d.get("kind") == "Deployment" and d["metadata"]["name"] == "fixture-hikyo")
server = next(c for c in deployment["spec"]["template"]["spec"]["containers"] if c["name"] == "server")
env = {e["name"]: e.get("value") for e in server["env"]}
expected = {
    "HIKYO_UPGRADE_EVIDENCE": "/run/hikyo-upgrade/evidence",
    "HIKYO_UPGRADE_BACKUP": "/run/hikyo-upgrade/backup.age",
    "HIKYO_UPGRADE_TARGET_MANIFEST": "a" * 64,
    "HIKYO_UPGRADE_LEGACY_WRITERS_STOPPED": "true",
}
for name, value in expected.items():
    if env.get(name) != value:
        raise SystemExit(f"Chart check: populated upgrade {name} differs")
PY

python3 - "$tmp" <<'PY'
import pathlib, re, sys, yaml

def check(value):
    if isinstance(value, dict):
        if value.get("name") == "HIKYO_UPGRADE_TARGET_MANIFEST" and set(value) == {"name", "value"}:
            if not re.fullmatch("[0-9a-f]{64}", str(value["value"])):
                raise SystemExit("Chart check: invalid public manifest digest")
            return
        for member in value.values():
            check(member)
    elif isinstance(value, list):
        for member in value:
            check(member)
    elif isinstance(value, str):
        without_image_digests = re.sub("sha256:[0-9a-f]{64}", "", value)
        if re.search("[0-9a-f]{64}", without_image_digests):
            raise SystemExit("Chart check: unexpected raw 64-hex value outside a public digest")

for path in pathlib.Path(sys.argv[1]).glob("*.yaml"):
    with path.open() as source:
        for document in yaml.safe_load_all(source):
            check(document)
PY

# Refusal fixtures: the server listener is invalid without a database Secret and
# without either a native TLS Secret or explicit trusted proxy CIDRs.
required_server_values='--set database.existingSecret=fixture --set rootKey.existingSecret=fixture-root-key --set upgrade.existingClaim=fixture-upgrade-public --set upgrade.stateExistingClaim=fixture-upgrade-state --set externalOrigin=https://hikyo.example.com'

render_mode boot-deadline --set-string bootDeadline=45m
grep -q 'name: HIKYO_BOOT_DEADLINE' "$tmp/boot-deadline.yaml" || fail 'bootDeadline did not render HIKYO_BOOT_DEADLINE'
grep -q 'value: "45m"' "$tmp/boot-deadline.yaml" || fail 'bootDeadline value was not rendered'
# An explicit 0 disables the deadline; a falsy-test template would drop it and
# silently leave the 30m default.
render_mode boot-deadline-zero-number --set bootDeadline=0
render_mode boot-deadline-zero-string --set-string bootDeadline=0
for zero in boot-deadline-zero-number boot-deadline-zero-string; do
	grep -A1 'name: HIKYO_BOOT_DEADLINE' "$tmp/$zero.yaml" | grep -q 'value: "0"' || fail "$zero did not render HIKYO_BOOT_DEADLINE=\"0\""
done
if grep -q "name: HIKYO_BOOT_DEADLINE" "$tmp/cluster-wide.yaml"; then
	fail 'default render must not set HIKYO_BOOT_DEADLINE'
fi
# A bare non-zero number is not a Go duration: the schema rejects it at install.
for bad in '--set bootDeadline=45' '--set-string bootDeadline=45' '--set bootDeadline=forty'; do
	# shellcheck disable=SC2086 # Deliberately expand fixed test flags into argv.
	if helm template fixture "$chart" $required_server_values \
		--set 'network.trustedProxyCIDRs={10.42.0.0/16}' $bad >/dev/null 2>&1; then
		fail "chart accepted invalid $bad"
	fi
done
# shellcheck disable=SC2086 # Deliberately expand fixed test flags into argv.
if helm template fixture "$chart" $required_server_values >/dev/null 2>&1; then
	fail 'chart accepted a server listener without trusted proxy CIDRs'
fi
# shellcheck disable=SC2086 # Deliberately expand fixed test flags into argv.
for claim in upgrade.existingClaim upgrade.stateExistingClaim; do
	if helm template fixture "$chart" $required_server_values \
		--set 'network.trustedProxyCIDRs={10.42.0.0/16}' \
		--set-string "$claim=x
        - name: pwn" >/dev/null 2>&1; then
		fail "chart accepted a crafted $claim"
	fi
done
# shellcheck disable=SC2086 # Deliberately expand fixed test flags into argv.
if helm template fixture "$chart" $required_server_values \
	--set 'network.trustedProxyCIDRs={10.42.0.0/16}' \
	--set rootKey.existingSecret= >/dev/null 2>&1; then
	fail 'chart accepted a server without rootKey.existingSecret'
fi
if helm template fixture "$chart" \
	--set rootKey.existingSecret=fixture-root-key \
		--set upgrade.existingClaim=fixture-upgrade-public \
		--set upgrade.stateExistingClaim=fixture-upgrade-state \
	--set externalOrigin=https://hikyo.example.com \
	--set 'network.trustedProxyCIDRs={10.42.0.0/16}' >/dev/null 2>&1; then
	fail 'chart accepted a server without database.existingSecret'
fi
if helm template fixture "$chart" \
	--set database.existingSecret=fixture \
	--set rootKey.existingSecret=fixture-root-key \
		--set upgrade.existingClaim=fixture-upgrade-public \
		--set upgrade.stateExistingClaim=fixture-upgrade-state \
	--set 'network.trustedProxyCIDRs={10.42.0.0/16}' >/dev/null 2>&1; then
	fail 'chart accepted a server without externalOrigin'
fi
if helm template fixture "$chart" \
	--set rootKey.existingSecret=fixture-root-key \
		--set upgrade.existingClaim=fixture-upgrade-public \
		--set upgrade.stateExistingClaim=fixture-upgrade-state \
	--set externalOrigin=https://hikyo.example.com \
	--set tls.existingSecret=fixture-tls >/dev/null 2>&1; then
	fail 'chart accepted native TLS without database.existingSecret'
fi
if helm template fixture "$chart" \
	--set database.existingSecret=fixture \
	--set rootKey.existingSecret=fixture-root-key \
		--set upgrade.existingClaim=fixture-upgrade-public \
		--set upgrade.stateExistingClaim=fixture-upgrade-state \
	--set externalOrigin=http://hikyo.example.com \
	--set 'network.trustedProxyCIDRs={10.42.0.0/16}' >/dev/null 2>&1; then
	fail 'chart accepted plaintext externalOrigin without network.allowPlaintextOrigin'
fi
if helm template fixture "$chart" \
	--set database.existingSecret=fixture \
	--set rootKey.existingSecret=fixture-root-key \
		--set upgrade.existingClaim=fixture-upgrade-public \
		--set upgrade.stateExistingClaim=fixture-upgrade-state \
	--set externalOrigin=http://hikyo.example.com \
	--set network.allowPlaintextOrigin=true \
	--set mcp.enabled=true \
	--set 'network.trustedProxyCIDRs={10.42.0.0/16}' >/dev/null 2>&1; then
	fail 'chart accepted plaintext externalOrigin while MCP is enabled'
fi
for invalid_origin in \
	'https://hikyo.example.com/path' \
	'https://:' \
	'https://example.com\evil' \
	'https://EXAMPLE.com' \
	'https://example.com:443' \
	'https://example.com:99999'; do
	origin_json=$(jq -Rn --arg origin "$invalid_origin" '$origin')
	if helm template fixture "$chart" \
		--set database.existingSecret=fixture \
		--set rootKey.existingSecret=fixture-root-key \
		--set upgrade.existingClaim=fixture-upgrade-public \
		--set upgrade.stateExistingClaim=fixture-upgrade-state \
		--set-json externalOrigin="$origin_json" \
		--set 'network.trustedProxyCIDRs={10.42.0.0/16}' >/dev/null 2>&1; then
		fail "chart accepted noncanonical externalOrigin $invalid_origin"
	fi
done
if helm template fixture "$chart" \
	--set database.existingSecret=fixture \
	--set rootKey.existingSecret=fixture-root-key \
		--set upgrade.existingClaim=fixture-upgrade-public \
		--set upgrade.stateExistingClaim=fixture-upgrade-state \
	--set externalOrigin=https://hikyo.example.com \
	--set 'network.trustedProxyCIDRs={10.42.0.0/16}' \
	--set 'mcp.allowedOrigins={https://assistant.example.com}' >/dev/null 2>&1; then
	fail 'chart accepted MCP browser origins while MCP is disabled'
fi
if helm template fixture "$chart" \
	--set database.existingSecret=fixture \
	--set rootKey.existingSecret=fixture-root-key \
		--set upgrade.existingClaim=fixture-upgrade-public \
		--set upgrade.stateExistingClaim=fixture-upgrade-state \
	--set externalOrigin=https://hikyo.example.com \
	--set 'network.trustedProxyCIDRs={10.42.0.0/16}' \
	--set mcp.writeEnabled=true >/dev/null 2>&1; then
	fail 'chart accepted the MCP write surface while MCP is disabled'
fi
if helm template fixture "$chart" \
	--set database.existingSecret=fixture \
	--set rootKey.existingSecret=fixture-root-key \
		--set upgrade.existingClaim=fixture-upgrade-public \
		--set upgrade.stateExistingClaim=fixture-upgrade-state \
	--set externalOrigin=https://hikyo.example.com \
	--set 'network.trustedProxyCIDRs={10.42.0.0/16}' \
	--set mcp.enabled=true \
	--set 'mcp.allowedOrigins={*}' >/dev/null 2>&1; then
	fail 'chart accepted a wildcard MCP browser origin'
fi
if helm template fixture "$chart" \
	--set database.existingSecret=fixture \
	--set rootKey.existingSecret=fixture-root-key \
		--set upgrade.existingClaim=fixture-upgrade-public \
		--set upgrade.stateExistingClaim=fixture-upgrade-state \
	--set externalOrigin=https://hikyo.example.com \
	--set 'network.trustedProxyCIDRs={10.42.0.0/16}' \
	--set mcp.enabled=true \
	--set mcp.token=must-not-exist >/dev/null 2>&1; then
	fail 'chart accepted an undeclared MCP credential value'
fi
for invalid_mcp_origin in \
	https://Assistant.example.com \
	https://assistant.example.com:443 \
	https://assistant.example.com:70000; do
	if helm template fixture "$chart" \
		--set database.existingSecret=fixture \
		--set rootKey.existingSecret=fixture-root-key \
		--set upgrade.existingClaim=fixture-upgrade-public \
		--set upgrade.stateExistingClaim=fixture-upgrade-state \
		--set externalOrigin=https://hikyo.example.com \
		--set 'network.trustedProxyCIDRs={10.42.0.0/16}' \
		--set mcp.enabled=true \
		--set "mcp.allowedOrigins={$invalid_mcp_origin}" >/dev/null 2>&1; then
		fail "chart accepted noncanonical MCP browser origin $invalid_mcp_origin"
	fi
done
# A designated ServiceAccount for a namespace outside the watch set is refused.
if helm template fixture "$chart" \
	--set database.existingSecret=fixture \
	--set rootKey.existingSecret=fixture-root-key \
		--set upgrade.existingClaim=fixture-upgrade-public \
		--set upgrade.stateExistingClaim=fixture-upgrade-state \
	--set externalOrigin=https://hikyo.example.com \
	--set 'network.trustedProxyCIDRs={10.42.0.0/16}' \
	--set 'operator.namespaces={ns-a}' \
	--set operator.enabled=true \
	--set 'operator.designatedServiceAccounts.ns-b={sa-b}' >/dev/null 2>&1; then
	fail 'chart accepted a TokenRequest grant for an unwatched namespace'
fi

# Multi-node HA mode (#146): the replica count, HA env (node id from the pod
# name), PodDisruptionBudget, graceful shutdown, and topology spread all appear.
ha_render=$(helm template fixture "$chart" \
	--set database.existingSecret=fixture \
	--set rootKey.existingSecret=fixture-root-key \
		--set upgrade.existingClaim=fixture-upgrade-public \
		--set upgrade.stateExistingClaim=fixture-upgrade-state \
	--set externalOrigin=https://hikyo.example.com \
	--set 'network.trustedProxyCIDRs={10.42.0.0/16}' \
	--set ha.enabled=true 2>/dev/null)
for want in \
	'replicas: 3' \
	'name: HIKYO_HA' \
	'fieldPath: metadata.name' \
	'kind: PodDisruptionBudget' \
	'minAvailable: 2' \
	'terminationGracePeriodSeconds: 30' \
	'topologySpreadConstraints'; do
	printf '%s\n' "$ha_render" | grep -qF "$want" || fail "HA render missing: $want"
done
# The single-node render carries none of the HA machinery.
default_render=$(helm template fixture "$chart" \
	--set database.existingSecret=fixture \
	--set rootKey.existingSecret=fixture-root-key \
		--set upgrade.existingClaim=fixture-upgrade-public \
		--set upgrade.stateExistingClaim=fixture-upgrade-state \
	--set externalOrigin=https://hikyo.example.com \
	--set 'network.trustedProxyCIDRs={10.42.0.0/16}' 2>/dev/null)
for unwanted in 'name: HIKYO_HA' 'kind: PodDisruptionBudget'; do
	if printf '%s\n' "$default_render" | grep -qF "$unwanted"; then
		fail "single-node render leaked HA machinery: $unwanted"
	fi
done
# The operator is opt-in: the defaults grant nothing to it.
if printf '%s\n' "$default_render" | grep -qE 'fixture-hikyo-operator|resources: \["secrets"\]'; then
	fail 'default render installs the operator or grants Secret access'
fi
# server.enabled=false installs the operator alone and needs no server value.
helm lint "$chart" --set server.enabled=false --set operator.enabled=true >/dev/null
helm template fixture "$chart" --set server.enabled=false --set operator.enabled=true >"$tmp/operator-only.yaml"
python3 - "$tmp/operator-only.yaml" <<'PY' || exit 1
import sys, yaml
docs = [d for d in yaml.safe_load_all(open(sys.argv[1])) if d]
got = sorted((d["kind"], d["metadata"]["name"]) for d in docs)
op = "fixture-hikyo-operator"
want = sorted([("ServiceAccount", op), ("ClusterRole", op), ("ClusterRoleBinding", op),
               ("Role", op + "-leader-election"), ("RoleBinding", op + "-leader-election"), ("Deployment", op)])
if got != want:
    sys.exit(f"Chart check: operator-only render holds {got}")
PY
operator_only_refused() {
	if helm template fixture "$chart" --set server.enabled=false "$@" >/dev/null 2>&1; then
		fail "chart accepted an invalid operator-only configuration: $*"
	fi
}
operator_only_refused
for setting in ha.enabled=true rollout.enabled=true mcp.enabled=true upgrade.unattended.enabled=true \
	database.storageMonitoring.enabled=true networkPolicy.ingress.restricted=true \
	networkPolicy.egress.restricted=true releaseTrust.mode=strict \
	releaseTrust.pqRoot.existingConfigMap=x releaseTrust.pqEvidenceExistingConfigMap=x \
	mcp.writeEnabled=true rollout.enrolled=true tls.existingSecret=x; do
	operator_only_refused --set operator.enabled=true --set "$setting"
done
# Values kept by --reuse-values from a chart without server.enabled install the server.
cp -R "$chart" "$tmp/no-server-key"
python3 - "$tmp/no-server-key/values.yaml" <<'PY'
import sys, yaml
from pathlib import Path
path = Path(sys.argv[1])
values = yaml.safe_load(path.read_text())
values.pop("server", None)
path.write_text(yaml.safe_dump(values, sort_keys=False))
PY
helm template fixture "$tmp/no-server-key" \
	--set database.existingSecret=fixture --set rootKey.existingSecret=fixture-root-key \
	--set upgrade.existingClaim=fixture-upgrade-public --set upgrade.stateExistingClaim=fixture-upgrade-state \
	--set externalOrigin=https://hikyo.example.com --set 'network.trustedProxyCIDRs={10.42.0.0/16}' \
	| grep -q '^kind: Service$' || fail 'values without server.enabled dropped the server'

# HA is refused when minAvailable exceeds the replica count (the PDB would then
# block every voluntary disruption), and when the replica count is below two.
ha_config_refused() {
	if helm template fixture "$chart" \
		--set database.existingSecret=fixture \
		--set rootKey.existingSecret=fixture-root-key \
		--set upgrade.existingClaim=fixture-upgrade-public \
		--set upgrade.stateExistingClaim=fixture-upgrade-state \
		--set externalOrigin=https://hikyo.example.com \
		--set 'network.trustedProxyCIDRs={10.42.0.0/16}' \
		--set ha.enabled=true "$@" >/dev/null 2>&1; then
		fail "chart accepted an invalid HA configuration: $*"
	fi
}
ha_config_refused --set ha.replicaCount=2 --set ha.minAvailable=3
ha_config_refused --set ha.replicaCount=1

printf 'Chart check: cluster-wide, namespaced, no-rollout, hardening, HA, and refusal assertions passed\n'

python3 "$(dirname -- "$0")/check-config-rollout-chart.py" --chart "$chart"
