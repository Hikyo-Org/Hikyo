# Handoff: stable installs have no upgrade route to the next release (#1422)

> **Prepared for v1.0.0 (2026-12-22): option C.** `sources.json` now names v1.0.0 as
> well as v1.1.0. **The edge has no effect yet.** The stable signing ADR still has the
> next stable release signed with the primary key, and the planner skips an edge to a
> release under another signing policy. The pending amendment in
> [#2156](https://github.com/Hikyo-Org/Hikyo/pull/2156) changes that. Once it is in
> force, v1.0.0 needs no bridge to reach the next stable release. Until then option B
> stays the decision. The consequences listed under option C below apply. See
> [release-source edges](../operations/upgrade-artifacts.md#release-source-edges).

**Owner decision (2026-11-23): option B.** This change is the forward
v1.1.0 -> next edge only and does not give v1.0.0 installs a route. They get a
separate recovery-signed bridge v1.0.0 -> v1.1.0, designed in
[#1422 (comment)](https://github.com/Hikyo-Org/Hikyo/issues/1422#issuecomment-7115533447)
and implemented in a later PR after the owner answers key custody. This PR does
not close #1422 (`Refs #1422`).

## Result

- **Confirmed at runtime, SQLite and PostgreSQL 18.** An installation created by
  the released, verified v1.0.0 (applied identity recorded as
  `{"release":{"profile":"stable/v1","version":"1.0.0",...}}` in
  `upgrade_control`) cannot be migrated by v1.1.0: `hikyo migrate` fails with
  `no authenticated upgrade route`, `hikyo server` refuses with
  `migration required; auto-migrate disabled`, nothing is written, and v1.0.0
  still boots. The cause is the signed `upgrade-compatibility.json` of v1.0.0
  and v1.1.0: both list only the `fresh/v1` and `legacy/v1` genesis sources.
- **A shipped release cannot gain an edge.** The edge sits in the declaration of
  the upgrade's *target*, which is signed with that release. No change to
  `sources.json` can fix v1.0.0 → v1.1.0.
- **This change** adds the reviewed v1.1.0 release-source edge per engine, so
  the next stable release is reachable from v1.1.0 (the release planner and
  `check-compatibility-unchanged.sh` require it); makes `nightly sources` drop
  stable edges (with the edge present the nightly generator failed with
  `profile transitions require a recovery bridge`); documents how edges are
  authored; and makes `check-compatibility-unchanged_test.sh` build its
  baseline and missing-edge cases from the genesis edges only.

## Evidence

Raw logs and the script that produced them: `repro.sh` and `logs/` in the
scratchpad `repro1422` directory (not committed). Summary, per engine:

| Step | SQLite | PostgreSQL 18 (`postgres:18@sha256:06cad38a...`) |
| --- | --- | --- |
| v1.0.0 `migrate` (fresh) | exit 0, `applied_json` `{"genesis":"fresh/v1"}` | same |
| v1.0.0 server boots, `admin create` | exit 0, principals 1, `applied_json` release v1.0.0, `maintenance` 0 | same |
| v1.1.0 `migrate` | `no authenticated upgrade route`, exit 1 | same |
| v1.1.0 `server --auto-migrate=false` | `refusing to serve: migration required`, exit 1 | same |
| After the attempt | `applied_json` still release v1.0.0, principals 1 | same |
| v1.0.0 `server` again | `server ready` | same |

The planner skip for a trust-policy change does not apply to a v1.0.0 edge: the
policy digest is per signing key class (`internal/releasetrust/release.go`),
and both manifests carry `signing_key_id` `github-actions-stable`.

Checks for the change: `go test ./scripts/release/nightly`,
`sh scripts/release/check-compatibility-unchanged_test.sh`,
`sh scripts/release/security-patch-plan_test.sh`; the edges-only check against
the real v1.1.0 baseline passes with the edge and names both engines without it;
the stable generator (candidate 1.1.1) and the nightly generator both succeed
with the edge present.

## Restore finding

Restoring a v1.0.0 archive into v1.1.0 is refused:
`archive source has no authenticated embedded schema route`. Option A
("nothing, restore into a newer release") therefore strands v1.0.0 data
entirely and is not a fallback.

## Owner question (answered 2026-11-23: B): how should v1.0.0 installs reach later releases?

- **A. Nothing.** v1.0.0 installs stay on v1.0.0. Restore into a newer release
  is refused (see above). Rejected.
- **B. Recovery-signed bridge v1.0.0 → v1.1.0**, one statement per engine, in a
  new offline-signed catalog (`hikyo.dev/recovery-bridge/v2`, with a signed `not_after`). It reaches
  exactly the missing hop, changes no release check, and needs the recovery-key
  ceremony plus operator attestation at upgrade time. A v1.0.0 install then
  takes two hops (to v1.1.0, then to the next release).
- **C. The next release also carries a v1.0.0 edge** in `sources.json`. No
  ceremony and a single hop, but it departs from the pipeline's rule of exactly
  one baseline edge: the full compatibility check reports the extra edge as a
  difference to confirm, and the patch planner refuses a patch whose
  `sources.json` gains more than the baseline edge, so that release must be a
  minor one. The planner also needs the source release (v1.0.0) authenticated
  in the bundle (`plan.go:183-186`). Older edges would also accumulate.

**Recommendation: B if any v1.0.0 installation still has to be supported,
otherwise A.** B fixes only the hop that is missing, leaves the release
pipeline's invariants alone and is a one-off. C is cheaper per release but
changes what the checks mean for every later release. How many v1.0.0
installs exist is the deciding fact and is not known here.

## Delivery

The tag workflow (`release.yml`) runs no edge check. The next stable release
must be built from a commit that contains this edge: promote `dev` to `main`,
or add the edge to `main` first through a same-repository `hotfix/` branch. That
hotfix must carry the whole change (edge and `nightly sources` filter, e.g. by
cherry-picking this commit): the scheduled nightly runs on `main` and fails on a
stable edge without the filter. The edge is checked before tagging by the
release planner (`security-patch-plan.sh`) and by the `release-compatibility-check`
workflow (full `check-compatibility-unchanged.sh`).

## Review threads: verification and one fix round (#1561)

CodeRabbit's first full review left 18 threads and two comments outside the diff
(O1 and O2). All 20 are valid at 558649159. This section describes the owner's answer of
2026-12-02, which covers this one round only: check every item, then fix 12 of them. The
owner's answers of 2026-12-03, relayed by the parent, belong to the same round. They settle
3, 8, 11, 12, 14, 15, 18, O1 and O2, and nothing else. Later the same day the owner answered
Q1 to Q10: see "The saved route and the owner's second answers" below. The earlier parent approvals of rounds 17 and 18 are not owner approvals.

Nothing is pushed, and no thread is answered or resolved. Dev 53ce1f21b (bfe520447) and dev
94290916b (dedd71e71) are merged into this local branch. Newer dev commits are not.

### Verdicts

"Probe" means a throwaway test or script was run at 558649159. Its source is below. The
numbers count from 1.

| # | Where | Evidence at 558649159 | State |
|---|---|---|---|
| 1 | ceremony runbook, bridge target | Tags: v1.0.0 and v1.1.0, the only stable releases, pin `recovery-1` (same public key digest `1eb7ad20...`). Of 93 tags, 77 pin `recovery-1`, 16 have no root file, none pins `recovery-2`. The release build embeds `release/trust/root.json`. | Fixed: the target is a variable, and step 1 checks its root. No test can cover wording; the new check was run on both releases and stops on both. |
| 2 | ceremony runbook, legacy bridge | Probe: `sign` on flat `<digest>.json` files stops with `no statement.json`. | Fixed: the runbook has the conversion. No test can cover wording; the commands were run with a throwaway key (below). |
| 3 | `automatic_upgrade.go:247-249` | Probe: loading leaves the proxy unset, so the route check uses the process proxy and the native guard uses the host file's proxy. Both callers (`cmd/hikyo/main.go:604`, `native_security_upgrade.go:101`) share these lines. `RunAutomaticUpgrade` needs a real host, so the shared configuration lines were probed. | Fixed (2026-12-03) |
| 4 | `bridgerevocation_test.go` comment | Text: the comment said the floor comes from the last check's record. The code reads the floor file. | Fixed. A comment has no test. |
| 5 | `NewHTTPFetcherWithProxy` | Probe: four base URLs with `?` or `#` were accepted, and the file suffix landed in the query. | Fixed |
| 6 | `Fetch` | Probe: list 200 and signature 503 fell back to the expiry, with and without a stored list. | Fixed |
| 7 | `get` | Probe: a malformed reply counted as unreachable. | Fixed |
| 8 | `readStored` and `load` | Probe: a store without read permission refuses in every mode, with or without a floor, even when a verified list is online. A store that cannot be parsed is replaced by a verified list, with or without a floor. | Decided: no code change, it stays blocked. Documented. The reply is drafted, not posted. |
| 9 | `concurrent_test.go`, `equivocation_test.go` | Mutant: an early failure hung both tests until the time limit. | Fixed, with the FIFO siblings |
| 10 | `TestAFailedFloorWriteLeavesTheStoreUnchanged` | Mutant: ignoring a failed floor write survived the whole package. | Fixed |
| 11 | `bundle.go`, `plan.go` | Probe: two live PostgreSQL bridges on one pair refuse a SQLite plan. | Fixed (2026-12-03) |
| 12 | `plan.go` | Probe: an admitted ordinary route is refused when an expired bridge's target is absent (`bridge target lacks independent release authentication`). A live bridge with an absent target also refuses admission. | Fixed (2026-12-03) |
| 13 | `plan.go` | Probe: a SQLite refusal tells the operator to rotate because of a PostgreSQL bridge. | Fixed, message only |
| 14 | `matchJournaled` | Probe: 12, 14, 16 and 18 dead-end layers take 0.02, 0.12, 0.51 and 2.48 seconds. | Fixed (2026-12-03) for an upgrade whose route was saved. See the second answers below. |
| 15 | `matchJournaled` | Probe: with 32 releases, the admitted direct route fails with `journaled route search exceeds its path bound`. | Fixed (2026-12-03) for an upgrade whose route was saved. See the second answers below. |
| 16 | `release/trust/BRIDGES.md` | Text: the rule that the digest must match at the floor's sequence is missing. The code enforces it (mutant C2 is killed). | Fixed. A documentation sentence has no test. |
| 17 | rehearsal, `forge_statement` | Probe: under the 2099 clock an unedited bridge fails the same check, so the rehearsal passed without the round-trip check. | Fixed |
| 18 | `verify-recovery-bridge.sh` | Probe: a path with a space yields no engines, so a good proposal fails `exactly two new bridges`. | Fixed (2026-12-03) |
| O1 | `preflight.go:174` | Probe, SQLite and PostgreSQL 18: on an admitted upgrade the startup check passes one second before `not_after` and says `no authenticated upgrade route` one second after, while the gate itself finishes. It still refuses after the upgrade finished, while the evidence stays configured. The caller is `upgrade_custody_source.go:129` (enrolled self-configuration only). | Fixed (2026-12-03) |
| O2 | `upgrade_custody_source.go:26-30` | Probe: `off`, the mirror URL and the proxy are lost. After the selection the check is online, at the default address, through the process proxy. | Fixed (2026-12-03) |

### Items 8, 14 and 15: evidence

- **14 and 15: the recorded route cannot be followed today.** The owner's answer is to
  follow the saved route if the saved record holds enough, and else to stop. It does not, so
  nothing changed. The automatic journal holds the
  target, the source, the instance, the route digest and the hop. The control record
  (`Operation`) holds the route source, the current hop, the route digest, the hop and the
  route length. `BackupPreparation` holds the target, the route digest and the key id.
  `Acceptance` holds the route digest and generation. The attestation holds the route
  digest, the target and a sorted set of bridge digests. None of them records the ordered
  steps. The route length and the bridge set could only bound or prune a search. Following the
  route needs the ordered steps in the record, which is a format change. The question whether
  that would accept more than the search does was therefore not tested.
- **8: what N1 option A covers.** The owner decision (commit 2f67f80ac, ADR "Owner decision
  2026-11-27") covers unusable state with a readable floor. It does not name a permission
  error. Today `load` returns on a permission error before it reads the floor, so it
  refuses. Without a floor, a store that cannot be parsed is replaced by a verified list,
  and a permission error still refuses.

### Fixes and their tests

"Before" is the new test on the 558649159 code. "After" is this branch.

| # | Test | Before | After |
|---|---|---|---|
| 5 | `TestHTTPFetcherSeparatesUnreachableFromInvalid` | `--- FAIL` | pass |
| 6 | `TestAServedListWhoseSignatureCannotBeFetchedRefuses` (502, 503, 504, EOF, timed out) | `--- FAIL`, all five | pass |
| 7 | `TestAReplyThatBeganIsAnAnswerEvenWhenItIsUnusable` (not HTTP, malformed status line, malformed header, cut short in the headers, unusable redirect) | `--- FAIL`, all five | pass |
| 9 | `TestConcurrentChecks...` (both), and the FIFO siblings `TestATornRead...`, `TestAnOffModeRun...` | old tests hang on mutants `m8-early` and `n8-allmodes` | new tests fail those mutants at once |
| 10 | `TestAFailedFloorWriteLeavesTheStoreUnchanged` | old test passes on mutant `m9-nowrite` | new test fails it |
| 13 | `TestRetiredBridgeExplainsNoRouteOnlyForItsOwnEngine/other_engine` | `--- FAIL` | pass |
| 17 | rehearsal step 6c, on a verifier without the round-trip check | old rehearsal passes (exit 0) | new rehearsal fails (exit 1) |

Item 7 keeps the unreachable path for a timeout, for a connection that ends before any reply
and for a proxy that answers CONNECT with 502. The "reply has started" mark resets on
each redirect. The constructor of item 5 is the only one, so the configuration and the
native path share the check.

Mutants of the new code, each killed by `-overlay`: `n5-any`, `n5-query-only`, `n5-parsed`,
`n6-wrap`, `n7-noanswered`, `n7-noreset`, `n7-notimeout`, `n7-nevernet`, `n13-noengine`,
`n13-inverted`, plus `m8-early`, `n8-allmodes` and `m9-nowrite`.

Item 2, run with a throwaway key: `sign` on the flat layout exits 1. After the documented
conversion the bytes of both statements are unchanged, and `sign` and `reauthorize` exit 0.

### Proof that 5, 6, 7 and 13 only get stricter

Both versions got the same inputs (sources below, `DIFF_OUT` tables compared by script).

| Set | Inputs | Changed | Refused to accepted | Other |
|---|---|---|---|---|
| Fetcher (5, 6, 7) | 987 | 178, all accepted to refused (42 base URLs, 136 fallbacks) | 0 | accepted 293 before, 115 after |
| Planner (13) | 224 (168 refused) | 28, all only whether the rotation is named | 0 | no route and no other refusal text changed, 0 newly named |

The test changes (4, 9, 10, 17) and the documentation (1, 2, 16) change no product code.

### The owner's answers of 2026-12-03

"Before" is the new test on the code before the fix. "After" is this branch.

| # | Commit | Change | Test | Before | After |
|---|---|---|---|---|---|
| 11 | 9d45bdbf0 | A bridge of another engine is skipped before the duplicate-pair check. | `TestDuplicateBridgePairRefusesOnlyItsOwnEngine` | `--- FAIL` | pass |
| 12 | 9d45bdbf0 | Matching a journaled route ignores an expired bridge whose target is absent. Such a bridge is no edge. | `TestExpiredBridgeWithAbsentTargetDoesNotBlockTheAdmittedRoute`, `TestAdmittedRouteSurvivesAnExpiredBridgeWithAnAbsentTarget` | `--- FAIL` | pass |
| 18 | e54ccfdbe | Statement paths are passed one by one. The whole rehearsal runs in a folder with a space. | rehearsal with the old verifier | exit 1, `FAIL exactly two new bridges, one per engine` | exit 0 |
| O1 | 034e4a51f, a4feed750 | For an upgrade that was admitted with exactly this evidence, the startup check searched at the signed issuance time. Replaced by the gate's rule (Q6). | `TestStartupCheckAcceptsOnlyTheAdmittedUpgradeAfterItsBridgeExpired` (SQLite and PostgreSQL 18), `TestAdmittedWithFollowsTheGatesOwnRules` | `--- FAIL` on both engines | pass |
| O2 | 35204e7ec | The check mode, the mirror URL and the proxy survive the selection. Unset ones keep the default. | `TestEnrolledUpgradeKeepsOnlyTheRevocationSettingsTheOperatorSet`, `TestEnrolledUpgradeWithTheCheckOffStillRefusesAStoredRevocation` | `--- FAIL` | pass |
| 3 | 4df711988, replaced | `hikyo upgrade` and the native caller take the proxy from the host file, or use none. The first answer ("the command line keeps the process's proxy") is replaced: see the review of 628bb2941. | `TestAutomaticUpgradeRevocationProxyIsTheHostFiles`, `TestRunAutomaticUpgradeLoadsTheHostFilesConfiguration` | `--- FAIL` | pass |

Nothing beyond these cases is accepted:

- **11 and 12.** The old and the new planner got the same 8372 inputs: signed, unsigned
  ("invalid"), revoked, expired, retired and wrong-engine bridges, with present and absent
  targets, for admission and for matching.

  | Old result | New result | Inputs |
  |---|---|---|
  | accepted | accepted, the same route | 2952 |
  | refused | refused, the same text | 4796 |
  | refused | refused, another text | 288 |
  | refused | accepted | 336: 16 duplicate pairs of the other engine (item 11), 320 expired bridges with an absent target (item 12) |
  | accepted | refused | 0 |

  None of the 336 routes uses a revoked, unsigned, wrong-engine or absent-target bridge. No
  admitted route uses a bridge that is not live. The 288 are refused by a later check instead.
- **18.** The verifier was called 69 times in a plain and in a spaced folder, 61 of them
  with a bad input. The old verifier in the plain folder and the new one in both folders give the
  same verdicts and the same refusal reasons.
- **O1.** Still refused after the expiry: an upgrade that was never admitted, a revoked bridge, an
  unreadable list, other evidence, a wrong operator signature, an unsigned bridge, a
  wrong-engine bridge and a retired signer. A revoked bridge is also refused while its
  replacement is live.
- **O2.** With nothing set, the check stays online, at the default address, with the proxy
  of the process. A mistyped mode is refused. `off` builds no fetcher, and a stored revocation still refuses.

For the review:

- **12** uses `Expired()`, the rule that admission uses. So it includes a v1 statement without
  `not_after` and a `not_after` beyond the allowed window. They add no edge. A bridge that has not
  expired but is revoked or of a retired signer, with an absent target, still blocks matching, as before.
- **O1** moves only the clock. It does not use the gate's `PlanAdmitted`, so it was narrower
  than the gate. Replaced: see the second answers below.
- **3** has one rule for every caller of `RunAutomaticUpgrade`. The function needs root on a Linux
  host, so a test reads its source instead.
- **Found next to 3:** `hikyo upgrade` starts the verified executable with only `PATH` and `LANG`
  (`cmd/hikyo/main.go`). That stays: the host file names the proxy, so there is nothing to hand over.
- **Not changed, found next to O2 (D):** the selection also drops `Unattended` and
  `ScratchPostgresDSN`. See the review of 628bb2941 below.

### Checks

**On bfe520447** (this branch with dev 53ce1f21b merged). The merge had no conflict. The
branch adds no migration. Later commits change this handoff, one sentence in
`docs/operations/manual-upgrades.md` (628bb2941), tests, one test comment and the rehearsal
script. They change no product code. Their checks are in the review section below. The commits
after the review do change product code: see the second answers below.

| Check | Result |
|---|---|
| vet, `go fmt` (0 files), `git diff --exit-code`, `go build ./...` | exit 0 |
| commit signatures | exit 0, 69 commits verified |
| `TestVetDriverRepo`, `golangci-lint-new.sh` (0 issues), shellcheck | exit 0 |
| rehearsal, in a folder with a space and in a plain one | exit 0, both |
| bridgerevocation, upgradecompat, upgradebundle, upgradegate, recoverybridge, config, app, backupreceipt, SQLite | exit 0: 1640 passed, 0 failed, 97 skipped (they need PostgreSQL, root or real release files) |
| the same packages, PostgreSQL 18 | seven packages exit 0. app hit its 20-minute limit while other lanes were testing (no failed test; the running test was 6 seconds old). app alone, same limit: exit 0 in 925 s, 970 passed, 0 failed, 3 skipped |
| `-race`: bridgerevocation, upgradecompat, upgradebundle, backupreceipt, upgradegate, and the upgrade and native tests of app, SQLite | exit 0 |

**Mutants of the new code.** Of the 37 planned, 34 are caught. N11 did not compile at first
and is caught in its corrected form. The other three are:

- `O1a` drops `!preparing`. It is believed to change no result: in that mode the applied
  source and generation must match the evidence, so evidence of a finished upgrade is refused
  later, and an unfinished upgrade is refused earlier. This was read, not tested.
- `O1f` uses the real clock where the tests use their own. `O1f2`, the same change on the
  test's clock, is caught.
- `I3w` drops the caller at the call inside `RunAutomaticUpgrade`. It survives the upgrade and
  native tests of app (the whole package was not run for it). The call needs root on a Linux host.

**On f4781f36d**, before these answers: every check exited 0 on SQLite and PostgreSQL 18,
and all 41 older mutants are caught. `R2` first hung at its 20-minute limit and is caught when
run alone.

**A test hang on macOS, not changed here.** The hang was in
`TestATornReadIsDecidedOnlyUnderTheLock`. A reader of a FIFO can miss that the writer closed it. A
small program outside the tests saw this once in 40000 runs, both with the new
non-blocking open and with the older blocking one. So this round did not cause it. A test then
hangs until its limit.

Not checked here: the full batch, hosted CI, and `RunAutomaticUpgrade` on a real host.

### Review of 628bb2941

A fresh review found 4 Minor and 7 Nit items. The owner approved one round to fix and review
(2026-12-03, relayed by the parent). The owner asked for D, M2, the proxy handover and the saved
route with the startup check. The parent agent decided M1, M3, M4, N3 and N4.

- **D (Q8): no change.** The owner decided to leave it, because it has no reachable effect. Dropping the two settings has no effect that can be
  reached. `Unattended` together with configuration rollout enrollment is refused when the
  settings load (`validateUnattendedConfig`) and again in `RunUnattendedUpgrade`, before a source
  can be selected. Only unattended upgrades read `ScratchPostgresDSN`. So no test can show the
  effect. Keeping `Unattended` would go against the rule that the two must not be combined.
- **M2 (Q9): rollback stays as it is.** A revoked bridge is refused in rollback only while it has
  not expired and its target is missing. Once it has expired, a missing target is ignored, even for
  a revoked bridge. With its target present, a revoked bridge never blocks rollback.
  A bridge that is not revoked, has not expired and misses its target is refused too. A test in
  `TestAdmittedRouteSurvivesAnExpiredBridgeWithAnAbsentTarget` now pins the missing-target cases.
- **M3:** the two contradicting lines above are fixed.
- **M4:** `TestExpiredBridgeWhoseTargetDiffersStillRefuses` pins the limit of item 12. An expired
  bridge whose target is present but different is refused. It catches `p-expired-mismatch-ok`.
- **N3:** the wrong test comment is fixed. **N4:** the rehearsal has a case with a bridge for one
  engine only, and the script refuses it. Removing that check makes the rehearsal fail.
- **Proxy (owner's answer, 2026-12-03):** `hikyo upgrade` uses only the proxy that the host file
  names. The caller's environment has no effect on the check, and nothing is handed over. This
  replaces the owner's earlier answer to item 3. Native security upgrades keep their rule. The
  other commands that make the check have no host file and are not changed.
- **M1:** a test reads the source of `RunAutomaticUpgrade` and fails when its configuration call changes.
- **Items 14 and 15, and the startup check:** done, see the second answers below. They also cover N2.

Not fixed, with the reviewer's reasons:

- **N5:** ends. The startup check no longer plans again for an admitted upgrade, and `PlanAt` is gone.
- **N6:** mutant `O1a` changes only the message. Both versions refuse. A later test catches it, see below.
- **N7:** mutant `O1f` survives. The reviewer calls that acceptable.

| Check on this round | Result |
|---|---|
| M4 test on mutant `p-expired-mismatch-ok`, then on the code | fails, then passes |
| M2 test on a rollback that ignores revoked bridges, then on the code | fails, then passes. The old test passes on that mutant |
| rehearsal with the engine check removed, then on the script | exit 1 (`NOT REFUSED`), then exit 0, also in a folder with a space |

### The saved route and the owner's second answers

The owner answered Q1 to Q10 on 2026-12-03, relayed by the parent.

| Question | Answer | Commit |
|---|---|---|
| Q1, Q2 | `hikyo upgrade` uses only the proxy that the host file names. The caller's environment has no effect on the check. Nothing is handed over. | eb6ef67b6 |
| Q3 | The saved route design is approved as written. | f00d8690d, 15d9d2154, 8d31e4f27 |
| Q4 | If the file cannot be written, the coordinator refuses before anything changes. The gate warns and continues. | 15d9d2154, 8d31e4f27 |
| Q5 | A broken file gives a warning, and then today's search. | 15d9d2154 |
| Q6 | The startup check follows the gate's rule. It does not ask again whether the bridge had expired when the evidence was issued. Revoked, retired and v1 bridges are still refused. | c96cfc3a4 |
| Q7 | The fallback search does not change. | none |
| Q8 | The dropped settings stay as they are. See D above. | none |
| Q9 | Rollback stays as it is. See M2 above. | handoff text only |
| Q10 | Revocation files owned by root: proven on Linux, design approved 2026-12-04, built; answer 3 (option A) built 2026-12-04. See "Q10: root's own revocation folder" below. | 5b297f34c, bafb26722, a45d09a26 |

The saved route is the ordered list of steps, in the file `upgrade-route.json` (gate) or
`operation-route.json` (coordinator). The file is not signed. It only says which path to try. The
path counts only if it exists in the signed graph and its digest equals the admitted digest.

Limits:

- It helps only upgrades that a program with this change admitted.
- For an admitted upgrade without a usable file, the startup check now searches as the gate does.
  The search limits of 14 and 15 can then refuse an upgrade that the old check accepted. The
  owner kept this (2026-12-04, R2 option A): the startup check follows the gate's rule only,
  with no fallback to the normal planner. So an admitted upgrade with no usable saved route,
  for example one an older program admitted, can be refused on very large route graphs.
- Recovery resume has no steps, so the file has no effect there.
- A wrong owner or mode of the file costs only the shortcut. The search still runs.
- At 15d9d2154 and 8d31e4f27, `TestUpgradeConfigurationPreflightPreservesInstalledAuthority` fails,
  because it expected one file in the state folder. c96cfc3a4 fixes the test.
- `RunAutomaticUpgrade` needs root on a Linux host. A test reads its source to check the order.

Not changed, because they have no host file: the gate at `server` and `migrate`, the evidence
commands, the startup check, the unattended container upgrade and the container security image
staging. They still use the proxy of their own process. The owner kept this (2026-12-04, R1
option A); the ADR and the guide say so next to the Q1 rule.

Every behaviour change has a test that failed before it. All 62 mutants are caught. One of them
drops `!preparing` in the startup check. It first survived and only changes the message: both
versions refuse. A new test now pins that message, so it also catches `O1a` (N6).
No migration and no generated file changes.

Checks after the dev merge, SQLite only. The test runs started at dedd71e71 or 17fda8740. Later
code commits change tests and one ignored close error, and `upgradegate` ran again on them.

| Check | Result |
|---|---|
| upgradecompat, upgradebundle, upgradegate, recoverybridge, bridgerevocation, backupreceipt, config | exit 0: 759 passed, 0 failed, 37 skipped |
| upgrade, native, backup, bridge and security tests of app | exit 0: 548 passed, 0 failed, 36 skipped |
| `upgradegate` again on 88a8198e5 | exit 0: 79 passed, 0 failed, 35 skipped |
| `TestVetDriverRepo`, `golangci-lint-new.sh` | failed at first on the new code (tests, and one ignored close error in `saved_route_unix.go`), exit 0 after 88a8198e5 |
| Windows vet of `upgradegate` | failed at first on a new test, exit 0 after 17fda8740 |
| build, vet, gofmt, commit signatures | exit 0 |

Not run in this round: PostgreSQL, `-race`, the full batch and hosted CI.

### Q10: root's own revocation folder

The owner approved the design on 2026-12-04 and answered its choices:

1. Root always uses its private folder (`host.Config().StateDirectory`) in both halves of a
   native upgrade, with a check before the stop that reads the service's list and floor and
   can only refuse, and an owner check. The revocation check has its own folder setting.
2. Start fresh: no import of the old list or floor.
3. Root's old files in the service folder: repair automatically when unattended upgrades are
   active; otherwise ask whether to repair automatically or to follow a step-by-step guide.
4. Today's first-run rule stays.

Built (answers 1, 2 and 4):

- `bridgerevocation.Checker` refuses a folder its own user does not own, before it creates
  anything (`owner_unix.go`). With a `Peer`, it then reads the service folder like the
  service's own check would and refuses if that check would refuse after the stop
  (`peer.go`). The read takes no link, no pipe, only regular files of the service user up to
  1 MiB, and verifies each list. It never accepts and never writes.
- `config.UpgradeConfiguration` has `RevocationDirectory` and `RevocationPeer`, never read
  from the environment. `hostRevocationState` sets them, and the proxy, for both
  `hikyo upgrade` (`loadAutomaticConfiguration`) and the native staging half.
- Guide, runbooks and ADR: root's folder, the check before the stop, and the repair of all
  three files (store, floor, lock) with `chown -h`, never by deletion.

Tests that failed before the change (go test exit 1 on 91fe878ca, exit 0 after):
the owner check (test 7), the peer refusals (test 4), links, pipes and oversized files
(test 5), both halves in root's folder with no folder or the service folder named (tests 2
and 3), root's floor after the service deletes its own (test 6). In a Linux container with
systemd and a real `hikyo` user, the same cases ran against `hikyo upgrade` as root: on
91fe878ca the shared folder stopped the service, a planted link made root create a file, a
planted pipe hung root past a 400 s limit and a deleted floor let an older list through; on
fe68a72ba each passed or was refused before the stop with the service still running, and
root's files left in the service folder were refused with the `chown -h` command, after
which the upgrade completed.

34 mutants of the new checks, through overlays: 33 are caught. b11 removed the size check on
the opened file; the read's own limit refused anyway, so 7f735d21d deleted that check. Four
first survived and are caught by tests added afterwards: a lock file of root (b06, a test that
runs only as root, here in a container), a shorter final length check (b12), and an unreadable
floor or another list at the floor's sequence in the service folder (b18, b24). b08 (no
`O_NONBLOCK`) is caught by the 20-minute test limit, because the read then waits on the pipe.

Built: answer 3, as the owner answered it on 2026-12-04 ("Both: if unattended upgrades are
active, repair automatically; otherwise ask the user whether they want automatic repair or a
step-by-step guide to repair"), with the owner's choice A for what counts as unattended:

- Native security maintenance repairs automatically: its staging half
  (`nativeSecurityRevocationGuard`) and `hikyo upgrade --maintenance-source`
  (`RunAutomaticUpgrade`, `sourceGuard != nil`) are unattended.
- A manual `sudo hikyo upgrade` with a terminal asks: repair now, or print the steps and stop
  (`cmd/hikyo/main.go` passes `ConfirmEnumerated` only when a terminal opened).
- Without a terminal there is no repair: the check refuses and prints the steps.

The policy is `serviceFileRepair` (`internal/app/revocation_repair.go`); the repair itself
is `Peer.repair` and `Peer.handOver` (`internal/bridgerevocation/owner_unix.go`), called at
the start of the check before the stop, which then runs on the repaired files. Only root's
own state is repaired: `ownState` opens the file without following a link or waiting on a
pipe and requires a regular file of root with one link whose content is an empty lock or a
store or floor that parses strictly (the service user names the files, so a name alone
proves nothing). Mode 0600 and owner `UID:GID` are set through that same descriptor. A
`slog.Warn` line names the files, owner and mode. Nothing is deleted and no floor changes.
The printed steps give only `chown -h` (no `chmod`, which follows links), and only for files
that pass `ownState`; any other file is named to inspect by hand.

Tests (root-only ones run in pinned Alpine as root; red is the code before the change through
`-overlay`, exit 1; green exit 0): `internal/bridgerevocation/repair_unix_test.go` (repair
then check on the repaired files, declined and no terminal print the steps, a planted link,
pipe, third user's file, second link, renamed root file and lock with content are not
touched, a folder of a third user changes nothing) and
`internal/app/revocation_repair_unix_test.go` (unattended repairs and logs, a terminal asks
and yes or no decides, no terminal never repairs).

Mutants of the repair, through overlays: 31 in total, all caught at 7377e5426 (29 in round 5,
b16 and w02 in round 6). Round 7 changed the code these ran against; its own mutants are below. The 21 in
`bridgerevocation` ran as root in pinned Alpine, the 5 policy ones on macOS and the 5 wiring
ones in the Linux container below. Six root mutants were caught only after tests were added
(919e08996, 67641f9b2): a link in place of the folder, a pipe as the lock, an empty store, an
oversized floor, a Repair error ignored, and Repair called with no files. In the container,
w01 (the `--maintenance-source` test replaced by true) repaired without a terminal. w03
(Repair not passed to the Peer) and w05 (no `confirm` from `main.go`) refused instead of
repairing. w04 (the group taken from the UID) left the lock as `hikyo:995`. The staging
half's wiring has its own test.

w02 (`--maintenance-source` replaced by false) survived round 5: the container's maintenance
case stops at "control state absent" before the check, because a well-formed source guard is
not a real native enrollment. In round 6, `applyConfiguration` (7c51f6017, behaviour
unchanged) became the one step that gives `RunAutomaticUpgrade` its configuration and repair
policy, and `TestMaintenanceSourceRepairsRootsFilesWithoutATerminal` drives it:
`parseAutomaticSecuritySource` (the parser of `--maintenance-source`) on a well-formed guard,
then `applyConfiguration(host, guard, nil)` (no terminal), then the real revocation lookup
`bridgeRevocation(cfg)` with root's store, floor and lock in the service folder. It expects
the files handed to the service user with mode 0600, the log line with `unattended=true`, and
a list below the repaired store refused as a rollback. With w02 it fails (exit 1, as root and
on macOS); without it, it passes. It does not drive `RunAutomaticUpgrade` itself (Linux, root
and systemd) or the flag parsing of `main.go`; that no terminal gives no prompt rests on w05,
caught in the container.

The source check of `RunAutomaticUpgrade`
(`TestRunAutomaticUpgradeLoadsTheHostFilesConfiguration`) failed from bafb26722 to e6bd99562,
because the repair line was a second assignment to the configuration. It now expects exactly
`cfg = applyConfiguration(host, sourceGuard, confirm)`, so any other assignment still fails.

Known limit, the swap before the hand-over (b16). `repair` lists root's own state files in the
service folder, then calls the policy, then hands each file over. Between the listing and the
hand-over the service user, who owns the folder and decides what each name points to, can
replace a name, for example with a link to a root file such as `/etc/shadow`. On a manual run
that window is the whole confirm prompt, as long as a person takes to answer; unattended it is
short but real. If the hand-over opened the path plainly (mutant b16), root would chmod and
chown whatever the name then points to and hand that file to the service user, which is a
privilege escalation. The hand-over therefore opens again through `ownState`: no following of
links, then type, owner, one link and content checked on that descriptor, and the chmod and
chown go through the same descriptor, so what changes is what was checked. Until round 7 that
held for the last path component only: the files were reopened by their full path, so a
service folder renamed and replaced by a link was followed, and root handed over root's own
state behind it, such as its private folder's (review r19, Minor 1). Since d00eb3717 the folder
is opened once with `O_DIRECTORY|O_NOFOLLOW`, checked through fstat, and every file is opened
with openat relative to it, so the hand-over changes only files in the folder it listed. What
remains: (1) an ancestor of the service folder swapped for a link, which takes write access to
that ancestor's parent; `hikyo upgrade` refuses such a host in `PrepareDirectories` before the
check, and the native staging half relies on the enrollment's own check of the same folders;
(2) a file swapped for another one that passes the checks, a regular root file with one link
and valid state content of that name, which the service user can bring in only from a folder it
can write; handing that over gives it a revocation file of root's and nothing else.
`TestAFileSwappedBeforeTheHandOverIsNotChanged` makes the swap deterministic through the
Repair callback, at the point where a manual run waits on its prompt: the swapped lock is
refused and the root file behind it keeps its owner and mode; with b16 the root file became
the service user's with mode 0600 (exit 1, as root). Round 5 called b16 untestable; that was
wrong, as the callback gives a fixed point between the listing and the hand-over.

Choices of the implementer, not the owner's (see the ADR's implementation note): the content
check of root's own state, the folder opened once without following a link, and steps with
only `chown -h` (no `chmod 0600`; a hand-repaired file keeps root's mode, and the lock may stay
0640, which the service's check accepts).

Owner decision 2026-12-05, Author choice 2, "Read-only steps": a file that fails the
root-state check is refused and named, with read-only inspection commands for that exact path
(`ls -lnd -- <path>` and `stat -- <path>`) and what a correct Hikyo file looks like (a regular
file with one link, owned by the service user, mode 0600). No command that changes or removes
it is printed. Built in 7b882d82f; every path in a printed command, the `chown -h` steps
included, is quoted as one shell word. `TestAFileThatIsNotRootsStateGetsReadOnlySteps` (any
user) and `TestRootGivesReadOnlyStepsForFilesThatAreNotItsState` (root) use a folder named
``a b'c"d$(touch pwned);e|f>g&h*``: they pin the exact steps, find no changing command,
redirection, pipe or substitution in the rest of the message, run both printed commands
through `/bin/sh` (exit 0) and check that nothing named `pwned` was created.

Round 7, after review r19 at 7377e5426 (evidence in the lane's round7 folder, red with the
earlier file as an overlay, green at the commit, on macOS and as root in pinned Alpine):

- Minor 1, a service folder swapped for a link (d00eb3717): see the known limit above.
  `TestAFolderSwappedForALinkBeforeTheHandOverIsNotFollowed` (root: root's private files went
  to uid 4242 mode 0600 on red) and `TestAHandOverDoesNotFollowAFolderSwappedForALink` (any
  user) are the reviewer's probes as tests.
- Nit 1, no answer at the question (e0c372d2f): end of input or a read error is a "no"; the
  check refuses with the same steps as an explicit "n" (`TestNoAnswerAtThePromptPrintsTheSameStepsAsNo`).
- Nit 2, the startup check (6fb3e3074): `admittedWith` now also refuses to follow the admitted
  route for a healthy upgrade, not under maintenance, of another build than the one starting,
  where the gate plans afresh; the gate is unchanged (`TestAdmittedWithFollowsTheGatesOwnRules`).
- Nit 4 (44363091f): the `applyConfiguration` comment names the manual upgrade too.
- The peer read (71ef5175b): after repair and inspect, the read of the service's list and floor
  still opened each file by its full path, so a folder swapped for a link in between was
  followed (read only, and each file must be the service user's). It now opens the folder
  through the same no-follow check and reads with openat (`TestPeerReadRefusesAFolderSwappedForALink`),
  so "follows no link" holds for the whole peer check.
- The startup check, by behaviour (c90a7197c): the source build passes after the expiry while
  the upgrade is unfinished and is refused ("no authenticated upgrade route") once it finished;
  with the old rule it was accepted. The test's comment had said the source build always passes.

Round 7 mutants (overlays at c90a7197c; bridgerevocation ones as root and on macOS, the rest on
macOS): 21, 20 caught. Caught: b16 in its new form (the hand-over opening by path), the folder
opened without `O_NOFOLLOW`, the folder's owner unchecked, `ownState` opening by path, paths not
quoted, `chmod` in the read-only steps, links and pipes left out of the read-only steps, no
answer returned as an error, the three parts of the startup rule, and w02 again. r05 (`read` opening the file by path after
its own folder check instead of openat on that folder) survived the behaviour tests: no callback
runs between those two syscalls, and a deterministic swap needs a folder path production
refuses. The code uses openat; `TestPeerOpensFilesOnlyThroughItsCheckedFolder` pins that
`owner_unix.go` opens by path only in `folder()`, and catches r05 (round 8).

Container (Debian with systemd, a real `hikyo` user with its own group, throwaway keys; red
at f5c8366f9, green at b448bd1b8; later commits change tests and docs, apart from
7c51f6017, which moves two lines of `RunAutomaticUpgrade` into `applyConfiguration` without
changing behaviour): with a
terminal, `y` repaired the three files to `hikyo:hikyo` 0600 (the lock was 0640), logged
them and the upgrade completed; `n` printed the steps and stopped with the service running;
without a terminal it printed the steps and stopped, and after the printed `chown -h` the
upgrade completed. A root check record in the store's place was not touched and was named
to inspect by hand, while the floor and lock were repaired. The cases from round 4 (shared
folder, no folder, planted link, planted pipe, deleted floor) still pass. On red, every
leftover case refused, with or without a terminal.

Hosted CI: `scripts/ci/test-host-upgrade.sh` now also builds the `internal/bridgerevocation`
test binary and runs it as root in the same pinned Alpine container and limits, so the
root-only tests run in CI. The `hikyo upgrade` container cases still need the throwaway-key
fixture build and a local list server, as in `scripts/ci/test-host-upgrade-systemd.sh` plus a
fixture; they ran locally only.

Round 9, CodeRabbit C01 to C26 at 4c97e45ed (red and green logs and a per-item table in the
lane's round9 folder). Behaviour fixes, each red first: the upgrade policy variables stay out
of `runtime.env` and runOperator's overlay (C11); the production inertness rule applies to v1
bridges only (C13); later automatic-discovery errors join the stored cause (C05); the peer
refuses a service list or floor without owner read and write and a folder without owner write
and search, before the stop, with read-only steps (C08, C10); bridge pairs outside the route
no longer block it (C14); expiry is judged after the revocation lookup (C15); a genesis bridge
for another schema or migration set is no edge (C18). Scripts, each with a rehearsal case red
on the old script: the verifier refuses a legacy-signed stable endpoint (C25, #1680);
`revocation-list` takes the published list and refuses dropping an unexpired digest without
`--reauthorize` (C02); a staging path that is or holds TRUST is refused and revoke clears
staging only after its checks (C24); revoking the last bridges leaves no empty `bridges/`
(C26). Test-only and docs: C03, C04, C06, C07, C09, C12, C16, C17, C19 to C23, C01. Residuals:
two genesis bridges on one target and engine with different source schemas still count as a
duplicate pair in fresh planning (C18); the duplicate-retry clock re-read is covered by the
main re-check (C15); staging keeps the fixed `OUT.partial` name so a retry still clears it
(C24). Not run locally: the full batch and `scripts/ci/test-host-upgrade.sh`.

Round 10, review of 75fc8bc71 (S1 to S7, T1 to T3; logs, mutants and a per-item table in the
lane's round10 folder). Planning: a bridge from a release behind the installed one is skipped
in every mode before its pair is registered, because edges only move forward and resume and
rollback match from the journaled source (S1). Skipping it only in fresh planning let a
misbound behind bridge admit a route that resume then refused. A genesis bridge for another
schema is skipped before the pair check, which closes the round-9 C18 residual (S2). The
duplicate-pair retry keeps its clock re-read, which the main recheck does not cover: with two
unrevoked bridges on a pair, one lapsing during the lookup, it routes the survivor. A test now
asserts that and the retry's other outcomes (T1). Peer: a service lock without owner read is
refused (0640 and 0440 pass, S4), and the 0400 list or floor refusal no longer claims the file
could not be replaced (T3). `revocation-list` verifier: a statement counts as expired, and
sets the age floor, only when its bytes hash to its digest (S3). `PRIOR_LIST_DIR` is required,
with `none` only at `PRIOR_SEQUENCE` 0 (S5). The prior list's signature is checked when it is
bound to the pinned root (S6). Prior entries and `--reauthorize` arguments must be 64 hex
(T2). Accepted residuals: staging keeps the fixed `OUT.partial` name, so a run deletes
whatever is at that path (S7, a `shortcut:` comment in `recovery-bridge.sh`). A published
list bound to another root is taken unsigned with a `WARN` line, so a list whose
`trust_root_sha256` was also edited skips the signature check (S6, owner decision for rotated
roots; an explicit prior-root pin would close it). Not run locally: the full batch and
`scripts/ci/test-host-upgrade.sh`.

Round 10b (logs, mutants and a per-item table in the lane's round10b folder). S6, owner
decision A: the prior-root pin closes the residual above, and the `WARN` path is gone. The
prior list first gets the new list's shape checks. Without a pin it must be bound to the
pinned root and verify with the pinned key. A list from before a root rotation needs
`--prior-root` and a recovery key from the last pre-rotation commit (round 12 below adds
`--prior-root-file`). Hex and digit `case` classes in the
recovery-bridge scripts are spelled out, because bash 3.2 (macOS `/bin/sh`) under a UTF-8 locale
matches A to E in `a-f`. Other release scripts still use range classes (#1688). S1 condition: matching mode already measures "behind" from the
journaled original source. Every resume and rollback caller passes it, and the route digest
binds it, so no fix was needed. A new upgradebundle test (A to B bridge, then B to C, live,
lapsed and revoked) fails under a mutant that measures from the halted position: an `-overlay`
of `internal/upgradecompat/plan.go` that, in matching mode, measures "behind" from an injected
installed sequence (B or C) instead of the journaled source. The resume and rollback assertions
catch it. Changing that comparison from `<` to `<=` (round 12 review) instead drops the bridge
at admission, so the test fails before its halted-route assertions. The round 10 S1 mutants were
different again: no skip at all, and a skip in fresh plans only.

Round 12 (logs in the lane's round12 folder). The S6 pin binds the key to the old root: the
verifier takes that `root.json` as `--prior-root-file`, which must hash to `--prior-root`, and
the key must hash to the file's `recovery.sha256`. Before that, a list under the old root with
its revocation dropped and re-signed by another key passed when that key was pinned (the new
rehearsal case was not refused at 5bd39435c). Accepted residual: the pin trusts the commit
the operator picks; after a rotation caused by a compromised recovery key the old key's
signature proves nothing, so the runbook also has the operator compare the published list with
the `trust` release asset history.

Round 13 adds the gate-level counterpart: `TestBridgedRouteHaltedPastTheBridgeResumesFromItsRouteSource`
halts an A to B (bridge) to C route at hop 1 and resumes it to C with the journaled route
digest unchanged. It fails under the mutant that passes `current.Pending.Source` instead of
`current.Pending.RouteSource` to `routeSource` on the resume path of
`internal/upgradegate/gate.go` ("journaled route is not a valid route in the authenticated
graph"). The same mutant on the recovery path changes nothing, because a recovery operation's
`RouteSource` must equal its `Source` (`internal/store/upgrade/state.go`).

Round 14 removes the S7 residual after CodeRabbit kept C24 open (owner decision A). `reauthorize`
and `revoke` now stage in a run-unique `OUT.partial.XXXXXX` folder from `mktemp -d`, made after
the arguments and catalog checks (`reauthorize` still checks each statement's digest and
that it has a signature file after staging), and an `EXIT` trap removes only that folder when a run stops
early. No fixed path is removed, so the `guard_staging` check and its `shortcut:` comment are
gone: a fresh folder cannot be or hold the trust tree. The rehearsal keeps an unrelated folder,
and a copy of the trust tree used as TRUST, at `OUT.partial`, and checks both are untouched
after a successful `revoke` and `reauthorize`. It also checks that a refused run and a run whose
signing fails leave no staging folder. Under the old fixed-path `rm` the rehearsal fails.

Round 15 closes three older gaps the C24 fix-check review found (owner decision A). Both
commands now refuse a TRUST that holds a symlink (a `bridges` link let `revoke` delete outside
the tree) and an OUT whose resolved folder lies inside TRUST (the copy picked up its own
staging folder). Before the rename they recheck OUT, and after it they fail loudly if OUT
appeared meanwhile and the tree landed nested inside it; `sh` has no portable no-replace
rename, so the runbook states the single-operator limit. The rehearsal covers each case, the
race through a cosign wrapper that creates OUT while the run signs.

Round 16 closes the gaps the fix-check of Round 15 found (owner decision A). A `..` in TRUST or
OUT is refused, because `mkdir -p` could walk it past the folder the guard resolved, into
TRUST. Both `cd` calls in the guard ignore CDPATH, so a relative path resolves where the copy
reads it. A dangling link at OUT is refused up front instead of blamed on a race. The
rehearsal adds a `..` case for each path, relative paths under a misleading CDPATH, a
dangling OUT, and a fake `mv` that creates OUT just before the rename, so the nested-tree
failure is pinned on its own.

### Probe sources

Each file was added to its package as `zz_probe_r18_test.go` through `go test -overlay`, so
the tree stayed clean. A probe fails or prints `PROBE` lines to show today's behaviour. The
app probe must run with `HTTPS_PROXY=http://process-proxy.invalid:3128` set from outside,
because net/http reads the environment once.

<details><summary>internal/app (items 3, O2)</summary>

````go
//go:build darwin || linux

package app

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/bridgerevocation"
	"github.com/Hikyo-Org/hikyo/internal/config"
	"github.com/Hikyo-Org/hikyo/internal/configrollout"
	"github.com/Hikyo-Org/hikyo/internal/hostupgrade"
	trustfixture "github.com/Hikyo-Org/hikyo/internal/releasetrust/testfixture"
)

// captureFetcher records the address and the proxy the checker resolved, and reports whether one was built.
type captured struct {
	built          bool
	address, proxy string
}

func probeRevocation(t *testing.T, cfg *config.Config) (captured, error) {
	t.Helper()
	var got captured
	previous := newRevocationFetcher
	newRevocationFetcher = func(address string, proxy func(*http.Request) (*url.URL, error)) (bridgerevocation.Fetcher, error) {
		got.built, got.address = true, address
		request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://github.com/x.json", nil)
		if err != nil {
			return nil, err
		}
		resolved, err := proxy(request)
		if resolved != nil {
			got.proxy = resolved.String()
		}
		return unreachableFetcher{}, err
	}
	defer func() { newRevocationFetcher = previous }()
	_, err := bridgeRevocation(cfg)(t.Context(), trustfixture.New(t).Snapshot(t))
	return got, err
}

// Probe item 3: RunAutomaticUpgrade builds its configuration with these three lines
// (automatic_upgrade.go:247-249) for both of its callers, the `hikyo upgrade` command and the
// native security service. The host file names one proxy, the process environment another.
func TestProbeR18AutomaticUpgradeProxy(t *testing.T) {
	const process, hostFile = "http://process-proxy.invalid:3128", "http://host-proxy.invalid:3128"
	t.Setenv("HTTPS_PROXY", process) // net/http reads the environment once: the run sets it from outside too
	environment := map[string]string{"HIKYO_DB": "sqlite:/var/lib/hikyo/hikyo.db", "HTTPS_PROXY": hostFile, "HIKYO_UPGRADE_STATE_DIR": t.TempDir()}
	cfg, _, err := config.Load("upgrade", nil, func(key string) string { return environment[key] }, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("PROBE RevocationProxy set by the load: %v", cfg.Upgrade.RevocationProxy != nil)
	shared, err := probeRevocation(t, cfg)
	if err != nil {
		t.Fatal(err)
	}
	guard := nativeSecurityRevocationGuard(&nativeDriverHost{configuration: hostupgrade.Config{StateDirectory: t.TempDir()}, policy: environment})
	guarded, err := probeRevocation(t, guard)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("PROBE route check proxy=%q, guard proxy=%q, host file proxy=%q", shared.proxy, guarded.proxy, hostFile)
}

// Probe item O2: what an enrolled upgrade keeps of the revocation settings.
func TestProbeR18EnrolledUpgradeRevocationSettings(t *testing.T) {
	cfg := &config.Config{Upgrade: config.UpgradeConfiguration{StateDirectory: t.TempDir(), RevocationCheck: "off", RevocationURL: "https://mirror.example/r",
		RevocationProxy: &config.ProxySettings{HTTPS: "http://configured-proxy.invalid:3128"}}}
	t.Setenv("HTTPS_PROXY", "http://process-proxy.invalid:3128")
	before, err := probeRevocation(t, cfg)
	if err != nil {
		t.Fatal(err)
	}
	next := selectedUpgradeConfiguration(cfg, configrollout.UpgradeCustodySource{StateDirectory: t.TempDir()})
	after, err := probeRevocation(t, next)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("PROBE before: check=%q url=%q proxy=%v -> contacts the endpoint %v", cfg.Upgrade.RevocationCheck, cfg.Upgrade.RevocationURL, cfg.Upgrade.RevocationProxy != nil, before.built)
	t.Logf("PROBE after: check=%q url=%q proxy=%v -> contacts the endpoint %v at %q through %q", next.Upgrade.RevocationCheck, next.Upgrade.RevocationURL, next.Upgrade.RevocationProxy != nil, after.built, after.address, after.proxy)
}
````

</details>

<details><summary>internal/upgradegate (item O1; SQLite and HIKYO_TEST_POSTGRES_DSN)</summary>

````go
package upgradegate_test

import (
	"context"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/backupreceipt"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
	trustfixture "github.com/Hikyo-Org/hikyo/internal/releasetrust/testfixture"
	"github.com/Hikyo-Org/hikyo/internal/upgradegate"
)

// Probe item O1: the startup check on an upgrade that was admitted before its bridge expired,
// just before and just after not_after, next to what the gate itself does with the same request.
func TestProbeR18StartupCheckOnAnAdmittedExpiredBridge(t *testing.T) {
	for _, engine := range []releaseidentity.Engine{releaseidentity.SQLite, releaseidentity.Postgres} {
		t.Run(string(engine), func(t *testing.T) {
			notAfter := time.Now().Add(24 * time.Hour).UTC().Truncate(time.Second)
			x := newBridgedFixture(t, engine, notAfter)
			request := x.request
			request.Target, request.Evidence = x.b.Identity, backupreceipt.EvidenceMaterial{Receipt: x.receipt, Attestation: x.drill.Attestation, Signature: trustfixture.Sign(t, x.f.PrimarySigner, x.drill.Attestation)}
			request.Operator, request.Ciphertext = x.operator, x.pinned
			request.BridgeRevocation = func(context.Context, releasetrust.Snapshot) ([]releaseidentity.Digest, error) { return nil, nil }
			t.Logf("PROBE interrupt after prepare: %v", upgradegate.InterruptSignedGateFixtureAfterPrepare(t, request, x.b.Material.Compatibility))
			check := func(at time.Time) error {
				moved := request
				moved.Clock = func() time.Time { return at }
				return upgradegate.PreflightSignedGateProcessFixture(t, moved, x.b.Material.Compatibility, x.ciphertextPath)
			}
			t.Logf("PROBE startup check one second before not_after: %v", check(notAfter.Add(-time.Second)))
			t.Logf("PROBE startup check one second after not_after: %v", check(notAfter.Add(time.Second)))
			request.Clock = func() time.Time { return notAfter.Add(time.Second) }
			result, err := upgradegate.RunSignedGateProcessFixture(t, request, x.b.Material.Compatibility)
			t.Logf("PROBE gate itself after not_after: err=%v admitted=%v", err, result.Admission.Valid())
			t.Logf("PROBE startup check after the upgrade finished, expired: %v", check(notAfter.Add(time.Second)))
		})
	}
}
````

</details>

<details><summary>internal/bridgerevocation (items 5, 6, 7)</summary>

````go
package bridgerevocation_test

import (
	"bufio"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/bridgerevocation"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust/testfixture"
)

// Probe R18-5: a base URL with a query or fragment is accepted, and the suffixes land in the query.
func TestProbeR18BaseURLWithQueryOrFragment(t *testing.T) {
	for _, base := range []string{"https://r.example/r?channel=stable", "https://r.example/r?", "https://r.example/r#", "https://r.example/r#frag"} {
		if _, err := bridgerevocation.NewHTTPFetcherWithProxy(base, nil); err == nil {
			t.Errorf("PROBE accepted base %q", base)
		}
	}
	var mu sync.Mutex
	seen := []string{}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.URL.Path+" ? "+r.URL.RawQuery)
		mu.Unlock()
		_, _ = w.Write([]byte("{}"))
	}))
	defer server.Close()
	_, _, err := fetcherFor(t, server.URL+"/r?channel=stable", server).Fetch(t.Context())
	t.Logf("PROBE fetch with query base: err=%v requests=%q", err, seen)
}

// Probe R18-6: the list answers 200 and the signature 503.
func TestProbeR18SignatureUnavailableAfterAList(t *testing.T) {
	f := testfixture.New(t)
	snapshot := f.Snapshot(t)
	list, signature := signedList(t, f, 1)
	sigStatus := http.StatusOK
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".sigstore.json") {
			if sigStatus != http.StatusOK {
				w.WriteHeader(sigStatus)
				return
			}
			_, _ = w.Write(signature)
			return
		}
		_, _ = w.Write(list)
	}))
	defer server.Close()
	fetcher := fetcherFor(t, server.URL+"/r", server)
	// (a) no stored state.
	sigStatus = http.StatusServiceUnavailable
	empty := bridgerevocation.Checker{Mode: bridgerevocation.Online, Fetcher: fetcher, Directory: t.TempDir(), Now: func() time.Time { return testNow }}
	r, err := empty.Check(t.Context(), snapshot)
	t.Logf("PROBE no stored state, sig 503: outcome=%s seq=%d err=%v", r.Outcome, r.Sequence, err)
	if err == nil {
		t.Errorf("PROBE no stored state: a list with an unavailable signature fell back (outcome %s)", r.Outcome)
	}
	// (b) a usable stored list (sequence 1 stored first).
	sigStatus = http.StatusOK
	directory := t.TempDir()
	stored := bridgerevocation.Checker{Mode: bridgerevocation.Online, Fetcher: fetcher, Directory: directory, Now: func() time.Time { return testNow }}
	if _, err := stored.Check(t.Context(), snapshot); err != nil {
		t.Fatal(err)
	}
	sigStatus = http.StatusServiceUnavailable
	r, err = stored.Check(t.Context(), snapshot)
	t.Logf("PROBE usable stored list, sig 503: outcome=%s seq=%d err=%v", r.Outcome, r.Sequence, err)
	// (c) signature 404 with a usable stored list, for comparison.
	sigStatus = http.StatusNotFound
	r, err = stored.Check(t.Context(), snapshot)
	t.Logf("PROBE usable stored list, sig 404: outcome=%s seq=%d err=%v", r.Outcome, r.Sequence, err)
}

// Probe R18-7: how get classifies a malformed response, a proxy CONNECT 502, EOF before any
// reply and a refused connection.
func TestProbeR18TransportClassification(t *testing.T) {
	report := func(name string, err error) bool {
		chain := []string{}
		for e := err; e != nil; e = errors.Unwrap(e) {
			chain = append(chain, fmt.Sprintf("%T", e))
		}
		unreachable := errors.Is(err, bridgerevocation.ErrUnreachable)
		t.Logf("PROBE %s: unreachable=%v err=%v types=%v", name, unreachable, err, chain)
		return unreachable
	}
	malformed := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, buffered, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		_, _ = buffered.WriteString("NOT-HTTP garbage\r\n\r\n")
		_ = buffered.Flush()
		_ = conn.Close()
	}))
	defer malformed.Close()
	_, _, err := fetcherFor(t, malformed.URL+"/r", malformed).Fetch(t.Context())
	if report("malformed status line over TLS", err) {
		t.Errorf("PROBE a malformed HTTP response counts as unreachable")
	}

	closed := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			_ = conn.Close()
		}
	}))
	defer closed.Close()
	_, _, err = fetcherFor(t, closed.URL+"/r", closed).Fetch(t.Context())
	report("EOF before any reply (after TLS)", err)

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	_ = listener.Close()
	refused, err := bridgerevocation.NewHTTPFetcherWithProxy("https://"+address+"/r", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = refused.Fetch(t.Context())
	report("connection refused", err)

	proxy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()
	go func() {
		for {
			conn, err := proxy.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_, _ = http.ReadRequest(bufio.NewReader(conn))
				_, _ = conn.Write([]byte("HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\n\r\n"))
			}()
		}
	}()
	proxyURL, _ := url.Parse("http://" + proxy.Addr().String())
	viaProxy, err := bridgerevocation.NewHTTPFetcherWithProxy("https://revocations.invalid/r", http.ProxyURL(proxyURL))
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = viaProxy.Fetch(t.Context())
	report("proxy answers CONNECT with 502", err)
}
````

