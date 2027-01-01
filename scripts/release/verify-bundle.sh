#!/bin/sh
set -eu

: "${COSIGN_BIN:=cosign}"

script_dir=$(CDPATH='' cd -- "$(dirname "$0")" && pwd)
# shellcheck disable=SC1091
. "$script_dir/../lib/release.sh"

fail() {
	printf 'release verification failed: %s\n' "$*" >&2
	exit 1
}

verify_published_subject() {
	"$COSIGN_BIN" verify --insecure-ignore-tlog --key "$primary_key" "$1" >/dev/null \
		|| fail "published OCI signature invalid: $1"
}

# Names from metadata and manifests may hold control characters.
printable() {
	printf '%s' "$1" | LC_ALL=C tr -cd 'A-Za-z0-9._+~-'
}

root=
metadata=
metadata_signature=
bundle=
mode=
historical_version=
state=
verify_published=false
trust_only=false
only_artifact=

while [ "$#" -gt 0 ]; do
	case "$1" in
		--root) root=$2; shift 2 ;;
		--metadata) metadata=$2; shift 2 ;;
		--metadata-signature) metadata_signature=$2; shift 2 ;;
		--bundle) bundle=$2; shift 2 ;;
		--state) state=$2; shift 2 ;;
		--latest) mode=latest; shift ;;
		--historical) mode=historical; historical_version=$2; shift 2 ;;
		--published) verify_published=true; shift ;;
		--trust-only) trust_only=true; shift ;;
		--artifact) only_artifact=$2; shift 2 ;;
		*) fail "unknown argument $1" ;;
	esac
done

[ -n "$root" ] || fail '--root is required'
[ -n "$metadata" ] || fail '--metadata is required'
[ -n "$metadata_signature" ] || fail '--metadata-signature is required'
[ -n "$state" ] || fail '--state is required'
if [ "$trust_only" = false ]; then
	[ -n "$bundle" ] || fail '--bundle is required'
	[ -n "$mode" ] || fail 'choose --latest or --historical VERSION'
fi
command -v jq >/dev/null 2>&1 || fail 'jq is required'
# --artifact limits the download and the checks to one binary archive and the
# documents that authorize it. The manifest is still authenticated and checked.
if [ -n "$only_artifact" ]; then
	[ "$mode" = latest ] && [ "$trust_only" = false ] \
		|| fail 'artifact selection applies only to verification of a current release'
fi

root_dir=$(CDPATH='' cd -- "$(dirname "$root")" && pwd)
[ -f "$root" ] || fail "missing trust root $root"
[ -f "$metadata" ] || fail "missing trust metadata $metadata"
[ -f "$metadata_signature" ] || fail "missing trust metadata signature $metadata_signature"

# A delegated snapshot must use the strict verifier. It validates the pinned
# recovery delegation, Sigstore roots, certificate claims and log checkpoints.
# Do not retry the legacy keyed path if this verification fails.
if [ -f "$root_dir/stable-policy.json" ] || \
	[ "$(jq -r '.event.signed_by' "$metadata")" = github-actions-stable ]; then
	[ "$root" -ef "$root_dir/root.json" ] || fail 'stable verification requires root.json in the trust directory'
	[ "$metadata" -ef "$root_dir/metadata.json" ] && \
		[ "$metadata_signature" -ef "$root_dir/metadata.sigstore.json" ] \
		|| fail 'stable verification requires metadata and signature in the trust directory'
	[ -n "${HIKYO_STABLE_VERIFIER:-}" ] || fail 'set HIKYO_STABLE_VERIFIER to a trusted stable verifier binary'
	command -v "$HIKYO_STABLE_VERIFIER" >/dev/null 2>&1 || fail 'trusted stable verifier is unavailable'
	set -- verify --trust "$root_dir" --state "$state"
	if [ "$trust_only" = true ]; then
		set -- "$@" --trust-only
	else
		[ -f "$bundle/release-manifest.json" ] || fail 'missing release-manifest.json'
		stable_version=$(jq -er '.version' "$bundle/release-manifest.json") || fail 'missing stable version'
		stable_commit=$(jq -er '.source_commit' "$bundle/release-manifest.json") || fail 'missing stable source commit'
		if [ "$mode" = historical ]; then
			[ "$stable_version" = "$historical_version" ] || fail 'historical version does not match bundle'
			set -- "$@" --historical
		else
			set -- "$@" --latest
		fi
		if [ -n "$only_artifact" ]; then set -- "$@" --artifact "$only_artifact"; fi
		set -- "$@" --directory "$bundle" --version "$stable_version" --commit "$stable_commit"
		if [ "$verify_published" = true ]; then set -- "$@" --published; fi
	fi
	exec "$HIKYO_STABLE_VERIFIER" "$@"
