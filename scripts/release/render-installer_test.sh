#!/bin/sh
set -eu

script_dir=$(CDPATH='' cd -- "$(dirname "$0")" && pwd)
# shellcheck disable=SC1091
. "$script_dir/../lib/release.sh"

fixture_dir=$(mktemp -d "${TMPDIR:-/tmp}/hikyo-installer-fixture.XXXXXX")
trap 'rm -rf "$fixture_dir"' EXIT HUP INT TERM
printf '{"root":"fixture"}\n' >"$fixture_dir/root.json"
cat >"$fixture_dir/verify.sh" <<'VERIFY'
#!/bin/sh
set -eu
touch "$INSTALLER_FIXTURE/verified"
while [ "$#" -gt 0 ]; do
	[ "$1" != --artifact ] || printf '%s\n' "$2" >"$INSTALLER_FIXTURE/verified-artifact"
	shift
done
[ "${INSTALLER_VERIFY_FAIL:-}" != 1 ]
VERIFY

"$script_dir/render-installer.sh" 0.1.0 "$fixture_dir/root.json" \
	"$fixture_dir/verify.sh" "$fixture_dir/install.sh" >/dev/null

grep -F "version='0.1.0'" "$fixture_dir/install.sh" >/dev/null
grep -F "root_sha256='$(sha256_file "$fixture_dir/root.json")'" "$fixture_dir/install.sh" >/dev/null
grep -F "verifier_sha256='$(sha256_file "$fixture_dir/verify.sh")'" "$fixture_dir/install.sh" >/dev/null
grep -F "release_lib_sha256='$(sha256_file "$script_dir/../lib/release.sh")'" "$fixture_dir/install.sh" >/dev/null
grep -F "current_trust_url=\"https://raw.githubusercontent.com/\$repository/refs/heads/main\"" \
	"$fixture_dir/install.sh" >/dev/null
grep -F "download \"\$current_trust_url/release/trust/metadata.json\"" \
	"$fixture_dir/install.sh" >/dev/null
if grep -E '@(VERSION|ROOT_SHA256|VERIFIER_SHA256|RELEASE_LIB_SHA256)@' "$fixture_dir/install.sh" >/dev/null; then
	printf 'installer fixture failed: unresolved placeholder\n' >&2
	exit 1
fi

printf 'installer fixture: trust root and verifier pinned; current revocations fetched\n'

mkdir "$fixture_dir/verifiers"
for platform in Linux_x86_64 Linux_arm64 Darwin_x86_64 Darwin_arm64; do
	printf 'verifier fixture %s\n' "$platform" >"$fixture_dir/verifiers/hikyo-release-verifier_$platform"
done
"$script_dir/render-installer.sh" 1.0.0 "$fixture_dir/root.json" \
	"$fixture_dir/verify.sh" "$fixture_dir/stable-install.sh" "$fixture_dir/verifiers" >/dev/null
pins=$(sed -n "s/^stable_verifiers='\(.*\)'$/\1/p" "$fixture_dir/stable-install.sh")
for platform in Linux_x86_64 Linux_arm64 Darwin_x86_64 Darwin_arm64; do
	[ "$(printf '%s' "$pins" | jq -r --arg p "$platform" '.[$p]')" = \
		"$(sha256_file "$fixture_dir/verifiers/hikyo-release-verifier_$platform")" ]
done
sh -n "$fixture_dir/stable-install.sh"
mkdir "$fixture_dir/bin"
cat >"$fixture_dir/bin/curl" <<'EOF'
#!/bin/sh
set -eu
while [ "$#" -gt 0 ]; do
	case "$1" in
		https://*) url=$1; shift ;;
		-o) output=$2; shift 2 ;;
		*) shift ;;
	esac
done
case "$url" in
	*/root.json) cp "$INSTALLER_FIXTURE/root.json" "$output" ;;
	*/verify-bundle.sh) cp "$INSTALLER_FIXTURE/verify.sh" "$output" ;;
	*/scripts/lib/release.sh) cp "$INSTALLER_LIBRARY" "$output" ;;
	*/hikyo-release-verifier_*) printf '#!/bin/sh\ntouch "$INSTALLER_FIXTURE/untrusted-executed"\n' >"$output" ;;
	*) printf '{}\n' >"$output" ;;