</details>

<details><summary>internal/bridgerevocation (items 8, 7)</summary>

````go
package bridgerevocation_test

import (
	"bufio"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/bridgerevocation"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust/testfixture"
)

// Probe R18-8: an unreadable store with a verified list available online.
func TestProbeR18UnreadableStoreOnline(t *testing.T) {
	for _, withFloor := range []bool{true, false} {
		f := testfixture.New(t)
		snapshot := f.Snapshot(t)
		directory := t.TempDir()
		fetcher := &scripted{}
		fetcher.list, fetcher.signature = signedList(t, f, 5)
		c := bridgerevocation.Checker{Mode: bridgerevocation.Online, Fetcher: fetcher, Directory: directory, Now: func() time.Time { return testNow }}
		if _, err := c.Check(t.Context(), snapshot); err != nil {
			t.Fatal(err)
		}
		store := filepath.Join(directory, "bridge-revocations-store.json")
		if err := os.Chmod(store, 0); err != nil {
			t.Fatal(err)
		}
		if !withFloor {
			if err := os.Remove(filepath.Join(directory, "bridge-revocations-floor.json")); err != nil {
				t.Fatal(err)
			}
		}
		_, err := c.Check(t.Context(), snapshot)
		t.Logf("PROBE unreadable store, floor=%v, verified list 5 online: err=%v", withFloor, err)
		if err := os.Chmod(store, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(store, []byte("junk"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err = c.Check(t.Context(), snapshot)
		t.Logf("PROBE unparseable store, floor=%v, verified list 5 online: err=%v", withFloor, err)
	}
}

// Probe R18-7 design: does GotFirstResponseByte separate an answer from a transport failure?
func TestProbeR18FirstResponseByte(t *testing.T) {
	run := func(name string, f bridgerevocation.HTTPFetcher) {
		got := false
		ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{GotFirstResponseByte: func() { got = true }})
		_, _, err := f.Fetch(ctx)
		t.Logf("PROBE first byte %s: got=%v err=%v", name, got, err)
	}
	malformed := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, b, err := w.(http.Hijacker).Hijack()
		if err == nil {
			_, _ = b.WriteString("NOT-HTTP garbage\r\n\r\n")
			_ = b.Flush()
			_ = conn.Close()
		}
	}))
	defer malformed.Close()
	run("malformed", fetcherFor(t, malformed.URL+"/r", malformed))
	eof := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
			_ = conn.Close()
		}
	}))
	defer eof.Close()
	run("EOF", fetcherFor(t, eof.URL+"/r", eof))
	proxy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()
	go func() {
		for {
			conn, err := proxy.Accept()
			if err != nil {
				return
			}
			_, _ = http.ReadRequest(bufio.NewReader(conn))
			_, _ = conn.Write([]byte("HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\n\r\n"))
			_ = conn.Close()
		}
	}()
	u, _ := url.Parse("http://" + proxy.Addr().String())
	via, err := bridgerevocation.NewHTTPFetcherWithProxy("https://revocations.invalid/r", http.ProxyURL(u))
	if err != nil {
		t.Fatal(err)
	}
	run("proxy CONNECT 502", via)
}
````

