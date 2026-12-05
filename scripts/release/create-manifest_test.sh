#!/bin/sh
set -eu

script_dir=$(CDPATH='' cd -- "$(dirname "$0")" && pwd)
# shellcheck disable=SC1091
. "$script_dir/../lib/release.sh"

# macOS /bin/sh (bash 3.2) lets a range such as [a-f] match uppercase letters
# under a UTF-8 locale, so shape checks spell their classes out (#1688).
locale_error=$(LC_ALL=en_US.UTF-8 /bin/sh -c '. "$1"; check_release_candidate_hash /nonexistent "$2"' \
	sh "$script_dir/../lib/release.sh" \
	BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB 2>&1) && exit 1
printf '%s\n' "$locale_error" | grep -F 'candidate: invalid expected SHA-256' >/dev/null

fixture_dir=$(mktemp -d "${TMPDIR:-/tmp}/hikyo-manifest-fixture.XXXXXX")
trap 'rm -rf "$fixture_dir"' EXIT HUP INT TERM
dist="$fixture_dir/dist"
mkdir -p "$dist"

printf 'binary\n' >"$dist/hikyo_0.1.0_Linux_arm64.tar.gz"
printf 'binary\n' >"$dist/hikyo_0.1.0_Windows_arm64.zip"
for package in \
	hikyo_0.1.0_amd64.deb \
	hikyo_0.1.0_arm64.deb \
	hikyo-0.1.0-1.x86_64.rpm \
	hikyo-0.1.0-1.aarch64.rpm \
	hikyo_0.1.0_x86_64.apk \
	hikyo_0.1.0_aarch64.apk \
	hikyo-0.1.0-1-x86_64.pkg.tar.zst \
	hikyo-0.1.0-1-aarch64.pkg.tar.zst
do
	printf 'native package\n' >"$dist/$package"
done
printf 'arm64 image\n' >"$dist/hikyo_0.1.0_Darwin_arm64.dmg"
printf 'intel image\n' >"$dist/hikyo_0.1.0_Darwin_x86_64.dmg"
printf 'checksums\n' >"$dist/checksums.txt"
jq -n '{
	schema: "hikyo.dev/release-binaries/v1",
	source_commit: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
	version: "0.1.0",
	producer: {
		name: "goreleaser",
		build_id: "hikyo",
		config: ".goreleaser.yaml",
		config_sha256: ("a" * 64)
	},
	packages: ["amd64", "arm64"] | map({
		goos: "linux",
		goarch: .,
		archive_input: {build_id: "hikyo", sha256: ("b" * 64)},
		oci_input: {path: ("image-root/" + . + "/hikyo"), sha256: ("b" * 64)}
	})
}' >"$dist/binary-provenance.json"
printf '{"spdxVersion":"SPDX-2.3"}\n' >"$dist/hikyo-source.spdx.json"
printf '{"spdxVersion":"SPDX-2.3"}\n' >"$dist/hikyo-image.spdx.json"
printf 'installer\n' >"$dist/install.sh"
image_digest=sha256:1111111111111111111111111111111111111111111111111111111111111111
chart_digest=sha256:2222222222222222222222222222222222222222222222222222222222222222
jq -nc --arg digest "$image_digest" \
	'{critical:{identity:{"docker-reference":"ghcr.io/hikyo-org/hikyo"},image:{"docker-manifest-digest":$digest},type:"cosign container image signature"},optional:null}' \
	>"$dist/image-index.oci-payload.json"
jq -nc --arg digest "$chart_digest" \
	'{critical:{identity:{"docker-reference":"ghcr.io/hikyo-org/charts/hikyo"},image:{"docker-manifest-digest":$digest},type:"cosign container image signature"},optional:null}' \
	>"$dist/chart-index.oci-payload.json"
mkdir -p "$fixture_dir/hikyo"
printf 'name: hikyo\nversion: 0.1.0\nappVersion: 0.1.0\n' >"$fixture_dir/hikyo/Chart.yaml"
printf 'image:\n  repository: ghcr.io/hikyo-org/hikyo\n  digest: %s\n' "$image_digest" \
	>"$fixture_dir/hikyo/values.yaml"
tar -czf "$dist/hikyo-0.1.0.tgz" -C "$fixture_dir" hikyo
printf '{"commit":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","key_id":"primary-1","public_key":"primary-1.pub","sequence":7,"version":"0.1.0"}\n' \
	>"$dist/release-candidate.json"
