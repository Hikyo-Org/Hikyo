#!/usr/bin/env bash
set -euo pipefail
# A race shard exports its scheduler state; drop it so this fixture's runs
# never write into the outer shard's timing artifact.
while IFS= read -r name; do unset "$name"; done < <(compgen -e | grep -E '^(RACE_|RUNNER_|GITHUB_)' || true)
unset TMPDIR
root=$(git rev-parse --show-toplevel)
runner="$root/scripts/ci/test-race-packages.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir "$work/bin"
cat >"$work/bin/go" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
if [[ "$1" == list ]]; then
  case "$2" in
    ./internal/service) printf 'example/internal/service\n' ;;
    ./internal/app) printf 'example/internal/app\n' ;;
    ./internal/isolation) printf 'example/internal/isolation\n' ;;
    ./internal/store) printf 'example/internal/store\n' ;;
    ./internal/store/migrate) printf 'example/internal/store/migrate\n' ;;
    ./internal/store/upgrade) printf 'example/internal/store/upgrade\n' ;;
    ./internal/upgradegate) printf 'example/internal/upgradegate\n' ;;
    ./internal/upgradecustody) printf 'example/internal/upgradecustody\n' ;;
    ./scripts/ci) printf 'example/scripts/ci\n' ;;
    ./api) printf 'example/api\n' ;;
    ./...) cat "$RACE_TEST_INVENTORY" ;;
    *) exit 90 ;;
  esac
elif [[ "$1 $2 $3" == "test -json -p" ]]; then
  # The plain SQLite pass: no detector, the plain mode, one anchored pattern.
  shift
  for flag in -json -p 2 -timeout=20m -vet=off -count=1 -run; do
    [[ "${1:-}" == "$flag" ]] || exit 81
    shift
  done
  [[ "$#" == 2 && "$HIKYO_RACE_SQLITE" == plain ]] || exit 82
  printf '%s\t%s\n' "$2" "$1" >>"$RACE_TEST_PLAIN"
  # A test skipped whole reaches racesqlite again in its own subtests.
  case "$1" in
    '^(TestStoreSQLite)$') reached=(TestStoreSQLite TestStoreSQLite/sub) ;;
    '^(TestBoth)$/^(sqlite)$') reached=(TestBoth/sqlite) ;;
    '^(TestDeep)$/^(a)$/^(b)$') reached=(TestDeep/a/b) ;;
    '^(TestEscape)$/^(with\.dot)$') reached=(TestEscape/with.dot) ;;
    '^(TestQuote)$/^(x\\y"z)$') reached=('TestQuote/x\y"z') ;;
    *) printf 'race fixture: unexpected plain pattern %s\n' "$1" >&2; exit 83 ;;
  esac
  [[ "$RACE_TEST_PLAIN_MODE" != drop || "$1" != '^(TestStoreSQLite)$' ]] || reached=(TestStoreSQLite/sub)
  [[ "$RACE_TEST_PLAIN_MODE" != extra ]] || reached+=(TestOtherSQLite)
  if [[ "$RACE_TEST_PLAIN_MODE" == drift ]]; then
    jq -cn --arg package "$2" '{Action: "output", Package: $package, Test: "TestStoreSQLite", Output: "    x_test.go:1: racesqlite: renamed reached line\n"}'
  fi
  for name in ${reached[@]+"${reached[@]}"}; do
    # go test starts each parent on the way, then the test itself.
    prefix=''
    IFS=/ read -ra parts <<<"$name"
    for part in "${parts[@]}"; do
      prefix=${prefix:+$prefix/}$part
      jq -cn --arg package "$2" --arg name "$prefix" '{Action: "run", Package: $package, Test: $name}'
    done
    jq -cn --arg package "$2" --arg name "$name" \
      '{Action: "output", Package: $package, Test: $name, Output: "    x_test.go:1: racesqlite: SQLite engine reached in the plain pass\n"}'
  done
  if [[ "$RACE_TEST_PLAIN_MODE" == overrun && "$1" == '^(TestBoth)$/^(sqlite)$' ]]; then
    jq -cn --arg package "$2" '{Action: "run", Package: $package, Test: "TestBoth/postgres"}'
  fi
  [[ "$RACE_TEST_PLAIN_MODE" != fail ]] || exit 84