fi
command -v "$COSIGN_BIN" >/dev/null 2>&1 || fail "cosign not found: $COSIGN_BIN"

jq -e '
	.schema == "hikyo.dev/trust-root/v1" and
	(.recovery.id | type == "string" and length > 0) and
	(.recovery.public_key | type == "string" and length > 0) and
	(.recovery.sha256 | test("^[0-9a-f]{64}$")) and
	(.bootstrap_primary.id | type == "string" and length > 0) and
	(.bootstrap_primary.public_key | type == "string" and length > 0) and
	(.bootstrap_primary.sha256 | test("^[0-9a-f]{64}$"))
' "$root" >/dev/null || fail 'invalid trust root schema'

recovery_id=$(jq -r '.recovery.id' "$root")
recovery_name=$(jq -r '.recovery.public_key' "$root")
recovery_sha=$(jq -r '.recovery.sha256' "$root")
safe_release_name "$recovery_name" || fail 'unsafe recovery public-key path'
recovery_key="$root_dir/$recovery_name"
[ -f "$recovery_key" ] || fail "missing recovery public key $(printable "$recovery_name")"
[ "$(sha256_file "$recovery_key")" = "$recovery_sha" ] || fail 'recovery public-key hash mismatch'

validate_trust_metadata "$metadata" >/dev/null 2>&1 || fail 'invalid trust metadata'
jq -e --arg recovery_id "$recovery_id" --arg recovery_sha "$recovery_sha" '
	.recovery.id == $recovery_id and
	.recovery.sha256 == $recovery_sha and
	.event.signed_by == $recovery_id
' "$metadata" >/dev/null || fail 'invalid trust metadata'

"$COSIGN_BIN" verify-blob --insecure-ignore-tlog \
	--key "$recovery_key" --bundle "$metadata_signature" "$metadata" >/dev/null \
	|| fail 'trust metadata is not signed by pinned recovery root'

metadata_sequence=$(jq -r '.sequence' "$metadata")
bootstrap_id=$(jq -r '.bootstrap_primary.id' "$root")
bootstrap_sha=$(jq -r '.bootstrap_primary.sha256' "$root")
bootstrap_matches=$(jq -r \
	--arg id "$bootstrap_id" --arg sha "$bootstrap_sha" \
	'[.primary_keys[] | select(.id == $id and .sha256 == $sha and .valid_from_release_sequence == 1)] | length' \
	"$metadata")
[ "$bootstrap_matches" -eq 1 ] || fail 'bootstrap primary does not match pinned root'

primary_key_total=$(jq -r '.primary_keys | length' "$metadata")
primary_key_index=0
while [ "$primary_key_index" -lt "$primary_key_total" ]; do
	key_name=$(jq -r --argjson i "$primary_key_index" '.primary_keys[$i].public_key' "$metadata")
	key_sha=$(jq -r --argjson i "$primary_key_index" '.primary_keys[$i].sha256' "$metadata")
	safe_release_name "$key_name" || fail 'unsafe primary public-key path'
	[ -f "$root_dir/$key_name" ] || fail "missing primary public key $(printable "$key_name")"
	[ "$(sha256_file "$root_dir/$key_name")" = "$key_sha" ] \
		|| fail "primary public-key hash mismatch: $(printable "$key_name")"
	primary_key_index=$((primary_key_index + 1))
done

