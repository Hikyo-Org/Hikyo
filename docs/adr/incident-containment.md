# Scoped incident containment and credential recovery (ADR, accepted 2026-11-12)

> **Weakening amendment (2026-12-30, [#1590](https://github.com/Hikyo-Org/Hikyo/issues/1590); originating ticket [#1039](https://github.com/Hikyo-Org/Hikyo/issues/1039), which is open; operative when its pull request merges, which must not happen before its 14-day [public notice](https://github.com/Hikyo-Org/Hikyo/issues/1039#issuecomment-8224800108), corrected on 2026-12-31 ([first](https://github.com/Hikyo-Org/Hikyo/issues/1039#issuecomment-8240855183), [second](https://github.com/Hikyo-Org/Hikyo/issues/1039#issuecomment-8264946934)), closes (not before 2027-01-14 23:30 UTC), every objection is answered and the governance amendment [#2057](https://github.com/Hikyo-Org/Hikyo/pull/2057), which defines that notice, is in force). Decided by the owner, 2026-12-30.** An account with no password, no authenticator and no passkey may resume an incident with a fresh sign-in at its OIDC provider. See [Resume by fresh OIDC sign-in](#resume-by-fresh-oidc-sign-in-1590).

> **Terminology amendment (2026-11-27, [#1334](https://github.com/Hikyo-Org/Hikyo/issues/1334)):** wording aligned to [GLOSSARY.md](../../GLOSSARY.md) ("installation" to instance); no decision changed. Owner-authorized in place of the cross-model review in GOVERNANCE.md; see the governance ticket.

> **Declared amendment (2026-11-23, [#1471](https://github.com/Hikyo-Org/Hikyo/issues/1471), owner decision B; operative when the slice 4 pull request ([#1549](https://github.com/Hikyo-Org/Hikyo/issues/1549)) wires the incident owner functions into the running server; slice 3 adds them, undispatched):** scheduled rotations become an account-scope ledger object kind. A contained account's live rotations are listed by authority principal and halted with the dedicated halt word `incident_contained`, independently of the `account.contain` item. Org scope inherits through the accounts it selects, including one contained before the incident opened (owner answer of 2026-12-03), project and adapter scopes select no account and list no rotation, and release never resumes a halt. The normative text is the [amendment below](#amendment-scheduled-rotations-are-an-account-scope-object-kind-1471). Independent Standards and Spec review ran in rounds on the implementation pull request, which records each round and its repairs; cross-provider review did not run and is not CLEAN. Maintainer security review and the human merge gate remain required. Historical text below is preserved.

> **Declared amendment (2026-12-13, [#1569](https://github.com/Hikyo-Org/Hikyo/issues/1569); operative when the implementing pull request merges; independent review is recorded on that pull request, and no cross-provider review is claimed):** the incident routes move from `x-hikyo-class: unauthenticated` to the [tenant-isolation ADR](./tenant-isolation.md)'s dynamic-authority class, replacing the slice 4 decision's precedent. The disposition is recorded under the [review record](#review-record). No route, authorization formula or response changes.

> **Owner decision, declared amendment (2026-12-31, [#1835](https://github.com/Hikyo-Org/Hikyo/issues/1835); written by Claude Opus 5.6 and reviewed by separate fresh agents of the same model and provider, recorded on the implementing pull request; under the owner's review policy of 2026-10-29 the independent review takes the place of the cross-model review, no cross-provider review ran and none is claimed CLEAN; recorded on the originating ticket [#1039](https://github.com/Hikyo-Org/Hikyo/issues/1039), which is open; operative when that pull request merges):** while an incident is open, the changes listed under Held are refused in its area unless an incident responder makes them, and resume and close list the scope again first and stop when a new credential, invitation or lease of a listed kind appeared; a trusted responder's replacement machine credential stops only the close. It weakens no protection. The normative text is the [amendment below](#amendment-an-open-incident-holds-new-access-and-credentials-1835).

> **Status: accepted by the owner on 2026-11-12 as recommended, options O1 to O8 as listed in the [Decision record](#decision-record). Operative per scope only when the implementation pull requests merge.**
> Accepting this ADR selects the options. It adds no command, capability or schema today,
> and it authorizes no implementation, release or production change. The amendments it
> declares take effect with the implementation, as the [oss-mechanics ADR](./oss-mechanics.md)
> requires. Independent Spec review ran on the proposal. Cross-provider review did not run
> and is not CLEAN. Maintainer security review and the human merge gate remain required.
> The evidence is in the [verified inventory](../design/incident-containment.md), and the
> interim procedure is the [draft runbook](../operations/incident-containment.md).

Goal, from the issue: an authorized operator can deliberately contain affected
authority, enumerate unresolved cleanup, replace compromised credentials and follow a
complete guide, without mistaking a session reset or a local secret removal for full
containment. Finding F5 of [#1032](https://github.com/Hikyo-Org/Hikyo/issues/1032).

## Context

Containment is spread across owners that each do one thing:

- Reset issuance ends sessions and developer delegations but leaves the old password and
  every other sign-in method working until establishment. Even then, factors and linked
  identities are not touched.
- Ordinary logout leaves developer delegations active, by an earlier locked decision.
- Adapter and dynamic-provider credential removal clear local custody and revoke nothing
  upstream. Clearing the dynamic provider's admin credential also strands pending lease
  drops.
- Lease revocation is asynchronous, can end `unknown`, and never ends sessions already
  connected to the database.
- There is no quarantine and no lockdown. The only account-level denial is privacy
  restriction, which is a different feature (host-local, external receipts, an erasure
  branch).

[#1085](https://github.com/Hikyo-Org/Hikyo/pull/1085) added a tested, per-principal manual
sequence through those owners. It works by removing every grant and rule first and then
resetting. It has no incident record, no enumeration and no resumable state, and removing
grants is destructive: the operator must remember what to restore. The
[inventory](../design/incident-containment.md#2-verified-inventory) re-verifies each claim at
`dev` `426bf59ce`.

The issue asks the owner to decide, before any incident state exists: scope, operator
capability and reauthentication, last-manager and break-glass behavior, irreversible
revocations, recovery and release semantics, concurrency, and whether the first workflow is
an audited orchestration of existing owners or a new dedicated quarantine state.

## Constraints that are not options

These come from locked ADRs and the issue. Every option below respects them.

- Do not reuse privacy restriction, erasure or release, or their receipts.
- Do not change ordinary logout. A new containment path may revoke delegations; logout
  stays as the developer-credentials ADR locked it.
- No automatic global shutdown. Detection (F3, [#1038](https://github.com/Hikyo-Org/Hikyo/issues/1038))
  may throttle or narrowly contain, and an attacker must not be able to trigger an
  outage by tripping a rule.
- [#148](https://github.com/Hikyo-Org/Hikyo/issues/148) owns scheduled provider rotation,
  overlap and safe revocation. This ADR adds no scheduler.
- Authorization stays at the single chokepoint, evaluated inside the operation's own
  transaction, with no cache ([permission-model ADR](./permission-model.md)).
- Break-glass remains host-local with no network route. Instance-capability holders keep
  no network reset path ([human-auth ADR](./human-auth.md)).
- Hikyo does not claim to recall delivered plaintext, caches or live consumers, and does
  not claim an upstream revocation it did not observe.
- Host or database compromise is contained outside Hikyo (isolation) and recovered on a
  clean instance. An in-product state in a datastore the attacker can write is not
  containment evidence ([threat-model ADR](./threat-model.md)).

## Vocabulary

- **Deny**: stop an authority from acting now, in the same transaction, reversibly.
- **Revoke**: end a credential or delegation permanently. A revoked row is never revived.
- **Enumerate**: list the objects a scope could reach, including ones nobody has handled.
- **Track**: keep a durable intent and outcome for work that finishes later or may be
  uncertain.
- **Pending**: tracked, not yet verified. `unknown` is pending.
- **Attested**: an operator states the outcome, because Hikyo cannot observe it. Never
  reported as verified.

## Decisions for the owner

Each decision lists the options, what each costs, and the recommendation the owner
accepted. The accepted options are consistent with each other and form the design
described afterwards.

### O1. The mechanism for the first supported workflow

- **A. Incident record and orchestration of existing owners only.** No new authority
  state. Account containment stays "remove every grant and rule, then reset". Cost: the
  destructive sweep remains, the interval between sweep and reset still lets the old
  password and any allowed IdP or factor create a session (with no authority), and release
  is a manual regrant from the operator's notes. SCIM or any policy writer can regrant
  mid-incident. Lowest risk to the authorization core.
- **B. A, plus a reversible `contained` state on human principals.** The state is a new
  column beside `privacy_state`, enforced at the same predicate sites (14 query references per engine
  outside the privacy owner's own two, covering session resolution, account lookup,
  generation lookup, grant and rule loading, and the manage-members census). A contained principal cannot sign in with any method and
  its grants stop loading, but nothing is deleted. Cost: a migration for both engines, an
  edit to every predicate site except the one recovery lookup, a lint that every new site includes it, and a new way to
  lock a person out (see O3). Closes the old-password, allowed-IdP and stolen-factor window
  without destroying grants. The state denies sign-in, session resolution, grant and rule
  loading and the census. The shared account lookups (by name, id and principal) also serve
  sign-in, MFA and SSO, so they stay gated. Reset and establishment need a separate,
  ungated lookup, callable only from those two flows and enforced by a lint that nothing
  else uses it, because they authenticate with a reset authority and carry no grants.
  Without it the flow in O4 could not run. Factor enrolment needs a session, so it happens
  after release, on first sign-in, under the normal gates.
- **C. B generalized to org, project and instance states.** Cost: an in-product global
  denial an attacker can aim at, and a second place for authority to disagree. Contradicts
  the "no automatic global shutdown" boundary in spirit, and gains little because
  org and project scopes are fan-outs over principals and credentials, not authorities of
  their own.

**Recommendation: B.** Org, project and adapter scopes are selectors over existing owners
and the ledger (O5). Only the account needs a state.

### O2. Who may act, and with what assurance

- **A. New `incident-contain` capability** at org and instance scope.
- **B. No new atom.** Account containment and release use `credential-reset` with the
  same org-bounded test and the same instance-capability exclusion as reset. Opening an
  incident record needs `credential-reset` at org or instance scope, since the human-auth
  ADR keeps that capability off project scope. An incident on a project or an adapter is
  opened by an org-scope holder for the owning org; a project owner without it acts through
  the individual owners, as today. Reset's other refusals do not all carry over:
  containment sets no password, so an account with a linked identity is containable over the
  network, and its release waits on an attested outcome for the identity (O4). A target whose
  footprint is several orgs or none needs instance scope, as for reset. Session revocation on an
  account incident re-applies that test to the account's current footprint, as containment does,
  and is blocked for a caller who does not pass it. Every fan-out item needs its
  existing owner's capability (`manage-identities`, `manage-adapters`, `manage-members`,
  `scim-provision`, instance-config, and so on). An item the caller is not authorized for
  is recorded `blocked: needs another operator` and is never performed on the caller's
  behalf.
- **C. Host-local only.** Contain and release exist only as a break-glass command.

All variants require the existing MFA-mandatory session assurance, the operation-bound
fresh reauthentication, and an explicit confirmation of the enumerated list. `--yes`
confirms; it grants neither capability nor proof. Instance-capability targets are
host-local in every variant, as for reset.

**Recommendation: B.** It adds no atom and widens no authority: a holder who can already
reset a password could already end that person's sessions. A (separation of duty from the
help-desk reset role) is a reasonable alternative if the owner wants the two roles split.
C is the safest and the least usable, and makes a network operator unable to act during
an incident.

### O3. Last manager and self-lockout

- **A. Refuse.** Containment is refused when it would leave any org, or the instance,
  without an uncontained `manage-members` holder, and an instance-capability principal is
  containable only while another instance-capability holder stays uncontained with a working
  local credential (the human-auth floor is a credential-retention rule, not a ban on
  containing such an account; the host-local verb for it would be new, specified in the
  implementation issue). It uses the same census as privacy
  restriction, in which a contained or restricted principal is not a holder. The working-credential check for instance-capability holders is new and is not part of
  that shared census, which does not test whether a holder can authenticate. A batch is
  checked after every principal in it is locked, in sorted order. No override. The
  existing host-local break-glass grant is the path to a clean manager first.
- **B. Refuse, with a host-local override** that records an `unadministered` gap.
- **C. Allow** and rely on break-glass recovery afterward.

**Recommendation: A**, consistent with the permission-model lockout invariant and the
human-auth statement that permanent lockout is refused. An override is an unaudited
escape hatch for the one situation (all managers compromised) where the operator should
already be on the host.

### O4. Release and recovery semantics

- **A. Release is a separate audited act and never revives anything.** It returns the
  principal to `none` only after a credential establishment has completed since the
  containment was recorded or, for an account with no local password, after the ledger item
  for its linked identities is attested. An account with both a linked identity and a local
  password needs the host-local reset (network reset refuses linked accounts) and the
  identity attestation. It does not reactivate revoked delegations or credentials, and
  it does not regrant. The operator then regrants the independently approved minimum.
- **B. Release immediately re-enables sign-in** with whatever credentials exist.
- **C. No release.** Re-admission is by removing the principal and recreating it.

**Recommendation: A.** B reopens exactly the window that the state exists to close. C
destroys history and personal values for a person who may be innocent.

### O5. Durability and enumeration

- **A. Computed inventory only.** A read that lists affected objects at request time,
  stored nowhere. Cannot show what was already handled, and cannot resume.
- **B. A durable incident ledger.** One incident row and one row per affected object, each
  with an outcome from a closed set (`pending`, `done`, `unknown`, `attested`,
  `blocked`, `out_of_scope`). It is mutable state, kept apart from the append-only audit
  tables as the refusal-summary staging row is. Every transition is also an append-only
  instance-trail event. Resumption re-reads current state and re-runs only open items, each
  idempotently, through the owner that performs it.
- **C. B plus an external receipt** for each containment, applied again after restore as
  privacy receipts are.

**Recommendation: B.** Restore already treats restored authentication state as inert and
requires per-principal reconciliation under local authority, which covers a restore from an
archive that predates a containment. A receipt (C) would add a second mechanism for a case
the restore gate already catches. If the ledger lives in a datastore the attacker could
write (host or database compromise), it is evidence to investigate and never proof, and
the runbook keeps an external journal for that case.

### O6. How far Hikyo goes upstream

- **A. Local outcomes plus attestation.** Hikyo reports what it changed and what it can
  observe (for a PostgreSQL lease, the role's existence through the provider's own status
  probe). Anything else is `attested` by a named operator with a time, and shown that way.
  Hikyo never prints "revoked upstream" for a PAT or a key it did not check.
- **B. Hikyo calls providers to revoke.** Not available as a general capability: only
  dynamic roles have a provider-side drop, and adapter PATs and cloud keys have no common
  revocation call. It would also overlap #148.

**Recommendation: A.** Add the replace-before-clear rule for custody Hikyo itself needs to
finish cleanup (a provider admin credential while any lease is non-terminal, an adapter
PAT while scrub work is pending): the workflow refuses to clear it and says why, and an
explicit abandon records the loss of cleanup ability as a pending-unrecoverable item.

### O7. What instance scope means

- **A. No in-product lockdown.** Instance scope is an enumeration over every org plus the
  external fence and the host-local reset. The ledger spans all orgs, and org-scope
  containments run under it.
- **B. A host-local serving gate** (`hikyo admin` command) that makes the server refuse
  all non-break-glass requests until lifted.
- **C. A credential-epoch bump** that makes every password verifier inert until it is
  re-established, as restore does.

**Recommendation: A.** The parent issue directs infrastructure isolation for host
compromise and reviewed escalation for any whole-instance shutdown. B duplicates what a
proxy or firewall does, with weaker guarantees. C is a mass reset with a large blast radius.
It is worth keeping in mind for a verified database-verifier theft, which is a rotation
decision for the owner, not a containment default.

### O8. Personal values during a long containment

Personal values are deleted 14 days after their owner loses read, reveal or qualification
(`PersonalRetentionWindow`, `internal/service/personal.go:696`, swept at `:707`). Both the
existing manual sweep and a `contained` state would start that clock.

- **A. Pause the clock while contained.** The retention predicate treats a contained owner
  as still holding. Cost: a small change to the personal-values owner, and values of a
  possibly compromised account are retained.
- **B. Accept it** and require the operator to acknowledge the 14-day limit when
  containing.

**Recommendation: A.** Containment must not destroy a person's data as a side effect. The
interim runbook warns about the clock for the manual sweep.

## Design under the accepted options

### Scopes and what each does at once

The matrix is by effect. "Immediate" means committed in the operation's transaction (or
the owner's) and enforced from the next request. "Pending" means tracked in the ledger and
not yet verified. Detail by credential class, with the owner and evidence per row, is in the
[design document](../design/incident-containment.md#4-authority-and-consumer-map).

| Scope | Immediate | Pending or operator-owned | Who |
| --- | --- | --- | --- |
| **Account** (one human) | `contained` state: no sign-in by any method, no loaded grants; sessions ended; generation advanced; developer delegations revoked; outstanding establishment authorities retired | IdP sessions and linked-identity removal; factors; machine credentials the account created (listed, not revoked unless selected); delivered plaintext; running consumers | `credential-reset` at org scope for a single-org target, instance scope otherwise; host-local for instance-capability targets |
| **Organisation** | The accounts selected from the enumerated footprint (each as above); org SCIM binding credentials revoked | Everything in the account row, per account; provisioners; consumers. Remote credentials and invitations are instance-scoped, so they appear only under Instance | Each item under its owner's capability |
| **Project** | Selected service-account credentials and federation bindings revoked; machine-reveal opt-in off; project developer delegations revoked; adapter targets paused | Adapter and provider upstream secrets; leases; project DEK rotation and re-encryption; consumers | Org-scope `credential-reset` opens the incident; project owners' capabilities for the items |
| **Adapter** (or dynamic provider) | Targets paused, credential jobs retired; local credential cleared only after the replace-before-clear checks | Upstream PAT revocation (attested); remote name scrub; leases to a verified terminal state; existing database sessions | `manage-adapters` / dynamic-provider owner |
| **Instance** | Nothing automatic in product. Fan-out across every org under one ledger; selected remote credentials and invitations revoked by instance-scope holders | The external fence; host-local resets; root, master and DEK rotation order; recovery on a clean instance | Instance-scope holders and the host operator |

Irreversible by design: session and delegation revocation, machine, SCIM, remote and
adapter credential revocation, and local credential clearing. Reversible: the `contained`
state (release, per O4), adapter target pause, machine-reveal opt-in, and environment
protection. The confirmation lists which of its effects are irreversible.

### Enumerating unresolved cleanup

Opening an incident takes a scope (an account, an org, a project or an adapter) and returns
one list, then writes it. Sources use existing readers: the grant, rule and footprint
census; sessions; developer credentials; service accounts and their credentials and
bindings; SCIM bindings and credentials; remotes, remote credentials and invitations;
login providers and linked identities; adapters, targets and pending moves or scrubs;
dynamic providers and every non-terminal lease; and the created-by relation used by the
offboarding report. Two listings do not exist today and are needed: non-terminal leases at
project and instance level (today only per environment), and developer delegations of other
principals at org level. Objects with no revoke owner (delivered plaintext, caches, running
processes, external sessions, issued certificates already in use) are listed as
`out_of_scope` with the reason, so the operator sees what the workflow does not cover.

### Credential replacement

Replacement stays with the existing owners, and the ledger orders and records it.

- **Hikyo-issued machine credentials**: mint the replacement, deliver it through a private
  file, record consumer adoption as `attested`, then revoke the predecessor. Under
  confirmed compromise the order flips (revoke first, accept the outage).
- **Humans**: containment, then reset and establishment, then release (O4), then
  re-enrolment of factors on first sign-in. Factors, passkeys and links that existed before
  survive until their owner removes them, and there is no administrator removal today, so
  a stale or stolen factor is a ledger item the operator must resolve (self-service after
  release, or new work if the owner wants an administrator path). A compromised IdP or factor is replaced at its owner before release.
- **Hikyo-held upstream secrets** (adapter PATs, provider admin credentials): replace
  upstream (`attested`), set the new value, verify with the owner's connection test where one exists (the adapter target test; the
  dynamic provider has none, so that check is attested), then
  clear the old. Replace-before-clear applies (O6).
- **Encryption custody**: the existing order, never reordered: enrolled mounted root
  candidate prepare, verify and finalize; master; instance DEK and re-encryption; each
  affected project DEK and re-encryption. Change-token and scanning-key rotation are
  recorded as separate items and never described as bearer revocation.

### Concurrency and fencing

- Account state changes lock the target principal row, the same lock that grant writers,
  reset and privacy take. A concurrent grant or reset conflicts with an in-flight
  containment and one of them retries or fails closed.
- Authorization reads the state inside each request's own transaction. A request whose
  transaction begins after the commit sees the principal contained. A request already
  authorized before it may have delivered plaintext, and the ledger lists that as
  `out_of_scope` rather than implying it was fenced.
- **Open-time permission clarification (2026-12-03):** a source permission the opener loses
  after that source was read does not change the rows Open writes. Of the opener's
  permissions, the transaction that writes the ledger checks only the authority to open
  again. Resume checks incident authority again, and each owner must check its own
  capability before acting. This records the existing rule; no decision changed.
- A multi-principal batch locks principals in sorted order and checks the last-manager
  census once, after all locks are held.
- A ledger resume is idempotent per item. A crash between an owner commit and the ledger
  update leaves the item `pending` or `unknown`, never `done`. The next run reads the
  owner's current state before acting.
- Multi-node and multi-writer fencing is the operator's external fence. No in-process
  guarantee covers a peer, a provisioner or a policy writer outside Hikyo.

### Audit trail

- New instance-trail event types, registered in the closed catalogue, for incident opened,
  item intent, item outcome, principal contained, principal released and incident closed.
  Intent and outcome pairs share a correlation id, as adapter intent and outcome do. The
  incident id is the correlation id, so the existing owners' revocation events
  (`grant.revoked`, `developer_credential.revoked`, session and credential events) need no
  payload change and join to the incident by correlation.
- Actor, scope, a closed reason vocabulary, counts and object ids only. No bearer, secret,
  free-text narrative or attacker-supplied string is stored. Events from host-local
  actions carry the break-glass actor class, as privacy and reset do.
- Owner events keep their own trail and retention. A containment never writes a privacy
  event or receipt.
- Operator-attested outcomes record who attested, when, and the closed outcome, not the
  evidence itself.

### Interaction with the privacy-restriction and last-manager safeguards

- Distinct state, column, audit types and release. Containment never calls
  `ApplyPrivacySubject` and privacy never reads the ledger.
- Effective authority needs both states active. Privacy release does not lift
  containment, and containment release does not lift a privacy restriction. Privacy
  erasure of a contained account wins; the ledger keeps pseudonymous references only.
- An org incident selects a member only while its privacy is active. A member restricted
  after the listing is left as privacy holds it: the `account.contain` and `rotation.halt`
  owners write nothing to it, and a resume confirms only what is already in place (an
  account already contained, a rotation already halted with the incident reason) and a
  rotation with no row left in the instance, so a crash that lost the ledger update still
  ends `done`. A rotation records its halt reason, not the incident that halted it, so one
  an earlier incident halted is confirmed too. Short of the `blocked` answers below, any
  other `account.contain` or `rotation.halt` item of such a member answers not found and
  stays open as `unknown`. It cannot be attested, so while it stays open the incident can
  close only with residuals. The member's developer delegations follow their own owner, which
  does not check the restriction: a privacy restriction already revokes them, so their items
  end `done` when that owner authorizes the caller.
- A restricted member keeps the authority gates of `account.contain`. One that holds an
  instance capability, or whose footprint spans several orgs while an org-level operator
  resumes, answers `blocked` rather than not found, whether or not it is already contained
  (owner decision of 2026-12-03). The footprint is every org with a grant, an access grant
  (expired or not), a rule or a SCIM user for the member.
- One census. A contained or restricted principal is not a `manage-members` holder, so
  containing one manager reduces the count the other safeguard sees, and the second
  refusal is correct.
- A principal whose only `manage-members` authority is a SCIM lockout-retention origin is
  the last holder, so containing it is refused until another holder exists. Adding that
  holder also cures the retention origin ([scim-provisioning ADR](./scim-provisioning.md) 2.4).
- Containment has no erasure branch, deletes no personal data (O8) and writes no
  external receipt (O5).

### Failure, interruption and partial completion

An item the owner has not confirmed is `pending` or `unknown`. A lost response, a restart,
a missing audit event or an unreachable provider never produces `done`. Resume cannot
grant broader authority than the first run (every item re-checks the caller's capability)
and cannot restore a revoked credential. A failed upstream cleanup stays visible on the
incident until the operator closes it, and closing with open items requires an explicit
`closed with residuals` outcome that lists them.

## Declared amendments

Per the [oss-mechanics ADR](./oss-mechanics.md), each is recorded as a declared-amendment
banner on the amended ADR, operative when the implementation pull request merges. The
scheduled-rotation amendment below is operative when slice 4 (#1549) wires the incident owner
functions into the running server; slice 3 adds them, undispatched.

- [human-auth](./human-auth.md): a contained account cannot sign in, which is a
  narrower form of the privacy restriction already accepted. The "local accounts can never
  be fully disabled" floor is read as a credential-retention rule for instance-capability
  holders (O3). The `credential-reset` capability would also authorize containment and
  release, including containing a linked-identity account over the network, which reset
  itself refuses, and an org-scope holder opening a project or adapter incident for the
  owning org (O2).
- [permission-model](./permission-model.md): the capability table is unchanged but
  `credential-reset` gains the meanings above; the lockout census excludes contained
  principals; the chokepoint reads the state in the operation's transaction.
- [audit-model](./audit-model.md): the new event types.
- [developer-credentials](./developer-credentials.md): containment revokes delegations
  like reset does. Ordinary logout is unchanged.
- [personal-values](./personal-values.md): a contained owner still holds the retention
  predicate, so the personal-value deletion clock is paused while contained and a release
  restarts it fresh (O8).
- [machine-identities](./machine-identities.md), [scim-provisioning](./scim-provisioning.md)
  and [remote-instance-pairing](./remote-instance-pairing.md): no change to their owners;
  they gain a correlated invocation from the ledger.

## Amendment: scheduled rotations are an account-scope object kind (#1471)

Declared amendment, owner decision of 2026-11-23 (option B), operative when the slice 4
pull request (#1549) wires the incident owner functions into the running server; slice 3
adds them, undispatched. [Credential rotation](../handoff/148-credential-rotation.md)
records an authority principal on each rotation. Containing that principal does not change
the rotation itself: an active one stays scheduled until the executor next checks that
principal (before a run starts, before it publishes, or before it extends a delivered
credential) and halts it, and a paused one stays paused. So a principal released before
that check would find the rotation still running, and a paused rotation could be resumed
after the release, with nothing on the rotation to show the incident.

- `rotation` is an account-scope ledger object kind, owned by the `rotation.halt` owner
  function. The ledger lists the live (not disabled) rotations whose authority principal is
  a selected account, and halts each one. An active or a paused rotation is halted, or
  stays open while a restore holds it. A blocked item (the caller
  lacks the capability) needs an operator who holds it, and an unconfirmed one needs a
  successful resume; neither can be attested. An item whose placement org no longer resolves
  follows the deleted-org rule below, so for a caller without instance-scope
  `credential-reset` it is blocked, not unconfirmed.
- **Deleted placement org** (owner decision B of the #1538 review, 2026-12-06). An item
  whose placement org no longer resolves cannot be authorized at that org. A caller holding
  instance-scope `credential-reset` settles it under the instance operation, authorized
  before anything at the org, and records no denial: the item is confirmed when the object
  is gone from the whole instance, and stays unconfirmed (not found) when the object is held
  elsewhere. Any other caller sees the item blocked. The rule is the same for rotations and
  for the tenant owners (machine credentials, email invitations, SCIM credentials, leases and
  adapter targets) when the org is gone before the owner runs. For all five tenant owners it
  also holds when the org is deleted between the owner's first read and a later read (#1714):
  the incident's own checks record no denial then, but an owner service's own revoke or pause
  that reaches the deleted org still records its own refusal. The lease and adapter-target
  re-reads apply the same order to a project or environment deleted mid-flight (#1682): a
  placement that no longer resolves is reported as gone, never as absent, with nothing
  authorized at it, and the incident's existence check settles the item.
- **Incident of a deleted org** (#1714). An org-owned incident outlives its org. Once the org
  no longer resolves, `incidentByID` authorizes the instance incident operation instead of the
  org one: a caller holding instance-scope `credential-reset` reads, resumes and closes it
  like any other incident (no new incident opens at a deleted org), and everyone else gets not found, as for an unknown id. An account
  containment item of such an incident finds no member of the org, so it stays open and the
  operator closes the incident with residuals.
- Scope matrix. Account scope lists the account's rotations. Org scope inherits through the
  accounts it selects: each selected member's rotations are listed within the same lookup
  budget, whether or not the member was already contained when the incident opened (owner
  answer of 2026-12-03; the contained account itself is not listed again), and a member the budget cannot reach is an open `enumeration_truncated` row (past the
  source's item cap, or once the budget cannot pay for checking the members left, one such row
  at the org covers them). That row can be neither
  attested nor resumed past, and opening again lists with the same budget and order, so the
  operator pauses or deletes the unreached members' rotations through their own owners and
  closes the incident with residuals. Project
  and adapter scopes select no account (see the scope matrix above), so they list no rotation
  of their own. An account incident bounded to one org lists that org's rotations; a rotation
  in an org the account no longer belongs to has lost its recorded authority and halts by
  effect at its next gate.
- A rotation already halted under another reason (`authority_lost`, `retries_exhausted`) is listed
  and confirmed as it stands; its reason and generation are not rewritten. A restricted
  member's rotation is the exception (below).
- Halting uses the dedicated word `incident_contained`. The halt reason enum is open
  (`x-extensible-enum`), so the word is an additive growth that the API freeze permits.
  Reusing `authority_lost` would have made an incident halt indistinguishable from the
  executor's own authority check, which this ADR does not want. The halt bumps the rotation
  generation, which stops a run that has not yet published (on PostgreSQL a halt inside the
  publish transaction aborts that publish). A run already past its publish is not undone: an
  in-flight revoke finishes under the executor's own fence and the credential already
  delivered keeps its expiry, with one exception. Before it extends a delivered credential
  the executor checks the rotation and its authority, opens the provider, and checks both
  again right before the extend call. A halt that lands between the two checks stops the call
  and the extend intent closes as skipped. The gap that remains is from the second check until
  the provider applies the call: the provider is another system, so a halt that lands there
  does not stop it, and one extension of 24 hours can still go through. After that the halted
  rotation is not extended again. A halt, pause or delete recorded while an extend is
  unsettled reports, besides the recorded expiry, the one that extend may set
  (`credential_expires_possibly_until`).
- The halt does not depend on the `account.contain` item. Items are independent owners that
  each read their own state (Concurrency and fencing), so the rotation halt may run before,
  after or without the containment. The owner refuses an incident that is not an account or
  org incident, and a rotation whose authority is not an account the incident selects.
  An org member restricted by privacy after the incident listed it is no longer selected:
  the owner writes nothing to it and confirms the item only when the rotation is already
  halted with the incident reason, by this incident or an earlier one (the rotation records
  the reason, not the incident; owner decision of 2026-12-03), or has no row left in the
  instance, and answers not found otherwise.
- Release never resumes a halted rotation (O4). An operator resumes it through the
  rotation's own owner, as for any halt.
- Authority is the authority of the incident: `credential-reset` at the incident's org, or at
  instance scope for an incident no single org owns. For an account incident that is the
  account-scope containment authority. For an org incident it is not: the halt does not ask
  for authority over the whole account. An org incident halts its own org's rotations of a
  selected member who also belongs to other orgs or holds an instance capability, even when
  its operator may not contain that member. That person's rotations in another org are
  never touched. This departs from O2 for org incidents; see the owner decisions.
- Audit: the halt event joins the incident through the incident id as its correlation id,
  like every other owner event.

### Operator surface (slice 4)

- An owner that refuses a pending item records the closed reason `owner_failed` on the row, so
  `pending/owner_failed` (refused) differs from `pending/` (not yet run). An unknown or blocked
  item keeps the reason it has. Resume still runs a refused item again and a later confirmation
  writes `done` with no reason. The reason vocabulary already held the word, so there is no
  migration.
- A rotation item's state is read from the live rotation when the page is built and is never
  stored, so it cannot go stale. A rotation the caller cannot read shows no state, and one that
  no longer exists shows `gone`.
- The API adds six operations (revision 22): open, show, list items, resume, attest and close.
  Each dispatches between the org and instance incident operations inside the service, like
  credential reset, so the routes are human-session only and carry no single contract operation.
  The CLI verb is `hikyo incident` and the web surface is Incidents at `/orgs/:org/incidents`.
- Probe class: the routes carry `x-hikyo-class: dynamic` with
  `x-hikyo-artifacts: [human-session]`, the
  [tenant-isolation ADR](./tenant-isolation.md)'s dynamic-authority class, shared with
  credential reset. The authority for an account incident (credential-reset at the account's
  single org, or at the instance when its footprint spans several orgs or none) and for an
  instance incident, which has no org at all, is resolved by the service from the target. One
  class per route cannot differ by request, so every incident route carries the class. It is a
  declaration that authority is dynamic, not that the routes are open: every route needs a
  human session that passed multi-factor sign-in, and each service call authorizes inside its
  own transaction. `TestIncidentWireRefusalsAreUniformAcrossTenants` is the class probe: an
  operator of another org and a caller with no capability get a byte-identical `404` for a
  foreign incident and a nonexistent one on every incident route, and the ledger does not move.
  `TestIncidentAuthorizationRefusals` covers the same at the service, including the item views.
- Resume is the one operation here that acts on the incident's objects, so it needs a fresh
  account-security proof of its own, bound to that call and checked in its first write
  transaction: the operator's TOTP code, or the password for an account with no confirmed factor
  (the account-security reauth `proof` field, declared as `x-hikyo-reauth` on the operation). A
  one-time code is spent by that call, so it cannot open a second resume; a password is not
  spent and is checked fresh on each call. The CLI lists the open items and stops unless `--yes`
  confirms them; the web asks the same in a dialog that lists them. The request also carries
  `items_digest`, the SHA-256 of the sorted ids of the open items the operator listed and
  confirmed. In the transaction that spends the proof the server reads every open item id and
  compares the digest; when another operator has reopened, added or settled items since, the set
  differs (even at the same size) and the call is a `409` that spends no proof. A matching call
  runs exactly the ids it checked, never an item added after, and an item settled meanwhile is
  skipped. A set the CLI cannot list in full (over 40 pages) is refused before the call. Open enumerates and ends nothing; since #1835 it also holds the changes listed in the amendment below, except for an adapter incident. A
  caller who cannot see the incident gets the uniform not-found before any proof is verified.
- Limitation: an account with neither a password nor a confirmed factor (for example one that
  only signs in through a linked identity) has no pre-existing credential to prove with and
  cannot resume (`ErrNoProofCredential`, a `400`). The browser-approval reauthentication of #1539
  is a closed set of operations and does not include resume. Owner decision: the refusal stays,
  with no proof-less path. A federated-only responder cannot resume and must hand the incident
  to another responder who has a password or a confirmed authenticator; federated step-up is
  tracked in #1590. The refusal carries the `400` detail `no_proof_credential`, which the web
  dialog words as such.
- The incident and item views carry `refused`, the count (and per-item flag) of pending items
  whose owner refused, apart from pending items that have not run.
- `attestable` on an item is the server's own verdict (open item, open incident, a kind Hikyo
  cannot observe, not the caller's own containment), so a surface offers Attest only where the
  server would accept it.

### Resume by fresh OIDC sign-in (#1590)

Weakening amendment, decided by the owner, 2026-12-30. It replaces, for resume
alone and for OIDC alone, the limitation above that an account with no local
proof credential cannot resume and must hand the incident over.

- **Who.** An account with no password, no confirmed authenticator and no
  passkey, in a session signed in through an OIDC provider that has an assurance policy. A
  passkey is not a resume proof, so a responder whose only local credential is a
  passkey still hands the incident over. The sign-in does not count as the
  instance-admin step-up: where the instance requires that, an instance administrator
  without a stepped-up session cannot use any instance-scope grant, also not for an
  org incident.
- **Proof.** A new sign-in at that provider, started for the one incident
  (`prompt=login`, `max_age=0`). The callback refuses it unless `auth_time` is
  present, at most five minutes old and not from before this sign-in started (one minute
  of clock difference is allowed), the identity is the account's own and the
  assurance policy and a possession factor are satisfied, as for any
  reauthentication window.
- **Use.** It opens a single-decision window bound to the session and the
  incident, which ends five minutes after `auth_time` at the latest. Resume spends it in the transaction that
  compares `items_digest`; a conflict spends nothing. A second resume needs a new
  sign-in: an `auth_time` that the same session already spent on the incident is refused.
- **Audit.** The events of a completed sign-in carry the incident it was started
  for as their correlation. It is what the caller named, in the form of an incident
  ID, not a checked link. A refused sign-in is recorded without it.
- **Not accepted.** SAML, plain OAuth 2.0, a sign-in made for an environment or
  for another incident. Release keeps its password or authenticator proof. The
  CLI and the desktop app cannot run the sign-in; such a responder resumes in the web app.
- **Why.** A federated-only responder could open an incident but not contain. They had
  to find another responder, or first set a password or enrol an authenticator after
  verifying at the provider, which an instance administrator under the instance-admin
  step-up cannot do.
- **What gets weaker.** Resume was proved by a secret Hikyo itself checks. For
  these accounts it now rests on the identity provider: whoever controls the
  provider, or can sign in there as the responder, can resume an open incident. The
  responder's session comes from that same provider, and opening an incident needs no
  proof, so the same person can open an incident on whatever their grants reach and
  then resume it, with the provider as the only proof. For an org that contains the
  members the responder may contain and ends its open email invitations and SCIM
  credentials; for a project it ends its service-account
  credentials, developer delegations and leases and pauses its delivery targets, and for an
  adapter it pauses that adapter's targets, where
  the responder holds those capabilities. The responder's own account and an org's last
  manager are never contained, but their delegations and rotations, and in an account
  incident their sessions, can still be ended. Release still needs a password or an
  authenticator, and brings back no session or credential. An identity provider that reports a false
  `auth_time` defeats the freshness check, and one that ignores `prompt=login` can let one
  authentication from within the allowed minute prove more than one resume, for another
  incident or from another session. Resume runs only what the ledger lists,
  and cannot be undone.
- **Review.** #1039 is open. Author `claude-sonnet-5-6`. An independent review
  by `claude-opus-5-6`, same provider with fresh context, classified the
  amendment as weakening. The owner removed the mandatory cross-model review for this
  repository on 2026-10-29. An independent adversarial review stays required, and it
  ran, with the same provider. No review by another provider ran. The
  [honest statement](./hosted-service.md#the-honest-statement-documentation-requirement)
  gains one entry about it. `claude-opus-5-6` added the later sentences on 2026-12-31,
  among them that entry. A fresh session of `claude-sonnet-5-6`, same provider, reviewed
  those on 2027-01-01 and left the classification as it is.

### Slice 5: release and restore (O4 A)

- Release is `Incidents.ReleasePrincipal(incident, principal)`, a separate audited act
  (`incident.principal_released`, correlated to the incident) and never part of closing. It
  names the incident that contained the principal; a principal another incident (or none)
  contained, an unknown principal and the incident's own account all answer not found.
- It needs the O4 A evidence: for an account with a local password, a credential
  establishment during the containment episode (an establishment stamps the authority it consumes; a
  sweep, whether containment's or a newer reset's, consumes without stamping, so it never
  counts); and every linked identity of the target attested in the containing incident.
  An account with neither a password nor a linked identity is refused, because nothing then records a replaced way to sign in. An unmet condition is a conflict
  (`ErrReleaseNotReady`) and the principal stays contained.
- The ways back for a contained account are the operator reset (refused for a linked
  account, so a linked one needs the host-local reset) and the break-glass reset. Each mints an
  authority row after containment. Recovery-code consumption and a federated claim are not
  reachable for a contained account: their lookups are containment-gated and refuse before
  anything is spent or minted (tests: `TestIncidentContainedAccountRefusesRecoveryCodeEstablishment`,
  `TestIncidentContainedAccountRefusesFederatedClaim`). Containment retires outstanding
  authorities and establishment refuses one minted before it, and password and factor writes of a
  signed-in session need a session a contained account cannot hold. An establishment stamps
  the id of the incident that holds the principal contained,
  `credential_authorities.established_in_incident`, on the authority it consumes (migration
  00106). The establishment transaction reads the principal's
  containing incident itself, so the stamp is decided by database state under the same
  serialization as containment and release compares incident ids; no clock, whether of the node
  that minted, consumed or contained, is read. A password established before containment carries
  no stamp however far ahead its node's clock ran, and one stamped for another incident does not
  count. A sweep consumes without stamping, so neither containment's sweep nor a newer reset's
  ever reads as an establishment. Only a credential authority's consumption by a password
  establishment stamps it; a federated claim does not. The migration backfills nothing: an
  authority consumed earlier has no stamp, so release fails closed for a password account
  contained across the upgrade until it establishes a credential again (owner decision, #1039).
  (The existing recovery lookup's refusal of an authority minted before containment still
  compares the authority's `created_at` with `contained_at`; it only refuses, so a skewed clock
  can at worst refuse an establishment, never admit a release.)
  Release also binds the containing incident in the same UPDATE that clears the state.
  Evidence belongs to one containment episode: containment clears the establishment stamps of
  the account in its own transaction (a re-containment inside the same incident otherwise
  would let the first episode's establishment release the second), and release also waits for
  the incident's own `account.contain` item to be terminal, so a later resume cannot contain
  the account again.
- Closing is refused (a conflict) while the incident still holds a contained principal, with
  or without residuals: release runs through the incident's ledger and nothing else, so a
  close would leave the account contained with no way back (attestation needs an open
  incident, and no other incident or host-local path lifts it). The operator releases first,
  then closes; a release on an already closed incident answers with its own conflict, not a
  request to attest.
- Release lifts containment, so it needs the same fresh account-security proof as Resume
  (O2): the incident is authorized first (a caller who cannot see it gets not found, never a
  request for a proof), a session actor must present a valid proof (`ErrReauthProofRequired`
  when none, `no_proof_credential` for an account with no proof credential), the evidence
  is consumed in the release write transaction so a refused release spends no code, and
  only a host-local actor, which has no session, is exempt.
- Release is authorized as containment was: the same target classification applies, so a
  target in several orgs needs instance scope and an instance-capability target is refused. The
  linked-identity condition reads the target's own identities and needs an attested item for each
  in the containing incident; an org incident lists every member's identities for that purpose.
  An org incident that cuts a member's identities records one truncation row keyed to that
  member: unattested it holds that member's release only. Attesting it lists each
  identity the member holds at that moment and the ledger does not list as its own open
  `unknown` item, and never attests one: every identity needs its own explicit attestation.
  Coverage is database state, never a comparison of clocks. An identity linked after the
  listing has no item and holds the release; the refused release lists it as an open item
  (in a transaction of its own, after the refusal, and only while the incident still holds
  the principal and the caller may still release it), and an operator attests it before the
  next attempt. Each item listed this way records an `incident.item_outcome` event
  (outcome unknown) naming the acting principal, in the listing's own transaction. A member with an identity and no password is released once its identities are
  attested. Release is also refused while another open incident recorded the principal as
  contained (its ledger item reads done though the state belongs to the first incident); the
  refusal names that incident to a caller who can read it, and gives a generic reason to one who
  cannot, and closing it lets the release proceed.
- Release revives and regrants nothing. The store setter advances the session generation
  again and retires pending proofs, and a revoked delegation stays revoked.
- A restore lists the contained principals among the unreconciled (`Status.Contained`, shown
  by `hikyo restore status`). Reconciling a principal re-asserts its grants and never lifts
  containment: the two acts stay apart. A restore from an archive that predates a
  containment shows no containment, so the operator re-opens the incident for that account.
- Handover on close: when the closing incident holds a contained principal that another
  open incident also recorded as done, Close hands the principal to the open incident with
  the lowest id in the same write transaction, instead of refusing, so two incidents that
  recorded the same account can both close. The handover moves only the record of which
  incident holds the state: it never lifts containment, writes an `incident.principal_contained`
  event correlated to the receiving incident, and a conflict rolls it back. Every refusal of
  Close rolls the transaction back, so a refused close commits nothing: open items without
  residuals and a stale version are checked before the handover, and a held principal nobody
  else holds is found after it, which undoes the handovers already made. The receiving incident's claim may come from an earlier containment episode, so the
  handover resets its evidence in the same transaction: its `account.contain` item for the
  principal reopens (resume re-confirms it, idempotently) and its attested identity items and
  cut row for that account become `unknown`, so the operator attests them again. A password
  establishment stays stamped with the incident that held the principal when it completed, so
  the receiver needs a new reset and establishment while it holds the principal. Close still refuses
  when no other open incident holds the principal.
- The operator surface is `POST /api/v1/incidents/{incident}/release`
  (`releaseIncidentPrincipal`, body `{principal, proof}`, `x-hikyo-min-revision: 22`, `204`),
  `hikyo incident release <incident> <principal> [--yes]` and the web Incidents release action.
  Authorization of the incident comes before the proof, and the proof before the principal:
  an unknown incident answers `404` with no proof, and with a valid proof an unknown account
  and an account the incident did not contain answer the same `404`, so no caller learns which
  principals exist without a proof. A wrong proof is `401`, a
  missing proof is the proof refusal, an account with no proof credential is `400` with detail
  `no_proof_credential`, and a release condition not met is `409`. Each proof is spent once.
  The CLI verb is dynamic-class (like resume) and needs a human session, and prompts for the proof
  only after `--yes`.

## Amendment: an open incident holds new access and credentials (#1835)

**Hold.** From opening until closing, the changes listed under Held are refused in the incident's
area, unless the maker is a responder: someone who holds `credential-reset` where the incident is
authorized (O2), in a session that could open it, with the same second factor and step-up. The
answer is a conflict, except for an accepted invitation and a sign-up, which keep their uniform
refusal and record the cause `incident-hold`; a refused developer credential records it too.
Previewing an invitation gives the same answer as accepting it and records the same cause, and the
public sign-up page shows a sign-up that is held as paused. The check runs in the write's own
transaction, after its own authorization. A new certificate and a new lease need an outside step, so
they ask again when they settle: an incident that opened in between makes the certificate a failed
one and drops the lease's role. The hold adds no capability and no state: the open incident row is
the state, and an existing index serves the read. An incident whose org is gone belongs to the
instance here too.

- **Area.** An org incident covers the org. A project incident covers the project and an org-wide
  write, because that reaches the project. Both also cover an instance-wide write, for the same
  reason. An account incident covers what the account receives and what it makes, in the org that
  owns the incident, or everywhere when no org does. Each of these also covers an instance-wide
  write. A write in one org never meets another org's incident. An adapter incident holds nothing,
  because Hikyo issues no access or credential for one adapter.
- **Maker.** Whoever performs the write. For an accepted invitation and a sign-up that is the
  person who gets the access, not the inviter or the policy's authority. A SCIM connection is
  never a responder. The subject of an account incident is never a responder for it: the account
  may be the attacker's.
- **Held.** Grants from every source (by hand, template, SCIM, sign-up, invitation), access rules,
  creating, renaming or deleting an environment and moving a key, by hand or in a definitions
  apply, and cloning an environment, when that gives somebody access through a rule that selects by
  name or folder,
  temporary access, email invitations, machine credentials and federation bindings, developer
  credentials, SCIM credentials, database leases, SSH and PKI certificates. Some settings
  are held only in the direction that gives more: turning on machine reveal, widening a service
  account's allowed networks, adding a key to a file target, pinning a workload to a
  revision that can show it secrets it does not get now, making a secret readable as config, and letting somebody do more
  with a transit key (its callers, its state and the oldest versions it accepts). Under an org or
  project incident an added file target key, a declassified key and a transit key opened to everybody
  are held without asking who gains; an account incident holds the last two when its subject gains. A SCIM mapping asks for the same
  session as a direct grant.
- **Not held.** Every act that takes authority away, narrowing a rule included, where a replacement
  counts as narrowing only when one of the removed rules covers the new one whole; a change to an
  environment, a key or the definitions that gives nobody access; access and credentials that already exist;
  renewal of a lease or a PKI certificate, so the hold does not end a running workload; sign-in,
  account setup, linked identities and a person's own password and factors, which containment
  covers; an account or service account without access, and an SSH profile's requester list, which
  give nothing until a held write does; a new and still empty project, environment or key that
  existing access already covers; policies for access and sign-up, which give nothing by themselves;
  copying, restoring, editing and publishing values, which change a value and not who may read an
  environment; sending values to another system through an adapter: a new target, more keys or
  another address needs `reveal` in each environment concerned and a fresh confirmation, and a
  publish goes only to targets that are already set up; renewing a pin that shows the workload
  nothing more, now or later, and releasing a pin;
  the settings of a federation issuer, which instance
  configuration owns; credentials Hikyo holds for another system and the
  scheduled rotations that replace them; instance connections; and the host-local
  commands: `hikyo admin grant`, which is how an org without a member manager recovers (O3), the
  reconciliation after a restore, and lifting a privacy restriction.
- **Cost.** A workload that asks for a new lease or certificate in the area is refused until the
  incident closes. A SCIM push that would give access is refused whole, also when it would take
  access away from someone else, because a push applies in full or not at all
  ([scim-provisioning.md](./scim-provisioning.md)); deactivating the user, or a push that only
  removes, goes through. The restore drill mints on a scratch copy and is not held. Only a person with
  `credential-reset` opens an incident, so an attacker cannot trigger this by tripping a rule.

**List again before continuing.** After the proof is checked and before it is spent, resume
enumerates the scope as opening it again does, so it finds the kinds that scope lists: machine
credentials and leases only for a project, SCIM credentials and invitations only for an org,
developer credentials for both and for an account. A new one of these is added, with the same `incident.opened` event as a repeated open, and the
call is a conflict: no item runs and no proof is spent. The operator lists again and confirms, and
the next pass revokes what was added. Any other new object (a session, a factor, a linked identity, a service account, an
adapter's work) is added in the transaction that spends the proof and waits for the next resume.
People make those without a responder, so stopping for them would let a suspected account hold off
its own containment by signing in again and again. Nothing runs unseen either way. In an org
incident a person given access since the opening is not listed: a responder or the host-local
recovery command did that, for instance to add the clean manager a containment waits for. Opening the scope again lists
them. Newly linked identities are not listed in an org incident either: a release lists those it
finds. An object the ledger already holds is not reported again, so a cleared adapter or provider
credential that is set anew does not stop a pass. A scope that no longer resolves, an account
that is contained and one that no longer belongs to exactly the owning org (it left, joined
another, or gained an instance grant) are not listed again. A source the caller may not read is left as the ledger
has it, and adds no `blocked` marker. The bounds of the enumeration apply, and certificates are not
enumerated. Grants and rules stay census (O4 A), so a responder's new
grant does not stop a resume.

**List again before closing.** Close lists the scope in the same way first. A new credential of a
listed kind, invitation or lease, a new replacement, a replacement whose maker no longer qualifies,
and the marker of a source that grew past its bound join the ledger, and the incident stays open,
also when residuals were accepted. Other new objects do not join the ledger and do not stop a close.
The transaction that closes makes the listing itself. Only the readers of SCIM, adapters and
dynamic providers list right before it, each in a transaction of its own, so a SCIM credential
a responder makes in that short gap is not seen.

**A responder's replacement.** The exception exists because responders need replacements, so a pass
must not revoke them. A machine credential or federation binding issued after the incident opened
is listed as `consumer.adopt`, `unknown`, when the server's own record of its maker names someone
who held `credential-reset` for the incident before it opened, through a grant that still exists,
who is not contained or restricted, and who has not been the subject of an account incident or
contained by any incident that is open or closed after the credential was made. A release does not
clear that: what the account made before may be the attacker's, and until that other incident
closes nobody has settled what the account does after it. A credential the ledger already lists to
revoke stays that. The check spans orgs, as
containment does, and shows only as an item to revoke. Such an item does not stop a pass, and its owner only reads: it confirms the item once
the credential is no longer live, and never revokes. Until then a person attests it, or revokes
the credential by hand. The maker may attest it too, as a responder may already close the incident.
Someone who became a responder during the incident does not qualify. When the maker stops
qualifying, the next listing adds the credential as an item to revoke, also after it was attested.
An item to revoke stays one, even if the maker qualifies again. Other credentials record no
maker (SCIM) or are the maker's own (developer credentials, leases), and an invitation offers
access, so those stop a pass and are revoked by the next one, also when a responder made them.

## Not decided here

- Alert-driven or automatic containment. F3 ([#1038](https://github.com/Hikyo-Org/Hikyo/issues/1038))
  owns detection and escalation and must not add a global trigger without a new decision.
- Scheduled rotation and overlap ([#148](https://github.com/Hikyo-Org/Hikyo/issues/148)), except where the amendment above overlaps: the halt of a contained account's rotations.
- Independent evidence retention and export completeness
  ([#1035](https://github.com/Hikyo-Org/Hikyo/issues/1035),
  [#1036](https://github.com/Hikyo-Org/Hikyo/issues/1036),
  [#1037](https://github.com/Hikyo-Org/Hikyo/issues/1037)).
- Provider-specific upstream revocation calls.
- The API, CLI and web surface for the ledger. They follow the accepted options and the
  api-cli-surface ADR and are specified in the implementation issue.

## Follow-ups outside this proposal

Small fixes inside existing behavior. They are not folded into this docs change and each
needs its own reviewed PR.

1. **Persist delegation revocation in the other generation-advancing flows.** Credential
   establishment (`internal/service/auth.go:893`), self-service recovery issuance
   (`internal/service/factors.go:1176`) and the passkey clone sweep
   (`internal/service/webauthn.go:587`) advance the generation, which already denies
   delegation use, but do not persist `revoked_at` or the revocation event the way reset
   (`credential_reset.go:281`) and password change (`password.go:113`) do. Listings and
   incident reconciliation can show those delegations as unrevoked.
2. **Record pending leases when the provider admin credential is cleared.**
   `Dynamic.RevokeCredential` (`internal/service/dynamic.go:317`) could add the count of
   non-terminal leases to its audit event. An additive field, no behavior change. Refusing
   the clear is a behavior change and belongs to O6.
3. **List non-terminal leases above environment level**, as read-only listings under the
   existing `lease-inspect` formula.

## Decision record

The owner accepted every recommendation on 2026-11-12 ("as recommended").

| Decision | Accepted option |
| --- | --- |
| O1 mechanism | B: ledger plus a reversible `contained` principal state |
| O2 capability and assurance | B: reuse `credential-reset`, no new atom |
| O3 last manager and lockout | A: refuse, no override |
| O4 release | A: separate act that never revives anything |
| O5 durability | B: durable ledger |
| O6 upstream reach | A: local outcomes plus attestation, with replace-before-clear |
| O7 instance scope | A: no in-product lockdown |
| O8 personal values | A: pause the personal-values deletion clock |
| #1471 rotations | B: account-scope object kind, halt word `incident_contained` (declared amendment, 2026-11-23) |

The elaborations under O2 and O3 (containing a linked-identity account over the network,
an org-scope holder opening a project or adapter incident, the credential-retention
reading of the instance-capability floor, and the separate recovery lookup under O1) are
this ADR's reading of the accepted options. They are open to change in the implementation
review.

Acceptance of this ADR does not authorize an implementation, a release or a production
change. The issue's acceptance items that need running software (real session and
delegation failure tests, adversarial remint during containment, restart and concurrency
tests, an interface exercise on desktop, mobile and CLI, and an isolated recovery rehearsal)
remain to be delivered by the implementation.

## Owner decisions

- **Self-containment stays refused.** The owner functions refuse containing the operator's
  own account. This keeps the lockout guard of O3. An override would need its own decision.
- **An org incident that lists the operator hands off.** Such an incident yields a contain
  item for the operator that the operator's own run always refuses. That account item stays
  open, so the incident cannot close clean while it is, whatever state the operator's
  rotations are in. Another authorized responder must handle that item for a clean close;
  nothing requires a rotation to be resumed. The operator hands the incident to another
  responder.
- **An org incident halts its org's own rotation; the same person's rotation in another org
  is not touched** (2026-12-03). The owner was told that this departs from O2 and accepted
  it. The amendment above states the authority.
- **An org incident lists the rotations of members contained earlier** (2026-12-03),
  following option B of 2026-11-23. The contained account is not listed again.
- **An object outside the item stays live.** An owner whose item names an object outside
  the incident, or one placed elsewhere than the item says (another project, environment
  or org), answers not found and leaves the object live.
- **Gone means gone from the whole instance** (2026-11-27, option A of the #1538 review).
  An object absent from the item's placement is confirmed only when no row for it exists
  anywhere in the instance. This holds for machine credentials, email invitations, SCIM
  credentials, leases, adapter targets and rotations; an id found in another org answers
  not found and stays live. A session is confirmed only when no principal holds it, so
  another principal's live session answers not found and stays live. The probes run after
  the owner authorizes at the incident's own scope and answer only confirmed or not found.
  A tenant item whose project or environment no longer resolves when the owner runs is
  settled the same way, under the incident's org operation, for every tenant owner; only a
  lost grant at a placement that still resolves leaves the item blocked. When the item's
  org no longer resolves either, the deleted-org rule above applies.
- **A delegation id with no row stays unknown.** A developer delegation the item names but
  no row holds at the item's placement is not confirmed: the item stays open as unknown.

## Review record

Disposition for the #1471 amendment (task-level): cross-model review not run; the owner
policy of 2026-10-29 makes it optional; independent same-provider Standards and Spec review
done (claude-opus-5-5), findings repaired; not CLEAN for cross-model.

Independent Spec review ran in two rounds against issue #1039; its findings were
addressed in the text. Independent Standards review is recorded on the pull request.
Cross-provider review did not run and is not CLEAN. Maintainer security review and the
human merge gate remain required.

Accepted owner decision (slice 4, #1549): keep the six `/api/v1/incidents` routes on
`x-hikyo-class: unauthenticated` with `x-hikyo-artifacts: [human-session]`, the credential-reset
precedent recorded under the tenant-isolation ADR's dynamic-authority exception. The follow-up to
class the routes that name an org (org, project and adapter opens and every `{incident}` route)
with the tenant probe harness, leaving the dynamic class to account and instance incidents, is
[#1569](https://github.com/Hikyo-Org/Hikyo/issues/1569). The maintainer security review and the
human merge gate remain required.

#1569 disposition (2026-12-13): every incident route became dynamic-authority
(`x-hikyo-class: dynamic`). A route carries one class, and the `{incident}` routes include
instance incidents, which have no org. The tenant-harness split for the org-bearing routes was
not taken.