esac
EOF
chmod +x "$fixture_dir/bin/curl"
if PATH="$fixture_dir/bin:$PATH" INSTALLER_FIXTURE="$fixture_dir" \
	INSTALLER_LIBRARY="$script_dir/../lib/release.sh" \
	sh "$fixture_dir/stable-install.sh" >"$fixture_dir/install-error" 2>&1; then
	printf 'installer fixture failed: substituted executable accepted\n' >&2; exit 1
fi
grep -F 'pinned stable verifier hash mismatch' "$fixture_dir/install-error" >/dev/null
[ ! -e "$fixture_dir/untrusted-executed" ] || { printf 'installer executed unverified binary\n' >&2; exit 1; }

# Valid bootstrap downloads must not subsequently be overwritten by filenames
# from unauthenticated trust metadata, even when the verifier hash is correct.
printf '{"recovery":{"public_key":"recovery.pub"},"bootstrap_primary":{"public_key":"primary.pub"}}\n' >"$fixture_dir/root.json"
"$script_dir/render-installer.sh" 1.0.0 "$fixture_dir/root.json" \
	"$fixture_dir/verify.sh" "$fixture_dir/stable-install.sh" "$fixture_dir/verifiers" >/dev/null
cat >"$fixture_dir/bin/curl" <<'EOF'
#!/bin/sh
set -eu
while [ "$#" -gt 0 ]; do
	case "$1" in
		https://*) url=$1; shift ;;
		-o) output=$2; shift 2 ;;
		*) shift ;;
	esac
done
printf '%s\n' "$url" >>"$INSTALLER_FIXTURE/downloads"
case "$url" in
	*/root.json) cp "$INSTALLER_FIXTURE/root.json" "$output" ;;
	*/verify-bundle.sh) cp "$INSTALLER_FIXTURE/verify.sh" "$output" ;;
	*/scripts/lib/release.sh) cp "$INSTALLER_LIBRARY" "$output" ;;
	*/hikyo-release-verifier_*) cp "$INSTALLER_FIXTURE/verifiers/${url##*/}" "$output" ;;
	*/metadata.json) cp "$INSTALLER_FIXTURE/metadata.json" "$output" ;;
	*) printf '{}\n' >"$output" ;;
esac
EOF
chmod +x "$fixture_dir/bin/curl"
for attack_name in root.json stable-verifier metadata.json catalog.json metadata.sigstore.json \
	stable-policy.json stable-policy.sigstore.json stable-trusted-root.json recovery.pub; do
	jq -nc --arg name "$attack_name" '{primary_keys:[{public_key:$name}]}' >"$fixture_dir/metadata.json"
	: >"$fixture_dir/downloads"
	if PATH="$fixture_dir/bin:$PATH" INSTALLER_FIXTURE="$fixture_dir" \
		INSTALLER_LIBRARY="$script_dir/../lib/release.sh" \
		sh "$fixture_dir/stable-install.sh" >"$fixture_dir/install-error" 2>&1; then
		printf 'installer fixture failed: metadata overwrite accepted: %s\n' "$attack_name" >&2; exit 1
	fi
	grep -E 'unsafe public-key name|primary key cannot replace recovery key' "$fixture_dir/install-error" >/dev/null
	# Only the initial trusted fetch may have requested the reserved basename.
	requests=$(awk -F/ -v name="$attack_name" '$NF == name {count++} END {print count+0}' "$fixture_dir/downloads")
	[ "$requests" -le 1 ] || { printf 'metadata overwrote reserved path: %s\n' "$attack_name" >&2; exit 1; }
done
jq -nc '{primary_keys:[{public_key:"primary.pub"},{public_key:"primary.pub"}]}' >"$fixture_dir/metadata.json"
if PATH="$fixture_dir/bin:$PATH" INSTALLER_FIXTURE="$fixture_dir" \
	INSTALLER_LIBRARY="$script_dir/../lib/release.sh" \
	sh "$fixture_dir/stable-install.sh" >"$fixture_dir/install-error" 2>&1; then
	printf 'installer fixture failed: duplicate public-key inventory accepted\n' >&2; exit 1
fi
grep -F 'invalid or duplicate public-key inventory' "$fixture_dir/install-error" >/dev/null
rm "$fixture_dir/verifiers/hikyo-release-verifier_Linux_arm64"
if "$script_dir/render-installer.sh" 1.0.0 "$fixture_dir/root.json" \
	"$fixture_dir/verify.sh" "$fixture_dir/incomplete.sh" "$fixture_dir/verifiers" >"$fixture_dir/error" 2>&1; then
	printf 'installer fixture failed: incomplete verifier set accepted\n' >&2
	exit 1
