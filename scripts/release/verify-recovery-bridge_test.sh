#!/bin/sh
# Offline cases for the policy digest each bridge endpoint binds (#1680): the
# committed stable proofs, a generated trust tree, no keys and no network. A
# legacy-signed release is the same proof with another signing_key_id.
set -eu

script_dir=$(CDPATH='' cd -- "$(dirname "$0")" && pwd)
testdata=$script_dir/../../internal/releasetrust/testdata
work=$(mktemp -d "${TMPDIR:-/tmp}/hikyo-bridge-policy.XXXXXX")
trap 'rm -rf "$work"' EXIT HUP INT TERM
sha256_of() { shasum -a 256 "$1" | cut -d' ' -f1; }
fail() { printf 'recovery-bridge policy digests: %s\n' "$*" >&2; cat "$work/out" >&2; exit 1; }

mkdir "$work/base"
printf '{"root":"fixture"}\n' >"$work/base/root.json"
printf '{"minimum_release_sequence":1,"revoked_manifests":[]}\n' >"$work/base/stable-policy.json"
root=$(sha256_of "$work/base/root.json")
workflow=$(sha256_of "$work/base/stable-policy.json")
not_after=$(jq -nr '(now | floor) + 86400 | todate')

# proofs SIGNER_OF_1.0.0 SIGNER_OF_1.1.0: the two releases, authorized by the base metadata.
proofs() {
	rm -rf "$work/source" "$work/target"
	for pair in "source:1.0.0:$1" "target:1.1.0:$2"; do
		side=${pair%%:*} rest=${pair#*:}
		mkdir "$work/$side"
		cp "$testdata/stable-v${rest%%:*}/upgrade-compatibility.json" "$work/$side/"
		key=github-actions-stable
		[ "${rest#*:}" = workflow ] || key=release-primary
		jq --arg key "$key" '.signing_key_id = $key' "$testdata/stable-v${rest%%:*}/release-manifest.json" \
			>"$work/$side/release-manifest.json"
	done
	authorize
}
authorize() {
	jq -n --arg s "$(sha256_of "$work/source/release-manifest.json")" \
		--arg t "$(sha256_of "$work/target/release-manifest.json")" \
		'{releases: [{version: "1.0.0", sequence: 1, manifest_sha256: $s}, {version: "1.1.0", sequence: 2, manifest_sha256: $t}],
		  primary_keys: [{id: "release-primary", valid_from_release_sequence: 1, valid_through_release_sequence: null, revoked: false}]}' \
		>"$work/base/metadata.json"
}

# statements SOURCE_DIGEST TARGET_DIGEST: one unsigned v2 statement per engine.
statements() {
	rm -rf "$work/statements"
	for engine in sqlite postgres; do
		mkdir -p "$work/statements/new"
		jq -S -n --arg engine "$engine" --arg sp "$1" --arg tp "$2" --arg not_after "$not_after" \
			--slurpfile sc "$work/source/upgrade-compatibility.json" --slurpfile tc "$work/target/upgrade-compatibility.json" \
			--arg sd "$(sha256_of "$work/source/upgrade-compatibility.json")" --arg td "$(sha256_of "$work/target/upgrade-compatibility.json")" \
			--arg smd "$(sha256_of "$work/source/release-manifest.json")" --arg tmd "$(sha256_of "$work/target/release-manifest.json")" '
			def identity($c; $cd; $md): {profile: $c.profile, version: $c.version, sequence: $c.sequence, commit: $c.commit, compatibility_sha256: $cd, manifest_sha256: $md};
			($sc[0].engines[] | select(.migrations.engine == $engine)) as $s | ($tc[0].engines[] | select(.migrations.engine == $engine)) as $t |
			{schema: "hikyo.dev/recovery-bridge/v2",
			 source: identity($sc[0]; $sd; $smd), target: identity($tc[0]; $td; $tmd),
			 source_policy_sha256: $sp, target_policy_sha256: $tp,
			 source_migrations: $s.migrations, target_migrations: $t.migrations,
			 source_schema_sha256: $s.schema_sha256, target_schema_sha256: $t.schema_sha256,
			 mode: "maintenance", not_after: $not_after}' >"$work/statements/new/statement.json"
		mv "$work/statements/new" "$work/statements/$(sha256_of "$work/statements/new/statement.json")"
	done
}
verify() { # [PREVIOUS_ROOT_SHA256]
	"$script_dir/verify-recovery-bridge.sh" unsigned "$work/base" "$work/statements" "$work/source" "$work/target" "$@" >"$work/out" 2>&1
}
# Refused by the re-derivation and by nothing else, once per engine.
refused() { # DESCRIPTION
	if verify; then fail "accepted: $1"; fi
	[ "$(grep -c '^FAIL.*independent derivation$' "$work/out")" -eq 2 ] &&
		[ "$(grep -c '^FAIL' "$work/out")" -eq 2 ] || fail "refused for another reason: $1"
}
# policy_of CLASS
policy_of() { if [ "$1" = workflow ]; then printf '%s\n' "$workflow"; else printf '%s\n' "$root"; fi; }

