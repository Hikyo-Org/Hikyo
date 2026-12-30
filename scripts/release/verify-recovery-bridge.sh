#!/bin/sh
# Independent verifier for a recovery-bridge trust proposal (#1422).
#
#   verify-recovery-bridge.sh unsigned   BASE_TRUST STATEMENTS SOURCE_PROOFS TARGET_PROOFS [PREVIOUS_ROOT_SHA256]
#   verify-recovery-bridge.sh proposal   BASE_TRUST NEW_TRUST  SOURCE_PROOFS TARGET_PROOFS [PREVIOUS_ROOT_SHA256]
#   verify-recovery-bridge.sh revocation PRIOR_TRUST NEW_TRUST DIGEST...
#   verify-recovery-bridge.sh revocation-list TRUST LIST_DIR PRIOR_SEQUENCE ROOT_SHA256 RECOVERY_KEY_SHA256 PRIOR_LIST_DIR|none [--reauthorize DIGEST]... [--prior-root SHA256 --prior-root-file FILE --prior-recovery-key FILE]
#
# BASE_TRUST is the committed trust tree before the ceremony, NEW_TRUST the
# proposal. SOURCE_PROOFS and TARGET_PROOFS hold the published
# release-manifest.json and upgrade-compatibility.json of the two releases
# Authenticating those release proofs (Sigstore signatures, pinned root) is the
# job of the authoring and assemble steps, not of this script. What it does check
# is that both manifests are the ones the metadata authorizes under their own release
# sequence, that the metadata or the stable policy authorizes the signer each names,
# that they bind the declarations the statements are derived from, and that none of
# these files repeats a key.
#
# `unsigned` runs before anything is signed: it checks the manifests against the
# BASE_TRUST metadata, that the stable policy does not list the statements, and
# re-derives every statement field from the published declarations, comparing the
# statement, normalized with `jq -S`, to that derivation. `proposal` runs that on
# the signed statements and the proposal's metadata, and also checks signatures,
# digests, inventories and that nothing else in the tree changed. `revocation`
# applies the same tree, root, metadata and catalog integrity checks to a revoke
# output against the tree it revoked from. This script shares no code with the Go
# authoring tool and needs only jq, cosign and sha256. Any mismatch exits non-zero.
#
# PREVIOUS_ROOT_SHA256 is given for a root transition only: the SHA-256 of the root.json that
# the installations to move still record, taken from the pre-rotation commit and never from the
# statements. Every statement must then be v3 and lead from that root to BASE_TRUST's root;
# without it every statement must be v2 and name no root.
#
# Statements carry a signed not_after. The verifier checks it is canonical
# UTC, in the future and at most 30 days away at the verification time (VERIFY_NOW,
# epoch seconds, defaults to the current time), and compares everything else to the
# derivation. Each endpoint's policy digest follows its signer class, as the runtime
# derives it: stable-policy.json for a release signed by github-actions-stable
# (signing_key_id), root.json for a legacy-signed one. `revocation-list` checks a signed revocation list (LIST_DIR holds
# recovery-revocations.json and recovery-revocations.sigstore.json): the recovery
# signature, the binding to the root, the schema, a canonical issued_at that is not in
# the future and not older than the newest catalogued bridge's not_after minus 30
# days (lists are signed at publication and on revocation, never on a schedule),
# sorted unique digests and a sequence of
# PRIOR_SEQUENCE plus one (0 when none was published). ROOT_SHA256 and
# RECOVERY_KEY_SHA256 pin the committed root.json and recovery public key (take them from
# the base checkout, never from the proposal): TRUST must match both, so a list cannot
# be checked against a key or root the proposal itself supplies. PRIOR_LIST_DIR holds the
# previously published recovery-revocations.json and its .sigstore.json and is always
# given; `none` is accepted only with PRIOR_SEQUENCE 0 (no list was published). Its
# shape is checked like the new list's (no duplicate keys, exactly its fields and schema,
# a trust_root_sha256 of 64 lowercase hex), its sequence must be PRIOR_SEQUENCE and its
# revoked entries 64 lowercase hex. Without a pin it must be bound to the pinned root and its
# recovery signature must verify with the pinned key. One bound to another root (signed
# before a root rotation) is refused unless that root is pinned: --prior-root names its
# SHA-256, --prior-root-file that root.json and --prior-recovery-key its recovery public
# key, both files from the pre-rotation commit. The file must hash to --prior-root and the
# key to the file's recovery.sha256, which binds the key to the root; the list must be
# bound to that root and its signature must verify with that key. The pin must name
# another root than ROOT_SHA256 and is refused with `none` or when only part is given. A digest it revokes that the new list drops
# reauthorizes that bridge, so the verifier refuses the drop unless the digest's
# catalogued statement in TRUST, whose bytes must hash to the digest, has expired, or
# --reauthorize DIGEST names it (owner approval; repeatable; 64 lowercase hex). A digest with no catalogued statement, a statement whose
# bytes do not hash to it, or no not_after counts as unexpired. `proposal` also lets a
# lapsed bridge be replaced: a base bridge missing from the proposal must be replaced by
# a new bridge for the same engine, source and target, and no new bridge may repeat the
# pair of a bridge that stays catalogued (one expired statement would otherwise break the
# route planner for the whole bundle).
# shellcheck disable=SC2016,SC2086
set -eu