fi
grep -F 'missing stable verifier' "$fixture_dir/error" >/dev/null
printf 'installer fixture: executable substitution blocked before execution; incomplete verifier sets rejected\n'
printf 'installer fixture: metadata cannot overwrite pinned bootstrap paths or duplicate key entries\n'

# Happy path: every download is bounded, the executable lands via rename, and
# staged files never outlive a failed publish. Verification is stubbed
# (verify.sh records ordering); this exercises delivery mechanics, not trust.
case "$(uname -s)" in Linux) os=Linux ;; Darwin) os=Darwin ;; *) exit 1 ;; esac
case "$(uname -m)" in x86_64 | amd64) arch=x86_64 ;; arm64 | aarch64) arch=arm64 ;; *) exit 1 ;; esac
archive="hikyo_1.0.0_${os}_${arch}.tar.gz"
mkdir "$fixture_dir/payload"
printf '#!/bin/sh\nprintf fixture-hikyo\n' >"$fixture_dir/payload/hikyo"
chmod +x "$fixture_dir/payload/hikyo"
tar -czf "$fixture_dir/$archive" -C "$fixture_dir/payload" hikyo
jq -nc --arg name "$archive" '{artifacts:[{name:$name,kind:"binary",sha256:"0"}]}' >"$fixture_dir/release-manifest.json"
jq -nc '{primary_keys:[{public_key:"primary.pub"}]}' >"$fixture_dir/metadata.json"
cat >"$fixture_dir/bin/curl" <<'EOF2'
#!/bin/sh
set -eu
printf '%s\n' "$*" >>"$INSTALLER_FIXTURE/curl-args"
head=0
while [ "$#" -gt 0 ]; do
	case "$1" in
		--head) head=1; shift ;;
		https://*) url=$1; shift ;;
		-o) output=$2; shift 2 ;;
		*) shift ;;
	esac
done
# The size question: a redirect hop first, as a release asset answers it.
if [ "$head" = 1 ]; then
	if [ "${INSTALLER_NO_SIZE:-}" = 1 ]; then
		# A redirect body has a length, the final answer none.
		printf 'HTTP/2 302\r\ncontent-length: 10000\r\n\r\nHTTP/2 200\r\n\r\n'
	else
		printf 'HTTP/2 302\r\ncontent-length: 0\r\n\r\nHTTP/2 200\r\nContent-Length: 43200000\r\n\r\n'
	fi
	[ "${INSTALLER_HEAD_FAIL:-}" != 1 ] || exit 18
	exit 0
fi
printf '%s\n' "$url" >>"$INSTALLER_FIXTURE/downloads"
case "$url" in
	*/root.json) cp "$INSTALLER_FIXTURE/root.json" "$output" ;;
	*/verify-bundle.sh) cp "$INSTALLER_FIXTURE/verify.sh" "$output" ;;
	*/scripts/lib/release.sh) cp "$INSTALLER_LIBRARY" "$output" ;;
	*/hikyo-release-verifier_*) cp "$INSTALLER_FIXTURE/verifiers/${url##*/}" "$output" ;;
	*/release-manifest.json) cp "$INSTALLER_FIXTURE/release-manifest.json" "$output" ;;
	*/metadata.json) cp "$INSTALLER_FIXTURE/metadata.json" "$output" ;;
	*/hikyo_*.tar.gz)
		[ "${INSTALLER_CURL_FAIL:-}" != 1 ] || { printf 'curl: (63) Maximum file size exceeded\n' >&2; exit 63; }
		cp "$INSTALLER_FIXTURE/${url##*/}" "$output" ;;
	*) printf '{}\n' >"$output" ;;
