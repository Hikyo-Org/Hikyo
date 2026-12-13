---
id: US-REL-01
title: "Verify a release before I install it, and pick stable or nightly"
persona: "contributor / release consumer"
priority: P1
status: draft
surfaces: [install, cli]
targets: [dev]
criteria:
  - id: AC1
    text: "Docs give exact verification commands and the expected signer identity."
    mode: todo
  - id: AC2
    text: "A tampered artifact fails verification with a clear message; `install.sh` aborts."
    mode: todo
  - id: AC3
    text: "Release notes group changes by type."
    mode: todo
  - id: AC4
    text: "Nightly and stable are distinguishable in version strings and `/api/v1/meta`."
    mode: todo
  - id: AC5
    text: "Homebrew install of the latest stable works on release day."
    mode: todo
---
As a cautious adopter, I want to verify signatures, SBOMs and provenance of a release offline, and choose stable or nightly knowingly, so that I trust what I run.

## Assumptions users bring

- `cosign verify` with a published identity; checksums file; nightly is clearly unstable.

## Journey

1. Download a release archive plus signature and SBOM.
2. Verify with documented commands (cosign or bundled verifier) offline.
3. Read release notes grouped features/fixes.
4. Install via `install.sh`, which verifies the chain.
5. Choose `hikyo update channel stable` or `nightly`.

## Hands-on result (2026-12-12)

- AC1: CONFUSING: there are no user-facing verification commands. The installation docs need a trusted checkout plus Go, the release notes link to a maintainer runbook, and the signer identity appears only in `desktop-app.mdx`. A plain `cosign verify-blob` with the signer identity prints `Verified OK`.
- AC2: Cosign WORKS: a copy with one byte appended fails with `invalid signature when validating ASN.1 encoded signature`. The `install.sh` abort is NOT-TESTED because it needs a MITM and another 890 MB download.
- AC3: WORKS.
- AC4: WORKS; ordering CONFUSING.
- AC5: NOT-TESTED (install); cask correct for 1.1.0.
