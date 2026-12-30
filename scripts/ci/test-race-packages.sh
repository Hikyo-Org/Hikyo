#!/usr/bin/env bash
# Each shard retains its assigned packages. Run filtered app/service suites
# sequentially after peers to avoid PostgreSQL checkpoint/fsync contention.
# Peers, including the other filtered split suites, share a two-wide pool
# with one go test per entry, in the planner's longest-first order.
set -euo pipefail
if [[ "$#" != 1 || ! -f "$1" || ! -r "$1" ]]; then
  echo 'test race: expected one readable shard package file' >&2
  exit 1
fi
work=$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/hikyo-test-race.XXXXXX")
trap 'rm -rf "$work"' EXIT
cp "$1" "$work/shard"
isolation_package=$(go list ./internal/isolation)
app_package=$(go list ./internal/app)
service_package=$(go list ./internal/service)
store_package=$(go list ./internal/store)
store_migrate_package=$(go list ./internal/store/migrate)
store_upgrade_package=$(go list ./internal/store/upgrade)
upgradegate_package=$(go list ./internal/upgradegate)
upgradecustody_package=$(go list ./internal/upgradecustody)
scripts_ci_package=$(go list ./scripts/ci)
api_package=$(go list ./api)
go list ./... >"$work/all"
printf '%s\n' "$isolation_package" "$app_package" "$service_package" "$store_package" "$store_migrate_package" "$store_upgrade_package" "$upgradegate_package" \
  "$upgradecustody_package" "$scripts_ci_package" "$api_package" >"$work/expected"
if [[ -n $(sort "$work/expected" | uniq -d) || -n $(sort "$work/all" | uniq -d) ]] ||
  [[ $(grep -Fxc -f "$work/expected" "$work/all" || true) != 10 ]]; then
  echo 'test race: package inventory is missing or duplicates an expected package' >&2
  exit 1
fi
if [[ ! -s "$work/shard" || -n $(cut -f1 "$work/shard" | sort | uniq -d) ]]; then
  echo 'test race: shard inventory is empty or contains duplicate packages' >&2
  exit 1
