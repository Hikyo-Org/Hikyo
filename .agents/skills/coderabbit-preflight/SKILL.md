---
name: coderabbit-preflight
description: Review the current branch the way CodeRabbit reviews this repository, fix what it would raise, and record a score of at least 9/10 before pushing. Use before pushing any branch that has or will get a pull request, when the pre-push hook asks for a review score, or when asked to predict or reduce CodeRabbit findings.
---

# CodeRabbit preflight

CodeRabbit reviews every PR here with the assertive profile and is rate limited.
It requests changes for almost **any** finding. From August to December 2026 none
of the 28 reviews that held only Trivial findings approved the PR (18 still stand
as changes requested, 10 were dismissed later), and in December the most common
blocking review was a single Minor. So the goal is not "no serious bugs" but
"nothing left to say".

The questions in `references/` come from 2,357 findings on 394 PRs, plus a few added
after blind trials. About
95% of those findings are semantic: someone compared the diff with code, docs
or a state the diff did not show. Reading only the diff finds few of them.

## 1. Let the tools go first

Commit, then run the checks a reviewer should never have to repeat:

```sh
scripts/ci/review-lint.sh hikyo-upstream/dev HEAD
scripts/ci/golangci-lint-new.sh hikyo-upstream/dev
FAST_FEEDBACK_BASE=hikyo-upstream/dev scripts/ci/fast-feedback.sh
```

Fetch `dev` and `main` first, so `refs/remotes/hikyo-upstream/*` is current. For a
`hotfix/` branch, use `hikyo-upstream/main` as the base in every command here.

## 2. Review with fresh context

The author of a change is a poor reviewer of it, so give the review to an agent
that has not seen the work. Give it this file, the base and head, the issue or
decision record, and nothing about what you believe is correct.

Use one reviewer per row of the table below that the diff touches, always a separate
one for tests, and at most about 15 changed files or 800 changed lines each: split a
larger scope by directory.

Load only the references the diff needs:

| Changed paths | Read |
| --- | --- |
| `*.go`, `*.sql` outside tests | [go.md](references/go.md) |
| `*_test.go`, `testdata/` | [go-tests.md](references/go-tests.md) |
| `scripts/`, `web/scripts/`, `docs/site/scripts/`, `.github/`, `.githooks/`, `install/`, `chart/`, `deploy/`, `release/`, and any check that parses text | [ci.md](references/ci.md) |
| `web/`, `clients/` | [web.md](references/web.md) |
| `docs/`, `*.md`, `*.mdx`, `api/openapi.yaml` | [docs.md](references/docs.md) |

Work in three passes. Most defects that earlier reviews missed were in lines the
reviewer had read, or had found and then argued away, so write the answers down.

**Pass 1: every hunk, before opening a reference.** Go through the diff in order and
note, for each added or changed line that does something:

- a sentence (comment, help, message, UI copy, docs): the line of code that makes it
  true, and the input for which it is false;
- a condition or filter: a value on each side, the empty value, what the other readers
  of the same value do, and which branch wins when two of them hold at once;
- a call: each way it can fail or return early, and what this code does then;
- a number, limit or list: where it comes from, what decides a tie, what happens at
  the limit, and which member is missing;
- a write, delete, publish or merge: what proves it is still right, what runs only
  after it and could have refused before it, and what is left if the next line fails;
- a file or path: its mode, whether it already exists, and the directory it is
  relative to;
- a new test: a wrong implementation that still passes it.

Read the whole function, its unchanged lines included, and its callers. For each changed
rule, field, argument or message, grep for its siblings: the other engine, the other
caller, the JSON output, the docs. Keep going after the first defect in a hunk: a change
that broke one caller has often broken a second.

**Pass 2: the questions.** Write one line for every question in your references: the
places in this diff it applies to and, for each, the `file:line` that answers it, or
"does not apply" and why. Put this list in your report. Most defects that reviewers
still missed had a question that covered them and no written answer. When you find one
instance, search for the rest.

