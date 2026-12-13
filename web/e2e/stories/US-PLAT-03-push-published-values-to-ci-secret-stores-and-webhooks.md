---
id: US-PLAT-03
title: "Push published values to CI secret stores and webhooks"
persona: "platform engineer"
priority: P1
status: draft
surfaces: [cli, web, api]
criteria:
  - id: AC1
    text: "Plan shows name changes without reading values."
    check: todo
  - id: AC2
    text: "Adopting existing names does not create duplicate conflicts."
    check: todo
  - id: AC3
    text: "A deleted adapter can be recreated at the same origin."
    check: todo
  - id: AC4
    text: "Deleting an environment bound to an adapter either works or explains exactly what must be removed first."
    check: known-gap
    issue: 1525
  - id: AC5
    text: "Docs mark each adapter's qualification status consistently with the README."
    check: todo
  - id: AC6
    text: "For the encrypted webhook, a released reference receiver or a documented receiver contract exists."
    check: todo
---
As a platform engineer, I want Hikyo to push published values into GitHub Actions, Forgejo, GitLab, Vault KV or a webhook so that third-party platforms stay in sync without anyone copying secrets.

## Assumptions users bring

- Sync is one toggle; existing destination secrets are adopted; deleting a sync is clean.
- Receivers must present an OS-trusted certificate today; the trust model is stated in the docs (#1820). Adapter writes need a browser on the CLI host.

## Journey

1. `/adapters` → new GitHub Actions or Forgejo adapter with a scoped token.
2. `hikyo adapter test`.
3. Adopt existing destination names.
4. `hikyo adapter plan`, then sync.
5. Publish a change; see it pushed.
6. Pause, resume, delete and recreate at the same origin.
7. Encrypted webhook: activate origin as instance admin; write your own receiver.

## Hands-on result (2026-12-12)

- AC1: WORKS (fake provider)
- AC2: WORKS with `--artifact apl_...`; the plan then showed `update` for both names
- AC3: WORKS (#744 regression check)
- AC4: BROKEN (gap: #1525)
- AC5: CONFUSING
- AC6: WORKS on paper: `docs/spec/encrypted-webhook.md` plus `cmd/hikyo-receiver-example`