</details>

<details><summary>internal/upgradecompat (items 11 to 15)</summary>

````go
package upgradecompat_test

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust/testfixture"
	"github.com/Hikyo-Org/hikyo/internal/upgradecompat"
)

// addBoth declares a release for SQLite and PostgreSQL with the given sources per engine.
func addBoth(t *testing.T, f *testfixture.Fixture, seq int, mS, mP releaseidentity.MigrationManifest, sqlite, postgres []upgradecompat.SourceEdge) testfixture.SignedRelease {
	t.Helper()
	if sqlite == nil {
		sqlite = []upgradecompat.SourceEdge{}
	}
	if postgres == nil {
		postgres = []upgradecompat.SourceEdge{}
	}
	d := upgradecompat.Declaration{Schema: upgradecompat.Schema, Profile: releaseidentity.StableV1, Version: fmt.Sprintf("1.%d.0", seq), Sequence: uint64(seq), Commit: commit, Engines: []upgradecompat.EngineDeclaration{
		{Migrations: mS, SchemaSHA256: catalog(mS), Sources: sqlite},
		{Migrations: mP, SchemaSHA256: catalog(mP), Sources: postgres},
	}}
	return f.AddStable(t, d.Version, int64(seq), commit, testfixture.JSON(t, d))
}

