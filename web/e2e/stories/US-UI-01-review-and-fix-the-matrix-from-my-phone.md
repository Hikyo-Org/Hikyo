---
id: US-UI-01
title: "Review and fix the matrix from my phone"
persona: "app developer / org admin on mobile"
priority: P1
status: draft
surfaces: [web]
criteria:
  - id: AC1
    text: "Key names are readable on a 390 px viewport after widening the first column."
    check: todo
  - id: AC2
    text: "Set/absent/draft states are distinguishable without color."
    check: todo
  - id: AC3
    text: "Publish with a passkey works on mobile Safari and Chrome."
    check: todo
  - id: AC4
    text: "At 200% zoom no action becomes unreachable."
    check: known-gap
    issue: 1802
  - id: AC5
    text: "Long values do not break table layout."
    check: todo
  - id: AC6
    text: "The widen control is labelled and discoverable, or key names are visible by default."
    check: known-gap
    issue: 1802
---
As someone on call with only a phone, I want to read the matrix, see which keys are missing where, and stage a fix so that I do not need a laptop for small changes.

## Assumptions users bring

- Responsive web UI; long key names readable; row actions reachable by thumb.

## Journey

1. Open the matrix on a phone.
2. Widen the key column to read names; reset it.
3. Hide environments to focus on production.
4. Tap an absent cell, stage a value, publish with passkey.
5. Zoom to 200% and keep using it.

## Hands-on result (2026-12-12)

- AC1: WORKS, CONFUSING default
- AC2: WORKS
- AC3: NOT-TESTED (passkey)
- AC4: BROKEN (gap: #1802)
- AC5: WORKS
- AC6: found broken or missing in the hunt (extra check) (gap: #1802)
