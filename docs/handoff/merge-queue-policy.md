# Mandatory merge queue policy handoff

This follow-up adopts the protected queue configuration already activated after
bootstrap PR #891. It changes canonical policy, local policy/configuration
fixtures and contributor/operator documentation. It also corrects the queue
publisher's exact recognition of GitHub's observed normalized skipped metadata
job name. Queue publication now also uses bounded per-head writers and complete
read-only maintenance discovery. Application code, the job registry and the
frozen full-suite coverage remain unchanged.

## Contract

- `ci-queue-required` admission binds the exact current PR head to useful hosted
  feedback and current source authority. Admission authorizes enqueueing only.
- The mandatory merge queue requires full current-base group proof across all
  16 domains before merging. Rebuilt or reordered groups need fresh proof.
- Queue parameters are `ALLGREEN`, build concurrency one, merge limits one,
  zero minimum wait, `MERGE`, and a 60-minute check-response timeout. Strict
  branch-up-to-date checking is false only with that mandatory queue/context.
- Signatures, DCO, stale-review dismissal, resolved threads and zero owning
  bypass actors remain required. Fork vouch/run approval remain independent.
- The `ci-required-next` and `ci:full` rollback route has since been retired, and
  lives in Git history. Queue admission never wrote that context.

## Local configuration

Run `scripts/release/configure-repository.sh --main-only Hikyo-Org/Hikyo` only
with operator authorization and administrator access. It reads the unique
existing main ruleset, validates its queue contract, preserves every
unrelated live rule/PR parameter, atomically replaces only the queue/status-check
rules, and verifies writable readback, treating absent/null unspecified integration
bindings equivalently while retaining every explicit integer binding. Discovery
validates each 100-result page and refuses before any PUT if still incomplete
after 20 pages. It refuses missing or redacted
actor policy, duplicate/absent owning rulesets, malformed JSON, weakened policy,
API errors and readback drift. It never changes tag/release settings, CodeQL,
Actions permissions or git refs. Broad initial configuration retains those
existing responsibilities and can still create the initial main ruleset.

The canonical legacy JSON and its restore path have been removed. Recover them
from Git history if strict legacy protection is ever needed again.

## Local validation

The initial complete CI tooling Go package passed (25.338 seconds). The expanded
policy/configuration regression check passes (4.875 seconds), including 32 actual
queue-policy mutations, five malformed legacy-policy cases and 20 mocked
main-only API scenarios. Vet and ShellCheck pass. The existing CodeQL setup and
nightly/release preservation fixtures pass. Pinned documentation diagnostics
report zero errors, warnings or hints; the site builds successfully and the
actual OSS policy fixture passes its positive controls and refusals.

These checks validate the local follow-up, not hosted populated-group acceptance.
No application-wide suite was repeated locally, and no policy mutation or CI
run was dispatched by this follow-up preparation.

## Review follow-up

Five new source-bound checks fail on original head `3423e328c`: a valid positive,
zero or null integration binding, GitHub's nullable readback representation,
and a later-page main owner. They pass after preserving the binding and fully
validating bounded discovery. Cross-page duplicates, malformed/incomplete pages
and changed concrete bindings remain refused. The API fixture now asserts the
ordered list-page(s), owning GET, atomic PUT and final GET sequence.

Main publication also encountered GitHub's normalized spelling of a single
completed/skipped metadata-only matrix job. Architecture reproduced that exact
job name from run 38233557251, then added only its exact canonical spelling to
the existing ignore list. The regression still refuses unknown names, different
events, unfinished/failed/successful jobs and duplicate metadata jobs; useful
feedback and full group proof remain necessary. Its race test passes (6.087s).

## Evidence and remaining hosted acceptance

