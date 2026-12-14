---
id: US-PLAT-03
title: "Push published values to CI secret stores and webhooks"
persona: "platform engineer"
priority: P1
status: draft
surfaces: [cli, web, api]
targets: [dev]
criteria:
  - id: AC1
    text: "Plan shows name changes without reading values."
    mode: todo
  - id: AC2
    text: "Adopting existing names does not create duplicate conflicts."
    mode: todo
  - id: AC3
    text: "A deleted adapter can be recreated at the same origin."
    mode: todo
  - id: AC4
    text: "Deleting an environment bound to an adapter either works or explains exactly what must be removed first."
    mode: known-gap
    issue: 1525
  - id: AC5
    text: "Docs mark each adapter's qualification status consistently with the README."
    mode: todo
  - id: AC6
    text: "For the encrypted webhook, a released reference receiver or a documented receiver contract exists."
    mode: todo
---
As a platform engineer, I want Hikyo to push published values into GitHub Actions, Forgejo, GitLab, Vault KV or a webhook so that third-party platforms stay in sync without anyone copying secrets.

## Assumptions users bring

- Sync is one toggle; existing destination secrets are adopted; deleting a sync is clean.
- Receivers must present an OS-trusted certificate today; the trust model is stated in the docs (#1820). Adapter writes need a browser on the CLI host.

## Journey

1. `/adapters` → new GitHub Actions or Forgejo adapter with a scoped token.
2. `hikyo adapter test --target <target-id>`.
3. Adopt existing destination names.
4. `hikyo adapter plan --target <target-id>`, then sync.
5. Publish a change; see it pushed.
6. Pause, resume, delete and recreate at the same origin.
7. Encrypted webhook: activate origin as instance admin; write your own receiver.

## Hands-on result (2026-12-12)

- AC1: WORKS (fake provider). `adapter plan` listed `secret DB_PASSWORD create`, `variable LOG_LEVEL unknown-until-sync`, with no values.
- AC2: WORKS with `--artifact apl_...`; the plan then showed `update` for both names. CONFUSING: adopting by names alone fails with `adoption requires exactly one eligible exact-match artifact; found 0`, while `adapter plan` shows both names as conflicts.
- AC3: WORKS (#744 regression check). `adapter delete` then `adapter create` at `https://git.example.com` converged at revision 8. Publish auto-pushed (revision 7 to 8). Pause and resume work; resume queued a catch-up job.
- AC4: BROKEN: an environment with any adapter history can never be deleted. After `adapter target remove` the refusal is unchanged and names target ids but no remedy. (gap: #1525)
- AC5: CONFUSING: the README lists Cloudflare and AWS Secrets Manager as fully implemented while `deployment-adapters.mdx` says neither is production-qualified, and the README delivery row and `hikyo adapter --help` omit `encrypted-webhook`.
- AC6: WORKS on paper: `docs/spec/encrypted-webhook.md` plus `cmd/hikyo-receiver-example`. Its own header says "not a release artifact". Runtime delivery NOT-TESTED.