for pair in workflow:workflow legacy:workflow legacy:legacy workflow:legacy; do
	from=${pair%:*} to=${pair#*:}
	proofs "$from" "$to"
	statements "$(policy_of "$from")" "$(policy_of "$to")"
	verify || fail "refused: $pair"
	if [ "$from" = "$to" ]; then
		other=$workflow
		[ "$from" = legacy ] || other=$root
		statements "$other" "$other"
		refused "$pair with the other class's digest"
	else
		statements "$(policy_of "$to")" "$(policy_of "$from")"
		refused "$pair with swapped digests"
		statements "$workflow" "$workflow"
		refused "$pair with the workflow digest for both ends"
		statements "$root" "$root"
		refused "$pair with the root digest for both ends"
	fi
done
# A root transition: a legacy end binds the current root, never the previous one.
previous=$(printf '0%.0s' $(seq 64))
to_v3() { # one v3 statement per engine from the v2 ones
	for directory in "$work/statements"/*/; do
		jq -S --arg previous "$previous" --arg root "$root" \
			'.schema = "hikyo.dev/recovery-bridge/v3" | .source_root_sha256 = $previous | .target_root_sha256 = $root' \
			"$directory/statement.json" >"$work/v3.json"
		rm -rf "$directory"
		mkdir "$work/statements/$(sha256_of "$work/v3.json")"
		mv "$work/v3.json" "$work/statements/$(sha256_of "$work/v3.json")/statement.json"
	done
}
proofs legacy legacy
statements "$root" "$root"
to_v3
verify "$previous" || fail 'refused: legacy root transition'
statements "$previous" "$root"
to_v3
if verify "$previous"; then fail 'accepted: the previous root for a legacy source'; fi

# A legacy end needs exactly the one authorized key the runtime would accept.
for edit in '.primary_keys[0].revoked = true' '.primary_keys[0].pending = true' '.primary_keys = []' \
	'.primary_keys[0].id = "another"' '.primary_keys[0].valid_from_release_sequence = 3' \
	'.primary_keys += [.primary_keys[0]]'; do
	proofs legacy legacy
	jq "$edit" "$work/base/metadata.json" >"$work/edited.json"
	mv "$work/edited.json" "$work/base/metadata.json"
	statements "$root" "$root"
	if verify; then fail "accepted: $edit"; fi
	grep "^FAIL the source release's signer is authorized" "$work/out" >/dev/null || fail "refused for another reason: $edit"
done

# unauthorized CHECK DESCRIPTION: the named check refuses.
unauthorized() {
	if verify; then fail "accepted: $2"; fi
	grep "^FAIL $1" "$work/out" >/dev/null || fail "refused for another reason: $2"
}
edit() { # FILE FILTER
	jq "$2" "$1" >"$work/edited.json"
	mv "$work/edited.json" "$1"
}
proofs legacy legacy
statements "$root" "$root"
edit "$work/base/metadata.json" '.primary_keys[0].valid_through_release_sequence = 1'
unauthorized "the target release's signer is authorized" 'a key that ends before the target'
proofs legacy legacy
statements "$root" "$root"
edit "$work/base/metadata.json" '.releases[0].sequence = 2'
unauthorized 'metadata authorizes the source manifest' 'another sequence than the manifest names'
cp "$work/base/stable-policy.json" "$work/policy.json"
for case in "source:.minimum_release_sequence = 2" \
	"target:.revoked_manifests = [\"TARGET\"]" "source:del(.minimum_release_sequence)"; do
	proofs workflow workflow
	cp "$work/policy.json" "$work/base/stable-policy.json"
	filter=${case#*:}
	case $filter in
	*TARGET*) filter=".revoked_manifests = [\"$(sha256_of "$work/target/release-manifest.json")\"]" ;;
	esac
	edit "$work/base/stable-policy.json" "$filter"
	statements "$(sha256_of "$work/base/stable-policy.json")" "$(sha256_of "$work/base/stable-policy.json")"
	unauthorized "the ${case%%:*} release's signer is authorized" "$case"
done
cp "$work/policy.json" "$work/base/stable-policy.json"
# The runtime refuses duplicate keys, where jq would keep the last one.
for file in source/release-manifest.json target/release-manifest.json base/metadata.json base/stable-policy.json; do
	proofs workflow workflow
	cp "$work/policy.json" "$work/base/stable-policy.json"
	{ printf '{"schema":1,"schema":2,'; tail -c +2 "$work/$file"; } >"$work/edited.json"
	cp "$work/edited.json" "$work/$file"
	case $file in */release-manifest.json) authorize ;; esac
	statements "$(sha256_of "$work/base/stable-policy.json")" "$(sha256_of "$work/base/stable-policy.json")"
	unauthorized 'the .* no duplicate keys' "duplicate keys in $file"
done
cp "$work/policy.json" "$work/base/stable-policy.json"

# A missing trust file derives no digest, which no statement may repeat.
proofs legacy legacy
mv "$work/base/root.json" "$work/root.json"
statements '' ''
if verify; then fail 'accepted: empty digests without root.json'; fi
mv "$work/root.json" "$work/base/root.json"
printf 'recovery-bridge policy digests: each endpoint follows its signer class\n'
