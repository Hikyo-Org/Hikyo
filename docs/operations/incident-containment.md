# Incident containment and credential recovery runbook (DRAFT)

> **Draft, pending the implementation of the [accepted incident-containment ADR](../adr/incident-containment.md).**
> It is for [#1039](https://github.com/Hikyo-Org/Hikyo/issues/1039). The numbered
> sections use only commands and behavior that exist on `dev` at
> `426bf59ceb8787234d425f1d5bd2055569fd92d3`. The
> [incident ledger commands](#the-incident-ledger-commands) now record an incident and
> enumerate a scope; what they replace, and what is still manual, is listed under
> [What the ADR changes, and what it does not yet](#what-the-adr-changes-and-what-it-does-not-yet).
>
> **Not executed against a deployed instance.** The commands are source-verified
> against `internal/cli/testdata/help.txt` and the host usage strings, and their
> behavior is covered by the tests named in [Evidence](#evidence-and-limits).
> Exercise every step first against a disposable instance with synthetic credentials.
> The [verified inventory](../design/incident-containment.md) explains why each step
> exists.

## Read this first: what does not contain anything

Operators lose time by mistaking one of these for containment.

| Action | What it does | What it does not do |
| --- | --- | --- |
| Reset issuance (`account reset-credential`, `admin reset-credential`) | Advances the target's generation, deletes its sessions, revokes its developer delegations, issues a one-time establishment authority | It does not replace the password. The old password and every enrolled factor or linked IdP still sign in until establishment completes, and even then they are not revoked |
| Ordinary `logout` | Ends one session | Leaves developer delegations active until expiry or explicit revocation (a locked decision) |
| `adapter credential revoke` | Clears Hikyo's encrypted copy of the PAT and retires its jobs | Does not revoke the PAT at the provider, and removes the credential a later remote scrub needs. Refused while a scrub job or route move is pending |
| `dynamic-provider credential revoke` | Clears the stored admin credential | Does not drop any lease role. Refused while a lease or rotation run still needs the credential |
| `lease revoke` | Queues a revoke that a worker performs later | Is not immediate. `revoking` and `unknown` are pending, not revoked. A dropped PostgreSQL role does not end sessions already connected |
| `remote remove` | Deletes the local stored credential for a peer | Does not revoke the credential on the serving instance |
| `instance-config provider disable` | Stops new sign-in through that provider and revokes delegations minted through it | Does not log the user out of the provider, and does not end sessions minted through other methods |
| DEK, master or root rotation | Changes envelope keys | Revokes no bearer and no upstream credential, and does not make already stolen plaintext or backups safe |
| `rotate-token-key`, `rotate-scanning-key` | Changes delivery change tokens, drops scanning dismissals | Is not authentication-token revocation |
| Privacy `restrict`, `erase`, `release` | Data-subject actions with their own receipts | Not an incident tool. Never use them for containment |

Hikyo cannot recall plaintext it has already delivered. Rotation never proves that a
consumer, cache, CI variable, process environment or copied export has stopped using
an old value.

## Prerequisites

1. **Versions.** The CLI and the server must be built from the same `dev` revision or
   later. `rotate-dek` and `reencrypt` need a build that includes
   [#1042](https://github.com/Hikyo-Org/Hikyo/pull/1042) (merged 2026-10-28); earlier
   builds panic. Confirm with `hikyo --help` that these lines exist:
   `hikyo rotate-dek --instance-scope --yes` and `hikyo rotate-dek --org O --project P --yes`.
   Do not use the nightly 59 build (`daa2bd76`) mentioned in the parent assessment.
2. **A trusted response environment.** A workstation and network path that the
   suspected attacker does not control, with a CLI profile that has no inherited
   `--org`, `--project` or `--env` defaults, and a verified instance identity before
   any mutation. Target resolution order is flag, `HIKYO_*`, `./.hikyo.json`, context.
3. **Authority.** Record before starting who can act. Network reset needs
   `credential-reset` and an MFA-mandatory session. Org-scope holders reach only
   targets whose grants lie in exactly one org. Instance-capability targets have no
   network reset path and need the host-local command. Removing a member needs
   `manage-members` at the addressed scope. While an incident is open, only a holder of
   `credential-reset`, signed in with a second factor, can give access or mint credentials in
   its area, and still needs the permission for that action. Before you open one, make sure that somebody holds
   `credential-reset` together with `manage-members` and `manage-identities` there.
   Afterwards only a responder can make a second such person, or `hikyo admin grant` on the
   server host.
4. **A clean second manager** at every affected org and at instance scope, with
   independent authentication and recoverable custody, before any grant is removed.
   The last-manager invariant refuses removal of the last holder. Do not widen a
   capability to get around a refusal.
5. **An incident journal outside the affected datastore and backup failure domain.**
   Write each planned step before running it and each committed outcome after. A lost
   response, a restart or a missing audit event means `UNKNOWN`, not success. Read
   current state before resuming. Never record bearer values, passwords, root keys or
   delivered plaintext in the journal.
6. **Output files, never argv.** Pass secrets with `--output-file`, `--stdin` or
   `--value-file`. Do not use `--dangerously-print` and never paste a secret into chat.

## 1. Classify the incident

The classification decides how far to go. Uncertainty widens the investigation. It
never becomes a claim of confirmed exposure.

| Situation | Containment depth |
| --- | --- |
| **Blocked attempts**: refusals and throttling, no established disclosure | Preserve evidence, tighten edge limits, review the instance trail. No revocation and no shutdown. Whole-instance shutdown from a detection signal is an attacker-triggered outage |
| **Credential theft**: a human, developer, machine or federation credential is known or suspected to be held by someone else | Steps 1 to 6 for each affected principal and each credential it could reach. Step 7 only if key material was exposed |
| **Provider disclosure**: a platform that holds Hikyo configuration or Hikyo-held upstream secrets disclosed data | Steps 1 to 3, then step 5 for every secret reachable from the exposure window, even without a suspicious Hikyo audit event. Steps 6 and 7 as exposure warrants |
| **Host or database compromise**: an attacker may have run code on the host or written to the database | External isolation and clean recovery. Do not trust any answer from the compromised process or datastore. Steps 1, 2, then 7 to 9 on a clean installation. Hikyo audit and ledger state from the affected datastore is evidence to investigate, not proof of containment |

## 2. Preserve evidence and isolate

1. Record the incident owner, UTC timeline, suspected entry point, exact binary or
   image digest, instance identity, and the affected principals, scopes, credentials
   and consumers.
2. Preserve trusted edge, provider, cloud or cluster, database and host records, and
   a consistent encrypted archive, before destructive changes where that is safe.
   When exfiltration is active, do not delay isolation to collect everything. Keep
   incident copies apart from the last approved recovery point.
3. Isolate at the firewall, proxy, cloud or cluster boundary using an independently
   trusted account. Cover every HA node, alternate listener, automation writer, SCIM
   caller and peer instance, and stop delivery consumers and jobs where needed.
   The scheduler and provider queues are writers too. Verify a denied request from
   an untrusted synthetic source and a working clean operator path.
4. Instance audit export and the F2 to F4 evidence work are owned by
   [#1035](https://github.com/Hikyo-Org/Hikyo/issues/1035),
   [#1036](https://github.com/Hikyo-Org/Hikyo/issues/1036) and
   [#1037](https://github.com/Hikyo-Org/Hikyo/issues/1037). Do not accept HTTP 200
   or partial JSONL as proof that an export is complete. Missing evidence is reported
   as missing.

Hikyo-level steps below run behind this isolation. They are not a substitute for it.

## 3. Enumerate affected authority

There is no single listing of everything. Run each, in every organization, and record the
result in the journal. Expand the set to principals, service accounts and grants the
attacker created or changed.

```sh
hikyo access grant list --instance-scope -o json
hikyo access grant list --org ORG -o json
hikyo access rule list --org ORG -o json
hikyo access member list --org ORG -o json
hikyo personal offboarding-report NAME -o json    # shared keys received, service accounts created
hikyo sa list -o json
hikyo sa credential list --sa SA -o json
hikyo dev session list -o json
hikyo scim binding list
hikyo scim credential list BINDING
hikyo instance-config federation-issuer list -o json
hikyo instance-config provider list
hikyo instance-config oauth2-provider list
hikyo remote list -o json
hikyo remote-credential list
hikyo remote-invite list -o json
hikyo adapter list -o json
hikyo adapter target list --adapter ADAPTER
hikyo dynamic-provider list -o json
hikyo lease list --env ENV -o json                # per environment only
```

`dev session list` and `lease list` hold everything still in force. They leave
finished rows beyond the 200 most recent out, and then say so on stderr. Read those
from the audit trail, which goes back as far as audit retention.

Known enumeration gaps (the ADR addresses them): developer delegations of other users
are listed only per project through the project view or API, or for one account with
`hikyo admin machine-access` on the server host; leases are listed only per
environment; there is no record of what an operator already handled. Treat every
object you could not list as unresolved.

## 4. Revoke Hikyo authentication

Do these in order inside each affected principal's scope, with the isolation in place.

### 4.1 A human principal

Contain the account through the incident ledger ([commands below](#the-incident-ledger-commands)).
Containment stops every sign-in method and every use of the account's grants without
removing a grant, so there is no grant to remember and restore. It does revoke developer
delegations for good, and `resume` halts the account's scheduled rotations: resume those
yourself after release.

Before you start: you need `credential-reset` (no role template seeds it; the first
administrator does not hold it) at the account's one organisation, or at the instance,
and a session that passed multi-factor sign-in. Granting it to yourself ends your
session, and a host-local `hikyo admin grant` is the other way to add it.

For an already contained account `incident open` answers not found, and no command looks
an incident up by account. Take the incident ID from your handoff, or from the instance
audit trail:

```sh
hikyo audit query --instance-scope --operation incident.principal_contained -o json
```

This needs `audit-read` at the instance, which `credential-reset` does not include and an
organisation's `audit-read` does not reach; without it, ask someone who holds it. In the
newest event whose `payload.principal` is the account, `object_id` is the incident ID.
The oldest events come first: while `exhausted` is false, repeat with `--after-seq` set to
`next_after_seq` and `--to-seq` set to `upper_seq`. Then read it with
`hikyo incident show INCIDENT`.
Containing the last `manage-members` holder of an organisation, or your own account, is
refused and the item reads `refused`: assign another clean manager first, and have another operator
contain your own account. An account incident holds only what that account receives or makes, so
anybody who may grant `manage-members` can assign the new manager. When an incident on the
organisation or one of its projects is open too, it takes a responder.

```sh
hikyo incident open --scope account --account PRINCIPAL          # lists; holds new grants, rules, credentials
hikyo incident resume INCIDENT                                   # lists what it would run
hikyo incident resume INCIDENT --yes                             # contains; asks for your code
hikyo incident items INCIDENT                                    # account.contain and session.revoke read done
```

Expected result: the account's sessions answer `authentication required`, a new login
is refused with the right password, and `hikyo access grant list` still shows its grants.

Recover and release, only when no compromised factor, identity provider or policy
writer can still act (4.5):

```sh
hikyo account reset-credential PRINCIPAL --output-file ./reset-authority   # while contained
hikyo admin reset-credential --principal PRINCIPAL --output-file ./reset-authority   # instead, on the host
hikyo account establish-credential --instance INSTANCE --as USER           # run by the owner
hikyo incident attest INCIDENT ITEM                                        # each linked identity, if any
hikyo incident release INCIDENT PRINCIPAL --yes                            # asks for your code
hikyo incident close INCIDENT
```

Expected result: before release the new password is still refused, and `release` is
refused until the credential is established. After release the owner signs in and holds
the grants the account had. Release restores no session or delegation.

- An account with a linked identity refuses the network reset (it answers as for an
  unknown account): use the host command. An account with a linked identity and no
  password needs no reset, only the attestations. One with neither must get a password
  through a reset before release.
- A reset replaces at most the password. A contained owner cannot sign in to replace a
  factor, so for a compromised authenticator, passkey or recovery code add `--factors` to
  the host command. It removes every second factor and recovery code, and deletes the
  person's personal values if that leaves the account unqualified for them.
- Enrolled authenticators, passkeys and service accounts the person created are listed as
  items that nothing resolves or attests, so `close` needs `--with-residuals`, which
  records them as residuals.

#### When the ledger cannot contain the account

An account with instance rights, or whose only organisation is the instance's own (the
`Hikyo` organisation), is handled on the server host; `incident open` answers not found
for it. No single host command contains an account yet. What the host offers:

- `hikyo admin reset-credential --principal PRINCIPAL --output-file ./reset-authority`
  ends the account's sessions and developer delegations and issues a new establishment
  authority; with `--factors` it also removes every second factor and recovery code. The
  old password works until the new one is established.
- `hikyo admin revoke-sessions --confirm` ends every session and developer delegation of
  everyone on the instance. It changes no password, factor or grant.

Use the sequence below with them. It also applies to any account that still answers not
found after you have checked your authority.

Use the sequence that [#1085](https://github.com/Hikyo-Org/Hikyo/pull/1085) tested
(`TestManualIncidentContainment`). Reset last, because removing authority first means
a session created by a still-valid old password or factor cannot read or regrant.

For an account no incident can open, first run `hikyo admin machine-access --principal
PRINCIPAL` on the server host. It lists the developer delegations to handle in 4.2, the
service accounts to handle in 4.3, and the scheduled rotations, which it can halt. How to
replace the credentials those rotations delivered, and what the listing leaves out, is
in [the incident ledger commands](#the-incident-ledger-commands). No account incident
can be opened on an account with an instance-scope grant, or on one whose only organisation is
the instance's own, so none holds what it adds. One with instance-scope `credential-reset` can
still add things under any other incident. For these accounts, run the command again after the
last step below, with `--halt-rotations --confirm` if you halted rotations.

1. Remove every effective grant and rule of the principal, one exact row at a time,
   re-listing after each. Include instance scope, every org, project and environment
   depth, and rules. SCIM, structural and lockout-retention origins need their own
   owner (4.4) and block completion.

   ```sh
   hikyo access grant remove --instance-scope --principal PRINCIPAL --capability CAPABILITY
   hikyo access grant remove --org ORG --project PROJECT --principal PRINCIPAL --capability CAPABILITY
   hikyo access rule remove RULE --org ORG
   ```

   **Personal-values clock.** Losing read and reveal suspends the person's personal values
   and deletes them after 14 days (`PersonalRetentionWindow`,
   `internal/service/personal.go:696`). If the person must stay without authority for
   longer, tell them, or regrant read and reveal where the incident allows. The
   containment in 4.1 does not start this clock: it pauses it (ADR O8).

2. Issue the final reset. Use the tier that applies:

   ```sh
   hikyo account reset-credential PRINCIPAL --output-file ./reset-authority      # network
   hikyo admin reset-credential --principal PRINCIPAL --output-file ./reset-authority   # host-local
   ```

   After the sweep the target has no grants, so a network reset needs an
   instance-scope `credential-reset` holder; an org-only holder is refused. An
   instance-capability target or an account with a linked identity needs the host-local
   command. Never expose the host command as a network route.
3. Deliver the authority out of band to the verified owner, who runs
   `hikyo account establish-credential --instance INSTANCE --as USER|EMAIL`.
4. **Do not regrant while a compromised password, factor, IdP, provisioner or policy
   writer can still act.** A reset replaces at most the password. Remove or replace the
   other methods through their owners: enrolled factors, passkeys and recovery codes
   (`account factor`, `account passkey`, `account recovery-codes regenerate`) and
   linked identities (4.5).

Expected result: old session and developer bearers are refused. A fresh login through
a method that is still allowed reaches no read, disclosure, self-regrant or developer
mint. Prove it with synthetic equivalents in a drill. Never replay a stolen production
secret to generate evidence.

### 4.2 Developer delegations

A person ends their own with `hikyo dev session revoke --all` or
`--id CREDENTIAL`. This covers only their own credentials on that instance. An
authorized project administrator inspects and revokes other users' credentials through
Project settings or the project developer-credential API, never by borrowing a bearer.
A reset also retires all the target's delegations. Explicit revocation of a session
revokes its delegations. Ordinary logout does not.

### 4.3 Machine and federation credentials

Reset does not touch these. Enumerate every principal the attacker used or created.

```sh
hikyo sa credential list --sa SA
hikyo sa credential revoke --sa SA --id CREDENTIAL
```

Federation bindings are listed and revoked through `sa credential`. Removing an issuer
(`instance-config federation-issuer remove --id ID`) does not replace enumerating and
revoking its bindings. `sa delete --id ID` releases the identity's grants, so use it
deliberately. `sa credential rotate` revokes its predecessor right after delivery of
the replacement, without waiting for adoption, and a failed final revoke leaves both
live, so check its result. Under an open incident on the project or organisation, only a
responder can run it. Turn off a project's machine delivery where it is not needed
with `hikyo project-settings machine-reveal set --enabled false`. That does not disable
human access.

### 4.4 SCIM

Fence the provisioner first. While an incident is open on the organisation or project, a
push that would give access there is refused. Without one, a still-authorized
provisioner can regrant.

```sh
hikyo scim credential revoke BINDING CREDENTIAL
hikyo scim binding delete BINDING
```

Grants that come from SCIM origins are released through SCIM, not by a manual grant
removal. A surviving lockout-retention origin means the org has no other manager:
assign and verify a clean manager first. When an incident on the organisation or
one of its projects is open, a responder does that.

### 4.5 Login providers and linked identities

A compromised allowed IdP or factor can sign in again. Disable or replace the provider
(`instance-config provider disable NAME`, `instance-config oauth2-provider delete SLUG`)
and unlink identities through the account owner. Disabling a provider revokes the
delegations minted through it and does not revoke the user's session at that provider.
Instance-capability holders keep a local credential by design (the human-auth
lockout floor), so do not remove the last one.

### 4.6 Peers

`remote remove` is not revocation. Revoke on the serving instance and reconcile both
sides.

```sh
hikyo remote-credential revoke --id CONNECTION
hikyo remote-invite revoke --id INVITATION
```

## 5. Replace upstream secrets

Replace first, clear local custody last. Hikyo records custody. The provider decides
validity.

| Credential | Order | Verify |
| --- | --- | --- |
| API, cloud, AI, billing, registry or Git provider key | Revoke and replace at the provider with a minimum-scope key from clean custody; then update the value in Hikyo | The old key fails at the provider. Editing the value in Hikyo invalidates nothing |
| Adapter PAT | Pause targets (`adapter target pause`); replace at the provider; `adapter credential set --adapter ADAPTER --value-file PRIVATE_FILE`; remove targets while the old PAT still authenticates if remote names must be scrubbed; only then `adapter credential revoke` | Provider refuses the old PAT. `credential revoke` alone is local only, and a dead PAT leaves remote names orphaned |
| Dynamic provider admin credential | Keep a usable clean admin credential until every lease is terminal. Use `dynamic-provider credential set`, not `credential revoke`, to replace it. Then revoke the exposed credential at the database | `lease list --env ENV` shows no `revoking`, `unknown`, `renewing` or `minting` rows. `hikyo_dynamic_effects_unknown` is zero |
| Dynamic leases | `lease revoke LEASE --env ENV`, then wait for a terminal state. For an `unknown` effect, `lease settle LEASE --env ENV` asks the worker to reconcile it | A dropped PostgreSQL role refuses new logins only. Terminate existing sessions in the database with separately authorized DBA action (`pg_terminate_backend` or the pooler), and verify the exact old role and session set |
| Remote and SCIM credentials | Section 4.4 and 4.6 on the serving side | Peer or provisioner call is refused |
| SSH CA, PKI, transit, TLS and signing keys | Replace through their own owners and revoke issued certificates or signatures where they apply | Relying parties refuse the old material. Envelope rotation is not a replacement |

For a confirmed compromise, revoke exposed authority promptly even if that interrupts
service. For planned rotation, mint the replacement, deploy and test all consumers, then
revoke the predecessor. Scheduled provider rotation belongs to
[#148](https://github.com/Hikyo-Org/Hikyo/issues/148); this runbook is manual.
An incident on an account lists the account's scheduled rotations
and halts each with `incident_contained`. An incident on an org halts only the rotations
in that org whose recorded authority is an account it selects; the same account's
rotations in other orgs are not touched. A release never resumes a halted rotation: resume
each one yourself after the replacement credentials are in place.

## 6. Consumer adoption

For every replaced secret, list its consumers: environment variables, rendered files,
Kubernetes Secrets, CI variables, caches, long-lived processes, exports and archives.
Redeploy or restart them only through the clean deployment path, confirm each uses the
replacement, and only then treat the old value as dead. Record any consumer you could
not reach as an unresolved residual. Do not use an exposed secret as a rollback.

## 7. Encryption custody (only when key material may be exposed)

First recover a clean host and configuration. Preserve the independently approved
archive, the original matching root and the age identity in separate failure domains.
New keys do not make a stolen readable copy unreadable. Run each phase to completion
before the next.

1. Generate the new root through the clean custody owner, enroll its alias in
   `rollout.rootSources`, and mount it through the
   [configuration rollout](../site/src/content/docs/docs/configuration-rollouts.mdx)
   procedure. `HIKYO_NEW_ROOT_KEY_FILE` must name the enrolled mounted projection
   `/run/hikyo/rollout/sources/root/ALIAS/root-key`. An arbitrary path is refused
   (`internal/app/next_root_source.go:15`).
2. `hikyo rotate-root-key --prepare --yes`, install the enrolled candidate on every
   node, `hikyo rotate-root-key --verify --yes`, then `--finalize --yes`. An interrupted
   dual-wrapper state is pending, not final.
3. `hikyo rotate-master-key --yes` only after the root is finalized.
4. `hikyo rotate-dek --instance-scope --yes`, then `hikyo reencrypt --instance-scope`,
   and for each affected project `hikyo rotate-dek --org ORG --project PROJECT --yes`
   then `hikyo reencrypt --org ORG --project PROJECT`. Resume re-encryption until no
   rows move; a new DEK version is not completed recovery.
5. If exposed, `hikyo rotate-scanning-key --yes` (drops scanning dismissals) and
   `hikyo rotate-token-key --yes`. Neither revokes a bearer or a provider key.
6. Prove independent root escrow for the finalized root and create and test a new
   encrypted recovery point.

Historical stolen ciphertext stays readable to whoever holds the old key material.

## 8. Restore and reconcile (host or database compromise)

Rebuild on a verified clean installation. Choose an archive believed to predate the
compromise using independent evidence, because restore does not establish that fact.

1. Stop every writer and scheduler on every node. Authenticate the archive.
2. **Drill first** against a disposable, empty scratch target of the matching engine.
   A drill writes health and audit state to the source. It is not read-only.

   ```sh
   hikyo restore drill --from ARCHIVE --identity-file IDENTITY --root-key-file ROOT_KEY_FILE --principal PRINCIPAL --project ORG/PROJECT --target-sqlite NEW_EMPTY_FILE
   ```

   `--identity-file` and `--passphrase-file` are alternatives, not both. The drill
   needs the original root key as a file (`--root-key-file` is required) and never
   persists it.

3. Restore to the empty production target with the installation's configuration
   loaded and `HIKYO_DB` naming the empty target:

   ```sh
   hikyo restore run --from ARCHIVE --identity-file IDENTITY
   hikyo restore status
   hikyo restore reconcile --principal INDEPENDENTLY_APPROVED_PRINCIPAL
   ```

4. Restored authentication state is inert. Reconcile each human and their roles
   independently, prove identity again, enrol clean factors, and review grants,
   rules, providers, federation bindings, remotes and dynamic leases against current
   provider reality before re-enabling any worker. Restore clears outbound credential
   custody. Re-enter clean credentials. It does not revoke any upstream secret.
5. Reapply independently approved privacy receipts through their owner. A restore
   from before a containment action does not carry that action, so re-apply it from
   your journal.
6. Complete the fresh recovery-incarnation evidence and admission before serving.
7. `hikyo restore status` marks contained principals; `restore reconcile` re-asserts grants and
   never lifts containment, so release each one through its incident (`hikyo incident release`).

## 9. Prove the outcome before reopening

1. Revoked human, machine, developer and federation artifacts fail. Intended
   least-privilege replacements succeed. Check running database sessions and consumer
   caches separately.
2. Every affected upstream credential is revoked, provider usage is understood and
   asynchronous lease cleanup reached a verified terminal state.
3. Final key epochs, re-encryption completion, new custody and a successful isolated
   restore drill are recorded. `hikyo doctor` is supporting health evidence, not a
   compromise detector.
4. Generate a synthetic failed login and a denied authenticated action. Require
   independent evidence receipt and a real operator notification. A mechanism that is
   not yet delivered is reported as unavailable, not passed.
5. No unexpected privileged change, process, destination, binding or grant remains.
   Reopen ingress in stages, regrant the independently approved minimum, and keep
   enhanced review for a period chosen from the exposure window and log coverage.
   Keep `HOLD` for any scope you could not verify.

## The incident ledger commands

`hikyo incident` and the `/api/v1/incidents` routes record an incident and work its
items through the owner functions. They need a human session that passed
multi-factor sign-in, with `credential-reset` at the incident's organisation, or at
the instance for an incident that spans several organisations or none. An account
incident's organisation comes from the account's footprint: every organisation that
holds any row about the account (a grant, an access grant, a rule or its SCIM
provisioning; for a machine principal also its service account or developer
credential), not its grants alone. An account
whose footprint is one organisation needs that organisation's authority; a footprint of
several organisations, or none, needs the instance's. An account that holds an
instance-scope grant is host-local: its incident is refused as one that does not exist,
and [the fallback in 4.1](#when-the-ledger-cannot-contain-the-account) applies. A
session that did not pass multi-factor sign-in reads every incident as one that does
not exist: run `hikyo account factor step-up` and retry.

- From the server host, `hikyo admin machine-access --principal <id>` lists what an
  account left behind that acts without it: the service accounts it created with
  their live credentials, its live developer delegations and the scheduled rotations
  under its authority. It is not everything. It leaves out:
  - deployment adapters that run under the account: run `hikyo adapter list -o json` in
    every project and compare `authority_principal_id`, which the table does not show;
  - dynamic providers and issued leases, credentials the account minted on service
    accounts others created, and remote-instance connections and pairing invites: use
    the commands of [section 3](#3-enumerate-affected-authority).

  It shows at most 1,000 of each kind. When there are more, that kind's count reads
  `more than 1000` and a `PARTIAL` line follows: the file is then not the complete
  record, and no option shows the rest. Find it with these, by the account's principal id:
  - `hikyo sa list -o json` in every project, and compare `created_by`;
  - `hikyo rotation list --env ENV -o json` of every environment, and compare
    `authority_principal_id`. It shows 100 per page: go on with `--after`;
  - Project settings in the browser for developer delegations. No CLI command lists those
    of somebody else.

  The listing goes to standard error: add `2> machine-access.txt` to keep it for the
  journal. Run it with the server's own configuration and root key.

  `--halt-rotations --confirm` also halts those rotations, listed or not, except those a
  restore holds. The command changes nothing else: it does not contain the account, and
  revokes no credential or session. If it fails halfway, the message says how many
  rotations it halted at least; run it again. The listing runs in one transaction of at
  most 15 seconds, so an account with thousands of objects may fail to list. With
  `--halt-rotations --confirm` the rotations are already halted by then.

  **A halted rotation no longer extends the credential it delivered**, and the listing
  shows when that credential expires. The services that use it lose access then, so have
  a trusted person replace it in time. Resuming is no replacement: it keeps the rotation
  under the same account. Set a new value by hand, or replace the rotation:

  ```sh
  hikyo rotation delete ROTATION --env ENV
  hikyo rotation create --provider PROVIDER --key PASSWORD_KEY --username-key USERNAME_KEY \
    --interval INTERVAL --revocation-delay DELAY --env ENV
  hikyo rotation run-now NEW_ROTATION --env ENV --confirm-destructive
  hikyo rotation runs NEW_ROTATION --env ENV
  ```

  **Do not leave out `run-now`.** A new rotation first runs one full interval after its
  creation, which can be later than the old credential's expiry. The new run also revokes the
  old credential: DELAY after it published, or at the credential's own expiry when that comes
  first. So choose a DELAY that is longer than your services need to take the new value. Then
  check with `runs` that the run published, and check within DELAY that every service uses the
  new value. An environment that is protected or under an approval policy refuses the new
  rotation: set the value by hand there. A delete is refused:
  - while a run is in flight: let it finish, or add `--abandon`, which closes the run and
    can leave a role behind at the provider, so read `hikyo rotation runs` first;
  - while a restore holds the rotation. Read `hikyo rotation runs ROTATION --env ENV` first,
    because a release also drops new credentials that were never published, and a service may
    use one. Then pause it, release it and delete it, in this order. A release of an active
    rotation is refused when its account is contained, restricted or has lost its rights, and
    a paused one cannot run again. Leave out the pause when it is already paused or halted:

    ```sh
    hikyo rotation pause ROTATION --env ENV
    hikyo rotation release-hold ROTATION --env ENV
    hikyo rotation delete ROTATION --env ENV
    ```

  Use the command for the accounts no account incident can open (section 4.1): an account with an
  instance-scope grant, one whose only organisation is the instance's own, one that is
  already contained, and one whose data is privacy-restricted or erased. The last two
  have no live delegation, and the rest is listed as usual. It refuses the id of a
  machine identity, which no incident opens either: handle that one in 4.3.
- `hikyo incident open --scope account|org|project|adapter ...` enumerates what
  the scope leaves behind, as items, and ends nothing. It also holds new
  grants, access rules, credentials and some settings there, except for `adapter` (see below). Opening a scope that
  already has an open incident adds only the missing objects.
- `hikyo incident list --org <org>` lists that organisation's open incidents, and
  `hikyo incident list --instance-wide` those no organisation owns. Each needs the
  credential-reset that reading one of them needs. The web page lists both, as far
  as you may read them.
- `hikyo incident show <incident>` and `hikyo incident items <incident>` read the
  ledger. The `items` table has the columns `ID`, `OBJECT`, `NAME` (what your own
  listings call a service account, dynamic provider or adapter; `-` when you may
  not list it), `STATE`, `REASON`,
  `ROTATION`, `OWNER` (the owner function that acts on the item) and `ATTESTABLE`
  (`yes` or `no`); `-o json` carries the same fields as `owner_function` and
  `attestable`. An item its owner refused reads apart from one that has not yet run,
  and a rotation shows its own state as the server read it just now.
- `hikyo incident open --scope account` answers "not found" both for an unknown
  account and when you lack credential-reset where the account holds access: its
  organisation, or the instance when it spans several.
- From opening until closing an account, organisation or project incident, new grants, access rules, credentials and some
  settings in its area need an incident responder. The
  [user page](https://hikyo.app/docs/incident-containment/#what-is-held-while-an-incident-is-open)
  lists what is held and what is not. A workload that asks for a new lease or certificate
  there is refused, so plan that interruption before you open an organisation incident.
- A `delivered_plaintext` item is out of scope: nothing recalls a value already
  delivered. Rotate it. List the keys of every environment in scope
  (`hikyo values list`) and the deliveries and reveals (`hikyo audit query`). Issue
  a new value at the system that accepts it and revoke the old one there. Store it
  (`hikyo values set <KEY> --stdin`, then the `hikyo values publish --versions` command it prints), or run the key's
  scheduled rotation (`hikyo rotation run-now`). Restart the consumers so they
  fetch it.
- `hikyo incident resume <incident> --yes` does the work. It lists the open items and
  stops unless you pass `--yes`, then asks for your authenticator code (or your
  password if you have no authenticator) and runs each open item through its owner
  function once. It cannot be undone. A one-time authenticator code is spent by that
  call; a password is checked again on each call. The call names exactly the items its own
  listing printed: `resume --yes` lists again, prints the list before the authenticator or
  password prompt, and sends the digest of that list. If another operator reopens, adds or
  settles items between that listing and the resume (even keeping the same number), the call
  is refused with a conflict and spends nothing: list again and confirm the new set. Nothing
  binds an earlier `resume` listing to a later `resume --yes` run, so check the list printed
  before the prompt. It never runs an item you did not see. In the web dialog, a conflict
  replaces the list with the current one and asks you to confirm again. The server also
  lists the scope again before it runs anything. It finds only the kinds an incident on that
  scope lists: machine credentials and leases only in a project incident, SCIM credentials and
  invitations only in an organisation incident, developer credentials in both and in an account
  incident. If one of those appeared since the last listing, it joins the incident and the call stops with the same
  conflict. The next resume revokes it. A replacement machine credential or federation
  binding made by someone who was a responder before the incident opened, and still is, is
  listed as `consumer.adopt` instead: attest it, or revoke it by hand if nobody knows it. When
  its maker stops being one, or came under suspicion since, the next resume or close stops and lists it to
  revoke, also after a release. A responder whom another incident contained and released makes
  replacements after that incident is closed: earlier ones are listed to revoke. Other new objects, such as a session, join it without stopping
  the resume and wait for the next one. Close lists the scope again too. The incident stays open
  when it finds such a credential, invitation or lease (a responder's replacement included), a
  replacement whose maker no longer
  qualifies, or a source too long to list that the incident does not name yet. Check what it
  added and close again. A close neither adds other new objects nor stops for them; in an
  organisation incident that includes everything about linked identities. Make replacements of SCIM credentials, developer credentials,
  invitations and leases after closing the incident. An account that has
  neither a password nor an authenticator (it signs in only through a linked identity) cannot
  resume, and the server refuses with a `400` whose detail is `no_proof_credential`. Hand
  the incident to another responder who has a password or an authenticator; federated
  step-up is tracked in #1590.

  Resume does not run every open item. An `enumeration_truncated` item marks a source
  that held more objects than the ledger lists: resume skips it, and the objects past it are not in the ledger, so the enumeration
  is incomplete. If it is about a person's linked identities, attest it, then attest each
  identity that this adds. No other such item can be attested: list and contain those objects by hand with sections 3 and 4, then close with `--with-residuals`,
  which records the marker as a residual. An open item no owner function acts on is
  skipped the same way. Resume reports both in its `skipped` count.
- `hikyo incident attest <incident> <item>` records your statement that an open item
  was dealt with outside this system. It is a statement, not a confirmation. Only an
  item whose outcome Hikyo cannot observe can be attested: an upstream secret, a
  consumer's adoption, an external identity, or an item whose reason is
  `upstream_not_observable`. The item list marks these `yes` under `ATTESTABLE`, and the web offers
  Attest only on them. The server refuses any other item with a conflict, including a
  blocked item, an enumeration marker that is not about linked identities, and work Hikyo observes itself, such as a
  session, a developer credential, an account containment or a rotation halt: have the
  item's owner resolve it, or another authorized operator resume it. The account the
  incident was opened on cannot attest its own items.
- `hikyo incident release <incident> <principal> --yes` ends the containment of one account
  the incident contained. It needs the same authenticator code (or password) as resume, spent
  once, and the release condition: for an account with a password, a credential
  establishment completed while this incident holds the account in its current containment,
  and an attested item for each linked identity. An establishment completed under an earlier
  containment, or while another incident held the account, does not count: after a handover,
  run a new reset and establishment while the receiving incident holds it. Without `--yes`
  it stops. The server answers an unknown incident with not found before it verifies any
  proof (the CLI still asks for the code first); with a valid proof, an unknown account and
  an account the incident did not contain answer the same not found. The web Incidents page has the same action. Release revives nothing. With
  `-o json` it prints `{"incident": …, "principal": …, "released": true}`.
- `hikyo incident close <incident>` needs `--with-residuals` while items are open. It is
  refused while the incident still holds a contained principal, with or without
  residuals: release that principal first, because a closed incident can no longer release it.
  When another open incident also recorded the principal as contained, closing hands the
  principal to the open incident with the lowest id and closes. That incident's evidence for
  the principal is reset: resume it again, attest the linked identities again and, for a
  password account, complete a new reset and establishment while it holds the principal,
  before release. The close answers `409` when no other incident holds it.

An unknown incident and one outside your authority answer the same way. A machine
credential or a developer credential is refused on every one of these routes.

## What the ADR changes, and what it does not yet

The incident commands above implement part of the accepted decisions:

- The incident ledger records each item with its outcome (`pending`, `done`,
  `unknown`, `blocked`, `attested` or `out of scope`), who attested it, and the
  residuals left at close. For an incident that is not a host compromise, it replaces
  the external journal.
- `hikyo incident open` enumerates the affected authority of one scope. It replaces the
  listing loop in section 3 for what it lists; an `enumeration_truncated` item marks
  where it stopped, and the objects past it still need that loop.
- Resuming an `account.contain` item puts the account in the reversible contained
  state, and `hikyo incident release` lifts it. Section 4.1 uses it; the grant sweep is
  its fallback.

### Clearing a credential that cleanup still needs

`adapter credential revoke` and `dynamic-provider credential revoke` refuse with a
conflict while Hikyo still needs the credential to finish cleanup: a queued or running
scrub job or an unfinished route move on the adapter, or a lease that is not yet
revoked, expired or failed, or an unsettled rotation run, on the provider. The refusal
names the counts. To replace a compromised credential, set the new one over it with
`credential set`: that needs no clear. An adapter accepts a new credential only while it
has an active target; with none, let the cleanup finish or abandon it.

`--abandon-cleanup` (API: `abandon_cleanup=true`) clears it anyway and needs the same
authority. Hikyo can then not remove the remote material or drop the database roles
until a working credential is set again. The audit event of the revocation records who
did it and the counts. Each open incident that already lists the adapter or provider
gains an open `cleanup.abandoned` item in the same transaction: clean up at the
provider by hand, then attest it, or close the incident with `--with-residuals`. With
no such incident, the audit event is the only record. A script that revoked while
cleanup was pending is now refused until it passes the flag.

## Evidence and limits

### Rehearsal of section 4.1

Run on 2026-12-27 against a disposable `hikyo server --dev` instance (SQLite, loopback)
built from `dev` at `5d52c6a21`, with synthetic accounts and passwords: a first
administrator holding a host-local `credential-reset` grant and a target holding `read`
on one organisation.

| Step | Observed |
| --- | --- |
| `incident open --scope account` | `account.contain` and `session.revoke` items not yet run; five items out of scope |
| `resume` without `--yes` | Listed 2 open items and refused |
| `resume --yes` with an authenticator code | 2 examined, 2 confirmed; both items done |
| Target's old session, then a password login | `authentication required` both times |
| `access grant list` while contained | The target's `read` grant still listed |
| `release --yes` before a reset | Refused |
| `account reset-credential`, then `establish-credential` | Credential established; login still `authentication required` |
| `release --yes` | Released; login succeeds; `read` grant unchanged; no session restored |
| `close` | Closed with 2 done, 5 out of scope |

Not rehearsed: an enrolled factor or passkey on the target, a linked identity and its attestation, an instance-capability target,
developer delegations, a second containing incident, PostgreSQL, and notification
delivery.

### Earlier verification

Source-verified at `426bf59ce`. Tests that cover the behavior this runbook relies on:

| Behavior | Test |
| --- | --- |
| Reset-only fails, grants plus final reset succeed, allowed factor cannot recover authority | `TestManualIncidentContainment`, `TestManualIncidentContainmentAllowedIdPCannotRemintAuthority` |
| Reset revokes developer custody, attributed to the operator | `TestCredentialResetTerminallyRevokesDeveloperCustody`, `TestCredentialResetConcurrentDeveloperMint` |
| Logout leaves delegations, explicit revocation ends them | `TestDeveloperLogoutAndExplicitSessionRevocation` |
| Network reset boundaries | `TestCredentialResetNetwork`, `TestManualIncidentContainmentCLI` |
| Dynamic cleanup stays pending and resumes | `TestManualIncidentDynamicCleanupResumes` |
| Role drop leaves an open PostgreSQL session | `TestProviderRevocationLeavesExistingConsumerSession` |
| Restore clears outbound credentials | `TestCompleteRestoreClearsEveryRestoredOutboundCredential` |
| Recovery order on live data | `TestFullRecoveryOrderOnLiveData` |

The first version of this runbook ran none of them. Running them, an exercise of
anything beyond section 4.1, notification delivery, provider cleanup and deployed
behavior are separate claims that remain open.
