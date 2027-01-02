#!/bin/sh
set -eu

script_dir=$(CDPATH='' cd -- "$(dirname "$0")" && pwd)
source_dir=$script_dir
fixture_dir=$(mktemp -d "${TMPDIR:-/tmp}/hikyo-ceremony-test.XXXXXX")
trap 'rm -rf "$fixture_dir"' EXIT HUP INT TERM

# Bootstrap refusal cases need an unbootstrapped repository. Never run them
# against the real public trust root or depend on it being absent.
mkdir -p "$fixture_dir/repo/scripts/release" "$fixture_dir/repo/scripts/lib" \
	"$fixture_dir/repo/release/trust"
cp "$script_dir/ceremony.sh" "$fixture_dir/repo/scripts/release/ceremony.sh"
cp "$script_dir/release-channel.sh" "$fixture_dir/repo/scripts/release/release-channel.sh"
cp "$script_dir/../lib/release.sh" "$fixture_dir/repo/scripts/lib/release.sh"
script_dir=$fixture_dir/repo/scripts/release

mkdir -p "$fixture_dir/bin" "$fixture_dir/state"
cat >"$fixture_dir/bin/uname" <<'EOF'
#!/bin/sh
printf 'Darwin\n'
EOF
chmod +x "$fixture_dir/bin/uname"

output=$(printf '1\n1.0.0-alpha.0\n' | env \
	PATH="$fixture_dir/bin:$PATH" \
	XDG_STATE_HOME="$fixture_dir/state" \
	"$script_dir/ceremony.sh" --dry-run)

printf '%s\n' "$output" | grep -F '1. One-time trust bootstrap' >/dev/null
printf '%s\n' "$output" | grep -F 'Dry run: bootstrap 1.0.0-alpha.0' >/dev/null
printf '%s\n' "$output" | grep -F 'copy only age-wrapped .key.age files to USB' >/dev/null
[ ! -e "$fixture_dir/state/hikyo/release-ceremony/1.0.0-alpha.0/state.json" ]

printf 'release ceremony fixture: dry-run bootstrap is mutation-free\n'

publish_output=$(printf '5\n1.0.0-alpha.0\n' | env \
	PATH="$fixture_dir/bin:$PATH" \
	XDG_STATE_HOME="$fixture_dir/state" \
	"$script_dir/ceremony.sh" --dry-run)

printf '%s\n' "$publish_output" | grep -F 'Dry run: publish 1.0.0-alpha.0' >/dev/null
printf '%s\n' "$publish_output" | grep -F 'would require exact typed confirmation: publish v1.0.0-alpha.0' >/dev/null
printf '%s\n' "$publish_output" | grep -F 'skip the stable homebrew-tap for this prerelease' >/dev/null

stable_publish_output=$(printf '5\n1.0.0\n' | env \
	PATH="$fixture_dir/bin:$PATH" \
	XDG_STATE_HOME="$fixture_dir/state" \
	"$script_dir/ceremony.sh" --dry-run)
printf '%s\n' "$stable_publish_output" | grep -F 'protected homebrew-tap PR only after public release verification' >/dev/null
printf '%s\n' "$stable_publish_output" | grep -F 'publish-desktop-draft.sh' >/dev/null
if printf '%s\n' "$publish_output" | grep -F 'publish-desktop-draft.sh' >/dev/null; then
	printf 'release ceremony fixture: a prerelease mentions the desktop draft\n' >&2; exit 1
fi

tag_output=$(printf '3\n1.0.0-alpha.0\n' | env \
	PATH="$fixture_dir/bin:$PATH" \
	XDG_STATE_HOME="$fixture_dir/state" \
	"$script_dir/ceremony.sh" --dry-run)
printf '%s\n' "$tag_output" | grep -F 'Would verify production trust and release fixtures before the immutable tag.' >/dev/null

if printf '1\n1.0.0_alpha.0\n' | env \
	PATH="$fixture_dir/bin:$PATH" \
	XDG_STATE_HOME="$fixture_dir/state" \
	"$script_dir/ceremony.sh" --dry-run >"$fixture_dir/invalid.out" 2>"$fixture_dir/invalid.err"
