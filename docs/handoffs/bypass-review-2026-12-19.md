# Review of the 2026-12-19 CI-bypass merges

On 2026-12-19 the `main` and `dev` rulesets had a temporary admin bypass, and
these PRs merged without CI on their final head. This handoff records the
independent review of every one of them, what was fixed, what is deferred and
what needs the owner.

- Main (`5a43a0d98..557851ac1`): #2010, #2003, #1984, #1973, #1991, #2009,
  #2002, #2008, #1990, #2012.
- Dev (`19a16a2c9..235cbcf9f`): #2011, #1995, #1994, #1993, #1988, #1981,
  #2007, #1921, #2013.
- Adjacent, merged normally: #2015, #2017, #2000, #2019, #1996.

Reviews ran as fresh Claude Opus 5.5 agents against AGENTS.md and each PR's
issue. Implementation ran on Claude Opus 5.5 (the coordinating agent) and Claude
Sonnet 5.5 implementers. Every fix PR then had its own fresh review, and each finding
was fixed or rejected with evidence.

## Root causes found

1. **Isolation shards out of headroom.** #2009's `isolation-weights` read
   each top-level test's reported elapsed. Go reports a parent's elapsed
   without its parallel subtests, which run after its body returns.
   `TestAdapterAttemptDeadlineRetainsDurableCustodyAndRunsNextTenant` (two real
   two-minute attempts) weighed 2.25 s but held its shard for 122 s. In both
   timed-out shards (merge group 50483369844, dev 50505955970) exactly 120 s
   of wall time is unattributed, all of it in that test. With correct weights
   the suite models about 4260 s, which is 710 s per shard at 6 shards, over
   the 660 s budget. The owner chose 7 shards.
2. **Dev red since #1994.** #1994 declared the enrolment-gate 403 on every
   reachable operation, contradicting `TestTenantRoutesDeclareForbiddenOnlyForMFA`.
   That test failed with 151 violations on every `ci-dev` run from #1994's merge
   on (isolation shard 1).
3. **Dev web e2e red since #1996.** The notice mirror added status and alert
   roles. Fixed by #2034, a separate fix for #1802.
4. **Pre-push refused dev-bound branches.** The cause was local:
   `core.hooksPath` pointed at an old checkout's hook, which only knew
   `origin/main`. `scripts/git/install-hooks.sh` was re-run, so the
   relative `.githooks` path now applies to every worktree. The repository hook
   also refused manual back-merges and did nothing on macOS (#1981 group kill
   without `setsid`); both are fixed in #2022.
5. Premises corrected: #1981's commit and #1943's 14 commits are SSH-signed
   and GitHub reports them verified. They show `U` locally only because the keys
   are not in the local allowed-signers file.

## Fix PRs

| PR | Base | Fixes | State at handoff |
|---|---|---|---|
| #2022 | dev | Signature range excludes both canonical tips (back-merges, shallow clones); Storybook suite group on macOS and dash; KILL escalation; bounded fixture (#1981, #2017) | merged |
| #2036 | dev | Descendant list kept for KILL, each pid checked by start time before KILL; reparented-grandchild fixture; misplaced `Docs-Impact` lines named by the docs-impact check (case-insensitive) | merged (e7d4a45) |
| #2026 | dev | Contract test counts the enrolment-gate 403; one shared `authz.EnrolmentGateAnswers403` predicate (#1994) | merged |
| #2023 | main | Isolation weights count paused subtests at every depth; fuzz shards filled at 7+ without moving pinned packages; budget test reads `shard_count` (#2009) | merged |
| #2031 | main | Seven isolation and fuzz shards, regenerated weights, legacy planner path removed, plan coverage check, slash-named subtest parents, paused siblings scheduled over four slots | merged (88f3108) |
| #2029 | main | `timeout-minutes` on test_core and release-snapshot, capped at 60 by a policy test; publishing snapshot stays GitHub-hosted (#1973) | merged (087b4eb) |
| #2025 | dev | Watchdog covers `ci-dev-race` (#1973); back-merge stuck clock carried across rebuilds, CRLF and leading-zero safe, recovered after an interrupted rebuild, failed history reads stop the run, a deep history starts the clock (#2010); ceremony doc headings (#2008) | merged (ce69066) |
| #2027 | dev | `/readyz` before `admin create` with a bounded wait; listener comment; `values declare` withholds scanner-flagged values; operator rollback note; issue #2024 (#2019, #1995, #1993, #2000); readiness uses a one-minute deadline, rollback reads `received_at` from the delivery-target list | merged (078adcd) |
| #2028 | dev, moving to main | Auto-retry follow-ups (#1991): triggers on `ci-advisory`; reserve guard; toggle intent from the webhook; App key behind `ci-retry-app`; gates skip bot rerun callbacks; a successful bot rerun dispatches the targeted admission pass | open, see "Needs Marc" |
| #2030 | dev | Replay build before port choice, kept for the life of the Playwright process and removed on exit; signals during the build stop the run; 127.0.0.1 servers; story port block (#2007, #1921) | merged (9d6ea87) |
| #2035 | dev | Matrix key column width and fit floor in one state (#1996) | merged |

