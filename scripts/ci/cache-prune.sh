#!/usr/bin/env bash
# The one selector of the Actions cache's dead entries. ci-cache-prune.yml carries this text verbatim as its
# step (a test pins the two equal): that workflow checks nothing out, so it cannot run this file. The seed
# writers' headroom jobs and ci-main-headroom.yml run it from their trusted checkout, before a save.
#   without HEADROOM_PREFIXES: delete what is superseded, idle, or a pull request's copy (same key and cache version)
#   of an entry main holds, feedback seeds excepted (the hourly prune).
#   with it: also free room for the save that follows, unless every key of HEADROOM_SKIP_KEY (space separated)
#   exists on main (the save will be a hit). A key may hold one `*` for a part the caller cannot compute (the pnpm
#   store's Node ABI, which needs Node): it then matches any entry with that start and that end. The incoming size
#   is the summed size of the newest main entry of each lane whose key starts with one of the space-separated
#   prefixes. A lane with no main entry takes the size of its newest dev entry, then of its newest pull-request entry;
#   a lane with no entry at all takes the bytes after its prefix's `=` (`go-race-v2-Linux-X64-=800000000`), and without
#   one is a ::warning:: naming it (its save is unreserved). `unsized-saves=<bytes>` is no lane: those bytes are always reserved, whatever keys the cache lists. A prefix names the lane without the runner image or the ABI (the lane drops the image, Go versions
#   and 16-hex parts, so an image bump must not make the lane look absent). Deletion goes on until the total plus
#   the incoming save fits in 10 GB less a 0.25 GB margin, in this order: older feedback seeds, pull-request
#   entries, entries idle for three days, then the least recently used entries that are not seeds. Never the
#   newest main or dev entry of a seed lane (race, lint driver, pinned tools, feedback, CodeQL's dependencies: without
#   main's entry every CodeQL pull-request run saves its own 0.9 GB copy) and never an unfamilied feedback seed. At most 100 deletes a run: only those are credited toward the room (headroom gets what the dead
#   entries leave under the cap), and a deficit they cannot cover is a ::warning:: with its bytes, never a failure.
set -euo pipefail
now=$(date -u +%s)
prefixes=${HEADROOM_PREFIXES:-}
skip=${HEADROOM_SKIP_KEY:-}
gh api --paginate "repos/${GH_REPO}/actions/caches?per_page=100" |
  jq -s -r --argjson now "$now" --arg prefixes "$prefixes" --arg skip "$skip" --argjson budget 9750000000 '
    def stem: sub("-[0-9a-f]{64}(-.*)?$"; "") | sub("-[0-9a-f]{40}(-[0-9]+-[0-9]+)?$"; "");
    def lane: stem | gsub("-ubuntu[0-9]+"; "") | gsub("-[0-9]+(\\.[0-9]+)+"; "") | gsub("-[0-9a-f]{16}(?=-)"; "");
    def regenerable: test("^(go-mod-v2|go-test-v2|go-race-v2|go-lint(driver)?-v2|go-generated-v2|go-k8s-e2e-v2|go-fuzz-v2|go-feedback-v1|pinned-tool-v1|pnpm-store-v2|codeql-overlay-base-database|codeql-dependencies|codeql-trap)-");
    def matches($k): ($k | split("*")) as $p | if ($p | length) == 1 then . == $k else (startswith($p[0]) and endswith($p[-1]) and (length >= (($p[0] | length) + ($p[-1] | length)))) end;
    def epoch: sub("\\.[0-9]+Z$"; "Z") | fromdateiso8601;
    def feedbackfam: test("^go-feedback-v2-.*-(main|dev)-(application|cli|tooling)-");
    def untouchable: test("^go-feedback-v2-") and (feedbackfam | not);
    def seed: test("^(go-race-v2|go-lint(driver)-v2|pinned-tool-v1|codeql-dependencies)-") or feedbackfam;
    def sized: .ref | IN("refs/heads/main", "refs/heads/dev") or test("^refs/pull/[0-9]+/");
    def oldest: sort_by([(.last_accessed_at | epoch), .id]);
    def dedupe: reduce .[] as $e ([]; if any(.[]; .id == $e.id) then . else . + [$e] end);
    def take($need): reduce .[] as $e ({sum: 0, out: []}; if .sum >= $need then . else {sum: (.sum + $e.size_in_bytes), out: (.out + [$e])} end) | .out;
    ([.[].actions_caches[]] | unique_by(.id)) as $all
    | ([$all[] | select((.ref == "refs/heads/main" or .ref == "refs/heads/dev") and (.key | regenerable))]
        | group_by([.ref, (.key | lane)])
        | map(sort_by([.created_at, .id]) | reverse | .[1:][])) as $superseded
    | [$all[] | select(.ref == "refs/heads/main" and (.version // "") != "" and (.key | feedbackfam | not) and (.id | IN($superseded[].id) | not)) | [.key, .version]] as $onMain
    | [$all[] | select((.ref | test("^refs/pull/[0-9]+/(merge|head)$")) and (((.last_accessed_at | epoch) < ($now - 86400)) or ([.key, .version] | IN($onMain[]))))] as $idle
    | ($superseded + $idle | .[:100]) as $regular
    | [$prefixes | split(" ")[] | select(. != "") | (capture("^(?<p>[^=]+)(=(?<d>[0-9]+))?$") // error("bad headroom prefix: " + .))] as $lanes
    | [$lanes[].p | select(. != "unsized-saves")] as $wanted
    | ([$all[] | select(sized and (.key as $k | any($wanted[]; . as $p | $k | startswith($p))))]
        | group_by(.key | lane)
        | map(sort_by([.created_at, .id]) | reverse | sort_by(if .ref == "refs/heads/main" then 0 elif .ref == "refs/heads/dev" then 1 else 2 end) | .[0].size_in_bytes)
        | add // 0) as $planned
    | [$lanes[] | select(.p == "unsized-saves" or (.p as $p | any($all[]; sized and (.key | startswith($p))) | not))] as $missing
    | ($planned + ([$missing[].d // empty | tonumber] | add // 0)) as $planned
    | [$missing[] | select(.d == null) | .p] as $absent
    | [$skip | split(" ")[] | select(. != "") | if (split("*") | length) > 2 then error("skip key with more than one star: " + .) else . end] as $keys
    | ($regular | map(.id)) as $gone
    | (($keys | length) > 0 and all($keys[]; . as $k | any($all[]; (.id | IN($gone[]) | not) and .ref == "refs/heads/main" and (.key | matches($k))))) as $hit
    | (if $hit then 0 else $planned end) as $incoming
    | (if $incoming == 0 then {over: 0, list: []} else
        ((($all | map(.size_in_bytes) | add // 0) - ($regular | map(.size_in_bytes) | add // 0)) + $incoming - $budget) as $over
        | if $over <= 0 then {over: 0, list: []} else
            [$all[] | select((.id | IN($gone[]) | not) and (.key | untouchable | not))] as $left
            | ([$left[] | select((.ref == "refs/heads/main" or .ref == "refs/heads/dev") and (.key | seed))]
                | group_by([.ref, (.key | lane)]) | map(sort_by([.created_at, .id]) | last.id)) as $newest
            | [$left[] | select(.id | IN($newest[]) | not)] as $open
            | ([$open[] | select((.ref == "refs/heads/main" or .ref == "refs/heads/dev") and (.key | feedbackfam))] | oldest) as $olderFeedback
            | ([$open[] | select(.ref | test("^refs/pull/[0-9]+/(merge|head)$"))] | oldest) as $pullRequests
            | ([$open[] | select((.last_accessed_at | epoch) < ($now - 259200))] | oldest) as $idleDays
            | ([$open[] | select(.key | seed | not)] | oldest) as $leastRecent
            | {over: $over, list: ($olderFeedback + $pullRequests + $idleDays + $leastRecent | dedupe | take($over) | .[:(100 - ($regular | length))])}
          end
      end) as $headroom
    | ($headroom.over - ($headroom.list | map(.size_in_bytes) | add // 0)) as $short
    | ([(if $short > 0 then $short else 0 end), (if $hit then [] else $absent end | join(" "))] | @tsv), (($regular + $headroom.list)[] | [.id, .ref, .key] | @tsv)' >"${RUNNER_TEMP}/victims.tsv"
# Line one is the bytes the deletes that fit under the cap cannot free (advisory, the save may still fit), a tab,
# and the lanes with no entry on any ref (their save is unreserved: nothing sizes it).
short=$(head -n 1 "${RUNNER_TEMP}/victims.tsv" | cut -f 1)
absent=$(head -n 1 "${RUNNER_TEMP}/victims.tsv" | cut -f 2-)
for lane in $absent; do
  printf '::warning::cache headroom: lane %s has no entry on any ref, so its save is unreserved\n' "$lane" >&2
done
[ "$short" -eq 0 ] || printf '::warning::cache headroom is short by %s bytes: the deletes that may run cannot free enough room\n' "$short" >&2
tail -n +2 "${RUNNER_TEMP}/victims.tsv" | while IFS="$(printf '\t')" read -r id ref key; do
  if ! gh api -X DELETE "repos/${GH_REPO}/actions/caches/${id}" 2>"${RUNNER_TEMP}/delete.err"; then
    grep -q 'HTTP 404' "${RUNNER_TEMP}/delete.err" || { cat "${RUNNER_TEMP}/delete.err" >&2; exit 1; }
  fi
  printf 'deleted %s (%s)\n' "$key" "$ref"
done