func pgBridge(t *testing.T, f *testfixture.Fixture, a, b testfixture.SignedRelease, m releaseidentity.MigrationManifest, notAfter time.Time) releasetrust.BridgeMaterial {
	policy := releaseidentity.Hash(f.Pinned.Root)
	return f.AddBridge(t, releasetrust.BridgeStatement{Schema: releasetrust.BridgeSchemaV2, NotAfter: notAfter.UTC().Truncate(time.Second).Format(time.RFC3339), Source: a.Identity, Target: b.Identity, SourcePolicySHA256: policy, TargetPolicySHA256: policy, SourceMigrations: m, TargetMigrations: m, SourceSchemaSHA256: catalog(m), TargetSchemaSHA256: catalog(m), Mode: "maintenance"})
}

// Probe R18-11: two live PostgreSQL bridges on one pair refuse a SQLite plan that has an ordinary edge.
func TestProbeR18DuplicatePostgresPairRefusesASQLitePlan(t *testing.T) {
	f := testfixture.New(t)
	mS, mP := manifest(releaseidentity.SQLite, 1), manifest(releaseidentity.Postgres, 1)
	a := addBoth(t, f, 1, mS, mP, nil, nil)
	b := addBoth(t, f, 2, mS, mP, []upgradecompat.SourceEdge{edge(a, mS)}, nil)
	now := time.Now()
	raw1 := pgBridge(t, f, a, b, mP, now.Add(24*time.Hour))
	raw2 := pgBridge(t, f, a, b, mP, now.Add(48*time.Hour))
	snapshot := f.Snapshot(t)
	bridges := []releasetrust.VerifiedBridge{}
	for _, raw := range []releasetrust.BridgeMaterial{raw1, raw2} {
		bridge, err := releasetrust.VerifyBridge(snapshot, raw)
		if err != nil {
			t.Fatal(err)
		}
		bridges = append(bridges, bridge)
	}
	source := upgradecompat.InstalledSource{Identity: releaseidentity.Source{Release: a.Identity}, Migrations: mS, SchemaSHA256: catalog(mS)}
	plan, err := upgradecompat.PlanRouteAt(snapshot, source, b.Identity, nodes(t, snapshot, a, b), bridges, now, nil)
	t.Logf("PROBE SQLite plan with two live PG bridges on one pair: steps=%d err=%v duplicate=%v", len(plan.Steps()), err, errors.Is(err, upgradecompat.ErrDuplicateBridgePair))
	if err != nil {
		t.Errorf("PROBE the SQLite plan was refused: %v", err)
	}
}