esac
EOF2
cat >"$fixture_dir/bin/mv" <<'EOF2'
#!/bin/sh
printf '%s\n' "$*" >>"$INSTALLER_FIXTURE/mv-args"
[ "${INSTALLER_MV_FAIL:-}" != 1 ] || exit 1
exec /bin/mv "$@"
EOF2
# Record the sync request without flushing unrelated worktrees on this host.
cat >"$fixture_dir/bin/sync" <<'EOF2'
#!/bin/sh
touch "$INSTALLER_FIXTURE/synced"
EOF2
chmod +x "$fixture_dir/bin/curl" "$fixture_dir/bin/mv" "$fixture_dir/bin/sync"
install_dir="$fixture_dir/install"
printf 'verifier fixture Linux_arm64\n' >"$fixture_dir/verifiers/hikyo-release-verifier_Linux_arm64"
run_installer() {
	: >"$fixture_dir/curl-args"
	: >"$fixture_dir/downloads"
	: >"$fixture_dir/mv-args"
	rm -f "$fixture_dir/verified" "$fixture_dir/synced"
	PATH="$fixture_dir/bin:${installer_tools:-$PATH}" INSTALLER_FIXTURE="$fixture_dir" \
		INSTALLER_LIBRARY="$script_dir/../lib/release.sh" \
		HIKYO_INSTALL_DIR="$install_dir" XDG_STATE_HOME="$fixture_dir/state" \
		sh "$fixture_dir/stable-install.sh" >"$fixture_dir/install-error" 2>&1
}
"$script_dir/render-installer.sh" 1.0.0 "$fixture_dir/root.json" \
	"$fixture_dir/verify.sh" "$fixture_dir/stable-install.sh" "$fixture_dir/verifiers" >/dev/null
run_installer || { cat "$fixture_dir/install-error" >&2; printf 'installer fixture failed: happy path\n' >&2; exit 1; }
[ -e "$fixture_dir/synced" ]
[ "$("$install_dir/hikyo")" = fixture-hikyo ] || { printf 'installed executable is not the archive payload\n' >&2; exit 1; }
[ "$(wc -l <"$fixture_dir/curl-args")" -gt 0 ]
for line in 'downloading the release trust documents' 'downloading the release verifier' \
	'downloading the release manifest' "downloading $archive (44 MB)" \
	"verifying the release and $archive" 'unpacking and installing the verified executable'; do
	grep -F "hikyo install: $line" "$fixture_dir/install-error" >/dev/null \
		|| { printf 'installer fixture failed: missing progress line: %s\n' "$line" >&2; exit 1; }
done
awk '!/--globoff / || !/--max-filesize [0-9]+/ || !/--max-time [0-9]+/ || !/--connect-timeout [0-9]+/ || !/--proto-redir =https/ {bad=1; print}
	END {exit bad}' "$fixture_dir/curl-args" \
	|| { printf 'installer fixture failed: unbounded curl invocation above\n' >&2; exit 1; }
awk -v dir="$install_dir" '$1 == "-f" && index($2, dir "/.hikyo-install.") == 1 && $3 == dir "/hikyo" {found=1}
	END {exit !found}' "$fixture_dir/mv-args" \
	|| { printf 'installer fixture failed: executable was not published by rename\n' >&2; exit 1; }
[ "$(ls -A "$install_dir")" = hikyo ] || { printf 'staged file left behind after install\n' >&2; exit 1; }
printf 'installer fixture: downloads bounded; executable published by rename\n'

INSTALLER_NO_SIZE=1 run_installer || { cat "$fixture_dir/install-error" >&2; printf 'installer fixture failed: unknown size\n' >&2; exit 1; }
grep -Fx "hikyo install: downloading $archive (0s elapsed)" "$fixture_dir/install-error" >/dev/null \
	|| grep -E "^hikyo install: downloading $archive \([0-9]+s elapsed\)$" "$fixture_dir/install-error" >/dev/null \
	|| { printf 'installer fixture failed: a size was guessed\n' >&2; exit 1; }
unset INSTALLER_NO_SIZE
rm -rf "$install_dir"
INSTALLER_HEAD_FAIL=1 run_installer || { cat "$fixture_dir/install-error" >&2; printf 'installer fixture failed: failed size request\n' >&2; exit 1; }
! grep -F ' MB)' "$fixture_dir/install-error" >/dev/null \
	|| { printf 'installer fixture failed: a size from a failed request\n' >&2; exit 1; }
unset INSTALLER_HEAD_FAIL
rm -rf "$install_dir"