metadata_sha=$(sha256_file "$metadata")
if [ -e "$state" ]; then
	[ -f "$state" ] || fail 'verification state is not a regular file'
	jq -e '
		((.trust_sequence | type) == "number") and .trust_sequence >= 1 and
		(.trust_sequence | floor) == .trust_sequence and
		((.highest_release_sequence == null and .highest_release == null) or (
			((.highest_release_sequence | type) == "number") and .highest_release_sequence >= 1 and
			(.highest_release_sequence | floor) == .highest_release_sequence and
			(.highest_release | type == "string")
		)) and
		(.metadata_sha256 | test("^[0-9a-f]{64}$"))
	' "$state" >/dev/null || fail 'invalid verification state'
	state_sequence=$(jq -r '.trust_sequence' "$state")
	state_highest_sequence=$(jq -r '.highest_release_sequence' "$state")
	state_metadata_sha=$(jq -r '.metadata_sha256' "$state")
	[ "$metadata_sequence" -ge "$state_sequence" ] || fail 'trust metadata rollback refused'
	metadata_highest_sequence=$(jq -r '.highest_release_sequence' "$metadata")
	if [ "$state_highest_sequence" != null ]; then
		[ "$metadata_highest_sequence" != null ] \
			|| fail 'highest-release rollback refused'
		[ "$metadata_highest_sequence" -ge "$state_highest_sequence" ] \
			|| fail 'highest-release rollback refused'
	fi
	if [ "$metadata_sequence" -eq "$state_sequence" ]; then
		[ "$metadata_sha" = "$state_metadata_sha" ] || fail 'conflicting trust metadata at known sequence'
	fi
fi

write_state() {
	state_dir=$(dirname "$state")
	[ -d "$state_dir" ] || fail "verification state directory does not exist: $state_dir"
	umask 077
	state_tmp=$(mktemp "$state.tmp.XXXXXX")
	trap 'rm -f "$state_tmp"' EXIT HUP INT TERM
	jq -n \
		--argjson trust_sequence "$metadata_sequence" \
		--argjson highest_release_sequence "$(jq -c '.highest_release_sequence' "$metadata")" \
		--argjson highest_release "$(jq -c '.highest_release' "$metadata")" \
		--arg metadata_sha256 "$metadata_sha" \
		'{
			trust_sequence: $trust_sequence,
			highest_release_sequence: $highest_release_sequence,
			highest_release: $highest_release,
			metadata_sha256: $metadata_sha256
		}' >"$state_tmp"
	mv "$state_tmp" "$state"
	trap - EXIT HUP INT TERM
}

if [ "$trust_only" = true ]; then
	write_state
	printf 'verified trust metadata sequence %s\n' "$metadata_sequence"
	exit 0
fi

[ -d "$bundle" ] || fail "missing bundle directory $bundle"
bundle_dir=$(CDPATH='' cd -- "$bundle" && pwd)
manifest="$bundle_dir/release-manifest.json"
manifest_signature="$bundle_dir/release-manifest.sigstore.json"
[ -f "$manifest" ] || fail 'missing release-manifest.json'
[ -f "$manifest_signature" ] || fail 'missing release-manifest.sigstore.json'

