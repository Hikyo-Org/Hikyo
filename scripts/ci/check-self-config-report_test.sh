#!/usr/bin/env bash
# Run the real check against a fixture checkout holding the real report sources,
# with the Go inventory generator stubbed to emit a chosen inventory (#1692).
set -euo pipefail
script_dir=$(CDPATH='' cd -- "$(dirname "$0")" && pwd)
owner=$(CDPATH='' cd -- "$script_dir/../.." && pwd)
dir=docs/reports/self-configuration
work=$(mktemp -d "${TMPDIR:-/tmp}/hikyo-self-config-fixture.XXXXXX")
trap 'rm -rf "$work"' EXIT
fail() { printf 'self-config report fixture: %s\n' "$*" >&2; exit 1; }
mkdir -p "$work/repo/$dir" "$work/bin"
cp -R "$owner/$dir/." "$work/repo/$dir/"
cd "$work/repo"
git init -q
git add .
git -c user.name=Fixture -c user.email=fixture@example.invalid -c commit.gpgsign=false commit -q -m fixture
cat >"$work/bin/go" <<'STUB'
#!/usr/bin/env bash
set -eu
[ "$*" = 'run ./scripts/self-config-inventory' ] || exit 34
cat "$FIXTURE_INVENTORY"
STUB
chmod +x "$work/bin/go"
export PATH="$work/bin:$PATH" FIXTURE_INVENTORY="$work/repo/$dir/variable-inventory.json"
# The committed inventory is what the generator reproduces in the clean case.
cp "$FIXTURE_INVENTORY" "$work/inventory.json"
export FIXTURE_INVENTORY="$work/inventory.json"

snapshot() { find "$dir" -type f -exec shasum {} + | sort; git status --porcelain; }
refuse() {
	local expected=$1
	snapshot >"$work/before"
	if sh "$script_dir/check-self-config-report.sh" >"$work/output" 2>&1; then fail "unexpectedly passed: $expected"; fi
	grep -F -- "$expected" "$work/output" >/dev/null || { cat "$work/output" >&2; fail "missing message: $expected"; }
	snapshot >"$work/after"
	cmp "$work/before" "$work/after" || fail "refusal changed the checkout: $expected"
}

sh "$script_dir/check-self-config-report.sh"
[ -z "$(git status --porcelain)" ] || fail 'a clean pass dirtied the tree'

# Stale index.html, edited in the working tree, is reported and never overwritten.
printf '<!-- stale -->\n' >>"$dir/index.html"
refuse 'self-config report is stale (index.html)'
git checkout -q -- "$dir/index.html"

# Stale inventory: the generator now differs from the committed file.
printf '\n' >>"$dir/variable-inventory.json"
refuse 'self-config report is stale (variable-inventory.json)'
git checkout -q -- "$dir/variable-inventory.json"

# A file the directory does not track.
printf 'x\n' >"$dir/leftover.txt"
refuse 'untracked self-config report files'
rm "$dir/leftover.txt"

# A server input without a coverage row makes build.mjs throw.
node -e '
const inventory = JSON.parse(require("node:fs").readFileSync(process.argv[1], "utf8"));
const server = inventory.find((entry) => entry.audience === "server");
inventory.push({ ...server, key: "HIKYO_FIXTURE_UNCOVERED_INPUT" });
require("node:fs").writeFileSync(process.argv[1], JSON.stringify(inventory, null, 2) + "\n");
' "$FIXTURE_INVENTORY"
refuse 'Server coverage must map every recognized server input exactly once'
printf 'self-config report fixture: clean pass, stale outputs, untracked file and coverage throw left the checkout untouched\n'
