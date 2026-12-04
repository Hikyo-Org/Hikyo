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

Package tests, published vectors and migration tests are in the PR description.
Cross-provider review is SKIPPED by owner instruction (2026-11-02), not CLEAN.
Independent adversarial review of the pull request is required and has not run
yet.

## Owner decisions

1. **Deadline anchor.** DEC-05 counts 180 days from the first release containing
   the rule. The build does not know that date, so the implementation counts
   from the install's first start with migration 00100. Late upgraders get a
   later date. Alternative: hardcode the release date once it is cut.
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

## Remaining

- Independent adversarial Standards and Spec review of the pull request.
- Migration number 00100 may collide with a sibling branch; renumber at rebase
  and regenerate `internal/buildcompat/development.json`.
- No production receiver; the reference tool stays a test harness.
- Rows E-24 and the profiles register were not edited.

## Next steps

1. Run the adversarial review against the PR head.
2. Decide items 1 to 6.
3. Merge after #1651, retargeting the base to `main`.
