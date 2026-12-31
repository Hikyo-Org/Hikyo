# Local CodeRabbit preflight

## Result

A branch is reviewed locally the way CodeRabbit reviews it, and the pre-push hook
refuses it until that review records at least 9/10 for its changes.

- `.agents/skills/coderabbit-preflight/`: the review profile, one reference per scope.
- `scripts/git/review-score.sh`: records and checks the score, keyed by a hash of the
  diff without its line numbers.
- `scripts/ci/review-lint` (run through `scripts/ci/review-lint.sh`): text rules on
  added lines, and links in any page to a Markdown file the branch changes. Its test
  checks the links in every `.md` file outside `docs/site/src`.
- `internal/lint/parentt.go`: a goroutine in a test is not handed a `*testing.T` that a
  function of the same package can end the test with.
- `internal/cli/usage_flags_internal_test.go`: every CLI flag is in the help of its verb
  family, except three aliases, and every handler that parses flags counts its arguments.
  A family can still omit a flag for one of its subverbs.

## Where the questions come from

All CodeRabbit review comments up to 2026-12-30: 2,421 findings on 403 PRs. The 64 on
PRs #2396 and later were held out; the profile was written from the other 2,357, and
questions were added after each trial below.

| Severity | Findings | | Category | Findings |
| --- | --- | --- | --- | --- |
| Critical | 2 | | Functional correctness | 1,417 |
| Major | 450 | | Stability | 277 |
| Minor | 1,818 | | Maintainability | 262 |
| Trivial | 151 | | Data integrity | 243 |
| | | | Security | 181 |
| | | | Performance, or none given | 41 |

In December 2026, 137 of the 322 reviews that still stand as "changes requested" held
one Minor finding and nothing else. The score is built on that: any open Minor puts a
branch below 9.

## Blind trials

Each round used random PRs that CodeRabbit had sent back, at the commit it reviewed then,
never the merged state. Reviewers got the profile with every PR number removed and did not
know which PR they had. A separate grader compared their reports with CodeRabbit's
findings, counting only the same defect at the same place, and left out findings the author
had shown to be wrong and those a linter in step 1 reports.

| Round | PRs | Caught | Code | Tests | Docs | Major |
| --- | --- | --- | --- | --- | --- | --- |
| 1: questions only, medium effort | 20 | 21/53 (40%) | 11/31 | 4/7 | 6/15 | 4/8 |
| 2: three passes, at most 15 files each, high effort | 20 | 48/65 (74%) | 30/44 | 10/10 | 8/11 | 10/13 |
| 3: a written answer to every question | 20 | 40/63 (63%) | 20/32 | 4/9 | 16/22 | 6/8 |
| 4: more questions | 20 | 56/68 (82%) | 38/49 | 11/11 | 7/8 | 9/13 |

- The step from round 1 to 2 changed the method and the effort at once, so neither can be
  credited alone. Later wording changes made no clear difference: rounds 2 to 4 together
  caught 144 of 196 (73%).
- A second, independent code reviewer, without the questions, raised round 4 from 38 to 41
  of 49 code findings for twice the cost, so the profile does not ask for one.
- In most of round 4's 12 misses the reviewer had looked at the place and dismissed it, so
  fresh agents rechecked only the dismissals, about 1,440 of them. They recovered 1 of the
  12, so the profile has no such step. They did name 70 distinct defects: of 15 drawn at
  random, 8 were worth fixing, 7 were true but not worth it, and none were wrong.
- In a random sample of 12 findings that CodeRabbit had not raised (round 2), 8 were worth
  fixing, 4 were true but not worth it, and none were wrong.
- Rounds 1 to 4 drew almost only from PRs the profile was mined from, so they are not independent of
  it. Five PRs held out of the mining gave 18 of 33 with earlier versions.

## The text rules on past PRs

Run at the commits CodeRabbit reviewed, the rules catch the defects they are taken from
on #822, #825, #826, #830, #969, #1461, #1464, #1606, #1622, #2025 and #2128. On the
last 200 merges into dev before d3e81c4e0 they would have stopped 12, with 19 findings: 16
em dashes, 2 detached contexts (one of them the #2128 defect) and 1 masked pipeline.

## Checks considered and not added

| Check | Why not |
| --- | --- |
| A subtest helper that keeps the parent's `t` | 190 call sites in 32 files, almost all harmless |
| `rowserrcheck` | 23 hits; the ones read pass their rows to a caller. Four `PRAGMA foreign_key_check` loops in `internal/store/migrate` tests do miss `rows.Err()` |
| Unchecked `time.Duration(n) * time.Second` everywhere | 84 sites, most bounded; the rule covers only `internal/server` and `internal/adapter` |
| ShellCheck `check-extra-masked-returns`, `check-set-e-suppressed` | 930 and 498 hits, and the first missed the historical cases |
| `gh` lists without `--paginate` | many deliberate single pages; kept as a review question |
| API revision ratchet | the premise was disputed on #2132; kept as a review question |
| Several `await`s in a Playwright `finally` | 22 existing hits against 3 findings |

About 95% of the findings need someone to compare the change with code it does not show,
so no lint can replace the review.

## Remaining work

- Rerun a blind trial when the profile, or the model that runs it, changes, and keep a
  change only if it catches more. A second reviewer on a different model was not tried.
- The four `PRAGMA foreign_key_check` loops above are not fixed here.
- `review-lint` runs in the pre-push hook only. Adding it to `ci-feedback` would also
  cover contributors without the hook.
