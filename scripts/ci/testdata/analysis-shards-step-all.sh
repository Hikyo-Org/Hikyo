#!/usr/bin/env bash
set -euo pipefail
trusted_planner="$RUNNER_TEMP/analysis-shards.go"
if [[ "$EVENT_NAME" =~ ^(workflow_dispatch|schedule|repository_dispatch|push)$ ]]; then
  [[ "$GITHUB_REF" = refs/heads/main || "$GITHUB_REF" = refs/heads/dev || "$EVENT_NAME" = push ]] || { echo 'Full CI requires the trusted main ref.' >&2; exit 1; }
  cp ./scripts/ci/analysis-shards-go/main.go "$trusted_planner"
else
  git show "$BASE_SHA:scripts/ci/analysis-shards-go/main.go" >"$trusted_planner"
fi
planner="$RUNNER_TEMP/analysis-shards"
go build -o "$planner" "$trusted_planner"
race_count=19
shard_count=3
# A base planner without the bulk capability fails closed: set -e stops here, so
# no individual-mode fallback can produce a plan.
capability=$("$planner" --supports-all-v1)
test "$capability" = analysis-shards-all-v1
args=(all --root . --shards "$shard_count")
if [ -n "$RACE_PACKAGES" ]; then
  # Cut 8: the planner picks the shard count for these packages. It stays below the
  # full count, because source-proof knows a full race run by its last shard.
  only=$(jq -er 'if type == "array" and length > 0 then join(",") else error("invalid race package list") end' <<<"$RACE_PACKAGES")
  race_count=$((race_count - 1))
  args+=(--race-packages "$only")
fi
plan=$("$planner" "${args[@]}" --race-shards "$race_count")
if [ -n "$RACE_PACKAGES" ]; then
  race_count=$(jq -e --argjson limit "$race_count" '.race_plan | length | select(. >= 1 and . <= $limit)' <<<"$plan")
fi
# The bulk plan must be a complete, nonempty, correctly indexed matrix.
# No failed or malformed bulk call can fall back to a green plan.
plan=$(printf '%s\n' "$plan" | jq -ces --argjson race "$race_count" --argjson shards "$shard_count" '
  if length != 1 then error("ambiguous shard plan") else .[0] end |
  if type != "object" or keys != ["fuzz_plan","isolation_plan","race_plan","race_shards","shards"] then error("invalid shard plan fields") else . end |
  if (.race_plan | length) != $race or (.fuzz_plan | length) != $shards or (.isolation_plan | length) != $shards or
     .race_shards != [range(0;$race)] or .shards != [range(0;$shards)] or
     ([.race_plan,.fuzz_plan,.isolation_plan] | all(.[]; type == "array" and all(.[]; type == "array" and length > 0 and all(.[]; type == "string" and length > 0)))) != true
  then error("incomplete shard plan") else . end')
for key in race_plan fuzz_plan isolation_plan race_shards shards; do
  printf '%s=%s\n' "$key" "$(printf '%s\n' "$plan" | jq -c --arg key "$key" '.[$key]')"
done >>"$GITHUB_OUTPUT"