then
	printf 'release ceremony fixture: invalid SemVer was accepted\n' >&2
	exit 1
fi
grep -F 'invalid SemVer 1.0.0_alpha.0' "$fixture_dir/invalid.err" >/dev/null

printf 'release ceremony fixture: publish warning and SemVer refusal passed\n'

mkdir -p "$fixture_dir/state/hikyo/release-ceremony/1.0.0-alpha.1"
cat >"$fixture_dir/state/hikyo/release-ceremony/1.0.0-alpha.1/state.json" <<'EOF'
{"version":"1.0.0-alpha.1","tag":"v1.0.0-alpha.1","phase":"bound-merged","repository":"Hikyo-Org/Hikyo"}
EOF
resume_output=$(printf '4\n1.0.0-alpha.1\n' | env \
	PATH="$fixture_dir/bin:$PATH" \
	XDG_STATE_HOME="$fixture_dir/state" \
	"$script_dir/ceremony.sh" --dry-run)
printf '%s\n' "$resume_output" | grep -F 'Recorded progress: bound-merged' >/dev/null

printf 'release ceremony fixture: saved progress is loaded\n'

for fake_command in age cosign hdiutil; do
	cat >"$fixture_dir/bin/$fake_command" <<'EOF'
#!/bin/sh
exit 0
EOF
	chmod +x "$fixture_dir/bin/$fake_command"
done
cat >"$fixture_dir/bin/route" <<'EOF'
#!/bin/sh
exit 1
EOF
cat >"$fixture_dir/bin/diskutil" <<'EOF'
#!/bin/sh
if [ "${FAKE_DISK_LOCATION:-External}" = External ]; then
	printf 'Device Location: External\nPart of Whole: disk-%s\n' "$(basename "$2")"
else
	printf 'Device Location: Internal\nPart of Whole: disk-internal\n'
fi
EOF
chmod +x "$fixture_dir/bin/route" "$fixture_dir/bin/diskutil"
mkdir -p "$fixture_dir/primary-a" "$fixture_dir/primary-b" \
	"$fixture_dir/recovery-a" "$fixture_dir/recovery-b"

if printf '1\n1.0.0-alpha.0\noffline bootstrap 1.0.0-alpha.0\n%s\n%s\n%s\n%s\n' \
	"$fixture_dir/primary-a" "$fixture_dir/primary-b" \
	"$fixture_dir/recovery-a" "$fixture_dir/recovery-b" | env \
	PATH="$fixture_dir/bin:$PATH" \
	FAKE_DISK_LOCATION=Internal \
	XDG_STATE_HOME="$fixture_dir/state" \
	"$script_dir/ceremony.sh" --offline >"$fixture_dir/internal.out" 2>"$fixture_dir/internal.err"
then
	printf 'release ceremony fixture: internal key storage was accepted\n' >&2
	exit 1
fi
grep -F 'USB volume is not external/removable' "$fixture_dir/internal.err" >/dev/null

printf 'release ceremony fixture: internal key storage is refused\n'

if printf '1\n1.0.0-alpha.0\noffline bootstrap 1.0.0-alpha.0\n%s\n%s\n%s\n%s\nwrong\n' \
	"$fixture_dir/primary-a" "$fixture_dir/primary-b" \
	"$fixture_dir/recovery-a" "$fixture_dir/recovery-b" | env \
	PATH="$fixture_dir/bin:$PATH" \
	XDG_STATE_HOME="$fixture_dir/state" \
	"$script_dir/ceremony.sh" --offline >"$fixture_dir/refusal.out" 2>"$fixture_dir/refusal.err"
then
	printf 'release ceremony fixture: wrong confirmation was accepted\n' >&2
	exit 1
fi
grep -F 'confirmation did not match; nothing changed' "$fixture_dir/refusal.err" >/dev/null
[ ! -e "$fixture_dir/primary-a/primary-1.key.age" ]
[ ! -e "$fixture_dir/state/hikyo/release-ceremony/1.0.0-alpha.0/state.json" ]

