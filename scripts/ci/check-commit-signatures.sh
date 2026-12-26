#!/bin/sh
set -eu

# INTEGRATED names a second canonical tip (dev beside main) whose commits are
# also already admitted, so a back-merge checks only the commits it adds.
if [ "$#" -lt 2 ] || [ "$#" -gt 4 ]; then
	printf 'usage: %s BASE HEAD [REPOSITORY [INTEGRATED]]\n' "$0" >&2
	exit 2
fi

base=$1
head=$2
repo=${3:-.}

base_commit=$(git -C "$repo" rev-parse --verify "$base^{commit}" 2>/dev/null) \
	|| { printf 'Signature check: invalid base %s\n' "$base" >&2; exit 2; }
head_commit=$(git -C "$repo" rev-parse --verify "$head^{commit}" 2>/dev/null) \
	|| { printf 'Signature check: invalid head %s\n' "$head" >&2; exit 2; }
integrated_commit=
if [ -n "${4:-}" ]; then
	integrated_commit=$(git -C "$repo" rev-parse --verify "$4^{commit}" 2>/dev/null) \
		|| { printf 'Signature check: invalid integrated tip %s\n' "$4" >&2; exit 2; }
fi
git -C "$repo" merge-base "$base_commit" "$head_commit" >/dev/null \
	|| { printf 'Signature check: base and head have no merge base\n' >&2; exit 2; }

# Not from a merge base: with criss-cross history one base leaves commits the other covers.
commits=$(git -C "$repo" rev-list --reverse "$head_commit" --not "$base_commit" ${integrated_commit:+"$integrated_commit"})
if [ -z "$commits" ]; then
	# A branch may only advance to already-integrated canonical history. There
	# are no new commits to inspect, but the requested tip must still be trusted.
	commits=$head_commit
fi

failed=0
for commit in $commits; do
	status=$(git -C "$repo" show -s --format='%G?' "$commit")
	if [ "$status" != G ]; then
		printf 'Signature check: %s is not locally verified (status %s)\n' "$commit" "$status" >&2
		failed=1
	fi
done

[ "$failed" -eq 0 ] || exit 1
printf 'Signature check: %s commits cryptographically verified\n' "$(printf '%s\n' "$commits" | wc -l | tr -d ' ')"