Bootstrap main is `21773f333b4c37cac61b650baf2bf2c154263e9a`.
The actual minimal trusted-main workflow-token active-empty-queue probe
[38230781293](https://github.com/Hikyo-Org/Hikyo/actions/runs/38230781293)
passed. Protected owning/effective policy and empty queue were captured before
and after. Success follows the forced active-policy `repairGroups -> liveQueue`
path; an inactive workflow success or administrator API request is not the
same capability proof. Redacted bypass actors are explicitly unobservable to
the workflow token; the administrator separately verified zero live actors.

This legitimate policy/docs PR is the first populated hosted acceptance.
Actual event/ref, group/member mapping, all 16 domains, trusted required proof,
landed tree and post-merge protection still require verification. Empty-queue
capability and local fixtures do not prove those outcomes.

No tests or fast checks are removed. Required benchmark compilation/smoke remains
in the complete graph; optional paid performance measurement has a separate
budget and does not become a required paid job. Local hooks are not substitutes
for remote exact-group proof. Build concurrency one does not reserve hosted
runner capacity or guarantee five-minute feedback, and cold caches or group
rebuilds can still cost time.

## Entry points

- [CI operator guide](../development/ci.md)
- [Contributor guide](../../CONTRIBUTING.md)
- [Canonical queue policy](../../release/repository/main-ci-gate.json)
- Legacy reference policy: `release/repository/main-ci-gate-legacy.json`, since removed
- [Historical bootstrap handoff](trusted-merge-queue.md)
- [GitHub merge queue semantics](https://docs.github.com/en/repositories/configuring-branches-and-merges-in-your-repository/configuring-pull-request-merges/managing-a-merge-queue)

## First full group: documentation dependency repair

The first actual queued group `334453f5cc3bfc407116b43794c5cf1bb090323c`
ran in [38239116880](https://github.com/Hikyo-Org/Hikyo/actions/runs/38239116880).
Its docs job failed because the new shared policy validator required `jq`,
which is absent from the pinned Playwright container. The PR was dequeued and
the superseded group cancelled; this is a real dependency failure, not full
suite success. Protections stayed active and no tests were removed.

Both full CI and Pages already call `scripts/ci/verify-docs.sh`. That explicit
bootstrap now provisions missing `jq` through Ubuntu APT only in the recognized
root GitHub Actions Ubuntu 24.04 container, before Corepack and verification.
Local, unprivileged or unsupported setups must install `jq` first and otherwise
fail with the prerequisite. The policy validator remains pure: no package
installation, network access or system changes occur during policy checking.

Twelve permanent source-bound bootstrap cases pass (4.401s). They exercise
preinstalled local tools, recognized provisioning, independent CI/GitHub flags,
root/container/distro boundaries, APT update/install failure, missing install
result, and the pure validator's no-install behavior. Independent mutations
reject removal of the root/container guards and swallowed update failure.

The complete `verify-docs.sh` invocation then passed in a clean container with
exact Playwright digest
`sha256:dcc5531e97840b9b5e794f2814476b21571c5124a3fca2267d73041f56e7580e`,
official checksum-verified Node 26.7.0 and the actual public docs configuration.
APT provided `jq` 1.7.1-3ubuntu0.24.04.2. Diagnostics reported zero errors,
warnings or hints; build, docs/PWA browser checks, PostHog/CSP, OSS mutations,
live-page and fallback-notification fixtures passed. This local container proof
does not replace new-head useful feedback or a fresh full queued-group run.

## Linear-history compatibility refusal

Review finding 4247465002 exposed an incompatible preservation fixture: the
operator path retained `required_linear_history` while adopting the fixed
`MERGE` queue method. Linear history disallows merge commits; see
[GitHub's rule contract](https://docs.github.com/en/repositories/configuring-branches-and-merges-in-your-repository/managing-rulesets/available-rules-for-rulesets).

Three new source-bound regressions reproduce acceptance on original head
`69e8ffd92`: direct queue validation and actual operator reconciliation from
legacy and queue policies containing the rule. Queue-mode validation now
refuses the combination before any PUT. A valid legacy policy with linear
history remains accepted as a source; its attempted conversion refuses without
removing protections or changing the configured merge method. The compatible
preservation-positive fixture instead retains a branch commit-message rule
blocking `[skip ci]`, plus its stricter two-review requirement. Existing
preservation, app-binding, pagination and malformed-policy refusals remain.

This policy-only repair leaves the docs bootstrap and exact-container proof
unchanged. Fresh useful feedback and full queued-group proof remain required.

## Per-commit deadlines and head ownership

The previous queue publisher allowed ten minutes after a four-minute feedback
job, and its repository-wide concurrency could hold a new commit behind a
maintenance sweep. The new targeted publisher job has a one-minute total limit.
Its first step authenticates the current run attempt and exact named job's
server `started_at` before checkout, setup and compilation. Controller work ends
45 seconds after that anchor; an independent reserve ends at the same absolute
60-second deadline for fresh identity checks and a blocking terminal write.
Neither setup nor a later callback starts a new clock inside the same invocation.
Git, policy and GitHub subprocess cancellation kills their process group and
bounds pipe waits, including a child that retained stdout after its parent died.

PR events and useful-feedback callbacks route directly to a writer using the
event's head SHA as a lock hint. Full-group callbacks use their group SHA. Every
writer, including maintenance workers, shares the same repository-ID/head-SHA
concurrency key with cancellation disabled. The event hint grants no authority:
current API evidence must authenticate the head, source attempt, policy and role.
Every check mutation verifies the held head, binding head and selected owned check.
Fresh initial and final snapshots refuse an ambiguous PR/group role on one SHA.
Head movement never authorizes a write to the replacement head. Pure stale work
may end benignly; an error joined with a transport failure remains a failure.

Read-only main/schedule/manual discovery has no check-write permission. It fully
validates up to 2,000 open PRs and 2,000 queue entries before dispatching any work.
It coalesces the union into at most 4,000 distinct heads and batches at most 64
records per fixed default-branch worker invocation. Each POST has a five-second
bound and a typed authenticated receipt. All batches are attempted once despite
an earlier failed or ambiguous receipt, with explicit failed head inventories
and a failing aggregate. An authenticated schedule-time rotation varies the
starting batch; manual target priority retains the remaining group work. These
bounds prevent silent truncation; persistent platform errors still prevent
completion and are reported, without a mutation retry or a fairness guarantee.

Workers can write checks but cannot dispatch workflows. Their fresh head/role
checks use the same common mutation guard as direct writers. An owned incomplete
blocking barrier is reused; identical reassessment does not add a second generic
barrier. Completed proof is never treated as current authority without validation.
Maintenance and full-group jobs retain their separate ten-minute budgets. No
selected feedback command, full-suite test, domain, baseline or registry entry
is removed. Bot review duration is separate from the CI-only eligibility metric.

Exception (2026-11-26, #1587): the `supply-chain fixtures` job in `ci-feedback`
is outside the four-minute bound. It runs only when a PR touches one of the
fixtures' exact inputs, with its own 20-minute timeout, and dev admission
requires it (see `docs/development/ci.md`). The lanes keep the four-minute limit.
Over the 60 days to 2026-11-26 the exact inputs select about 45% of dev merges
(171 of 382) and 58% of main merges (130 of 226); the owner accepted these rates
on 2026-11-26. They were measured on the 217-entry input list of that day, in a
window of their own. Re-run on 2026-12-09 in the single window that
`docs/development/ci.md` defines (first-parent commits from 2026-10-10 through
2026-12-09, dev 435 and main 257): the 253-entry list that #1744 leaves selects
42% of first-parent dev commits (184 of 435) and 53% of first-parent main commits (137 of 257). #1608
narrowed the fixtures to read fewer files: five inputs no fixture reads
(`api/openapi.yaml`, `api/parity.yaml`, `CONTRIBUTING.md` and two package
manifests) left the list, which then had 248 entries and selected 34% (150 of
435) and 48% (124 of 257). Deriving the data files that the selected Go tests
read then replaced 15 named workflows with the `.github/workflows/` directory
entry, because a selected test globs all 52, and added `web/playwright.config.ts`:
the 235-entry list selected 36% of first-parent dev commits (157 of 435) and 53% of first-parent main commits
(137 of 257). The re-review then found reads the derivation missed and the list now
holds `web/e2e/flows/`, `scripts/ci/testdata/` and `scripts/ci/pr-gate/testdata/`
(directory reads, an embed and testdata), plus `clients/ts/package.json` and
`scripts/mcp-conformance/package.json` again (`install-corepack.sh` is run by
`k8s-e2e.sh`): the 240-entry list selects 44% of first-parent dev commits (192 of 435) and 59% of
first-parent main commits (152 of 257). Making each directory a derived script names an input as a whole
(`chart/hikyo/`, `release/trust/`, `install/gitops/`, the api freeze fixture directory,
replacing ten file entries) gave a 234-entry list at 44.8% of first-parent dev commits (195 of 435) and
59.9% of first-parent main commits (154 of 257). Deciding by one fail-closed rule whether the job runs a script it
only names (`k8s-e2e.sh` and `install-corepack.sh` are text-only: nothing runs them) removes seven
entries (`clients/ts/package.json`, `scripts/mcp-conformance/package.json` and five
`k8s`/`unattended` scripts) and gives a 227-entry list at 44.1% (192 of 435) and 59.1% (152 of 257); current main's 335-entry list measured the same way is
50.3% (219) and 62.3% (160). Making the files embedded by the Go packages the job compiles inputs
(the store migrations among them) gives a 235-entry list at 52.9% of first-parent dev commits
(230 of 435) and 63.4% of first-parent main commits (163 of 257). All figures in this window are
first-parent commit rates. The owner has accepted only the 45% and 58% figures; the later ones
are measurements, not acceptances, and both latest rates are above the accepted ones. The per-fixture table is in `docs/development/ci.md`; the trigger stays exact.

The four-minute feedback job plus the one-minute targeted publisher allowance
bounds controlled execution, not all GitHub elapsed time. Runner queues, API
outages and time waiting for authority can delay eligibility. Setup/compilation
failure before the controller starts is a native job failure and cannot promise
an owned terminal check publication. A failed terminal API write remains red;
there is no timeout-to-green fallback. Old useful feedback can remain valid
under fresh authority during a later bounded reassessment. Its reported age is
age at that reconciliation, not proof of push-to-first-eligibility latency.

The integrated publisher package and vet pass locally. Permanent tests exercise
server timestamp/provenance refusals, cancellation after actual child readiness,
in-progress feedback expiry, reserve transport failure, head/base/policy/attempt
movement, foreign checks, barrier reuse, a complete 4,000-head union and partial
dispatch failures. Independent source tests also reproduce cancellation and the
real `gh` HTTP/version/structured-payload boundary. The prior pinned-container
docs proof remains valid for its unchanged bootstrap. These are local proofs;
fresh hosted feedback, token dispatch, same-head serialization and the complete
populated queued group still require exact-head acceptance.

The direct and worker paths are enabled only through the reviewed cutover,
after older compiled unleased publishers are drained and actual trusted-main
capability is accepted. The verified activation below records that transition.
The legacy full-only publisher remains independent.

- [Direct and discovery publisher](../../.github/workflows/ci-queue-gate.yml)
- [Fixed head worker](../../.github/workflows/ci-queue-worker.yml)
- [GitHub concurrency contract](https://docs.github.com/en/actions/how-tos/write-workflows/choose-when-workflows-run/control-workflow-concurrency)

## Immutable verdicts and guarded workflow-token acceptance

Recurring healthy reconciliation must not add historical check rows. The
completed-to-queued reset attempts proved unsuitable: probe 38306521236 retained
completed/success after the omitted-field PATCH, and probe 38312785608 rejected
the explicit-null PATCH. Both known canaries were independently neutral after
cleanup. Workers remained disabled after those probes; neither failed protocol
qualified as acceptance.

The replacement publishes immutable terminal verdicts. Every reconciliation
still repeats current policy, role/member identity, exact workflow authority,
fork vouch, canonical DCO, useful source attempt, current main and final complete
owned-history checks. An identical terminal binding and outcome may then be a
publication no-op. A changed source binding or verdict creates a fresh queued
ID; only authenticated nonterminal records are updated. Routine healthy refresh
adds no row. No terminal reset payload, history-cap increase, latest-only
collision scan, check deletion or cached authority is introduced. The legacy
full-only producer retains its existing lifecycle.

A failed initial owned-history scan remains an error, even if a separate
successful recovery scan authenticates the current owned record and authorizes
publication. Recovery must establish or verify the effective blocking state
before returning; the original error is retained. If the recovery scan fails,
it authorizes no new queue mutation and cannot claim a verified effective
blocker. The reserve reads actual server state
after an uncertain write, so a cached pending record cannot hide a server-side
success. Lost creation receipts are not retried. If a new barrier cannot be
established, a genuine error may be published only on a freshly authenticated
effective owned ID; a foreign or ambiguous record is never patched. Failed
publication remains an error. Pending feedback, inactive protection and fork
recomputation remain pending. The reserve is independently cancellable and stays inside the original
invocation deadline. These checks do not make GitHub's mutable API observations
atomic, or guarantee successful publication during an API outage.

Permanent tests exercise more than 1,100 unchanged reconciliations for both PR
and group roles with constant check count, existing history boundaries,
nonterminal reuse, source/outcome transitions, early API and policy exits,
retained completion, acknowledged contradictory responses, uncertain terminal
mutation after cancellation, owned-only failure fallback and foreign refusal.
Previous source/member/authority/collision and full-suite coverage is retained.
Local checks are separate from fresh exact-head hosted full-suite proof.

The fixed trusted-main lifecycle workflow, since removed from the repository,
has no inputs and uses only its non-required canary name. Its CLI authenticates
current main, source workflow/run/attempt, native job clock and effective
non-required status before mutation. Normal work ends at job-start plus 120
seconds; neutral cleanup is independently bounded inside plus 150 seconds.

The version-2 receipt uses protocol `immutable-verdict` and records every known
owned ID, complete typed states and physical write counters. Production creates
queued A and finalizes it to success. Superseding A creates a different queued B;
the probe verifies B through complete owned history and GitHub's latest filter,
then reuses B, finalizes B and observes a terminal no-op. Cumulative create/PATCH
counts are 1/1, 2/1, 2/2, 2/3 and 2/3. Both A and B must finish neutral, with final
counts 2/5. Every known ID is cleaned even after a later failure. Foreign or lost
creation identity is not guessed, and uncertain writes are not retried. Old
reset receipts and partial cleanup cannot authorize activation.

The staged hold ended after verified activation. PR
[#898](https://github.com/Hikyo-Org/Hikyo/pull/898) merged at 08:43:15 UTC on
13 October 2026 as `f1022b9c6a6b95c98a59ac98cb2865b36d4438bb`, GitHub Verified,
with the exact tested tree. Full candidate
[38319381792](https://github.com/Hikyo-Org/Hikyo/actions/runs/38319381792), attempt 1,
passed all 16 domains in 24m 51s: 47 successful jobs and the expected vouch skip.
The normal merge restored and verified the exact mandatory queue policy.

Trusted-main version-2 probe
[38371444282](https://github.com/Hikyo-Org/Hikyo/actions/runs/38371444282), attempt 1,
passed independent artifact, source and actual lifecycle acceptance. Its two
owned IDs, `115210274850` and `115210283624`, were independently verified neutral
at the final activation boundary. The complete source and writer-drain audit
passed. Guarded cutover set `QUEUE_HEAD_WORKERS_ENABLED=true` at 08:51:48 UTC,
with exact source and protections unchanged. This proves capability and
configuration, not ordinary deployed PR eligibility or a new full queued group.
A future source-generation cutover must retain the same acceptance and drain
guards; local tests alone never replace actual token proof.

Earlier c95 feedback passed in 82 seconds while the deployed global publisher
took 6m 59s to complete admission. A historical group took 40m 39s; a later full
group 38288765434 passed in 24m 03s. These historical runs do not prove the newly enabled
per-head pipeline meets the requested timing on each commit. The four-minute
feedback lanes (the 2026-11-26 supply-chain fixtures job excepted, #1587) and
one-minute targeted publisher bound controlled execution; provider
queue and API delays remain outside that bound. Fresh full-group and activated
per-commit acceptance are still required.

Race weights use all twelve JSON artifacts of ci-dev run 44901528773, attempt 1,
on dev 4c7d11f6c, whose twelve race shards all passed. Complete target discovery
and database serialization are preserved. Placement prefers shards that keep
each package's modelled `go test` invocation within a 600-second budget, half of
the 20-minute `-timeout`; when no shard fits, `bestRaceShard` falls back to the
cheapest shard, and the planner test fails if the repository's plan exceeds the
budget. The race shard count rises from 12 to 18 so that each shard's scheduled
wall, times 1.5 for variance plus 120 seconds of job overhead, fits the
30-minute job limit under both main's previous planner, which this change's own
merge group uses (at most 1101 seconds instead of 1523, about 28 seconds of
margin that one added package can erase), and the recalibrated planner (at most
801 seconds instead of 1196); model redistribution is not hosted latency proof.
The earlier lifecycle repair changed no planner weights or application/full-suite
tests.

## Interpreting merged-PR status summaries

A PR-head check, immutable merge-group proof and the landed main result refer to
different commits. Closed legacy reconciliation can leave a non-required
`ci-required-next` pending placeholder on an already merged head. That synthetic
record has no allocated runner; it is not evidence of a still-running test.
Use the exact SHA, context, App, source binding and native job steps to identify
the result instead of treating the PR's aggregate icon as current main's state.

Historical optional performance measurements and third-party review failures
remain separate from the required all-16 proof. Mandatory benchmark smoke and
floor enforcement are retained. Failed non-required lifecycle probes explain
the earlier activation hold, while successful later neutral cleanup does not
rewrite those failures. Neither old green results nor stale pending rows grant
new merge authority. Do not delete or bypass checks to make a summary green.