elif [[ "$1" == test ]]; then
  shift
  for flag in -json -race -p 2 -timeout=20m -vet=off -count=1; do
    if [[ "${1:-}" != "$flag" ]]; then
      echo 'race fixture: detector, parallelism, timeout, vet or count flags changed' >&2
      exit 91
    fi
    shift
  done
  [[ "$#" -gt 0 ]] || exit 92
  # The assigned set must be on disk before the first invocation starts.
  [[ -s "$RUNNER_TEMP/hikyo-race-timings/assigned.json" ]] || exit 97
  printf '%s\n' "$*" >>"$RACE_TEST_EXECUTED"
  printf 'call\n' >>"$RACE_TEST_CALLS"
  package=${!#}
  suite=${package##*/}
  case "$package" in
    */internal/app | */internal/service)
      if [[ "$suite" == app ]]; then
        expected_filter=$RACE_TEST_APP_FILTER
        expected_call=$RACE_TEST_APP_CALL
      else
        expected_filter=$RACE_TEST_SERVICE_FILTER
        expected_call=$RACE_TEST_SERVICE_CALL
      fi
      if [[ "$#" != 3 || "$1" != -run || "$2" != "$expected_filter" || $(wc -l <"$RACE_TEST_CALLS") -ne "$expected_call" ]]; then
        echo 'race fixture: filtered suite shares a batch, runs out of order, or lost its filter' >&2
        exit 93
      fi
      ;;
    */internal/store)
      if [[ "$#" != 3 || "$1" != -run || "$2" != "$RACE_TEST_STORE_FILTER" ]]; then
        echo 'race fixture: pooled split suite shares a batch or lost its filter' >&2
        exit 93
      fi
      ;;
    *)
      if [[ "$#" != 1 ]]; then
        echo 'race fixture: peer package shares a batch or carries a filter' >&2
        exit 93
      fi
      ;;
  esac
  printf '{"Action":"build-output","ImportPath":"%s","Output":"fixture compiler diagnostic\\n"}\n' "$package"
  printf '{"Action":"output","Package":"%s","Output":"fixture output\\n"}\n' "$package"
  printf '{"Action":"pass","Package":"%s","Test":"TestFixture","Elapsed":1.25}\n' "$package"
  printf '%s\n' "${HIKYO_RACE_SQLITE-unset}" >>"$RACE_TEST_SQLITE"
  # The store split suite holds the SQLite-engine tests racesqlite skips.
  if [[ "$suite" == store && ( "${HIKYO_RACE_SQLITE-}" == skip || -n "$RACE_TEST_FORCE_SKIP" ) ]]; then
    marker='racesqlite: SQLite engine left to the plain pass'
    [[ "$RACE_TEST_FORCE_SKIP" != drift ]] || marker='racesqlite: renamed skip line'
    # The same test can print the known marker and an unknown one.
    if [[ "$RACE_TEST_FORCE_SKIP" == drift-sameline ]]; then
      jq -cn --arg package "$package" '{Action: "output", Package: $package, Test: "TestStoreSQLite", Output: "    x_test.go:1: racesqlite: SQLite engine left to the plain pass racesqlite: renamed\n"}'
    fi
    if [[ "$RACE_TEST_FORCE_SKIP" == drift-mixed ]]; then
      jq -cn --arg package "$package" '{Action: "output", Package: $package, Test: "TestStoreSQLite", Output: "    x_test.go:1: racesqlite: renamed skip line\n"}'
    fi
    # TestStoreSQLite/late sits under a test skipped whole and adds nothing.
    for name in TestStoreSQLite TestStoreSQLite/late TestBoth/sqlite TestEscape/with.dot 'TestQuote/x\y"z' TestDeep/a/b; do
      jq -cn --arg package "$package" --arg name "$name" --arg marker "$marker" \
        '{Action: "output", Package: $package, Test: $name, Output: ("    x_test.go:1: " + $marker + "\n")}, {Action: "skip", Package: $package, Test: $name, Elapsed: 0}'
    done
  fi
  [[ "$RACE_TEST_FAIL" != "$suite" ]] || exit 94
else
  exit 96