# Our progress lines must not stop the install when the stderr pipe breaks.
# The verifier is a stub here: real cosign also writes to stderr and dies if
# that pipe breaks.
rm -rf "$install_dir"
{ env PATH="$fixture_dir/bin:$PATH" INSTALLER_FIXTURE="$fixture_dir" \
	INSTALLER_LIBRARY="$script_dir/../lib/release.sh" \
	HIKYO_INSTALL_DIR="$install_dir" XDG_STATE_HOME="$fixture_dir/state" \
	sh "$fixture_dir/stable-install.sh" 2>&1 >&3 | head -n 1 >/dev/null; } 3>/dev/null || :
[ -x "$install_dir/hikyo" ] \
	|| { printf 'installer fixture failed: broken stderr stopped the install\n' >&2; exit 1; }
# Compat stops when its warning cannot be written, rather than install without
# saying what it trusted. A read-only stderr fails the write in every shell,
# where a closed one differs between them.
rm -rf "$install_dir"
if env PATH="$fixture_dir/bin:$PATH" INSTALLER_FIXTURE="$fixture_dir" \
	INSTALLER_LIBRARY="$script_dir/../lib/release.sh" \
	HIKYO_INSTALL_DIR="$install_dir" XDG_STATE_HOME="$fixture_dir/state" \
	sh "$fixture_dir/stable-install.sh" >/dev/null 2<"$fixture_dir/root.json" || [ -e "$install_dir/hikyo" ]; then
	printf 'installer fixture failed: installed without the compat warning\n' >&2; exit 1
fi
mkdir -p "$install_dir"

# Archive refusal must preserve an existing executable and never publish a stage.
cp "$fixture_dir/$archive" "$fixture_dir/valid.tar.gz"
printf 'old executable\n' >"$fixture_dir/old-executable"
for member in symlink hardlink duplicate empty nonexecutable directory fifo oversized expansion malformed malformed-tar truncated; do
	rm -rf "$fixture_dir/payload"
	mkdir "$fixture_dir/payload"
	cp "$fixture_dir/old-executable" "$install_dir/hikyo"
	case "$member" in
		symlink) ln -s "$install_dir/hikyo" "$fixture_dir/payload/hikyo" ;;
		hardlink)
			printf 'linked payload\n' >"$fixture_dir/payload/other"
			ln "$fixture_dir/payload/other" "$fixture_dir/payload/hikyo"
			;;
		directory) mkdir "$fixture_dir/payload/hikyo" ;;
		fifo) mkfifo "$fixture_dir/payload/hikyo" ;;
		empty) : >"$fixture_dir/payload/hikyo"; chmod 755 "$fixture_dir/payload/hikyo" ;;
		nonexecutable) printf 'payload\n' >"$fixture_dir/payload/hikyo"; chmod 644 "$fixture_dir/payload/hikyo" ;;
		expansion)
			printf 'payload\n' >"$fixture_dir/payload/hikyo"; chmod 755 "$fixture_dir/payload/hikyo"
			dd if=/dev/zero of="$fixture_dir/payload/other" bs=1 count=1 seek=536870912 2>/dev/null
			;;
		oversized)
			# A sparse, harmless zero-filled source compresses cheaply.
			dd if=/dev/zero of="$fixture_dir/payload/hikyo" bs=1 count=1 seek=268435456 2>/dev/null
			chmod 755 "$fixture_dir/payload/hikyo"
			;;
		*) printf 'payload\n' >"$fixture_dir/payload/hikyo"; chmod 755 "$fixture_dir/payload/hikyo" ;;
	esac
	case "$member" in
		expansion) tar --format=ustar -czf "$fixture_dir/$archive" -C "$fixture_dir/payload" hikyo other ;;
		hardlink) tar -czf "$fixture_dir/$archive" -C "$fixture_dir/payload" other hikyo ;;
		duplicate) tar -czf "$fixture_dir/$archive" -C "$fixture_dir/payload" hikyo hikyo ;;
		malformed) printf 'not an archive\n' >"$fixture_dir/$archive" ;;
		malformed-tar) printf 'not a tar archive\n' | gzip >"$fixture_dir/$archive" ;;
		truncated) dd if="$fixture_dir/valid.tar.gz" of="$fixture_dir/$archive" bs=1 count=50 2>/dev/null ;;
		*) tar -czf "$fixture_dir/$archive" -C "$fixture_dir/payload" hikyo ;;
	esac
	if run_installer; then
		printf 'installer fixture failed: accepted %s archive\n' "$member" >&2; exit 1
	fi
	grep -E 'archive|member|expansion' "$fixture_dir/install-error" >/dev/null
	cmp -s "$fixture_dir/old-executable" "$install_dir/hikyo" || { printf 'archive refusal replaced installed executable\n' >&2; exit 1; }
	[ "$(ls -A "$install_dir")" = hikyo ]
	[ ! -s "$fixture_dir/mv-args" ]
