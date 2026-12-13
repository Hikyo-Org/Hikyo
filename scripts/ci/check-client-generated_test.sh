#!/usr/bin/env bash
# The freshness check must pass on a current tree and fail on a stale, extra, or missing generated file,
# and it must leave the caller's generated tree byte-identical whether generation succeeds or fails.
# pnpm is a stub that "generates" the contract's output from $fresh; the real generator runs in CI.
set -euo pipefail
script_dir=$(CDPATH='' cd -- "$(dirname "$0")" && pwd)
work=$(mktemp -d "${TMPDIR:-/tmp}/hikyo-client-generated-test.XXXXXX")
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/bin" "$work/fresh/client" "$work/repo/api" "$work/repo/clients/ts/src" "$work/repo/clients/ts/node_modules"
printf 'types v2\n' >"$work/fresh/types.gen.ts"
printf 'client\n' >"$work/fresh/client/index.ts"
printf 'openapi: 3.1.0\n' >"$work/repo/api/openapi.yaml"
printf 'installed\n' >"$work/repo/clients/ts/node_modules/marker"
# The stub writes where --dir points, as pnpm does, and needs the layout the real generator
# reads: the contract at ../../api/openapi.yaml and the installed node_modules. It does not
# clear src/generated first, so the check itself must start the copy without the caller's files.
cat >"$work/bin/pnpm" <<STUB
#!/bin/sh
[ "\$1" = --dir ] && [ "\$3 \$4" = 'run generate' ] && [ \$# -eq 4 ] || exit 64
cd "\$2" || exit 65
[ -f ../../api/openapi.yaml ] && [ -f node_modules/marker ] || exit 66
if [ -e "$work/fail" ]; then
	mkdir -p src/generated && printf 'partial\n' >src/generated/types.gen.ts
	exit 1
fi
cp -R "$work/fresh" src/generated
STUB
chmod +x "$work/bin/pnpm"
cd "$work/repo"
reset_tree() {
	rm -rf clients/ts/src/generated "$work/fail"
	cp -R "$work/fresh" clients/ts/src/generated
}
check() {
	rm -rf "$work/snapshot"
	cp -R clients/ts/src/generated "$work/snapshot"
	local status=0
	PATH="$work/bin:$PATH" bash "$script_dir/check-client-generated.sh" >"$work/output" 2>&1 || status=$?
	if ! diff -r "$work/snapshot" clients/ts/src/generated >&2; then
		printf 'client generated fixture: the check rewrote the caller'\''s generated tree\n' >&2
		exit 1
	fi
	return "$status"
}
expect_fail() {
	if check; then cat "$work/output" >&2; printf 'client generated fixture: %s passed, want failure\n' "$1" >&2; exit 1; fi
	grep -F "$2" "$work/output" >/dev/null || { cat "$work/output" >&2; printf 'client generated fixture: %s did not report %s\n' "$1" "$2" >&2; exit 1; }
}
stale='is stale against api/openapi.yaml'
# The check judges what the generator emits against the tree as it stands, with no
# repository state involved, so uncommitted regenerated work passes.
reset_tree
check
printf 'types v1\n' >clients/ts/src/generated/types.gen.ts
expect_fail 'a stale file' "$stale"
reset_tree
printf 'leftover\n' >clients/ts/src/generated/removed-from-contract.gen.ts
expect_fail 'a file the generator no longer emits' "$stale"
reset_tree
rm clients/ts/src/generated/client/index.ts
expect_fail 'a deleted generated file' "$stale"
reset_tree
printf 'types v1\n' >clients/ts/src/generated/types.gen.ts
touch "$work/fail"
expect_fail 'a failed generation' 'generation failed'
reset_tree
check
printf 'client generated fixture: fresh, stale, leftover, missing and failed generations judged without touching the tree\n'
