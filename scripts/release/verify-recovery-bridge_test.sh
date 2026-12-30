#!/bin/sh
# Offline cases for the policy digest each bridge endpoint binds (#1680): the
# committed stable proofs, a generated trust tree, no keys and no network. A
# legacy-signed release is the same proof with another signing_key_id. Signatures are
# not under test: `proposal` runs with a cosign that accepts everything.
set -eu
unset VERIFY_NOW

script_dir=$(CDPATH='' cd -- "$(dirname "$0")" && pwd)
testdata=$script_dir/../../internal/releasetrust/testdata
work=$(mktemp -d "${TMPDIR:-/tmp}/hikyo bridge policy.XXXXXX")
trap 'rm -rf "$work"' EXIT HUP INT TERM
sha256_of() { shasum -a 256 "$1" | cut -d' ' -f1; }
fail() { printf 'recovery-bridge policy digests: %s\n' "$*" >&2; cat "$work/out" >&2; exit 1; }

mkdir "$work/base"
printf '{"recovery":{"id":"fixture-recovery","public_key":"recovery.pub"}}\n' >"$work/base/root.json"
printf '{"minimum_release_sequence":1,"revoked_manifests":[]}\n' >"$work/base/stable-policy.json"
touch "$work/base/recovery.pub" "$work/base/stable-policy.sigstore.json"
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
		'{sequence: 2, event: {signed_by: "github-actions-stable"}, releases: [{version: "1.0.0", sequence: 1, manifest_sha256: $s}, {version: "1.1.0", sequence: 2, manifest_sha256: $t}],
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
refused() { # DESCRIPTION [PREVIOUS_ROOT_SHA256]
	description=$1
	shift
	if verify "$@"; then fail "accepted: $description"; fi
	only 2 '.*independent derivation$' "$description"
}
# only COUNT PATTERN DESCRIPTION: exactly COUNT checks failed and each matches PATTERN.
only() {
	[ "$(grep -cE "^FAIL $2" "$work/out")" -eq "$1" ] && [ "$(grep -c '^FAIL' "$work/out")" -eq "$1" ] ||
		fail "refused for another reason: $3"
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

# proposal: the same rule on the two statements a recovery-signed tree adds.
proposal() {
	rm -rf "$work/new"
	jq -n --arg m "$(sha256_of "$work/base/metadata.json")" --arg p "$workflow" \
		'{sequence: 7, stable_metadata_sha256: $m, stable_policy_sha256: $p, bridges: []}' >"$work/base/catalog.json"
	cp -R "$work/base" "$work/new"
	mkdir "$work/new/bridges"
	cp -R "$work/statements"/* "$work/new/bridges/"
	edit "$work/new/metadata.json" '.sequence += 1 | .event.signed_by = "fixture-recovery"'
	for directory in "$work/new/bridges"/*/; do
		touch "${directory}statement.sigstore.json"
		edit "$work/new/catalog.json" ".bridges += [\"$(basename "$directory")\"]"
	done
	edit "$work/new/catalog.json" ".sequence += 1 | .stable_metadata_sha256 = \"$(sha256_of "$work/new/metadata.json")\""
	COSIGN_BIN=true "$script_dir/verify-recovery-bridge.sh" proposal "$work/base" "$work/new" "$work/source" "$work/target" >"$work/out" 2>&1
}
edit() { # FILE FILTER
	jq "$2" "$1" >"$work/edited.json"
	mv "$work/edited.json" "$1"
}
for to in workflow legacy; do
	proofs legacy "$to"
	statements "$root" "$(policy_of "$to")"
	proposal || fail "refused: a legacy:$to proposal"
	statements "$workflow" "$(policy_of "$to")"
	if proposal; then fail "accepted: a legacy:$to proposal with the workflow digest for its source"; fi
	only 2 '.*independent derivation$' "a legacy:$to proposal with the workflow digest for its source"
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
refused 'the previous root for a legacy source' "$previous"
statements "$root" "$previous"
to_v3
refused 'the previous root for a legacy target' "$previous"
proofs legacy workflow
statements "$root" "$workflow"
to_v3
verify "$previous" || fail 'refused: a root transition with a legacy source and a workflow target'

# unauthorized COUNT CHECK DESCRIPTION: that check refuses, COUNT times, and no other does.
unauthorized() {
	if verify; then fail "accepted: $3"; fi
	only "$1" "$2" "$3"
}
either_signer="the (source|target) release's signer is authorized for it$"

# The signer changed between the releases: the old key ends where the workflow policy starts.
cp "$work/base/stable-policy.json" "$work/policy.json"
proofs legacy workflow
edit "$work/base/metadata.json" '.primary_keys[0].valid_through_release_sequence = 1'
edit "$work/base/stable-policy.json" '.minimum_release_sequence = 2'
statements "$root" "$(sha256_of "$work/base/stable-policy.json")"
verify || fail 'refused: a key that ends at the source and a policy that starts at the target'
cp "$work/policy.json" "$work/base/stable-policy.json"

# A legacy end needs exactly the one authorized key the runtime would accept.
for edit in '.primary_keys[0].revoked = true' '.primary_keys[0].pending = true' '.primary_keys = []' \
	'.primary_keys[0].id = "another"' '.primary_keys[0].valid_from_release_sequence = 3' \
	'.primary_keys[0].valid_from_release_sequence = 0' 'del(.primary_keys[0].valid_from_release_sequence)' \
	'.primary_keys += [.primary_keys[0]]'; do
	proofs legacy legacy
	edit "$work/base/metadata.json" "$edit"
	statements "$root" "$root"
	unauthorized 2 "$either_signer" "$edit"
done
proofs legacy legacy
statements "$root" "$root"
edit "$work/base/metadata.json" '.primary_keys[0].valid_through_release_sequence = 1'
unauthorized 1 "the target release's signer is authorized" 'a key that ends before the target'
proofs legacy legacy
statements "$root" "$root"
edit "$work/base/metadata.json" '.releases[0].sequence = 2'
unauthorized 1 'metadata authorizes the source manifest' 'another sequence than the manifest names'
# A release that names no signer is neither class.
for edit in 'del(.signing_key_id)' '.signing_key_id = ""' '.signing_key_id = 1'; do
	proofs legacy workflow
	edit "$work/source/release-manifest.json" "$edit"
	authorize
	statements "$root" "$workflow"
	unauthorized 2 "the source release('s signer is authorized for it| names its signing key)$" "$edit"
done
# A workflow end needs the stable policy the runtime would accept.
for case in "1:source:.minimum_release_sequence = 2" "1:target:.revoked_manifests = [\"TARGET\"]" \
	"2:either:.minimum_release_sequence = 0" "2:either:del(.minimum_release_sequence)" \
	"2:either:del(.revoked_manifests)" "2:either:.revoked_manifests = null"; do
	proofs workflow workflow
	cp "$work/policy.json" "$work/base/stable-policy.json"
	count=${case%%:*} filter=${case#*:}
	end=${filter%%:*} filter=${filter#*:}
	case $filter in
	*TARGET*) filter=".revoked_manifests = [\"$(sha256_of "$work/target/release-manifest.json")\"]" ;;
	esac
	edit "$work/base/stable-policy.json" "$filter"
	statements "$(sha256_of "$work/base/stable-policy.json")" "$(sha256_of "$work/base/stable-policy.json")"
	check="the $end release's signer is authorized for it$"
	[ "$end" != either ] || check=$either_signer
	unauthorized "$count" "$check" "$case"
done
# The runtime refuses duplicate keys, where jq would keep the last one.
while IFS=: read -r file name; do
	proofs workflow workflow
	cp "$work/policy.json" "$work/base/stable-policy.json"
	{ printf '{"schema":1,"schema":2,'; tail -c +2 "$work/$file"; } >"$work/edited.json"
	mv "$work/edited.json" "$work/$file"
	case $file in
	*/upgrade-compatibility.json)
		edit "$work/${file%/*}/release-manifest.json" \
			"(.artifacts[] | select(.kind == \"upgrade-compatibility\")).sha256 = \"$(sha256_of "$work/$file")\""
		;;
	esac
	case $file in base/*) ;; *) authorize ;; esac
	statements "$(sha256_of "$work/base/stable-policy.json")" "$(sha256_of "$work/base/stable-policy.json")"
	unauthorized 1 "$name has no duplicate keys$" "duplicate keys in $file"
done <<'EOF'
source/release-manifest.json:the source manifest
target/release-manifest.json:the target manifest
source/upgrade-compatibility.json:the source declaration
target/upgrade-compatibility.json:the target declaration
base/metadata.json:metadata
base/stable-policy.json:the stable policy
EOF
cp "$work/policy.json" "$work/base/stable-policy.json"

# A missing trust file derives no digest, which no statement may repeat: per engine, both ends.
proofs legacy legacy
mv "$work/base/root.json" "$work/root.json"
statements '' ''
unauthorized 4 '.*policy digest could be derived$' 'empty digests without root.json'
mv "$work/root.json" "$work/base/root.json"
printf 'recovery-bridge policy digests: each endpoint follows its signer class\n'
