#!/bin/sh
set -eu

: "${GO_BIN:=go}"

[ "$#" -eq 2 ] || {
	printf 'usage: %s OWNER/REPO COMMIT\n' "$0" >&2
	exit 2
}

repository=$1
commit=$2
if ! printf '%s\n' "$repository" | grep -Eq '^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$'; then
	printf 'green main: invalid repository %s\n' "$repository" >&2
	exit 2
fi
if ! printf '%s\n' "$commit" | grep -Eq '^[0-9a-f]{40}$'; then
	printf 'green main: commit must be a full lowercase SHA-1\n' >&2
	exit 2
fi

# A failure here exits 4: the shell's own status 1 would read as "not green".
repo_root=$(CDPATH='' cd -- "$(dirname "$0")/../.." && pwd) || exit 4
# Exit 0: complete green source proof with a full race run and a passed macOS run. Exit 1: one of them is
# missing. Exit 4: GitHub could not be read. Exit 2: bad usage.
# The verifier accepts complete exact landed merge-group proof as well as
# manual/legacy full-main proof. It authenticates the producer, latest attempt,
# approved execution definition and every native job; a same-name check or
# candidate-authored artifact cannot replace source execution evidence.
# The macOS tests run outside that graph (docs/adr/ci-coverage-cuts.md, cut 5), so every
# stable release path asks for them here. Nightlies and promotions call the verifier
# directly, without the macOS mode.
# "go run" hides the program's exit status, so the verifier reports its class
# through a file. The class starts as "lookup" (could not look), and only the
# verifier's own definite verdict changes it to "not-green": a build failure or a
# crash before the verdict is never read as "not green".
class=$(mktemp "${TMPDIR:-/tmp}/hikyo-green-class.XXXXXX") || exit 4
trap 'rm -f "$class"' EXIT HUP INT TERM
# prove MODE REASON [VERIFIER ARGUMENTS...]: returns only when the verifier accepts the commit.
prove() {
	mode=$1 reason=$2
	shift 2
	printf 'lookup\n' >"$class" || exit 4
	if ! error=$("$GO_BIN" -C "$repo_root" run -p 2 ./scripts/ci/source-proof \
		--repository "$repository" --mode "$mode" --commit "$commit" "$@" --failure-class "$class" 2>&1 >/dev/null); then
		[ -z "$error" ] || printf '%s\n' "$error" >&2
		if [ "$(cat "$class")" = not-green ]; then
			# "go run" ends with its own line, and callers quote only the last one: it says why.
			why=$(printf '%s\n' "$error" | sed -n 's/^source proof: //p' | tail -n 1)
			printf 'green main: exact commit %s: %s; it %s\n' "$commit" "${why:-refused}" "$reason" >&2
			exit 1
		fi
		printf 'green main: could not read GitHub or run the verifier for exact commit %s; nothing is decided\n' "$commit" >&2
		exit 4
	fi
}
# A nightly also accepts a commit whose own queue run raced only some packages (cut 8).
prove main "needs complete authenticated source proof from a run that raced every package; if it has none, run and wait for, while it is the tip of main: gh workflow run ci-main.yml --repo $repository --ref main" \
	--authority-commit "$commit" --full-race
prove macos "has no macOS pass that counts. 'The macOS run' in the online signing guide says how to go on. Only if the reason asks for a new run, or there is none yet: gh workflow run macos-scan.yml --repo $repository --ref main -f revision=$commit"

printf 'green main: exact commit %s passed CI and the macOS tests\n' "$commit"