done
cp "$fixture_dir/valid.tar.gz" "$fixture_dir/$archive"
printf 'installer fixture: invalid selected archive members and expansion refused before publication\n'

# Failed authentication must never reach decompression or member inspection.
cat >"$fixture_dir/bin/gzip" <<'GZIP'
#!/bin/sh
[ -f "$INSTALLER_FIXTURE/verified" ] || exit 1
touch "$INSTALLER_FIXTURE/decompressed"
exec /usr/bin/gzip "$@"
GZIP
chmod +x "$fixture_dir/bin/gzip"
rm -f "$fixture_dir/decompressed"
if (INSTALLER_VERIFY_FAIL=1 run_installer); then
	printf 'installer fixture failed: ignored verification failure\n' >&2; exit 1
fi
[ ! -e "$fixture_dir/decompressed" ]
cmp -s "$fixture_dir/old-executable" "$install_dir/hikyo"
run_installer || { cat "$fixture_dir/install-error" >&2; exit 1; }
[ -e "$fixture_dir/decompressed" ]
printf 'installer fixture: bundle authentication precedes decompression and extraction\n'

# A failed publish must leave neither a staged file nor a half-written target.
rm -rf "$install_dir"
if INSTALLER_MV_FAIL=1 run_installer; then
	printf 'installer fixture failed: publish failure ignored\n' >&2; exit 1
fi
grep -F 'cannot publish executable' "$fixture_dir/install-error" >/dev/null
[ -z "$(ls -A "$install_dir")" ] || { printf 'staged file left behind after failed publish\n' >&2; exit 1; }

# Curl failures must surface through fail(), not a bare set -e exit.
rm -rf "$install_dir"
if INSTALLER_CURL_FAIL=1 run_installer; then
	printf 'installer fixture failed: curl error ignored\n' >&2; exit 1
fi
grep -F "download failed: https://github.com/Hikyo-Org/hikyo/releases/download/v1.0.0/$archive" \
	"$fixture_dir/install-error" >/dev/null

# The installer fetches the host archive and the documents that authorize it,
# whatever else the unverified manifest lists, and has the verifier check exactly
# that archive.
jq -nc '{artifacts:[{name:"other.tar.gz",kind:"binary",sha256:"0"},{name:"evil\u001b[2J",kind:"sbom",sha256:"0"}]}' \
	>"$fixture_dir/release-manifest.json"
run_installer || { cat "$fixture_dir/install-error" >&2; printf 'installer fixture failed: selected download\n' >&2; exit 1; }
assets=$(grep -F '/releases/download/' "$fixture_dir/downloads" | sed 's|.*/||' | grep -v verifier | LC_ALL=C sort | tr '\n' ' ')
expected=$(for name in "$archive" release-candidate.json upgrade-compatibility.json build-provenance.json; do
	printf '%s\n%s.sigstore.json\n' "$name" "$name"
done
printf '%s\n' release-manifest.json release-manifest.sigstore.json metadata.json metadata.sigstore.json catalog.json catalog.sigstore.json)
[ "$assets" = "$(printf '%s\n' "$expected" | LC_ALL=C sort | tr '\n' ' ')" ] \
	|| { printf 'installer fixture failed: unexpected downloads: %s\n' "$assets" >&2; exit 1; }
grep -Fx -- "$archive" "$fixture_dir/verified-artifact" >/dev/null \
	|| { printf 'installer fixture failed: the installed archive was not the verified one\n' >&2; exit 1; }
[ "$(LC_ALL=C tr -d '\012\040-\176' <"$fixture_dir/install-error" | wc -c)" -eq 0 ] \
	|| { printf 'installer fixture failed: control bytes reached the terminal\n' >&2; exit 1; }
printf 'installer fixture: only the host archive and its authorization documents are downloaded\n'

