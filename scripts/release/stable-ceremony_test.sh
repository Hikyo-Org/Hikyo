#!/bin/sh
set -eu
script_dir=$(CDPATH='' cd -- "$(dirname "$0")" && pwd)
"$script_dir/require-config-rollout-rehearsal_test.sh"
fixture=$(mktemp -d "${TMPDIR:-/tmp}/hikyo-online-ceremony.XXXXXX")
trap 'rm -rf "$fixture"' EXIT HUP INT TERM
mkdir -p "$fixture/repo/scripts/release" "$fixture/repo/scripts/lib" "$fixture/repo/scripts/git" \
  "$fixture/repo/scripts/ci" "$fixture/repo/release/trust/nightly" "$fixture/bin" "$fixture/state"
cp "$script_dir/stable-ceremony.sh" "$fixture/repo/scripts/release/"
cp "$script_dir/../lib/release.sh" "$fixture/repo/scripts/lib/"
cp "$script_dir/release-channel.sh" "$fixture/repo/scripts/release/"
cat >"$fixture/repo/scripts/release/publish-desktop-draft.sh" <<'SH'
#!/bin/sh
set -eu
printf 'desktop helper %s state=%s\n' "$*" "${HIKYO_RELEASE_TRUST_STATE:-unset}" >>"$FIXTURE_LOG"
[ "$FIXTURE_MODE" != desktop-fails ] || [ "${1:-}" = --check-only ]
[ "$FIXTURE_MODE" != desktop-check-fails ] || [ "${1:-}" != --check-only ]
SH
chmod +x "$fixture/repo/scripts/release/publish-desktop-draft.sh"
cat >"$fixture/repo/scripts/release/publish-stable-draft.sh" <<'SH'
#!/bin/sh
set -eu
printf 'publication helper %s state=%s\n' "$*" "$HIKYO_RELEASE_TRUST_STATE" >>"$FIXTURE_LOG"
SH
chmod +x "$fixture/repo/scripts/release/publish-stable-draft.sh"
cat >"$fixture/repo/scripts/release/verify-stable-oci.sh" <<'SH'
#!/bin/sh
printf 'oci %s\n' "$*" >>"$FIXTURE_LOG"
[ "$FIXTURE_MODE" != bad-image ]
SH
chmod +x "$fixture/repo/scripts/release/verify-stable-oci.sh"
# The source checks run twice: with the review, and again right before the signature.
cat >"$fixture/repo/scripts/release/require-signed-tag.sh" <<'SH'
#!/bin/sh
set -eu
printf 'signed-tag %s\n' "$*" >>"$FIXTURE_LOG"
[ "$FIXTURE_MODE" != unsigned-tag ] || exit 1
[ "$FIXTURE_MODE" != tag-moves ] || [ "$(grep -c '^signed-tag' "$FIXTURE_LOG")" -lt 2 ]
# A daily macOS run gets a Mac between the review and the signature.
if [ "$FIXTURE_MODE" = macos-works ] && [ "$(grep -c '^signed-tag' "$FIXTURE_LOG")" -ge 2 ]; then
  printf 'macOS run 501 is testing this commit; wait until it is finished\n' >&2
  exit 1
fi
SH
cat >"$fixture/repo/scripts/release/require-release-run.sh" <<'SH'
#!/bin/sh
set -eu
printf 'release-run %s\n' "$*" >>"$FIXTURE_LOG"
[ "$FIXTURE_MODE" != failed-run ]
SH
chmod +x "$fixture/repo/scripts/release/require-signed-tag.sh" "$fixture/repo/scripts/release/require-release-run.sh"
printf 'trusted root\n' >"$fixture/repo/release/trust/nightly/trusted-root.json"
# The three gates build runs before it signs: each logs its arguments, and the last two can refuse.
for helper in require-synced-trust.sh require-green-main.sh require-config-rollout-rehearsal.sh; do
  cat >"$fixture/repo/scripts/release/$helper" <<SH
#!/bin/sh
set -eu
printf '$helper %s\n' "\$*" >>"\$FIXTURE_LOG"
[ "\$FIXTURE_MODE-$helper" != green-red-require-green-main.sh ] || exit 1
[ "\$FIXTURE_MODE-$helper" != rehearsal-red-require-config-rollout-rehearsal.sh ] || exit 1
[ "\$FIXTURE_MODE-$helper" != other-draft-require-synced-trust.sh ] || exit 1
SH
  chmod +x "$fixture/repo/scripts/release/$helper"
done
for helper in git/install-hooks.sh ci/check-commit-signatures.sh; do
  printf '#!/bin/sh\nexit 0\n' >"$fixture/repo/scripts/$helper"
  chmod +x "$fixture/repo/scripts/$helper"
