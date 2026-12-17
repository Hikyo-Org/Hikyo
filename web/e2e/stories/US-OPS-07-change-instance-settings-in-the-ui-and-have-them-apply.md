---
id: US-OPS-07
title: "Change instance settings in the UI and have them apply without a restart"
persona: "instance operator"
priority: P1
status: draft
surfaces: [web, cli]
targets: [dev]
criteria:
  - id: AC1
    text: "Applied settings take effect without a process restart, and the UI shows which settings need a restart if any."
    mode: todo
  - id: AC2
    text: "`instance-config status` prints the revision and generation that `apply` and `test-email` need."
    mode: todo
  - id: AC3
    text: "A test email is sent without exposing verification links."
    mode: todo
  - id: AC4
    text: "An invalid setting is refused at validation, before apply."
    mode: todo
  - id: AC5
    text: "Hitting the key limit is refused with a message naming the capacity setting."
    mode: todo
  - id: AC6
    text: "The built-in org explains why machine access, adapters and extra projects are unavailable there."
    mode: todo
  - id: AC7
    text: "Changing the public origin after first boot works."
    mode: known-gap
    issue: 1786
  - id: AC8
    text: "An abandoned apply does not block further applies for five minutes."
    mode: known-gap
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

- AC1: WORKS: Published r3 (mail group, `HIKYO_DEFAULT_KEYS_PER_PROJECT=2`, reauth 600) and applied via CLI + browser authorization: `Prepared configuration apply; no controlled deployment rollout is required`; status `active gen 2 r3`; `project capacity get` showed default 2 immediately; server PID uptime unbroken. UI dialog says `Reload live: prepared settings take effect after the current operations drain.`
- AC2: CONFUSING: Table shows `GENERATION` and `DESIRED REVISION` only; the published revision to apply (`latest_revision: 2/3`) appears only in `-o json` (`internal/cli/self_config.go:162`).
- AC3: WORKS: `test-email --revision 3 --expected-generation 2 --to ops@example.test` -> `SENT true`; STARTTLS sink received `Subject: Hikyo configuration test`, plain text, no links.
- AC4: WORKS (minor CONFUSING): `HIKYO_MAIL_TLS=lots` refused at publish: `value is not one of the 2 declared enum members` (does not list `implicit`/`starttls`).
- AC5: CONFUSING: Third key with capacity 2: `a structural bound was reached: a project holds at most 50 environments, declares keys within its effective project key capacity, ...`; no setting or `project capacity set` named. Deliberate single message (`internal/server/errors.go:41-57`).
- AC6: WORKS (partial): Projects page: `This is the Hikyo system organisation: it holds this instance's own configuration and no other project. Create an organisation of your own under Instance settings`. Machine access and adapters are not mentioned.
- AC7: BROKEN: On an instance that booted without `HIKYO_EXTERNAL_ORIGIN`, publishing `HIKYO_EXTERNAL_ORIGIN=https://localhost:18122` cannot be applied: CLI `the request does not satisfy the API contract (Origin changes require explicit current and target origins before applying)`; the UI shows only `The owner refused this configuration or authorization. Check the selected revision and try again.` and has no origin fields. Source: `internal/service/self_config_origin.go:150-157` (absent old origin is "unknown"). Workaround: restart with the env var before adoption. Blocks pairing (US-OPS-09). Also `Instance references could not be loaded.` on `/instance/config` when `/instance/remotes` returns 403 (needs `instance-directory`), with no reason shown. (gap: #1786)
- AC8: CONFUSING: CLI `apply`/`test-email` authorize through a browser launched with `open` (macOS) and never print the URL (`internal/cli/self_config.go:129`, `internal/clientauth/browser.go:34`); on a headless Mac session the command just waits. An abandoned apply (CLI interrupted, or UI dialog left) keeps a `preparing` job that blocks every apply for 5 minutes: CLI `hikyo: the current state of this resource refuses the request`, UI `Apply selected revision` disabled; no cancel; the job ends `preparation_timeout`. (gap: #1786)