Also: #1994's description was corrected, because its +9300 lines are
regenerated clients.

Every fix PR also went through CodeRabbit and Revix. Their findings were
checked against the head, fixed (nits included) or answered with evidence.

## Evidence after the fixes

- Seven shards: #2031's merge group (run 50590282093) passed with isolation
  shard jobs of 702 to 816 s against the 1,200 s job limit. That group still
  planned with #2023's weights; later groups use the regenerated table.
- Dev: `ci-dev` green at e9387e37e (run 50558396494). The `ci-dev-race` failure
  at d5bdc979f (shard 10 timeout) is attributed to an evicted race seed cache, not
  to this scope: the log shows the cache missing and no Go failure line. That is an
  inference. Another session changed the cache handling in #2041.

## Clean on review

#2003, #2012 (net change matches #1943), #1990, #2013 (identical to a fresh
three-way merge), #2011 (conflict resolution complete), #1984, #2015, #2002,
#1988.

## Owner decisions taken

- Isolation shard count: **7** (+1 isolation job, about 13 runner-minutes,
  and +1 fuzz job of 0 to 3 minutes per full run).
- Auto-retry spend (#2028, not merged): gates skip bot-triggered rerun callbacks,
  and auto-retry dispatches the targeted gate run. The hourly ceiling would rise to
  about 1,512/h on dev and 1,511/h on main. On main, auto-retry dispatches the
  queue worker's admission pass directly (3 requests, priced at 4), which keeps
  main within 1,511/h; the 3 is read from `ci-queue-worker.yml`, not measured live.

## Needs Marc

1. **Decide #2028.** Its head on GitHub is the dev-based 9c35d01fb, which cannot
   merge: dev admission refuses a PR whose `ci-dev-gate.yml` differs from main's.
   The main-based final round is six code commits and one wording commit
   (fe6c400ab), published for inspection on the branch
   `dunky13/auto-retry-followups-main`. It has no PR of its own; to continue, move
   #2028's branch to it and change #2028's base to `main`.
   Its independent review was not clean, and it was the last approved round.
   Options: one more small round (recommended), merge with the Medium as a
   known limit, or park it. The findings:
   - Medium: when the `admit` job fails, or defers below the API reserve, nothing
     retries it and the PR's required check stays red. `ci-queue-retry.yml` does
     not follow `ci-auto-retry`. Two fixes are needed. On a deferral, dispatch from
     the event payload with one request, which the hourly figure already counts. For
     a job that fails outright, let `ci-queue-retry.yml` follow `ci-auto-retry` and
     rerun its failed `admit` job. Those reruns are not in the hourly figure, so
     price them before merging. Neither fix is written or tested. Until then,
     rerun the failed `admit` job by hand.
   - Low: `admit` writes the PR comment outside the per-PR concurrency group, so
     it can overwrite a toggle or a requeue count. Fix: use the group of `rerun`.
   - Low: a head with open PRs to both dev and main gets only one admission.
   - Nits: `ci.md` contradicts itself on deferred admission; the `admit` `if` does
     not check `triggering_actor`; the cost comments in `control.go` are low (the
     worst case is about 59 requests against `jobCost` 53); a comment list over
     the page bound aborts the dispatch; the handoff step for the environment
     should cover one that GitHub already created without protection.
2. If #2028 merges: create the `ci-retry-app` environment, limited to `main` and
   `dev`, with its secret, before requeue can work. The commands are in the #2028
   body. Delete any repository-level `CI_RETRY_APP_PRIVATE_KEY` and rotate the key.
3. Re-measure the `test_core` and `release-snapshot` timeouts after the first
   Blacksmith runs (#2029). All measurements so far are GitHub-hosted.

## Deferred, with reasons

- US-OPS-05 AC1 re-probe: #2024. It needs a live PostgreSQL boot probe.
- #2035's `Docs-Impact` line sits outside the trailer block in a merged commit,
  which cannot be amended. It changes no watched file, and #2036 now names
  such commits when the check fails.
- If #2028 merges, the first real auto-retry rerun should confirm that `triggering_actor` is
  `github-actions[bot]` for a `GITHUB_TOKEN` rerun. This comes from GitHub's
  docs; no rerun has happened yet.
- Isolation runner variance: a slow hosted runner took 1.39x the modelled
  time. At 7 shards that is about 846 s against roughly 885 s, which leaves
  little margin. Regenerate the weights from new green logs if shards approach the
  deadline again (`isolation-weights`, steps above `isolationWeightsSource`).