done
cat >"$fixture/bin/git" <<'SH'
#!/bin/sh
set -eu
printf 'git %s\n' "$*" >>"$FIXTURE_LOG"
case "$*" in
  'status --porcelain') [ "$FIXTURE_MODE" != dirty ] || printf ' M user-file\n' ;;
  # clean_main fetches first, so the second fetch belongs to the source check.
  'fetch --stdin origin main') cat >>"$FIXTURE_LOG.refspecs"; [ "$FIXTURE_MODE" != fetch-fails ] || [ "$(grep -c '^git fetch' "$FIXTURE_LOG")" -lt 2 ] ;;
  'fetch '*) [ "$FIXTURE_MODE" != fetch-fails ] || [ "$(grep -c '^git fetch' "$FIXTURE_LOG")" -lt 2 ] ;;
  'merge-base --is-ancestor '*) [ "$FIXTURE_MODE" != off-main ] ;;
  'log -1 '*) printf 'reviewed commit subject\n' ;;
  'show-ref --verify --quiet refs/tags/'*) exit 1 ;;
  'ls-remote --tags '*) ;;
  'ls-remote --refs --tags origin refs/tags/v*-nightly.*')
    printf '3333333333333333333333333333333333333333\trefs/tags/v1.1.0-nightly.20270101.175.g11111111\n' ;;
  'for-each-ref --merged '*) printf 'refs/tags/v1.1.0-nightly.20270101.175.g11111111\n' ;;
  'tag '*) ;;
  'config --get commit.gpgsign') printf 'true\n' ;;
  'show-ref --verify --quiet refs/heads/'*) case "$FIXTURE_MODE" in existing*|unrelated|different-policy|diverged|setup-ledger|sync-*) exit 0 ;; *) exit 1 ;; esac ;;
  'ls-remote --heads '*) case "$FIXTURE_MODE" in existing*|unrelated|different-policy|diverged|setup-ledger|sync-*) printf '2222222222222222222222222222222222222222 refs/heads/release/authorize-stable-workflow\n' ;; esac ;;
  'rev-parse refs/remotes/'*) printf '2222222222222222222222222222222222222222\n' ;;
  'rev-parse release/'*) if [ "$FIXTURE_MODE" = diverged ]; then printf '3333333333333333333333333333333333333333\n'; else printf '2222222222222222222222222222222222222222\n'; fi ;;
  'rev-parse origin/main') if [ "$FIXTURE_MODE" = main-moves ] && [ "$(grep -c '^git fetch --stdin origin main' "$FIXTURE_LOG")" -ge 3 ]; then printf '4444444444444444444444444444444444444444\n'; else printf '1111111111111111111111111111111111111111\n'; fi ;;
  'rev-parse '*|'merge-base '*) printf '1111111111111111111111111111111111111111\n' ;;
  'diff '*)
    case "$FIXTURE_MODE" in existing-rename|existing-gitlink)
      # Real git on a real change, so the ceremony's own flags decide what is listed.
      for arg in "$@"; do
        case "$arg" in --*) set -- "$@" "$arg" ;; esac
        shift
      done
      "$REAL_GIT" -C "$REAL_DIFF_ROOT/$FIXTURE_MODE" diff --find-renames "$@" HEAD~1 HEAD
      exit ;;
    esac
    [ "$FIXTURE_MODE" != existing-dash-path ] || { printf -- '-v\nrelease/trust/stable-policy.json\ndocs/x\n'; exit; }
    case "$FIXTURE_MODE" in
      sync-*) printf 'release/trust/metadata.json\nrelease/trust/catalog.json\ndocs/status/ledger.json\ndocs/status/README.md\nREADME.md\n' ;;
      *) printf 'release/trust/stable-policy.json\nrelease/trust/stable-policy.sigstore.json\nrelease/trust/stable-trusted-root.json\n' ;;
    esac
    case "$FIXTURE_MODE" in unrelated|sync-unrelated) printf 'user-file\n' ;; setup-ledger) printf 'docs/status/ledger.json\n' ;; esac ;;
  'worktree add --detach '*)
    directory=$4
    mkdir "$directory"
    cp -R "$FIXTURE_SOURCE/." "$directory/"
    for name in metadata.json metadata.sigstore.json catalog.json catalog.sigstore.json; do
      printf 'published\n' >"$directory/release/trust/$name"
    done
    printf '{"schema":"test-policy"}\n' >"$directory/release/trust/stable-policy.json"
    [ "$FIXTURE_MODE" != different-policy ] || printf '{"schema":"other-policy"}\n' >"$directory/release/trust/stable-policy.json"
    printf 'existing recovery signature\n' >"$directory/release/trust/stable-policy.sigstore.json"
    cp "$directory/release/trust/nightly/trusted-root.json" "$directory/release/trust/stable-trusted-root.json" ;;
  'worktree remove '*) ;;
  # The real pre-push hook refuses a branch without a review score unless told to skip.
  'push origin HEAD:refs/heads/'*) [ "${HIKYO_PREPUSH_REVIEW:-}" = skip ] && [ "$FIXTURE_MODE" != existing-push-fails ] ;;
  'push '*) [ "$FIXTURE_MODE" != existing-push-fails ] ;;
  *) printf 'unexpected git mutation: %s\n' "$*" >&2; exit 2 ;;