jq -n --slurpfile candidate "$dist/release-candidate.json" '{
 schema: "hikyo.dev/upgrade-compatibility/v1", profile: "stable/v1",
 version: $candidate[0].version, sequence: $candidate[0].sequence, commit: $candidate[0].commit,
 engines: ["sqlite", "postgres"] | map({migrations: {engine: ., entries: []}, schema_sha256: ("a" * 64), sources: []})
}' >"$dist/upgrade-compatibility.json"


"$(dirname "$0")/create-manifest.sh" \
	"$dist/release-candidate.json" ghcr.io/hikyo-org/hikyo \
	"$image_digest" \
	ghcr.io/hikyo-org/charts/hikyo \
	"$chart_digest" \
	"$dist" >/dev/null

jq -e '
	.version == "0.1.0" and
	.tag == "v0.1.0" and
	.release_sequence == 7 and
	([.artifacts[] | select(.kind == "binary")] | length) == 2 and
	([.artifacts[] | select(.kind == "installer" and (.name | endswith(".dmg")))] | length) == 2 and
	([.artifacts[] | select(.kind == "package")] | length) == 8 and
	([.artifacts[] | select(.kind == "package") | .format] | sort ==
		["apk", "apk", "archlinux", "archlinux", "deb", "deb", "rpm", "rpm"]) and
	([.artifacts[] | select(.kind == "package") | [.format, .arch]] | sort ==
		[["apk", "amd64"], ["apk", "arm64"],
		 ["archlinux", "amd64"], ["archlinux", "arm64"],
		 ["deb", "amd64"], ["deb", "arm64"],
		 ["rpm", "amd64"], ["rpm", "arm64"]]) and
	([.artifacts[] | select(.kind == "sbom")] | length) == 2 and
	([.artifacts[] | select(.kind == "checksum")] | length) == 1 and
	([.artifacts[] | select(.kind == "binary-provenance")] | length) == 1 and
	([.artifacts[] | select(.kind == "image")] | length) == 1 and
	([.artifacts[] | select(.kind == "image")][0].tag == "0.1.0") and
	([.artifacts[] | select(.kind == "chart")] | length) == 1 and
	([.artifacts[] | select(.kind == "chart-digest")] | length) == 1 and
	([.artifacts[] | select(.kind == "installer")] | length) == 3 and
	([.artifacts[] | select(.kind == "installer" and .name == "install.sh")] | length) == 1 and
	([.artifacts[] | select(.kind == "release-candidate")] | length) == 1 and
	([.artifacts[] | select(.kind == "oci-payload")] | length) == 2 and
	([.artifacts[] | select(.kind == "chart")][0] |
		.chart_version == "0.1.0" and .app_version == "0.1.0" and
		.image_repository == "ghcr.io/hikyo-org/hikyo" and
		.image_digest == "sha256:1111111111111111111111111111111111111111111111111111111111111111")
' "$dist/release-manifest.json" >/dev/null

trust_dir="$fixture_dir/trust"
mkdir -p "$trust_dir"
printf 'fixture recovery key\n' >"$trust_dir/recovery.pub"
printf 'fixture primary key\n' >"$trust_dir/primary-1.pub"
recovery_sha=$(sha256_file "$trust_dir/recovery.pub")
primary_sha=$(sha256_file "$trust_dir/primary-1.pub")
manifest_sha=$(sha256_file "$dist/release-manifest.json")
jq -n --arg recovery_sha "$recovery_sha" --arg primary_sha "$primary_sha" '{
	schema: "hikyo.dev/trust-root/v1",
	recovery: {id: "recovery-1", public_key: "recovery.pub", sha256: $recovery_sha},
	bootstrap_primary: {id: "primary-1", public_key: "primary-1.pub", sha256: $primary_sha}
}' >"$trust_dir/root.json"
jq -n \
	--arg recovery_sha "$recovery_sha" \
	--arg primary_sha "$primary_sha" \
	--arg manifest_sha "$manifest_sha" '{
	schema: "hikyo.dev/trust-metadata/v1",
	sequence: 1,
	highest_release: "0.1.0",
	highest_release_sequence: 7,
	recovery: {id: "recovery-1", sha256: $recovery_sha},
	event: {type: "release", signed_by: "recovery-1"},
	primary_keys: [{
		id: "primary-1", public_key: "primary-1.pub", sha256: $primary_sha,
		valid_from_release_sequence: 1, valid_through_release_sequence: null,
		revoked: false
	}],
	releases: [{version: "0.1.0", sequence: 7, manifest_sha256: $manifest_sha}],
	pending_release: null
}' >"$trust_dir/metadata.json"
: >"$trust_dir/metadata.sigstore.json"
: >"$dist/release-manifest.sigstore.json"
jq -r '.artifacts[].name' "$dist/release-manifest.json" | while IFS= read -r name; do
	: >"$dist/$name.sigstore.json"