// Probe R18-13: a retired PostgreSQL bridge turns a SQLite "no route" into the recovery-2 guidance.
func TestProbeR18RetiredPostgresBridgeNamesRotationForSQLite(t *testing.T) {
	f := testfixture.New(t)
	mS, mP := manifest(releaseidentity.SQLite, 1), manifest(releaseidentity.Postgres, 1)
	a := addBoth(t, f, 1, mS, mP, nil, nil)
	b := addBoth(t, f, 2, mS, mP, nil, nil) // no SQLite edge at all
	raw := pgBridge(t, f, a, b, mP, time.Now().Add(24*time.Hour))
	snapshot := f.Snapshot(t)
	sum := sha256.Sum256(f.Pinned.RecoveryPublicKey)
	undo := releasetrust.DenyBridgeSignerForTest(hex.EncodeToString(sum[:]))
	bridge, err := releasetrust.VerifyBridge(snapshot, raw)
	undo()
	if err != nil || !bridge.RetiredSigner() {
		t.Fatalf("retired fixture: %v %v", err, bridge.RetiredSigner())
	}
	source := upgradecompat.InstalledSource{Identity: releaseidentity.Source{Release: a.Identity}, Migrations: mS, SchemaSHA256: catalog(mS)}
	_, err = upgradecompat.PlanRouteAt(snapshot, source, b.Identity, nodes(t, snapshot, a, b), []releasetrust.VerifiedBridge{bridge}, time.Now(), nil)
	t.Logf("PROBE SQLite plan, retired PG bridge only: err=%v retired=%v", err, errors.Is(err, releasetrust.ErrRetiredBridgeSigner))
	if errors.Is(err, releasetrust.ErrRetiredBridgeSigner) {
		t.Errorf("PROBE a SQLite refusal names the recovery-2 rotation for a PostgreSQL bridge")
	}
}

