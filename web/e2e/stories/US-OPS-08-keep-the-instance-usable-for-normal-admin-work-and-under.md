---
id: US-OPS-08
title: "Keep the instance usable for normal admin work and under login bursts"
persona: "instance operator"
priority: P1
status: draft
surfaces: [web, api, compose]
targets: [dev]
criteria:
  - id: AC1
    text: "Normal UI use by one admin produces no 429 responses."
    mode: known-gap
    issue: 1788
  - id: AC2
    text: "A 429 carries a retry time and the UI shows a readable message, not a broken page."
    mode: todo
  - id: AC3
    text: "A tab reconnects with backoff after a restart and stops retrying when the session is gone."
    mode: todo
  - id: AC4
    text: "A burst of unauthenticated logins does not OOM a 256 MiB-limited instance; legitimate sign-in works afterwards."
    mode: known-gap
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

- AC1: BROKEN: Two tabs (matrix + org audit) for 200 s across a restart: 304 API responses, zero 429. But the normal "CLI device login approved in the browser" flow by one admin hit 429 twice on S: `approveCLILogin code=too_many_requests` right after browser sign-in, then `pollCLIDevice` 429 about once a minute; the approval page showed `Sign-in could not be completed. This request may have expired, already been used, or belong to a different account` (wrong reason). Same on first attempt: `showCLILoginTransaction` 429. Device polling (5 s) and approval appear to share the pre-auth per-IP budget. (gap: #1788)
- AC2: WORKS (partial): Login burst: 40x `429` with `Retry-After: 60`; login page: `Too many attempts right now. Wait a moment and try again.` (no time). CLI device flow honours Retry-After. Approval page: wrong message (row above).
- AC3: WORKS / NOT-TESTED: 20 s outage: failed polls at ~1, 2, 4, 8 s backoff; recovered on restart. "Stops when the session is gone" not tested. Minor noise: `/events` 404 on the system config project and `/orgs/{id}/audit` 404 (no `audit-read`) are re-polled indefinitely.
- AC4: BROKEN (blocker): Container `--memory 256m` (`hikyo-g4:dev2`), 50 parallel bad logins: `OOMKilled=true`, 40 got 429, 10 got no response. Boot had warned `container memory limit cannot hold the pre-authentication admission budget plus the working set ... admission_budget_mib=272` but served anyway. Default `HIKYO_ADMISSION_BUDGET_MIB=272` is above the whole container. With `HIKYO_ADMISSION_BUDGET_MIB=80` the same burst survived (238.8/256 MiB, 10x401 + 40x429). That warning also printed 272 when 80 was set (`internal/app/memlimit.go:37-44` reads the budget before env/managed values apply). On macOS (no limit) RSS went 28 MB to 607 MB after one burst. A same-IP legitimate admin is refused 429 for up to 60 s after a burst (expected for per-IP). (gap: #1789)