fi
EOF
chmod +x "$work/bin/go"
export PATH="$work/bin:$PATH"
export RUNNER_TEMP="$work"
export RACE_TEST_INVENTORY="$work/inventory"
export RACE_TEST_EXECUTED="$work/executed"
export RACE_TEST_CALLS="$work/calls"
export RACE_TEST_SQLITE="$work/sqlite"
export RACE_TEST_PLAIN="$work/plain"
export RACE_TEST_PLAIN_MODE=''
export RACE_TEST_FORCE_SKIP=''
export RACE_TEST_FAIL=''
export RACE_TEST_APP_CALL=2
export RACE_TEST_SERVICE_CALL=3
export RACE_TEST_APP_FILTER='^(TestBoot|TestRestore_Drill|FuzzApp|Example)$'
export RACE_TEST_SERVICE_FILTER='^(TestService|FuzzService|Example_service)$'
export RACE_TEST_STORE_FILTER='^(TestStore|FuzzStore)$'
app_line=$(printf 'example/internal/app\t%s' "$RACE_TEST_APP_FILTER")
service_line=$(printf 'example/internal/service\t%s' "$RACE_TEST_SERVICE_FILTER")
store_line=$(printf 'example/internal/store\t%s' "$RACE_TEST_STORE_FILTER")
inventory() {
  printf '%s\n' example/internal/service example/internal/app example/internal/isolation example/internal/store \
    example/internal/store/migrate example/internal/store/upgrade example/internal/upgradegate example/internal/upgradecustody example/scripts/ci example/api example/cmd/hikyo example/cmd/tool >"$RACE_TEST_INVENTORY"
}
inventory
for scope in mixed app-only service-only filtered-only peers-only; do
  : >"$work/expected-sequential"
  case "$scope" in
    mixed)
      printf '%s\n' "$app_line" "$store_line" "$service_line" example/cmd/hikyo example/cmd/tool >"$work/shard"
      printf '%s\n' "-run $RACE_TEST_STORE_FILTER example/internal/store" example/cmd/hikyo example/cmd/tool >"$work/expected-pool"
      printf '%s\n' "-run $RACE_TEST_APP_FILTER example/internal/app" "-run $RACE_TEST_SERVICE_FILTER example/internal/service" >"$work/expected-sequential"
      export RACE_TEST_APP_CALL=4 RACE_TEST_SERVICE_CALL=5
      ;;
    app-only)
      printf '%s\n' "$app_line" >"$work/shard"
      : >"$work/expected-pool"
      printf '%s\n' "-run $RACE_TEST_APP_FILTER example/internal/app" >"$work/expected-sequential"
      export RACE_TEST_APP_CALL=1
      ;;
    service-only)
      printf '%s\n' "$service_line" >"$work/shard"
      : >"$work/expected-pool"
      printf '%s\n' "-run $RACE_TEST_SERVICE_FILTER example/internal/service" >"$work/expected-sequential"
      export RACE_TEST_SERVICE_CALL=1
      ;;
    filtered-only)
      printf '%s\n' "$service_line" "$app_line" >"$work/shard"
      : >"$work/expected-pool"
      printf '%s\n' "-run $RACE_TEST_SERVICE_FILTER example/internal/service" "-run $RACE_TEST_APP_FILTER example/internal/app" >"$work/expected-sequential"
      export RACE_TEST_APP_CALL=2 RACE_TEST_SERVICE_CALL=1
      ;;
    peers-only)
      printf '%s\n' example/cmd/hikyo "$store_line" >"$work/shard"
      printf '%s\n' "-run $RACE_TEST_STORE_FILTER example/internal/store" example/cmd/hikyo >"$work/expected-pool"
      ;;
  esac
  sort "$work/expected-pool" -o "$work/expected-pool"
  pool_calls=$(wc -l <"$work/expected-pool")
  for failure in '' hikyo store app service; do
    : >"$RACE_TEST_EXECUTED"
    : >"$RACE_TEST_CALLS"
    export RACE_TEST_FAIL="$failure"
    rm -rf "$RUNNER_TEMP/hikyo-race-timings"
    result=0
    "$runner" "$work/shard" >"$work/log" 2>&1 || result=$?
    expected_failure=false
    if [[ -n "$failure" ]] && grep -q "/$failure\$" "$work/expected-pool" "$work/expected-sequential"; then
      expected_failure=true
    fi
    if { [[ "$expected_failure" == true && "$result" == 0 ]]; } ||
      { [[ "$expected_failure" == false && "$result" != 0 ]]; }; then
      cat "$work/log" >&2
      echo "race fixture: incorrect failure propagation for $scope/$failure" >&2
      exit 1
    fi
    # Timings preserve target elapsed and process wall time on green and red.
    timing_dir="$RUNNER_TEMP/hikyo-race-timings"
    [[ $(find "$timing_dir" -name '*.wall.json' | wc -l) -eq $(wc -l <"$RACE_TEST_CALLS") ]] || exit 1
    jq -se 'all(.[]; .Test == "TestFixture" and .Elapsed == 1.25)' \
      < <(jq -c 'select(.Test)' "$timing_dir"/invocation.*.json) >/dev/null
    jq -se 'all(.[]; (.WallSeconds | type) == "number" and (.ExitCode | type) == "number")' \
      "$timing_dir"/*.wall.json >/dev/null
    # assigned.json lists exactly the shard's lines, and each has a wall record.
    jq -Rsc 'split("\n") | map(select(length > 0) | split("\t") | {Package: .[0], Filter: (.[1] // "")})' "$work/shard" |
      cmp - "$timing_dir/assigned.json"
    jq -e --slurpfile walls <(jq -c '{Package, Filter}' "$timing_dir"/*.wall.json) \
      'all(.[]; . as $entry | $walls | index($entry) != null)' "$timing_dir/assigned.json" >/dev/null
    grep -q 'fixture output' "$work/log"
    grep -q 'fixture compiler diagnostic' "$work/log"
    # Pool entries run concurrently in any order; app and service follow.
    awk -v calls="$pool_calls" 'NR <= calls' "$RACE_TEST_EXECUTED" | sort | cmp "$work/expected-pool" -
    awk -v calls="$pool_calls" 'NR > calls' "$RACE_TEST_EXECUTED" | cmp "$work/expected-sequential" -
  done
done
# Only a merge group leaves SQLite-engine tests to a plain pass; that pass runs
# one anchored pattern per subtest depth and must reach exactly the skipped set.
printf '%s\n' example/cmd/hikyo "$store_line" >"$work/shard"
for event in merge_group workflow_dispatch schedule push pull_request ''; do
  : >"$RACE_TEST_EXECUTED"
  : >"$RACE_TEST_CALLS"
  : >"$RACE_TEST_SQLITE"
  : >"$RACE_TEST_PLAIN"
  rm -rf "$RUNNER_TEMP/hikyo-race-timings"
  if ! RACE_TEST_FAIL='' GITHUB_EVENT_NAME="$event" "$runner" "$work/shard" >"$work/log" 2>&1; then
    cat "$work/log" >&2
    echo "race fixture: event '$event' failed" >&2
    exit 1
  fi
  expected='unset'
  [[ "$event" != merge_group ]] || expected='skip'
  if [[ $(wc -l <"$RACE_TEST_SQLITE") -ne 2 ]] || grep -Fvxq -- "$expected" "$RACE_TEST_SQLITE"; then
    echo "race fixture: event '$event' raced with the wrong SQLite mode" >&2
    exit 1
  fi
  if [[ "$event" == merge_group ]]; then
    printf 'example/internal/store\t%s\n' '^(TestStoreSQLite)$' '^(TestBoth)$/^(sqlite)$' '^(TestDeep)$/^(a)$/^(b)$' '^(TestEscape)$/^(with\.dot)$' '^(TestQuote)$/^(x\\y"z)$' | cmp - "$RACE_TEST_PLAIN"
    grep -Eq '^test race: 5 SQLite tests skipped under race and run without it in [0-9]+s$' "$work/log"
  else
    [[ ! -s "$RACE_TEST_PLAIN" ]] || exit 1
  fi
done
for invalid in plain-drops plain-adds plain-fails plain-overruns skip-outside-queue marker-drift marker-drift-mixed marker-drift-sameline plain-marker-drift; do
  : >"$RACE_TEST_PLAIN"
  event=merge_group mode='' force=''
  case "$invalid" in
    plain-drops) mode=drop reason='skipped, not run plainly: example/internal/store	TestStoreSQLite' ;;
    plain-adds) mode=extra reason='ran tests the race pass did not skip:' ;;
    plain-fails) mode=fail reason='' ;;
    plain-overruns) mode=overrun reason='ran tests the race pass did not skip:' ;;
    skip-outside-queue) event=push force=1 reason='SQLite tests were skipped outside a merge group' ;;
    marker-drift) force=drift reason='printed a racesqlite line this scheduler does not know' ;;
    marker-drift-mixed) force=drift-mixed reason='printed a racesqlite line this scheduler does not know; its markers' ;;
    marker-drift-sameline) force=drift-sameline reason='printed a racesqlite line this scheduler does not know; its markers' ;;
    plain-marker-drift) mode=drift reason='does not know in the plain pass' ;;
  esac
  rm -rf "$RUNNER_TEMP/hikyo-race-timings"
  if RACE_TEST_PLAIN_MODE=$mode RACE_TEST_FORCE_SKIP=$force RACE_TEST_FAIL='' GITHUB_EVENT_NAME=$event "$runner" "$work/shard" >"$work/log" 2>&1; then
    echo "race fixture: accepted $invalid" >&2
    exit 1
  fi
  [[ -z "$reason" ]] || grep -Fq -- "$reason" "$work/log" || { cat "$work/log" >&2; echo "race fixture: $invalid refused for another reason" >&2; exit 1; }
done
for invalid in empty duplicate isolation unknown option whitespace blank missing-file no-arg extra-arg inventory-duplicate inventory-missing-app inventory-missing-isolation inventory-missing-store app-unfiltered app-unanchored app-injection service-unfiltered service-unanchored store-unfiltered store-unanchored duplicate-service inventory-missing-service peer-filter trailing-tab; do
  inventory
  printf '%s\n' "$app_line" "$service_line" >"$work/shard"
  args=("$work/shard")
  case "$invalid" in
    empty) : >"$work/shard" ;;
    duplicate) printf '%s\n' "$app_line" >>"$work/shard" ;;
    app-unfiltered) printf '%s\n' example/internal/app example/internal/service >"$work/shard" ;;
    app-unanchored) printf 'example/internal/app\tTestBoot|TestOther\nexample/internal/service\n' >"$work/shard" ;;
    app-injection) printf 'example/internal/app\t^(TestBoot)$ -count=0\nexample/internal/service\n' >"$work/shard" ;;
    service-unfiltered) printf '%s\n' example/internal/service >"$work/shard" ;;
    service-unanchored) printf 'example/internal/service\tTestService\n' >"$work/shard" ;;
    store-unfiltered) printf '%s\n' example/internal/store >>"$work/shard" ;;
    store-unanchored) printf 'example/internal/store\tTestStore\n' >>"$work/shard" ;;
    duplicate-service) printf '%s\n' "$service_line" "$(printf 'example/internal/service\t^(TestOther)$')" >"$work/shard" ;;
    inventory-missing-service) sed -i.bak '/internal\/service$/d' "$RACE_TEST_INVENTORY" ;;
    inventory-missing-store) sed -i.bak '/internal\/store$/d' "$RACE_TEST_INVENTORY" ;;
    trailing-tab) printf '%s\t\n' "$app_line" >"$work/shard" ;;
    peer-filter) printf 'example/cmd/hikyo\t^(TestOnly)$\n' >"$work/shard" ;;
    isolation) printf '%s\n' example/internal/isolation >>"$work/shard" ;;
    unknown) printf '%s\n' example/not-in-plan >>"$work/shard" ;;
    option) printf '%s\n' -run=Nothing >>"$work/shard" ;;
    whitespace) printf '%s\n' 'example/internal/service example/cmd/hikyo' >>"$work/shard" ;;
    blank) printf '\n' >>"$work/shard" ;;
    missing-file) args=("$work/missing") ;;
    no-arg) args=() ;;
    extra-arg) args+=("extra") ;;
    inventory-duplicate) printf '%s\n' example/internal/app >>"$RACE_TEST_INVENTORY" ;;
    inventory-missing-isolation) sed -i.bak '/internal\/isolation$/d' "$RACE_TEST_INVENTORY" ;;
    inventory-missing-app) sed -i.bak '/internal\/app$/d' "$RACE_TEST_INVENTORY" ;;
  esac
  : >"$RACE_TEST_EXECUTED"
  if "$runner" "${args[@]}" >"$work/log" 2>&1; then
    echo "race fixture: invalid $invalid inventory accepted" >&2
    exit 1
  fi
  [[ ! -s "$RACE_TEST_EXECUTED" ]] || exit 1
done
echo 'race fixture: exact shard coverage, merge-group-only SQLite skip with an exact plain pass, one-per-entry pool, sequential app/service ordering, unchanged flags, failure propagation and inventory refusals passed'