printf 'release ceremony fixture: destructive bootstrap confirmation is fail-closed\n'

# The offline candidate step takes the last stable sequence plus one, which is
# below every nightly, so it stops once nightlies exist.
mkdir -p "$fixture_dir/online"
cat >"$fixture_dir/online/route" <<'EOF'
#!/bin/sh
exit 0
EOF
cat >"$fixture_dir/online/git" <<'EOF'
#!/bin/sh
case "$*" in
	'status --porcelain') ;;
	'ls-remote --tags origin refs/tags/v*-nightly.*') printf '%040d\trefs/tags/v1.1.0-nightly.20270101.175.g00000000\n' 0 ;;
	*) printf 'unexpected git command: %s\n' "$*" >&2; exit 2 ;;
esac
EOF
printf '#!/bin/sh\nexit 1\n' >"$fixture_dir/online/gh"
chmod +x "$fixture_dir/online/route" "$fixture_dir/online/git" "$fixture_dir/online/gh"
printf '{"pending_release":null}\n' >"$fixture_dir/repo/release/trust/metadata.json"
if printf '2\n1.0.1\n' | env \
	PATH="$fixture_dir/online:$fixture_dir/bin:$PATH" \
	XDG_STATE_HOME="$fixture_dir/state" \
	"$script_dir/ceremony.sh" --offline >"$fixture_dir/candidate.out" 2>"$fixture_dir/candidate.err"
then
	printf 'release ceremony fixture: an offline candidate was prepared below the nightlies\n' >&2
	exit 1
fi
grep -F 'release with: scripts/release/ceremony.sh build 1.0.1' "$fixture_dir/candidate.err" >/dev/null ||
	{ cat "$fixture_dir/candidate.out" "$fixture_dir/candidate.err" >&2; exit 1; }
printf 'release ceremony fixture: the offline candidate refuses once nightlies exist\n'

# The offline candidate step re-signs current metadata with the recovery key.
# The verifier refuses recovery-signed metadata that keeps the workflow's
# delegated identity (snapshot.go: "legacy metadata carries delegated identity").
# Run the script's own jq filter on the committed workflow-signed metadata; the
# interactive step around it cannot run here.
awk '/\.sequence \+= 1 \|/ { found = 1 } found { if ($0 ~ /^\t\t. "\$ram_dir/) exit; print }' \
	"$source_dir/ceremony.sh" >"$fixture_dir/candidate.jq"
[ -s "$fixture_dir/candidate.jq" ]
jq --arg version 1.0.1 --argjson release_sequence 2 -f "$fixture_dir/candidate.jq" \
	"$source_dir/../../release/trust/metadata.json" >"$fixture_dir/candidate.json"
jq -e '(has("source_commit") or has("release_tag")) | not' "$fixture_dir/candidate.json" >/dev/null
jq -e --slurpfile input "$source_dir/../../release/trust/metadata.json" \
	'.event == {type: "release-candidate", signed_by: "recovery-1"} and .sequence == $input[0].sequence + 1 and .pending_release.version == "1.0.1"' \
	"$fixture_dir/candidate.json" >/dev/null
printf 'release ceremony fixture: recovery candidate metadata drops delegated workflow identity\n'

printf 'existing public root\n' >"$fixture_dir/repo/release/trust/root.json"
if printf '1\n1.0.0-alpha.0\n' | env \
	PATH="$fixture_dir/bin:$PATH" \
	XDG_STATE_HOME="$fixture_dir/state" \
	"$script_dir/ceremony.sh" --offline >"$fixture_dir/existing.out" 2>"$fixture_dir/existing.err"
then
	printf 'release ceremony fixture: existing root replacement was accepted\n' >&2
	exit 1
fi
grep -F 'production trust root already exists; bootstrap is one-time only' "$fixture_dir/existing.err" >/dev/null
grep -Fx 'existing public root' "$fixture_dir/repo/release/trust/root.json" >/dev/null
printf 'release ceremony fixture: existing trust root remains untouched\n'

