# CI, shell, workflows, chart, installer and release

From 473 findings.

## Questions

1. **Failure read as "nothing there" (40; #1622, #2025, #1561, #1410, #1170).** For
   each `$(...)`, what does the next line do with an empty value if the command
   failed? Can a failed read, `mktemp` or write produce the exit code that means a
   verdict? Does `$(f || f)` join both outputs?
2. **Budgets and accounting (37; #1601, #2039, #2260, #1579, #1755).** When a path
   guarded by a reserve constant gains a `gh api` call, recount reads, pages and
   writes on the longest path. Do the constant, its comment and its test change?
   Is the balance read before the calls that spend it? For each cache, artifact or
   stored row, what is its size times the number of live copies against the quota?
3. **Structured text matched with grep, sed or a regexp (32; #2131, #1704, #1462).**
   Try a quoted key, a trailing comment, the text inside a `run:` block, and the
   same key in the next step. For a branch or title pattern, name a string that
   contains the phrase but must not match. Try every form the format allows: grouped,
   multi-line, an escaped key in JSON, the closing delimiter inside the value, a match
   outside the section meant. Use a real parser if any of them fool it.
4. **Gate accepts missing evidence (32; #853, #1747, #1706, #2224).** For each field
   in a pass decision: absent, `null`, empty array, repeated ID? Does the gate count
   items, or compare the exact expected set from an independent source? For each lookup
   or group on a display name, can two different things carry that name?
5. **Stale read before an action (29; #1973, #1968, #1918, #2273).** Before each POST,
   PATCH, cancel, rerun or merge, is the head SHA re-read or passed as an expected
   value? Do two reads of a moving ref use one captured SHA? Which checks run only
   after a publish, merge or tag, and could refuse before it? When does the provider
   refresh the field you compare? A PR's `base.sha` can lag the base branch.
6. **Rerun or interruption (29; #1966, #1410, #1663, #1991).** Run it twice, and once
   after a kill at each external write. When it skips because a run is already active,
   had that run read the value that just changed? Which file, container, artifact or marker
   already exists, with which mode? Is a limit recorded before the side effect it
   limits?
7. **Comment or message claims too much (28; #1618, #1554, #2073, #1093).** For every
   "always", "never", "refuses" or "within N runs", find the branch where it is
   false, and read what the code tests: a flag is not proof of the state it names.
8. **One failure stops the rest (27; #1889, #1918, #958, #2025).** In a loop under
   `set -e`, is item 2 tried when item 1 fails, and does the script still exit
   nonzero? What does a `failure()` or `always()` step need that may not exist?
9. **Identity not bound (26, most Majors; #1144, #814, #1663, #1018).** Is a check
   run, issue or PR selected by name or branch also filtered by app ID, author ID,
   head repository or PR number? If a trust setting is unreadable, does it stop or
   continue in the weaker mode? When a guard verifies one object and then reads others
   that must belong to it, which line compares the link? For each record a check trusts,
   can the party being checked rewrite it?
10. **Process and deadline (22; #2016, #1983, #1575).** Who is running between
    starting a child and installing its trap? Is the deadline one absolute time
    applied to each probe and sleep? Is there room before `timeout-minutes`?
11. **Fixture cannot fail (22; #1113, #1462, #1509).** Undo the production change: which
    assertion goes red? Does the stub reject arguments the real tool rejects?
12. **Sibling not updated (21; #1943, #1966, #1344, #1945).** Search `scripts/ci` for
    the sibling workflow's file name: gates, auto-retry, watchdog, contract tests.
    For a changed step, artifact path or chart value, open its consumer.
13. **Paths and bytes (20; #1606, #1587, #1658, #1959, #1497).** Renames, non-ASCII and
    quoted paths, CRLF, no final newline, symlinks, hidden files. Is each path argument
    made absolute before a `cd`, or before a tool runs elsewhere?
14. **Pagination and filter order (16; #1973, #2041, #1575, #2173).** Can the item sit
    outside page 1 or `--limit`? Does filtering by status before picking the newest
    hide a newer failure? For each newest, first or max, what decides a tie? For each
    age or cooldown, does the timestamp mark creation, start or finish, and what does a
    rerun do to it?
15. **Concurrent reporters (14; #1999, #1144, #1587).** Can a late or re-run older job
    act after a newer one?
16. **Which commit supplies this (13; #887, #1606, #1943, #2022).** Base, head or
    merge? Does the new flag, argument or file exist there on this PR's first run, and
    in a PR whose head is older than this change?
17. **Undeclared environment (13; #1604, #1579, #1401).** For every `HIKYO_*`, `GH_*`
    or `GITHUB_*` read, does the fixture set or unset it? Is each tool installed in
    the job that calls it, at a pinned version, rather than whatever the image has?
18. **Incomplete cache key, `paths:` or selection (12; #2040, #1750, #1268).** List what
    the job reads. Is each in the key or trigger, deletions included? When a script
    selects checks from changed paths, which unchanged unit depends on the changed or
    deleted one?

## Do not raise

- A small race window that fails closed or heals on the next run. Raise a race when
  the result is a wrong pass, lost data or a permanent stall, when ordinary traffic
  triggers it, when it turns a scheduled or required run red, or when the text claims it
  cannot happen.
- Problems that need a deliberate manual action, such as re-running an old report.
- Code a back-merge carries unchanged.
- The recorded residuals: candidate-controlled queue YAML, `required_signatures`,
  the hook not testing an isolated snapshot, `shortcut:` comments.
- `head_sha` on `pull_request` runs "being the merge commit": the API returns the PR
  head. `gh issue list` returns bots as `app/<login>`.
