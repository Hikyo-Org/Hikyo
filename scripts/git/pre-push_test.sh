#!/bin/sh
# Fixture for .githooks/pre-push: the signature check stays first, and a push
# that changes frontend inputs needs a Storybook pass for exactly those bytes,
# and one that changes Go inputs runs the golangci-lint ratchet.
# The signature check, the suite and the ratchet are stubs in a throwaway repository.
set -eu
# The hook reads these; a developer's exported values must not leak in.
# shellcheck disable=SC2046 # a list of variable names
unset CI GOFLAGS GOFIPS140 $(env | LC_ALL=C sed -n 's/^\(HIKYO_[A-Z0-9_]*\)=.*/\1/p')

hook=$(CDPATH='' cd -- "$(dirname "$0")/../.." && pwd)/.githooks/pre-push
root=$(mktemp -d "${TMPDIR:-/tmp}/hikyo-prepush-fixture.XXXXXX")
hook_pid=
cleanup() {
	# Case 21 runs the hook in the background; its own trap stops the hanging suite.
	if [ -n "$hook_pid" ]; then
		kill -TERM "$hook_pid" 2>/dev/null || :
		wait "$hook_pid" 2>/dev/null || :
	fi
	rm -rf "$root"
}
trap cleanup EXIT
trap 'exit 130' HUP INT TERM
repo=$root/repo
zero=0000000000000000000000000000000000000000
out=$root/out

fail() {
	printf 'pre-push fixture failed: %s\n' "$*" >&2
	[ ! -f "$out" ] || cat "$out" >&2
	exit 1
}

git init -q "$repo"
cd "$repo"
git config user.name 'Fixture Author'
git config user.email 'fixture@example.com'
git config commit.gpgsign false
mkdir -p .githooks scripts/ci scripts/git docs/site/scripts web clients/ts internal
cp "$hook" .githooks/pre-push
# The stubs record each call, and take their switches, in $logs outside the repository.
logs=$root/logs
mkdir -p "$logs"
cat >scripts/ci/check-commit-signatures.sh <<STUB
#!/bin/sh
echo sig >>"$logs/sig.log"
[ ! -f "$logs/sig-fail" ] || { echo 'stub: unsigned commit' >&2; exit 1; }
STUB
cat >"$logs/ignore-term.sh" <<'GRANDCHILD'
trap "" TERM
echo $$ >>"$1"
exec sleep 300
GRANDCHILD
cat >scripts/ci/storybook-suite.sh <<STUB
#!/bin/sh
echo suite >>"$logs/suite.log"
[ ! -f "$logs/suite-edit" ] || echo edited >>web/a.txt
[ ! -f "$logs/suite-fail" ] || { echo 'stub: suite red' >&2; exit 1; }
if [ -f "$logs/suite-hang" ]; then
	echo "\$\$" >>"$logs/suite-children"
	sh -c 'sleep 300 & echo \$! >>"\$1"; wait' sh "$logs/suite-children" &
	echo "\$!" >>"$logs/suite-children"
	# A grandchild that ignores TERM outlives its parent, is reparented, and is
	# stopped only by the KILL escalation, which must still know its pid. It
	# records its pid after installing the trap.
	sh -c 'sh "\$1" "\$2" & wait' sh "$logs/ignore-term.sh" "$logs/suite-children" &
	echo "\$!" >>"$logs/suite-children"
	# Ready only once all five pids (this one, two shells, two grandchildren) and
	# a detached one are recorded; otherwise the fixture fails as never ready,
	# rather than passing without a process the stop must reach.
	ready_tries=0
	while [ "\$(wc -l <"$logs/suite-children")" -lt 5 ]; do
		[ "\$ready_tries" -lt 100 ] || exit 1
		sleep 0.1
		ready_tries=\$((ready_tries + 1))
	done
	# Playwright starts its web servers like this: each leads its own session,
	# out of reach of a kill of the suite's group. It records its pid from there.
	# Keep starting them, up to a limit, so that some start while the hook lists
	# the tree.
	spawned=0
	while [ -f "$logs/suite-hang" ] && [ "\$spawned" -lt 100 ]; do
		perl -MPOSIX=setsid -e 'setsid() > 0 or die; print "\$\$\n"; exec "sleep", 300' >>"$logs/suite-children" &
		[ "\$(wc -l <"$logs/suite-children")" -lt 6 ] || : >"$logs/suite-ready"
		sleep 0.1
		spawned=\$((spawned + 1))
	done
	wait
