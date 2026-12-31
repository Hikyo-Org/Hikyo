# Go and SQL

From 671 findings. The numbers in brackets are findings, then example PRs.

## Questions

1. **State checked, then acted on (73; #1247, #1459, #1137, #829, #1839).** For
   every write, delete, provider call, `docker rm` or Kubernetes patch: which
   earlier read justified it, and is that read in the same transaction or carried
   as a condition (`resourceVersion`, digest, generation, `AND state=...`)? Is the
   affected-row count checked? If the work spans two transactions or a provider
   call, write down every fact checked in phase 1 and find the re-check of each one in
   phase 2: identity, state, scope, containment, membership. Can a
   late response overwrite a newer session? After a prompt or reauthentication, is
   the check run again before the request is retried?
2. **Partial failure and resume (56; #823, #1247, #821, #824, #826, #2128).** Write
   down the external effects in order. Fail each one, and lose each reply. What
   does the next run read: does it finish, retry, or refuse forever? Does in-memory
   state change before the durable write succeeds? In a sweep, does one bad row
   stop the rest, and does it page past rows that are not due? For each step that
   cannot be undone, which checks run only after it?
3. **Outcomes collapsed or misclassified (45; #1538, #1561, #2349, #830, #1624).**
   For each `errors.Is`, `errors.As`, sentinel or default return, list what the
   callee can return: 401, 404, 413, 422, 429, a non-JSON body, a TLS alert,
   `context.Canceled`, `EACCES`, a joined error. Which lands in the wrong branch?
   `internal/authz` masks refusals as `domain.ErrNotFound`, so "not found" is not
   proof that something is gone.
4. **Printed commands and messages (51; #1865, #1842, #1847, #2332, #1610).** For
   every string containing `hikyo <verb>`, open that verb's handler. Would the
   exact text parse: required flags, `--instance`, `--name`, scope, ID versus name?
   Is each value passed through `shellWord`? Does the message name the real cause
   in every mode that reaches it?
5. **Input accepted at a trust boundary (24; #1675, #825, #1241, #2297, #1610).**
   Trace empty, nil versus empty, duplicate (an empty copy before the real one too),
   trailing data, and a valid item beside an invalid one. Is a struct filled with defaults before strict decoding, hiding
   missing fields? Does refusal fall back to a weaker mode?
6. **Sibling path missed (28; #825, #829, #1522, #2002, #2356).** Grep for the other
   caller, writer, reader, validator and SQL `CHECK`. Usual pairs: flag and wizard,
   sync and activation, startup and reload, create, update, move and import, Save
   and Load, sqlite and postgres, table, JSON and audit event. When a function gains an
   argument or a check becomes narrower, open every caller, background workers included.
7. **Help, comment or description contradicts code (29; #828, #824, #1538, #857).**
   Is each new flag in `usageText`, `testdata/help.txt` and `cli-reference.mdx`?
   Reread the doc comment and both engines' query comments for each changed
   threshold, refusal or side effect.
8. **Two spellings of one identity (15; #825, #2287, #2000, #1905).** For each `==`,
   map key or `DeepEqual` on an origin, port, CIDR, name, PEM or ID, compare the
   parsed form, not the text. Also the reverse: does it fold something the consumer
   keeps? When two inputs can disagree, does every reader pick the same winner?
9. **Producer accepts what a later step refuses (15; #1561, #1459, #1479, #1241).**
   Open the reader of whatever this writes. Same size, uniqueness, character and
   permission rules? Does a preflight run as root check what the service user needs?
10. **Query cost (21; #1610, #829, #1893, #1551).** For each repository or resolver
    call in a loop, or in a helper called from one, multiply by the documented caps.
    For a helper called per item, what does it recompute or revalidate that is the same
    for every item, CPU included? Does a project path read org-wide rows? For each new or
    changed query, name the index it uses and each `WHERE` or `ORDER BY` column that index
    lacks or that is wrapped: how many rows does the largest holder make it read and
    discard? Would `FOR NO KEY UPDATE` do?
11. **Lifecycle state missing (19; #826, #844, #1673, #1430, #1368).** For each
    `state=` predicate or `CHECK`, list every state plus `restore_hold`,
    `containment_state`, `privacy_state` and tombstones. What happens to rows in the
    omitted ones? After a revoke, who still needs the row?
12. **Scope dropped from a key or filter (17; #1241, #829, #1561, #1610).** Write out
    the full identity (profile, platform, engine, org, project, environment, key
    selector, destination scope) for each map key, `UNIQUE`, equality or merge.
    Which part is missing?
13. **Upgrade and old data (16; #1610, #1594, #1673, #844).** Run a row that was
    invalid, empty or at the cap under the old rules through each migration. Can it
    still be listed, revoked and replaced? Does `recovery_compat.go` avoid the new
    column at older schema versions, with the right migration number?
14. **Missing bound (28; #822, #2128, #1663, #1878, #2316).** Does each limit stop
    the work, and count what costs, fallbacks included? Is an integer range-checked
    before `time.Duration(n) * time.Second` or `int32(n)`? Does work after
    `context.WithoutCancel` have its own deadline?
15. **Clock read too early (12; #1368, #1670, #1426, #2197).** What does each timestamp
    mark: created, started or finished? Is there a lock,
    transaction retry or network call between `now` and its use for expiry,
    `CreatedAt` or reauthentication? Take it inside the attempt closure.
16. **Authorization and disclosure (40; #1610, #838, #829, #1906, #1245).** For an
    existing but forbidden ID and a missing one: same error, same reads, same audit
    record? In a multi-item request, are all refusals evaluated before a ceremony is
    consumed? Is redaction applied before truncation? Does child stderr or a parser
    error reach logs or JSON? Is an origin rechecked after a redirect? Does every
    stored string that is printed pass the display-safe helper? Write checks allow
    direction controls.
17. **Declared instead of effective configuration (18; #1247, #1671, #2271, #1561).**
    Resolve the value as the consumer does: flag over env, default for an absent
    key, cleaned path, deepest mount, `${...}` expansion.
18. **Absent evidence reported as success (10; #1459, #826, #952).** For each `ok`,
    `verified` or `Revoked`, feed the zero value, a field an older server omits, and
    a read error. Each must give "unconfirmed" or a refusal.
19. **User input ignored (9; #1427, #2306, #830).** Does the verb call
    `checkNoPositionals` or read `flags.positionals`? On update, does an omitted
    flag keep the stored value? Is a shared flag refused where it has no effect?
20. **Analyzer or contract gate bypass (36; #1871, #1125, #1368, #1464).** For a
    matcher over SQL or Go, try a quoted identifier, `$tag$`, `--` inside quotes, an
    alias, parentheses, a method value, another package clause (`_test`) and a build tag.
    Is an exemption as narrow as its comment says? Does it report when it cannot decide, and
    at its depth or size limit?
21. **Audit record wrong (5; #827, #1530, #1610).** Is the payload read before the
    delete, are counts from a reused helper kept, and is each event emitted once?
22. **One bad record blocks everything, its repair included (9; #1459, #2300, #1479).**
    If a check or read now runs on load, or before a write that replaces the row, can a
    row an older version accepted still be listed, replaced and deleted?
23. **Resolved at the wrong time (10; #1905, #1549).** Does the verb resolve only the
    names it sends, before it checks membership, and never put a name where an ID goes?

## Do not raise

- A race between two PostgreSQL write transactions: they run SERIALIZABLE with
  retry (`internal/store/tx/tx.go`). Show a separate transaction, provider call or
  file that serialization does not cover.
- Lock time or `NOT VALID` on migrations, and restore-hold races: the service is
  stopped during both.
- An attack that needs authority which already wins (root-owned files, an
  operator-supplied feed directory, a forged Pod in the same namespace).
- A refusal that is stricter than needed but fails closed.
- Budgets on input already bounded elsewhere. A node-local limit is a finding only
  where `HIKYO_HA=true` promises more: read `high-availability.mdx` first.
- State the only writer cannot produce. Read the writer first.
- Code marked with a `shortcut:` comment, or wiring that the code or docs of this
  branch say an open, named issue delivers. A commit message is not enough.
- Code a back-merge carries unchanged: it is fixed on `main` first.
- A missing `api.Revision` bump, unless a published build already reports that
  revision without the route.