cat >"$fixture_dir/bin/fdesetup" <<'EOF'
#!/bin/sh
printf 'FileVault is %s.\n' "${FAKE_FILEVAULT_STATUS:-On}"
EOF
cat >"$fixture_dir/bin/hdiutil" <<'EOF'
#!/bin/sh
if [ "${1:-}" = detach ] && [ "${FAKE_DETACH_FAILURE:-false}" = true ]; then
	exit 1
fi
printf '/dev/disk-test\n'
EOF
cat >"$fixture_dir/bin/age" <<'EOF'
#!/bin/sh
printf '%s\n' "$*" >>"$AGE_LOG"
cp "$4" "$3"
EOF
cat >"$fixture_dir/bin/gh" <<'EOF'
#!/bin/sh
printf '%s\n' "${FAKE_DRAFT_STATUS:-true}"
EOF
chmod +x "$fixture_dir/bin/fdesetup" "$fixture_dir/bin/hdiutil" \
	"$fixture_dir/bin/age" "$fixture_dir/bin/gh"

(
	PATH="$fixture_dir/bin:$PATH"
	XDG_STATE_HOME="$fixture_dir/library-state"
	HIKYO_CEREMONY_SOURCE_ONLY=true
	export PATH XDG_STATE_HOME HIKYO_CEREMONY_SOURCE_ONLY
	# shellcheck disable=SC1090,SC1091
	. "$script_dir/ceremony.sh"

	# shellcheck disable=SC2154
	[ "$trust_state_path" = "$fixture_dir/library-state/hikyo/release-trust.json" ]
	case "$trust_state_path" in *release-ceremony*) exit 1 ;; esac
	saved_phase=bound-local
	export saved_phase
	require_saved_phase bound-local
	if (require_saved_phase draft-verified) >"$fixture_dir/gate.out" 2>"$fixture_dir/gate.err"; then
		exit 1
	fi

	# The offline publish path gates on the staged desktop draft, stable versions only.
	# ceremony.sh resets script_dir to its own directory when sourced; point the
	# gate at a fixture directory so the real helper is never touched.
	script_dir=$fixture_dir/gate/scripts/release
	mkdir -p "$script_dir" "$fixture_dir/gate/scripts/lib"
	cp "$source_dir/../lib/release.sh" "$fixture_dir/gate/scripts/lib/release.sh"
	cp "$source_dir/release-channel.sh" "$script_dir/release-channel.sh"
	cat >"$script_dir/publish-desktop-draft.sh" <<'SH'
#!/bin/sh
printf 'desktop helper %s\n' "$*" >>"$DESKTOP_LOG"
[ "${DESKTOP_FAILS:-}" != true ]
SH
	chmod +x "$script_dir/publish-desktop-draft.sh"
	DESKTOP_LOG=$fixture_dir/desktop.log
	export DESKTOP_LOG
	repository=Hikyo-Org/Hikyo version=1.0.0 tag=v1.0.0
	: >"$DESKTOP_LOG"
	desktop_gate
	[ "$(cat "$DESKTOP_LOG")" = 'desktop helper --check-only Hikyo-Org/Hikyo 1.0.0 release/trust' ] || exit 1
	DESKTOP_FAILS=true
	export DESKTOP_FAILS
	if (desktop_gate) >"$fixture_dir/gate-desktop.out" 2>&1; then exit 1; fi
	grep -F 'desktop-v1.0.0 draft is not ready: its jobs may still be running (wait for the v1.0.0 release run to finish), or failed (rerun the failed jobs, but never use Re-run all jobs and never delete the v1.0.0 draft unless "A failed tag build" in the Online stable release guide says that the version is burned); then retry' "$fixture_dir/gate-desktop.out" >/dev/null || exit 1
	version=1.0.0-alpha.0 tag=v1.0.0-alpha.0
	: >"$DESKTOP_LOG"
	desktop_gate
	[ ! -s "$DESKTOP_LOG" ] || exit 1
	[ -z "$(desktop_followup)" ] || exit 1
	version=1.0.0 tag=v1.0.0
	desktop_followup | grep -F 'publish-desktop-draft.sh Hikyo-Org/Hikyo 1.0.0 release/trust' >/dev/null || exit 1
	unset DESKTOP_FAILS

	ram_device=/dev/disk-test
	FAKE_DETACH_FAILURE=true
	export FAKE_DETACH_FAILURE
	if cleanup_ram >"$fixture_dir/detach.out" 2>"$fixture_dir/detach.err"; then
		exit 1
	fi
	[ "$ram_device" = /dev/disk-test ]
	FAKE_DETACH_FAILURE=false
	export FAKE_DETACH_FAILURE
	cleanup_ram

	FAKE_FILEVAULT_STATUS=Off
	export FAKE_FILEVAULT_STATUS
	if (mount_ram 1) >"$fixture_dir/filevault.out" 2>"$fixture_dir/filevault.err"; then
		exit 1
	fi
	grep -F 'FileVault must be On' "$fixture_dir/filevault.err" >/dev/null

	printf 'cosign-encrypted-key\n' >"$fixture_dir/private.key"
	AGE_LOG="$fixture_dir/age.log"
	export AGE_LOG
	wrap_private_key "$fixture_dir/private.key" "$fixture_dir/private.key.age" PRIMARY >/dev/null
	cmp "$fixture_dir/private.key" "$fixture_dir/private.key.age"
	grep -F -- '--passphrase --output' "$fixture_dir/age.log" >/dev/null

	mkdir -p "$fixture_dir/fake-release" "$fixture_dir/local-release"
	cat >"$fixture_dir/fake-release/verify-bundle.sh" <<'EOF'
