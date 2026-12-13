---
id: US-UI-01
title: "Review and fix the matrix from my phone"
persona: "app developer / org admin on mobile"
priority: P1
status: draft
surfaces: [web]
targets: [dev]
criteria:
  - id: AC1
    text: "Key names are readable on a 390 px viewport after widening the first column."
    mode: todo
  - id: AC2
    text: "Set/absent/draft states are distinguishable without color."
    mode: todo
  - id: AC3
    text: "Publish with a passkey works on mobile Safari and Chrome."
    mode: todo
  - id: AC4
    text: "At 200% zoom no action becomes unreachable."
    mode: known-gap
    issue: 1802
  - id: AC5
    text: "Long values do not break table layout."
    mode: todo
  - id: AC6
    text: "The widen control is labelled and discoverable, or key names are visible by default."
    mode: known-gap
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

- AC1: WORKS, CONFUSING default: Default shows icon-only rows; tapping the unlabeled 44x59 separator fits the names.
- AC2: WORKS: `· absent` text, draft icon, accessible "unpublished draft".
- AC3: NOT-TESTED (passkey): Tap absent cell → value → Save (44 px targets) → Publish drafts → Publish selected worked on emulated mobile Chromium for an unprotected env ("Published atomically: staging r35"). No passkey, no WebKit.
- AC4: BROKEN: At 195x422 CSS px (390x844 at 200%) and at 844x390 landscape the table renders only its header: 0 value cells. 320x568 and 195x844 work. (gap: #1802)
- AC5: WORKS: Values ellipsised in cells.
- AC6: found broken or missing in the hunt (extra check) (gap: #1802)
