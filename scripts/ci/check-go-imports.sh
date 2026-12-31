#!/usr/bin/env bash
set -euo pipefail

# The one owner of the goimports pin and the generated-file exclusion: ci.yml
# preflight (no arguments: the whole tree), fast feedback and the pre-push hook
# (FILE arguments, relative to the repository root).
goimports=golang.org/x/tools/cmd/goimports@v0.53.0

cd "$(git rev-parse --show-toplevel)"
files=()
list_files() {
	if (($# > 0)); then
		printf '%s\0' "$@"
	else
		git ls-files -z --cached --others --exclude-standard -- '*.go'
	fi
}
candidates=()
while IFS= read -r -d '' path; do
	# An unstaged deletion remains in the index, but has no imports to check.
	[[ -f "$path" ]] || continue
	candidates+=("$path")
done < <(list_files "$@")
if ((${#candidates[@]} == 0)); then exit 0; fi

# Generated imports belong to their pinned generator. For example,
# controller-gen intentionally omits the metav1 alias goimports adds.
# One grep lists them, in the order given. A file it cannot read is not listed,
# so goimports still gets it and fails.
generated=()
while IFS= read -r -d '' path; do
	generated+=("$path")
done < <(printf '%s\0' "${candidates[@]}" | xargs -0 grep -l --null -e '^// Code generated .*DO NOT EDIT' --)
next=0
for path in "${candidates[@]}"; do
	if [[ "$path" == "${generated[next]:-}" ]]; then
		next=$((next + 1))
	else
		files+=("$path")
	fi
done

if ((${#files[@]} == 0)); then exit 0; fi
unformatted=$(go run "$goimports" -l "${files[@]}")
if [[ -n "$unformatted" ]]; then
	printf 'Go import formatting differs in:\n%s\n' "$unformatted" >&2
	printf 'Fix with: go run %s -w FILE...\n' "$goimports" >&2
	exit 1
fi
printf 'Go import formatting passed for %s handwritten files\n' "${#files[@]}"