fi
STUB
# The ratchet stub records its base argument, the commit and work tree it runs
# in, fails like golangci-lint (exit 1, or the code in golangci-fail) when
# internal/x.go holds BAD or wip.go exists in that tree.
cat >scripts/ci/golangci-lint-new.sh <<STUB
#!/bin/sh
echo committed >>"$logs/marker.log"
echo "\$1 \$(git rev-parse HEAD) \$(pwd -P)" >>"$logs/golangci.log"
[ ! -f "$logs/golangci-fail" ] || exit "\$(cat "$logs/golangci-fail")"
! grep -q BAD internal/x.go 2>/dev/null || { echo 'stub: new issue' >&2; exit 1; }
# Like the real script: a tree with its own .golangci.yml uses it (no --config);
# otherwise the config next to this script is passed with --config.
if [ -f .golangci.yml ]; then cfg=.golangci.yml; echo tree >>"$logs/config.log"; else cfg=\$(dirname "\$0")/../../.golangci.yml; echo "--config \$cfg" >>"$logs/config.log"; fi
! grep -q BADCFG "\$cfg" 2>/dev/null || { echo 'stub: bad config' >&2; exit 1; }
[ ! -e wip.go ] || { echo 'stub: stray wip.go linted' >&2; exit 1; }
STUB
# The import check stub records the commit and files it is given, and fails when
# one of them holds DIRTY.
cat >scripts/ci/check-go-imports.sh <<STUB
#!/bin/sh
echo "\$(git rev-parse HEAD) \$*" >>"$logs/goimports.log"
! grep -q DIRTY "\$@" || { echo 'stub: imports differ' >&2; exit 1; }
STUB
# The Go test runner stub records its base argument, the commit and work tree it
# runs in, and fails with the code in gotest-fail.
cat >scripts/ci/go-affected-test.sh <<STUB
#!/bin/sh
echo "\$1 \$(git rev-parse HEAD) \$(pwd -P)" >>"$logs/gotest.log"
[ ! -f "$logs/gotest-fail" ] || exit "\$(cat "$logs/gotest-fail")"
STUB
# The text-rule stub records its arguments and fails when review-lint-fail exists.
# The score stub does the same with review-score-fail; its real script has its
# own cases at the end.
cat >scripts/ci/review-lint.sh <<STUB
#!/bin/sh
echo "\$*" >>"$logs/review-lint.log"
[ ! -f "$logs/review-lint-fail" ] || { echo 'stub: em-dash' >&2; exit 1; }
STUB
cat >scripts/git/review-score.sh <<STUB
#!/bin/sh
echo "\$*" >>"$logs/review-score.log"
[ ! -f "$logs/review-score-fail" ] || { echo 'stub: no score' >&2; exit 1; }
STUB
chmod +x .githooks/pre-push scripts/ci/*.sh scripts/git/*.sh
echo 26.0.0 >.nvmrc
echo one >web/a.txt
echo one >clients/ts/b.txt
echo one >docs/site/scripts/test-csp.mjs
echo one >internal/x.go
echo ok >.golangci.yml
echo '.env*' >.gitignore
echo one >package.json
git add -A
git commit -q -m base
git update-ref refs/remotes/hikyo-upstream/main HEAD
base=$(git rev-parse HEAD)
gitdir=$(git rev-parse --absolute-git-dir)

serial=0
commit_change() { # FILE: make the commit that touches FILE with unique content
	serial=$((serial + 1))
	echo "change $serial" >>"$1"
	git add "$1"
	git commit -q -m "change $1"
}
# The cases push one commit many times to reach the Go checks, so recorded passes
# are dropped before each push; the case about them (19b) sets keep_passes.
keep_passes=
drop_passes() { [ -n "$keep_passes" ] || rm -f "$gitdir/hikyo-go-passes" 2>/dev/null || :; } # case 14 makes it unwritable
push() { # BRANCH [dir]: feed the hook like git does; capture output in $out
	drop_passes
	oid=$(git rev-parse "$1")
	printf 'refs/heads/%s %s refs/heads/%s %s\n' "$1" "$oid" "$1" "$zero" | (cd "${2:-$repo}" && sh .githooks/pre-push origin url) >"$out" 2>&1
}
expect_ok() { push "$@" || fail "push of $1 was refused"; }
expect_refused() { # MESSAGE BRANCH [dir]
	message=$1
	shift
	if push "$@"; then fail "push of $1 was accepted"; fi
	grep -F -- "$message" "$out" >/dev/null || fail "expected refusal containing: $message"
}
count() { if [ -f "$logs/$1.log" ]; then wc -l <"$logs/$1.log" | tr -d ' '; else echo 0; fi; }
expect_count() { [ "$(count "$1")" = "$2" ] || fail "$1 ran $(count "$1") times, want $2"; }

# 1. A non-frontend push checks signatures and never runs the suite.
git switch -q -c go "$base"
commit_change internal/x.go
expect_ok go
expect_count sig 1
expect_count suite 0
expect_count golangci 1
[ "$(cut -d' ' -f1,2 "$logs/golangci.log")" = "refs/remotes/hikyo-upstream/main $(git rev-parse go)" ] || fail 'ratchet was not given the range base and the pushed commit'

# 2. A frontend push runs the suite once and records the pass; the same bytes skip it.
git switch -q -c fe "$base"
commit_change web/a.txt
expect_ok fe
expect_count suite 1
expect_ok fe
expect_count suite 1
grep -c . "$gitdir/hikyo-storybook-passes" | grep -qx 1 || fail 'one pass stamp expected'

# 3. Two refs with the same bytes in one push run the suite once.
git branch fe-twin fe
git switch -q -c fe-new fe
commit_change clients/ts/b.txt
git branch fe-new-twin
oid=$(git rev-parse fe-new)
printf 'refs/heads/fe-new %s refs/heads/fe-new %s\nrefs/heads/fe-new-twin %s refs/heads/fe-new-twin %s\n' "$oid" "$zero" "$oid" "$zero" |
	sh .githooks/pre-push origin url >"$out" 2>&1 || fail 'twin push was refused'
expect_count suite 2

# 4. A dirty or untracked frontend file, or a different checkout, refuses.
commit_change web/a.txt
echo dirty >>web/a.txt
expect_refused 'check out and clean the branch' fe-new
git checkout -q -- web/a.txt
echo stray >web/untracked.txt
expect_refused 'check out and clean the branch' fe-new
rm web/untracked.txt
git switch -q go
expect_refused 'check out and clean the branch' fe-new
git switch -q fe-new
expect_count suite 2

# 5. A failing suite blocks the push and records nothing; a pass then clears it.
: >"$logs/suite-fail"
expect_refused 'the Storybook suite failed' fe-new
expect_count suite 3
expect_refused 'the Storybook suite failed' fe-new
expect_count suite 4
rm "$logs/suite-fail"
expect_ok fe-new
expect_count suite 5

# 6. HIKYO_PREPUSH_STORYBOOK=skip skips only the suite; other values are errors.
commit_change web/a.txt
(HIKYO_PREPUSH_STORYBOOK=skip && export HIKYO_PREPUSH_STORYBOOK && push fe-new) || fail 'skip push was refused'
grep -F 'skipping the Storybook suite' "$out" >/dev/null || fail 'skip warning missing'
expect_count suite 5
if (HIKYO_PREPUSH_STORYBOOK=1 && export HIKYO_PREPUSH_STORYBOOK && push fe-new); then fail 'invalid HIKYO_PREPUSH_STORYBOOK accepted'; fi
grep -F 'must be unset or "skip"' "$out" >/dev/null || fail 'invalid value message missing'
: >"$logs/sig-fail"
if (HIKYO_PREPUSH_STORYBOOK=skip && export HIKYO_PREPUSH_STORYBOOK && push fe-new); then fail 'skip bypassed the signature check'; fi
grep -F 'unsigned commit' "$out" >/dev/null || fail 'signature failure missing under skip'
rm "$logs/sig-fail"

# 7. Signatures run first: an unsigned frontend push never reaches the suite.
before=$(count suite)
: >"$logs/sig-fail"
expect_refused 'unsigned commit' fe-new
rm "$logs/sig-fail"
expect_count suite "$before"

# 8. Branch deletions are ignored entirely, even with a failing signature stub.
: >"$logs/sig-fail"
printf '(delete) %s refs/heads/gone %s\n' "$zero" "$base" | sh .githooks/pre-push origin url >"$out" 2>&1 || fail 'deletion was refused'
# SHA-256 repositories send a 64-zero object for the deletion.
printf '(delete) %s%s refs/heads/gone %s\n' "$zero" "$(printf '%024d' 0)" "$base" | sh .githooks/pre-push origin url >"$out" 2>&1 || fail 'SHA-256 deletion was refused'
rm "$logs/sig-fail"

# 9. Linked worktrees share the stamps and need their own clean checkout.
expect_ok fe-new
git worktree add -q "$root/linked" -b linked fe-new
expect_ok linked "$root/linked"
expect_count suite 6
git worktree remove --force "$root/linked"

# 10. The stamp file keeps only the last 50 passes.
i=0
while [ "$i" -lt 60 ]; do
	echo "old$i" >>"$gitdir/hikyo-storybook-passes"
	i=$((i + 1))
done
commit_change web/a.txt
expect_ok fe-new
[ "$(grep -c . "$gitdir/hikyo-storybook-passes")" = 50 ] || fail 'stamp file not bounded to 50'
expect_ok fe-new
expect_count suite 7

# 11. Pushing HEAD or a bare SHA is classified by the remote ref, so both are checked.
git switch -q go
: >"$logs/sig-fail"
printf 'HEAD %s refs/heads/go %s\n' "$(git rev-parse HEAD)" "$zero" | sh .githooks/pre-push origin url >"$out" 2>&1 && fail 'HEAD push skipped the signature check'
printf '%s %s refs/heads/go %s\n' "$(git rev-parse HEAD)" "$(git rev-parse HEAD)" "$zero" | sh .githooks/pre-push origin url >"$out" 2>&1 && fail 'SHA push skipped the signature check'
rm "$logs/sig-fail"
git switch -q fe-new
commit_change web/a.txt
before=$(count suite)
printf 'HEAD %s refs/heads/fe-new %s\n' "$(git rev-parse HEAD)" "$zero" | sh .githooks/pre-push origin url >"$out" 2>&1 || fail 'HEAD frontend push refused'
expect_count suite $((before + 1))
commit_change web/a.txt
before=$(count suite)
printf '%s %s refs/heads/fe-new %s\n' "$(git rev-parse HEAD)" "$(git rev-parse HEAD)" "$zero" | sh .githooks/pre-push origin url >"$out" 2>&1 || fail 'SHA frontend push refused'
expect_count suite $((before + 1))
# Tag-to-tag pushes stay unchecked; a branch pushed to a tag or review ref is checked.
: >"$logs/sig-fail"
printf 'refs/tags/v1 %s refs/tags/v1 %s\n' "$(git rev-parse HEAD)" "$zero" | sh .githooks/pre-push origin url >"$out" 2>&1 || fail 'tag-to-tag push refused'
for target in refs/tags/y refs/for/main; do
	printf 'refs/heads/fe-new %s %s %s\n' "$(git rev-parse HEAD)" "$target" "$zero" | sh .githooks/pre-push origin url >"$out" 2>&1 && fail "branch pushed to $target skipped the signature check"
	grep -F 'unsigned commit' "$out" >/dev/null || fail "$target push did not reach the signature check"
done
rm "$logs/sig-fail"

# 12. Edits made while the suite runs are never stamped.
commit_change web/a.txt
before=$(count suite)
: >"$logs/suite-edit"
expect_refused 'changed while the Storybook suite ran' fe-new
rm "$logs/suite-edit"
git checkout -q -- web/a.txt
expect_count suite $((before + 1))
expect_ok fe-new
expect_count suite $((before + 2))

# 13. Untracked files in new directories and ignored .env files refuse.
commit_change web/a.txt
mkdir -p web/newdir
echo stray >web/newdir/file
expect_refused 'check out and clean the branch' fe-new
rm -r web/newdir
echo SECRET=1 >web/.env.local
expect_refused 'check out and clean the branch' fe-new
rm web/.env.local
mkdir -p clients/ts/sub
echo SECRET=1 >clients/ts/sub/.env
expect_refused 'check out and clean the branch' fe-new
rm -r clients/ts/sub
expect_ok fe-new

# 14. An inner failure (an unwritable stamp file) fails the hook, not just the suite.
commit_change web/a.txt
chmod a-w "$gitdir"
if [ -w "$gitdir" ]; then
	chmod u+w "$gitdir"
	printf 'pre-push fixture: skipping the unwritable-stamp case (running as a user who ignores permissions)\n' >&2
else
	# The go test step also needs to write in the git directory; opt out of it here.
	if (HIKYO_PREPUSH_GOTEST=skip && export HIKYO_PREPUSH_GOTEST && push fe-new); then chmod u+w "$gitdir"; fail 'unwritable stamp file did not fail the hook'; fi
	chmod u+w "$gitdir"
	grep -F 'Permission denied' "$out" >/dev/null || fail 'expected the stamp write error'
fi

# 15. The root package.json is a frontend input.
git switch -q go
before=$(count suite)
git switch -q -c pkg "$base"
commit_change package.json
expect_ok pkg
expect_count suite $((before + 1))

# 16. A mode-only change is a new key, and a non-executable committed suite is
# refused before any stamp or run: CI executes the committed file.
git switch -q -c mode pkg
chmod -x scripts/ci/storybook-suite.sh
git add scripts/ci/storybook-suite.sh
git commit -q -m 'drop the suite executable bit'
before=$(count suite)
expect_refused 'storybook-suite.sh as an executable file' mode
expect_count suite "$before"
# A core.fileMode=false clone ignores the working copy's executable bit, so the
# committed mode itself must refuse.
git switch -q -c mode-ignored pkg
git config core.fileMode false
git update-index --chmod=-x scripts/ci/storybook-suite.sh
git commit -q -m 'commit the suite without its executable bit'
expect_refused 'storybook-suite.sh as an executable file' mode-ignored
git config --unset core.fileMode
git checkout -q -- scripts/ci/storybook-suite.sh # the work tree still has the executable bit the index dropped
expect_count suite "$before"

# 17. The golangci-lint ratchet runs on Go changes only, and failure, opt-out
# and an invalid opt-out behave like the Storybook gate.
git switch -q go
before=$(count golangci)
git switch -q -c gl "$base"
commit_change go.mod
expect_ok gl
expect_count golangci $((before + 1))
git switch -q pkg
expect_ok pkg
expect_count golangci $((before + 1))
git switch -q gl
commit_change internal/x.go
: >"$logs/golangci-fail"
echo 1 >"$logs/golangci-fail"
expect_refused 'reported issues' gl
grep -F "check out $(git rev-parse gl) (detached) and run scripts/ci/golangci-lint-new.sh refs/remotes/hikyo-upstream/main" "$out" >/dev/null || fail 'reproduce hint does not name the pushed commit and its script'
expect_count golangci $((before + 2))
echo 5 >"$logs/golangci-fail"
expect_refused 'reported issues or could not run' gl
echo 64 >"$logs/golangci-fail"
expect_refused 'could not start or finish its setup' gl
rm "$logs/golangci-fail"
(HIKYO_PREPUSH_GOLANGCI=skip && export HIKYO_PREPUSH_GOLANGCI && push gl) || fail 'golangci skip push was refused'
grep -F 'skipping the golangci-lint ratchet' "$out" >/dev/null || fail 'golangci skip warning missing'
expect_count golangci $((before + 4))
if (HIKYO_PREPUSH_GOLANGCI=1 && export HIKYO_PREPUSH_GOLANGCI && push gl); then fail 'invalid HIKYO_PREPUSH_GOLANGCI accepted'; fi
grep -F 'must be unset or "skip"' "$out" >/dev/null || fail 'invalid golangci value message missing'
# Signatures run first: a failing signature check never reaches the ratchet, with or without the opt-out.
before=$(count golangci)
: >"$logs/sig-fail"
expect_refused 'unsigned commit' gl
if (HIKYO_PREPUSH_GOLANGCI=skip && export HIKYO_PREPUSH_GOLANGCI && push gl); then fail 'golangci skip bypassed the signature check'; fi
rm "$logs/sig-fail"
expect_count golangci "$before"

# The ratchet lints exactly the pushed commit, in a temporary worktree.
# (C) a bad commit fixed only in the work tree is still refused.
commit_change internal/x.go
echo BAD >>internal/x.go
git add internal/x.go
git commit -q -m 'bad change'
git checkout -q HEAD~1 -- internal/x.go
expect_refused 'reported issues' gl
git checkout -q -- internal/x.go
git reset -q --hard HEAD~1
# (B) an untracked file with an issue does not refuse a good commit.
echo 'package x' >wip.go
expect_ok gl
# (D) a broken untracked file does not refuse it either.
echo 'this is not go' >wip.go
expect_ok gl
rm wip.go
# The lint ran on the pushed commit, in a worktree that is gone afterwards.
[ "$(tail -n 1 "$logs/golangci.log" | cut -d' ' -f2)" = "$(git rev-parse gl)" ] || fail 'ratchet did not lint the pushed commit'
lint_dir=$(tail -n 1 "$logs/golangci.log" | cut -d' ' -f3-)
[ "$lint_dir" != "$(pwd -P)" ] || fail 'ratchet ran in the checked-out tree'
[ ! -e "$lint_dir" ] || fail 'temporary worktree was left behind'
# The kept go test worktree is the only other registration allowed.
[ "$(git worktree list | grep -vc hikyo-gotest-tree | tr -d ' ')" = 1 ] || fail 'worktree registration left behind'
# A branch that is not checked out is linted, and refused when bad.
git branch -q gl-bad "$base"
git switch -q -c gl-other "$base"
git switch -q gl-bad
echo BAD >>internal/x.go
git add internal/x.go
git commit -q -m 'bad branch'
git switch -q gl-other
expect_refused 'reported issues' gl-bad
expect_ok gl
[ "$(tail -n 1 "$logs/golangci.log" | cut -d' ' -f2)" = "$(git rev-parse gl)" ] || fail 'non-checked-out push linted the wrong commit'
# Two branches in one push: each is linted at its own commit.
before=$(count golangci)
git branch gl-twin gl
git switch -q -c gl-two gl
commit_change internal/x.go
oid_a=$(git rev-parse gl-two)
oid_b=$(git rev-parse gl)
drop_passes
printf 'refs/heads/gl-two %s refs/heads/gl-two %s\nrefs/heads/gl %s refs/heads/gl %s\n' "$oid_a" "$zero" "$oid_b" "$zero" |
	sh .githooks/pre-push origin url >"$out" 2>&1 || fail 'two-branch push was refused'
expect_count golangci $((before + 2))
[ "$(tail -n 2 "$logs/golangci.log" | cut -d' ' -f2 | tr '\n' ' ')" = "$oid_a $oid_b " ] || fail 'two-branch push did not lint each commit'

# 18. Real pushes from a linked worktree, where git exports GIT_DIR for that
# worktree to the hook: the ratchet still lints exactly the pushed commit, with
# the pushed commit's config and script, in a fresh directory per push.
git switch -q go
git init -q --bare "$root/remote.git"
git remote add bare "$root/remote.git"
git config core.hooksPath .githooks
git worktree add -q "$root/lw" -b lw-co "$base"
# The pushing checkout holds a different (dirty) copy of the script, marked
# "checkout"; the committed copy every branch carries is marked "committed".
{
	sed -n 1p "$root/lw/scripts/ci/golangci-lint-new.sh"
	echo "echo checkout >>\"$logs/marker.log\""
	sed 1d "$root/lw/scripts/ci/golangci-lint-new.sh" | grep -v '^echo committed'
} >"$root/lw-script"
cat "$root/lw-script" >"$root/lw/scripts/ci/golangci-lint-new.sh"
marker() { tail -n 1 "$logs/marker.log"; }
config() { tail -n 1 "$logs/config.log"; }
git branch -q other-good "$base"
git switch -q other-good
commit_change internal/x.go
git switch -q -c other-bad "$base"
commit_change internal/x.go
echo BAD >>internal/x.go
git add internal/x.go
git commit -q -m 'bad'
git switch -q go
lw_push() { drop_passes; (cd "$root/lw" && git push -q bare "$@") >"$out" 2>&1; }
last() { tail -n 1 "$logs/golangci.log" | cut -d' ' -f"$1"; }
good_oid=$(git rev-parse other-good)
if lw_push other-bad:other-bad; then fail 'bad commit pushed from a linked worktree was accepted'; fi
grep -F 'reported issues' "$out" >/dev/null || fail 'linked-worktree refusal message missing'
lw_push other-good:other-good || fail 'good commit pushed from a linked worktree was refused'
[ "$(last 2)" = "$good_oid" ] || fail "linked-worktree push linted $(last 2), want $good_oid"
[ "$(tail -n 1 "$logs/gotest.log" | cut -d' ' -f2)" = "$good_oid" ] || fail 'linked-worktree push did not run the go tests at the pushed commit'
[ "$(marker)" = committed ] || fail "ran the $(marker) copy of the ratchet script, want the pushed commit's"
# The lint tree is a fresh directory per push, and is gone afterwards.
first_dir=$(last 3-)
[ ! -e "$first_dir" ] || fail 'lint directory left behind'
[ "$(config)" = tree ] || fail "the pushed tree has a config, but the ratchet got '$(config)'"
git branch -q other-good2 other-good
lw_push other-good2:other-good2 || fail 'second linked-worktree push was refused'
[ "$(last 3-)" != "$first_dir" ] || fail 'two pushes shared a lint directory'
# A dirty .golangci.yml in the pushing checkout does not change the verdict...
echo BADCFG >>"$root/lw/.golangci.yml"
git branch -q other-good3 other-good
lw_push other-good3:other-good3 || fail 'dirty config in the pushing checkout changed the verdict'
[ "$(config)" = tree ] || fail "the pushed tree's own config was not used: '$(config)'"
git -C "$root/lw" checkout -q -- .golangci.yml
# ...but one committed on the pushed branch does.
git switch -q -c other-badcfg other-good
echo BADCFG >>.golangci.yml
git commit -q -am 'bad config'
git switch -q go
if lw_push other-badcfg:other-badcfg; then fail 'committed bad config was accepted'; fi
grep -F 'bad config' "$out" >/dev/null || fail 'the committed bad config was not what refused the push'
# A pushed commit without the script falls back to the pushing checkout's copy.
git switch -q -c other-noscript other-good
git rm -q scripts/ci/golangci-lint-new.sh
git commit -q -m 'drop the script'
git switch -q go
before=$(count golangci)
lw_push other-noscript:other-noscript || fail 'script-less commit was refused'
expect_count golangci $((before + 1))
[ "$(last 2)" = "$(git rev-parse other-noscript)" ] || fail 'fallback script linted the wrong commit'
[ "$(marker)" = checkout ] || fail "fallback ran the $(marker) copy, want the pushing checkout's"
# Its reproduce hint names the checkout's script, which the pushed commit lacks.
echo 1 >"$logs/golangci-fail"
if lw_push other-noscript:other-noscript-red; then fail 'failing fallback lint was accepted'; fi
rm "$logs/golangci-fail"
grep -F "/lw/scripts/ci/golangci-lint-new.sh refs/remotes/hikyo-upstream/main" "$out" >/dev/null || fail 'fallback reproduce hint does not name the checkout script'
# A pushed commit with neither the script nor a .golangci.yml: the fallback
# script gets --config pointing at the pushing checkout's real config file.
git switch -q -c other-noboth other-good
git rm -q scripts/ci/golangci-lint-new.sh .golangci.yml
git commit -q -m 'drop the script and the config'
git switch -q go
lw_push other-noboth:other-noboth || fail 'commit without script and config was refused'
cfg_arg=$(config)
case "$cfg_arg" in "--config "*) ;; *) fail "expected a --config argument, got '$cfg_arg'" ;; esac
cfg_path=${cfg_arg#--config }
[ -f "$cfg_path" ] || fail "--config points at a missing file: $cfg_path"
[ "$(cd "$(dirname "$cfg_path")" && pwd -P)" = "$(cd "$root/lw" && pwd -P)" ] || fail "--config is not the pushing checkout's config: $cfg_path"
# A committed script without its executable bit fails closed, as in CI, which
# runs it directly: the push is refused, not silently run through the fallback.
git switch -q -c other-nox other-good
chmod -x scripts/ci/golangci-lint-new.sh
git commit -q -am 'script not executable'
git switch -q go
before=$(count golangci)
if lw_push other-nox:other-nox; then fail 'a non-executable committed script was accepted'; fi
grep -F 'reported issues or could not run' "$out" >/dev/null || fail 'non-executable script refusal message missing'
expect_count golangci "$before"
git worktree remove --force "$root/lw"

# 19. The affected Go tests run in a worktree at the pushed commit against the
# merge base; failure, opt-out and invalid values behave like the other two.
git switch -q -c gt "$base"
commit_change internal/x.go
before=$(count gotest)
expect_ok gt
expect_count gotest $((before + 1))
[ "$(tail -n 1 "$logs/gotest.log" | cut -d' ' -f1,2)" = "$base $(git rev-parse gt)" ] || fail 'go tests were not given the merge base and run at the pushed commit'
[ "$(tail -n 1 "$logs/gotest.log" | cut -d' ' -f3-)" != "$(pwd -P)" ] || fail 'go tests ran in the pushing checkout'
first_tree=$(tail -n 1 "$logs/gotest.log" | cut -d' ' -f3-)
git switch -q -c gt2 gt
commit_change internal/x.go
expect_ok gt2
[ "$(tail -n 1 "$logs/gotest.log" | cut -d' ' -f3-)" = "$first_tree" ] || fail 'the go test worktree was not reused for the next push'
[ "$(tail -n 1 "$logs/gotest.log" | cut -d' ' -f2)" = "$(git rev-parse gt2)" ] || fail 'the reused go test worktree is not at the pushed commit'
tree=$gitdir/hikyo-gotest-tree
# A push waits for a lock held by a live push. It runs its tests once the holder
# releases the lock, or dies without releasing it.
for end in release die; do
	# The holder's parent waits on it, so a killed holder is reaped even where
	# PID 1 does not reap: a zombie would still answer kill -0.
	: >"$root/holder"
	sh -c 'sleep 600 & echo $! >"$1"; wait' sh "$root/holder" >/dev/null 2>&1 &
	until [ -s "$root/holder" ]; do sleep 1; done
	holder=$(cat "$root/holder")
	mkdir "$tree.lock"
	echo "$holder $(uname -n)" >"$tree.lock/owner"
	: >"$out"
	# End the holder only once the push says it is waiting (bounded: 60s).
	(
		tries=0
		until grep -F 'waiting up to' "$out" >/dev/null || [ "$tries" -ge 60 ]; do
			sleep 1
			tries=$((tries + 1))
		done
		[ "$end" = die ] || rm -rf "$tree.lock"
		kill "$holder"
	) &
	before=$(count gotest)
	expect_ok gt2
	grep -F "another push (pid $holder) is running the Go tests" "$out" | grep -F 'waiting up to 3600s' >/dev/null || fail 'the push did not say it was waiting'
	expect_count gotest $((before + 1))
	wait
	[ ! -e "$tree.lock" ] || fail 'a lock was left behind'
done
# A wait that runs out refuses and names the holder.
mkdir "$tree.lock"
echo "$$ $(uname -n)" >"$tree.lock/owner"
HIKYO_PREPUSH_GOTEST_WAIT=1
export HIKYO_PREPUSH_GOTEST_WAIT
expect_refused "another push (pid $$) is running the Go tests" gt2
grep -F 'gave up after 1s' "$out" >/dev/null || fail 'the timed out wait did not say so'
# The remaining refusals need no wait; one left by a dead process is taken over.
HIKYO_PREPUSH_GOTEST_WAIT=0
rm -rf "$tree.lock"
mkdir "$tree.lock"
echo "$$ $(uname -n)" >"$tree.lock/owner"
expect_refused 'is running the Go tests' gt2
grep -F "rm -rf \"" "$out" | grep -F 'hikyo-gotest-tree.lock"' >/dev/null || fail 'the refusal does not give the command that clears the lock'
dead=$(sh -c 'echo $$')
# Another host's lock is never taken over, even with a dead-looking pid.
echo "$dead elsewhere.invalid" >"$tree.lock/owner"
expect_refused "a push (pid $dead) on host elsewhere.invalid" gt2
# Two pushes seeing the same dead owner: while one takes over, the other refuses
# and leaves the lock alone.
echo "$dead $(uname -n)" >"$tree.lock/owner"
mkdir "$tree.lock.takeover"
expect_refused 'is taking over the stale' gt2
[ -f "$tree.lock/owner" ] || fail 'a push removed a lock another push was taking over'
rmdir "$tree.lock.takeover"
expect_ok gt2
[ ! -e "$tree.lock" ] && [ ! -e "$tree.lock.takeover" ] || fail 'a lock was left behind'
# A lock without an owner file is never taken over, even when old: its creator
# may only be stalled between mkdir and writing the owner.
mkdir "$tree.lock"
expect_refused 'is taking the Go test lock' gt2
touch -t 202001010000 "$tree.lock"
expect_refused 'no owner recorded yet' gt2
[ -d "$tree.lock" ] || fail 'an ownerless lock was removed'
rmdir "$tree.lock"
expect_ok gt2
[ ! -e "$tree.lock" ] || fail 'a lock was left behind'
if (HIKYO_PREPUSH_GOTEST_WAIT=soon && push gt2); then fail 'invalid HIKYO_PREPUSH_GOTEST_WAIT accepted'; fi
grep -F 'HIKYO_PREPUSH_GOTEST_WAIT must be whole seconds' "$out" >/dev/null || fail 'invalid wait message missing'
unset HIKYO_PREPUSH_GOTEST_WAIT
# A dirty kept tree, a pruned registration, a corrupted tree and a deleted tree
# are all repaired, and the run is always at the pushed commit.
kept_ok() { expect_ok gt2; [ "$(tail -n 1 "$logs/gotest.log" | cut -d' ' -f2)" = "$(git rev-parse gt2)" ] || fail "$1: not at the pushed commit"; }
echo dirty >>"$tree/internal/x.go"
echo stray >"$tree/stray.txt"
kept_ok 'dirty tree'
[ ! -e "$tree/stray.txt" ] || fail 'a stray file survived in the kept tree'
git worktree prune
kept_ok 'prune with the tree present'
rm "$tree/.git"
kept_ok 'corrupted tree'
rm -rf "$tree"
kept_ok 'deleted tree'
git switch -q gt
echo 1 >"$logs/gotest-fail"
if push gt; then fail 'a failing go test run was accepted'; fi
grep -F 'Go tests failed' "$out" >/dev/null || fail 'go test failure message missing'
echo 130 >"$logs/gotest-fail"
if push gt; then fail 'an interrupted go test run was accepted'; fi
grep -F 'Go tests were interrupted' "$out" >/dev/null || fail 'go test interrupt message missing'
echo 64 >"$logs/gotest-fail"
if push gt; then fail 'a go test setup failure was accepted'; fi
grep -F 'could not start' "$out" >/dev/null || fail 'go test setup message missing'
before=$(count gotest)
(HIKYO_PREPUSH_GOTEST=skip && export HIKYO_PREPUSH_GOTEST && push gt) || fail 'go test skip push was refused'
grep -F 'skipping the affected Go tests' "$out" >/dev/null || fail 'go test skip warning missing'
expect_count gotest "$before"
rm "$logs/gotest-fail"
if (HIKYO_PREPUSH_GOTEST=yes && export HIKYO_PREPUSH_GOTEST && push gt); then fail 'invalid HIKYO_PREPUSH_GOTEST accepted'; fi
grep -F 'HIKYO_PREPUSH_GOTEST must be unset or "skip"' "$out" >/dev/null || fail 'invalid go test value message missing'
: >"$logs/sig-fail"
before=$(count gotest)
if (HIKYO_PREPUSH_GOTEST=skip && export HIKYO_PREPUSH_GOTEST && push gt); then fail 'go test skip bypassed the signature check'; fi
rm "$logs/sig-fail"
expect_count gotest "$before"
git switch -q -c gt-norunner gt
git rm -q scripts/ci/go-affected-test.sh
git commit -q -m "drop the runner"
expect_refused 'nor has an executable copy' gt-norunner
expect_count gotest "$before"
git switch -q -c gt-runner-mode gt
chmod -x scripts/ci/go-affected-test.sh
git add scripts/ci/go-affected-test.sh
git commit -q -m 'commit the runner without its executable bit'
expect_refused 'go-affected-test.sh as an executable file' gt-runner-mode
expect_count gotest "$before"
git switch -q gt

# 19b. A passed Go check is not repeated for the same commit and merge base. Only
# a pass is recorded, each check on its own, and signatures are always checked.
keep_passes=1
rm -f "$gitdir/hikyo-go-passes"
lint_before=$(count golangci)
test_before=$(count gotest)
expect_runs() { # LINT TEST: runs since the start of this case
	expect_count golangci $((lint_before + $1))
	expect_count gotest $((test_before + $2))
}
echo 1 >"$logs/gotest-fail"
expect_refused 'Go tests failed' gt
expect_runs 1 1
rm "$logs/gotest-fail"
expect_ok gt
grep -F "golangci-lint already passed for $(git rev-parse gt)" "$out" >/dev/null || fail 'the recorded lint pass was not reported'
expect_runs 1 2
expect_ok gt
expect_runs 1 2
: >"$logs/sig-fail"
expect_refused 'unsigned commit' gt
rm "$logs/sig-fail"
: >"$logs/review-lint-fail"
expect_refused 'em-dash' gt
rm "$logs/review-lint-fail"
# Tests that skipped PostgreSQL say nothing about a run with it.
(HIKYO_TEST_POSTGRES_DSN=postgres://fixture.invalid && export HIKYO_TEST_POSTGRES_DSN && push gt) || fail 'push with a DSN was refused'
# The lint shares the key, so it runs again too.
expect_runs 2 3
push_with() { # NAME=VALUE...: push gt with these variables
	drop_passes
	oid=$(git rev-parse gt)
	printf 'refs/heads/gt %s refs/heads/gt %s\n' "$oid" "$zero" | env "$@" sh .githooks/pre-push origin url >"$out" 2>&1 || fail "push with $* was refused"
}
# The value counts, not only the name, and so does any other HIKYO_ variable.
push_with HIKYO_TEST_POSTGRES_DSN=postgres://other.invalid
expect_runs 3 4
push_with HIKYO_DYNAMIC_PG_REQUIRED=1
expect_runs 4 5
push_with HIKYO_DYNAMIC_PG_REQUIRED=1 HIKYO_PREPUSH_GOTEST_WAIT=60
expect_runs 4 5
# A byte that is not UTF-8 elsewhere in the environment hides no variable.
push_with LANG=en_US.UTF-8 LC_ALL=en_US.UTF-8 "AAA=$(printf 'caf\351')" HIKYO_DYNAMIC_PG_REQUIRED=2
! grep -F 'WARNING' "$out" >/dev/null || fail 'a byte that is not UTF-8 made the environment unreadable'
expect_runs 5 6
push_with GOFLAGS=-race
expect_runs 6 7
! grep -F fixture.invalid "$gitdir/hikyo-go-passes" >/dev/null || fail 'a DSN was stored with the pass'
# Without a readable Go setup the checks run every time and nothing is recorded.
mkdir "$root/nogo"
printf '#!/bin/sh\nexit 1\n' >"$root/nogo/go"
chmod +x "$root/nogo/go"
push_with "PATH=$root/nogo:$PATH"
grep -F 'could not be recorded' "$out" >/dev/null || fail 'a pass without a readable Go setup gave no warning'
push_with "PATH=$root/nogo:$PATH"
expect_runs 8 9
# Another Go toolchain, FIPS mode and CI count too.
printf '#!/bin/sh\necho GOVERSION=other\n' >"$root/nogo/go"
push_with "PATH=$root/nogo:$PATH"
expect_runs 9 10
push_with GOFIPS140=latest
expect_runs 10 11
push_with CI=fixture
expect_runs 11 12
# So does a change to the hook. Its pass is recorded like any other, and undoing the
# change brings the earlier pass back.
cp -p .githooks/pre-push "$root/saved"
echo '# changed' >>.githooks/pre-push
expect_ok gt
expect_runs 12 13
expect_ok gt
! grep -F 'WARNING' "$out" >/dev/null || fail 'a changed hook made the state unreadable'
expect_runs 12 13
mv "$root/saved" .githooks/pre-push
expect_ok gt
expect_runs 12 13
# The commit's own scripts run, so edited, new or deleted ones here change nothing.
echo '# changed' >>scripts/ci/golangci-lint-new.sh
echo '# new' >scripts/ci/run-go-tool.sh
rm scripts/ci/go-affected-test.sh
expect_ok gt
! grep -F 'WARNING' "$out" >/dev/null || fail 'a changed check script in the checkout made the state unreadable'
expect_runs 12 13
rm scripts/ci/run-go-tool.sh
git checkout -q -- scripts/ci
# A commit without a check's script runs this checkout's copy, so that check runs
# every time and still refuses. The other check is recorded as usual.
without() { # SCRIPT: a branch gt-no-SCRIPT, pushed from the checkout of gt
	git switch -q -c "gt-no-$1" gt
	git rm -q "scripts/ci/$1"
	git commit -q -m "without $1"
	git switch -q gt
}
without golangci-lint-new.sh
expect_ok gt-no-golangci-lint-new.sh
expect_runs 13 14
expect_ok gt-no-golangci-lint-new.sh
expect_runs 14 14
echo 1 >"$logs/golangci-fail"
expect_refused 'golangci-lint reported issues' gt-no-golangci-lint-new.sh
rm "$logs/golangci-fail"
expect_runs 15 14
! grep -F "golangci-lint $(git rev-parse gt-no-golangci-lint-new.sh) " "$gitdir/hikyo-go-passes" >/dev/null || fail 'a pass of a script the commit does not have was recorded: golangci-lint'
without go-affected-test.sh
expect_ok gt-no-go-affected-test.sh
expect_runs 16 15
expect_ok gt-no-go-affected-test.sh
expect_runs 16 16
echo 1 >"$logs/gotest-fail"
expect_refused 'Go tests failed' gt-no-go-affected-test.sh
rm "$logs/gotest-fail"
expect_runs 16 17
! grep -F "affected Go tests $(git rev-parse gt-no-go-affected-test.sh) " "$gitdir/hikyo-go-passes" >/dev/null || fail 'a pass of a script the commit does not have was recorded: affected Go tests'
# Another commit, and another merge base for the same commit, are checked.
expect_ok gt2
expect_runs 17 18
git update-ref refs/remotes/hikyo-upstream/main gt
expect_ok gt2
expect_runs 18 19
git update-ref refs/remotes/hikyo-upstream/main "$base"
# An opt-out records nothing.
git switch -q -c gt3 gt
commit_change internal/x.go
(HIKYO_PREPUSH_GOTEST=skip HIKYO_PREPUSH_GOLANGCI=skip && export HIKYO_PREPUSH_GOTEST HIKYO_PREPUSH_GOLANGCI && push gt3) || fail 'skip push was refused'
expect_runs 18 19
expect_ok gt3
expect_runs 19 20
# A pass that cannot be recorded does not refuse the push.
rm -f "$gitdir/hikyo-go-passes"
mkdir "$gitdir/hikyo-go-passes"
expect_ok gt3
grep -F 'could not be recorded' "$out" >/dev/null || fail 'an unwritable pass file gave no warning'
rm -rf "$gitdir/hikyo-go-passes"
# Neither a failed write nor a failed rename of the pass file leaves a temporary file.
for tool in tail mv; do
	mkdir "$root/no$tool"
	# Only for the pass file: the Go test lock needs mv too.
	cat >"$root/no$tool/$tool" <<STUB
#!/bin/sh
case "\$*" in '-n 50' | *hikyo-go-passes*) exit 1 ;; esac
exec "$(command -v "$tool")" "\$@"
STUB
	chmod +x "$root/no$tool/$tool"
	push_with "PATH=$root/no$tool:$PATH"
	grep -F 'could not be recorded' "$out" >/dev/null || fail "a pass file that $tool could not write gave no warning"
	for left in "$gitdir"/hikyo-go-passes*; do
		[ ! -e "$left" ] || fail "a pass that $tool could not record left $left"
	done
done
# A failed lint is not recorded either.
git switch -q -c gt-bad gt
echo BAD >>internal/x.go
git add internal/x.go
git commit -q -m 'bad'
lint_before=$(count golangci)
expect_refused 'stub: new issue' gt-bad
expect_refused 'stub: new issue' gt-bad
expect_count golangci $((lint_before + 2))
keep_passes=
git switch -q gt

# 20. The import check gets exactly the changed Go files at the pushed commit,
# never runs without them, and blocks the push.
git switch -q -c gi "$base"
before=$(count goimports)
commit_change web/a.txt
(HIKYO_PREPUSH_STORYBOOK=skip && export HIKYO_PREPUSH_STORYBOOK && push gi) || fail 'non-Go push was refused'
git rm -q internal/x.go
git commit -q -m 'delete only'
(HIKYO_PREPUSH_STORYBOOK=skip HIKYO_PREPUSH_GOLANGCI=skip && export HIKYO_PREPUSH_STORYBOOK HIKYO_PREPUSH_GOLANGCI && push gi) || fail 'Go deletion push was refused'
expect_count goimports "$before"
git switch -q -c gi-files "$base"
commit_change 'internal/new file.go'
expect_ok gi-files
[ "$(tail -n 1 "$logs/goimports.log")" = "$(git rev-parse gi-files) ./internal/new file.go" ] || fail 'import check did not get the changed files at the pushed commit'
commit_change ./-dash.go
expect_ok gi-files
[ "$(tail -n 1 "$logs/goimports.log")" = "$(git rev-parse gi-files) ./-dash.go ./internal/new file.go" ] || fail 'import check must prefix a dash-leading file name with ./'
commit_change internal/dirty.go
echo DIRTY >>internal/dirty.go
git commit -q -am dirty
git switch -q go
# The other opt-outs never skip it.
if (HIKYO_PREPUSH_GOLANGCI=skip HIKYO_PREPUSH_GOTEST=skip && export HIKYO_PREPUSH_GOLANGCI HIKYO_PREPUSH_GOTEST && push gi-files); then fail 'dirty imports were accepted'; fi
grep -F 'the Go import check failed' "$out" >/dev/null || fail 'import refusal message missing'

# 21. An interrupted Storybook stage stops everything the suite started, in its
# process group or detached from it, so no server survives the hook (GH #1752).
git switch -q fe-new
before=$(count suite)
stamps_before=$(cat "$gitdir/hikyo-storybook-passes")
# In the sh run the suite has its own process group. Without setsid, dash, which
# cannot enable monitor mode without a terminal, leaves it without one, and the
# hook has only the listed tree: run the case there too, with a hook that never
# finds setsid, and once with a ps that cannot print lstart (BusyBox), where the
# hook must still KILL the listed tree instead of skipping every pid.
sed 's/if command -v setsid .*; then/if false; then/' .githooks/pre-push >"$root/no-setsid-hook"
! cmp -s .githooks/pre-push "$root/no-setsid-hook" || fail 'the no-setsid hook still looks for setsid'
mkdir -p "$root/ps-shim"
cat >"$root/ps-shim/ps" <<EOF
#!/bin/sh
case " \$* " in *lstart=*) echo lstart >>"$logs/lstart-queries"; exit 1 ;; esac
exec $(command -v ps) "\$@"
EOF
chmod +x "$root/ps-shim/ps"
runs='sh'
if command -v dash >/dev/null 2>&1; then runs="$runs dash dash-no-lstart"; fi
interrupted=0
for run in $runs; do
	hook_sh=${run%%-*} hook_file=.githooks/pre-push ps_path=$PATH
	[ "$hook_sh" != dash ] || hook_file=$root/no-setsid-hook
	[ "$run" != dash-no-lstart ] || ps_path=$root/ps-shim:$PATH
	rm -f "$logs/lstart-queries"
	interrupted=$((interrupted + 1))
	: >"$logs/suite-hang"
	: >"$logs/suite-children"
	rm -f "$logs/suite-ready"
	commit_change web/a.txt
	oid=$(git rev-parse fe-new)
	printf 'refs/heads/fe-new %s refs/heads/fe-new %s\n' "$oid" "$zero" >"$root/hook-input"
	# In a session of its own, so no run has a terminal for monitor mode.
	PATH="$ps_path" perl -MPOSIX=setsid -e 'setsid() > 0 or die; exec @ARGV' "$hook_sh" "$hook_file" origin url <"$root/hook-input" >"$out" 2>&1 &
	hook_pid=$!
	tries=0
	while [ ! -f "$logs/suite-ready" ] && [ "$tries" -lt 100 ]; do
		sleep 0.1
		tries=$((tries + 1))
	done
	# A zombie (exited, not yet reaped) counts as stopped.
	alive() { kill -0 "$1" 2>/dev/null && ! ps -o stat= -p "$1" 2>/dev/null | grep -q '^Z'; }
	# Stop the hook and the stub's children before failing, so none outlive the fixture.
	fail_stopping() {
		kill -KILL "$hook_pid" 2>/dev/null || :
		while read -r child; do kill -KILL "$child" 2>/dev/null || :; done <"$logs/suite-children"
		fail "$@"
	}
	[ -f "$logs/suite-ready" ] || fail_stopping 'suite stub did not reach the hanging stage'
	kill -TERM "$hook_pid"
	# Bound the hook's exit: one that never signals the suite blocks in its wait
	# until the stub's sleep ends, and an unbounded wait here would then pass (#2017).
	# The hook itself escalates to KILL after 10 s, so allow 20.
	tries=0
	while alive "$hook_pid" && [ "$tries" -lt 200 ]; do
		sleep 0.1
		tries=$((tries + 1))
	done
	alive "$hook_pid" && fail_stopping 'interrupted hook did not exit within 20 seconds; it left its suite running'
	hook_status=0
	wait "$hook_pid" || hook_status=$?
	hook_pid=
	rm -f "$logs/suite-hang" "$logs/suite-ready"
	# The signals are sent before the hook returns, but each child exits and is
	# reaped on its own schedule: allow up to 5 seconds. A child the hook missed
	# stays alive and fails.
	tries=0
	while :; do
		survivors=
		while read -r child; do
			if alive "$child"; then survivors="$survivors $child"; fi
		done <"$logs/suite-children"
		[ -n "$survivors" ] && [ "$tries" -lt 50 ] || break
		sleep 0.1
		tries=$((tries + 1))
	done
	if [ -n "$survivors" ]; then
		for child in $survivors; do kill -KILL "$child" 2>/dev/null || :; done
		fail "suite children survived the interrupted hook ($run):$survivors"
	fi
	[ "$hook_status" = 130 ] || fail "interrupted hook ($run) exited $hook_status, want 130"
	[ "$run" != dash-no-lstart ] || [ -s "$logs/lstart-queries" ] || fail 'the dash-no-lstart run did not use the ps without lstart'
done
# The interrupted runs recorded no pass stamp; a clean run later does.
[ "$(cat "$gitdir/hikyo-storybook-passes")" = "$stamps_before" ] || fail 'interrupted suite changed the pass stamps'
expect_ok fe-new
expect_count suite $((before + interrupted + 1))

# Text rules and the review score: both run on the pushed range, before the slow
# checks, and only the score can be skipped.
git switch -q -c review "$base"
commit_change internal/x.go
rm -f "$logs/review-lint.log" "$logs/review-score.log"
before=$(count golangci)
expect_ok review
oid=$(git rev-parse review)
[ "$(cat "$logs/review-lint.log")" = "$base $oid" ] || fail 'review-lint was not given the merge base and the pushed commit'
[ "$(cat "$logs/review-score.log")" = "check $base $oid" ] || fail 'the score check was not given the merge base and the pushed commit'
expect_count golangci $((before + 1))
: >"$logs/review-score-fail"
expect_refused 'coderabbit-preflight skill' review
expect_count golangci $((before + 1))
(HIKYO_PREPUSH_REVIEW=skip && export HIKYO_PREPUSH_REVIEW && push review) || fail 'review skip push was refused'
grep -F 'skipping the review score' "$out" >/dev/null || fail 'review skip warning missing'
if (HIKYO_PREPUSH_REVIEW=1 && export HIKYO_PREPUSH_REVIEW && push review); then fail 'invalid HIKYO_PREPUSH_REVIEW accepted'; fi
grep -F 'HIKYO_PREPUSH_REVIEW must be unset or "skip"' "$out" >/dev/null || fail 'invalid review value message missing'
: >"$logs/review-lint-fail"
if (HIKYO_PREPUSH_REVIEW=skip && export HIKYO_PREPUSH_REVIEW && push review); then fail 'review skip bypassed review-lint'; fi
grep -F 'review-lint refused' "$out" >/dev/null || fail 'review-lint refusal missing'
expect_count golangci $((before + 2))
rm "$logs/review-lint-fail" "$logs/review-score-fail"

# The real score script: any edit to the change needs a new score, while a reworded
# commit and a rebase that leaves the lines around it alone keep it.
score=$(dirname "$hook")/../scripts/git/review-score.sh
scored() { "$score" check "$1" HEAD >"$out" 2>&1; }
git switch -q -c long "$base"
numbers() { awk 'BEGIN { for (i = 1; i <= 40; i++) print i }'; }
numbers >long.txt
git add long.txt
git commit -q -m long
git switch -q -c scored
# \351 is not UTF-8: macOS awk refuses it in a UTF-8 locale.
numbers | awk '{ print } $1 == 20 { print "guard" }' >long.txt
printf 'caf\351\n' >latin.txt
git add latin.txt
git commit -q -am scored
if scored long; then fail 'an unreviewed branch passed'; fi
grep -F 'no recorded review score' "$out" >/dev/null || fail 'missing score message'
"$score" record long HEAD 0 0 1 >"$out" 2>&1 || fail 'one trivial (9/10) was refused'
scored long || fail 'a recorded 9/10 did not pass'
git commit -q --amend -m reworded
scored long || fail 'rewording a commit lost the score'
git switch -q -c moved long
{ echo 0; numbers; } >long.txt
echo two >unrelated.txt
git add -A
git commit -q -m moved
git cherry-pick scored >/dev/null 2>&1 || fail 'the clean rebase of the fixture conflicted'
scored moved~1 || fail 'a clean rebase lost the score'
git branch rebased-base moved~1
# The same line somewhere else in the file is a different change.
{ echo 0; numbers | awk '{ print } $1 == 22 { print "guard" }'; } >long.txt
git commit -q -am 'guard after the work'
if scored rebased-base; then fail 'a moved line kept its score'; fi
git switch -q -c edited moved~1
echo '   ' >>long.txt
git commit -q -am whitespace
if scored rebased-base; then fail 'an edited diff kept its score'; fi
git branch -f moved rebased-base
for counts in '0 1 0' '1 0 0' '0 0 2'; do
	# shellcheck disable=SC2086 # three separate counts
	if "$score" record moved HEAD $counts >"$out" 2>&1; then fail "counts $counts were accepted"; fi
	if scored moved; then fail "a score below 9 passed ($counts)"; fi
done
grep -F 'a recorded score of 8/10' "$out" >/dev/null || fail 'low score message missing'
"$score" record moved HEAD 0 0 0 >"$out" 2>&1 || fail '10/10 was refused'
scored moved || fail 'the newest score did not decide'
if "$score" record moved HEAD 0 0 -1 >"$out" 2>&1; then fail 'a negative count was accepted'; fi
if "$score" check absent HEAD >"$out" 2>&1; then fail 'an unknown base passed'; fi
printf 'x\0y' >blob.bin
git add blob.bin
git commit -q -m binary
if scored moved; then fail 'a new binary file kept the old score'; fi
"$score" record moved HEAD 0 0 0 >"$out" 2>&1 || fail 'binary diff was not recorded'
printf 'x\0z' >blob.bin
git commit -q -am 'binary edit'
if scored moved; then fail 'a changed binary file kept its score'; fi
"$score" record moved HEAD 0 0 0 >"$out" 2>&1 || fail 'the binary edit was not recorded'
chmod +x blob.bin
git commit -q -am 'mode change'
if scored moved; then fail 'a changed file mode kept the score'; fi

printf 'pre-push fixture: signatures run first; the suite runs once per frontend key and is skipped on stamps, branch deletions, non-frontend pushes and explicit opt-out; dirty, foreign or failing runs refuse; an interrupted suite leaves no process behind; the golangci-lint ratchet runs on Go changes only and honours its own opt-out; the affected Go tests run at the pushed commit and honour theirs; the Go import check runs on changed Go files at the pushed commit; the text rules and the review score run before the slow checks\n'