// Probe R18-12: an expired bridge whose target is absent blocks matching an ordinary admitted route.
func TestProbeR18ExpiredBridgeWithAbsentTargetBlocksMatching(t *testing.T) {
	f := testfixture.New(t)
	m := manifest(releaseidentity.SQLite, 1)
	a := add(t, f, 1, m)
	b := add(t, f, 2, m)
	c := add(t, f, 3, m, edge(a, m))
	policy := releaseidentity.Hash(f.Pinned.Root)
	now := time.Now().UTC().Truncate(time.Second)
	raw := f.AddBridge(t, releasetrust.BridgeStatement{Schema: releasetrust.BridgeSchemaV2, NotAfter: now.Add(24 * time.Hour).Format(time.RFC3339), Source: a.Identity, Target: b.Identity, SourcePolicySHA256: policy, TargetPolicySHA256: policy, SourceMigrations: m, TargetMigrations: m, SourceSchemaSHA256: catalog(m), TargetSchemaSHA256: catalog(m), Mode: "maintenance"})
	snapshot := f.Snapshot(t)
	bridge, err := releasetrust.VerifyBridge(snapshot, raw)
	if err != nil {
		t.Fatal(err)
	}
	ns := nodes(t, snapshot, a, c) // b is absent from the bundle
	source := upgradecompat.InstalledSource{Identity: releaseidentity.Source{Release: a.Identity}, Migrations: m, SchemaSHA256: catalog(m)}
	admitted, err := upgradecompat.PlanRouteAt(snapshot, source, c.Identity, ns, []releasetrust.VerifiedBridge{bridge}, now.Add(48*time.Hour), nil)
	t.Logf("PROBE admission after expiry: steps=%d err=%v", len(admitted.Steps()), err)
	if err != nil {
		t.Fatal(err)
	}
	live, liveErr := upgradecompat.PlanRouteAt(snapshot, source, c.Identity, ns, []releasetrust.VerifiedBridge{bridge}, now, nil)
	t.Logf("PROBE admission while live: steps=%d err=%v", len(live.Steps()), liveErr)
	_, err = upgradecompat.PlanRouteMatching(snapshot, source, c.Identity, ns, []releasetrust.VerifiedBridge{bridge}, nil, admitted.Digest())
	t.Logf("PROBE matching the admitted ordinary route: err=%v", err)
	if err != nil {
		t.Errorf("PROBE the admitted route does not match: %v", err)
	}
}

// layered builds a, then `layers` layers of two releases each fully connected to the previous
// layer, then the target. toTarget connects the last layer to the target; the direct edge from
// a is declared last, so it is last in a's adjacency.
func layered(t *testing.T, layers int, toTarget bool) (releasetrust.Snapshot, upgradecompat.InstalledSource, releaseidentity.Identity, []upgradecompat.VerifiedNode) {
	f := testfixture.New(t)
	m := manifest(releaseidentity.SQLite, 1)
	a := add(t, f, 1, m)
	all := []testfixture.SignedRelease{a}
	previous := []testfixture.SignedRelease{a}
	seq := 2
	for range layers {
		layer := []testfixture.SignedRelease{}
		for range 2 {
			sources := []upgradecompat.SourceEdge{}
			for _, p := range previous {
				sources = append(sources, edge(p, m))
			}
			layer = append(layer, add(t, f, seq, m, sources...))
			seq++
		}
		all = append(all, layer...)
		previous = layer
	}
	sources := []upgradecompat.SourceEdge{}
	if toTarget {
		for _, p := range previous {
			sources = append(sources, edge(p, m))
		}
	}
	sources = append(sources, edge(a, m))
	target := add(t, f, seq, m, sources...)
	all = append(all, target)
	snapshot := f.Snapshot(t)
	source := upgradecompat.InstalledSource{Identity: releaseidentity.Source{Release: a.Identity}, Migrations: m, SchemaSHA256: catalog(m)}
	return snapshot, source, target.Identity, nodes(t, snapshot, all...)
}

// Probe R18-15: admission's direct route is not matched once 2^15 other completed paths precede it.
func TestProbeR18MatchingMissesAnAdmittedDirectRoute(t *testing.T) {
	snapshot, source, target, ns := layered(t, 15, true)
	admitted, err := upgradecompat.PlanRoute(snapshot, source, target, ns, nil)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	_, err = upgradecompat.PlanRouteMatching(snapshot, source, target, ns, nil, nil, admitted.Digest())
	t.Logf("PROBE nodes=%d admitted steps=%d; matching err=%v after %s", len(ns), len(admitted.Steps()), err, time.Since(start))
	if err != nil {
		t.Errorf("PROBE matching refused the admitted direct route: %v", err)
	}
}

// Probe R18-14: dead-end layers (no path to the target through them) are walked without counting.
func TestProbeR18MatchingWorkGrowsWithDeadEndLayers(t *testing.T) {
	for _, layers := range []int{12, 14, 16, 18} {
		snapshot, source, target, ns := layered(t, layers, false)
		admitted, err := upgradecompat.PlanRoute(snapshot, source, target, ns, nil)
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		_, err = upgradecompat.PlanRouteMatching(snapshot, source, target, ns, nil, nil, admitted.Digest())
		t.Logf("PROBE dead-end layers=%d nodes=%d: matching err=%v after %s", layers, len(ns), err, time.Since(start))
	}
}
````

</details>

<details><summary>stricter-only proof, internal/bridgerevocation</summary>

````go
package bridgerevocation_test

import (
	"bufio"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/bridgerevocation"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust/testfixture"
)