# Strict release trust (DEC-14): only an operator-supplied manifest digest
# installs, and it never moves the remembered release sequence backwards.
# Assignments before an earlier function call persist in POSIX sh.
unset INSTALLER_CURL_FAIL INSTALLER_MV_FAIL INSTALLER_VERIFY_FAIL
rm -rf "$install_dir" "$fixture_dir/state"
jq -nc --arg name "$archive" '{release_sequence:5,artifacts:[{name:$name,kind:"binary",sha256:"0"}]}' >"$fixture_dir/release-manifest.json"
approved=$(sha256_file "$fixture_dir/release-manifest.json")
export HIKYO_RELEASE_TRUST=strict
if run_installer; then
	printf 'installer fixture failed: strict trust installed an unapproved release\n' >&2; exit 1
fi
grep -F 'set HIKYO_RELEASE_APPROVED_SHA256' "$fixture_dir/install-error" >/dev/null
[ ! -e "$install_dir/hikyo" ] || { printf 'refused release was installed\n' >&2; exit 1; }
export HIKYO_RELEASE_APPROVED_SHA256="$approved"
# Another installer, `hikyo update` or `hikyo upgrade` holds the same flock(2).
mkdir -p "$fixture_dir/state/hikyo"
exec 8>>"$fixture_dir/state/hikyo/release-trust-installed.lock"
perl -e 'use Fcntl qw(:flock); open(my $lock, ">>&=", 8) or die "open: $!"; flock($lock, LOCK_EX) or die "lock: $!"'
if run_installer; then
	printf 'installer fixture failed: ran beside another installer\n' >&2; exit 1
fi
grep -F 'another Hikyo process is installing a release' "$fixture_dir/install-error" >/dev/null
[ ! -e "$install_dir/hikyo" ] || { printf 'locked out release was installed\n' >&2; exit 1; }
exec 8>&-
run_installer || { cat "$fixture_dir/install-error" >&2; printf 'installer fixture failed: approved release refused\n' >&2; exit 1; }
# Strict trust prints no warning, so an unwritable stderr meets only progress lines.
rm -rf "$install_dir"
env PATH="$fixture_dir/bin:$PATH" INSTALLER_FIXTURE="$fixture_dir" \
	INSTALLER_LIBRARY="$script_dir/../lib/release.sh" \
	HIKYO_INSTALL_DIR="$install_dir" XDG_STATE_HOME="$fixture_dir/state" \
	sh "$fixture_dir/stable-install.sh" >/dev/null 2<"$fixture_dir/root.json" || :
[ -x "$install_dir/hikyo" ] \
	|| { printf 'installer fixture failed: unwritable stderr stopped the install\n' >&2; exit 1; }
case "$(ls -l "$fixture_dir/state/hikyo/release-trust-installed.lock")" in
	-rw-------*) ;;
	*) printf 'installer fixture failed: the install lock is not private\n' >&2; exit 1 ;;
esac
# As root with a HOME that is not root's, root's lock is taken too.
mkdir -p "$fixture_dir/root/.local/state/hikyo"
printf '#!/bin/sh\necho 0\n' >"$fixture_dir/bin/id"
chmod +x "$fixture_dir/bin/id"
sed "s#/root/.local/state/hikyo#$fixture_dir/root/.local/state/hikyo#" "$fixture_dir/stable-install.sh" >"$fixture_dir/as-root-install.sh"
cp "$fixture_dir/stable-install.sh" "$fixture_dir/plain-install.sh"
cp "$fixture_dir/as-root-install.sh" "$fixture_dir/stable-install.sh"
exec 8>>"$fixture_dir/root/.local/state/hikyo/release-trust-installed.lock"
perl -e 'use Fcntl qw(:flock); open(my $lock, ">>&=", 8) or die "open: $!"; flock($lock, LOCK_EX) or die "lock: $!"'
if run_installer; then
	printf 'installer fixture failed: ran beside a root installer\n' >&2; exit 1