: "${COSIGN_BIN:=cosign}"
failures=0
now=${VERIFY_NOW:-$(date +%s)}
fail() { printf 'FAIL %s\n' "$*"; failures=$((failures + 1)); }
ok() { printf 'ok   %s\n' "$*"; }
sha256_of() { shasum -a 256 "$1" | cut -d' ' -f1; }
check() { # DESCRIPTION COMMAND [ARGUMENT...]
	description=$1
	shift
	if "$@" >/dev/null 2>&1; then ok "$description"; else fail "$description"; fi
}
equal() { [ "$1" = "$2" ]; }
# Classes are spelled out: bash 3.2 (macOS /bin/sh) matches a range such as a-f by locale collation.
is_digest() { case $1 in *[!0123456789abcdef]*) return 1 ;; esac && [ "${#1}" -eq 64 ]; }
usage() {
	printf 'usage: %s unsigned|proposal|revocation|revocation-list ... (see the header)\n' "$0" >&2
	exit 2
}
verify_blob() { "$COSIGN_BIN" verify-blob --insecure-ignore-tlog --key "${3:-$recovery_pub}" --bundle "$2" "$1"; } # BLOB BUNDLE [KEY]
finish() {
	if [ "$failures" -ne 0 ]; then
		printf '\n%s check(s) FAILED. Do not sign or merge.\n' "$failures"
		exit 1
	fi
	printf '\nAll checks passed.\n'
}

# load_releases SOURCE_PROOFS TARGET_PROOFS sets the digests the derivation binds.
load_releases() {
	source=$1 target=$2
	source_manifest=$(sha256_of "$source/release-manifest.json")
	target_manifest=$(sha256_of "$target/release-manifest.json")
	source_version=$(jq -r '.version' "$source/release-manifest.json")
	target_version=$(jq -r '.version' "$target/release-manifest.json")
	check 'the source manifest has no duplicate keys' no_duplicate_keys "$source/release-manifest.json"
	check 'the target manifest has no duplicate keys' no_duplicate_keys "$target/release-manifest.json"
	check 'the source declaration has no duplicate keys' no_duplicate_keys "$source/upgrade-compatibility.json"
	check 'the target declaration has no duplicate keys' no_duplicate_keys "$target/upgrade-compatibility.json"
	check 'the source release names its signing key' jq -e '.signing_key_id | type == "string" and length > 0' "$source/release-manifest.json"
	check 'the target release names its signing key' jq -e '.signing_key_id | type == "string" and length > 0' "$target/release-manifest.json"
	check 'manifests bind their compatibility declarations (source)' jq -e --arg d "$(sha256_of "$source/upgrade-compatibility.json")" '[.artifacts[] | select(.kind == "upgrade-compatibility" and .sha256 == $d)] | length == 1' "$source/release-manifest.json"
	check 'manifests bind their compatibility declarations (target)' jq -e --arg d "$(sha256_of "$target/upgrade-compatibility.json")" '[.artifacts[] | select(.kind == "upgrade-compatibility" and .sha256 == $d)] | length == 1' "$target/release-manifest.json"
}

# pin_previous_root [SHA256] BASE_TRUST sets the roots every statement must name: both empty
# for a v2 bridge. BASE_TRUST's root is the one the statements lead to.
pin_previous_root() {
	previous_root='' pinned_root=''
	[ "$#" -eq 2 ] || return 0
	is_digest "$1" || usage
	previous_root=$1 pinned_root=$(sha256_of "$2/root.json")
	check 'the previous root is another root than the pinned one' test "$previous_root" != "$pinned_root"
}