// TestDiffR18 writes one line per input: the input, then refused or the accepted outcome.
// Run against the old and the new bridgerevocation.go, the two tables are compared line by line.
func TestDiffR18(t *testing.T) {
	var lines []string
	note := func(input string, result bridgerevocation.Result, err error) {
		outcome := "REFUSED"
		if err == nil {
			outcome = fmt.Sprintf("ACCEPTED %s sequence %d revoked %d", result.Outcome, result.Sequence, len(result.Revoked))
		}
		lines = append(lines, input+"\t"+outcome)
	}
	f := testfixture.New(t)
	snapshot := f.Snapshot(t)
	bridge := releaseidentity.Hash([]byte("bridge"))
	seedList, seedSignature := signedList(t, f, 1, bridge)
	goodList, goodSignature := signedList(t, f, 2, bridge)
	oldList, oldSignature := signedListAt(t, f, testNow.Add(-240*time.Hour), 2, bridge)
	_ = oldSignature
	hold := make(chan struct{})
	defer close(hold)
	plain := func(status int, body []byte) func(net.Conn) {
		return func(conn net.Conn) {
			fmt.Fprintf(conn, "HTTP/1.1 %d X\r\nContent-Length: %d\r\nConnection: close\r\n\r\n", status, len(body))
			_, _ = conn.Write(body)
		}
	}
	raw := func(s string) func(net.Conn) { return func(conn net.Conn) { _, _ = conn.Write([]byte(s)) } }
	stall := func(s string) func(net.Conn) {
		return func(conn net.Conn) { _, _ = conn.Write([]byte(s)); <-hold }
	}
	closed, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_ = closed.Close()
	faults := map[string]func(net.Conn){
		"not HTTP": raw("garbage\r\n\r\n"), "one byte": raw("H"), "status line only": raw("HTTP/1.1 200 OK\r\n"), "bad status": raw("HTTP/1.1 abc OK\r\n\r\n"),
		"HTTP/9.9": raw("HTTP/9.9 200 OK\r\n\r\n"), "bad header": raw("HTTP/1.1 200 OK\r\nno colon\r\n\r\n"), "header cut": raw("HTTP/1.1 200 OK\r\nConte"),
		"bad length": raw("HTTP/1.1 200 OK\r\nContent-Length: -5\r\n\r\n"), "bad chunk": raw("HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\nzz\r\n"),
		"bad transfer coding": raw("HTTP/1.1 200 OK\r\nTransfer-Encoding: odd\r\n\r\n"), "100 then EOF": raw("HTTP/1.1 100 Continue\r\n\r\n"), "103 then EOF": raw("HTTP/1.1 103 Early Hints\r\n\r\n"),
		"body cut": raw("HTTP/1.1 200 OK\r\nContent-Length: 100\r\n\r\n{"), "EOF": raw(""), "stall": stall(""), "stall one byte": stall("H"), "stall in headers": stall("HTTP/1.1 200 OK\r\n"),
		"stall in body": stall("HTTP/1.1 200 OK\r\nContent-Length: 100\r\n\r\n{"), "redirect bad location": raw("HTTP/1.1 302 X\r\nLocation: https://%zz/\r\nContent-Length: 0\r\n\r\n"),
		"redirect no location": raw("HTTP/1.1 302 X\r\nContent-Length: 0\r\n\r\n"), "redirect to a closed port": raw("HTTP/1.1 302 X\r\nLocation: https://" + closed.Addr().String() + "/\r\nContent-Length: 0\r\n\r\n"),
		"redirect to http": raw("HTTP/1.1 302 X\r\nLocation: http://" + closed.Addr().String() + "/\r\nContent-Length: 0\r\n\r\n"), "redirect loop": raw("HTTP/1.1 302 X\r\nLocation: /loop.json\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"),
		"reset": func(conn net.Conn) {
			if tc, ok := conn.(*tls.Conn); ok {
				if tcp, ok := tc.NetConn().(*net.TCPConn); ok {
					_ = tcp.SetLinger(0)
					_ = tcp.Close()
				}
			}
		},
		"large": plain(200, []byte(strings.Repeat("x", 70<<10))), "empty": plain(200, nil), "braces": plain(200, []byte("{}")),
	}
	for _, status := range []int{201, 204, 304, 400, 401, 403, 404, 407, 408, 410, 425, 429, 500, 501, 502, 503, 504, 507, 520, 599} {
		faults[fmt.Sprint("status ", status)] = plain(status, nil)
	}
	lists, signatures := map[string]func(net.Conn){"good": plain(200, goodList), "stale": plain(200, oldList), "old seed": plain(200, seedList)}, map[string]func(net.Conn){"good": plain(200, goodSignature), "stale": plain(200, oldSignature), "old seed": plain(200, seedSignature)}
	for name, fault := range faults {
		lists[name], signatures[name] = fault, fault
	}
	run := func(input string, list, signature func(net.Conn)) {
		var fetchers []bridgerevocation.HTTPFetcher
		for _, redirected := range []bool{false, true} {
			certificate := httptest.NewTLSServer(http.NotFoundHandler())
			listener, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: certificate.TLS.Certificates, MinVersion: tls.VersionTLS12})
			if err != nil {
				t.Fatal(err)
			}
			defer certificate.Close()
			defer func() { _ = listener.Close() }()
			go func() {
				for {
					conn, err := listener.Accept()
					if err != nil {
						return
					}
					go func() {
						defer func() { _ = conn.Close() }()
						request, err := http.ReadRequest(bufio.NewReader(conn))
						if err != nil {
							return
						}
						if redirected && !strings.HasPrefix(request.URL.Path, "/moved") {
							fmt.Fprintf(conn, "HTTP/1.1 302 X\r\nLocation: /moved%s\r\nContent-Length: 0\r\nConnection: close\r\n\r\n", request.URL.Path)
						} else if strings.HasSuffix(request.URL.Path, ".sigstore.json") {
							signature(conn)
						} else {
							list(conn)
						}
					}()
				}
			}()
			fetcher := fetcherFor(t, "https://"+listener.Addr().String()+"/r", certificate)
			fetcher.Client.CheckRedirect = nil
			fetcher.Client.Timeout = 1500 * time.Millisecond
			fetchers = append(fetchers, fetcher)
		}
		for i, fetcher := range fetchers {
			for _, seeded := range []bool{false, true} {
				checker := bridgerevocation.Checker{Mode: bridgerevocation.Online, Directory: t.TempDir(), Now: func() time.Time { return testNow }}
				if seeded {
					checker.Fetcher = fetchFunc(func() ([]byte, []byte, error) { return seedList, seedSignature, nil })
					if _, err := checker.Check(t.Context(), snapshot); err != nil {
						t.Fatal(err)
					}
				}
				checker.Fetcher = fetcher
				result, err := checker.Check(t.Context(), snapshot)
				note(fmt.Sprintf("%s, redirected %v, stored list %v", input, i == 1, seeded), result, err)
			}
		}
	}
	for name, list := range lists {
		run("list "+name+", signature good", list, signatures["good"])
	}
	for name, signature := range signatures {
		run("list good, signature "+name, lists["good"], signature)
	}
	run("list stale, signature stale", lists["stale"], signatures["stale"])
	run("list old seed, signature old seed", lists["old seed"], signatures["old seed"])
	for name, reply := range map[string]string{"502": "HTTP/1.1 502 X\r\n\r\n", "403": "HTTP/1.1 403 X\r\n\r\n", "407": "HTTP/1.1 407 X\r\n\r\n", "garbage": "garbage\r\n\r\n", "EOF": "", "header cut": "HTTP/1.1 200 OK\r\nCon", "200 then EOF": "HTTP/1.1 200 OK\r\n\r\n"} {
		listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			for {
				conn, err := listener.Accept()
				if err != nil {
					return
				}
				_, _ = http.ReadRequest(bufio.NewReader(conn))
				_, _ = conn.Write([]byte(reply))
				_ = conn.Close()
			}
		}()
		fetcher, err := bridgerevocation.NewHTTPFetcherWithProxy("https://revocations.example/r", http.ProxyURL(&url.URL{Scheme: "http", Host: listener.Addr().String()}))
		if err != nil {
			t.Fatal(err)
		}
		result, err := (bridgerevocation.Checker{Mode: bridgerevocation.Online, Fetcher: fetcher, Directory: t.TempDir(), Now: func() time.Time { return testNow }}).Check(t.Context(), snapshot)
		note("proxy CONNECT reply "+name, result, err)
		_ = listener.Close()
	}
	for _, scheme := range []string{"https://", "http://", "HTTPS://", "", "ftp://", "//"} {
		for _, host := range []string{"hikyo.dev", "hikyo.dev:8443", "user:pw@hikyo.dev", "", "[::1]", "a b"} {
			for _, path := range []string{"", "/", "/r", "/r/", "/r%3Fx", "/r%23x", "/r?x=1", "/r?", "/r#", "/r#x", "/r?x#y", "?x", "#", "/%zz", "/r;x", "/r&x=1"} {
				_, err := bridgerevocation.NewHTTPFetcher(scheme + host + path)
				outcome := "REFUSED"
				if err == nil {
					outcome = "ACCEPTED"
				}
				lines = append(lines, "base URL "+scheme+host+path+"\t"+outcome)
			}
		}
	}
	sort.Strings(lines)
	if err := os.WriteFile(os.Getenv("DIFF_OUT"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Logf("%d inputs", len(lines))
}
````

</details>

<details><summary>stricter-only proof, internal/upgradecompat</summary>

````go
package upgradecompat_test

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust"
	"github.com/Hikyo-Org/hikyo/internal/releasetrust/testfixture"
	"github.com/Hikyo-Org/hikyo/internal/upgradecompat"
)

