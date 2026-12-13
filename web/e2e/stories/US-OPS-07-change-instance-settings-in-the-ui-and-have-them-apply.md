---
id: US-OPS-07
title: "Change instance settings in the UI and have them apply without a restart"
persona: "instance operator"
priority: P1
status: draft
surfaces: [web, cli]
criteria:
  - id: AC1
    text: "Applied settings take effect without a process restart, and the UI shows which settings need a restart if any."
    check: todo
  - id: AC2
    text: "`instance-config status` prints the revision and generation that `apply` and `test-email` need."
    check: todo
  - id: AC3
    text: "A test email is sent without exposing verification links."
    check: todo
  - id: AC4
    text: "An invalid setting is refused at validation, before apply."
    check: todo
  - id: AC5
    text: "Hitting the key limit is refused with a message naming the capacity setting."
    check: todo
  - id: AC6
    text: "The built-in org explains why machine access, adapters and extra projects are unavailable there."
    check: todo
  - id: AC7
    text: "Changing the public origin after first boot works."
    check: known-gap
    issue: 1786
  - id: AC8
    text: "An abandoned apply does not block further applies for five minutes."
    check: known-gap
    issue: 1786
---
As an operator, I want to change mail and notification settings in the web UI and apply them live so that I do not have to edit env files and restart containers for routine config.

## Assumptions users bring

- An admin settings page; changes save immediately; test-email button.

## Journey

1. Open `/instance/config` (mail under `/instance`).
2. Edit SMTP settings (values in the protected self-config project).
3. Publish and reauthenticate.
4. Apply; `hikyo instance-config status`, then `hikyo instance-config apply --revision N --expected-generation N`.
5. `hikyo instance-config test-email --revision N --expected-generation N --to ADDRESS`, or the UI test button.
6. Raise a project's key limit with `hikyo project capacity set --max-keys N` (or Project settings) and see it take effect.

## Hands-on result (2026-12-12)

- AC1: WORKS
- AC2: CONFUSING
- AC3: WORKS
- AC4: WORKS (minor CONFUSING)
- AC5: CONFUSING
- AC6: WORKS (partial)
- AC7: found broken or missing in the hunt (extra check) (gap: #1786)
- AC8: found broken or missing in the hunt (extra check) (gap: #1786)