# policy_digest PROOFS TRUST: the policy the runtime binds to that release
# (internal/releasetrust, release.go and snapshot.go).
policy_digest() {
	if jq -e '.signing_key_id == "github-actions-stable"' "$1/release-manifest.json" >/dev/null 2>&1; then
		sha256_of "$2/stable-policy.json"
	else
		sha256_of "$2/root.json"
	fi
}

# check_statement DIGEST FILE TRUST re-derives the statement from the declarations.
check_statement() {
	digest=$1 statement=$2
	source_policy=$(policy_digest "$source" "$3")
	target_policy=$(policy_digest "$target" "$3")
	# A missing trust file must not derive an empty digest that a statement can repeat.
	check "$digest: the source policy digest could be derived" is_digest "$source_policy"
	check "$digest: the target policy digest could be derived" is_digest "$target_policy"
	check "$digest: statement bytes hash to its digest" equal "$(sha256_of "$statement")" "$digest"
	engine=$(jq -r '.source_migrations.engine' "$statement")
	expected=$(jq -S -n \
		--slurpfile sm "$source/release-manifest.json" --slurpfile tm "$target/release-manifest.json" \
		--slurpfile sc "$source/upgrade-compatibility.json" --slurpfile tc "$target/upgrade-compatibility.json" \
		--arg sd "$(sha256_of "$source/upgrade-compatibility.json")" --arg td "$(sha256_of "$target/upgrade-compatibility.json")" \
		--arg smd "$source_manifest" --arg tmd "$target_manifest" --arg sp "$source_policy" --arg tp "$target_policy" --arg engine "$engine" \
		--arg previous "$previous_root" --arg pinned "$pinned_root" '
		def identity($c; $cd; $md): {profile: $c.profile, version: $c.version, sequence: $c.sequence, commit: $c.commit, compatibility_sha256: $cd, manifest_sha256: $md};
		($sc[0].engines[] | select(.migrations.engine == $engine)) as $s | ($tc[0].engines[] | select(.migrations.engine == $engine)) as $t |
		{schema: (if $previous == "" then "hikyo.dev/recovery-bridge/v2" else "hikyo.dev/recovery-bridge/v3" end),
		 source: identity($sc[0]; $sd; $smd), target: identity($tc[0]; $td; $tmd),
		 source_policy_sha256: $sp, target_policy_sha256: $tp,
		 source_migrations: $s.migrations, target_migrations: $t.migrations,
		 source_schema_sha256: $s.schema_sha256, target_schema_sha256: $t.schema_sha256, mode: "maintenance"}
		+ (if $previous == "" then {} else {source_root_sha256: $previous, target_root_sha256: $pinned} end)' 2>/dev/null) || expected=
	check "$digest ($engine): the statement has no duplicate keys" no_duplicate_keys "$statement"
	check "$digest ($engine): the independent derivation produced a statement" test -n "$expected"
	check "$digest ($engine): every field but not_after equals the independent derivation" equal "$(jq -S 'del(.not_after)' "$statement")" "$expected"
	check "$digest ($engine): not_after is canonical UTC, in the future and at most 30 days out" jq -e --argjson now "$now" '.not_after | (type == "string") and ((fromdateiso8601 | todate) == .) and (fromdateiso8601 > $now) and (fromdateiso8601 <= $now + 2592000)' "$statement"
	# Only a root transition may keep the schema: a v2 bridge has to extend it.
	check "$digest ($engine): source migrations are a strict prefix of the target's (or equal in a root transition)" jq -e --arg previous "$previous_root" '((.source_migrations.entries | length) < (.target_migrations.entries | length) or ($previous != "" and .source_migrations.entries == .target_migrations.entries)) and (.target_migrations.entries[:(.source_migrations.entries | length)] == .source_migrations.entries)' "$statement"
	check "$digest ($engine): target is a newer stable release" jq -e '.target.sequence > .source.sequence and .source.profile == "stable/v1" and .target.profile == "stable/v1"' "$statement"
}

engines_of() { # FILE...
	for file in "$@"; do jq -r '.source_migrations.engine' "$file"; done | sort | tr '\n' ,
}

# pairs DIR DIGEST... prints the [engine, source manifest, target manifest] of each statement.
pairs() {
	dir=$1
	shift
	for digest in "$@"; do set -- "$@" "$dir/bridges/$digest/statement.json"; shift; done
	jq -n -c '[inputs | [.source_migrations.engine, .source.manifest_sha256, .target.manifest_sha256]]' /dev/null "$@"
}

json_list() { for item in "$@"; do printf '%s\n' "$item"; done | jq -R . | jq -s -c .; }

# signer_authorized PROOFS TRUST applies the runtime's signer rule (release.go):
# the workflow signer against the stable policy, a legacy key against the one
# primary key that covers the release sequence. Fields the runtime refuses when absent
# or below 1 are refused here too. The signatures and the candidate's key file, which the
# runtime also compares, belong to the authoring and assemble steps.
signer_authorized() {
	manifest_digest=$(sha256_of "$1/release-manifest.json")
	jq -e --slurpfile metadata "$2/metadata.json" --slurpfile policy "$2/stable-policy.json" --arg digest "$manifest_digest" '
		.release_sequence as $n | .signing_key_id as $id |
		def sequence: type == "number" and . >= 1;
		if $id == "github-actions-stable" then
			$policy[0] | (.minimum_release_sequence | sequence) and .minimum_release_sequence <= $n and (.revoked_manifests | type == "array" and (index($digest) | not))
		else
			($metadata[0].primary_keys | all(.valid_from_release_sequence | sequence)) and (
			[$metadata[0].primary_keys[] | select(.valid_from_release_sequence <= $n and (.valid_through_release_sequence == null or .valid_through_release_sequence >= $n))] |
			length == 1 and .[0].id == $id and .[0].revoked != true and .[0].pending != true)
		end' "$1/release-manifest.json"
}

# authorizations METADATA PROOFS VERSION DIGEST counts the entries that bind this
# manifest under its own sequence.
authorizations() {
	jq -r --arg v "$3" --arg d "$4" --slurpfile manifest "$2/release-manifest.json" \
		'[.releases[] | select(.version == $v and .manifest_sha256 == $d and .sequence == $manifest[0].release_sequence)] | length' "$1"
}

# check_authorized METADATA: the published releases are the ones the metadata authorizes.
check_authorized() {
	check 'the stable policy has no duplicate keys' no_duplicate_keys "$(dirname "$1")/stable-policy.json"
	check "metadata authorizes the source manifest ($source_version)" equal "$(authorizations "$1" "$source" "$source_version" "$source_manifest")" 1
	check "metadata authorizes the target manifest ($target_version)" equal "$(authorizations "$1" "$target" "$target_version" "$target_manifest")" 1
	check "the source release's signer is authorized for it" signer_authorized "$source" "$(dirname "$1")"
	check "the target release's signer is authorized for it" signer_authorized "$target" "$(dirname "$1")"
}

# Tree hygiene helpers. find is run so that any error is visible to the caller.
bad_names() { (cd "$1" && LC_ALL=C find . -name '*[!A-Za-z0-9._-]*'); }
# A directory without owner read and search permission hides its contents from some finds
# (BSD find silently skips a mode-644 directory), so refuse it as well as any find error.
readable() { (cd "$1" && find . >/dev/null && [ -z "$(find . -type d ! -perm -500)" ]); }
empty_dirs() { (cd "$1" && find . -mindepth 1 -type d -empty); }
# no_duplicate_keys FILE: jq keeps the last of two equal keys, the runtime refuses both.
# The stream of the file as written keeps both duplicates; the stream of its parsed form
# keeps the last. They differ exactly when a key repeats, whatever the earlier value was.
no_duplicate_keys() { [ "$(jq -c --stream . "$1")" = "$(jq -c . "$1" | jq -c --stream .)" ]; }

# unexpected_files BASE NEW ADDED lists changed or new files that no recovery
# re-authorization may touch (everything but metadata, catalog and added bridges).
unexpected_files() {
	(cd "$2" && find . ! -type d | sort) | while IFS= read -r file; do
		cmp -s "$2/$file" "$1/$file" 2>/dev/null && continue
		case $file in
		./metadata.json | ./metadata.sigstore.json | ./catalog.json | ./catalog.sigstore.json) continue ;;
		esac
		for digest in $3; do
			case $file in
			./bridges/"$digest"/statement.json | ./bridges/"$digest"/statement.sigstore.json) continue 2 ;;
			esac
		done
		printf '%s\n' "$file"
	done
}