jq -e '
	. as $manifest |
	.schema == "hikyo.dev/release-manifest/v1" and
	(.version | type == "string" and test("^[0-9]+\\.[0-9]+\\.[0-9]+([+-][0-9A-Za-z.-]+)?$")) and
	.tag == ("v" + .version) and
	(.source_commit | test("^[0-9a-f]{40}$")) and
	((.release_sequence | type) == "number") and .release_sequence >= 1 and
	(.release_sequence | floor) == .release_sequence and
	(.signing_key_id | type == "string" and length > 0) and
	(.artifacts | type == "array" and length > 0) and
	([.artifacts[].name] | unique | length) == (.artifacts | length) and
	all(.artifacts[]; . as $artifact |
		($artifact.name | type == "string" and length > 0) and
		($artifact.kind as $kind | ["binary", "package", "binary-provenance", "sbom", "image", "checksum", "chart", "chart-digest", "installer", "oci-payload", "release-candidate", "upgrade-compatibility"] | index($kind) != null) and
		($artifact.sha256 | type == "string" and test("^[0-9a-f]{64}$")) and
			(if $artifact.kind == "package" then
				($artifact.format as $format | ["apk", "archlinux", "deb", "rpm"] | index($format) != null) and
				($artifact.arch as $arch | ["amd64", "arm64"] | index($arch) != null)
		elif $artifact.kind == "image" then
			($artifact.digest | type == "string" and test("^sha256:[0-9a-f]{64}$")) and
			$artifact.tag == $manifest.version and
			($artifact.image | type == "string" and test("^ghcr\\.io/[a-z0-9._-]+/[a-z0-9._/-]+$"))
		elif $artifact.kind == "chart-digest" then
			($artifact.digest | type == "string" and test("^sha256:[0-9a-f]{64}$")) and
			($artifact.chart | type == "string" and test("^ghcr\\.io/[a-z0-9._-]+/[a-z0-9._/-]+$"))
		elif $artifact.kind == "chart" then
			$artifact.chart_version == $manifest.version and
			$artifact.app_version == $manifest.version and
			($artifact.image_repository | type == "string" and test("^ghcr\\.io/[a-z0-9._-]+/[a-z0-9._/-]+$")) and
			($artifact.image_digest | type == "string" and test("^sha256:[0-9a-f]{64}$"))
		elif $artifact.kind == "oci-payload" then
			($artifact.subject_kind as $subject_kind | ["image", "chart"] | index($subject_kind) != null) and
			($artifact.subject | type == "string" and test("^ghcr\\.io/[a-z0-9._/-]+@sha256:[0-9a-f]{64}$")) and
			($artifact.digest | type == "string" and test("^sha256:[0-9a-f]{64}$")) and
			($artifact.subject | endswith("@" + $artifact.digest))
		else true end))
' "$manifest" >/dev/null || fail 'invalid release manifest'

version=$(jq -r '.version' "$manifest")
release_sequence=$(jq -r '.release_sequence' "$manifest")
release_matches=$(jq -r --arg version "$version" --argjson sequence "$release_sequence" \
	'[.releases[] | select(.version == $version and .sequence == $sequence)] | length' "$metadata")
[ "$release_matches" -eq 1 ] || fail "release $version is absent from trust metadata"
expected_manifest_sha=$(jq -r --arg version "$version" --argjson sequence "$release_sequence" \
	'.releases[] | select(.version == $version and .sequence == $sequence) | .manifest_sha256' "$metadata")
[ "$(sha256_file "$manifest")" = "$expected_manifest_sha" ] \
	|| fail "release manifest hash mismatch for $version"

if [ "$mode" = latest ]; then
	highest_version=$(jq -r '.highest_release' "$metadata")
	highest_sequence=$(jq -r '.highest_release_sequence' "$metadata")
	[ "$version" = "$highest_version" ] && [ "$release_sequence" -eq "$highest_sequence" ] \
		|| fail "release $version cannot be presented as latest; highest is $highest_version"
else
	[ "$version" = "$historical_version" ] || fail "historical install requested $historical_version, bundle is $version"
fi

verify_release_candidate_artifact "$manifest" "$bundle_dir" \
	|| fail 'release candidate artifact is invalid'
candidate="$bundle_dir/release-candidate.json"
release_manifest_matches_candidate "$manifest" "$candidate" \
	|| fail 'manifest and release candidate identities differ'
authorize_release_candidate "$metadata" "$candidate" \
	|| fail 'release candidate is not authorized by trust metadata'
signing_key_id=$(jq -r '.key_id' "$candidate")
primary_name=$(jq -r '.public_key' "$candidate")
primary_sha=$(jq -r --arg id "$signing_key_id" --arg public_key "$primary_name" \
	'.primary_keys[] | select(.id == $id and .public_key == $public_key) | .sha256' "$metadata")
safe_release_name "$primary_name" || fail 'unsafe primary public-key path'
primary_key="$root_dir/$primary_name"
[ -f "$primary_key" ] || fail "missing primary public key $(printable "$primary_name")"
[ "$(sha256_file "$primary_key")" = "$primary_sha" ] || fail 'primary public-key hash mismatch'

"$COSIGN_BIN" verify-blob --insecure-ignore-tlog \
	--key "$primary_key" --bundle "$manifest_signature" "$manifest" >/dev/null \
	|| fail 'release manifest signature invalid'

artifact_count=$(jq -r '.artifacts | length' "$manifest")
if [ -n "$only_artifact" ]; then
	jq -e --arg name "$only_artifact" 'any(.artifacts[]; .name == $name and .kind == "binary")' \
		"$manifest" >/dev/null || fail "release holds no binary archive $(printable "$only_artifact")"
