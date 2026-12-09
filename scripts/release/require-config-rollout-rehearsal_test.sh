#!/bin/sh
set -eu
script_dir=$(CDPATH='' cd -- "$(dirname "$0")" && pwd)
fixture=$(mktemp -d "${TMPDIR:-/tmp}/hikyo-rehearsal-gate.XXXXXX")
trap 'rm -rf "$fixture"' EXIT HUP INT TERM
cat >"$fixture/gh" <<'STUB'
#!/bin/sh
case $2 in
*/compare/*) printf '%s\n' "${RELATION:-ahead}" ;;
*) [ -f "$RUNS" ] && cat "$RUNS" ;;
esac
STUB
chmod +x "$fixture/gh"
commit=1111111111111111111111111111111111111111

run() { # run_number status conclusion [revision] [branch]
	printf '{"run_number":%s,"status":"%s","conclusion":%s,"display_title":"config-rollout rehearsal %s","head_branch":"%s","event":"workflow_dispatch","head_sha":"abc","html_url":"u%s"}' \
		"$1" "$2" "$3" "${4:-$commit}" "${5:-main}" "$1"
}
expect() { # want-status name [run...]
	want=$1 name=$2
	shift 2
	(IFS=,; printf '{"workflow_runs":[%s]}\n' "$*") >"$fixture/runs"
	got=0
	RUNS="$fixture/runs" GH_BIN="$fixture/gh" "$script_dir/require-config-rollout-rehearsal.sh" owner/repo "$commit" >/dev/null 2>&1 || got=$?
	[ "$got" = "$want" ] || { printf 'rehearsal gate fixture: %s exited %s, want %s\n' "$name" "$got" "$want" >&2; exit 1; }
}

green=$(run 2 completed '"success"')
expect 0 green "$green"
RELATION=diverged; export RELATION
expect 1 'definition off main' "$green"
unset RELATION
expect 0 'green after red' "$(run 1 completed '"failure"')" "$green"
expect 1 missing
# Only the newest 100 dispatches are read, so a commit not found says so.
printf '{"workflow_runs":[]}\n' >"$fixture/runs"
RUNS="$fixture/runs" GH_BIN="$fixture/gh" "$script_dir/require-config-rollout-rehearsal.sh" owner/repo "$commit" 2>&1 >/dev/null |
	grep -F 'is missing among the newest 100 main dispatches' >/dev/null || { printf 'rehearsal gate fixture: a missing run must name the 100-run window\n' >&2; exit 1; }
expect 1 'newer red' "$green" "$(run 3 completed '"failure"')"
expect 1 'newer running' "$green" "$(run 3 in_progress null)"
expect 1 skipped "$(run 2 completed '"skipped"')"
expect 1 'other revision' "$(run 2 completed '"success"' 2222222222222222222222222222222222222222)"
expect 1 'branch definition' "$(run 2 completed '"success"' "$commit" feature)"

got=0
RUNS="$fixture/absent" GH_BIN="$fixture/gh" "$script_dir/require-config-rollout-rehearsal.sh" owner/repo "$commit" >/dev/null 2>&1 || got=$?
[ "$got" = 4 ] || { printf 'rehearsal gate fixture: lookup failure exited %s\n' "$got" >&2; exit 1; }
got=0
GH_BIN="$fixture/gh" "$script_dir/require-config-rollout-rehearsal.sh" owner/repo short >/dev/null 2>&1 || got=$?
[ "$got" = 2 ] || { printf 'rehearsal gate fixture: bad SHA exited %s\n' "$got" >&2; exit 1; }
printf 'rehearsal gate fixtures passed\n'