// TestDiffR18Plan writes, for every combination, the planner's answer (route digest or the refusal
// without the retired-signer part) and, apart, whether the refusal named the retired signer.
func TestDiffR18Plan(t *testing.T) {
	var lines []string
	kinds := []string{"none", "live", "retired", "expired", "revoked", "retired and expired", "two live"}
	for _, engine := range []releaseidentity.Engine{releaseidentity.SQLite, releaseidentity.Postgres} {
		for _, sqliteKind := range kinds {
			for _, postgresKind := range kinds {
				for _, ordinary := range []bool{false, true} {
					f := testfixture.New(t)
					ms := map[releaseidentity.Engine]releaseidentity.MigrationManifest{releaseidentity.SQLite: manifest(releaseidentity.SQLite, 1), releaseidentity.Postgres: manifest(releaseidentity.Postgres, 1)}
					release := func(sequence int, from *testfixture.SignedRelease) testfixture.SignedRelease {
						d := upgradecompat.Declaration{Schema: upgradecompat.Schema, Profile: releaseidentity.StableV1, Version: fmt.Sprintf("1.%d.0", sequence), Sequence: uint64(sequence), Commit: commit}
						for _, e := range []releaseidentity.Engine{releaseidentity.SQLite, releaseidentity.Postgres} {
							sources := []upgradecompat.SourceEdge{}
							if from != nil {
								sources = append(sources, edge(*from, ms[e]))
							}
							d.Engines = append(d.Engines, upgradecompat.EngineDeclaration{Migrations: ms[e], SchemaSHA256: catalog(ms[e]), Sources: sources})
						}
						return f.AddStable(t, d.Version, int64(sequence), commit, testfixture.JSON(t, d))
					}
					a := release(1, nil)
					var from *testfixture.SignedRelease
					if ordinary {
						from = &a
					}
					b := release(2, from)
					now := time.Now().UTC().Truncate(time.Second)
					policy := releaseidentity.Hash(f.Pinned.Root)
					type entry struct {
						raw     releasetrust.BridgeMaterial
						retired bool
					}
					var entries []entry
					revoked := []releaseidentity.Digest{}
					for e, kind := range map[releaseidentity.Engine]string{releaseidentity.SQLite: sqliteKind, releaseidentity.Postgres: postgresKind} {
						hours := []int{24}
						if kind == "none" {
							hours = nil
						} else if kind == "two live" {
							hours = []int{24, 48}
						}
						for _, h := range hours {
							m := ms[e]
							raw := f.AddBridge(t, releasetrust.BridgeStatement{Schema: releasetrust.BridgeSchemaV2, NotAfter: now.Add(time.Duration(h) * time.Hour).Format(time.RFC3339), Source: a.Identity, Target: b.Identity, SourcePolicySHA256: policy, TargetPolicySHA256: policy, SourceMigrations: m, TargetMigrations: m, SourceSchemaSHA256: catalog(m), TargetSchemaSHA256: catalog(m), Mode: "maintenance"})
							entries = append(entries, entry{raw, strings.HasPrefix(kind, "retired")})
							if kind == "revoked" {
								revoked = append(revoked, releaseidentity.Hash(raw.Statement))
							}
						}
					}
					at := now
					if strings.HasSuffix(sqliteKind, "expired") || strings.HasSuffix(postgresKind, "expired") {
						at = now.Add(72 * time.Hour) // expiry is judged by the clock, so it applies to both
					}
					snapshot := f.Snapshot(t)
					bridges := []releasetrust.VerifiedBridge{}
					for _, e := range entries {
						undo := func() {}
						if e.retired {
							sum := sha256.Sum256(f.Pinned.RecoveryPublicKey)
							undo = releasetrust.DenyBridgeSignerForTest(hex.EncodeToString(sum[:]))
						}
						bridge, err := releasetrust.VerifyBridge(snapshot, e.raw)
						undo()
						if err != nil {
							t.Fatal(err)
						}
						bridges = append(bridges, bridge)
					}
					source := upgradecompat.InstalledSource{Identity: releaseidentity.Source{Release: a.Identity}, Migrations: ms[engine], SchemaSHA256: catalog(ms[engine])}
					ns := nodes(t, snapshot, a, b)
					describe := func(plan upgradecompat.Plan, err error) (string, bool) {
						if err == nil {
							used := 0
							for _, step := range plan.Steps() {
								if step.BridgeSHA256 != "" {
									used++
								}
							}
							return fmt.Sprintf("ROUTE steps %d bridges %d attested %v", len(plan.Steps()), used, plan.RequiresOperatorAttestation()), false
						}
						retired := errors.Is(err, releasetrust.ErrRetiredBridgeSigner)
						return "REFUSED " + strings.TrimSuffix(err.Error(), ": "+releasetrust.ErrRetiredBridgeSigner.Error()), retired
					}
					input := fmt.Sprintf("installed %s, sqlite bridge %s, postgres bridge %s, ordinary edge %v", engine, sqliteKind, postgresKind, ordinary)
					plan, err := upgradecompat.PlanRouteAt(snapshot, source, b.Identity, ns, bridges, at, revoked)
					answer, retired := describe(plan, err)
					lines = append(lines, fmt.Sprintf("admit: %s\t%s\t%v", input, answer, retired))
					if err == nil {
						matched, err := upgradecompat.PlanRouteMatching(snapshot, source, b.Identity, ns, bridges, revoked, plan.Digest())
						answer, retired := describe(matched, err)
						lines = append(lines, fmt.Sprintf("match: %s\t%s same %v\t%v", input, answer, matched.Digest() == plan.Digest(), retired))
					}
				}
			}
		}
	}
	slices.Sort(lines)
	if err := os.WriteFile(os.Getenv("DIFF_OUT"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Logf("%d inputs", len(lines))
}
````

</details>

<details><summary>stricter-only proof, comparison</summary>

````python
import sys,collections
R=sys.argv[1]
def load(n):
    d=collections.OrderedDict()
    for l in open(f'{R}/{n}'):
        p=l.rstrip('\n').split('\t'); assert p[0] not in d or d[p[0]]==p[1:],p; d[p[0]]=p[1:]
    return d
for k in ('br','uc'):
    o,n=load(f'diff-{k}-old.tsv'),load(f'diff-{k}-new.tsv')
    print(k,'inputs',len(o),len(n),'same set',set(o)==set(n))
    changed={i:(o[i],n[i]) for i in o if o[i]!=n[i]}
    cat=collections.Counter((' '.join(a)[:48],' '.join(b)[:48]) if k=='br' else ('retired named '+a[1],'retired named '+b[1]) for a,b in changed.values())
    print(' changed',len(changed)); [print('  ',c,v) for c,v in cat.items()]
    loosened=[i for i,(a,b) in changed.items() if a[0].startswith('REFUSED') and not b[0].startswith('REFUSED')]
    print(' old refused -> new accepted:',len(loosened),loosened[:5])
    other=[i for i,(a,b) in changed.items() if a[0].startswith('ACCEPTED') and b[0].startswith('ACCEPTED')]
    print(' accepted with another outcome:',len(other),other[:5])
    if k=='uc':
        print(' answer (route or refusal text) differs:',sum(a[0]!=b[0] for a,b in changed.values()))
        print(' old refused',sum(v[0].startswith('REFUSED') for v in o.values()))
        gained=[i for i,(a,b) in changed.items() if a[1]=='false' and b[1]=='true']; print(' newly named',len(gained))
        for i in list(changed)[:30]:
            if not i.startswith('admit: installed sqlite'): continue
            print('   ',i)
    else:
        print(' old accepted',sum(v[0].startswith('ACC') for v in o.values()),'new accepted',sum(v[0].startswith('ACC') for v in n.values()))
        names=sorted({i.split(', redirected')[0] for i in changed}); print('\n'.join('    '+x for x in names))
````

</details>

<details><summary>overlays of the probes and of m8-early and m9-nowrite (at 558649159)</summary>

````python
import json, os, sys
R, ROOT = sys.argv[1], sys.argv[2]
br = ROOT + '/internal/bridgerevocation'
uc = ROOT + '/internal/upgradecompat'
def ov(name, replace):
    os.makedirs(f'{R}/ov/{name}', exist_ok=True)
    json.dump({'Replace': replace}, open(f'{R}/ov/{name}/overlay.json', 'w'))
ov('probe-br', {br + '/zz_probe_r18_test.go': R + '/probe/br_probe_test.go'})
ov('probe-uc', {uc + '/zz_probe_r18_test.go': R + '/probe/uc_probe_test.go'})
src = open(br + '/bridgerevocation.go').read()
def mut(name, old, new):
    assert src.count(old) == 1, name
    os.makedirs(f'{R}/ov/{name}', exist_ok=True)
    open(f'{R}/ov/{name}/bridgerevocation.go', 'w').write(src.replace(old, new))
    ov(name, {br + '/bridgerevocation.go': f'{R}/ov/{name}/bridgerevocation.go'})
# R18-8: Check fails before Fetch.
mut('m8-early', '\tusable := st.have && st.unusable == nil\n', '\tif c.Mode == Online {\n\t\treturn Result{}, errors.New("probe: early failure before Fetch")\n\t}\n\tusable := st.have && st.unusable == nil\n')
# R18-9: raiseFloor ignores a failed floor write.
mut('m9-nowrite', '\treturn writeAtomic(filepath.Join(c.Directory, floorFile), raw)\n', '\t_ = writeAtomic(filepath.Join(c.Directory, floorFile), raw)\n\treturn nil\n')
print('ok')
ov('probe-app', {ROOT + '/internal/app/zz_probe_r18_test.go': R + '/probe/app_probe_test.go'})
ov('probe-gate', {ROOT + '/internal/upgradegate/zz_probe_r18_test.go': R + '/probe/gate_probe_test.go'})
````

</details>

<details><summary>overlays of the new-code mutants</summary>

````python
import json, os, sys
R, ROOT = sys.argv[1], sys.argv[2]
BR='internal/bridgerevocation/bridgerevocation.go'; UC='internal/upgradecompat/plan.go'
def mut(name, rel, old, new):
    s=open(f'{ROOT}/{rel}').read(); assert s.count(old)==1,(name,s.count(old))
    d=f'{R}/ov/{name}'; os.makedirs(d,exist_ok=True)
    out=f'{d}/{os.path.basename(rel)}'; open(out,'w').write(s.replace(old,new))
    json.dump({'Replace':{f'{ROOT}/{rel}':out}},open(f'{d}/overlay.json','w'))
mut('n5-any',BR,' || strings.ContainsAny(base, "?#")','')
mut('n5-query-only',BR,'strings.ContainsAny(base, "?#")','parsed.RawQuery != ""')
mut('n5-parsed',BR,'strings.ContainsAny(base, "?#")','(parsed.RawQuery != "" || parsed.Fragment != "")')
mut('n6-wrap',BR,'errors.New("the revocation list was served without its signature: " + err.Error())','fmt.Errorf("the revocation list was served without its signature: %w", err)')
mut('n7-noanswered',BR,'(!answered.Load() || timedOut(err))','(true || answered.Load())')
mut('n7-noreset',BR,'GetConn:              func(string) { answered.Store(false) },','')
mut('n7-notimeout',BR,'(!answered.Load() || timedOut(err))','!answered.Load()')
mut('n7-nevernet',BR,'!answered.Load() || timedOut(err)','timedOut(err)')
mut('n13-noengine',UC,'if statement.SourceMigrations.Engine == engine {\n\t\t\t\tretiredSkipped','if true {\n\t\t\t\tretiredSkipped')
mut('n13-inverted',UC,'if statement.SourceMigrations.Engine == engine {\n\t\t\t\tretiredSkipped','if statement.SourceMigrations.Engine != engine {\n\t\t\t\tretiredSkipped')
mut('n8-allmodes',BR,'\tusable := st.have && st.unusable == nil\n','\tif true {\n\t\treturn Result{}, errors.New("probe: early failure")\n\t}\n\tusable := st.have && st.unusable == nil\n')
````

</details>

<details><summary>items 1 and 2: target check and legacy conversion, throwaway key</summary>

````sh
set -u
export PATH=/usr/local/go/bin:/run/current-system/sw/bin:$PATH COSIGN_PASSWORD=
W=$(mktemp -d); trap 'rm -rf "$W"' EXIT
for TARGET in 1.0.0 1.1.0; do
  git show "v${TARGET}:release/trust/root.json" | jq -e '.recovery.id == "recovery-2"'; echo "v$TARGET key check exit=$?"
done
(cd $W && cosign generate-key-pair >/dev/null 2>&1); echo keygen=$?
mkdir $W/legacy
for d in release/trust/bridges/*/; do cp "${d}statement.json" "$W/legacy/$(basename $d).json"; done
for f in $W/legacy/*.json; do [ "$(shasum -a 256 $f | cut -d' ' -f1)" = "$(basename $f .json)" ] || echo BADNAME; done
scripts/release/recovery-bridge.sh sign $W/cosign.key $W/legacy; echo "flat layout sign exit=$?"
WORK=$W
for f in "$WORK"/legacy/*.json; do
  d="$WORK/legacy-statements/$(basename "$f" .json)"
  mkdir -p "$d" && cp "$f" "$d/statement.json"
done
scripts/release/recovery-bridge.sh sign "$W/cosign.key" "$WORK/legacy-statements" 2>/dev/null; echo "documented layout sign exit=$?"
n=0; for f in $W/legacy/*.json; do cmp $f $W/legacy-statements/$(basename $f .json)/statement.json && n=$((n+1)); done; echo "unchanged bytes: $n"
scripts/release/recovery-bridge.sh reauthorize $W/cosign.key release/trust $W/legacy-statements $W/new 2>/dev/null; echo "documented layout reauthorize exit=$?"
````

</details>

## Remaining work

- Owner decision (#1561): the legacy nightly bridge now carries a signed `not_after`
  (schema `legacy-nightly-bridge/v2`, at most 30 days; the expiry-free v1 verifies as an
  always-expired bridge that counts in the inventory and never routes), and
  a 404 for the revocation list counts as no answer (route plans with a warning, expiry
  is the limit). The two legacy v1 statements in the committed catalog
  (`release/trust/BRIDGES.md`) therefore plan no route until the owner re-signs v2
  statements offline (`scripts/release/nightly legacy-bridges --not-after ...`) and
  catalogues them. The v1 digests are policy-listed, so they cannot leave the catalog
  without a policy rotation, which is an owner tidy-up and not a merge blocker: the
  runtime loads them as expired, so they stay inert and every bundle still loads. Agents
  never sign or publish this. The rehearsal does not yet exercise a legacy statement.
- Revocation state (#1561 review): the accepted list and signature are one file
  (`bridge-revocations-store.json`, fsync plus one rename); unusable stored state refuses
  bridge routes under off and with an unreachable endpoint. Online, a verified list of any
  age at or above this trust root's readable floor (with the floor's digest at its
  sequence) replaces it automatically (owner decision, option A); otherwise the operator
  removes the named files (runbook and `manual-upgrades.md`; a rollback is never blocked).
  The floor file keeps one record per trust root, so a run under another root never lowers
  or rebinds this root's floor. The
  native security maintenance service reads the revocation policy from the host's
  `hikyo.env`, proxy variables included, and `hikyo upgrade` takes its proxy from there too.
  The fetcher honors the proxy environment.

- Bridge for v1.0.0 (option B): tooling, independent verifier, rehearsal and
  ceremony runbook are in the bridge PR (`docs/operations/recovery-bridge-ceremony.md`).
  Owner-only prerequisite, in order, before any bridge can be used (not a merge blocker,
  agents do none of it): (1) rotate the root to `recovery-2`; (2) sign the legacy-nightly
  v2 and recovery-bridge statements with `recovery-2`; (3) publish the trust asset. Until
  then the code refuses to route any bridge under the `recovery-1` root and says so
  (runbook section "Owner prerequisite: rotate to recovery-2"); load and security rollback are unaffected, resume is refused too.
  The ceremony itself (owner, #1560) is not done. The owner chose
  `recovery-2` as the signing key (ADR R2). Open: a real-signature database upgrade
  with operator attestation, and restore through `VerifyEmbeddedUpgradeSource` are untested.
- No supported command writes a stable release edge; it is still authored by
  hand (documented in `docs/operations/upgrade-artifacts.md`).
- PostgreSQL 17 fails first migrate with `upgrade: corrupt control state`
  (supported versions are undocumented): [#1524](https://github.com/Hikyo-Org/Hikyo/issues/1524).
- The actual v1.1.0 → next-release upgrade on a running binary can only be
  shown once a signed next release exists.
