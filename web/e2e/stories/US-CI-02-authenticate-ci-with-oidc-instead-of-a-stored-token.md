---
id: US-CI-02
title: "Authenticate CI with OIDC instead of a stored token"
persona: "CI pipeline"
priority: P1
status: draft
surfaces: [cli, api, web]
targets: [dev]
criteria:
  - id: AC1
    text: "A matching job gets a short-lived credential without any stored Hikyo secret."
    mode: todo
  - id: AC2
    text: "An instance admin can diagnose the failed claim without the tenant audit revealing it."
    mode: todo
  - id: AC3
    text: "Creating a binding without every required immutable pin is refused and names the missing pin."
    mode: known-gap
    issue: 1777
  - id: AC4
    text: "Registering a Forgejo issuer is refused with the reason (no immutable repository id) and a pointer to the stored-credential path (US-CI-01)."
    mode: known-gap
    issue: 1777
  - id: AC5
    text: "Docs give a copy-paste GitHub Actions workflow example."
    mode: known-gap
    issue: 1822
  - id: AC6
    text: "Enhancement, owner decision: the UI warns when a binding reaches a production environment."
    mode: todo
---
As a CI pipeline on GitHub Actions, I want to exchange my job's OIDC token for short-lived Hikyo access bound to repository, workflow and protected ref so that a leaked repo secret or a stolen GitHub credential cannot pull production secrets.

## Assumptions users bring

- Works like AWS/Vault JWT auth; works on Forgejo Actions too; configure trust once.

## Journey

1. Instance admin: `hikyo instance-config federation-issuer add --issuer https://token.actions.githubusercontent.com --type github-actions --refuse-audience <aud>`.
2. Org admin: `hikyo sa binding create --sa <id> --issuer <url> --subject <sub> --audience <aud> --claim repository_id=... --claim job_workflow_ref=...` (all required pins).
3. CI job requests its OIDC token and exchanges it.
4. Exports staging values.
5. A job from a fork, an unprotected ref or another workflow tries the same.
6. A Forgejo admin tries to register a Forgejo issuer.

## Clash notes

- Forgejo users (including the owner's own CI) expect OIDC; Hikyo refuses Forgejo issuers on purpose. **Decision: (a)** test the named refusal; do not assert Forgejo support.

## Hands-on result (2026-12-12)

- AC1: WORKS: the GitHub-shaped JWT is presented directly as `HIKYO_TOKEN`; export succeeds. A trust bundle is still a stored (non-secret) input.
- AC2: Refusal WORKS (event_name=pull_request_target, ref_protected=false, other workflow, repository_id change, wrong aud, self-hosted: all refused). Audit MISSING detail: every row is `identity.federation_refused {"cause":"unbound"}`.
- AC3: BROKEN: refused, but CLI and API say only `the request does not satisfy the API contract` (`{"code":"bad_request","detail":"body"}` on the wire). Same opaque text for a numeric pin, a refused audience and a Forgejo binding. (gap: #1777)
- AC4: BROKEN: `federation-issuer add --type forgejo` succeeds (`fis_…`, type forgejo) although `--help` lists only `kubernetes|github-actions` and says "Forgejo issuers are refused". The binding is refused, but the CLI shows the opaque contract error. The web binding dialog does explain it ("Forgejo Actions is unavailable … Deployment adapters remain supported"), pointing at adapters, not at the bearer path. (gap: #1777)
- AC5: MISSING: `machine-identities.mdx` covers issuer/binding flags but never shows `permissions: id-token: write`, requesting the token with the binding audience, passing it as `HIKYO_TOKEN`, or provisioning the trust bundle. (gap: #1822)
- AC6: MISSING: the binding dialog has no environment warning. Enhancement, owner decision (#1822).