fi
binary_count=0
macos_dmg_count=0
package_count=0
binary_provenance_count=0
sbom_count=0
image_count=0
chart_count=0
chart_digest_count=0
installer_count=0
oci_payload_count=0
candidate_count=0
compatibility_count=0
image_payload_count=0
chart_payload_count=0
image_manifest_digest=
image_manifest_ref=
chart_image_digest=
chart_image_ref=
chart_manifest_digest=
chart_manifest_ref=
image_payload_digest=
image_payload_ref=
chart_payload_digest=
chart_payload_ref=
i=0
while [ "$i" -lt "$artifact_count" ]; do
	name=$(jq -r --argjson i "$i" '.artifacts[$i].name' "$manifest")
	kind=$(jq -r --argjson i "$i" '.artifacts[$i].kind' "$manifest")
	want_sha=$(jq -r --argjson i "$i" '.artifacts[$i].sha256' "$manifest")
	shown=$(printable "$name")
	safe_release_name "$name" || fail "unsafe artifact path $shown"
	case "$kind" in
		binary) binary_count=$((binary_count + 1)) ;;
		installer)
			if [ "$name" = install.sh ]; then
				installer_count=$((installer_count + 1))
			else
				macos_dmg_count=$((macos_dmg_count + 1))
				case "$name" in
					"hikyo_${version}_Darwin_arm64.dmg" | "hikyo_${version}_Darwin_x86_64.dmg") ;;
					*) fail 'macOS disk image differs from release identity' ;;
				esac
			fi
			;;
		package)
			package_count=$((package_count + 1))
			;;
		binary-provenance) binary_provenance_count=$((binary_provenance_count + 1)) ;;
		sbom) sbom_count=$((sbom_count + 1)) ;;
		image) image_count=$((image_count + 1)) ;;
		chart) chart_count=$((chart_count + 1)) ;;
		chart-digest) chart_digest_count=$((chart_digest_count + 1)) ;;
		oci-payload) oci_payload_count=$((oci_payload_count + 1)) ;;
		release-candidate) candidate_count=$((candidate_count + 1)) ;;
		upgrade-compatibility)
			compatibility_count=$((compatibility_count + 1))
			[ "$name" = upgrade-compatibility.json ] || fail 'unexpected compatibility artifact name'
			validate_release_compatibility "$bundle_dir/$name" "$candidate" || fail 'invalid compatibility declaration'
			;;
		checksum) ;;
		*) fail "unsupported artifact kind $kind" ;;
	esac
	if [ "$kind" = package ]; then
		package_format=$(jq -r --argjson i "$i" '.artifacts[$i].format' "$manifest")
		package_arch=$(jq -r --argjson i "$i" '.artifacts[$i].arch' "$manifest")
		expected_package_name=$(package_file_name "$version" "$package_format" "$package_arch") \
			|| fail "unsupported package version identity: $version"
		[ "$name" = "$expected_package_name" ] || \
			fail "package name is not bound to release $version: $shown"
	fi
	case "$want_sha" in
		*[!0123456789abcdef]* | "") fail "invalid SHA-256 for $shown" ;;
	esac
	[ "${#want_sha}" -eq 64 ] || fail "invalid SHA-256 for $shown"
	if [ -n "$only_artifact" ]; then
		case "$name" in
			"$only_artifact" | release-candidate.json | upgrade-compatibility.json) ;;
			*)
				# Published signatures need only the manifest, not the file.
				if [ "$kind" = oci-payload ] && [ "$verify_published" = true ]; then
					verify_published_subject "$(jq -r --argjson i "$i" '.artifacts[$i].subject' "$manifest")"
				fi
				i=$((i + 1)); continue ;;
		esac
	fi
	# Display only: failing to write this line must not fail the verification.
	(trap '' PIPE; printf 'release verification: artifact %s of %s: %s\n' "$((i + 1))" "$artifact_count" "$shown" >&2) || :
	path="$bundle_dir/$name"
	[ -f "$path" ] || fail "missing artifact $shown"
	[ "$(sha256_file "$path")" = "$want_sha" ] || fail "artifact hash mismatch: $shown"
	artifact_signature="$path.sigstore.json"
	[ -f "$artifact_signature" ] || fail "missing artifact signature: $shown"
	"$COSIGN_BIN" verify-blob --insecure-ignore-tlog \
		--key "$primary_key" --bundle "$artifact_signature" "$path" >/dev/null \
		|| fail "artifact signature invalid: $shown"
	if [ "$kind" = binary-provenance ]; then
		validate_binary_provenance "$path" \
			"$(jq -r '.source_commit' "$manifest")" "$version" \
			|| fail "invalid binary provenance: $shown"
	elif [ "$kind" = image ]; then
		digest=$(jq -r --argjson i "$i" '.artifacts[$i].digest' "$manifest")
		image=$(jq -r --argjson i "$i" '.artifacts[$i].image' "$manifest")
		is_digest "$digest" || fail "invalid image digest for $shown"
		[ -n "$image" ] && [ "$image" != null ] || fail "missing image identity for $shown"
		[ "$(tr -d '\n' <"$path")" = "$digest" ] || fail "image digest mismatch: $shown"
		image_manifest_digest=$digest
		image_manifest_ref=$image
	elif [ "$kind" = chart-digest ]; then
		digest=$(jq -r --argjson i "$i" '.artifacts[$i].digest' "$manifest")
		chart=$(jq -r --argjson i "$i" '.artifacts[$i].chart' "$manifest")
		is_digest "$digest" || fail "invalid chart digest for $shown"
		[ -n "$chart" ] && [ "$chart" != null ] || fail "missing chart identity for $shown"
		[ "$(tr -d '\n' <"$path")" = "$digest" ] || fail "chart digest mismatch: $shown"
		chart_manifest_digest=$digest
		chart_manifest_ref=$chart
	elif [ "$kind" = chart ]; then
		command -v tar >/dev/null 2>&1 || fail 'tar is required to verify the Helm chart'
		chart_yaml=$(tar -xOf "$path" hikyo/Chart.yaml) || fail "cannot read Chart.yaml from $shown"
		values_yaml=$(tar -xOf "$path" hikyo/values.yaml) || fail "cannot read values.yaml from $shown"
		chart_version=$(printf '%s\n' "$chart_yaml" | awk '$1 == "version:" {print $2}')
		app_version=$(printf '%s\n' "$chart_yaml" | awk '$1 == "appVersion:" {print $2}')
		pinned_image=$(printf '%s\n' "$values_yaml" | awk '$1 == "digest:" {print $2}')
		pinned_image_ref=$(printf '%s\n' "$values_yaml" | awk '$1 == "repository:" {print $2}')
		[ "$chart_version" = "$version" ] || fail "chart version mismatch: $shown"
		[ "$app_version" = "$version" ] || fail "chart appVersion mismatch: $shown"
		expected_image=$(jq -r --argjson i "$i" '.artifacts[$i].image_digest' "$manifest")
		expected_image_ref=$(jq -r --argjson i "$i" '.artifacts[$i].image_repository' "$manifest")
		[ "$pinned_image" = "$expected_image" ] || fail "chart image digest mismatch: $shown"
		[ "$pinned_image_ref" = "$expected_image_ref" ] || fail "chart image repository mismatch: $shown"
		chart_image_digest=$expected_image
		chart_image_ref=$expected_image_ref
	elif [ "$kind" = oci-payload ]; then
		subject_kind=$(jq -r --argjson i "$i" '.artifacts[$i].subject_kind' "$manifest")
		subject=$(jq -r --argjson i "$i" '.artifacts[$i].subject' "$manifest")
		subject_ref=${subject%@*}
		subject_digest=${subject#*@}
		payload_ref=$(jq -r '.critical.identity["docker-reference"]' "$path")
		payload_digest=$(jq -r '.critical.image["docker-manifest-digest"]' "$path")
		payload_type=$(jq -r '.critical.type' "$path")
		[ "$payload_ref" = "$subject_ref" ] || fail "OCI payload identity mismatch: $shown"
		[ "$payload_digest" = "$subject_digest" ] || fail "OCI payload digest mismatch: $shown"
		[ "$payload_type" = 'cosign container image signature' ] || fail "OCI payload type mismatch: $shown"
		case "$subject_kind" in
			image)
				image_payload_count=$((image_payload_count + 1))
				image_payload_digest=$subject_digest
				image_payload_ref=$subject_ref
				;;
			chart)
				chart_payload_count=$((chart_payload_count + 1))
				chart_payload_digest=$subject_digest
				chart_payload_ref=$subject_ref
				;;
		esac
		if [ "$verify_published" = true ]; then
			verify_published_subject "$subject"
		fi
	fi
	i=$((i + 1))