#!/bin/sh
exit "${FAKE_TRUST_VERIFY_STATUS:-0}"
EOF
	chmod +x "$fixture_dir/fake-release/verify-bundle.sh"
	script_dir=$fixture_dir/fake-release
	release_dir=$fixture_dir/local-release
	export script_dir release_dir
	FAKE_TRUST_VERIFY_STATUS=1
	export FAKE_TRUST_VERIFY_STATUS
	if verify_local_trust >"$fixture_dir/trust.out" 2>"$fixture_dir/trust.err"; then
		exit 1
	fi

	tag=v1.0.0-alpha.0
	repository=Hikyo-Org/Hikyo
	export tag repository
	FAKE_DRAFT_STATUS=false
	export FAKE_DRAFT_STATUS
	if (require_draft_release) >"$fixture_dir/draft.out" 2>"$fixture_dir/draft.err"; then
		exit 1
	fi
	grep -F 'release is not an unsigned draft' "$fixture_dir/draft.err" >/dev/null

	bundle=$fixture_dir/bundle
	mkdir "$bundle"
	artifacts=$fixture_dir/artifacts.jsonl
	: >"$artifacts"
	for binary_number in 1 2 3 4 5 6; do
		binary_name=binary-$binary_number.tar.gz
		printf 'binary-%s\n' "$binary_number" >"$bundle/$binary_name"
		binary_sha=$(shasum -a 256 "$bundle/$binary_name" | awk '{print $1}')
		jq -nc --arg name "$binary_name" --arg sha "$binary_sha" \
			'{name: $name, kind: "binary", sha256: $sha}' >>"$artifacts"
	done
	while IFS="$(printf '\t')" read -r package_name package_format package_arch
	do
		printf 'native package\n' >"$bundle/$package_name"
		package_sha=$(shasum -a 256 "$bundle/$package_name" | awk '{print $1}')
		jq -nc --arg name "$package_name" --arg sha "$package_sha" \
			--arg format "$package_format" --arg arch "$package_arch" \
			'{name: $name, kind: "package", format: $format, arch: $arch, sha256: $sha}' >>"$artifacts"
	done <<'EOF'
