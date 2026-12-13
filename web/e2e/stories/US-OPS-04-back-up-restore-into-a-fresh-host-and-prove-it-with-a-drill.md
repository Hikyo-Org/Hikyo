---
id: US-OPS-04
title: "Back up, restore into a fresh host, and prove it with a drill"
persona: "instance operator"
priority: P0
status: draft
surfaces: [cli]
criteria:
  - id: AC1
    text: "A restore on a new host with only the backup file, the backup identity and documented key material brings back all orgs, values and audit."
    check: known-gap
    issue: 1791
  - id: AC2
    text: "The docs state every custody item a fresh host needs (root key, backup identity, operator pin, installation state) and what is lost without each."
    check: known-gap
    issue: 1791
  - id: AC3
    text: "A schedule exists (the in-process scheduler) and `doctor` reports its health."
    check: todo
  - id: AC4
    text: "Restoring into a non-empty target is refused with a named error."
    check: todo
  - id: AC5
    text: "A drill reports pass/fail with the backup timestamp, without touching production data."
    check: known-gap
    issue: 1792
  - id: AC6
    text: "A corrupted or wrong-key backup fails with a named error, not partial data."
    check: todo
  - id: AC7
    text: "Restored scheduled rotations come back held and `rotation list` says so."
    check: todo
  - id: AC8
    text: "`escrow verify` either passes or names the fix; its warning does not persist after a passing verify."
    check: todo
---
As an operator, I want scheduled encrypted backups and a restore that works on a brand-new host so that losing a disk, or one key, does not lose every secret.

## Assumptions users bring

- A backup is one file I can copy offsite; restore is one command; I can restore after losing the original server entirely.

## Journey

1. `hikyo backup keygen`, store the age identity offline.
2. `hikyo backup export --out DIR --recipient R` on a schedule.
3. `hikyo restore drill --from ARCHIVE` against the latest backup.
4. `hikyo escrow verify --root-key-file FILE --assert-separate-custody`.
5. On a new host: install, `hikyo restore run --from ARCHIVE --identity-file PATH` into an empty target.
6. `hikyo restore reconcile --principal ID` for identities; `hikyo restore status`.
7. Sign in and read a secret.

## Hands-on result (2026-12-12)

- AC1: BROKEN (gap: #1791)
- AC2: BROKEN (gap: #1791)
- AC3: WORKS
- AC4: WORKS
- AC5: BROKEN (minor) (gap: #1792)
- AC6: WORKS
- AC7: NOT-TESTED
- AC8: WORKS
