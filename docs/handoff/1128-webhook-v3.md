# Handoff: encrypted webhook protocol 3 and protocol 1 deprecation (#1128, DEC-25)

## Result

- Protocol 3: a pre-shared key layer over the unchanged protocol 2 message, with
  an HMAC on acknowledgements ([spec section 12](../spec/encrypted-webhook.md#12-protocol-version-3-pre-shared-key-layer),
  [runbook](../operations/encrypted-webhook-v3-migration.md)).
- Sender registry `psk_file`; reference receiver `psks`,
  `allow_earlier_protocols` and `psk-keygen`.
- Protocol 1 deprecation: migration 00100 records new versus existing install;
  new installs refuse protocol 1 targets; existing ones warn and get the
  `encrypted-webhook-protocol-1` diagnostic.
- `internal/crypto/webhookenvelope` joined the cryptographic primitive
  allowlist in `internal/boundary`.

## Evidence

Local, 2026-12-04, SQLite and PostgreSQL where the test covers both:

- Passed: `internal/boundary`, `service`, `store/...`, `upgradegate/...`,
  `buildcompat`, `config`, `crypto/webhookenvelope` (published vectors),
  `adapter/encryptedwebhook`, `encryptedreceiver`, the receiver example, and the
  `internal/isolation` subset `InstallProfile|BackupRestoreDrill|EncryptedWebhook|SealedWebhook|Diagnostic`.
- `internal/lint` failed on the new boot read, then passed after the fix.
- `internal/app`: the full run had one failure,
  `TestSchedulerHAThreeNodesOnePostgres` (lease not live; the test drives the
  scheduler directly and this change does not edit it). One rerun with the
  PostgreSQL DSN set, together with the webhook and protocol 1 tests, passed.
  The cause was not diagnosed; host load is an unverified guess. The full
  package was not rerun after the lint fix.
- `scripts/ci/fast-feedback.sh --working-tree` passed under Node 26.12.1.
- Not run: the rest of `internal/isolation`, `-race`, web checks, hosted CI.

Cross-provider review is SKIPPED by owner instruction (2026-11-02), not CLEAN.
Independent adversarial review of the pull request is required and has not run
yet.

## Owner decisions

**Decided by the owner, 2026-12-30:** all seven are accepted as built, and the
protocol 1 deadline is 2027-06-02 and no longer moves with the release date
([amendments 4 and 5](../adr/post-quantum-migration.md#owner-decisions-of-2026-12-30)).
The list below is the record of what was accepted, except the last sentence of
item 1: the date is no longer moved when the release is cut.

1. **Deadline anchor.** DEC-05 counts 180 days from the first release containing
   the rule. After review, every install uses one fixed date, 2027-06-02 (180
   days from 2026-12-04, never later than DEC-05 allows), matching #1662. Move it
   to the release date plus 180 days when the release is cut.
2. **Rotation overlap** is capped at 30 days; the ADR only says bounded. The cap
   is checked when the receiver starts.
3. **Key custody** is a file reference only. The managed secret sealed under the
   project DEK, which DEC-25 also allows, is not built: endpoints are instance
   configuration, not project state.
4. **Associated data.** "Destination and sender" is bound as `target_id` (the
   endpoint id) and `instance_id`; the receiver cannot derive Hikyo's numeric
   destination id before opening.
5. **Fingerprint** excludes the pre-shared key so rotation needs no re-binding.
6. **Primitive allowlist.** Review the added `internal/boundary` entry.
7. **Store lint exceptions.** Review the raw driver handle entries in
   `internal/lint/handle_positions.go` (`internal/store/install_profile.go`, a
   boot read that takes no proof, and its migration test), the new
   `hikyo:reason` justification on the `InstallProfile` query, and the
   `FreshInstall` boolean entry in `internal/lint/sqlcontract.go`.

## Remaining

- Independent adversarial Standards and Spec review of the pull request.
- This migration kept number 00100 at integration. Any edit to a
  migration file, comments included, needs `internal/buildcompat/development.json`
  regenerated: a stale pin
  fails every development-gate boot with "embedded migration bytes differ from
  verified build" (this broke ops-floor at `9f4538503`).
- No production receiver; the reference tool stays a test harness.
- Rows E-24 and the profiles register were not edited.

## Next steps

1. Run the adversarial review against the PR head.
2. Decide items 1 to 7.
3. Merge after #1651, retargeting the base to `main`.
