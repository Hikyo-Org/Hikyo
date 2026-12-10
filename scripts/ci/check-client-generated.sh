#!/usr/bin/env bash
# The generated TypeScript client must match api/openapi.yaml. Same freshness
# check as the `client` job in ci.yml, without PostgreSQL or Go: regenerate into a
# disposable copy and compare with the tree as it stands, so uncommitted local work
# is judged too and the caller's tree is never rewritten, whether generation
# succeeds or fails.
# Run from the repository root with dependencies installed in clients/ts.
set -euo pipefail

generated=clients/ts/src/generated
copy=$(mktemp -d "${TMPDIR:-/tmp}/hikyo-client-generated.XXXXXX")
trap 'rm -rf "$copy"' EXIT
# Same relative layout as the repository: the generator reads ../../api/openapi.yaml.
mkdir -p "$copy/api" "$copy/clients/ts"
cp api/openapi.yaml "$copy/api/"
shopt -s dotglob nullglob
for entry in clients/ts/*; do
	[ "$entry" = clients/ts/node_modules ] || cp -R "$entry" "$copy/clients/ts/"
done
rm -rf "${copy:?}/$generated"
ln -s "$PWD/clients/ts/node_modules" "$copy/clients/ts/node_modules"
if ! pnpm --dir "$copy/clients/ts" run generate; then
	printf 'check-client-generated: generation failed; %s was left unchanged\n' "$generated" >&2
	exit 1
fi
# -r also reports files present on only one side, so leftovers and deletions fail too.
if ! diff -ru "$generated" "$copy/$generated" >&2; then
	printf 'check-client-generated: %s is stale against api/openapi.yaml; run pnpm --dir clients/ts run generate and commit the result\n' "$generated" >&2
	exit 1
fi
