# Go tests

From 372 findings. About 43% reduce to one question: **name a wrong
implementation that still passes this test.**

## Questions

1. **Assertion accepts a wrong or partial result (56; #1610, #1538, #1675, #2332).**
   Add one extra wrong row, then return none. Does the test still pass? A filter
   before the count, a loop that may run zero times, a prefix, `Contains`, or a
   length check all hide this. Require the exact full set. When two records are
   compared to show a refusal reveals nothing, list every column of that table:
   each one the comparison leaves out must be an ID or a timestamp.
2. **Hand-written scanner in a test (55; #1759, #1617, #1905, #843).** Does it parse
   shell, YAML, Go or `go list` output with a regexp, `strings.Fields` or
   `Contains`? Real parsers are already dependencies (`mvdan.cc/sh/v3/syntax`,
   `yaml.v3`, `go/ast`, `go list -json`). When it cannot resolve something, it must
   fail, not skip. Try quotes, an escaped quote, `--flag=value`, `$(...)`, two
   commands on one line, a path with a space, a trailing comment that contains the
   pattern, and one reference repeated hundreds of times on a line.
3. **Negative test passes for another reason (38; #1561, #2209, #1551, #2067).** List
   every return in the production function before the guard under test. Does the
   fixture pass them all? Is the asserted text produced only by that guard? If you
   delete the guard, does the test fail? For a mutation table: the unmutated input
   passes, each mutation changes one thing, and a missing target fails.
4. **Depends on host or siblings (27; #1765, #1579, #1663, #1610).** If a command
   inherits `os.Environ()`, are the variables the script reads removed? Does the
   subtest pass alone with `-run Parent/child`, and with `-count=2`? Does a DSN use
   `query.Encode()`, which turns a space into `+`?
5. **Fixture cannot tell right from wrong (20; #1610, #1530, #1263, #1878).** For a
   delete, purge or scope test, is there a similar row in a sibling environment,
   project or org that must survive? Do the chosen numbers give different answers
   under the obvious wrong formula?
6. **Result not read back (18; #1610, #2331, #2297, #969).** After a mutation, read
   the row, file or remote. After a refusal, compare the full state with a snapshot
   of the object the refused call targeted, not of a sibling left from setup.
7. **Workflow contract test leaves a bypass (17; #1748, #1750, #887).** Would it pass
   after adding `if: false` or `continue-on-error: true`, changing an `env`, `with` or
   `ref` value, or moving the step? Answer for each of these, not for the list. Is the text matched in the active step or anywhere?
8. **Behaviour not covered (17, nearly all Trivial; #1250, #1241, #1551).** Both
   engines (`forEngines`), and does raw SQL in the test run on both? Look up each
   column's type in the PostgreSQL migration: some flags are `BIGINT`, where `TRUE`
   fails. The second row of a multi-row write failing? A session or
   credential created before the change? A new refusal, message or flag branch?
9. **Timing as proof (14; #1459, #2328, #1597, #2051).** What shows the other
   goroutine reached the contested point? If a barrier times out, does the test
   fail? Is a `now` from the top compared much later?
10. **Expectation is wrong (12, most of them Major; #1837, #1561, #1610).** For a
    test over committed production data (`release/trust/`, pins), does it accept the
    next documented change to that data?
11. **Annotation untrue (11; #1610, #1549, #826).** Are the reasons in both engines'
    `.sql` source updated, and `annotated_queries.json` regenerated?
12. **Hang or leak on early failure (16; #1459, #1561, #1426, #1085).** If the worker
    returns early or `t.Fatal` runs first, who unblocks each `<-ch`? Does cleanup of
    a role or database use a fresh bounded context (`t.Context()` is already
    cancelled there), report its error, and delete only what this run created?
13. **Fake accepts anything (9; #1250, #1479, #1646).** Does the stub check each field
    the real server would refuse?
14. **No positive control (9; #1561, #1594, #1426).** Is there a sibling case that
    differs only in the refused property and requires `err == nil`?
15. **Replay or model differs from the real thing (9; #1579, #1750, #2028).** Put the
    model next to the step or function it copies. Is each argument, environment value,
    skip rule and read or write present, and which result changes when one is not?
16. **Wrong `testing.T` (6; #822, #1610, #2063).** Does a helper closure use the
    parent's `t` inside `t.Run`, or a goroutine call something that can `Fatal`?

## Do not raise

- A data race on a variable written before an HTTP request and read in its handler,
  without a race report.
- Windows support in POSIX-only packages.
- A seam added only to observe a read that has no side effects.
- An assertion another test or a shared setter already guarantees.
- Test gaps in code a back-merge carries unchanged.
