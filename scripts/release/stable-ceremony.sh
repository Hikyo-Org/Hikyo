#!/bin/sh
set -eu

script_dir=$(CDPATH='' cd -- "$(dirname "$0")" && pwd)
repo_root=$(CDPATH='' cd -- "$script_dir/../.." && pwd)
# shellcheck disable=SC1091
. "$script_dir/../lib/release.sh"
repository=${HIKYO_REPOSITORY:-Hikyo-Org/Hikyo}
state_root=${HIKYO_RELEASE_STATE_DIR:-"$HOME/Library/Application Support/hikyo/stable-releases"}
trust_state=${HIKYO_RELEASE_TRUST_STATE:-"${XDG_STATE_HOME:-$HOME/Library/Application Support}/hikyo/release-trust.json"}
trust_documents='metadata.json metadata.sigstore.json catalog.json catalog.sigstore.json'
fail() { printf 'stable ceremony: %s\n' "$*" >&2; exit 1; }
confirm() {
	printf 'Type exactly "%s" to continue: ' "$1"
	IFS= read -r response
	[ "$response" = "$1" ] || fail 'confirmation did not match'
}
# The release sequence comes from the nightly tags. A refspec cannot name only
# those, and --tags would stop the ceremony on any moved tag, so list them first.
fetch_main() {
	nightlies=$(git ls-remote --refs --tags origin 'refs/tags/v*-nightly.*') || return 1
	printf '%s\n' "$nightlies" | awk 'NF { print $2 ":" $2 }' | git fetch --stdin origin main
}
clean_main() {
	[ -z "$(git status --porcelain)" ] || fail 'use a clean release checkout'
	fetch_main
	[ "$(git rev-parse HEAD)" = "$(git rev-parse origin/main)" ] || fail 'checkout must match current origin/main'
}
pr_branch_exists() {
	git show-ref --verify --quiet "refs/heads/$1" && return 0
	remote_branch=$(git ls-remote --heads origin "refs/heads/$1") || fail 'cannot inspect existing trust branch'
	[ -n "$remote_branch" ]
}
signed_pr() (
	branch=$1 title=$2 proposal_dir=$3
	shift 3
	[ "$(git config --get commit.gpgsign)" = true ] || fail 'commit.gpgsign=true is required'
	unchanged=true
	for name do
		cmp -s "$proposal_dir/$name" "release/trust/$name" || unchanged=false
	done
	if [ "$unchanged" = true ]; then printf 'Trust evidence already matches main.\n'; return 0; fi
	# Proposal bytes are already verified. Keep the caller checkout untouched,
	# including on signing, push, GitHub verification, or PR creation failures.
	mkdir -p "$state_root"
	pr_state=$(mktemp -d "$state_root/pr.XXXXXX")
	pr_worktree="$pr_state/worktree"
	# Invoked by the exit/signal trap within this subshell.
	# shellcheck disable=SC2329
	cleanup_pr() {
		if [ -d "$pr_worktree" ]; then
			if ! (cd "$repo_root" && git worktree remove "$pr_worktree"); then
				printf 'Preserved unfinished trust worktree for inspection: %s\n' "$pr_worktree" >&2
			fi
		fi
	}
	trap 'cleanup_pr' EXIT HUP INT TERM
	remote_branch=$(git ls-remote --heads origin "refs/heads/$branch")
	if [ -n "$remote_branch" ]; then
		git fetch origin "refs/heads/$branch:refs/remotes/origin/$branch"
	fi
	if ! git show-ref --verify --quiet "refs/heads/$branch" && [ -n "$remote_branch" ]; then
		git branch "$branch" "refs/remotes/origin/$branch"
	fi
	if git show-ref --verify --quiet "refs/heads/$branch"; then
		if [ -n "$remote_branch" ]; then
			[ "$(git rev-parse "$branch")" = "$(git rev-parse "refs/remotes/origin/$branch")" ] || fail 'local and remote trust branch differ; inspect them before retrying'
		fi
		base=$(git merge-base origin/main "$branch")
		git diff --no-renames --ignore-submodules=none --name-only "$base" "$branch" >"$pr_state/changed"
		for name do printf 'release/trust/%s\n' "$name"; done >"$pr_state/allowed"
		# The coordinator's required ledger commit must not block a sync-trust retry.
		case "$branch" in release/sync-trust-*)
			printf '%s\n' docs/status/ledger.json docs/status/README.md README.md >>"$pr_state/allowed" ;;
		esac
		while IFS= read -r changed; do
			grep -Fxq -e "$changed" "$pr_state/allowed" || fail 'existing trust branch contains unrelated changes'
		done <"$pr_state/changed"
		git worktree add --detach "$pr_worktree" "$branch"
		for name do
			# setup retries can reuse the existing recovery signature only after
			# preflight authenticates it against the exact regenerated policy.
			[ -f "$proposal_dir/$name" ] || {
				[ "$name" = stable-policy.sigstore.json ] || fail 'proposal file missing'
				continue
			}
			cmp -s "$proposal_dir/$name" "$pr_worktree/release/trust/$name" || fail 'existing trust branch differs from verified proposal; no files were overwritten'
		done
	else
		git worktree add -b "$branch" "$pr_worktree" origin/main
		for name do cp "$proposal_dir/$name" "$pr_worktree/release/trust/$name"; done
	fi
	cd "$pr_worktree"
	go run ./scripts/release/stable preflight --trust release/trust
	if [ -n "$(git status --porcelain)" ]; then
		for name do git add -- "release/trust/$name"; done
		git commit -s -m "$title"
	fi
	"$script_dir/../git/install-hooks.sh"
	"$script_dir/../ci/check-commit-signatures.sh" origin/main HEAD
	# The commit is made here, so nobody can have scored it; the PR is still reviewed.
	HIKYO_PREPUSH_REVIEW=skip git push origin "HEAD:refs/heads/$branch"
	commit=$(git rev-parse HEAD)
	verified=$(gh api "repos/$repository/commits/$commit" --jq '.commit.verification.verified')
	[ "$verified" = true ] || fail 'GitHub did not verify the pushed commit signature'
	prs=$(gh pr list --repo "$repository" --base main --head "$branch" --state open --json url)
	count=$(printf '%s\n' "$prs" | jq -er 'length')
	case "$count" in
		0) gh pr create --repo "$repository" --base main --head "$branch" --title "$title" \
			--body 'Public release trust evidence prepared and verified by the online ceremony. Review the exact policy or metadata changes and merge only after CI passes.' ;;
		1) printf '%s\n' "$prs" | jq -r '.[0].url' ;;
		*) fail 'multiple open PRs match the trust branch' ;;
	esac
)
download_release() {
	version=$1
	is_semver "$version" || fail 'strict release version required'
	case "$version" in *-nightly.*) fail 'nightly versions use their own release process' ;; esac
	mkdir -p "$state_root"
	download=$(mktemp -d "$state_root/$version.XXXXXX")
	gh release download "v$version" --repo "$repository" --dir "$download"
	commit=$(jq -er '.source_commit' "$download/release-manifest.json")
	manifest_sha=$(sha256_file "$download/release-manifest.json")
}
verify_release() { # DIRECTORY STATE
	go run ./scripts/release/stable verify --trust release/trust --directory "$1" \
		--version "$version" --commit "$commit" --state "$2" --latest --published
}
download_verify() {
	download_release "$1"
	[ -f "$download/metadata.json" ] || fail "v$1 is not authorized yet; run: scripts/release/ceremony.sh authorize $1 $manifest_sha"
	verify_release "$download" "$trust_state"
}
# The draft names its own commit, and its signatures only show that the release
# workflow ran there. These checks show that the commit is main's, that the tag is
# signed on exactly that commit, and that its build succeeded.
require_main_source() {
	is_full_sha "$commit" || fail 'the draft names no full source commit'
	fetch_main || fail 'cannot fetch origin/main'
	git merge-base --is-ancestor "$commit" origin/main || fail "commit $commit of the draft is not on main"
	"$script_dir/require-signed-tag.sh" "$repository" "v$version" "$commit" || fail "v$version is not a signed tag on $commit, or a check above did not accept this commit"
	"$script_dir/require-release-run.sh" "$repository" "v$version" "$commit" || fail "the release run of v$version did not succeed"
}
draft_state() { # FILE
	gh release view "v$version" --repo "$repository" --json id,isDraft,assets \
		--jq '[.id,.isDraft,(.assets | sort_by(.name) | map([.id,.name,.size,.updatedAt,.digest]))]' >"$1" || fail 'cannot read the draft'
	[ -s "$1" ] || fail 'cannot read the draft'
}
# A draft as the workflow left it. The trust documents an interrupted authorize
# uploaded are set aside in $staged_trust and never trusted.
download_draft() {
	download_release "$1"
	staged_trust=$(mktemp -d "$state_root/$1-staged-trust.XXXXXX")
	for name in $trust_documents; do
		[ ! -e "$download/$name" ] || mv "$download/$name" "$staged_trust/"
	done
	require_main_source
	go run ./scripts/release/stable verify-draft --trust release/trust --directory "$download" \
		--version "$version" --commit "$commit" --published
	"$script_dir/verify-stable-oci.sh" "$repository" "$download/release-manifest.json"
}
show_change() { # FILE
	jq -S . "release/trust/$1" >"$work/before.json"
	jq -S . "$proposal/$1" >"$work/after.json"
	printf '\n%s, from main to this release:\n' "$1"
	diff -u "$work/before.json" "$work/after.json" || [ "$?" -eq 1 ] || fail "cannot compare $1"
}