done

[ "$binary_count" -gt 0 ] || fail 'manifest contains no binary artifacts'
[ "$macos_dmg_count" -eq 0 ] || [ "$macos_dmg_count" -eq 2 ] || fail 'macOS disk images must cover both architectures'
[ "$package_count" -eq 8 ] || fail 'manifest must contain exactly eight native package artifacts'
jq -e '
	. as $manifest |
	all(["apk", "archlinux", "deb", "rpm"][];
		. as $format |
		([$manifest.artifacts[] | select(.kind == "package" and .format == $format and .arch == "amd64")] | length) == 1 and
		([$manifest.artifacts[] | select(.kind == "package" and .format == $format and .arch == "arm64")] | length) == 1)
' "$manifest" >/dev/null || fail 'manifest packages must cover amd64 and arm64 exactly once per format'
[ "$binary_provenance_count" -eq 1 ] || fail 'manifest must contain exactly one binary provenance artifact'
[ "$sbom_count" -gt 0 ] || fail 'manifest contains no SBOM artifact'
[ "$image_count" -eq 1 ] || fail 'manifest must contain exactly one image digest artifact'
[ "$chart_count" -eq 1 ] || fail 'manifest must contain exactly one Helm chart'
[ "$chart_digest_count" -eq 1 ] || fail 'manifest must contain exactly one chart digest artifact'
[ "$installer_count" -eq 1 ] || fail 'manifest must contain exactly one installer'
[ "$candidate_count" -eq 1 ] || fail 'manifest must contain exactly one release candidate'
[ "$compatibility_count" -eq 1 ] || fail 'manifest must contain exactly one compatibility declaration'
[ "$oci_payload_count" -eq 2 ] || fail 'manifest must contain image and chart OCI signing payloads'
# The first branch compares what files say; the second only what the manifest
# says, for a download that does not hold those files.
if [ -z "$only_artifact" ]; then
	[ "$image_payload_count" -eq 1 ] || fail 'manifest must contain exactly one image OCI signing payload'
	[ "$chart_payload_count" -eq 1 ] || fail 'manifest must contain exactly one chart OCI signing payload'
	[ "$image_manifest_digest" = "$chart_image_digest" ] \
		|| fail 'chart image digest does not match image manifest digest'
	[ "$image_manifest_ref" = "$chart_image_ref" ] \
		|| fail 'chart image repository does not match image manifest identity'
	[ "$image_manifest_digest" = "$image_payload_digest" ] \
		|| fail 'image OCI payload digest does not match image manifest digest'
	[ "$image_manifest_ref" = "$image_payload_ref" ] \
		|| fail 'image OCI payload identity does not match image manifest identity'
	[ "$chart_manifest_digest" = "$chart_payload_digest" ] \
		|| fail 'chart OCI payload digest does not match chart manifest digest'
	[ "$chart_manifest_ref" = "$chart_payload_ref" ] \
		|| fail 'chart OCI payload identity does not match chart manifest identity'
else
	jq -e '
		def one(f): [.artifacts[] | select(f)] | if length == 1 then .[0] else error end;
		one(.kind == "image") as $image |
		one(.kind == "chart") as $chart |
		one(.kind == "chart-digest") as $digest |
		one(.kind == "oci-payload" and .subject_kind == "image") as $ip |
		one(.kind == "oci-payload" and .subject_kind == "chart") as $cp |
		$chart.image_digest == $image.digest and $chart.image_repository == $image.image and
		$ip.subject == ($image.image + "@" + $image.digest) and
		$cp.subject == ($digest.chart + "@" + $digest.digest)
	' "$manifest" >/dev/null || fail 'manifest image and chart identities differ'
fi

write_state

printf 'verified release %s (%s)\n' "$version" "$mode"