# dropped_files BASE NEW REMOVED lists base files missing from NEW other than revoked bridges.
dropped_files() {
	(cd "$1" && find . -type f | sort) | while IFS= read -r file; do
		[ -f "$2/$file" ] && continue
		for digest in $3; do
			case $file in
			./bridges/"$digest"/*) continue 2 ;;
			esac
		done
		printf '%s\n' "$file"
	done
}

# check_chain BASE NEW ADDED REMOVED: the integrity checks shared by a proposal and a
# revocation. ADDED and REMOVED are space-separated bridge digests. The new tree may
# differ from BASE only in the recovery-shaped metadata, the catalog, their signatures,
# the ADDED bridge directories and the absence of the REMOVED ones.
check_chain() {
	base=$1 new=$2 added=$3 removed=$4
	recovery_pub="$new/$(jq -r '.recovery.public_key' "$new/root.json")"
	check 'every path in the new tree is readable' readable "$new"
	check 'every path in the new tree has a plain name (letters, digits, dot, dash, underscore)' equal "$(bad_names "$new")" ''
	check 'the new tree has no empty directories' equal "$(empty_dirs "$new")" ''
	check 'metadata has no duplicate keys' no_duplicate_keys "$new/metadata.json"
	check 'catalog has no duplicate keys' no_duplicate_keys "$new/catalog.json"
	unexpected=$(unexpected_files "$base" "$new" "$added")
	dropped=$(dropped_files "$base" "$new" "$removed")
	check 'only metadata, catalog, their signatures and the two files of each added bridge changed' equal "$unexpected" ''
	check 'the new tree holds only regular files and directories (no symlinks)' equal "$(find "$new" ! -type f ! -type d)" ''
	check 'no base trust file was removed except revoked bridge directories' equal "$dropped" ''
	check 'stable-policy.json is byte-identical (workflow-signed ends bind its digest)' cmp -s "$base/stable-policy.json" "$new/stable-policy.json"
	check 'stable-policy.sigstore.json is byte-identical' cmp -s "$base/stable-policy.sigstore.json" "$new/stable-policy.sigstore.json"
	check 'root.json is byte-identical' cmp -s "$base/root.json" "$new/root.json"
	# Backstop behind the tree-diff allowlist; no negative can pin it alone.
	check 'the recovery public key is byte-identical' cmp -s "$base/$(jq -r '.recovery.public_key' "$base/root.json")" "$recovery_pub"
	check 'metadata signature verifies with the pinned recovery key' verify_blob "$new/metadata.json" "$new/metadata.sigstore.json"
	check 'catalog signature verifies with the pinned recovery key' verify_blob "$new/catalog.json" "$new/catalog.sigstore.json"
	check 'metadata sequence is the base sequence plus one' equal "$(jq '.sequence' "$new/metadata.json")" "$(($(jq '.sequence' "$base/metadata.json") + 1))"
	check 'catalog sequence is the base sequence plus one' equal "$(jq '.sequence' "$new/catalog.json")" "$(($(jq '.sequence' "$base/catalog.json") + 1))"
	check 'metadata is recovery-signed without delegated identity' equal "$(jq -r '[.event.signed_by, (has("source_commit")), (has("release_tag"))] | @csv' "$new/metadata.json")" "\"$(jq -r '.recovery.id' "$new/root.json")\",false,false"
	check 'metadata differs from the base only in sequence, signer and delegated identity' equal \
		"$(jq -S 'del(.sequence, .event.signed_by, .source_commit, .release_tag)' "$new/metadata.json")" \
		"$(jq -S 'del(.sequence, .event.signed_by, .source_commit, .release_tag)' "$base/metadata.json")"
	check 'catalog differs from the base only in sequence, metadata digest and bridges' equal \
		"$(jq -S 'del(.sequence, .stable_metadata_sha256, .bridges)' "$new/catalog.json")" \
		"$(jq -S 'del(.sequence, .stable_metadata_sha256, .bridges)' "$base/catalog.json")"
	# Backstop behind the bridge-directory-to-catalog check; no negative can pin it alone.
	check 'catalog bridges are the base bridges plus the added minus the removed' equal \
		"$(jq -c --argjson a "$(json_list $added)" --argjson r "$(json_list $removed)" '((.bridges + $a) - $r) | sort' "$base/catalog.json")" \
		"$(jq -c '.bridges | sort' "$new/catalog.json")"
	check 'catalog binds the new metadata digest' equal "$(jq -r '.stable_metadata_sha256' "$new/catalog.json")" "$(sha256_of "$new/metadata.json")"
	check 'catalog binds the unchanged stable policy digest' equal "$(jq -r '.stable_policy_sha256' "$new/catalog.json")" "$(sha256_of "$new/stable-policy.json")"
	check 'every catalogued bridge has a directory and no directory is uncatalogued' equal "$([ ! -d "$new/bridges" ] || find "$new/bridges" -mindepth 1 -maxdepth 1 -exec basename {} \; | sort | tr '\n' ' ')" "$(jq -r '.bridges[]' "$new/catalog.json" | sort | tr '\n' ' ')"
}

mode=${1:-}
[ -n "$mode" ] || usage
shift
case "$mode" in
unsigned)
	[ "$#" -eq 4 ] || [ "$#" -eq 5 ] || usage
	base=$1 statements=$2
	pin_previous_root ${5+"$5" "$base"}
	load_releases "$3" "$4"
	# check_chain does this for a proposal and a revocation.
	check 'metadata has no duplicate keys' no_duplicate_keys "$base/metadata.json"
	check_authorized "$base/metadata.json"
	count=0
	for directory in "$statements"/*/; do
		count=$((count + 1))
		digest=$(basename "$directory")
		check "$digest: the stable policy does not list it (that would change the digest workflow-signed ends bind)" jq -e --arg d "$digest" '(.bridges // []) | index($d) | not' "$base/stable-policy.json"
		check_statement "$digest" "${directory}statement.json" "$base"
	done
	check 'exactly two statements, one per engine' equal "$count:$(engines_of "$statements"/*/statement.json)" '2:postgres,sqlite,'
	finish
	;;
proposal)
	[ "$#" -eq 4 ] || [ "$#" -eq 5 ] || usage
	base=$1 new=$2
	pin_previous_root ${5+"$5" "$base"}
	new_bridges=$(jq -r --slurpfile base "$base/catalog.json" '.bridges - $base[0].bridges | .[]' "$new/catalog.json")
	replaced=$(jq -r --slurpfile new "$new/catalog.json" '.bridges - $new[0].bridges | .[]' "$base/catalog.json")
	check_chain "$base" "$new" "$new_bridges" "$replaced"
	check 'no replaced bridge is listed by the stable policy' jq -e --argjson r "$(json_list $replaced)" '(.bridges // []) as $b | ($r - ($r - $b)) | length == 0' "$new/stable-policy.json"
	retained=$(jq -r --slurpfile new "$new/catalog.json" '.bridges - (.bridges - $new[0].bridges) | .[]' "$base/catalog.json")
	new_pairs=$(pairs "$new" $new_bridges)
	check 'every replaced bridge is replaced by a new bridge for the same engine, source and target' jq -n -e --argjson n "$new_pairs" --argjson r "$(pairs "$base" $replaced)" '($r - $n) | length == 0'
	check 'no new bridge repeats the pair of a bridge that stays catalogued' jq -n -e --argjson n "$new_pairs" --argjson k "$(pairs "$base" $retained)" '($n - ($n - $k)) | length == 0'
	load_releases "$3" "$4"
	check_authorized "$new/metadata.json"
	count=0
	set --
	for digest in $new_bridges; do
		count=$((count + 1))
		statement="$new/bridges/$digest/statement.json"
		set -- "$@" "$statement"
		check "$digest: the stable policy does not list it (that would change the digest workflow-signed ends bind)" jq -e --arg d "$digest" '(.bridges // []) | index($d) | not' "$new/stable-policy.json"
		check "$digest: recovery signature verifies" verify_blob "$statement" "$new/bridges/$digest/statement.sigstore.json"
		check_statement "$digest" "$statement" "$new"
	done
	check 'exactly two new bridges, one per engine' equal "$count:$(engines_of "$@")" '2:postgres,sqlite,'
	finish
	;;