hikyo_1.0.0_alpha.0_amd64.deb	deb	amd64
hikyo_1.0.0_alpha.0_arm64.deb	deb	arm64
hikyo-1.0.0_alpha.0-1.x86_64.rpm	rpm	amd64
hikyo-1.0.0_alpha.0-1.aarch64.rpm	rpm	arm64
hikyo_1.0.0_alpha.0_x86_64.apk	apk	amd64
hikyo_1.0.0_alpha.0_aarch64.apk	apk	arm64
hikyo-1.0.0alpha.0-1-x86_64.pkg.tar.zst	archlinux	amd64
hikyo-1.0.0alpha.0-1-aarch64.pkg.tar.zst	archlinux	arm64
EOF
	for payload_kind in image chart; do
		payload_name=$payload_kind.oci-payload.json
		printf '%s\n' "$payload_kind" >"$bundle/$payload_name"
		payload_sha=$(shasum -a 256 "$bundle/$payload_name" | awk '{print $1}')
		jq -nc --arg name "$payload_name" --arg sha "$payload_sha" \
			'{name: $name, kind: "oci-payload", sha256: $sha}' >>"$artifacts"
	done
	jq -s '{schema: "hikyo.dev/release-manifest/v1", version: "1.0.0-alpha.0",
		tag: "v1.0.0-alpha.0", artifacts: .}' "$artifacts" >"$bundle/release-manifest.json"
	version=1.0.0-alpha.0
	export version
	printf 'rogue\n' >"$bundle/unmanifested.txt"
	if (validate_manifest_assets "$bundle" unsigned) >"$fixture_dir/assets.out" 2>"$fixture_dir/assets.err"; then
		exit 1
	fi
	grep -F 'unmanifested file: unmanifested.txt' "$fixture_dir/assets.err" >/dev/null
	rm "$bundle/unmanifested.txt"
	: >"$bundle/checksums.txt"
	duplicate_sha=$(shasum -a 256 "$bundle/binary-1.tar.gz" | awk '{print $1}')
	for _ in 1 2 3 4 5 6; do
		printf '%s  binary-1.tar.gz\n' "$duplicate_sha" >>"$bundle/checksums.txt"
	done
	if (validate_checksum_manifest "$bundle" "$bundle/release-manifest.json") \
		>"$fixture_dir/checksums.out" 2>"$fixture_dir/checksums.err"; then
		exit 1
	fi
	grep -F 'exact six manifest binaries once each' "$fixture_dir/checksums.err" >/dev/null
	: >"$bundle/checksums.txt"
	for binary_number in 1 2 3 4 5 6; do
		binary_name=binary-$binary_number.tar.gz
		binary_sha=$(shasum -a 256 "$bundle/$binary_name" | awk '{print $1}')
		printf '%s  %s\n' "$binary_sha" "$binary_name" >>"$bundle/checksums.txt"
	done
	validate_checksum_manifest "$bundle" "$bundle/release-manifest.json"
)

printf 'release ceremony fixture: resume and security gates fail closed\n'

# In phase_publish the gate precedes the confirmation and the edit that makes v public,
# and a resumed (already published) run still prints the follow-up.
publish_body=$(awk '/^phase_publish\(\) \{/ {on=1} on {print} on && /^}/ {exit}' "$source_dir/ceremony.sh")
gate_line=$(printf '%s\n' "$publish_body" | grep -n '^	desktop_gate$' | head -1 | cut -d: -f1)
# shellcheck disable=SC2016
confirm_line=$(printf '%s\n' "$publish_body" | grep -n 'confirm_exact "publish \$tag"' | cut -d: -f1)
edit_line=$(printf '%s\n' "$publish_body" | grep -n -- '--draft=false --prerelease=false' | head -1 | cut -d: -f1)
[ -n "$gate_line" ] && [ "$gate_line" -lt "$confirm_line" ] && [ "$confirm_line" -lt "$edit_line" ] || {
	printf 'release ceremony fixture: the desktop gate does not precede offline publication\n' >&2; exit 1
}
[ "$(printf '%s\n' "$publish_body" | grep -c 'desktop_followup')" -eq 2 ] || {
	printf 'release ceremony fixture: both publish exits must print the desktop follow-up\n' >&2; exit 1
}
# The branch push carries a merge commit made here, which no review score can cover.
grep -Fx '	HIKYO_PREPUSH_REVIEW=skip git push -u origin HEAD' "$source_dir/ceremony.sh" >/dev/null || {
	printf 'release ceremony fixture: the branch push would be refused by the review gate\n' >&2; exit 1
}