done
printf '#!/bin/sh\nexit 0\n' >"$fixture_dir/cosign"
chmod +x "$fixture_dir/cosign"
COSIGN_BIN="$fixture_dir/cosign" "$(dirname "$0")/verify-bundle.sh" \
	--root "$trust_dir/root.json" \
	--metadata "$trust_dir/metadata.json" \
	--metadata-signature "$trust_dir/metadata.sigstore.json" \
	--bundle "$dist" --state "$fixture_dir/verification-state.json" --latest >/dev/null

duplicate_package=hikyo_0.1.0_duplicate_amd64.deb
cp "$dist/hikyo_0.1.0_arm64.deb" "$dist/$duplicate_package"
cp "$dist/hikyo_0.1.0_arm64.deb.sigstore.json" "$dist/$duplicate_package.sigstore.json"
jq --arg name "$duplicate_package" '
	(.artifacts[] | select(.kind == "package" and .format == "deb" and .arch == "arm64")) |=
		(.arch = "amd64" | .name = $name)
' \
	"$dist/release-manifest.json" >"$fixture_dir/duplicate-package-arch.json"
cp "$fixture_dir/duplicate-package-arch.json" "$dist/release-manifest.json"
duplicate_manifest_sha=$(sha256_file "$dist/release-manifest.json")
jq --arg sha "$duplicate_manifest_sha" \
	'(.releases[] | select(.version == "0.1.0")).manifest_sha256 = $sha' \
	"$trust_dir/metadata.json" >"$fixture_dir/duplicate-package-metadata.json"
if COSIGN_BIN="$fixture_dir/cosign" "$(dirname "$0")/verify-bundle.sh" \
	--root "$trust_dir/root.json" \
	--metadata "$fixture_dir/duplicate-package-metadata.json" \
	--metadata-signature "$trust_dir/metadata.sigstore.json" \
	--bundle "$dist" --state "$fixture_dir/duplicate-package-state.json" --latest \
	>"$fixture_dir/duplicate-package.out" 2>"$fixture_dir/duplicate-package.err"
then
	printf 'manifest fixture: duplicate package architecture unexpectedly accepted\n' >&2
	exit 1
fi
grep -F 'package name is not bound to release 0.1.0' \
	"$fixture_dir/duplicate-package.err" >/dev/null
rm "$dist/$duplicate_package" "$dist/$duplicate_package.sigstore.json"
"$(dirname "$0")/create-manifest.sh" \
	"$dist/release-candidate.json" ghcr.io/hikyo-org/hikyo \
	"$image_digest" ghcr.io/hikyo-org/charts/hikyo "$chart_digest" "$dist" >/dev/null

printf 'unknown package architecture\n' >"$dist/hikyo_0.1.0_s390x.deb"
if "$(dirname "$0")/create-manifest.sh" \
	"$dist/release-candidate.json" ghcr.io/hikyo-org/hikyo \
	"$image_digest" ghcr.io/hikyo-org/charts/hikyo "$chart_digest" "$dist" \
	>"$fixture_dir/unknown-package.out" 2>"$fixture_dir/unknown-package.err"
then
	printf 'manifest fixture: unknown package architecture unexpectedly accepted\n' >&2
	exit 1
fi
grep -F 'manifest: package name is not bound to release 0.1.0' "$fixture_dir/unknown-package.err" >/dev/null
rm "$dist/hikyo_0.1.0_s390x.deb"

jq '.source_commit = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"' \
	"$dist/binary-provenance.json" >"$fixture_dir/wrong-commit.json"
cp "$fixture_dir/wrong-commit.json" "$dist/binary-provenance.json"
if "$(dirname "$0")/create-manifest.sh" \
	"$dist/release-candidate.json" ghcr.io/hikyo-org/hikyo \
	"$image_digest" \
	ghcr.io/hikyo-org/charts/hikyo \
	"$chart_digest" \
	"$dist" >"$fixture_dir/wrong-commit.out" 2>"$fixture_dir/wrong-commit.err"
then
	printf 'manifest fixture: mismatched binary candidate unexpectedly accepted\n' >&2
	exit 1
fi
grep -F 'manifest: invalid binary provenance' "$fixture_dir/wrong-commit.err" >/dev/null

printf 'manifest fixture: producer output accepted by verifier\n'
