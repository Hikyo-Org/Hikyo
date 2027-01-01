# Handoff: quiet benchmark comment

## Problem

The benchmark controller keeps one comment per pull request. It edited that
comment on every push, and again when an automatic run was skipped for its
budget, its workflow files or a lack of relevant changes. Each edit is new comment
activity, which wakes coding agents that watch the pull request, although no
benchmark ran.

## Behaviour now

- `prepare` leaves a comment alone when it holds no claim, tick or refusal, even
  when it shows an older head. It still resets a claim, result, refusal or tick
  left on an older head, and an unreadable comment.
- An automatic claim accepts such a comment and writes the live head into it.
- An automatic run skipped for its budget, its workflow files or a lack of
  relevant changes prints the reason and adds it to the job summary. Other
  ineligible runs, such as those for drafts, forks and already requested heads,
  still end without a message.
- An automatic run that fails before its claim does not write that failure into
  the comment. The failed job is the report.
- When the rerun request of a claim fails, the controller tries to release the
  claim. An automatic claim used to stay, which blocked a retry. The controller
  checks in this order.
  1. The head is no longer the claimed one: it runs `prepare`, which follows the
     first rule above and does nothing on a closed pull request.
  2. **Run benchmark** is ticked, the comment no longer holds this claim, or the
     comment cannot be read: it leaves the comment alone.
  3. Otherwise it writes a refusal over the claim.

  This is best effort, because GitHub has no compare-and-swap on comments. A push,
  a tick or a failed API call during these steps can lose a tick or leave the
  claim or an outdated refusal in place. The next push to the open pull request
  resets a claim or refusal left that way. Until then such a claim still reads as
  queued. While the pull request is open at the claimed head, rerunning the
  workflow run by hand passes `verify` once, for the claimed attempt, without a
  new budget check.
- A **Run benchmark** tick on a comment that shows an older head never starts a
  run. The `comment` job also handles edits of a ticked comment, so it resets the
  comment to the live head without waiting for the walltime lease. This clears
  both boxes, so a maintainer then makes the selection again for the head they
  can see. The `request` job for the first tick fails, because its head is out of
  date.

The binding of spending to the exact head, run and attempt is unchanged.

## Activation

The controller runs its tooling from `main`, so the change takes effect after the
next promotion from `dev`. Existing comments keep their old text until the
controller next writes to them.

## Checks

`go test ./scripts/ci/benchmark` covers the rules above. The workflow's job
conditions are compared as text; the tests do not run GitHub Actions.