fi
: >"$work/concurrent"
: >"$work/filtered"
while IFS= read -r line || [[ -n "$line" ]]; do
  package=${line%%$'\t'*}
  filter=
  if [[ "$line" == *$'\t'* ]]; then
    filter=${line#*$'\t'}
  fi
  if [[ -z "$package" || "$package" == "$isolation_package" ]] ||
    ! grep -Fxq -- "$package" "$work/all"; then
    echo 'test race: shard contains an unknown, empty or isolation package' >&2
    exit 1
  fi
  if [[ "$package" == "$app_package" || "$package" == "$service_package" ||
    "$package" == "$store_package" || "$package" == "$store_migrate_package" || "$package" == "$store_upgrade_package" ||
    "$package" == "$upgradegate_package" || "$package" == "$upgradecustody_package" ||
    "$package" == "$scripts_ci_package" || "$package" == "$api_package" ]]; then
    # Only the planner's split suites (raceTargetSeconds) may carry an anchored
    # alternation of target names; TestRaceSchedulerAcceptsEveryPlannedSplitSuite
    # keeps this list and the planner's in step.
    if [[ ! "$filter" =~ ^\^\([A-Za-z0-9_]+(\|[A-Za-z0-9_]+)*\)\$$ ]]; then
      echo 'test race: split suite requires exactly one anchored target-name filter' >&2
      exit 1
    fi
    if [[ "$package" == "$app_package" || "$package" == "$service_package" ]]; then
      printf '%s\t%s\n' "$package" "$filter" >>"$work/filtered"
    else
      printf '%s\t%s\n' "$package" "$filter" >>"$work/concurrent"
    fi
  elif [[ "$line" == *$'\t'* ]]; then
    echo 'test race: only split suites carry target filters' >&2
    exit 1
  else
    printf '%s\n' "$package" >>"$work/concurrent"
  fi
done <"$work/shard"
# Preserve readable Go output while retaining per-target/package JSON and
# invocation wall time. Timing files survive the temporary shard inventory and
# are uploaded even on a failed shard; no test flags or filters are relaxed.
export RACE_TIMINGS_DIR="${RACE_TIMINGS_DIR:-${RUNNER_TEMP:-${TMPDIR:-/tmp}}/hikyo-race-timings}"
mkdir -p "$RACE_TIMINGS_DIR"
# The assigned set, written before anything runs and uploaded with the timings:
# race-weights takes a shard only when every entry has a passing wall record.
jq -Rsc 'split("\n") | map(select(length > 0) | split("\t") | {Package: .[0], Filter: (.[1] // "")})' \
  "$work/shard" >"$RACE_TIMINGS_DIR/assigned.json"
# Never narrow what the detector instruments with -gcflags=<pattern>=-race=false:
# the linker keeps one copy of each generic instantiation, so a package
# compiled without the detector can strip instrumentation from std and Hikyo
# code (every sync.Map lost its happens-before edges once modernc.org/sqlite
# was excluded; cut 4 of docs/adr/ci-coverage-cuts.md). Go does not support a
# package-level race opt-out (golang/go#83598, closed as not planned). Leave
# tests out and run them plainly instead, as the SQLite pass below does.
run_race() {
  local timing started elapsed filter='' result=0
  timing=$(mktemp "$RACE_TIMINGS_DIR/invocation.XXXXXX") || return
  printf '%s\n' "$timing.json" >>"$RACE_INVOCATIONS"
  started=$SECONDS
  if [[ "${1:-}" == -run ]]; then filter=$2; fi
  go test -json -race -p 2 -timeout=20m -vet=off -count=1 "$@" |
    tee "$timing.json" |
    jq --unbuffered -rj 'select(.Action == "output" or .Action == "build-output") | .Output' || result=$?
  elapsed=$((SECONDS - started))
  jq -cn --arg package "${!#}" --arg filter "$filter" --argjson seconds "$elapsed" --argjson status "$result" \
    '{Package: $package, Filter: $filter, WallSeconds: $seconds, ExitCode: $status}' >"$timing.wall.json" || return
  rm "$timing" || return
  return "$result"
}
export -f run_race
export RACE_INVOCATIONS="$work/invocations"
: >"$RACE_INVOCATIONS"
# Cut 4: a merge group's race pass leaves the tests routed through
# SkipSQLiteUnderRace (internal/upgradegate/testfixture) to a plain pass below,
# which must reach exactly them. Every other event races them too.
merge_group=false
if [[ "${GITHUB_EVENT_NAME:-}" == merge_group ]]; then
  merge_group=true
  export HIKYO_RACE_SQLITE=skip
else
  unset HIKYO_RACE_SQLITE
fi
status=0
if [[ -s "$work/concurrent" ]]; then
  # A validated filter holds no blank, quote or backslash, so xargs passes it
  # through intact as the second argument. Each child preserves pipe failures.
  # shellcheck disable=SC2016
  xargs -P 2 -L 1 bash -euo pipefail -c 'if [ "$#" = 2 ]; then set -- -run "$2" "$1"; fi; run_race "$@"' race <"$work/concurrent" || status=1
fi
while IFS=$'\t' read -r package filter; do
  run_race -run "$filter" "$package" || status=1
done <"$work/filtered"
# The plain SQLite pass. The markers are testfixture.RaceSQLiteSkippedMarker and
# RaceSQLiteReachedMarker; its test keeps them equal to these lines.
skipped_marker='racesqlite: SQLite engine left to the plain pass'
reached_marker='racesqlite: SQLite engine reached in the plain pass'
# Interpolation, not @tsv, keeps backslashes in names intact; go test escapes
# tabs and newlines in names, so a line is one test.
marked_tests() {
  jq -r --arg marker "$1" \
    'select(.Action == "output" and (.Test // "") != "" and (.Output | contains($marker))) | "\(.Package)\t\(.Test)"' \
    "${@:2}" | sort -u
}
# Every racesqlite text in a stream must be that stream's own marker, also on
# a line that carries the marker too.
unknown_markers() {
  jq -r --arg marker "$1" \
    'select(.Action == "output" and (.Output | split($marker) | join("") | contains("racesqlite:"))) | .Output' \
    "${@:2}"
}
mapfile -t invocations <"$RACE_INVOCATIONS"
skipped=''
if [[ "${#invocations[@]}" -gt 0 ]]; then
  skipped=$(marked_tests "$skipped_marker" "${invocations[@]}") || exit 1
  # A head whose helper prints another skip line would otherwise skip
  # tests this base scheduler never runs plainly.
  if [[ -n "$(unknown_markers "$skipped_marker" "${invocations[@]}")" ]]; then
    echo 'test race: SkipSQLiteUnderRace printed a racesqlite line this scheduler does not know; its markers must not change in one step' >&2
    exit 1
  fi
fi
if [[ -n "$skipped" && "$merge_group" != true ]]; then
  echo 'test race: SQLite tests were skipped outside a merge group' >&2
  exit 1
fi
# Drops the lines of stdin whose test has a proper ancestor listed in $1.
drop_covered() {
  awk -F '\t' 'NR == FNR { listed[$0] = 1; next }
    { path = $2; covered = 0
      while ((cut = match(path, /\/[^\/]*$/)) > 0) { path = substr(path, 1, cut - 1); if (($1 "\t" path) in listed) covered = 1 }
      if (!covered) print }' "$1" -
}
if [[ -n "$skipped" ]]; then
  printf '%s\n' "$skipped" >"$work/skipped-all"
  skipped=$(printf '%s\n' "$skipped" | drop_covered "$work/skipped-all")
  printf '%s\n' "$skipped" >"$work/skipped"
  # One run per package and exact parent path, so a pattern selects only the
  # skipped tests: a test skipped whole runs with all its subtests, a skipped
  # subtest only under its own parent.
  jq -Rnr '
    def quote: gsub("(?<c>[\\\\.+*?()|\\[\\]{}^$])"; "\\\(.c)");
    [inputs | split("\t") | {package: .[0], path: (.[1] | split("/"))}]
    | group_by([.package, .path[:-1]])[]
    | {package: .[0].package, parent: .[0].path[:-1], leaves: ([.[].path[-1]] | unique)}
    | "\(.package)\t" + ((.parent | map("^(" + quote + ")$")) + ["^(" + (.leaves | map(quote) | join("|")) + ")$"] | join("/"))' \
    "$work/skipped" >"$work/plain-runs"
  plain_jsons=()
  index=0
  plain_started=$SECONDS
  while IFS=$'\t' read -r package pattern; do
    index=$((index + 1))
    plain_jsons+=("$work/plain.$index.json")
    HIKYO_RACE_SQLITE=plain go test -json -p 2 -timeout=20m -vet=off -count=1 -run "$pattern" "$package" |
      tee "$work/plain.$index.json" |
      jq --unbuffered -rj 'select(.Action == "output" or .Action == "build-output") | .Output' || status=1
  done <"$work/plain-runs"
  if [[ -n "$(unknown_markers "$reached_marker" "${plain_jsons[@]}")" ]]; then
    echo 'test race: SkipSQLiteUnderRace printed a racesqlite line this scheduler does not know in the plain pass' >&2
    exit 1
  fi
  # Every test the plain pass started must be a skipped test, one of its
  # subtests, or a parent on the way to one.
  overrun=$(jq -r 'select(.Action == "run" and (.Test // "") != "") | "\(.Package)\t\(.Test)"' "${plain_jsons[@]}" |
    awk -F '\t' 'NR == FNR { listed[$0] = 1; path = $2
        while ((cut = match(path, /\/[^\/]*$/)) > 0) { path = substr(path, 1, cut - 1); parent[$1 "\t" path] = 1 }
        next }
      { ok = ($0 in listed) || ($0 in parent); path = $2
        while (!ok && (cut = match(path, /\/[^\/]*$/)) > 0) { path = substr(path, 1, cut - 1); ok = (($1 "\t" path) in listed) }
        if (!ok) print }' "$work/skipped" -) || exit 1
  if [[ -n "$overrun" ]]; then
    printf 'test race: the plain pass ran tests the race pass did not skip:\n%s\n' "$overrun" >&2
    exit 1
  fi
  # A test skipped whole runs its subtests too; those that reach the helper
  # again are covered by their skipped ancestor.
  reached=$(marked_tests "$reached_marker" "${plain_jsons[@]}" | drop_covered "$work/skipped") || exit 1
  if [[ "$reached" != "$skipped" ]]; then
    echo 'test race: the plain pass did not reach exactly the SQLite tests the race pass skipped:' >&2
    diff <(printf '%s\n' "$skipped") <(printf '%s\n' "$reached") | sed -n 's/^</  skipped, not run plainly:/p; s/^>/  run plainly, not skipped:/p' >&2
    exit 1
  fi
  printf 'test race: %s SQLite tests skipped under race and run without it in %ss\n' "$(wc -l <<<"$skipped" | tr -d ' ')" "$((SECONDS - plain_started))"
fi
exit "$status"
