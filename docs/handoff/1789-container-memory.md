# Container memory limit handoff (#1789)

Task branch: `fix/1789-memory-limit-admission`.

A 256 MiB container was killed for memory in two ways: a burst of bad sign-ins,
and the signed download during the first unattended boot, which then repeated
until the container was removed. Both flows now fit in 256 MiB.

## Behavior

- **Sign-in budget.** `admissionBudget` in `internal/app/memlimit.go` is the only
  rule: the default budget is `min(272, 80% of the limit - 120)` MiB. Any other
  value wins. Before managed configuration is adopted that value comes from the
  environment; afterwards the stored value decides, and a different one in the
  environment is ignored with a warning. A stored `272` is still the default,
  because `admin create` stores it for every installation; only `272` in the
  environment as well insists on it.
- **One shared budget.** Provider sign-in and federated machine tokens take the
  same slots, as decided earlier. No request takes two, so a single slot can be
  slow but cannot block itself.
- **Too small.** A container that cannot hold one password verification is
  refused with the minimum named (250 MiB at the default Argon2id cost). The
  refusal happens when the server starts to serve, and before the backup of an
  unattended upgrade or `sudo hikyo upgrade`, which both start a release after
  the migration and record its refusal as restore-required. It is deliberately
  not part of the candidate configuration check, which also runs at that point.
- **Password verification.** `argonKey` in `internal/crypto/password.go` runs a
  garbage collection before it returns. Without it each finished verification
  leaves its 64 MiB behind, and the admission slots no longer bound memory. The
  Argon2id parameters, the rate limits and the queue length did not change.
- **Unattended upgrade.** The release archive and the executable are streamed to
  disk and hashed again from disk, instead of being held in memory. Every
  signature, digest and size check is still there. Three log lines report
  progress.
- **Interrupted downloads.** `pruneInterruptedScratch` removes only entries with
  the server's own names (`.stable-download-N`, `.nightly-download-N`,
  `.nightly-bundle-inputs-N`, `.hikyo-upgrade-assembly-N`,
  `.nightly-executable-N`), only while the trust lock is held, and only on a
  start that downloads or unpacks a release.

## Known limits

- The check before the backup does not run again once the backup is proved. A
  limit lowered during an unfinished upgrade can still end in restore-required.
- `sudo hikyo upgrade` reads the service's environment file, not `Environment=`
  in its unit, and does not see a limit that only the service's own cgroup
  namespace shows.
- 120 MiB for the server itself (`workingSetMiB`) is a measured allowance, not a
  guarantee. A much larger installation can need more; an explicit budget and a
  higher limit are the answer.
- An explicit budget that is too large for the container still wins, and is only
  reported in the log.
- The limit is read from the root cgroup files (v2, then v1), as before. A limit
  set only on a nested cgroup, such as a systemd slice, is not seen.
