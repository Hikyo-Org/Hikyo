# #1653 DEC-24: instance-admin step-up

## Result

Under the `required` posture a human session may use instance-scoped grants only
after Hikyo verified a TOTP code or an ML-DSA-65 passkey in it. New installs are
`required` from `hikyo admin create`; upgraded installs stay `compat`, warn at
boot, and report degraded from 2027-06-02 UTC. A step-up lasts two hours.

## How it works

- `internal/authz/instance_step_up.go` removes instance grants from an
  unqualified session at the authorization chokepoint, including where they
  inherit into tenants. Service checks of the caller's own grants read
  `CallerGrantRows`.
- Posture lives on `auth_instance_state` (migration 00100). The host verb
  `hikyo admin instance-step-up --mode required|compat` changes it.
- `sessions.stepped_up_at` records the ceremony that verified a qualifying
  factor; derived sessions never receive it, nor the `webauthn-mldsa` factor.
- A context nothing classified is a public channel. Only the CLI socket counts
  as client-authenticating; loopback TCP counts with
  `HIKYO_ADMIN_LOOPBACK_IS_HOST=true`. Everything else is exception E-23:
  audited under `required`, or refused (in `compat` too) with
  `HIKYO_ADMIN_PUBLIC_CHANNEL=refuse`.
- `hikyo admin reset-credential --principal ID --factors` removes every second
  factor under local host authority.
- A federated session cannot mint an instance administrator's first local
  credential.
- TOTP codes were already single use (compare-and-swap on the stored step);
  existing replay tests cover it.

## Fixtures

The browser end-to-end instance and the security artifact campaign step up with
an ES256 passkey, so both downgrade to `compat` after `admin create`. The
isolation harness does the same in `bootstrapAdmin`; the DEC-24 behaviour is
covered by `internal/isolation/instance_step_up_e2e_test.go`.
`internal/buildcompat/development.json` was regenerated for migration 00100
against PostgreSQL 18.

Doctor reports two new findings, `instance-step-up` and `admin-channel`. A
default fresh install reports `admin-channel` as a warning (E-23); the
deployment doctor contract and the ops-floor evidence expect both codes.

## Verification

See the evidence section of PR #1673, which is pinned to the pushed head.

## Owner decisions

- A password plus an ES256 or RS256 passkey does not satisfy the step-up under
  `required`.
- Only ML-DSA-65 qualifies (DEC-02); 44 and 87 are neither offered nor accepted.
- The step-up window is two hours (`InstanceStepUpWindow`).
- DEC-05's date is fixed at 2027-06-02 UTC until the first release date is
  known, then moves to that date plus 180 days.
- Loopback TCP counts as host access only on operator opt-in.
- Derived sessions keep the `totp` factor for ordinary MFA-gated operations;
  the missing step-up timestamp is what withholds instance authority.
- `required` counts a confirmed TOTP or an ML-DSA passkey of a principal holding
  `instance-config` or `manage-members` at instance scope.
- Past the 180-day deadline `instance-step-up` is an `error` finding, so
  `hikyo doctor` exits refused on an instance still in `compat`.
- ML-DSA-65 only for the passkey step-up is pending owner confirmation.
  Offering it at enrolment reverses the F-05 decision (E-05 row); it is offered
  first under `required` and last in `compat`.
- New installs behave differently: automation that administers with an ES256
  passkey or a password alone stops working. The browser end-to-end instance,
  the artifact campaign and the doctor contracts had to change.
- Client certificates need a DEC-06 amendment: the listener verifies no client
  chain today.
- ADR text to amend (not edited here, per the DEC-24 governance table):
  `docs/adr/action-approval.md`, `docs/adr/permission-model.md` and
  `docs/adr/human-auth.md`. The passkey ceremonies are unchanged, but under
  `required` the session also needs a qualifying step-up for instance
  authority.
- Migration 00100 collides with open PRs #1662, #1664, #1670 and #1671; it is
  renumbered by whichever merges later.

## Not done

- Follow-up for #1654: a designated WireGuard admin interface (pre-shared key)
  and ML-DSA-65 client certificate mTLS. Both need new listener plumbing.
- With the loopback opt-in, a same-host proxy that is unconfigured and sends no
  forwarding header looks local.
- Per-request detail on the wire: the 403 body stays generic; `whoami` carries
  `instance_authority_withheld`.