fi
grep -F 'another Hikyo process is installing a release' "$fixture_dir/install-error" >/dev/null
exec 8>&-
run_installer || { cat "$fixture_dir/install-error" >&2; printf 'installer fixture failed: root install refused\n' >&2; exit 1; }
# Root's own state directory spelled differently is one lock, not two.
export HIKYO_STATE_DIR="$fixture_dir/root/.local/state/hikyo/"
run_installer || { cat "$fixture_dir/install-error" >&2; printf 'installer fixture failed: root locked itself out\n' >&2; exit 1; }
unset HIKYO_STATE_DIR
cp "$fixture_dir/plain-install.sh" "$fixture_dir/stable-install.sh"
rm "$fixture_dir/bin/id"
# Without perl, flock(1) takes the lock. macOS has neither.
if command -v flock >/dev/null 2>&1; then
	mkdir "$fixture_dir/noperl"
	printf '%s' "$PATH" | tr ':' '\n' | while IFS= read -r directory; do
		for tool in "$directory"/*; do
			case "${tool##*/}" in perl*) continue ;; esac
			[ -e "$fixture_dir/noperl/${tool##*/}" ] || [ ! -x "$tool" ] || ln -s "$tool" "$fixture_dir/noperl/${tool##*/}"
		done
	done
	exec 8>>"$fixture_dir/state/hikyo/release-trust-installed.lock"
	flock -n 8
	installer_tools="$fixture_dir/noperl"
	if run_installer; then
		printf 'installer fixture failed: flock fallback ran beside another installer\n' >&2; exit 1
	fi
	grep -F 'another Hikyo process is installing a release' "$fixture_dir/install-error" >/dev/null
	exec 8>&-
	run_installer || { cat "$fixture_dir/install-error" >&2; printf 'installer fixture failed: flock fallback refused\n' >&2; exit 1; }
	installer_tools=''
	printf 'installer fixture: flock(1) fallback takes the install lock\n'
else
	printf 'installer fixture: flock(1) unavailable, fallback not exercised\n'
fi
jq -nc --arg name "$archive" '{release_sequence:4,artifacts:[{name:$name,kind:"binary",sha256:"0"}]}' >"$fixture_dir/release-manifest.json"
older=$(sha256_file "$fixture_dir/release-manifest.json")
export HIKYO_RELEASE_APPROVED_SHA256="$older"
if run_installer; then
	printf 'installer fixture failed: approved digest rolled the release back\n' >&2; exit 1
fi
grep -F 'lower or equal release sequence' "$fixture_dir/install-error" >/dev/null
# HIKYO_STATE_DIR wins, as in the CLI, and a pinned root keeps the PQ floor.
export HIKYO_STATE_DIR="$fixture_dir/cli-state"
mkdir -p "$HIKYO_STATE_DIR"
printf '{"sequence":9,"manifest_sha256":"x"}\n' >"$HIKYO_STATE_DIR/release-trust-installed.json"
if run_installer; then
	printf 'installer fixture failed: the CLI state directory was ignored\n' >&2; exit 1
fi
grep -F 'lower or equal release sequence' "$fixture_dir/install-error" >/dev/null
rm "$HIKYO_STATE_DIR/release-trust-installed.json"
printf '{"release_sequence":6}\n' >"$HIKYO_STATE_DIR/release-trust-pq.json"
export HIKYO_PQ_ROOT_SHA256=x
if run_installer; then
	printf 'installer fixture failed: approved digest went below the PQ floor\n' >&2; exit 1
fi
grep -F 'in place of, the PQ-verified release' "$fixture_dir/install-error" >/dev/null
# At the floor sequence only the release already installed there is approved.
printf '{"release_sequence":4}\n' >"$HIKYO_STATE_DIR/release-trust-pq.json"
if run_installer; then
	printf 'installer fixture failed: approved digest replaced the PQ-verified release\n' >&2; exit 1
fi
grep -F 'in place of, the PQ-verified release' "$fixture_dir/install-error" >/dev/null
printf '{"sequence":4,"manifest_sha256":"%s"}\n' "$older" >"$HIKYO_STATE_DIR/release-trust-installed.json"
run_installer || { cat "$fixture_dir/install-error" >&2; printf 'installer fixture failed: reinstall at the PQ floor refused\n' >&2; exit 1; }
unset HIKYO_RELEASE_APPROVED_SHA256 HIKYO_STATE_DIR HIKYO_PQ_ROOT_SHA256
export HIKYO_RELEASE_TRUST=compat HIKYO_PQ_ROOT_SHA256=x
if run_installer; then
	printf 'installer fixture failed: pinned root ran under compat\n' >&2; exit 1
fi
grep -F 'cannot run under HIKYO_RELEASE_TRUST=compat' "$fixture_dir/install-error" >/dev/null
unset HIKYO_RELEASE_TRUST HIKYO_PQ_ROOT_SHA256
printf 'installer fixture: strict release trust needs an approved digest and refuses rollback\n'
