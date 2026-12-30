---
id: US-ORG-02
title: "Connect our identity provider, provision with SCIM, offboard cleanly"
persona: "org admin"
priority: P1
status: draft
surfaces: [web, cli, api]
targets: [dev]
criteria:
  - id: AC1
    text: "Each listed IdP has a step-by-step guide that a tester can follow to a working sign-in."
    mode: todo
  - id: AC2
    text: "SCIM `active:false` suspends the account and revokes its sessions and developer credentials at the next request."
    mode: known-gap
    issue: 1831
  - id: AC3
    text: "The last org admin cannot be removed by SCIM."
    mode: todo
  - id: AC4
    text: "Unsupported SCIM operations (Bulk, `/Me`, `.search`, sort) return a clear NotImplemented and are not advertised as supported."
    mode: todo
  - id: AC5
    text: "The offboarding report lists the secrets the person received."
    mode: todo
---
As an org admin, I want to connect Okta/Keycloak/Clerk/Entra for sign-in and SCIM for provisioning so that people join and leave Hikyo when they join and leave the company, without paying for an enterprise tier.

## Assumptions users bring

- SSO is a settings form; SCIM URL plus token; deprovision revokes sessions and tokens immediately.

## Journey

1. Instance admin adds an OIDC or SAML provider at `/instance` following the provider guide.
2. Users sign in via the provider.
3. Instance admin creates the SCIM binding; the org admin maps groups to roles.
4. IdP pushes users and groups.
5. Deactivate a user in the IdP.
6. Review `/offboarding-report` for that user (personal values, credentials they minted).

## Hands-on result (2026-12-12)

- AC1: CONFUSING (OIDC guides exist; no IdP-side SCIM guides; OIDC provider has no CLI create)
- AC2: BROKEN vs story / DECISION in code. (gap: #1831)
- AC3: NOT-TESTED conclusively.
- AC4: WORKS.
- AC5: WORKS (the report lists the shared keys the person is recorded as receiving, with the last receipt and whether the value changed since, plus the service accounts they created; its evidence window and limits print to stderr)
