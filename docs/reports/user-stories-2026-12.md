# User stories for Hikyo: December 2026 report

Date: 13 December 2026. Hands-on hunt: 12 December 2026 against `dev` at `afe1ac206`; issue root causes re-read on `dev` at `67e0f1108`.

This report covers a user-story programme: who uses Hikyo, what they expect, what happened when each journey was tried by hand, which issues were filed, which fixes were delivered, and the test framework that keeps the stories honest. It is written for the owner and for contributors picking up the remaining work.

> Update, 2026-12-16: Hikyo no longer uses assero. The catalogue check, the `criterion()` binding and the verdicts now live in `web/e2e/stories/` (`catalogue.ts`, `story.ts`, `reporter.ts`), with the same story format; the [stories README](../../web/e2e/stories/README.md) describes them. The assero mentions below record the tooling as it was when this report was written.

## Summary

**The stories make sense.** None of the 50 stories was dropped. The hands-on hunt confirmed that every story describes a real goal that Hikyo either supports or has promised. Where a story was revised, the story was wrong about Hikyo (for example it used environment names where the product needs IDs, or named the wrong Compose file), not the other way round. Twenty stories were kept as written, 29 were revised (one of them split), and the split produced one new story.

**Hikyo's core model holds up.** The draft and publish model, explicit personal overrides, four-eyes approval, the reveal ceremony, MFA everywhere, Kubernetes sync and OIDC federation all worked end to end. Most friction is at the edges: refusals that do not say why, printed next-step commands that fail when pasted, and documentation that does not match behaviour.

**The biggest blockers** are the journeys a new or upgrading operator meets first:

1. There is no stable-to-stable server upgrade route, and the host upgrader always targets nightly and refuses PostgreSQL ([#1422](https://github.com/Hikyo-Org/Hikyo/issues/1422)).
2. Restoring a backup onto a fresh host fails: the restored instance cannot boot, restore writes before its trust check, and the docs omit custody that is lost with the host ([#1791](https://github.com/Hikyo-Org/Hikyo/issues/1791)).
3. The first-run path breaks when followed literally: the first-project guide ([#1784](https://github.com/Hikyo-Org/Hikyo/issues/1784)), release verification that needs Go and a checkout ([#1809](https://github.com/Hikyo-Org/Hikyo/issues/1809), [#1132](https://github.com/Hikyo-Org/Hikyo/issues/1132)), the stable 1.1.0 container that cannot run operator commands ([#1633](https://github.com/Hikyo-Org/Hikyo/issues/1633)), and `hikyo login --local` refusing an account once TOTP is enrolled ([#1783](https://github.com/Hikyo-Org/Hikyo/issues/1783)).
4. The CLI and `.hikyo.json` refuse environment names that the docs use ([#1776](https://github.com/Hikyo-Org/Hikyo/issues/1776)).
5. "An agent proposes, a human publishes" is impossible: drafts are per principal and nobody else can publish them ([#1800](https://github.com/Hikyo-Org/Hikyo/issues/1800)).
6. A 256 MiB container is OOM-killed by 50 bad logins and OOM-loops silently on first unattended boot ([#1789](https://github.com/Hikyo-Org/Hikyo/issues/1789)).
7. Nightly builds stopped after 8 December and users are not told ([#1813](https://github.com/Hikyo-Org/Hikyo/issues/1813)).

The hunt produced 178 gaps, filed as 61 new issues ([#1776](https://github.com/Hikyo-Org/Hikyo/issues/1776) to [#1836](https://github.com/Hikyo-Org/Hikyo/issues/1836)) and 9 comments on existing issues. Six fix branches address the verified small items; three branches add the story framework and catalogue. Twenty-two items need a product decision from the owner; each has a recommendation below.

## Method

### Sources

- **Owner intents.** Product intents were mined from the owner's assistant chat history (Claude Code, Codex and T3 threads), the project knowledge base, and the in-repository handoffs. About 60 Claude turns and several hundred T3 messages carried product intent; machine-written relays were excluded.
- **Surfaces.** The CLI help golden, server roles, web routes and the OpenAPI document were mapped to find every place a user meets the product.
- **Peer expectations.** Habits users bring from Infisical, Doppler, Vault and OpenBao, SOPS, 1Password, External Secrets Operator (ESO) and GitHub Actions were collected so that each story could state the assumptions a real user arrives with.
- **Claims and issues.** Promises in the README and docs site, and the open issue tracker (644 issues), were collected as claims to test.

### Personas

Evaluator, first-time self-hoster, homelab and instance operator, app developer, platform engineer, CI pipeline, org admin, security reviewer, AI agent (through MCP), and contributor or release consumer.

### Sense-check

An independent reviewer read the 39 draft stories against the evidence and spot-checked the cited owner quotes and surfaces. Verdicts: 20 keep, 18 revise, 1 merge, 0 drop. The reviewer added 10 stories for missing journeys, giving 48. The hunt later split the CLI self-update out of the server upgrade story (US-OPS-10), and the framework added the pilot story US-CLI-01, giving 50.

### Hands-on hunt

Six hunters each took one persona group and acted as a real user: start from the public docs, then the CLI help and the web UI, and read source only to explain a failure. Each ran a disposable instance (SQLite, or its own PostgreSQL 18 container) from a binary built from `dev`. Every acceptance criterion got a verdict: WORKS, BROKEN, MISSING, CONFUSING (works, but a user from another tool would fail or misread it) or NOT-TESTED. Every non-working criterion carries evidence, a minimal repro, a suspected root cause and a fix size in the hunt notes.

### Triage

The 178 gaps (58 broken, 31 missing, 82 confusing, 3 decisions, 2 inconclusive; 10 blockers, 81 majors, 87 minors) were deduplicated into 70 drafts. Every draft was checked for duplicates against all repository issues; matches became comments on the existing issue. Small items whose root cause was re-read on current `dev` were grouped into six fix batches, one per code area, so no two batches edit the same file. Anything that changes security posture, authentication flows, cryptography or trust decisions beyond wording was left out of the batches and marked as a decision.

### Limits

- **Chat coverage.** Claude transcripts exist only from 8 November 2026. Codex threads (August to November) kept only their first message, because the full transcripts are gone. Handoffs were searched by keyword, not read in full. Owner intents from before November rest mostly on T3 messages and the knowledge base.
- **Not testable in the hunt.** The hunt ran on a macOS host with a small Docker VM (4 CPU, 2.5 GB). It could not test the Flux and Helm runtime (it needs the published signed chart and images plus PostgreSQL, beyond the VM), a Linux systemd upgrade, real identity providers pushing SCIM, passkeys and hardware keys, the desktop app (not built), scheduled database credential rotation (it needs PostgreSQL with TLS `verify-full` and a managed egress allowance), and `system-ca` trust through the macOS keychain. Several criteria that need a second user or a protected environment were also left NOT-TESTED.
- **Build drift.** The hunt ran against an earlier build than the fix branches. Criteria marked `todo` are unverified against later commits.

## Story catalogue overview

The stories live in [`web/e2e/stories/`](../../web/e2e/stories/), one Markdown file per story, with a spec beside each active story. "Hands-on" gives the worst finding of the 12 December hunt and the hunter's verdict on the story text (Keep, Revise, or a split). "Blocker" means the hunt recorded at least one blocker for that story. Issues are the ones the story file names, plus the main issues from the hunt.

Counts: P0 15, P1 26, P2 9. Status: 3 active (US-CLI-01, US-CI-03, US-DEV-03), 47 draft. Hands-on: 11 blocked, 19 broken, 7 missing, 2 partial, 5 confusing, 5 working, 1 not tested.

| Story | Title | Persona | Priority | Hands-on | Issues |
|---|---|---|---|---|---|
| [US-EVAL-01](../../web/e2e/stories/US-EVAL-01-feel-the-product-in-a-browser-demo-before-installing.md) | Feel the product in a browser demo before installing | evaluator | P2 | Broken; Revise | [#1802](https://github.com/Hikyo-Org/Hikyo/issues/1802), [#1808](https://github.com/Hikyo-Org/Hikyo/issues/1808) |
| [US-EVAL-02](../../web/e2e/stories/US-EVAL-02-install-a-released-build-and-reach-a-signed-in-ui-in-ten.md) | Install a released build and reach a signed-in UI in ten minutes | evaluator / first-time self-hoster | P0 | Blocker; Keep | [#1809](https://github.com/Hikyo-Org/Hikyo/issues/1809), [#1811](https://github.com/Hikyo-Org/Hikyo/issues/1811) |
| [US-EVAL-03](../../web/e2e/stories/US-EVAL-03-follow-the-first-project-guide-literally-and-end-with-a.md) | Follow the first-project guide literally and end with a published value | evaluator | P0 | Blocker; Keep | [#1677](https://github.com/Hikyo-Org/Hikyo/issues/1677), [#1780](https://github.com/Hikyo-Org/Hikyo/issues/1780), [#1784](https://github.com/Hikyo-Org/Hikyo/issues/1784), [#1801](https://github.com/Hikyo-Org/Hikyo/issues/1801) |
| [US-EVAL-04](../../web/e2e/stories/US-EVAL-04-run-a-homelab-instance-from-one-compose-file-that-survives.md) | Run a homelab instance from one Compose file that survives a reboot | evaluator / homelab operator | P0 | Blocker; Revise | [#1112](https://github.com/Hikyo-Org/Hikyo/issues/1112), [#1633](https://github.com/Hikyo-Org/Hikyo/issues/1633), [#1789](https://github.com/Hikyo-Org/Hikyo/issues/1789), [#1812](https://github.com/Hikyo-Org/Hikyo/issues/1812) |
| [US-OPS-01](../../web/e2e/stories/US-OPS-01-stand-up-a-production-instance-with-tls-postgresql-and-a.md) | Stand up a production instance with TLS, PostgreSQL and a reverse proxy | instance operator | P0 | Blocker; Revise | [#1809](https://github.com/Hikyo-Org/Hikyo/issues/1809) |
| [US-OPS-02](../../web/e2e/stories/US-OPS-02-upgrade-a-stable-instance-to-the-next-stable-release-with.md) | Upgrade a stable instance to the next stable release with one command | instance operator | P0 | Blocker; Revise (split) | [#1422](https://github.com/Hikyo-Org/Hikyo/issues/1422), [#1667](https://github.com/Hikyo-Org/Hikyo/issues/1667), [#1814](https://github.com/Hikyo-Org/Hikyo/issues/1814) |
| [US-OPS-03](../../web/e2e/stories/US-OPS-03-track-nightlies-on-a-homelab-host-and-know-when-an-update.md) | Track nightlies on a homelab host and know when an update exists | instance operator (dogfooding) | P1 | Broken; Keep | [#1813](https://github.com/Hikyo-Org/Hikyo/issues/1813), [#1814](https://github.com/Hikyo-Org/Hikyo/issues/1814) |
| [US-OPS-04](../../web/e2e/stories/US-OPS-04-back-up-restore-into-a-fresh-host-and-prove-it-with-a-drill.md) | Back up, restore into a fresh host, and prove it with a drill | instance operator | P0 | Blocker; Revise | [#1791](https://github.com/Hikyo-Org/Hikyo/issues/1791), [#1792](https://github.com/Hikyo-Org/Hikyo/issues/1792) |
| [US-OPS-05](../../web/e2e/stories/US-OPS-05-monitor-health-and-collect-evidence-without-guessing.md) | Monitor health and collect evidence without guessing | instance operator | P1 | Missing; Keep | [#1780](https://github.com/Hikyo-Org/Hikyo/issues/1780), [#1790](https://github.com/Hikyo-Org/Hikyo/issues/1790) |
| [US-OPS-06](../../web/e2e/stories/US-OPS-06-deploy-and-upgrade-on-kubernetes-through-flux-with-helm.md) | Deploy and upgrade on Kubernetes through Flux with Helm | instance operator / platform engineer | P1 | Confusing; Revise | [#1665](https://github.com/Hikyo-Org/Hikyo/issues/1665), [#1818](https://github.com/Hikyo-Org/Hikyo/issues/1818) |
| [US-OPS-07](../../web/e2e/stories/US-OPS-07-change-instance-settings-in-the-ui-and-have-them-apply.md) | Change instance settings in the UI and have them apply without a restart | instance operator | P1 | Broken; Keep | [#1786](https://github.com/Hikyo-Org/Hikyo/issues/1786) |
| [US-OPS-08](../../web/e2e/stories/US-OPS-08-keep-the-instance-usable-for-normal-admin-work-and-under.md) | Keep the instance usable for normal admin work and under login bursts | instance operator | P1 | Blocker; Keep | [#1788](https://github.com/Hikyo-Org/Hikyo/issues/1788), [#1789](https://github.com/Hikyo-Org/Hikyo/issues/1789) |
| [US-OPS-09](../../web/e2e/stories/US-OPS-09-pair-a-second-instance-and-see-both-from-one-place.md) | Pair a second instance and see both from one place | instance operator | P2 | Confusing; Revise | [#1681](https://github.com/Hikyo-Org/Hikyo/issues/1681) |
| [US-OPS-10](../../web/e2e/stories/US-OPS-10-update-the-hikyo-command-line-tool-to-the-latest-release.md) | Update the hikyo command-line tool to the latest release | developer or operator using the CLI | P2 | Confusing; New (split) | none |
| [US-DEV-01](../../web/e2e/stories/US-DEV-01-import-my-existing-env-files-and-tidy-them-into-folders.md) | Import my existing .env files and tidy them into folders | app developer | P0 | Broken; Revise | [#1793](https://github.com/Hikyo-Org/Hikyo/issues/1793), [#1794](https://github.com/Hikyo-Org/Hikyo/issues/1794), [#1796](https://github.com/Hikyo-Org/Hikyo/issues/1796), [#1797](https://github.com/Hikyo-Org/Hikyo/issues/1797) |
| [US-DEV-02](../../web/e2e/stories/US-DEV-02-change-a-value-and-have-it-take-effect.md) | Change a value and have it take effect | app developer | P0 | Broken; Keep | [#1798](https://github.com/Hikyo-Org/Hikyo/issues/1798), [#1799](https://github.com/Hikyo-Org/Hikyo/issues/1799) |
| [US-DEV-03](../../web/e2e/stories/US-DEV-03-define-shared-values-once-and-keep-related-values-in-sync.md) (active) | Define shared values once and keep related values in sync without inheritance | app developer | P1 | Blocker; Revise | [#1776](https://github.com/Hikyo-Org/Hikyo/issues/1776), [#1804](https://github.com/Hikyo-Org/Hikyo/issues/1804) |
| [US-DEV-05](../../web/e2e/stories/US-DEV-05-run-my-app-locally-with-hikyo-run-after-a-browser-login.md) | Run my app locally with `hikyo run` after a browser login | app developer | P0 | Blocker; Revise | [#1776](https://github.com/Hikyo-Org/Hikyo/issues/1776), [#1780](https://github.com/Hikyo-Org/Hikyo/issues/1780), [#1781](https://github.com/Hikyo-Org/Hikyo/issues/1781) |
| [US-DEV-06](../../web/e2e/stories/US-DEV-06-keep-my-personal-tokens-next-to-shared-team-values.md) | Keep my personal tokens next to shared team values | app developer | P1 | Works; Keep | none |
| [US-DEV-07](../../web/e2e/stories/US-DEV-07-export-values-as-env-or-json-at-any-time.md) | Export values as .env or JSON at any time | app developer | P1 | Missing; Revise | [#1807](https://github.com/Hikyo-Org/Hikyo/issues/1807) |
| [US-DEV-08](../../web/e2e/stories/US-DEV-08-roll-back-a-bad-change-from-history.md) | Roll back a bad change from history | app developer | P1 | Works; Keep | none |
| [US-DEV-09](../../web/e2e/stories/US-DEV-09-declare-a-key-with-type-validation-and-required.md) | Declare a key with type, validation and required environments without writing JSON Schema by hand | app developer / org admin | P0 | Missing; Revise | [#1571](https://github.com/Hikyo-Org/Hikyo/issues/1571), [#1804](https://github.com/Hikyo-Org/Hikyo/issues/1804) |
| [US-DEV-10](../../web/e2e/stories/US-DEV-10-catch-a-secret-before-i-commit-it.md) | Catch a secret before I commit it | app developer | P2 | Works; Keep | none |
| [US-DEV-11](../../web/e2e/stories/US-DEV-11-rename-or-retire-a-key-and-remove-an-environment-safely.md) | Rename or retire a key and remove an environment safely | app developer / org admin | P0 | Missing; Revise | [#1525](https://github.com/Hikyo-Org/Hikyo/issues/1525), [#1805](https://github.com/Hikyo-Org/Hikyo/issues/1805) |
| [US-UI-01](../../web/e2e/stories/US-UI-01-review-and-fix-the-matrix-from-my-phone.md) | Review and fix the matrix from my phone | app developer / org admin on mobile | P1 | Broken; Revise | [#1802](https://github.com/Hikyo-Org/Hikyo/issues/1802) |
| [US-UI-02](../../web/e2e/stories/US-UI-02-use-a-desktop-app-to-manage-several-hosted-instances.md) | Use a desktop app to manage several hosted instances | operator / developer on macOS, Windows or Linux | P2 | Missing; Keep | [#1215](https://github.com/Hikyo-Org/Hikyo/issues/1215), [#1458](https://github.com/Hikyo-Org/Hikyo/issues/1458) |
| [US-PLAT-01](../../web/e2e/stories/US-PLAT-01-sync-values-into-kubernetes-secrets-and-roll-pods-on-change.md) | Sync values into Kubernetes Secrets and roll pods on change | platform engineer | P1 | Broken; Revise | [#1818](https://github.com/Hikyo-Org/Hikyo/issues/1818) |
| [US-PLAT-02](../../web/e2e/stories/US-PLAT-02-feed-docker-compose-and-file-reading-apps-on-a-host-offline.md) | Feed Docker Compose and file-reading apps on a host, offline-tolerant | platform engineer / homelab operator | P1 | Broken; Revise | [#1819](https://github.com/Hikyo-Org/Hikyo/issues/1819) |
| [US-PLAT-03](../../web/e2e/stories/US-PLAT-03-push-published-values-to-ci-secret-stores-and-webhooks.md) | Push published values to CI secret stores and webhooks | platform engineer | P1 | Broken; Revise | [#1525](https://github.com/Hikyo-Org/Hikyo/issues/1525), [#1820](https://github.com/Hikyo-Org/Hikyo/issues/1820) |
| [US-PLAT-04](../../web/e2e/stories/US-PLAT-04-spin-up-and-tear-down-a-per-pr-preview-environment.md) | Spin up and tear down a per-PR preview environment | platform engineer / CI pipeline | P2 | Missing; Revise | [#1525](https://github.com/Hikyo-Org/Hikyo/issues/1525) |
| [US-PLAT-05](../../web/e2e/stories/US-PLAT-05-manage-the-key-catalogue-from-git.md) | Manage the key catalogue from Git | platform engineer | P2 | Broken; Revise | [#1807](https://github.com/Hikyo-Org/Hikyo/issues/1807) |
| [US-CI-01](../../web/e2e/stories/US-CI-01-export-values-in-ci-with-a-machine-credential-that-survives.md) | Export values in CI with a machine credential that survives cert renewals | CI pipeline | P0 | Broken; Revise | [#1780](https://github.com/Hikyo-Org/Hikyo/issues/1780), [#1781](https://github.com/Hikyo-Org/Hikyo/issues/1781), [#1822](https://github.com/Hikyo-Org/Hikyo/issues/1822) |
| [US-CI-02](../../web/e2e/stories/US-CI-02-authenticate-ci-with-oidc-instead-of-a-stored-token.md) | Authenticate CI with OIDC instead of a stored token | CI pipeline | P1 | Broken; Revise | [#1777](https://github.com/Hikyo-Org/Hikyo/issues/1777), [#1822](https://github.com/Hikyo-Org/Hikyo/issues/1822) |
| [US-CI-03](../../web/e2e/stories/US-CI-03-mint-rotate-and-revoke-machine-credentials-safely.md) (active) | Mint, rotate and revoke machine credentials safely | org admin / CI owner | P1 | Broken; Keep | [#1780](https://github.com/Hikyo-Org/Hikyo/issues/1780) |
| [US-ORG-01](../../web/e2e/stories/US-ORG-01-invite-a-teammate-by-email-and-have-them-productive-in-one.md) | Invite a teammate by email and have them productive in one sitting | org admin | P0 | Confusing; Revise | [#1238](https://github.com/Hikyo-Org/Hikyo/issues/1238), [#1829](https://github.com/Hikyo-Org/Hikyo/issues/1829) |
| [US-ORG-02](../../web/e2e/stories/US-ORG-02-connect-our-identity-provider-provision-with-scim-offboard.md) | Connect our identity provider, provision with SCIM, offboard cleanly | org admin | P1 | Broken; Revise | [#1823](https://github.com/Hikyo-Org/Hikyo/issues/1823), [#1831](https://github.com/Hikyo-Org/Hikyo/issues/1831) |
| [US-ORG-03](../../web/e2e/stories/US-ORG-03-give-someone-admin-over-one-folder-in-one-environment-only.md) | Give someone admin over one folder in one environment only | org admin | P1 | Broken; Keep | [#1474](https://github.com/Hikyo-Org/Hikyo/issues/1474), [#1541](https://github.com/Hikyo-Org/Hikyo/issues/1541), [#1803](https://github.com/Hikyo-Org/Hikyo/issues/1803) |
| [US-ORG-04](../../web/e2e/stories/US-ORG-04-require-mfa-everywhere-including-cli-sign-in.md) | Require MFA everywhere, including CLI sign-in | org admin / instance operator | P1 | Works; Keep | none |
| [US-ORG-05](../../web/e2e/stories/US-ORG-05-require-a-second-person-to-approve-production-changes.md) | Require a second person to approve production changes | org admin | P1 | Broken; Keep | [#1833](https://github.com/Hikyo-Org/Hikyo/issues/1833), [#1834](https://github.com/Hikyo-Org/Hikyo/issues/1834) |
| [US-ORG-06](../../web/e2e/stories/US-ORG-06-offboard-a-teammate-without-scim.md) | Offboard a teammate without SCIM | org admin | P1 | Missing; Revise | [#1832](https://github.com/Hikyo-Org/Hikyo/issues/1832) |
| [US-ORG-07](../../web/e2e/stories/US-ORG-07-get-back-in-after-losing-my-second-factor-without-opening-a.md) | Get back in after losing my second factor, without opening a takeover path | member / org admin / instance operator | P1 | Broken; Keep | [#1830](https://github.com/Hikyo-Org/Hikyo/issues/1830) |
| [US-MCP-01](../../web/e2e/stories/US-MCP-01-connect-an-ai-agent-that-can-read-config-but-never-secrets.md) | Connect an AI agent that can read config but never secrets | AI agent (and the developer configuring it) | P1 | Broken; Revise | [#1824](https://github.com/Hikyo-Org/Hikyo/issues/1824), [#1825](https://github.com/Hikyo-Org/Hikyo/issues/1825) |
| [US-MCP-02](../../web/e2e/stories/US-MCP-02-let-an-agent-propose-a-change-that-a-human-publishes.md) | Let an agent propose a change that a human publishes | AI agent / developer | P1 | Blocker; Revise | [#1800](https://github.com/Hikyo-Org/Hikyo/issues/1800) |
| [US-SEC-01](../../web/e2e/stories/US-SEC-01-see-who-changed-and-who-revealed-which-secret.md) | See who changed and who revealed which secret | security reviewer / org admin | P0 | Broken; Keep | [#1828](https://github.com/Hikyo-Org/Hikyo/issues/1828) |
| [US-SEC-02](../../web/e2e/stories/US-SEC-02-reveal-a-secret-only-through-a-deliberate-audited-ceremony.md) | Reveal a secret only through a deliberate, audited ceremony | security reviewer / developer | P1 | Works; Keep | none |
| [US-SEC-03](../../web/e2e/stories/US-SEC-03-rotate-a-database-credential-on-a-schedule-with-overlap.md) | Rotate a database credential on a schedule with overlap | security reviewer / platform engineer | P2 | Not tested; Revise | [#1649](https://github.com/Hikyo-Org/Hikyo/issues/1649), [#1660](https://github.com/Hikyo-Org/Hikyo/issues/1660), [#1661](https://github.com/Hikyo-Org/Hikyo/issues/1661), [#1834](https://github.com/Hikyo-Org/Hikyo/issues/1834) |
| [US-SEC-04](../../web/e2e/stories/US-SEC-04-contain-a-suspected-compromise-of-an-account-or-project.md) | Contain a suspected compromise of an account or project | security reviewer / org admin | P1 | Partial; Revise | [#1714](https://github.com/Hikyo-Org/Hikyo/issues/1714), [#1835](https://github.com/Hikyo-Org/Hikyo/issues/1835) |
| [US-SEC-05](../../web/e2e/stories/US-SEC-05-rotate-instance-encryption-keys-after-a-suspected-key.md) | Rotate instance encryption keys after a suspected key exposure | instance operator / security reviewer | P2 | Partial; Revise | [#1779](https://github.com/Hikyo-Org/Hikyo/issues/1779) |
| [US-REL-01](../../web/e2e/stories/US-REL-01-verify-a-release-before-i-install-it-and-pick-stable-or.md) | Verify a release before I install it, and pick stable or nightly | contributor / release consumer | P1 | Blocker; Keep | [#1132](https://github.com/Hikyo-Org/Hikyo/issues/1132), [#1809](https://github.com/Hikyo-Org/Hikyo/issues/1809) |
| [US-CLI-01](../../web/e2e/stories/US-CLI-01-sign-in-to-the-cli-by-approving-in-the-browser.md) (active) | Sign in to the CLI by approving in the browser | app developer | P0 | Confusing; Keep | [#1780](https://github.com/Hikyo-Org/Hikyo/issues/1780) |

## Expectation clashes and decisions

Where a habit from another tool meets a deliberate Hikyo design, the story records a clash and a decision. Decision (a) means Hikyo keeps its model and the test asserts that the model is obvious and every refusal names the next step. Decision (b) means Hikyo changes to meet the expectation.

### Decided clashes

| Clash | User expectation | Hikyo design | Decision |
|---|---|---|---|
| No inheritance | Shared values inherit from a base environment; missing keys fall back. | A flat matrix: every cell is set or absent, with no hidden inheritance. | (a). Test bulk set (`values declare --envs`), copy, and that absence is explained where users look. `${env.KEY}` references stay out; delivery is literal, with a non-blocking hint on save. |
| Drafts and publish | Saving means live. | `values set` and restore stage drafts; publish is explicit, with a ceremony on protected environments. Copy, import, bulk set and clone write live. | (a). Every write says whether it is staged or live and what to do next. A "save and publish" shortcut is an open owner decision. |
| `run` after login | A human login plus a setup command is enough for `hikyo run`. | `run` needs a developer credential (`hikyo dev session`) or the gated `--use-human-session`; the directory binding is `.hikyo.json`. | (a). Refusals name `dev session`, `.hikyo.json` and the withheld keys. A `hikyo init` writer is optional. |
| Personal overrides | Personal values apply automatically. | Explicit: `dev session --personal`; without it `run` refuses those keys. | (a). Test the explicit rule and the refusal. |
| Upgrades | One command upgrades any install. | One command only for nightly on a single systemd host with SQLite ([#1422](https://github.com/Hikyo-Org/Hikyo/issues/1422)). | (b) for single-host systemd on stable, SQLite and PostgreSQL (owner-backed, needs product work on [#1422](https://github.com/Hikyo-Org/Hikyo/issues/1422)). (a) for Compose and Kubernetes: a named refusal and the documented procedure. |
| Web update button | An "update now" button in the UI. | Remote apply is disabled. | (a) until the owner reopens it: the UI says the upgrade is CLI-only and shows the command. |
| Ecosystem | An ESO provider, SDKs and an official CI Action. | Hikyo's own operator, no published SDK, no Action. | (a). Docs say so, give ESO migration notes and copy-paste CI snippets. An ESO provider is a backlog candidate, not a story assertion. |
| Import creates keys | Importing values creates keys. | Closed schema: declare first (`definitions scaffold` in the CLI, inline in the web wizard). | (a). The CLI refusal names `definitions scaffold`; web and CLI classification must agree ([#1797](https://github.com/Hikyo-Org/Hikyo/issues/1797)). |
| OIDC from Forgejo | Forgejo Actions can federate. | Forgejo issuers are refused (no immutable repository id). | (a). A named refusal pointing to stored credentials ([#1777](https://github.com/Hikyo-Org/Hikyo/issues/1777)). |
| Values in Git | Values live in Git, as with SOPS. | Declarations can live in Git; values live in Hikyo. | (a). Say so ([#1807](https://github.com/Hikyo-Org/Hikyo/issues/1807)). |

### Triage recommendations awaiting owner confirmation

The following are **recommendations, not decisions**. Each is a product or security call recorded on its issue with options. Nothing here has been implemented.

| Issue | Question | Recommendation |
|---|---|---|
| [#1800](https://github.com/Hikyo-Org/Hikyo/issues/1800) | How does a human publish an agent's staged change? | A: a principal holding publish may publish another principal's staged versions only when it names them explicitly after viewing a masked diff; audit records author and publisher; drafts show their author. MCP stays non-publishing. |
| [#1778](https://github.com/Hikyo-Org/Hikyo/issues/1778) | Accept a Git commit SHA in `definitions apply --commit`? | Accept exactly 40 or 64 lowercase hex characters for the `commit` field only, before the credential-shape heuristic, and keep `--actor` and `--ref` screening. Accepted risk: a legacy 40-hex token passed as `--commit` would be stored. |
| [#1783](https://github.com/Hikyo-Org/Hikyo/issues/1783) | Can `hikyo login --local` complete an enrolled TOTP? | A: prompt for the TOTP code in the terminal after the password; passkey-only accounts are sent to `--device`. Matches the owner's "authenticator code first, browser when needed" design and keeps MFA. |
| [#1422](https://github.com/Hikyo-Org/Hikyo/issues/1422) | Stable server upgrades. | Build the owner-backed route: mechanically verified release edges between stable releases, and `sudo hikyo upgrade` on single-host systemd for SQLite and PostgreSQL, honouring the host's channel. |
| [#1814](https://github.com/Hikyo-Org/Hikyo/issues/1814) | What happens when a migration fails? | Keep stop-and-recover (no automatic database rollback), print the exact recovery steps, and keep the previous binary restorable. |
| [#1813](https://github.com/Hikyo-Org/Hikyo/issues/1813) | Nightly versioning and visibility. | Nightlies carry the next version as a prerelease (`1.1.1-nightly.YYYYMMDD.N`) so semver tools sort them correctly; tell users when nightlies stall. |
| [#1791](https://github.com/Hikyo-Org/Hikyo/issues/1791) | What must survive a lost host? | Now: document the operator pin and installation state as custody next to the root key and backup identity, with a custody export and a named error. Later, if the release-trust model allows, re-derive installation state. Do not relax the release-trust gate. |
| [#1797](https://github.com/Hikyo-Org/Hikyo/issues/1797) | Default classification for imported keys. | Suggest per key from the existing secret scanner, defaulting to secret when unsure, in both web and CLI. |
| [#1799](https://github.com/Hikyo-Org/Hikyo/issues/1799) | Validate when staging? | Refuse invalid values at stage (the web disables Save), keep the publish veto as a backstop, and allow a stage that fixes a different invalid draft. |
| [#1834](https://github.com/Hikyo-Org/Hikyo/issues/1834) | Scheduled rotation under an approval policy. | The rotation schedule goes through the approval policy once; scheduled runs then proceed without per-run approval, each audited. |
| [#1825](https://github.com/Hikyo-Org/Hikyo/issues/1825) | Audit successful MCP reads? | Yes: audit every successful read tool call (tool, scope, key count, never values). |
| [#1831](https://github.com/Hikyo-Org/Hikyo/issues/1831) | SCIM `active:false`. | Suspend accounts owned by that provider (end sessions and developer credentials, block sign-in) until reactivated; for multi-org accounts, revoke sessions and grants in that organisation only. |
| [#1835](https://github.com/Hikyo-Org/Hikyo/issues/1835) | Incident containment. | Hold minting and grant widening inside a contained scope until resume or close; re-enumerate at resume and refuse if new items appeared. |
| [#1818](https://github.com/Hikyo-Org/Hikyo/issues/1818) | Chart defaults. | `operator.enabled: false` by default with the RBAC footprint documented, plus `server.enabled: false` for operator-only installs. |
| [#1822](https://github.com/Hikyo-Org/Hikyo/issues/1822) | Honour `HIKYO_TRUST_BUNDLE` on data commands? | Yes, as a provisioned trust establishment equal to `context create --trust-file`, never trust-on-first-use, refusing if a different entry exists for that origin. |
| [#1823](https://github.com/Hikyo-Org/Hikyo/issues/1823) | Post-quantum TLS interop. | Do not relax either default; document `system-ca` or a Go terminator for proxied CI and a TLS-terminating proxy for SCIM. |
| [#1776](https://github.com/Hikyo-Org/Hikyo/issues/1776) | Environment names in the CLI. | Resolve names centrally once per command, refuse ambiguous or unknown names with the candidates, keep IDs accepted. |
| [#1779](https://github.com/Hikyo-Org/Hikyo/issues/1779) | Root key rotation on single-host installs. | Add a supported path, for example enrolling a file root source from the CLI. |
| [#1805](https://github.com/Hikyo-Org/Hikyo/issues/1805) | Confirm environment delete. | Require `--confirm <env-name>` only when the environment holds values or history. |
| [#1816](https://github.com/Hikyo-Org/Hikyo/issues/1816) | Key limit message. | Give the key-capacity bound its own safe detail for callers who hold definitions-edit. |
| [#1829](https://github.com/Hikyo-Org/Hikyo/issues/1829) | Invitation flow. | Keep the security rules; fix the copy now; carry the token through sign-in in the URL fragment, reviewed as security work. |
| [#1808](https://github.com/Hikyo-Org/Hikyo/issues/1808) | Demo banner. | "Sample data. Changes reset on reload. Nothing is sent unless you opt in to session recording." |

Further decisions are tracked on [#1820](https://github.com/Hikyo-Org/Hikyo/issues/1820) (webhook CA bundle), [#1821](https://github.com/Hikyo-Org/Hikyo/issues/1821) (preview environments in Git-governed projects), [#1525](https://github.com/Hikyo-Org/Hikyo/issues/1525) (deleting an environment that once had an adapter), [#1238](https://github.com/Hikyo-Org/Hikyo/issues/1238) (email invitations to new addresses), [#1654](https://github.com/Hikyo-Org/Hikyo/issues/1654) (classical private CA with `pq-ca`) and [#1665](https://github.com/Hikyo-Org/Hikyo/issues/1665) (unattended chart mode).

## Findings by persona

Blockers and majors only. A fix branch name after an item means that branch closes it or delivers part of it (see Fixes delivered).

### Evaluator and first-time self-hoster

- **Blocker.** Release verification needs Go and a trusted checkout; there are no user cosign or verifier commands and no signer identity ([#1809](https://github.com/Hikyo-Org/Hikyo/issues/1809), [#1132](https://github.com/Hikyo-Org/Hikyo/issues/1132)). Docs fixed in `stories/fix-docs-quickstart`.
- **Blocker.** The first-project guide fails at four points when followed literally: `enrol-totp` finds no instance, the instance URL is refused as untrusted, `login --local` is refused once TOTP is enrolled, and a `127.0.0.1` device login fails ([#1784](https://github.com/Hikyo-Org/Hikyo/issues/1784), [#1782](https://github.com/Hikyo-Org/Hikyo/issues/1782), [#1783](https://github.com/Hikyo-Org/Hikyo/issues/1783)). Guide fixed in `stories/fix-docs-quickstart`; CLI messages in `stories/fix-cli-hints`; local TOTP login is a decision.
- **Blocker.** The stable 1.1.0 container cannot run `admin create` without an upgrade bundle, while the docs say no extra settings are needed ([#1633](https://github.com/Hikyo-Org/Hikyo/issues/1633)). Fixed on `dev`; needs a release.
- **Blocker.** The README production command is refused for a missing upgrade bundle ([#1809](https://github.com/Hikyo-Org/Hikyo/issues/1809)). Fixed in `stories/fix-docs-quickstart`.
- **Major.** `install.sh` is undocumented, needs cosign and jq, and downloads about 900 MB with no progress ([#1809](https://github.com/Hikyo-Org/Hikyo/issues/1809), [#1810](https://github.com/Hikyo-Org/Hikyo/issues/1810)).
- **Major.** First start prints no URL or next command, and the login page gives no first-admin guidance ([#1811](https://github.com/Hikyo-Org/Hikyo/issues/1811)).
- **Major.** There is no homelab Compose page, the unattended file needs a proxy that is not included, and the documented container name is wrong ([#1812](https://github.com/Hikyo-Org/Hikyo/issues/1812)).
- **Major.** A 256 MiB first boot OOM-loops silently ([#1789](https://github.com/Hikyo-Org/Hikyo/issues/1789)).
- **Major.** The hosted demo refuses to publish a newly declared key, and at 390 px the matrix shows no key names ([#1808](https://github.com/Hikyo-Org/Hikyo/issues/1808), [#1802](https://github.com/Hikyo-Org/Hikyo/issues/1802)).
- **Major.** After narrowing trusted proxy ranges, audit kept the proxy address; startup settings superseded by managed configuration are ignored silently ([#1787](https://github.com/Hikyo-Org/Hikyo/issues/1787)).

### Instance operator

- **Blocker.** No stable-to-stable upgrade route, and no installed-release mark after an upgrade ([#1422](https://github.com/Hikyo-Org/Hikyo/issues/1422), [#1667](https://github.com/Hikyo-Org/Hikyo/issues/1667)). Help text now states the limit (`stories/fix-cli-hints`).
- **Blocker.** Restore onto a fresh host cannot boot, writes before its trust check, and the docs omit required custody ([#1791](https://github.com/Hikyo-Org/Hikyo/issues/1791)).
- **Blocker.** 50 bad logins OOM-kill a 256 MiB container because the default admission budget exceeds the limit ([#1789](https://github.com/Hikyo-Org/Hikyo/issues/1789)).
- **Major.** A failed migration leaves the service stopped by design; the story expected automatic rollback ([#1814](https://github.com/Hikyo-Org/Hikyo/issues/1814), decision).
- **Major.** No nightly since 8 December; every nightly run fails promotion health and nothing tells users ([#1813](https://github.com/Hikyo-Org/Hikyo/issues/1813)).
- **Major.** The operational listener is absent during migrations, so `/healthz` and `/readyz` refuse connections ([#1790](https://github.com/Hikyo-Org/Hikyo/issues/1790)).
- **Major.** An abandoned instance-configuration apply blocks all applies for 5 minutes, and a node-derived external origin cannot be changed, which blocks pairing ([#1786](https://github.com/Hikyo-Org/Hikyo/issues/1786)).
- **Major.** Adapter and configuration ceremonies open a browser silently and hang on headless hosts ([#1785](https://github.com/Hikyo-Org/Hikyo/issues/1785)). Fixed in `stories/fix-ops-diagnostics`.
- **Major.** One admin's CLI device login approved in the browser hits HTTP 429, and the approval page gives a wrong reason ([#1788](https://github.com/Hikyo-Org/Hikyo/issues/1788)).
- **Major.** `doctor` and `instance-config` say "not found" or "not permitted" where a step-up would fix it ([#1780](https://github.com/Hikyo-Org/Hikyo/issues/1780)). Fixed in `stories/fix-cli-auth-hints`.
- **Major.** Remote pairing names the wrong artifact, and the UI shows reachable and unreachable together ([#1815](https://github.com/Hikyo-Org/Hikyo/issues/1815), [#1681](https://github.com/Hikyo-Org/Hikyo/issues/1681)).
- **Major.** Root key rotation returns an internal error and names a setting that is ignored after adoption ([#1779](https://github.com/Hikyo-Org/Hikyo/issues/1779)). Refusal fixed in `stories/fix-server-refusal-reasons`; docs page in `stories/fix-docs-quickstart`.

### App developer

- **Blocker.** Environment names are refused by `values list`, `diff`, `copy` and `declare`, by contexts and by `.hikyo.json`, while the docs use names ([#1776](https://github.com/Hikyo-Org/Hikyo/issues/1776)).
- **Major.** Multi-line quoted values (PEM keys) are refused by both import parsers ([#1794](https://github.com/Hikyo-Org/Hikyo/issues/1794)); unquoted inline comments stay in the value without warning ([#1795](https://github.com/Hikyo-Org/Hikyo/issues/1795)).
- **Major.** Web import preselects every environment, so one click imports a development file into production, and an empty value aborts the import ([#1793](https://github.com/Hikyo-Org/Hikyo/issues/1793)). Fixed in `stories/fix-web-small`.
- **Major.** Changed values are not named as conflicts on import ([#1796](https://github.com/Hikyo-Org/Hikyo/issues/1796)); web and CLI classify imported keys differently ([#1797](https://github.com/Hikyo-Org/Hikyo/issues/1797), decision).
- **Major.** Approval-required and stale-preview refusals carry no reason ([#1777](https://github.com/Hikyo-Org/Hikyo/issues/1777)). Fixed in `stories/fix-server-refusal-reasons`.
- **Major.** Invalid values stage fine and fail only at publish ([#1799](https://github.com/Hikyo-Org/Hikyo/issues/1799), decision), and there is no way to discard a draft ([#1798](https://github.com/Hikyo-Org/Hikyo/issues/1798)).
- **Major.** `run` without a credential does not mention `hikyo dev session`, and an invalidated developer credential gives a bare "authentication required" ([#1781](https://github.com/Hikyo-Org/Hikyo/issues/1781), [#1780](https://github.com/Hikyo-Org/Hikyo/issues/1780)). Fixed in `stories/fix-cli-hints` and `stories/fix-cli-auth-hints`.
- **Major.** `key rename` goes live without listing consumers, and `env delete` removes an environment with values and history without confirmation ([#1805](https://github.com/Hikyo-Org/Hikyo/issues/1805)).
- **Major.** On a phone the matrix hides key names, and at 200% zoom or in landscape it shows no rows ([#1802](https://github.com/Hikyo-Org/Hikyo/issues/1802)).
- **Major.** The new-key form never infers a type ([#1804](https://github.com/Hikyo-Org/Hikyo/issues/1804)). UI suggestion in `stories/fix-web-small`; examples in `stories/fix-docs-quickstart`.

### Platform engineer and CI pipeline

- **Major.** The operator sends the bootstrap token with its trailing newline, which breaks the documented path ([#1817](https://github.com/Hikyo-Org/Hikyo/issues/1817)). Fixed in `stories/fix-ops-diagnostics`.
- **Major.** The documented Compose `env_file` path uses a variable Hikyo never sets ([#1819](https://github.com/Hikyo-Org/Hikyo/issues/1819)). Docs in `stories/fix-docs-quickstart`; doctor in `stories/fix-ops-diagnostics`.
- **Major.** An environment that ever had an adapter target can never be deleted, which breaks preview teardown ([#1525](https://github.com/Hikyo-Org/Hikyo/issues/1525)).
- **Major.** Encrypted webhooks have no CA or pin option, and an unreachable receiver surfaces as an internal error ([#1820](https://github.com/Hikyo-Org/Hikyo/issues/1820)).
- **Major.** Preview environments need a project-scope reveal grant the CLI cannot complete, and Git-governed projects refuse `env create` ([#1821](https://github.com/Hikyo-Org/Hikyo/issues/1821)).
- **Major.** `definitions apply --commit` refuses a Git SHA as credential-shaped, with an empty detail ([#1778](https://github.com/Hikyo-Org/Hikyo/issues/1778)). Detail fixed in `stories/fix-server-refusal-reasons`; acceptance is a decision.
- **Major.** The chart installs a cluster-wide operator with Secret write by default ([#1818](https://github.com/Hikyo-Org/Hikyo/issues/1818), decision).
- **Major.** Revoked, expired and invalid machine tokens all yield "authentication required" (a deliberate uniform answer); the CLI now adds a local hint ([#1780](https://github.com/Hikyo-Org/Hikyo/issues/1780), `stories/fix-cli-auth-hints`).
- **Major.** `values export` without `--reveal` drops secret keys silently ([#1781](https://github.com/Hikyo-Org/Hikyo/issues/1781)). Fixed in `stories/fix-cli-hints`.
- **Major.** The trust-store error tells CI to use `HIKYO_TRUST_BUNDLE`, which data commands ignore, and there is no GitHub Actions example ([#1822](https://github.com/Hikyo-Org/Hikyo/issues/1822)). Message fixed in `stories/fix-cli-hints`; the rest is a decision.
- **Major.** `pq-ca` fails behind OpenSSL terminators because the Go client omits ML-DSA ([#1823](https://github.com/Hikyo-Org/Hikyo/issues/1823)).
- **Major.** Federation binding refusals lose their reason, and a Forgejo issuer is accepted although help says it is refused ([#1777](https://github.com/Hikyo-Org/Hikyo/issues/1777)). Fixed in `stories/fix-server-refusal-reasons`.

### AI agent through MCP

- **Blocker.** A human cannot publish an agent's staged draft, and drafts do not show their author ([#1800](https://github.com/Hikyo-Org/Hikyo/issues/1800), decision).
- **Major.** Successful MCP read calls are not audited ([#1825](https://github.com/Hikyo-Org/Hikyo/issues/1825), decision).
- **Major.** The Claude Code example targets an endpoint that refuses standard initialisation, and the Codex endpoint does not negotiate the protocol version ([#1824](https://github.com/Hikyo-Org/Hikyo/issues/1824)).
- **Major.** MCP enable flags set in the environment are ignored after adoption without warning ([#1824](https://github.com/Hikyo-Org/Hikyo/issues/1824), [#1787](https://github.com/Hikyo-Org/Hikyo/issues/1787)). Docs note in `stories/fix-docs-quickstart`.

### Org admin and security reviewer

- **Major.** Inviting a new colleague by email sends nothing ([#1238](https://github.com/Hikyo-Org/Hikyo/issues/1238)); accepting an invitation signs the user out everywhere without saying so ([#1829](https://github.com/Hikyo-Org/Hikyo/issues/1829)).
- **Major.** SCIM `active:false` leaves sessions and manual grants alive ([#1831](https://github.com/Hikyo-Org/Hikyo/issues/1831)), and strict post-quantum TLS refuses classical SCIM clients ([#1823](https://github.com/Hikyo-Org/Hikyo/issues/1823)).
- **Major.** The matrix offers edit, clear and declare actions the user cannot perform, and admins without `credential-reset` see a reset button ([#1803](https://github.com/Hikyo-Org/Hikyo/issues/1803)).
- **Major.** The Who can panel omits access-rule holders ([#1474](https://github.com/Hikyo-Org/Hikyo/issues/1474)).
- **Major.** The CLI says only "not permitted" when a step-up would fix it ([#1780](https://github.com/Hikyo-Org/Hikyo/issues/1780)). Fixed in `stories/fix-cli-auth-hints`.
- **Major.** Multi-environment publish into an environment under approval is refused without naming the approval ([#1833](https://github.com/Hikyo-Org/Hikyo/issues/1833), [#1777](https://github.com/Hikyo-Org/Hikyo/issues/1777)).
- **Major.** There is no remove-member action in the browser, the CLI loop can stop half way, and a leaver's personal values survive ([#1832](https://github.com/Hikyo-Org/Hikyo/issues/1832)).
- **Major.** Recovery codes do not work for email-signup accounts ([#1830](https://github.com/Hikyo-Org/Hikyo/issues/1830)).
- **Major.** Developer-credential disclosures are audited with no actor name ([#1828](https://github.com/Hikyo-Org/Hikyo/issues/1828)).
- **Major.** Rotation is refused in environments under an approval policy ([#1834](https://github.com/Hikyo-Org/Hikyo/issues/1834), decision).
- **Major.** A project incident does not hold its scope (a credential minted after open keeps working), and there is no incident list ([#1835](https://github.com/Hikyo-Org/Hikyo/issues/1835), decision).

## Fixes delivered

Nine branches, all signed and DCO signed off, reviewed by an independent Standards and Spec review and re-reviewed after fixes. The three story branches are stacked; the six fix branches are independent and target `dev`. To save CodeRabbit review slots (one per hour, 100 files per PR), the five non-web fix branches were combined into [#1865](https://github.com/Hikyo-Org/Hikyo/pull/1865), and the three story branches plus the activation of nine P0 stories ship as one PR.

| Branch | PR | What | Issues |
|---|---|---|---|
| `stories/harness-postgres` | this PR | A `stories` profile for the end-to-end harness: one native-auth `server --dev` instance on PostgreSQL, seeded with a TOTP-enrolled administrator, a stepped-up session and an organisation. | Base for the framework |
| `stories/framework` (stacked) | this PR | The story format (validated by the pinned assero), the `criterion()` binding, CLI helpers, the `stories:check` script (`assero check`), a README, and the pilot US-CLI-01. | Framework |
| `stories/catalogue` (stacked) | this PR | The 50-story catalogue with hands-on results, known-gap criteria linked to open issues, two more active stories (US-CI-03, US-DEV-03), and this report. | 44 issues referenced by known-gap criteria |
| `stories/fix-cli-hints` | [#1865](https://github.com/Hikyo-Org/Hikyo/pull/1865) | Printed publish hints carry the targeting flags; login and `run` hints name the working command; trust-store and SPKI refusals name the fix; an instance URL resolves to its existing trust entry (read-only); device-login origin mismatch is explained; long socket paths are refused with the limit; export notes omitted secrets; help text corrected. | Closes [#1781](https://github.com/Hikyo-Org/Hikyo/issues/1781), [#1782](https://github.com/Hikyo-Org/Hikyo/issues/1782) |
| `stories/fix-cli-auth-hints` | [#1865](https://github.com/Hikyo-Org/Hikyo/pull/1865) | After a 401, 403 or 404, the CLI appends one hint derived only from its own credential: step-up, session ended, machine credential rejected, developer credential to revoke, or missing audit-read. Server responses are unchanged. | Closes [#1780](https://github.com/Hikyo-Org/Hikyo/issues/1780) |
| `stories/fix-server-refusal-reasons` | [#1865](https://github.com/Hikyo-Org/Hikyo/pull/1865) | Refusals with a precise reason now carry it through the existing safe-detail pattern: approval required, stale preview, federation bindings, definitions apply, root rotation preconditions (409 instead of 500), and enum values for request bodies. MCP schemas stop leaking `required,`. | Refs [#1777](https://github.com/Hikyo-Org/Hikyo/issues/1777), [#1778](https://github.com/Hikyo-Org/Hikyo/issues/1778), [#1779](https://github.com/Hikyo-Org/Hikyo/issues/1779), [#1826](https://github.com/Hikyo-Org/Hikyo/issues/1826) |
| `stories/fix-docs-quickstart` | [#1865](https://github.com/Hikyo-Org/Hikyo/pull/1865) | Docs only. The first-project guide works literally (run end to end against a dev build); installation documents `install.sh` and plain cosign verification; the README production command names every input; export formats, migrating out, ESO mapping, a Git-governed definitions page, declaration examples, homelab Compose corrections, an MCP managed-configuration note and a root key rotation page. | Closes [#1784](https://github.com/Hikyo-Org/Hikyo/issues/1784), [#1809](https://github.com/Hikyo-Org/Hikyo/issues/1809); refs [#1807](https://github.com/Hikyo-Org/Hikyo/issues/1807), [#1804](https://github.com/Hikyo-Org/Hikyo/issues/1804), [#1812](https://github.com/Hikyo-Org/Hikyo/issues/1812), [#1819](https://github.com/Hikyo-Org/Hikyo/issues/1819), [#1824](https://github.com/Hikyo-Org/Hikyo/issues/1824), [#1779](https://github.com/Hikyo-Org/Hikyo/issues/1779), [#1810](https://github.com/Hikyo-Org/Hikyo/issues/1810) |
| `stories/fix-web-small` | [#1856](https://github.com/Hikyo-Org/Hikyo/pull/1856) | Import preselects no environment, imports empty values, and reminds about the plaintext source; the new-key form suggests a type and its footer is truthful; invitation refusal copy; demo install link, reveal note and blocked-publish message (stripped from the production build, verified). | Closes [#1793](https://github.com/Hikyo-Org/Hikyo/issues/1793); refs [#1804](https://github.com/Hikyo-Org/Hikyo/issues/1804), [#1808](https://github.com/Hikyo-Org/Hikyo/issues/1808), [#1829](https://github.com/Hikyo-Org/Hikyo/issues/1829) |
| `stories/fix-ops-diagnostics` | [#1865](https://github.com/Hikyo-Org/Hikyo/pull/1865) | Browser-only ceremonies announce themselves and refuse on headless hosts; `restore drill -o json` writes to stdout; doctor remedies name real settings; `compose doctor` works offline and warns that tmpfs is unverifiable off Linux; the operator trims the bootstrap token. | Closes [#1785](https://github.com/Hikyo-Org/Hikyo/issues/1785), [#1792](https://github.com/Hikyo-Org/Hikyo/issues/1792); refs [#1817](https://github.com/Hikyo-Org/Hikyo/issues/1817), [#1819](https://github.com/Hikyo-Org/Hikyo/issues/1819) |

Visible changes to note for release notes: `hikyo restore drill -o json` now writes to stdout instead of stderr, ceremonies on headless hosts fail fast, and `doctor --evidence` implies JSON output.

Left out on purpose: the commit-SHA exemption ([#1778](https://github.com/Hikyo-Org/Hikyo/issues/1778)), local TOTP login ([#1783](https://github.com/Hikyo-Org/Hikyo/issues/1783)), email recovery ([#1830](https://github.com/Hikyo-Org/Hikyo/issues/1830)), carrying the invitation token through sign-in ([#1829](https://github.com/Hikyo-Org/Hikyo/issues/1829)), honouring `HIKYO_TRUST_BUNDLE` on lookup ([#1822](https://github.com/Hikyo-Org/Hikyo/issues/1822)) and admission sizing ([#1789](https://github.com/Hikyo-Org/Hikyo/issues/1789)). Each changes an authentication, trust or admission rule and needs an owner decision or a security review first. The validate-tool annotation on [#1826](https://github.com/Hikyo-Org/Hikyo/issues/1826) needs an amendment to the MCP write decision record.

## The framework

### Defining a story

A story is one Markdown file, `web/e2e/stories/US-<AREA>-NN-<slug>.md`, with YAML front matter: `id`, `title`, `persona`, `priority` (P0, P1 or P2), `status` (`draft` or `active`), `surfaces` (`web`, `cli`, `api`, `mcp`, `operator`, `compose`, `install`, `desktop`) and a list of criteria. The body states the story, the assumptions users bring, the journey, clash notes and the hands-on result. IDs are never reused.

Each criterion has a `mode`, and each story lists its `targets` (`[dev]`, the one instance the suite provisions):

| `mode` | Meaning |
|---|---|
| `auto` | A test in the spec asserts it. |
| `manual` | A person verifies it elsewhere; needs a `reason`. |
| `known-gap` | Broken today; the test must fail; needs an open `issue`. |
| `todo` | Not yet written, or awaiting an owner decision. Allowed only in draft stories. |

An active story has a spec of the same stem. `criterion('US-DEV-05/AC1', ...)` creates one Playwright test titled with its key, `US-DEV-05/AC1`, tagged with the story id. Each story uses its own persona and CLI home and cleans up in `afterAll`. The runner drives the browser, the CLI binary and the API; the other surfaces are documented journeys.

### Running stories

The README in `web/e2e/stories/` has the full steps: start the disposable PostgreSQL with `./scripts/ci/start-ci-postgres.sh`, build the SPA, then run `pnpm --dir web run stories` (assero run through the pinned tool; optionally `--story US-DEV-05`, `--priority P0` or `--issue 1234`; `stories` forwards these flags to `assero run`). The database must be empty for each run. `HIKYO_E2E_BINARY` runs a prebuilt binary. The harness raises the per-IP pre-auth allowance, because personas share one loopback address; criteria about rate limits need their own instance.

### Known-gap semantics

A `known-gap` criterion fails normally, with `known gap #<issue>` in its assertion message (assero contract section 3: tests never invert their result). Assero reads the issue from the failure and reports `gap-open`; when someone fixes the behaviour the test passes, assero reports `gap-fixed` and fails the run. That is the cue to change the criterion to `auto` and close the issue in the same pull request. Because any failure would read as the gap, all setup happens outside the criterion body and the gap is the last and only assertion, so a setup failure cannot pass as the expected one.

### Assero

The catalogue format and the runner are [assero's](https://dunky13.github.io/assero/): its core binary owns the catalogue validation, verdicts and run log while tests stay in Playwright. Assero is pinned at v0.0.2 in `scripts/ci/assero-version` and built by `scripts/ci/run-go-tool.sh assero` like the other pinned Go tools (module `github.com/Dunky13/assero`, MPL-2.0). `web/assero.yaml` declares the `dev` target and the `stories` suite. `pnpm --dir web run stories` is `assero run --config assero.yaml --target dev` and `pnpm --dir web run stories:check` is `assero check --config assero.yaml`; each forwards extra arguments to its assero command: `stories` takes `run` flags such as `--story`, `stories:check` takes `check` flags such as `--issues`, and neither accepts the other's. Criteria are declared with their full key (`criterion('US-DEV-05/AC1', ...)`) so assero's source scan finds them. The Playwright helper `@dunky13/assero-playwright` 0.0.2 supplies `criterion`, `test` and the worker-scoped `setupOnce`. Its GitHub Packages publish failed, so `web/package.json` pins the release tarball URL and `pnpm-lock.yaml` records the integrity (checked against the signed release `checksums.txt`). Its peer range `@playwright/test ^1.66.0` is not met by the pinned 1.62.1 (`pnpm peers check` reports it; installs stay quiet). The helper uses no Playwright API newer than 1.62.1 and the suite runs green on it; assero has been asked to widen the range, otherwise the pin moves with the next Playwright bump. `tenant.ts` keeps only the Hikyo glue: personas, persisted browser sessions, structured setup values and a `browserOf` shim, because the helper does not type the worker-scoped `browser` fixture for criterion bodies.

`assero check` replaced Hikyo's own schema, parser and drift check. It validates the front matter, ids, modes, issue and reason requirements, surfaces and targets, duplicate ids, file names, the one-key-per-test pairing and (with `--issues`) closed known-gap issues. The one rule it lacks, spec files named after their story file, is a small unit test (`pairing.test.ts`).

### CI job

The `stories` job is not in this change. Dev admission refuses CI definition changes: they land through `main` first and reach `dev` through the `nightly-promote` backmerge. The job also needs the stories framework on `main`. It is tracked, with its reviewed patch, in [#1872](https://github.com/Hikyo-Org/Hikyo/issues/1872): it lands after this PR reaches `main` through a promotion, as a non-required (`indirect`) job that reuses the app build and a disposable PostgreSQL. Until then, run the stories locally (see the stories README). No existing `dev` lane can run `assero check` without a CI definition change: the frontend lane has Node and pnpm but no Go, and the Go lanes do not select `web/e2e/stories` changes. The `stories` job therefore also needs an `assero check` step (`./scripts/ci/run-go-tool.sh assero check --config web/assero.yaml`, on `web/e2e/stories/**`, `web/assero.yaml` and `scripts/ci/assero-version` changes); only the `pairing.test.ts` unit test runs in the web unit lane today.

One flake was found and fixed at its root cause before delivery: US-DEV-03 AC6 signed in a second time and spent one TOTP time step waiting, which pushed the known-gap test past the default timeout in two of five runs. The test now reuses the session from `beforeAll`; no timeout or retry was changed. Three runs after the fix passed.

## Remaining work and next steps

1. **Land the pull requests.** [#1865](https://github.com/Hikyo-Org/Hikyo/pull/1865) (CLI, server, ops and docs fixes), [#1856](https://github.com/Hikyo-Org/Hikyo/pull/1856) (web fixes) and this PR (framework, catalogue and 12 executable stories) into `dev`.
2. **Add the `stories` CI job through `main`** once this PR is promoted, then promote it to required after 10 consecutive green runs on `dev` ([#1872](https://github.com/Hikyo-Org/Hikyo/issues/1872)).
3. **Activate more stories.** The nine runnable P0 stories are active in this PR. Next: a Compose or container fixture so the install and operate P0 stories (US-EVAL-02, US-EVAL-04, US-OPS-01, US-OPS-02, US-OPS-04) can run, then the P1 stories in catalogue order. Run `pnpm --dir web exec vitest run --project unit e2e/stories`, `pnpm --dir web run stories:check` and the story itself before activating.
4. **Flip known gaps as issues close.** When a fix lands, run `pnpm --dir web run stories:check --issues`, change the matching `known-gap` criteria to `auto`, and close the issue in the same pull request.
5. **Take owner decisions.** The open product calls, each with its recommendation in the table above, in suggested order:
   1. [#1800](https://github.com/Hikyo-Org/Hikyo/issues/1800) agent-draft publish: recommend option A (explicit publish of named versions after a masked diff).
   2. [#1422](https://github.com/Hikyo-Org/Hikyo/issues/1422) stable upgrades: recommend building the owner-backed single-host route for SQLite and PostgreSQL, with stop-and-recover on failure ([#1814](https://github.com/Hikyo-Org/Hikyo/issues/1814)).
   3. [#1783](https://github.com/Hikyo-Org/Hikyo/issues/1783) local TOTP login: recommend option A (a terminal TOTP prompt).
   4. [#1778](https://github.com/Hikyo-Org/Hikyo/issues/1778) commit SHA screening: recommend accepting 40 or 64 hex characters for `--commit` only.
   5. [#1791](https://github.com/Hikyo-Org/Hikyo/issues/1791) restore custody, [#1813](https://github.com/Hikyo-Org/Hikyo/issues/1813) nightly versioning, [#1776](https://github.com/Hikyo-Org/Hikyo/issues/1776) name resolution, [#1797](https://github.com/Hikyo-Org/Hikyo/issues/1797) import classification and [#1799](https://github.com/Hikyo-Org/Hikyo/issues/1799) validation at stage.
   6. [#1834](https://github.com/Hikyo-Org/Hikyo/issues/1834) rotation under approval, [#1825](https://github.com/Hikyo-Org/Hikyo/issues/1825) MCP read audit, [#1831](https://github.com/Hikyo-Org/Hikyo/issues/1831) SCIM suspension, [#1835](https://github.com/Hikyo-Org/Hikyo/issues/1835) incident hold, [#1818](https://github.com/Hikyo-Org/Hikyo/issues/1818) chart defaults, [#1822](https://github.com/Hikyo-Org/Hikyo/issues/1822) trust bundle, [#1823](https://github.com/Hikyo-Org/Hikyo/issues/1823) TLS interop, [#1779](https://github.com/Hikyo-Org/Hikyo/issues/1779) root rotation, [#1805](https://github.com/Hikyo-Org/Hikyo/issues/1805) delete confirmation, [#1816](https://github.com/Hikyo-Org/Hikyo/issues/1816) key limit message, [#1829](https://github.com/Hikyo-Org/Hikyo/issues/1829) invitation token and [#1808](https://github.com/Hikyo-Org/Hikyo/issues/1808) demo banner.
   7. The two clash questions still open: a "save and publish" shortcut, and whether the web UI may trigger upgrades.
6. **Next small fixes.** [#1795](https://github.com/Hikyo-Org/Hikyo/issues/1795), [#1815](https://github.com/Hikyo-Org/Hikyo/issues/1815), [#1827](https://github.com/Hikyo-Org/Hikyo/issues/1827) and [#1836](https://github.com/Hikyo-Org/Hikyo/issues/1836) are small, but their fix sites were not fully verified; verify and batch them next. Then take the medium items in priority order, starting with [#1789](https://github.com/Hikyo-Org/Hikyo/issues/1789), [#1790](https://github.com/Hikyo-Org/Hikyo/issues/1790), [#1788](https://github.com/Hikyo-Org/Hikyo/issues/1788) and [#1786](https://github.com/Hikyo-Org/Hikyo/issues/1786).
7. **Release work.** Cut a stable release that includes the fix for [#1633](https://github.com/Hikyo-Org/Hikyo/issues/1633), unblock nightly promotion ([#1813](https://github.com/Hikyo-Org/Hikyo/issues/1813)), and redeploy the hosted demo so it matches `dev` ([#1808](https://github.com/Hikyo-Org/Hikyo/issues/1808)).
8. **Cover what the hunt could not test.** Run US-OPS-02 on a Linux systemd host once [#1422](https://github.com/Hikyo-Org/Hikyo/issues/1422) lands, US-OPS-06 on a real k3s cluster with Flux, US-ORG-02 against a real identity provider pushing SCIM, passkey criteria with a virtual authenticator, US-UI-02 against a built desktop app, and US-SEC-03 with a PostgreSQL provider on TLS `verify-full`.

## Evidence and provenance

### Models

- Discovery (owner intents, surfaces, peer expectations, claims), story authoring, the hands-on hunt and triage: Claude Opus 5.5.
- Implementation of the framework, catalogue and fix branches: Claude Sonnet 5.5.
- Independent reviews, re-reviews and verification: Claude Opus 5.5.
- Advisor: Fable 5.2.

No other provider reviewed this work. All reviews were same-provider, independent-context Standards and Spec reviews.

### Evidence

The hunt notes hold, per story and criterion, the exact commands, output excerpts, screenshots where the UI was the finding, repro steps and suspected root causes. Each filed issue carries its repro and the covered gap ids.

### Verified locally

- Unit tests for the framework and catalogue (Vitest), web typecheck and lint, and `stories:check` (50 stories, 12 runnable criteria).
- The full story suite on a disposable PostgreSQL 18 against a `-tags ui` binary: 5 runs before the flake fix (2 failed on the timeout described above) and 3 runs after it, all green.
- Each known-gap test was proved both ways locally (it fails at the gap, and reports "Expected to fail, but passed" when flipped); the local edits were reverted.
- Fix branches: Go tests with `-p 2`, golden help regeneration, Vitest and Storybook builds, a docs site build, the first-project guide run end to end against a dev build, cosign verification checked live against v1.1.0, and demo copy confirmed absent from the production web build and present in Storybook.
- Harness: the existing login flow suite (42 passed) and the security campaign (3 passed) after the harness changes.

### Not yet verified

- The `stories` CI job has not run on hosted CI yet; it lands through `main` (#1872).
- The prebuilt binary used for the catalogue runs was built from an earlier `dev`, not from the catalogue branch itself.
- The hunt verdicts reflect the 12 December build; criteria marked `todo` were not re-tested against later commits.
