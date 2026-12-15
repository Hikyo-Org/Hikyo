---
id: US-OPS-09
title: "Pair a second instance and see both from one place"
persona: "instance operator"
priority: P2
status: draft
surfaces: [cli, web]
targets: [dev]
criteria:
  - id: AC1
    text: "Every step names which artifact to paste where; a wrong artifact is refused with the one expected."
    mode: todo
  - id: AC2
    text: "Pairing needs no remote-access request over the API."
    mode: todo
  - id: AC3
    text: "The remotes list shows whether each remote is paired (#1681)."
    mode: known-gap
    issue: 1681
  - id: AC4
    text: "Update notices for remotes the user administers appear in the UI."
    mode: todo
---
As someone who runs two instances (say home and a client), I want to pair them with a short out-of-band code and see each one's status and updates so that I do not juggle separate logins blind.

## Assumptions users bring

- Paste one code and it connects.
- The serving instance has an HTTPS origin set at first boot.
- Pairing (prepare and accept on A, the invitation on B) needs the `instance-config` grant on that instance; viewing the paired remotes afterwards needs only `instance-directory`.

## Journey

1. On instance A, `hikyo remote-pairing prepare --instance A --output-file <request-file>`, or on `/instance/remotes` select **Pair a remote**, then **Generate pairing code**. The CLI writes `requester_state` to the request file, which stays private on A; the UI keeps it in the page instead. Share only the `phrase` (the pairing code) out of band. Every CLI step names its instance with `--instance` (or `HIKYO_INSTANCE`), since a workstation that trusts both A and B resolves no instance on its own.
2. On instance B, an admin runs `hikyo remote-invite create --instance B --label A --output-file <invite-file>`, enters the pairing code at its private prompt, and sends the invite file to A's admin over a private channel.
3. On A, finish on the path step 1 used. UI: in the same `/instance/remotes` session (the continuation lives only in that page, so do not reload it), fill **Remote name** and paste the invitation into **Invitation from the administrator** under "Import the invitation", review the destination and fingerprint, and connect. CLI: `hikyo remote-pairing accept B --instance A --request-file <request-file> --invite-file <invite-file>`.
4. `hikyo remote list --instance A` and `/instance/remotes` show B as paired.
5. B has an update available; A's admin sees it.

## Hands-on result (2026-12-12)

- AC1: CONFUSING: Swapped files: `the request file must contain the JSON saved by remote-pairing prepare` (good). Pairing code pasted as the invitation file: `hikyo: authentication required` (server `pairRemote code=unauthenticated`) while logged in; this is exactly the "phrase or the invite jwt?" frustration. Invite without origin: `Set this instance's public HTTPS address in instance settings before creating an invitation.` (good). `remote-invite create` synopsis omits `--lifetime`/`--credential-lifetime` that the runbook uses.
- AC2: WORKS: prepare/invite/accept only; invitation not consumed by the bad attempt.
- AC3: MISSING: CLI `remote list` shows `STATE ok` (JSON has no paired field); UI card shows `REACHABLE` and, at the same time, `https://localhost:18122 could not be reached, or it does not allow this origin to talk to it.` (browser workspace check). #1681 open. Before granting `instance-directory`, `remote list` says only `hikyo: not permitted` (the UI explains it).
- AC4: NOT-TESTED: Both dev builds report no update. Code: `FleetUpdateNotice` covers remotes.