esac
SH
cat >"$fixture/bin/go" <<'SH'
#!/bin/sh
set -eu
printf 'go %s\n' "$*" >>"$FIXTURE_LOG"
case "$*" in
  *' run -p 2 ./scripts/ci/source-proof --repository owner/repo --mode main --commit '*) exit 0 ;;
  'run ./scripts/release/stable policy '*)
    for output; do :; done
    printf '{"schema":"test-policy"}\n' >"$output" ;;
  'run ./scripts/release/stable preflight '*)
    case "$FIXTURE_MODE" in inactive|invalid-signature) exit 1 ;; esac ;;
  'run ./scripts/release/stable verify-draft '*) [ "$FIXTURE_MODE" != bad-draft ] ;;
  'run ./scripts/release/stable prepare '*)
    for output; do :; done
    mkdir "$output"
    printf '{"sequence":2}\n' >"$output/metadata.json"
    printf '{"sequence":2}\n' >"$output/catalog.json" ;;
  'run ./scripts/release/stable verify '*)
    case "$*" in *' --trust-only '*) [ "$FIXTURE_MODE" != old-trust ] || exit 1 ;; *) [ "$FIXTURE_MODE" != bad-release ] || exit 1 ;; esac
    # An unpublished draft is checked against a copy of the remembered trust state.
    [ ! -f "${HIKYO_RELEASE_TRUST_STATE:-}" ] || for argument; do
      case "$argument" in */state.json) cmp -s "$argument" "$HIKYO_RELEASE_TRUST_STATE" || exit 1 ;; esac
    done ;;
  'run ./scripts/release/stable candidate '*) ;;
  *) printf 'unexpected go command\n' >&2; exit 2 ;;
esac
SH
cat >"$fixture/bin/gh" <<'SH'
#!/bin/sh
set -eu
printf 'gh %s\n' "$*" >>"$FIXTURE_LOG"
case "$*" in
  'api '*) printf 'true\n' ;;
  'pr list '*) printf '[{"url":"https://example.test/existing-pr"}]\n' ;;
  'release view '*assets*)
    printf 'assets\n' >>"$FIXTURE_LOG.assets"
    [ "$FIXTURE_MODE" != unreadable-draft ] || exit 1
    [ "$FIXTURE_MODE" != empty-answer ] || exit 0
    [ "$FIXTURE_MODE" != draft-changes ] || [ "$(wc -l <"$FIXTURE_LOG.assets")" -lt 2 ] || printf 'replaced asset\n' >>"$FIXTURE_DRAFT/release-manifest.json"
    cksum "$FIXTURE_DRAFT"/* ;;
  'release view '*) [ -d "${FIXTURE_DRAFT:-}" ] && printf 'true\n' || printf 'false\n' ;;
  'release upload '*)
    for file; do :; done
    [ "$FIXTURE_MODE" != upload-fails ] || [ "${file##*/}" != catalog.json ] || exit 1
    cp "$file" "$FIXTURE_DRAFT/"
    [ "$FIXTURE_MODE" != upload-corrupts ] || printf 'x' >>"$FIXTURE_DRAFT/${file##*/}" ;;
  'release download '*)
    for directory; do :; done
    if [ -d "${FIXTURE_DRAFT:-}" ]; then cp "$FIXTURE_DRAFT/"* "$directory/"; exit; fi
    printf '{"source_commit":"1111111111111111111111111111111111111111"}\n' >"$directory/release-manifest.json"
    for name in metadata.json metadata.sigstore.json catalog.json catalog.sigstore.json; do
      printf 'published\n' >"$directory/$name"
    done ;;
  *) printf 'unexpected GitHub mutation\n' >&2; exit 2 ;;
