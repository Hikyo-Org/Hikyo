# #1653 DEC-24: instance-admin step-up

## Result

Under the `required` posture a human session may use instance-scoped grants only
after Hikyo verified a TOTP code or an ML-DSA-65 passkey in it. New installs are
`required` from `hikyo admin create`; upgraded installs stay `compat`, warn at
boot, and report degraded 180 days after migration 00100 ran.

## How it works

- `internal/authz/instance_step_up.go` removes instance grants from an
  unqualified session at the authorization chokepoint, including where they
  inherit into tenants. Service checks of the caller's own grants read
  `CallerGrantRows`.
- Posture lives on `auth_instance_state` (migration 00100). The host verb
  `hikyo admin instance-step-up --mode required|compat` changes it.
- Only local host access (CLI socket or direct loopback) counts as an
  authenticated channel. Anything else is exception E-23: audited at step-up and
  allowed, or refused with `HIKYO_ADMIN_PUBLIC_CHANNEL=refuse`.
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

Local only, against PostgreSQL 18. `go test -p 2 ./...` passed for every package
except three first-run findings, each rerun green afterwards: the doctor finding
count and contract (fixed), the isolation package hitting a 60 minute cap (its
remaining tests run separately), and the lint driver failing only under a
non-default Go toolchain on `PATH`. `scripts/ci/fast-feedback.sh --working-tree`
and `scripts/ci/check-api-freeze.sh` passed. Not run: browser end-to-end, the
security artifact campaign, the deployment rehearsals and hosted CI. No
before/after screenshots of the banner were captured; its states are Storybook
stories.

## Owner decisions

- A password plus an ES256 or RS256 passkey does not satisfy the step-up under
  `required`.
- Only ML-DSA-65 qualifies (DEC-02); 44 and 87 are neither offered nor accepted.
- DEC-05 starts the 180 days at the first release containing this change. The
  code starts them when migration 00100 runs on the install, which is on or
  after that date, because the release date is unknown at build time.
- Past the 180-day deadline `instance-step-up` is an `error` finding, so
  `hikyo doctor` exits refused on an instance still in `compat`.
- ML-DSA-65 only for the passkey step-up is pending owner confirmation.
  Offering it at enrolment reverses the F-05 decision (E-05 row), so it is
  offered only under `required`.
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
- A single administrator who loses both authenticator and recovery codes has no
  host path to remove the factor. This predates DEC-24.
- Migration number 00100 may collide with sibling branches.

## Not done

- Follow-up for #1654: a designated WireGuard admin interface (pre-shared key)
  and ML-DSA-65 client certificate mTLS. Both need new listener plumbing.
- A same-host proxy that is unconfigured and sends no forwarding header looks
  local.
- Per-request detail on the wire: the 403 body stays generic; `whoami` carries
  `instance_authority_withheld`.
