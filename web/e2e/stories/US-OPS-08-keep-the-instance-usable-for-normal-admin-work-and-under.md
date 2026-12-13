---
id: US-OPS-08
title: "Keep the instance usable for normal admin work and under login bursts"
persona: "instance operator"
priority: P1
status: draft
surfaces: [web, api, compose]
criteria:
  - id: AC1
    text: "Normal UI use by one admin produces no 429 responses."
    check: known-gap
    issue: 1788
  - id: AC2
    text: "A 429 carries a retry time and the UI shows a readable message, not a broken page."
    check: todo
  - id: AC3
    text: "A tab reconnects with backoff after a restart and stops retrying when the session is gone."
    check: todo
  - id: AC4
    text: "A burst of unauthenticated logins does not OOM a 256 MiB-limited instance; legitimate sign-in works afterwards."
    check: known-gap
    issue: 1789
---
As an operator, I want normal use of the UI never to hit rate limits or reconnect loops, and a burst of failed logins never to take the instance down, so that I can fix things when it matters.

## Assumptions users bring

- Rate limits only hit abusers; the app reconnects quietly.

## Journey

1. One admin works in two tabs (matrix and audit) for ten minutes.
2. Leave a tab open across a server restart.
3. Fire a burst of unauthenticated login attempts at a 256 MiB-limited container.

## Hands-on result (2026-12-12)

- AC1: BROKEN (gap: #1788)
- AC2: WORKS (partial)
- AC3: WORKS / NOT-TESTED
- AC4: BROKEN (blocker) (gap: #1789)