esac
SH
cat >"$fixture/bin/signer" <<'SH'
#!/bin/sh
set -eu
printf 'signer called\n' >>"$FIXTURE_LOG"
printf 'signer %s %s %s\n' "$1" "$2" "${3##*/}" >>"$FIXTURE_LOG"
[ "$FIXTURE_MODE-${3##*/}" != signer-fails-catalog.json ] || exit 1
# As with real keys, no two signatures over the same bytes are equal.
printf 'fixture signature %s\n' "$(wc -l <"$FIXTURE_LOG")" >"$4"
SH
cat >"$fixture/bin/diff" <<SH
#!/bin/sh
[ "\$FIXTURE_MODE" != diff-fails ] || exit 2
exec $(command -v diff) "\$@"
SH
chmod +x "$fixture/bin/"*
# Real trust branches: a rename from an unrelated file onto an allowed path (content equal to
# the proposal), and a gitlink change that the user's diff.ignoreSubmodules would hide.
REAL_GIT=$(command -v git)
REAL_DIFF_ROOT="$fixture/real-diff"
real_git() { repo=$1; shift; "$REAL_GIT" -C "$REAL_DIFF_ROOT/$repo" -c user.name=t -c user.email=t@example.com -c commit.gpgsign=false -c core.hooksPath=/dev/null "$@"; }
for repo in existing-rename existing-gitlink; do "$REAL_GIT" init -q "$REAL_DIFF_ROOT/$repo"; done
cp "$fixture/repo/release/trust/nightly/trusted-root.json" "$REAL_DIFF_ROOT/existing-rename/user-file"
real_git existing-rename add user-file
real_git existing-rename commit -qm base
mkdir -p "$REAL_DIFF_ROOT/existing-rename/release/trust"
real_git existing-rename mv user-file release/trust/stable-trusted-root.json
real_git existing-rename commit -qm rename
real_git existing-gitlink config diff.ignoreSubmodules all
real_git existing-gitlink update-index --add --cacheinfo 160000,1111111111111111111111111111111111111111,user-module
real_git existing-gitlink commit -qm base
real_git existing-gitlink update-index --cacheinfo 160000,2222222222222222222222222222222222222222,user-module
real_git existing-gitlink commit -qm bump
export REAL_GIT REAL_DIFF_ROOT
export PATH="$fixture/bin:$PATH" FIXTURE_LOG="$fixture/log" FIXTURE_SOURCE="$fixture/repo"
export HIKYO_RELEASE_STATE_DIR="$fixture/state" HIKYO_RECOVERY_SIGNER="$fixture/bin/signer"
ceremony="$fixture/repo/scripts/release/stable-ceremony.sh"
export FIXTURE_MODE=valid
: >"$FIXTURE_LOG"
"$ceremony" --help >"$fixture/output"
grep -F 'no USB media or network disconnection' "$fixture/output" >/dev/null
[ ! -s "$FIXTURE_LOG" ] || { printf 'ceremony fixture: help performed external work\n' >&2; exit 1; }
for command in 'unknown' 'publish 1.0.0 badhash'; do
  # Intentional argument splitting: fixture commands contain no user data.
  # shellcheck disable=SC2086
  if "$ceremony" $command >"$fixture/output" 2>&1; then exit 1; fi
done
for FIXTURE_MODE in dirty inactive; do
  export FIXTURE_MODE
  if "$ceremony" build 1.0.0 >"$fixture/output" 2>&1; then exit 1; fi
done
# build runs the rehearsal gate for the exact commit, after the green-main gate and
# before it builds a candidate or signs a tag; a red rehearsal stops it there.
commit=1111111111111111111111111111111111111111
export FIXTURE_MODE=valid
: >"$FIXTURE_LOG"
printf 'build v1.0.0 at %s\n' "$commit" | "$ceremony" build 1.0.0 >"$fixture/output" 2>&1 || { cat "$fixture/output" >&2; exit 1; }
grep -Fx "require-config-rollout-rehearsal.sh Hikyo-Org/Hikyo $commit" "$FIXTURE_LOG" >/dev/null || { printf 'ceremony fixture: build skipped the rehearsal gate\n' >&2; exit 1; }
line_of() { grep -n -- "$1" "$FIXTURE_LOG" | head -n 1 | cut -d: -f1; }
[ "$(line_of '^require-green-main.sh ')" -lt "$(line_of '^require-config-rollout-rehearsal.sh ')" ] &&
  [ "$(line_of '^require-config-rollout-rehearsal.sh ')" -lt "$(line_of '^go run ./scripts/release/stable candidate')" ] &&
  [ "$(line_of '^go run ./scripts/release/stable candidate')" -lt "$(line_of '^git tag -s v1.0.0')" ] ||
  { printf 'ceremony fixture: build gates ran out of order\n' >&2; exit 1; }
# The green-main gate also holds the macOS run of the commit: its refusal stops the build.
FIXTURE_MODE=green-red
export FIXTURE_MODE
: >"$FIXTURE_LOG"
if printf 'build v1.0.0 at %s\n' "$commit" | "$ceremony" build 1.0.0 >"$fixture/output" 2>&1; then exit 1; fi
grep -Fx "require-green-main.sh Hikyo-Org/Hikyo $commit" "$FIXTURE_LOG" >/dev/null || { printf 'ceremony fixture: a red commit stopped before the green-main gate\n' >&2; exit 1; }
if grep -E '^(git (tag|push)|go run ./scripts/release/stable candidate)' "$FIXTURE_LOG" >/dev/null; then
  printf 'ceremony fixture: a red commit was still built or signed\n' >&2; exit 1
fi
FIXTURE_MODE=rehearsal-red
export FIXTURE_MODE
: >"$FIXTURE_LOG"
if printf 'build v1.0.0 at %s\n' "$commit" | "$ceremony" build 1.0.0 >"$fixture/output" 2>&1; then exit 1; fi
# The gate must have run, so the refusal below is the rehearsal's and not an earlier step's.
grep -Fx "require-config-rollout-rehearsal.sh Hikyo-Org/Hikyo $commit" "$FIXTURE_LOG" >/dev/null || { printf 'ceremony fixture: a red rehearsal build stopped before the gate\n' >&2; exit 1; }
if grep -E '^(git (tag|push)|go run ./scripts/release/stable candidate)' "$FIXTURE_LOG" >/dev/null; then
  printf 'ceremony fixture: a red rehearsal still built or signed\n' >&2; exit 1