**Pass 3: your own rejections.** Go back over everything you set aside. A rejection
stands only on a line of code at this head that makes the wrong result impossible.
These are not reasons: another document or an ADR says so, the old version did the
same, nothing does this today, the window is small, it would need measuring, a later
change will handle it, or the behaviour seems reasonable. If a guard, a lock or another
check is the reason, name what it compares and when it runs: a guard that leaves out one
field, or a CI lane for another platform, does not cover the case. If the code and a
document disagree, report it whichever side is wrong. If you cannot settle it, report it
and say what is unproven; an open question under "Not covered" is a finding left out.

## 3. Report

A finding needs a file and line, a concrete input or state, and the wrong result it
leads to. Trace the call path before claiming a bypass, race or leak: most findings
the authors rejected failed there. Each reference ends with the kinds of finding this
repository has already declined; they are the only other ground for leaving one out.

| Severity | Meaning |
| --- | --- |
| Critical | Data loss, secret disclosure or an authorization bypass on a normal path |
| Major | Wrong result, stuck state or weaker security in a realistic case; a documented procedure that fails |
| Minor | Wrong in an edge case; a false or incomplete statement; a message that misleads; a missing sibling change |
| Trivial | A test that proves less than it says; a simplification; an untested branch |

## 4. Fix, then score

Fix every confirmed finding, Trivial included, and every other instance of the
same class. After fixing, re-review the new diff and what it touches, not the
whole branch. Do not skip this: 152 of the 311 PRs that were sent back were sent
back more than once. Stop after three rounds and reconsider the approach (AGENTS.md).

Score what is still open, from 10:

- Critical or Major: minus 4 each
- Minor: minus 2 each
- Trivial: minus 1 each

So 9/10 allows one open Trivial and nothing else. Do not lower a severity to
reach 9. A finding you rejected with evidence is not open; list it in the report.

Record the result for the exact diff you reviewed:

```sh
scripts/git/review-score.sh record hikyo-upstream/dev HEAD 0 0 0
```

The last three numbers are the open Critical and Major, Minor, and Trivial
counts. The pre-push hook refuses a branch without a recorded score of at least
9. The score belongs to the diff, so rewording a commit keeps it, and so does a
rebase that leaves the lines around the change alone. Any other edit needs a new one.
For a stacked branch, review and record against `dev`: the hook compares with `dev` or
`main`, whichever is nearer.
`HIKYO_PREPUSH_REVIEW=skip` is for WIP pushes and contributors without an agent.

A back-merge or a release-ceremony push carries changes already reviewed on their
own branch. Review only its conflict resolutions, and push it with the skip.

## Report format

This replaces the Important, Nit and Pre-existing tags of AGENTS.md for this review.
A defect the branch did not introduce goes under "Not fixed here", with its issue.

```text
Score: 9/10 (0 major, 0 minor, 1 trivial open) for <base>..<head>
Findings: <severity> <file>:<line> <title>: <input or state> leads to <wrong result>. Fixed in <commit> | open
Answers: <question number>: <places and the line that settles each>
Rejected: <title>: <the line that disproves it>
Not fixed here: <title>: <issue>
Not covered: <files or questions nobody checked>
```

## What the score does not promise

Expect one careful review to catch about three quarters of what CodeRabbit would raise. In blind
trials on random PRs, at the commit where CodeRabbit asked for changes, it caught 74%, 63%
and 82% over the last three rounds of 20. A 9 means this review found nothing left, not that
CodeRabbit will find nothing. It also reports real defects CodeRabbit does not, so its list
is longer. Trial details: [handoff](../../../docs/handoff/coderabbit-preflight.md).

## Keeping the profile honest

When CodeRabbit raises something on a PR that had passed, find out why. If a
question here would have led to it, the review was skimmed. If not, and the same
class has come up in another PR, add the question. If a deterministic check could
catch it, add that to `scripts/ci/review-lint` or `internal/lint` instead, and
remove the question.