revocation)
	[ "$#" -ge 3 ] || usage
	prior=$1 new=$2
	shift 2
	check_chain "$prior" "$new" '' "$*"
	removed=$(json_list "$@")
	check 'every revoked digest was catalogued before' jq -e --argjson r "$removed" '($r - .bridges) | length == 0' "$prior/catalog.json"
	check 'no revoked digest is listed by the stable policy' jq -e --argjson r "$removed" '(.bridges // []) as $b | ($r - ($r - $b)) | length == 0' "$new/stable-policy.json"
	for digest in "$@"; do
		check "$digest: its files are gone" test ! -e "$new/bridges/$digest"
	done
	finish
	;;
revocation-list)
	[ "$#" -ge 6 ] || usage
	trust=$1 list_dir=$2 list=$2/recovery-revocations.json prior=$3 pinned_root=$4 pinned_key=$5 prior_dir=$6
	shift 6
	case "$prior" in '' | *[!0123456789]*) usage ;; esac
	# The published list is always named: leaving it out would skip the drop check silently.
	case "$prior_dir" in
	none)
		[ "$prior" -eq 0 ] || { printf 'PRIOR_LIST_DIR none is accepted only with PRIOR_SEQUENCE 0: list %s was published, so pass it\n' "$prior" >&2; exit 2; }
		prior_list=
		;;
	'' | --*) usage ;;
	*) prior_list=$prior_dir/recovery-revocations.json ;;
	esac
	reauthorized='' prior_pin_root='' prior_pin_file='' prior_pin_key=''
	while [ "$#" -gt 0 ]; do
		[ "$#" -ge 2 ] || usage
		case "$1" in
		--reauthorize)
			is_digest "$2" || usage
			reauthorized="$reauthorized $2"
			;;
		--prior-root)
			{ [ -z "$prior_pin_root" ] && is_digest "$2"; } || usage
			prior_pin_root=$2
			;;
		--prior-root-file)
			{ [ -z "$prior_pin_file" ] && [ -f "$2" ] && [ -s "$2" ]; } || usage
			prior_pin_file=$2
			;;
		--prior-recovery-key)
			{ [ -z "$prior_pin_key" ] && [ -f "$2" ] && [ -s "$2" ]; } || usage
			prior_pin_key=$2
			;;
		*) usage ;;
		esac
		shift 2
	done
	# The prior-root pin is whole or absent, and only for a published list.
	{ [ -z "$prior_pin_root$prior_pin_file$prior_pin_key" ]; } || { [ -n "$prior_pin_root" ] && [ -n "$prior_pin_file" ] && [ -n "$prior_pin_key" ] && [ -n "$prior_list" ]; } || usage
	recovery_pub="$trust/$(jq -r '.recovery.public_key' "$trust/root.json")"
	check 'the trust root is the committed one (ROOT_SHA256)' equal "$(sha256_of "$trust/root.json")" "$pinned_root"
	check 'the recovery public key is the committed one (RECOVERY_KEY_SHA256)' equal "$(sha256_of "$recovery_pub")" "$pinned_key"
	check 'the list has no duplicate keys' no_duplicate_keys "$list"
	check 'the list signature verifies with the pinned recovery key' verify_blob "$list" "$list_dir/recovery-revocations.sigstore.json"
	check 'the list has exactly the schema, sequence, issued_at, trust_root_sha256 and revoked fields' jq -e '(keys == ["issued_at", "revoked", "schema", "sequence", "trust_root_sha256"]) and .schema == "hikyo.dev/recovery-revocations/v1"' "$list"
	check 'issued_at is canonical UTC and not in the future' jq -e --argjson now "$now" '.issued_at | (type == "string") and ((fromdateiso8601 | todate) == .) and (fromdateiso8601 <= $now)' "$list"
	# A list is signed at publication and on revocation, never on a schedule, so there is no
	# upper age. It cannot be older than the newest bridge it covers: that bridge is signed
	# at most 30 days before its not_after, so an earlier issued_at predates the bridge.
	# No pipeline here: POSIX sh has no pipefail, so a missing statement.json would skip
	# the age check silently. Each catalogued bridge's statement must be readable.
	newest=
	for digest in $(jq -r '.bridges[]' "$trust/catalog.json"); do
		statement="$trust/bridges/$digest/statement.json"
		check "$digest: its statement is readable" test -s "$statement"
		# An unbound statement must not lower the newest not_after, which would loosen the floor.
		check "$digest: its statement hashes to its digest" equal "$(sha256_of "$statement" 2>/dev/null)" "$digest"
		[ "$(sha256_of "$statement" 2>/dev/null)" = "$digest" ] || continue
		not_after=$(jq -r 'select(.schema == "hikyo.dev/recovery-bridge/v2" or .schema == "hikyo.dev/recovery-bridge/v3" or .schema == "hikyo.dev/legacy-nightly-bridge/v2") | .not_after' "$statement" 2>/dev/null) || not_after=
		if [ -n "$not_after" ] && { [ -z "$newest" ] || [ "$(printf '%s\n%s\n' "$newest" "$not_after" | sort | tail -n 1)" = "$not_after" ]; }; then newest=$not_after; fi
	done
	if [ -n "$newest" ]; then
		check 'issued_at is not older than the newest catalogued bridge (not_after minus 30 days)' jq -e --arg newest "$newest" '(.issued_at | fromdateiso8601) >= (($newest | fromdateiso8601) - 2592000)' "$list"
	fi
	check 'the list is bound to the pinned trust root' equal "$(jq -r '.trust_root_sha256' "$list")" "$pinned_root"
	check 'the list sequence is the prior sequence plus one' equal "$(jq '.sequence' "$list")" "$((prior + 1))"
	check 'revoked digests are sorted, unique, 64 hex characters and at most 256' jq -e '(.revoked | length <= 256) and (.revoked == (.revoked | unique)) and all(.revoked[]; test("^[0-9a-f]{64}$"))' "$list"
	dropped=
	if [ -n "$prior_list" ]; then
		check 'the previously published list has no duplicate keys' no_duplicate_keys "$prior_list"
		check 'the previously published list has exactly the schema, sequence, issued_at, trust_root_sha256 and revoked fields and a trust_root_sha256 of 64 lowercase hex' jq -e '(keys == ["issued_at", "revoked", "schema", "sequence", "trust_root_sha256"]) and .schema == "hikyo.dev/recovery-revocations/v1" and (.trust_root_sha256 | type == "string" and test("^[0-9a-f]{64}$"))' "$prior_list"
		if jq -e --argjson p "$prior" '.sequence == $p and (.revoked | type == "array") and all(.revoked[]; type == "string" and test("^[0-9a-f]{64}$"))' "$prior_list" >/dev/null 2>&1; then
			ok 'the previously published list has sequence PRIOR_SEQUENCE and revoked digests of 64 lowercase hex'
			dropped=$(jq -r --slurpfile new "$list" '.revoked - $new[0].revoked | .[]' "$prior_list" 2>/dev/null) || dropped=
		else
			fail 'the previously published list has sequence PRIOR_SEQUENCE and revoked digests of 64 lowercase hex'
		fi
		# A list bound to another root is checked only against an explicit pin of that root and its key:
		# taking it unsigned would let an edit of its revoked and trust_root_sha256 hide a drop.
		prior_list_root=$(jq -r '.trust_root_sha256' "$prior_list" 2>/dev/null) || prior_list_root=
		if [ -z "$prior_pin_root" ]; then
			check 'the previously published list is bound to the pinned root (one under another root needs --prior-root, --prior-root-file and --prior-recovery-key)' equal "$prior_list_root" "$pinned_root"
			check 'the previously published list signature verifies with the pinned recovery key' verify_blob "$prior_list" "$prior_dir/recovery-revocations.sigstore.json"
		else
			check 'the --prior-root pin names another root than ROOT_SHA256' test "$prior_pin_root" != "$pinned_root"
			check 'the --prior-root-file hashes to --prior-root' equal "$(sha256_of "$prior_pin_file")" "$prior_pin_root"
			# Only v1 roots carry recovery.sha256 today; a v2 prior root is refused until it is added here.
			check 'the --prior-root-file is a trust root with a recovery.sha256 of 64 lowercase hex' jq -e '.schema == "hikyo.dev/trust-root/v1" and (.recovery.sha256 | type == "string" and test("^[0-9a-f]{64}$"))' "$prior_pin_file"
			check 'the --prior-recovery-key is the key --prior-root-file pins' equal "$(sha256_of "$prior_pin_key")" "$(jq -r '.recovery.sha256' "$prior_pin_file" 2>/dev/null)"
			check 'the previously published list is bound to --prior-root' equal "$prior_list_root" "$prior_pin_root"
			check 'the previously published list signature verifies with --prior-recovery-key' verify_blob "$prior_list" "$prior_dir/recovery-revocations.sigstore.json" "$prior_pin_key"
		fi
	fi
	# Only validated 64-hex words are split here (prior revoked entries above, --reauthorize at parsing).
	for digest in $dropped; do
		# Only a catalogued statement whose bytes hash to the digest can show the bridge expired;
		# anything else counts as unexpired.
		if jq -e --arg d "$digest" '.bridges | index($d)' "$trust/catalog.json" >/dev/null 2>&1 &&
			[ "$(sha256_of "$trust/bridges/$digest/statement.json" 2>/dev/null)" = "$digest" ] &&
			jq -e --argjson now "$now" '(.not_after | type == "string") and ((.not_after | fromdateiso8601) <= $now)' "$trust/bridges/$digest/statement.json" >/dev/null 2>&1; then
			ok "$digest: dropped from the list; its bridge has expired"
			continue
		fi
		case " $reauthorized " in
		*" $digest "*) ok "$digest: dropped from the list and reauthorized with --reauthorize" ;;
		*) fail "$digest: the new list drops it, which reauthorizes a bridge that has not expired; name it with --reauthorize (owner approval)" ;;
		esac
	done
	for digest in $reauthorized; do
		check "$digest: --reauthorize names a digest the new list drops from the previously published list" equal "$(printf '%s\n' "$dropped" | grep -cx -- "$digest")" 1
	done
	finish
	;;
*) usage ;;
esac