fi
export FIXTURE_MODE=valid
if printf 'decline\n' | "$ceremony" setup >"$fixture/output" 2>&1; then exit 1; fi
if grep -E '^signer|^git (commit|push|tag)|^gh' "$FIXTURE_LOG" >/dev/null; then
  printf 'ceremony fixture: refusal caused signing or publication\n' >&2; exit 1
fi
export FIXTURE_MODE=invalid-signature
if printf 'authorize stable release workflow\n' | "$ceremony" setup >"$fixture/output" 2>&1; then exit 1; fi
[ ! -e "$fixture/repo/release/trust/stable-policy.json" ] || exit 1
if grep -E '^git (commit|push|tag)|^gh' "$FIXTURE_LOG" >/dev/null; then exit 1; fi
for FIXTURE_MODE in unrelated existing-rename existing-gitlink existing-dash-path setup-ledger different-policy diverged existing-push-fails existing; do
  export FIXTURE_MODE
  : >"$FIXTURE_LOG"
  if "$ceremony" setup >"$fixture/output" 2>&1; then
    [ "$FIXTURE_MODE" = existing ] || { printf 'ceremony fixture: %s was accepted\n' "$FIXTURE_MODE" >&2; cat "$fixture/output" >&2; exit 1; }
  else
    [ "$FIXTURE_MODE" != existing ] || { cat "$fixture/output" >&2; exit 1; }
  fi
  case "$FIXTURE_MODE" in existing-rename|existing-gitlink|existing-dash-path)
    grep -F 'existing trust branch contains unrelated changes' "$fixture/output" >/dev/null ||
      { printf 'ceremony fixture: %s passed the trust-branch check\n' "$FIXTURE_MODE" >&2; cat "$fixture/output" >&2; exit 1; } ;;
  esac
  if grep -E '^signer|^git (commit|add|switch|reset|tag)|^gh pr create|--force' "$FIXTURE_LOG" >/dev/null; then
    printf 'ceremony fixture: retry signed, overwrote, or duplicated work\n' >&2; exit 1
  fi
  [ ! -e "$fixture/repo/release/trust/stable-policy.json" ] || exit 1
done
grep -F 'https://example.test/existing-pr' "$fixture/output" >/dev/null
# A sync-trust retry accepts the coordinator's ledger commit but nothing else.
for FIXTURE_MODE in sync-unrelated sync-ledger; do
  export FIXTURE_MODE
  : >"$FIXTURE_LOG"
  if "$ceremony" sync-trust 1.1.0 >"$fixture/output" 2>&1; then
    [ "$FIXTURE_MODE" = sync-ledger ] || { cat "$fixture/output" >&2; exit 1; }
  else
    [ "$FIXTURE_MODE" != sync-ledger ] || { cat "$fixture/output" >&2; exit 1; }
    grep -F 'existing trust branch contains unrelated changes' "$fixture/output" >/dev/null
  fi
  if grep -E '^git (commit|add)|^gh pr create|--force' "$FIXTURE_LOG" >/dev/null; then
    printf 'ceremony fixture: sync-trust retry rewrote the trust PR\n' >&2; exit 1
  fi
done
grep -F 'https://example.test/existing-pr' "$fixture/output" >/dev/null
export FIXTURE_MODE=valid HIKYO_RELEASE_TRUST_STATE="$fixture/persistent-trust.json"
: >"$FIXTURE_LOG"
"$ceremony" review 1.0.0 >"$fixture/output"
reviewed=$(awk '/Manifest SHA-256:/ {print $3}' "$fixture/output")
grep -F "ceremony.sh authorize 1.0.0 $reviewed" "$fixture/output" >/dev/null
# Nothing is public yet, so a review must not move the remembered trust state.
if grep -F -- "--state $HIKYO_RELEASE_TRUST_STATE" "$FIXTURE_LOG" >/dev/null; then exit 1; fi