recovery_signer() {
	signer=${HIKYO_RECOVERY_SIGNER:-"$HOME/Library/Application Support/hikyo/nightly-bootstrap/tools/key-custody"}
	[ -x "$signer" ] || fail 'local recovery Keychain signer is unavailable'
	# Disable core dumps before invoking the local helper. Private key bytes
	# and passphrases never enter this shell or the public proposal directory.
	# shellcheck disable=SC3045
	ulimit -c 0
}

cd "$repo_root"
# A stable version's staged desktop-v draft must verify before the recovery key
# authorizes the release and before anything is public.
desktop_gate() { # VERSION
	channel=$("$script_dir/release-channel.sh" "v$1") || fail "cannot tell the release channel of v$1"
	[ "$channel" = stable ] || return 0
	advice="rerun the failed jobs, but never use Re-run all jobs and never delete the v$1 draft unless \"A failed tag build\" in the Online stable release guide says that the version is burned"
	"$script_dir/publish-desktop-draft.sh" --check-only "$repository" "$1" release/trust ||
		fail "desktop-v$1 draft is not ready: its jobs may still be running (wait for the v$1 release run to finish), or failed ($advice); then retry"
}
case "${1:-help}" in
	help|--help|-h)
		printf '%s\n' \
			'Online stable release ceremony (no USB media or network disconnection).' \
			'  status                 Verify one-time policy activation' \
			'  setup                  Authorize stable CI once using local recovery custody; open PR' \
			'  build VERSION          Push a signed tag from green main; CI stages a signed draft' \
			'  review VERSION         Download and verify the draft; print its review hash' \
			'  authorize VERSION SHA256 Sign the trust metadata for the reviewed draft with the recovery key and add it to the draft' \
			'  publish VERSION SHA256 Publish the reviewed draft, and for stable versions the desktop-v draft, using your local GitHub login' \
			'  sync-trust VERSION     Verify public release and open the trust-update PR' \
			'  homebrew VERSION       Verify public release and open the stable Homebrew tap PR' \
			'  --offline              Explicit legacy removable-media ceremony'
		;;
	status)
		[ "$#" -eq 1 ] || fail 'status takes no arguments'
		go run ./scripts/release/stable preflight --trust release/trust
		;;
	setup)
		[ "$#" -eq 1 ] || fail 'setup takes no arguments'
		clean_main
		[ ! -e release/trust/stable-policy.json ] || fail 'policy already exists; rotation needs a reviewed policy change'
		mkdir -p "$state_root"
		proposal=$(mktemp -d "$state_root/policy.XXXXXX")
		go run ./scripts/release/stable policy --trust release/trust --out "$proposal/stable-policy.json"
		cp release/trust/nightly/trusted-root.json "$proposal/stable-trusted-root.json"
		if pr_branch_exists release/authorize-stable-workflow; then
			signed_pr release/authorize-stable-workflow 'chore(release): authorize keyless stable workflow' "$proposal" \
				stable-policy.json stable-policy.sigstore.json stable-trusted-root.json
			exit 0
		fi
		printf 'Review the proposed delegation: %s\n' "$proposal/stable-policy.json"
		cat "$proposal/stable-policy.json"
		confirm 'authorize stable release workflow'
		recovery_signer
		"$signer" sign recovery-1 "$proposal/stable-policy.json" "$proposal/stable-policy.sigstore.json"
		cp -R release/trust "$proposal/trust"
		for name in stable-policy.json stable-policy.sigstore.json stable-trusted-root.json; do cp "$proposal/$name" "$proposal/trust/$name"; done
		go run ./scripts/release/stable preflight --trust "$proposal/trust"
		signed_pr "release/authorize-stable-workflow" 'chore(release): authorize keyless stable workflow' "$proposal" \
			stable-policy.json stable-policy.sigstore.json stable-trusted-root.json
		;;
	build)
		[ "$#" -eq 2 ] || fail 'usage: ceremony.sh build VERSION'
		version=$2
		clean_main
		go run ./scripts/release/stable preflight --trust release/trust
		"$script_dir/require-synced-trust.sh" "$repository" release/trust/metadata.json
		commit=$(git rev-parse HEAD)
		"$script_dir/require-green-main.sh" "$repository" "$commit"
		"$script_dir/require-config-rollout-rehearsal.sh" "$repository" "$commit"
		mkdir -p "$state_root"
		candidate_dir=$(mktemp -d "$state_root/candidate.XXXXXX")
		go run ./scripts/release/stable candidate --trust release/trust --version "$version" --commit "$commit" --out "$candidate_dir/release-candidate.json"
		git show-ref --verify --quiet "refs/tags/v$version" && fail 'local tag already exists; inspect its existing draft'
		remote=$(git ls-remote --tags origin "refs/tags/v$version")
		[ -z "$remote" ] || fail 'remote tag already exists; inspect its existing draft'
		confirm "build v$version at $commit"
		git tag -s "v$version" "$commit" -m "Hikyo $version"
		"$script_dir/../git/install-hooks.sh"
		"$script_dir/../ci/check-commit-signatures.sh" origin/main HEAD
		git push origin "refs/tags/v$version"
		printf 'CI is building the signed draft. Once green, run: scripts/release/ceremony.sh review %s\n' "$version"
		;;
	review)
		[ "$#" -eq 2 ] || fail 'usage: ceremony.sh review VERSION'
		download_draft "$2"
		desktop_gate "$2"
		printf 'Verified draft directory: %s\nManifest SHA-256: %s\n' "$download" "$manifest_sha"
		printf 'Replace the draft placeholder with release notes on GitHub, review them and the acceptance evidence, then run:\n  scripts/release/ceremony.sh authorize %s %s\n' "$2" "$manifest_sha"
		;;
	authorize)
		[ "$#" -eq 3 ] || fail 'usage: ceremony.sh authorize VERSION REVIEWED_MANIFEST_SHA256'
		reviewed=$3
		printf '%s\n' "$reviewed" | grep -Eq '^[0-9a-f]{64}$' || fail 'reviewed SHA-256 required'
		clean_main
		version=$2
		is_semver "$version" || fail 'strict release version required'
		is_draft=$(gh release view "v$version" --repo "$repository" --json isDraft --jq '.isDraft')
		[ "$is_draft" = true ] || fail 'only a draft can be authorized; a public release cannot change'
		mkdir -p "$state_root"
		work=$(mktemp -d "$state_root/$version-authorize.XXXXXX")
		trap 'rm -rf "$work"' EXIT
		trap 'exit 1' HUP INT TERM
		draft_state "$work/draft-before"
		download_draft "$version"
		[ "$manifest_sha" = "$reviewed" ] || fail 'draft changed since review'
		desktop_gate "$version"
		# The trust on main must not be older than what this computer remembers.
		# Publication advances that state, an unpublished draft only uses a copy.
		[ ! -f "$trust_state" ] || cp "$trust_state" "$work/state.json"
		go run ./scripts/release/stable verify --trust-only --trust release/trust --state "$work/state.json"
		# Two signed documents under one sequence number are equivocation, and a draft
		# can be copied by every writer. So main must know every public release, and no
		# other draft may exist or have been authorized here.
		"$script_dir/require-synced-trust.sh" "$repository" release/trust/metadata.json "v$version"
		# Signatures differ on every run, so a retry must reuse the first ones.
		signed="$state_root/$version-$reviewed-trust"
		main_sequence=$(jq -er '.sequence' release/trust/metadata.json)
		for other in "$state_root"/*-trust; do
			[ -d "$other" ] && [ "$other" != "$signed" ] || continue
			other_sequence=$(jq -er '.sequence' "$other/metadata.json") || fail "cannot read $other"
			[ "$other_sequence" -le "$main_sequence" ] || fail "the recovery key authorized another draft, or began to, and main does not list it: $other. An authorized draft counts as released, so do not sign another one. See docs/release/online-signing.md"
		done
		proposal="$work/proposal"
		# Generated here from main's trust and the reviewed manifest alone. Never
		# sign trust metadata that the workflow or the draft supplied.
		go run ./scripts/release/stable prepare --trust release/trust --directory "$download" \
			--version "$version" --commit "$commit" --out "$proposal"
		if [ -d "$signed" ]; then
			for name in metadata.json catalog.json; do
				cmp -s "$proposal/$name" "$signed/$name" && continue
				[ -e "$signed/metadata.sigstore.json" ] || [ -e "$signed/catalog.sigstore.json" ] ||
					fail "$signed was made from other trust than main holds now, and it holds no signature. If the recovery key did not sign it, remove that folder and start again with review"
				fail "$signed was made from other trust than main holds now; do not sign again. See docs/release/online-signing.md"
			done
		fi
		if [ ! -s "$signed/metadata.sigstore.json" ] || [ ! -s "$signed/catalog.sigstore.json" ]; then
			for name in $trust_documents; do
				[ ! -e "$staged_trust/$name" ] || fail "the draft already holds $name, which this computer did not sign; find out who added it, then remove it from the draft"
			done
			show_change metadata.json
			show_change catalog.json
			printf '\nExpected: one added release with manifest %s, the new highest release,\nthe metadata and catalog sequences one higher, the recovery key as signer, and the new metadata\ndigest in the catalog. No other key, policy, bridge or release may change.\n' "$reviewed"
			# Nightlies and stable releases share one sequence line, so this number jumps.
			previous=$(jq -er '.highest_release_sequence // 0' release/trust/metadata.json)
			tags=$(git for-each-ref --merged "$commit" --format='%(refname)' 'refs/tags/v*-nightly.*') || fail 'cannot list the nightly tags'
			run=$(printf '%s\n' "$tags" | sed -n 's/.*\.\([0-9][0-9]*\)\.g[0-9a-f]*$/\1/p' | sort -n | tail -n 1)
			[ -n "$run" ] || fail 'no nightly tag in the history of the release commit'
			printf 'highest_release_sequence should go from %s to %s: one above the larger of %s and\nten times %s, the newest nightly run in the history of the commit. A lower value is\nright only if that nightly was tagged after the draft was built (see the warning above).\n' \
				"$previous" "$(((previous > 10 * run ? previous : 10 * run) + 1))" "$previous" "$run"
			printf '\nv%s was built from this commit on main:\n' "$version"
			git log -1 --format='%H%n%cs %s' "$commit"
			confirm "authorize v$version $reviewed"
			# Reading takes time. The tag, the draft and main must still be the checked ones.
			require_main_source
			[ "$(git rev-parse HEAD)" = "$(git rev-parse origin/main)" ] || fail 'main moved during authorization; nothing was signed. Run git fetch origin main && git switch --detach origin/main, then this command again'
			draft_state "$work/draft-after"
			cmp -s "$work/draft-before" "$work/draft-after" || fail 'draft changed during authorization; nothing was signed'
			recovery_signer
			# The folder is the lock against signing another draft, so it exists before
			# the first signature. An interrupted run signs the same bytes again.
			[ -d "$signed" ] || mv "$proposal" "$signed"
			for name in metadata catalog; do
				[ ! -s "$signed/$name.sigstore.json" ] || continue
				"$signer" sign recovery-1 "$signed/$name.json" "$work/$name.sigstore.json"
				mv "$work/$name.sigstore.json" "$signed/$name.sigstore.json"
			done
		fi
		for name in $trust_documents; do
			[ ! -e "$staged_trust/$name" ] || cmp -s "$staged_trust/$name" "$signed/$name" || fail "$name in the draft differs from the one signed here"
			cp "$signed/$name" "$download/"
		done
		# The complete release has to verify before anything is uploaded.
		verify_release "$download" "$work/state.json"
		for name in $trust_documents; do
			[ -e "$staged_trust/$name" ] || gh release upload "v$version" --repo "$repository" "$signed/$name"
		done
		download_release "$version"
		[ "$manifest_sha" = "$reviewed" ] || fail 'draft changed during authorization'
		for name in $trust_documents; do
			cmp -s "$signed/$name" "$download/$name" || fail "uploaded $name differs"
		done
		verify_release "$download" "$work/state.json"
		printf 'Authorized. To publish, run:\n  scripts/release/ceremony.sh publish %s %s\n' "$version" "$reviewed"
		;;
	publish)
		[ "$#" -eq 3 ] || fail 'usage: ceremony.sh publish VERSION REVIEWED_MANIFEST_SHA256'
		version=$2 reviewed=$3
		printf '%s\n' "$reviewed" | grep -Eq '^[0-9a-f]{64}$' || fail 'reviewed SHA-256 required'
		clean_main
		download_verify "$version"
		[ "$manifest_sha" = "$reviewed" ] || fail 'draft changed since review'
		desktop_gate "$version"
		confirm "publish v$version $reviewed"
		HIKYO_RELEASE_TRUST_STATE="$trust_state" "$script_dir/publish-stable-draft.sh" \
			"$repository" "v$version" "$reviewed" release/trust
		# A stable release also publishes its staged desktop-v draft, even when v was
		# already public, so rerunning this command finishes an interrupted publish.
		if [ "$("$script_dir/release-channel.sh" "v$version")" = stable ]; then
			"$script_dir/publish-desktop-draft.sh" "$repository" "$version" release/trust ||
				fail "v$version is public but desktop-v$version is not; rerun this publish command to finish"
		fi
		printf 'Public release verified. Next, run:\n  scripts/release/ceremony.sh sync-trust %s\n' "$version"
		;;
	sync-trust)
		[ "$#" -eq 2 ] || fail 'usage: ceremony.sh sync-trust VERSION'
		version=$2
		clean_main
		is_draft=$(gh release view "v$version" --repo "$repository" --json isDraft --jq '.isDraft')
		[ "$is_draft" = false ] || fail 'release is not public'
		download_verify "$version"
		signed_pr "release/sync-trust-$version" "chore(release): record published $version trust" "$download" \
			metadata.json metadata.sigstore.json catalog.json catalog.sigstore.json
		printf 'On that PR, update CAP-PUBLIC-RELEASE in docs/status/ledger.json to name v%s\n' "$version"
		printf 'and cite its release URL, then run pnpm --dir docs/site install --frozen-lockfile\n'
		printf 'and node scripts/ci/check-doc-status.mjs --write.\n'
		printf 'Docs CI refuses the trust PR until the ledger names the release.\n'
		printf 'Merge the trust PR after review and green CI before building another release.\n'
		;;
	homebrew)
		[ "$#" -eq 2 ] || fail 'usage: ceremony.sh homebrew VERSION'
		version=$2
		is_draft=$(gh release view "v$version" --repo "$repository" --json isDraft --jq '.isDraft')
		[ "$is_draft" = false ] || fail 'release is not public'
		download_verify "$version"
		tap_repository=${HIKYO_HOMEBREW_TAP_REPOSITORY:-Hikyo-Org/homebrew-tap}
		confirm "open Homebrew PR for v$version in $tap_repository"
		"$script_dir/publish-homebrew-cask.sh" "$repository" "v$version" "$download" \
			"$tap_repository"
		;;
	*) fail 'unknown command; run ceremony.sh --help' ;;
esac