# authorize signs only trust metadata generated here, and only for the reviewed draft.
printf '{"sequence":1}\n' >"$fixture/repo/release/trust/metadata.json"
printf '{"sequence":1}\n' >"$fixture/repo/release/trust/catalog.json"
export FIXTURE_DRAFT="$fixture/draft"
new_draft() {
  rm -rf "$FIXTURE_DRAFT" "$HIKYO_RELEASE_STATE_DIR"/*-trust
  mkdir "$FIXTURE_DRAFT"
  printf '{"source_commit":"1111111111111111111111111111111111111111"}\n' >"$FIXTURE_DRAFT/release-manifest.json"
  : >"$FIXTURE_LOG"
  : >"$FIXTURE_LOG.assets"
}
# Set a mode for one call in a subshell: macOS's /bin/sh keeps `VAR=x authorize` afterwards.
authorize() { printf 'authorize v1.0.0 %s\n' "$reviewed" | "$ceremony" authorize 1.0.0 "${1:-$reviewed}" >"$fixture/output" 2>&1; }
untouched() { # CASE
  if grep -E '^(signer|gh release upload)' "$FIXTURE_LOG" >/dev/null || [ "$(find "$FIXTURE_DRAFT" -type f | wc -l)" -ne "$2" ]; then
    printf 'ceremony fixture: %s signed or changed the draft\n' "$1" >&2; cat "$fixture/output" >&2; exit 1
  fi
}
new_draft
if "$ceremony" publish 1.0.0 "$reviewed" >"$fixture/output" 2>&1; then exit 1; fi
grep -F "is not authorized yet; run: scripts/release/ceremony.sh authorize 1.0.0 $reviewed" "$fixture/output" >/dev/null
# The recovery key signs last: every one of these stops before it, also a check
# that cannot run, a tag that moves after the review and a draft that changes.
for case in dirty:clean bad-draft: 'off-main:not on main' 'unsigned-tag:not a signed tag' 'tag-moves:not a signed tag' \
  'macos-works:macOS run 501 is testing this commit' \
  'failed-run:did not succeed' 'fetch-fails:cannot fetch' bad-image: other-draft: 'diff-fails:cannot compare' \
  'unreadable-draft:cannot read the draft' 'empty-answer:cannot read the draft' old-trust: \
  'desktop-check-fails:desktop-v1.0.0 draft is not ready: its jobs may still be running (wait for the v1.0.0 release run to finish), or failed (rerun the failed jobs, but never use Re-run all jobs and never delete the v1.0.0 draft unless "A failed tag build" in the Online stable release guide says that the version is burned); then retry' 'draft-changes:nothing was signed' 'main-moves:main moved'; do
  export FIXTURE_MODE="${case%%:*}"
  new_draft
  if authorize; then printf 'ceremony fixture: %s was authorized\n' "$FIXTURE_MODE" >&2; exit 1; fi
  [ -z "${case#*:}" ] || grep -F "${case#*:}" "$fixture/output" >/dev/null || { cat "$fixture/output" >&2; exit 1; }
  untouched "$FIXTURE_MODE" 1
done
export FIXTURE_MODE=valid
new_draft
zero=$(printf '%064d' 0)
if printf 'authorize v1.0.0 %s\n' "$zero" | "$ceremony" authorize 1.0.0 "$zero" >"$fixture/output" 2>&1; then exit 1; fi
grep -F 'draft changed since review' "$fixture/output" >/dev/null
untouched 'another manifest' 1
# Metadata that was signed here for another draft, and that main does not list yet,
# may be in other hands. main catching up with it ends that.
mkdir "$HIKYO_RELEASE_STATE_DIR/0.9.0-other-trust"
printf '{"sequence":2}\n' >"$HIKYO_RELEASE_STATE_DIR/0.9.0-other-trust/metadata.json"
if authorize; then exit 1; fi
grep -F 'authorized another draft' "$fixture/output" >/dev/null
untouched 'a second authorization' 1
rm "$HIKYO_RELEASE_STATE_DIR/0.9.0-other-trust/metadata.json"
if authorize; then exit 1; fi
grep -F 'cannot read' "$fixture/output" >/dev/null
untouched 'an unreadable earlier authorization' 1
printf '{"sequence":1}\n' >"$HIKYO_RELEASE_STATE_DIR/0.9.0-other-trust/metadata.json"
authorize || { cat "$fixture/output" >&2; exit 1; }
new_draft
if printf 'decline\n' | "$ceremony" authorize 1.0.0 "$reviewed" >"$fixture/output" 2>&1; then exit 1; fi
untouched 'a declined authorization' 1
# The signer is told which release sequence to expect, and only the nightly tags
# are fetched: --tags would stop on any moved tag.
grep -F 'highest_release_sequence should go from 0 to 1751' "$fixture/output" >/dev/null
grep -Fx 'refs/tags/v1.1.0-nightly.20270101.175.g11111111:refs/tags/v1.1.0-nightly.20270101.175.g11111111' "$FIXTURE_LOG.refspecs" >/dev/null
if grep -E '^git fetch .*--tags' "$FIXTURE_LOG" >/dev/null; then exit 1; fi
# Trust metadata somebody else put into the draft is refused, never signed.
printf 'planted\n' >"$FIXTURE_DRAFT/metadata.json"
if authorize; then exit 1; fi
grep -F 'which this computer did not sign' "$fixture/output" >/dev/null
untouched 'planted metadata' 2
# A release that does not verify as a whole is not uploaded.
new_draft
if (FIXTURE_MODE=bad-release; authorize); then exit 1; fi
if grep -F 'gh release upload' "$FIXTURE_LOG" >/dev/null; then
  printf 'ceremony fixture: an unverified release was uploaded\n' >&2; exit 1
fi
new_draft
if (FIXTURE_MODE=upload-corrupts; authorize); then exit 1; fi
grep -F 'uploaded metadata.json differs' "$fixture/output" >/dev/null
new_draft
printf 'remembered\n' >"$HIKYO_RELEASE_TRUST_STATE"
authorize || { cat "$fixture/output" >&2; exit 1; }
rm "$HIKYO_RELEASE_TRUST_STATE"
grep -F '"sequence": 2' "$fixture/output" >/dev/null
grep -F 'reviewed commit subject' "$fixture/output" >/dev/null
grep -F "require-synced-trust.sh Hikyo-Org/Hikyo release/trust/metadata.json v1.0.0" "$FIXTURE_LOG" >/dev/null
grep -E '^go run ./scripts/release/stable verify-draft .* --published$' "$FIXTURE_LOG" >/dev/null
if find "$HIKYO_RELEASE_STATE_DIR" -name '1.0.0-authorize.*' | grep . >/dev/null; then
  printf 'ceremony fixture: authorize left its work directory\n' >&2; exit 1
fi
[ "$(sed '/^signer called/,$d' "$FIXTURE_LOG" | grep -cE '^(signed-tag|release-run|git merge-base --is-ancestor) ')" -eq 6 ] || {
  printf 'ceremony fixture: the source checks did not run twice before the signature\n' >&2; exit 1
}
[ "$(grep -c '^signer sign recovery-1 ' "$FIXTURE_LOG")" -eq 2 ] && [ "$(find "$FIXTURE_DRAFT" -type f | wc -l)" -eq 5 ] || exit 1
if grep -F -- "--state $HIKYO_RELEASE_TRUST_STATE" "$FIXTURE_LOG" >/dev/null; then
  printf 'ceremony fixture: an unpublished draft moved the trust state\n' >&2; exit 1
fi
# The folder that locks out other drafts exists before the first signature, and a
# repeated run signs only what is missing.
new_draft
if (FIXTURE_MODE=signer-fails; authorize); then exit 1; fi
signed="$HIKYO_RELEASE_STATE_DIR/1.0.0-$reviewed-trust"
[ -s "$signed/metadata.sigstore.json" ] && [ ! -e "$signed/catalog.sigstore.json" ] && [ "$(find "$FIXTURE_DRAFT" -type f | wc -l)" -eq 1 ] || {
  printf 'ceremony fixture: an interrupted signature left no lock\n' >&2; exit 1
}
cp "$signed/metadata.sigstore.json" "$fixture/first-signature"
: >"$FIXTURE_LOG"
authorize || { cat "$fixture/output" >&2; exit 1; }
if [ "$(grep -c '^signer sign' "$FIXTURE_LOG")" -ne 1 ] || ! cmp -s "$FIXTURE_DRAFT/metadata.sigstore.json" "$fixture/first-signature"; then
  printf 'ceremony fixture: the first signature was not reused\n' >&2; exit 1
fi
# An interrupted upload continues with the same signatures: other bytes under one
# sequence number would be equivocation.
new_draft
if (FIXTURE_MODE=upload-fails; authorize); then exit 1; fi
cp "$FIXTURE_DRAFT/metadata.sigstore.json" "$fixture/first-signature"
: >"$FIXTURE_LOG"
"$ceremony" authorize 1.0.0 "$reviewed" >"$fixture/output" 2>&1 || { cat "$fixture/output" >&2; exit 1; }
if grep '^signer' "$FIXTURE_LOG" >/dev/null || ! cmp -s "$FIXTURE_DRAFT/metadata.sigstore.json" "$fixture/first-signature"; then
  printf 'ceremony fixture: a retry signed the trust metadata again\n' >&2; exit 1
fi
[ "$(find "$FIXTURE_DRAFT" -type f | wc -l)" -eq 5 ] || exit 1
# main moved on after the first signature: nothing is signed or uploaded again.
printf '{"sequence":1,"moved":true}\n' >"$HIKYO_RELEASE_STATE_DIR/1.0.0-$reviewed-trust/metadata.json"
if "$ceremony" authorize 1.0.0 "$reviewed" >"$fixture/output" 2>&1; then exit 1; fi
grep -F 'do not sign again' "$fixture/output" >/dev/null
# Without a signature the folder protects nothing, and the message says so.
mkdir "$fixture/kept"
mv "$HIKYO_RELEASE_STATE_DIR/1.0.0-$reviewed-trust/"*.sigstore.json "$fixture/kept/"
if "$ceremony" authorize 1.0.0 "$reviewed" >"$fixture/output" 2>&1; then exit 1; fi
grep -F 'it holds no signature' "$fixture/output" >/dev/null
mv "$fixture/kept/"*.sigstore.json "$HIKYO_RELEASE_STATE_DIR/1.0.0-$reviewed-trust/"
printf '{"sequence":2}\n' >"$HIKYO_RELEASE_STATE_DIR/1.0.0-$reviewed-trust/metadata.json"
printf 'replaced\n' >"$FIXTURE_DRAFT/catalog.json"
if "$ceremony" authorize 1.0.0 "$reviewed" >"$fixture/output" 2>&1; then exit 1; fi
grep -F 'catalog.json in the draft differs from the one signed here' "$fixture/output" >/dev/null
unset FIXTURE_DRAFT
if printf 'authorize v1.0.0 %s\n' "$reviewed" | "$ceremony" authorize 1.0.0 "$reviewed" >"$fixture/output" 2>&1; then exit 1; fi
grep -F 'a public release cannot change' "$fixture/output" >/dev/null
: >"$FIXTURE_LOG"
if FIXTURE_MODE=dirty "$ceremony" publish 1.0.0 "$reviewed" >"$fixture/output" 2>&1; then exit 1; fi
if "$ceremony" publish 1.0.0 "$(printf '%064d' 0)" >"$fixture/output" 2>&1; then exit 1; fi
if printf 'decline\n' | "$ceremony" publish 1.0.0 "$reviewed" >"$fixture/output" 2>&1; then exit 1; fi
if grep -F 'publication helper' "$FIXTURE_LOG" >/dev/null; then
  printf 'ceremony fixture: refusal reached publication helper\n' >&2; exit 1
fi
printf 'publish v1.0.0 %s\n' "$reviewed" | "$ceremony" publish 1.0.0 "$reviewed" >"$fixture/output"
grep -F "publication helper Hikyo-Org/Hikyo v1.0.0 $reviewed release/trust state=$HIKYO_RELEASE_TRUST_STATE" "$FIXTURE_LOG" >/dev/null
grep -F -- "--state $HIKYO_RELEASE_TRUST_STATE --latest --published" "$FIXTURE_LOG" >/dev/null
if grep -E '^gh workflow|^signer|^git (tag|commit|push)' "$FIXTURE_LOG" >/dev/null; then
  printf 'ceremony fixture: local publication signed or dispatched CI\n' >&2; exit 1
fi
# The staged desktop draft is checked before the CLI release goes public, and
# published strictly after it.
grep -F 'desktop helper --check-only Hikyo-Org/Hikyo 1.0.0 release/trust' "$FIXTURE_LOG" >/dev/null
grep -F 'desktop helper Hikyo-Org/Hikyo 1.0.0 release/trust' "$FIXTURE_LOG" >/dev/null
check_line=$(grep -n -F 'desktop helper --check-only' "$FIXTURE_LOG" | head -1 | cut -d: -f1)
cli_line=$(grep -n -F 'publication helper' "$FIXTURE_LOG" | head -1 | cut -d: -f1)
publish_line=$(grep -n -F 'desktop helper Hikyo-Org' "$FIXTURE_LOG" | head -1 | cut -d: -f1)
[ "$check_line" -lt "$cli_line" ] && [ "$cli_line" -lt "$publish_line" ] || {
  printf 'ceremony fixture: desktop check, CLI publication and desktop publication are out of order\n' >&2; exit 1
}
# An unready desktop draft stops publish before anything is public, and review too.
: >"$FIXTURE_LOG"
if printf 'publish v1.0.0 %s\n' "$reviewed" | FIXTURE_MODE=desktop-check-fails "$ceremony" publish 1.0.0 "$reviewed" >"$fixture/output" 2>&1; then
  printf 'ceremony fixture: an unready desktop draft did not stop publish\n' >&2; exit 1
fi
grep -F 'never delete the v1.0.0 draft' "$fixture/output" >/dev/null
grep -F 'draft is not ready' "$fixture/output" >/dev/null
if grep -F 'publication helper' "$FIXTURE_LOG" >/dev/null; then
  printf 'ceremony fixture: the CLI release was published with an unready desktop draft\n' >&2; exit 1
fi
if FIXTURE_MODE=desktop-check-fails "$ceremony" review 1.0.0 >"$fixture/output" 2>&1; then
  printf 'ceremony fixture: review passed with an unready desktop draft\n' >&2; exit 1
fi
# A prerelease publishes no desktop release.
: >"$FIXTURE_LOG"
printf 'publish v0.9.0 %s\n' "$reviewed" | "$ceremony" publish 0.9.0 "$reviewed" >"$fixture/output"
grep -F 'publication helper Hikyo-Org/Hikyo v0.9.0' "$FIXTURE_LOG" >/dev/null
if grep -F 'desktop helper' "$FIXTURE_LOG" >/dev/null; then
  printf 'ceremony fixture: a prerelease reached desktop publication\n' >&2; exit 1
fi
# A desktop failure after the CLI release is public tells the maintainer to rerun.
: >"$FIXTURE_LOG"
if printf 'publish v1.0.0 %s\n' "$reviewed" | FIXTURE_MODE=desktop-fails "$ceremony" publish 1.0.0 "$reviewed" >"$fixture/output" 2>&1; then
  printf 'ceremony fixture: desktop failure was ignored\n' >&2; exit 1
fi
grep -F 'rerun this publish command' "$fixture/output" >/dev/null
if grep -F 'Public release verified' "$fixture/output" >/dev/null; then
  printf 'ceremony fixture: success reported after a desktop failure\n' >&2; exit 1
fi
if printf 'decline\n' | "$ceremony" homebrew 1.0.0 >"$fixture/output" 2>&1; then exit 1; fi
if grep -E '^gh (pr create|api --method)|^git (push|commit|tag)' "$FIXTURE_LOG" >/dev/null; then
  printf 'ceremony fixture: declined Homebrew publication mutated state\n' >&2; exit 1
fi
printf 'online ceremony fixture: help/refusals, no activation on invalid signing, safe existing-branch retries passed\n'
