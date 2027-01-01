# Hikyo machine identities & service accounts (ADR, locked 2026-07-31)

> **Declared amendment (2026-12-30, [#1630](https://github.com/Hikyo-Org/Hikyo/issues/1630); decided by the owner; originating record: [member-access-rules.md, Owner decision, 2026-12-30](./member-access-rules.md#owner-decision-2026-12-30), tickets [#17](https://github.com/Hikyo-Org/Hikyo/issues/17) and [#15](https://github.com/Hikyo-Org/Hikyo/issues/15), both open; review stated there):** in "Minting and widening", the widening row also asks for newly reachable config values: environments where the post-state satisfies `read(E)` and the pre-state did not. It requires `read(E)` from the actor. Minting is unchanged.

> **Owner-approved amendment (2026-12-23, originating ticket [#17](https://github.com/Hikyo-Org/Hikyo/issues/17), operative when the implementing change merges; independent adversarial review is recorded in the implementing change; cross-model review was not requested and is not CLEAN):** an external identity names exactly one service account in each **project**, not in the whole instance, and resolves only through the binding of the project the request names. See § [*Amendment: bindings are unique per project*](#amendment-bindings-are-unique-per-project).

> **Owner-approved amendment (2026-12-22, originating ticket [#17](https://github.com/Hikyo-Org/Hikyo/issues/17), operative when the implementing pull request merges; independent Standards and Spec reviews ran on the proposal; the owner waived cross-model review, which did not run and is not CLEAN):** a service account may carry an optional list of allowed networks. A credential used from another network does not authenticate. It is to be built before hosted GA. See § [*Amendment: allowed networks*](#amendment-allowed-networks).

> **Owner-approved amendment (2026-12-03, originating ticket [#17](https://github.com/Hikyo-Org/Hikyo/issues/17), operative when the implementing change merges; prepared under the SECURITY.md embargo, so reopening the ticket waits until the fix is public; independent Standards and Spec review is done; cross-model review was not requested and is not CLEAN):** any update to a federation issuer ends trust in that issuer's cached keys, even when a later update restores the same settings. See § *JWKS*.

> **Terminology amendment (2026-11-27, [#1334](https://github.com/Hikyo-Org/Hikyo/issues/1334)):** wording aligned to [GLOSSARY.md](../../GLOSSARY.md) ("installation" to instance); no decision changed. Owner-authorized in place of the cross-model review in GOVERNANCE.md; see the governance ticket.

> **Declared amendment (2026-11-17, [#17](https://github.com/Hikyo-Org/Hikyo/issues/17), operative when the implementing pull request merges; independent adversarial Standards and Spec review is recorded on that pull request; cross-provider review was not requested and is not CLEAN):** a GitHub Actions binding must also pin `ref_protected`, `runner_environment` and `job_workflow_ref` (presence required, any explicit string value; `job_workflow_sha` stays optional because it changes every commit for a same-repository workflow). Every required pin (all GitHub ones and the Kubernetes ServiceAccount UID) must be a JSON string, because those issuers emit them as strings (`repository_id` is `"74"`, not `74`); a required pin of another JSON kind is refused at binding creation, naming the claim. The check is creation-time only: existing bindings keep validating unchanged and nothing is added at token exchange. Byte-exact scalar comparison, with no string/number folding, is unchanged. Rationale: the Nov 2026 "wfx-loot" campaign used stolen GitHub accounts to run attacker-controlled CI jobs that read secrets and OIDC tokens; Hikyo cannot stop a compromised job reading what it was given, so it narrows which runs are given a credential, and refuses pins that could never match a real token. Historical text below is preserved.

> **Partial supersession by the [hosted-service ADR](./hosted-service.md) (locked 2026-11-06; not operative until the matching implementation PR merges):** credential behavior in Sealed orgs: machine slots and re-mint on rotation. Federation needs unattended access, issuers become org-owned and bindings are pinned to their issuer's key source. See its supersession register.

> **Owner-locked declared amendment (2026-10-09, [#807](https://github.com/Hikyo-Org/Hikyo/issues/807), operative when its implementation PR merges; cross-provider review explicitly waived by the owner for this decision):** Developer is a separate principal and bearer artifact class, with recorded human authority and one immutable environment. It does not become a service account and does not use machine-reveal opt-in. Its only tenant operation is latest online delivery with the human current read + reveal; service-account grants, rotations, federation and machine-only delivery rules otherwise retain their existing meaning. The normative lifecycle and acceptance contract is [developer-credentials.md](./developer-credentials.md). Historical statements below are superseded only within this bounded scope.

> **Declared amendment (2026-09-23, [#683](https://github.com/Hikyo-Org/Hikyo/issues/683), owner decision locked; cross-model review waived by the owner on 2026-09-23; operative upon the condition-reporting governance PR merging):** delivery-target status reports are attributed to the **service-account principal**, never to a credential id, so overlap rotation keeps one report row; principal deletion deletes its rows in the same transaction; a principal that no longer holds `report-delivery-status`, or holds no live credential or active federation binding, shows its rows as reporter-revoked, never healthy. This banner is a pointer; the normative contract is [k8s-condition-reporting.md](./k8s-condition-reporting.md). Historical text below is preserved.

> **Declared amendment (2026-08-06, [scim-provisioning.md](./scim-provisioning.md), [#38](https://github.com/Hikyo-Org/Hikyo/issues/38), per the [oss-mechanics.md](./oss-mechanics.md) amendment procedure):** (a) one new machine principal class, the **provisioning connection**, beside (not inside) the service-account taxonomy — org-owned, one per SCIM binding, mintable only under `manage-members(org)` ∧ reauthentication, grant surface structurally `{scim-provision}` at its own org; this ADR's SA rules (project ownership, subtree confinement) neither apply to it nor weaken; (b) the token grammar's closed type list gains the **`scim` type** (`ew_<version>_scim_<body><checksum>`). All other credential mechanics (display-once, SHA-256 verifier, overlap rotation, lifetime ceiling, epoch, restored-verifier death, pre-auth admission) inherit unchanged. (c) This ADR's restatement of the cross-org identity-lookup propagation reads as [human-auth.md](./human-auth.md)'s amended form: binding tenant-scoped surfaces, with the identity-resolution interface (login + SCIM provisioning create) its single named exception. Details in [scim-provisioning.md](./scim-provisioning.md).

> **Declared amendment (2026-08-06, [multi-instance.md](./multi-instance.md), per the [oss-mechanics.md](./oss-mechanics.md) amendment procedure):** (a) one new machine principal class, the **instance connection**, beside (not inside) the service-account taxonomy — instance-owned, mintable only under `instance-config`, grant surface structurally `{instance-directory}`; this ADR's SA rules (project ownership, subtree confinement) neither apply to it nor weaken; (b) the token grammar's closed type list gains the **instance-connection type**. All other token mechanics inherit unchanged. Details in [multi-instance.md](./multi-instance.md).

Context: the threat model ([#8](https://github.com/Hikyo-Org/Hikyo/issues/8)) fixed the *floor* for machine credentials — service-account tokens ≥256-bit random, stored as fast-hash verifiers only, scoped to `(project, environment | explicit env list)`, read-only in v1, individually revocable, every fetch audit-logged with token identity, revocation stopping future fetches with the blast radius stated honestly. The permission ADR ([#15](https://github.com/Hikyo-Org/Hikyo/issues/15)) then fixed *what machine principals may hold* — two normative capability allowlists, `manage-identities` as the administering capability, the mint/widen authorization formula, the pin authority re-check, and the rule that machines never reauthenticate. The human-auth ADR ([#16](https://github.com/Hikyo-Org/Hikyo/issues/16)) fixed what machine credentials must **not** be — never the human session mechanism, always a distinct artifact type with its own revocation surface, carrying the credential epoch. This ADR fixes **what a machine principal is, what credential kinds authenticate it, the token format and its delivery, lifetime and rotation, federation, restore behaviour, and audit attribution**.

Granularity note: this is the wayfinding-level machine-identity ADR. It fixes the principal model, the credential kinds, the wire format, the mint/rotate/revoke lifecycle, the federation trust model and the audit shape. Mechanism-level detail is delegated: the `HikyoSecret` CRD shape, resync semantics, rollout triggering and per-namespace wiring → Kubernetes integration ([#19](https://github.com/Hikyo-Org/Hikyo/issues/19)); the offline-fallback question on a single Compose box, run-wrapper merge semantics and the systemd recipes → Compose integration ([#18](https://github.com/Hikyo-Org/Hikyo/issues/18)); the endpoints and CLI verbs carrying each formula → API & CLI ([#25](https://github.com/Hikyo-Org/Hikyo/issues/25)); the concrete event shapes → audit ([#24](https://github.com/Hikyo-Org/Hikyo/issues/24)); the chokepoint's siting and the JWKS cache's home → architecture ([#22](https://github.com/Hikyo-Org/Hikyo/issues/22)); cross-project and cross-org lookup enforcement → tenant isolation ([#23](https://github.com/Hikyo-Org/Hikyo/issues/23)); the adapter's own outbound credentials → deployment-module seam ([#28](https://github.com/Hikyo-Org/Hikyo/issues/28)); every concrete duration, quota, threshold and rate → operations spec. Each delegated ticket MUST satisfy the constraints stated here; a delegation satisfied in letter but violating an intent stated here reopens this ADR.

> **Amends the permission ADR ([permission-model.md § Authorization formulas](./permission-model.md), [#15](https://github.com/Hikyo-Org/Hikyo/issues/15)):** that ADR's formula reads *"Mint or widen a credential's scope → `manage-identities(project)` ∧ `reveal(E)` for every **added** environment + reauthentication."* Read literally, a **replacement** credential adds no environment and therefore requires `reveal` on nothing. Because a minted token is delivered display-once **to the acting principal** (§ *Delivery*), that reading lets a principal holding `manage-identities` and no `reveal` rotate a production workload credential and walk away with a live production-reading bearer token — obtaining by rotation exactly what #15 forbids them to obtain by minting. This ADR replaces "every added environment" with **every environment reachable in the resulting post-state** (§ *Minting and widening*).
>
> The replacement is deliberately phrased over the *post-state*, not over the *mint*, because this ADR puts a machine principal's whole authority in its grants (§ *The machine principal*) — so a credential has no scope of its own to widen, and an ordinary **grant mutation on the service account instantly widens every credential already in circulation**. Without the post-state phrasing, a principal holding `manage-members` and `read(prod)` but **no** `reveal(prod)` adds `read(prod)` to a service account that already carries the § *Minting and widening* `reveal` opt-in, and a token already in the wild begins returning production plaintext — a disclosure by proxy that never passed through a mint. It is a tightening of #15's own governing principle, not a new rule.

> **Amends the human-auth ADR ([human-auth.md § Identity linking](./human-auth.md), [#16](https://github.com/Hikyo-Org/Hikyo/issues/16)):** that ADR fixes the identity key as *"`(issuer, subject)`, **canonicalized**, under a database uniqueness constraint"*. This ADR matches `iss` and `sub` **byte-for-byte, with no canonicalization step**, and the amendment applies to human identities too — the two paths MUST NOT diverge on what makes two external identities the same. OpenID Connect defines both `iss` and `sub` as case-sensitive, so an unspecified "canonicalization" is not a tidying step: any normalization that folds case, resolves a URL, strips a trailing slash or alters Unicode form can **merge two distinct external identities into one account**, which is an authentication bypass, and the uniqueness constraint would enforce the merge rather than catch it. Byte-exact matching is additionally what the protocol already requires of the `iss` comparison. Nothing else in #16's identity model changes.

## The machine principal

**A service account is a principal in the grant table, and a credential is an authenticator for it.** One service account may hold several live credentials; every credential of a service account confers **identical** authority, because authority is the union of the grants on the principal and nothing else. There is no per-credential scope, no intersection semantics, and no second permission language for machines — as #15 requires.

- **A service account is project-owned.** It is created and administered under `manage-identities(project)`.
- **Its grants are confined to its owning project's subtree.** A grant naming a scope outside that project is refused, regardless of the granter's authority. A workload legitimately spanning two projects holds two service accounts and two credentials.
- **`kind` is declared at creation and is immutable**, one of `workload` or `automation`. The grant API refuses any capability outside that kind's normative allowlist ([#15](https://github.com/Hikyo-Org/Hikyo/issues/15) § *Machine principals*). A project that guessed wrong creates a second service account; there is no in-place widening of a credential class that N workloads already hold.
- **Machine principals are visibly distinct from human principals** everywhere they appear — grant lists, membership UI, audit attribution (#16's propagation).

*Rejected: per-credential scope narrowing* (one service account, many narrowly-scoped tokens). It is precisely the second permission language #15 forbids: effective authority becomes `grants ∩ credential scope`, and #15's atomic-revocation guarantee acquires a second object to reason about. Narrower access is expressed by creating another service account, which keeps blast radius readable in one list.

*Rejected: the credential **is** the principal* (no service-account container). Rotation becomes a re-grant, so #15's mint formula fires on every routine rotation as a fresh authorization act, and audit attribution loses its stable subject across rotations.

*Rejected: org-owned service accounts, or grants free to land anywhere the granter may grant.* A project-scoped object holding grants in other projects lands on [#23](https://github.com/Hikyo-Org/Hikyo/issues/23) — "a grant lookup crossing an org boundary is an isolation failure, not an authorization result" — and makes *what can this project's credentials reach* unanswerable from inside the project that administers them.

## Credential kinds

A service account authenticates through one or more **credential kinds**. v1 implements two.

| Kind | Shape | At rest |
|---|---|---|
| `hikyo-token` | Hikyo-issued opaque bearer token | on the workload's host |
| `oidc-federation` | externally issued OIDC ID token, validated against a configured issuer | nothing |

**Grants attach to the service account, never to a credential kind.** Adding a future kind — machine attestation, a platform-native scheme — is a new row type: no change to the grant model, no re-granting, no principal churn. The API and schema MUST NOT assume the bearer token is the only kind.

## The bearer token — `hikyo-token`

### Format

```
ew_<version>_<type>_<body><checksum>
```

- `version` — format version, so a format change is not a flag day.
- `type` — `wl` workload, `au` automation, `cli` CLI session ([#16](https://github.com/Hikyo-Org/Hikyo/issues/16)), `bs` bootstrap, `inv` invitation, `rst` reset. One family, one scanner rule.
- `body` — ≥256 bits of CSPRNG output, base62.
- `checksum` — CRC over the body, so a CLI or a scanner rejects a truncated or mistyped token with **zero server calls** and secret-scanning false positives collapse.

**Normative: the server trusts nothing inside the token.** The prefix is a hint for humans and for secret scanners. Kind, scope, project, expiry and epoch are read from the database row the verifier resolves to. A token whose prefix says `au` presented against a row of kind `workload` is a workload token.

**Storage is an unsalted SHA-256 verifier under a unique index.** This is the threat model's rule for high-entropy artifacts, not a shortcut: fast hashing is safe *because* ≥256 bits makes brute force infeasible, and it is what makes authentication a single indexed read. Constant-time comparison is used on the resolved row.

*Rejected: JWTs, signed or otherwise.* #15 forbids any cross-request authorization cache and requires revocation effective at next fetch; #16 rejected the same shape for human sessions on the same grounds. A JWT cannot be revoked, and the standard remedy — a denylist — is a credential table with extra steps and a window in which a revoked workload still reads production.

*Rejected: a bare random string with no prefix or checksum.* Unscannable by Forgejo, GitHub or gitleaks, and indistinguishable from any other base64 blob in a leaked file. The scannability of a credential is a security property.

*Rejected: `<credential-id>.<secret>` with a per-row salted hash.* A salt buys nothing against 256 bits of entropy and costs the single-index lookup.

**Accepted cost:** the prefix tells whoever finds a leaked token what they found. It helps an attacker triage marginally, and helps automated scanners and incident responders considerably more.

### Delivery

**A credential value is displayed exactly once, at mint, and is never retrievable afterwards.** List and get return metadata only — prefix, kind, scope, expiry, creation, last-used — never the value; rotation never returns the prior value. This is the write-only rule #15 already fixed for adapter outbound credentials, for the same reason.

**Delivery is never ordinary stdout by default.** #16 settled this argument for the bootstrap token and the physics are identical here: under Docker, Kubernetes, systemd, a NAS application manager or any log shipper, stdout is retained and readable by principals holding neither host access nor the root key. The CLI therefore:

- prints the token **only when stdout is an interactive TTY**;
- otherwise writes it to a path given by `--output-file`, created `O_EXCL` with mode `0600` explicitly (never umask-dependent);
- accepts `--print-token` as an **explicit, deliberate** opt-in for pipelines that consciously want stdout;
- **refuses** a non-TTY stdout write without that flag, rather than downgrading silently.

*Rejected: a blanket non-TTY refusal.* It breaks `hikyo sa create --json | jq` and the Kubernetes bootstrap-Secret workflow, both legitimate. The escape is a flag the operator types, not a default.

*Rejected: retrievable from the API until first use.* A stolen database would then *be* a stolen token, breaking the headline guarantee that a dump yields no directly replayable credentials.

### Consumption

**The token reaches a workload through exactly two channels: `--token-file <path>` and the `HIKYO_TOKEN` environment variable.**

**There is no `--token` flag.** A secret in `argv` is visible in `ps`, in `/proc/<pid>/cmdline`, in process listings, and in shell history. The run-wrapper's one clean property — that shell history stays free of secret material — holds only if the flag does not exist to be misused.

When both channels are populated, `--token-file` wins and the collision **warns loudly**; a silent precedence rule on a credential is the kind of quiet ambiguity the fail-loud principle exists to prevent.

**Placement on the host is an operator act supported by documentation, not by Hikyo machinery.** The recipes are `systemd` `LoadCredentialEncrypted=` (TPM-sealed at rest, plaintext only in non-swappable ramfs under `$CREDENTIALS_DIRECTORY`, access-checked per open) and, on Kubernetes, a bootstrap Secret.

*Rejected: a single-use enrolment token exchanged at first boot for the real credential.* The credential it hands back sits at rest, long-lived, exactly like the one it replaced — it shortens the clipboard's exposure and nothing else. The honest version of that idea is a credential with **nothing at rest**, which is federation, below.

*Rejected: machine-bound credentials (token plus host attestation) on Compose hosts.* There is no attestation source there to bind to.

### Lifetime

**Every credential carries a lifetime: a finite duration, or the distinct value `indefinite`.** `indefinite` is a value, not a large number — it is unreachable by raising any ceiling. **The rules in this section govern both credential kinds** — a federation binding is a standing permission to present tokens and expires on the same terms (§ *Federated bindings expire*).

- **The instance sets a maximum finite lifetime**, under `instance-config`, clamping every project. The per-credential *default* is finite, so the easy path is bounded and a long-lived credential is a typed choice someone made.
- **`allow_indefinite` is a separate instance opt-in, default off.** Raising the ceiling can never manufacture it.
- **Tightening either control enumerates every affected credential to the actor before the change commits**, then clamps — mirroring #16's effective-window transition. A settings change never silently kills a live credential.
- Both controls are audited.

**Expiry warning is in-product first.** Credential-list badges, a warning field on API and CLI responses, a Kubernetes CR status condition and event, and an audit event at each threshold. **Where SMTP is configured it carries the same signal as an additional transport** to the credential's creating principal, to current `manage-identities` holders on the project, and to an optional per-credential contact address. Email is never the only signal: #16 fixed that most self-hosted instances have no mail server, and a warning that exists only in an unconfigured channel is not a warning.

**Recorded operator decision, stated rather than hidden:** an `indefinite` credential has an unbounded validity window, and the threat model's blast radius for a leaked credential is *everything fetchable during that window*. The dominant leak case is the one nobody notices, which is exactly the case expiry bounds. `indefinite` exists because an operator may knowingly accept that for a stable workload; the default-off opt-in and the audit trail are what keep it a decision rather than an accident.

*Rejected: no expiry at all (long-lived static tokens as the only shape).* Revocation is already immediate and re-checked per fetch, so expiry buys exactly one thing — a bound on the unnoticed leak — and without it that bound is infinite for every credential in the instance.

*Rejected: self-renewal* (a live token exchanging itself for a successor). It is a mint performed by a principal holding neither `manage-identities` nor `reveal`, so the token manufactures its own successor and #15's formula is bypassed by design. It also inverts the threat: an attacker actively using a stolen token renews it forever, while the honest unused one dies.

## Minting, widening, rotation, revocation

### Minting and widening

**Every operation that creates, replaces, or expands a working path from a machine credential to plaintext carries `manage-identities(project)` ∧ `reveal` ∧ reauthentication** (see the amendment note above). Three distinct operations fall under it, and naming only the first is the mistake this section exists to prevent. They differ in **which** environments the `reveal` conjunct ranges over, and that difference is deliberate:

| Operation | disclosure capability required over (per class, below) |
|---|---|
| **Minting** a credential — first issue or replacement | **every environment reachable in the resulting post-state** |
| **Creating or replacing an `oidc-federation` binding** | **every environment reachable in the resulting post-state** |
| **A grant mutation that expands a machine principal's effective authority** | **only the newly reachable set** (below) |

**The first two range over the whole post-state** because the actor **receives or redirects the credential itself** (§ *Delivery* makes the token display-once *to them*), so they walk away holding everything that credential can reach — the amendment note's rotation attack.

**The third is the one an implementer will miss.** A grant landing on a machine principal is not an ordinary grant: authority lives entirely in the grants, so it re-scopes **every credential already in circulation** — instantly, with nobody re-presenting anything, including credentials held by people no longer in the room. It therefore requires **both** #15's ordinary granting authorization **and** this formula, **in one transaction**; where the two disagree, the stricter refuses.

**The newly reachable set is computed per authority class, independently, never as one boolean:**

- **Newly reachable current plaintext** — environments where the post-state satisfies `read(E)` ∧ `reveal(E)` and the pre-state did not. Requires `reveal(E)` from the actor.
- **Newly reachable historical plaintext** — environments where the post-state satisfies `read(E)` ∧ `reveal-history(E)` and the pre-state did not. Requires `reveal-history(E)` from the actor.

Each non-empty set imposes its own requirement, and the same per-class split governs the whole-post-state rows of the table above. **Collapsing the two into a single "can reach plaintext" test is a bypass**, and a subtle one: a service account already holding `read(E)` ∧ `reveal(E)` would show an *empty* delta when granted `reveal-history(E)`, so an actor with no historical access at all could hand a machine principal the power to read superseded secrets — credentials that may still be live in an external service. #15 fixed the rule this violates: *"`reveal-history` implies nothing about `reveal`, and vice versa."*

The delta is a delta and not the post-state, and that distinction is what keeps the rule from being self-defeating: a delegated project administrator who deliberately holds no production `reveal` must still be able to add a **development-only** grant to a service account that already reaches production. Requiring production `reveal` for that mutation would refuse a change that discloses nothing new and would pressure administrators into acquiring exactly the production access least privilege withheld from them. The delta still catches the attack it was introduced for — adding `read(prod)` to a service account already carrying the project-wide `reveal` opt-in makes production plaintext newly reachable, so it demands `reveal(prod)` from the actor.

**Narrowing is never a widening**, so its delta is empty: removing a grant, revoking a credential, deleting a binding and reducing scope stay under the plain capability — #15's symmetric limit, so incident response is never gated on disclosure rights.

Where the service account's grants include `reveal` under #13's explicit per-project opt-in, the UI states at opt-in time that a machine principal holding `reveal` is a standing decryption capability — and that a CI runner holding it is that capability in the most-attacked box in the system.

### Rotation

**Rotation is overlap-based**: mint a second credential, distribute it, revoke the first. Multiple live credentials per service account are permitted precisely so rotation has no downtime; their number is capped, with the value in the operations spec.

**A lost credential is not recoverable, ever.** The service account and its grants survive; a replacement is minted and the lost one revoked. Nothing in the system can return a credential value after mint.

### Revocation

- **Revocation bites at the next fetch, never at expiry** (#15's explicit propagation).
- **Revoking one credential is not deprovisioning.** Grants are untouched; sibling credentials keep working.
- **Deleting a service account revokes every credential and every grant in one transaction** (#15's atomic revocation).
- **Revoking, deleting, narrowing and listing stay under the plain capability** — #15's symmetric limit. Requiring `reveal` to revoke a leaked token would be a self-inflicted incident-response delay.

## Federation — `oidc-federation`

**v1 validates externally issued OIDC ID tokens as a machine credential kind**, removing the at-rest credential entirely wherever the platform issues one. One mechanism covers Kubernetes projected ServiceAccount tokens, Forgejo Actions and GitHub Actions; the platform-specific wiring belongs to [#19](https://github.com/Hikyo-Org/Hikyo/issues/19) and the docs.

**Issuer configuration is instance-scoped**, under `instance-config`. #16 fixed this exact argument for human providers: an org-scoped issuer would let an org admin add a provider and mint identities authenticating into the instance.

**Verification uses `go-oidc` and the issuer's JWKS. No hand-rolled JWT verification, no hand-rolled signature checking** — #16's no-hand-rolled-primitive invariant applies unchanged.

### Binding

**The binding is explicit: an `(issuer, subject)` pair, matched byte-for-byte, names exactly one service account in a project.** (Per project since the 2026-12-23 amendment; per instance before.) No wildcards, no namespace patterns, no path prefixes, no case folding, no normalization, no JIT provisioning. `iss` and `sub` are case-sensitive by specification, so any canonicalization step is an opportunity to merge two distinct external identities into one binding. An unbound identity **is not a login** — it does not create a principal and does not authenticate.

This is #16's rule for human identities as amended above, and it is load-bearing on Kubernetes: a pattern rule such as *any ServiceAccount in namespace `prod`* hands an Hikyo principal to anyone holding `create serviceaccount` in that namespace — a far wider group than cluster-admin.

**A binding also names the required claims it demands, and validation requires every one of them.** The subject alone is not a sufficient statement of *which* workload this is, and on CI issuers it is actively misleading:

- Forgejo's Actions subject is `repo:<repository>:ref:<ref>` for every event **except** an exact `pull_request` trigger, which alone carries `repo:<repository>:pull_request`. **`pull_request_target` therefore carries the ordinary ref-form subject** — the default branch's subject, the one a production binding names. Forgejo documents that a `pull_request_target` workflow with `enable-openid-connect` that touches untrusted pull-request content **may leak `ACTIONS_ID_TOKEN_REQUEST_URL` and `ACTIONS_ID_TOKEN_REQUEST_TOKEN`, letting that content request ID tokens**. A crafted pull request against such a workflow thus yields a token bearing the bound production subject.
- **Therefore: every CI binding MUST pin `event_name`, and MUST refuse `pull_request` and `pull_request_target` unless one of those is separately, explicitly and deliberately bound.** Binding `workflow_ref` in addition is recommended, so one compromised workflow in a repository does not speak for every workflow in it.
- **Where an issuer exposes immutable numeric identifiers for the repository and its owner, the binding pins those rather than the names.** A rename or transfer otherwise silently re-points a production binding at whatever now occupies the old path.

*Superseded claim, recorded because it was wrong:* an earlier draft asserted that binding the full Forgejo subject "excludes PR-triggered runs by construction". It does not — it excludes only the exact `pull_request` event, and `pull_request_target` is precisely the dangerous one. The protection comes from the pinned `event_name`, not from the subject's shape.

**Audience binding is mandatory, and the issuer's default audience MUST be refused.** Every binding names the audience it accepts, and validation requires it. This is not ceremony: a Kubernetes token minted for the default API-server audience would otherwise authenticate to Hikyo, and Forgejo's Actions audience **defaults to `<instance>/<repository owner>`** — shared across every repository that owner has, so accepting the default makes any workflow in any of their repositories satisfy the binding.

**ID token validation is complete, not partial:** exact `iss` match against the configured issuer, signature under an algorithm from that issuer's allowlist (never `none`, never algorithm confusion via an unvalidated `alg`), configured `aud`, `exp`/`iat`/`nbf` within a bounded skew, every pinned claim, and the bound `sub`. **Additionally, the accepted token age and the accepted `exp - iat` span are both capped by Hikyo**, independent of what the issuer chose — a configured issuer that mints long-lived tokens must not thereby mint long-lived Hikyo access. Failure at any step is a refusal, never a downgrade.

**Bindings are immutable.** Changing the issuer, subject, audience or required claims of an existing binding is not an edit; it is a **replacement mint** carrying § *Minting and widening*'s full formula. Editing in place would let a principal without `reveal` re-point a production binding at an identity they control while the recorded authorization stays behind — the same authority-laundering shape #15 closed for adapters.

### Federated bindings expire

**A binding carries a finite Hikyo lifetime, governed by the same instance ceiling and the same default-off `allow_indefinite` opt-in as a bearer credential** (§ *Lifetime*). Renewal is a mint. Expiry warnings follow the same in-product-first path.

This is not symmetry for its own sake. The presented token's own short expiry bounds nothing an attacker cares about: **an attacker who has compromised a bound CI workflow or Kubernetes identity controls token issuance and simply requests another**, indefinitely, because the binding never lapsed. Without a binding lifetime, federation would be the one credential kind with a permanently unbounded compromise window — including in instances that deliberately set `allow_indefinite` to off.

*Corrected from an earlier draft, which stated that "a federated credential has no lifetime of its own to manage" and applied the lifetime rules to `hikyo-token` only.* That was false in the direction that matters: it read the presented token's expiry as the bound, when the thing needing a bound is the standing permission to present one.

### JWKS

**Keys are fetched and cached, with a bounded staleness window.** While the issuer is unreachable, validation continues from cache up to that bound and then **fails closed, loudly**. Refresh is scheduled, and additionally triggered by an unknown `kid`.

*Rejected: failing closed the moment a scheduled refresh fails.* The failure this must survive is an API-server blip or a network partition between Hikyo and the cluster, and that would stop every workload fetch cluster-wide — a self-inflicted outage on a control plane whose delivery story is explicitly *stale-but-valid beats not-starting*. Kubernetes service-account signing keys rotate rarely, so a bounded window costs very little exposure.

**A per-issuer static JWKS is a configured alternative**, for air-gapped instances and for deployments where the issuer's discovery endpoint is unreachable from Hikyo. It is configuration, not machinery, and air-gapped operation is a settled product principle. It is not the default: a static-only instance breaks silently on the day someone rotates the issuer's keys.

**Discovery may use per-issuer CA certificates** (#721), administered under the same instance-scoped issuer authority. A configured bundle replaces system roots only for that issuer's discovery and JWKS HTTPS requests, including redirects. Certificates never bypass hostname verification, the HTTPS requirement, or the operator-owned origin/CIDR egress policy. Static mode rejects a nonempty bundle. Changing or removing a bundle invalidates that issuer's cached trust and the in-flight issuer-policy snapshot; configuration audit records its SHA-256 digest, never PEM contents.

**Any update to an issuer ends trust in its cached keys**, including a switch between discovery and static keys or a change to refused audiences only, and including an update that restores earlier settings. In discovery mode the issuer then needs a successful fetch before its tokens validate, so its workloads are refused while it is unreachable. A validation in flight during the update is refused. The staleness window above covers an unreachable issuer whose configuration has not changed since its keys were fetched.

**Unknown-`kid` refresh is rate-limited, and that is load-bearing rather than hygiene.** It sits on a pre-authentication path, so a stream of fabricated `kid` values is an outbound-fetch amplifier aimed at the issuer. It falls under #16's instance-wide admission budget and the threat model's no-unbounded-work rule.

## Authentication, authorization and the fetch path

- **Machine credentials never touch the human session mechanism** (#16's propagation). They are their own artifact type with their own storage, lifetime, listing and revocation surface. A machine principal has no CLI session, no cookie and no assurance record.
- **Machines do not reauthenticate**, as #15 fixed: the token *is* the credential and there is no second factor to re-present. Machine disclosure is controlled instead by the per-project `reveal` opt-in, narrow scope, individual revocability and per-fetch audit.
- **Every fetch re-authorizes** against current policy at the single chokepoint, in-transaction, uncached (#15 § *Evaluation*). A revoked grant stops delivery on the next fetch.
- **Fetches are conditional, and the cursor covers authorization, not merely content.** A caller presenting a current cursor is told it is current and receives **no plaintext**; only a fetch that actually delivers values is a disclosure. **Authorization is evaluated on the conditional path exactly as on the delivering path**, so a caller who has lost `read` learns nothing, per #15's unauthorized-is-indistinguishable-from-nonexistent rule.

  **The conditional cursor is bound to `(change token, the caller's authorized delivery projection, the principal's authorization revision, pin generation)` — never to the environment's change token alone.** The change token is computed over a **delivery manifest** (#12's amendment to #11), and a machine principal's manifest depends on what it may see: a `read`-only workload is delivered `config` and secret *presence*, while the same workload after the `reveal` opt-in is delivered secret plaintext. Those are different manifests from identical content. A cursor tracking content alone therefore fails in both directions:

  - **Newly authorized values are never delivered.** A workload granted `reveal` polls, the underlying content has not changed, the content token matches, and it is told "current" — so it runs indefinitely without the secrets it is now entitled to, and the failure is silent.
  - **The stale/current answer becomes a comparison oracle.** For a caller lacking current `reveal`, a cursor derived from secret-bearing content leaks whether hidden values changed — exactly the oracle #11 closed by making secret diffs write-presence only.

  **Any authorization movement invalidates the cursor**: a grant added, removed or narrowed on the principal, a change to the project's machine-`reveal` opt-in, and pin creation, reassignment or release. An invalidated cursor produces a full authorized delivery and its per-key disclosure events, not a "current" answer.
- **Pinned delivery re-checks the pin's recorded authority principal** for current `reveal-history(E)` on **every** fetch, and fails closed when it is gone (#15 § *Pins*, propagated here explicitly).
- **Pre-authentication admission limits apply to credential presentation and to federated validation**, under the same instance-wide budget as #16's human paths, with responses uniform between an unknown credential and a revoked one — the same unauthorized-is-indistinguishable-from-nonexistent rule, one layer earlier.

## Restore

**Machine credentials carry the credential epoch** (#16), so a restore makes every one of them inert — the mechanism behind the threat model's requirement that *every* pre-restore authentication artifact be invalidated.

**A restored bearer verifier is never re-activated. Ever.** The threat model is explicit and this ADR does not amend it: *"previously captured bearer values must not survive restore"* ([threat-model.md § Guarantees](./threat-model.md)). Re-activating a restored row leaves the verifier as `SHA-256(T)` for the same `T` an attacker may already hold, so the credential value survives the restore in every sense that matters — the epoch moved, the secret did not.

**Recovery therefore restores identities and authority, never credential values.** In the reconciliation commit, while the instance is in recovery mode and alongside #15's inert grant set, the operator re-activates **service accounts** — their identity, their `kind`, their grants — per principal, explicitly, with **no bulk-accept**. Every bearer credential of every restored service account is **permanently dead**; a working fleet is re-established by minting fresh credentials under § *Minting and widening* and redistributing them.

**Federated bindings may be re-activated per binding**, because a binding holds no bearer value — there is nothing an attacker can have captured and nothing to redistribute. Re-activation is a re-validation, not a trust: #16's rule for human OIDC links applies for the same reason, since a restore can resurrect a binding removed precisely *because* that workload was compromised.

**A token presented against a re-activated binding must have been issued after re-activation, by a margin that swallows clock skew.** Each re-activation records `reactivated_at`, and the binding refuses any token whose `iat` is not **strictly greater than `reactivated_at` plus the maximum accepted positive clock skew**, at the coarsest timestamp granularity either side uses. **This predicate is permanent for the life of the binding, not a waiting period.** A time-boxed quarantine that simply expires is *not* equivalent and MUST NOT be substituted: once it lifts, a pre-restore token whose `iat` was skewed into the future is admitted by ordinary validation, which is the exact artifact the predicate exists to exclude.

**The margin is the whole point, not padding.** Validation accepts `iat` within a bounded skew in both directions, so an issuer whose clock leads Hikyo by the accepted skew `S` mints tokens with an `iat` in Hikyo's *future*. An attacker capturing such a token immediately before the restore then holds an artifact that satisfies a naive `iat > epoch_bump` test while being, in fact, a pre-restore credential — precisely the artifact the threat model requires to be invalidated. A rule phrased against the epoch bump alone is defeated by the clock, silently.

**The no-bulk-accept rule survives at the service-account level**, for the reason it was introduced: the restored database is *old*, and a service account deprovisioned **after** the backup was taken appears in it as live. Nothing in the data distinguishes it from a legitimate one — the operator's memory is the only source of that fact, which is exactly why #16 refused to trust restored human verifiers at all. An "accept all" control turns an informed per-principal assertion back into a checkbox.

**Accepted cost, stated plainly:** restoring from backup stops every workload on every host until fresh credentials are minted and redistributed, and the operational pressure that creates is real. It is nonetheless what the locked headline guarantee requires, and the two mitigations are honest ones: federation needs no redistribution at all, which is a further argument for it wherever a platform issues identities; and restore is already a declared security event requiring operator reconciliation, not a routine operation.

*Rejected: re-activating bearer verifiers under a per-credential operator assertion* — the position an earlier draft of this ADR took. It contradicts the locked threat model outright, and the reasoning that made it attractive does not hold: a per-credential confirmation reduces the *probability* of resurrecting a revoked credential but cannot uphold a guarantee, because a single mistaken acceptance hands an attacker a live production token whose value they already hold. "No bulk-accept" does not repair one wrong accept.

*Rejected: machine credentials surviving restore untouched.* The resurrect-a-revoked-token hazard #8 names outright.

## Audit attribution

**#15's per-key disclosure rule applies to machine fetches unchanged: every disclosed key emits its own immutable event, with its own identity and its own occurrence timestamp.** No collapsing, no counters, no mutable last-seen field — a mutable aggregate would also contradict the threat model's application-level append-only stance. Storage MAY batch a fetch's per-key events inside one durable **fetch envelope** carrying the shared context — credential, service-account principal, principal class, project, environment, resolved revision number, change-token version, transport and outcome — but the envelope is a container, never a substitute for the individual events.

**Credential-level attribution is the point of the envelope.** The forensic question after a leak is *which token*, and one service account holds several.

**Every fetch is recorded, and no successful fetch is ever aggregated.** The threat model requires *every* fetch to be audit-logged with token identity, requires the record durable **before** the operation completes, and forbids application-level updates to audit rows. A counted aggregate violates all three: it mutates a row, and a not-yet-flushed counter is a completed fetch with no durable record. #16's aggregation licence is narrower than an earlier draft of this ADR claimed — it covers **failure floods**, not successful operations.

- A conditional fetch that delivers no plaintext emits **one immutable access record**, with its own timestamp. It is not a disclosure and emits no per-key events.
- A fetch that delivers plaintext emits its per-key disclosure events, as above.
- **Aggregation applies only to authentication-failure floods**, per #16, and never to any successful fetch, access record or disclosure event.

**Honest bound on what conditional fetch buys, since an earlier draft overstated it.** Conditional fetch makes *disclosure* volume track the rate values change rather than the rate well-behaved clients poll — a large and real reduction, and the reason #19 must make the operator's resync conditional. It does **not** bound audit volume in general, and it is not a defence: a compromised or merely misconfigured caller can present an absent or stale cursor on every poll and force a full disclosure each time. **The actual bounds are the locked ones** — per-principal fetch rate limits (#8's availability baseline) and the audit log's policy-based retention (#11) — and repeated cursor-less fetching by one credential is itself a signal worth surfacing.

*Rejected: one aggregated event per fetch carrying an inline key-id list* — this ADR's earlier position, which claimed conformance with #15 while reversing its explicit cardinality (*"Every disclosed key emits its own audit event"*, and again in that ADR's propagation to this ticket, *"disclosure (one per key)"*). Inline enumeration preserves the key *set* but destroys per-key event identity, individual disclosure times and ordering, and collapsing repeats destroys them across occurrences too. The volume argument that motivated it is largely answered by conditional fetch, and for the remainder the locked remedies are rate limiting (#8) and the audit log's policy-based retention (#11), not a weaker event model. An ADR may amend an upstream decision explicitly; it may not claim to conform while contradicting one.

## Reconciliation with upstream ADRs

- **Threat model ([#8](https://github.com/Hikyo-Org/Hikyo/issues/8))** — ≥256-bit tokens stored as fast-hash verifiers, satisfied literally; the `(project, environment | env list)` scoping is expressed as grants on the principal; read-only-in-v1 is the `workload` allowlist; individual revocability, per-fetch audit with token identity, and revocation-stops-future-fetches are all satisfied. The stated blast radius is what § *Lifetime* bounds, for both credential kinds. **The requirement that "previously captured bearer values must not survive restore" is satisfied literally** — restored bearer verifiers are never re-activated (§ *Restore*), so a restore re-establishes identities and authority but never a credential value. Pre-authentication admission limits extend to credential presentation and JWKS refresh.
- **Permission model ([#15](https://github.com/Hikyo-Org/Hikyo/issues/15))** — the two credential classes are implemented as an immutable `kind` with the normative allowlists enforced by the grant API; the mint formula is implemented and **tightened** by the amendment above to cover grant mutations on machine principals, which widen every credential already in circulation — over the whole post-state where the actor receives the credential, over the newly reachable set for a grant mutation, so least-privilege granting is not itself made to require production `reveal`; **the per-key disclosure rule is honoured at its locked cardinality**, with volume addressed by conditional fetch, rate limiting and retention rather than by a weaker event model; revocation is effective at next fetch; the pin authority re-check is carried on every pinned delivery; machines do not reauthenticate; no machine principal holds `manage-*`, `project-settings` or any instance capability.
- **Human auth ([#16](https://github.com/Hikyo-Org/Hikyo/issues/16))** — machine credentials do not reuse the human session mechanism and are a distinct artifact type with their own revocation surface; the human/machine principal distinction is visible in audit attribution; the credential epoch is carried so restore invalidates machine credentials by the same mechanism, and — as with restored human verifiers — a restored bearer verifier is **never trusted as-is**, which here means never re-activated at all. The never-ordinary-stdout rule is inherited for token delivery; the no-hand-rolled-primitive invariant governs federation; the byte-exact `(issuer, subject)` binding, the refusal to treat an unknown identity as a login, the no-JIT rule, and the re-validation rather than trust of restored bindings are the same decisions applied to machines.
- **Source of truth ([#13](https://github.com/Hikyo-Org/Hikyo/issues/13))** — machine `reveal` remains an explicit per-project opt-in never implied by `apply`, `publish` or `definitions-edit`; the automation credential is the `apply` path and its default posture remains a human applier.
- **Positioning ([#3](https://github.com/Hikyo-Org/Hikyo/issues/3))** — federation is chosen over an at-rest credential where the platform supplies an identity, without adding a second always-on process; the single-binary posture is intact.

## Propagations (binding on downstream tickets)

- **Compose ([#18](https://github.com/Hikyo-Org/Hikyo/issues/18))** — MUST consume credentials only via `--token-file` and `HIKYO_TOKEN`; MUST NOT introduce a `--token` flag. The offline-fallback decision (fail-closed versus an encrypted local snapshot) is that ticket's, and MUST NOT reintroduce a retrievable credential.
- **Kubernetes ([#19](https://github.com/Hikyo-Org/Hikyo/issues/19))** — MUST support both credential kinds; MUST surface impending `hikyo-token` expiry as a CR status condition and event; MUST bind federated identities per byte-exact `(issuer, subject)` with an explicitly configured audience; **MUST make the reconcile loop's periodic resync a conditional fetch presenting the authorization-bound cursor**, so a resync interval measured in seconds does not become a disclosure rate, and MUST NOT treat a cursor-less fetch as a normal resync; MUST document K3s `--secrets-encryption` alongside any sync-to-Secret path.
- **Architecture ([#22](https://github.com/Hikyo-Org/Hikyo/issues/22))** — MUST resolve machine credentials at the same chokepoint as `authorize()`, in-transaction and uncached; MUST site the JWKS cache with its staleness bound and rate-limited refresh; MUST provide the recovery-mode state in which restored credentials are inert.
- **Tenant isolation ([#23](https://github.com/Hikyo-Org/Hikyo/issues/23))** — MUST enforce the project-subtree confinement of service-account grants; MUST ensure `(issuer, subject)` lookup cannot resolve across an org boundary (since the 2026-12-23 amendment: across a project boundary); MUST keep unknown and revoked credentials indistinguishable in responses and timing.
- **Audit ([#24](https://github.com/Hikyo-Org/Hikyo/issues/24))** — MUST emit **one immutable disclosure event per key** on any fetch that delivers plaintext, optionally batched inside a fetch envelope carrying the shared context, and MUST NOT collapse or count them; MUST emit **one immutable access record per conditional fetch that delivered nothing**, never aggregated — aggregation is permitted only for authentication-failure floods (#16); MUST emit events for service-account create/delete, credential mint/rotate/revoke/expire, **grant mutations on machine principals recorded as widenings**, lifetime-policy changes, federation issuer configuration, binding create/replace/delete (never modify), JWKS refresh failure and staleness-bound breach, restore-time service-account re-activation and binding re-validation, and authentication failures by cause.
- **API & CLI ([#25](https://github.com/Hikyo-Org/Hikyo/issues/25))** — MUST document the complete authorization formula for every service-account and credential verb; MUST NOT expose any route returning a credential value after mint; MUST implement the TTY / `--output-file` / `--print-token` delivery rules and the `--token-file` precedence warning.
- **Deployment-module seam ([#28](https://github.com/Hikyo-Org/Hikyo/issues/28))** — adapter outbound credentials remain write-only and separate from machine identities; an adapter MUST NOT run under a service-account principal in place of #15's recorded authority principal.
- **MVP boundary ([#26](https://github.com/Hikyo-Org/Hikyo/issues/26))** — a local agent daemon, `--watch` auto-restart, short-lived exchanged tokens, enrolment tokens, machine attestation on Compose hosts, pattern-based federated binding, and an ESO provider's auth surface are recorded here as deliberate exclusions needing explicit in/out confirmation.
- **Operations spec (fog)** — default credential **and binding** lifetime; the instance maximum-lifetime ceiling; the concurrent-credential cap per service account; expiry-notification thresholds and SMTP delivery policy; the **maximum accepted federated-token age and `exp - iat` span**; the **maximum accepted positive clock skew**, which sets the post-restore binding quarantine; JWKS refresh interval, staleness bound and unknown-`kid` rate limit; **per-principal fetch rate limits** and audit retention policy for machine fetch events (#8, #11) — together the volume levers, since aggregation is not one; and the admission budget shared with #16's pre-authentication paths.

## Amendment: allowed networks

**Status: accepted by the owner on 2026-12-22. Operative when the implementing pull request merges.** Independent Standards and Spec reviews ran on the proposal, and their findings are worked in. Cross-model review was waived by the owner, did not run and is not CLEAN.

### What the owner decided

1. **The list:** yes, option C below. The proposal noted that nobody had asked for the feature yet.
2. **When:** before hosted GA. The proposal recommended after.
3. **An honest statement at GA:** yes. It is H51 in section 8.3 of [hosted-ga.md](../spec/hosted-ga.md).
4. **Cross-model review:** waived.

### The problem

A stolen `wl` or `au` token works from any network until it expires or someone revokes it. A self-hosted instance on a private network limits that by where it sits. The hosted service is on the public internet and does not. Hikyo already works out the caller's address and records it in the audit trail, but for machine credentials nothing decides on it.

### Options

| | Option | For | Against |
|---|---|---|---|
| **A** | Do nothing | No new surface. Expiry, revocation and federation already exist | A stolen token keeps working from anywhere, and nobody is told |
| **B** | List per credential | Narrowest | Must be entered again at each rotation. Gives credentials of one account different limits, close to the per-credential scope rejected in § *The machine principal* |
| **C** | **List per service account (chosen)** | Survives rotation. Covers tokens and federation bindings alike. One place to look | An account used from two kinds of places needs splitting in two |
| **D** | List per org | Set once | Must hold every CI, cluster and server address, so it ends up wide. One mistake stops every workload |
| **E** | Proof of possession: the client signs each request with a key | Works from any address. A leaked token or recorded request alone is useless | A key file is usually stolen with the token. Every client changes, the server must remember used proofs, and plain `curl` stops working |
| **F** | Signal only: report the first use from a new address | Blocks nothing, so breaks nothing | Noisy for CI and autoscaling. Overlaps the alert work in [#1038](https://github.com/Hikyo-Org/Hikyo/issues/1038) |

E would help where only the token leaks, for example through a CI log. It is rejected on cost. Hosted orgs will encrypt the token in transit (SY1), and federation removes the stored token where a platform issues identities. The existing `DPoP` code serves instance pairing only.

**What others offer**, from their own pages on 2026-12-22: Doppler has a list [per config](https://docs.doppler.com/docs/trusted-ips), of [20 or 100 entries](https://docs.doppler.com/docs/platform-limits) by plan. Infisical has one [per machine identity](https://infisical.com/docs/documentation/platform/identities/universal-auth), for the login secret and for the access token. Phase has one [per account or for the whole organisation](https://phase.dev/changelog/april-25-update/). All three charge for it ([Phase's plans](https://phase.dev/pricing/)). HashiCorp Vault has lists [per role and per secret id](https://developer.hashicorp.com/vault/api-docs/auth/approle). Hikyo could not keep this for a paid edition: the [fully-open pledge](../../GOVERNANCE.md#fully-open-pledge) puts it in every instance.

### The design

1. **The list.** A service account has zero to 20 networks in CIDR form, IPv4 or IPv6. Empty means any network, which is the default and today's behavior. An entry with host bits set, or an IPv4 range written as IPv6, is refused with the reason.
2. **The check.** It runs where the credential is authenticated, in the same transaction, on every request, for tokens and federation bindings, over the REST API and MCP. The list sits on the service account row, so the fixed number of reads does not change. An IPv4 address written as IPv6 is compared as IPv4.
3. **No usable address means refused**, if the list is not empty. That includes an address that is itself a configured trusted proxy, because Hikyo then does not know the real caller.
4. **It is not a permission.** It decides whether a credential authenticates. Every credential of an account still has the same authority.
5. **What it does not cover.** Browser and CLI sessions, developer credentials, SCIM credentials and instance connections. An admin therefore cannot lock themselves out, only a workload.

**Who may change it**

| Change | Requires |
|---|---|
| Narrow | `manage-identities(project)`, the same as revoking |
| Widen | The full mint formula: `manage-identities(project)`, disclosure over every environment the account reaches (per class, as for minting), and reauthentication |

One rule decides which it is. An empty list counts as `0.0.0.0/0` and `::/0`. A change narrows only if every new entry lies inside one current entry, and everything else widens. So adding the first entry narrows. Emptying a list that has entries always widens, even if they cover every address, because only an empty list admits a caller whose address is unknown. The current list is read under the same lock as a mint. A service account can never change a list, because no machine principal holds `manage-identities`.

Widening needs mint rights because § *Minting and widening* covers every operation that expands a working path from a machine credential to plaintext. Without it, someone with a stolen token and an admin session without `reveal` could lift the list and read production. The cost: an admin without those rights can narrow a list and then not undo it.

**What the caller sees.** The same `401` as an unknown or revoked credential, with no hint. The uniform `404` in [tenant-isolation.md](./tenant-isolation.md) answers for objects after authentication, and this refusal comes earlier. A specific error would tell a thief that the token is live and only the place is wrong. In a Sealed org the network check therefore comes before the `envelope_required` answer. The cost is that the person running the workload sees only `401` and must look in Hikyo for the reason.

Two differences remain visible to a careful thief. Recording the refusal takes extra time. And if the audit trail cannot be written, the request fails with a server error, as other denials do, while a revoked token still gets `401`.

**What is recorded and who is told**

- A list change is a security event in the org's trail, with the old and new list, and whether it widened.
- A refusal is a security event in the org's trail, naming the account, the credential and the address. Up to 30 a minute per account each gets its own event. That is the same number as the sustained fetch rate, without its burst. So a workload that is refused at a normal rate does not hide a thief. Above that, one summary event per credential per minute holds the count and a list of up to 32 addresses, which can leave some out, so a thief with many addresses cannot fill the org's audit allowance. For federation it replaces the `unbound` refusal, which would be false.
- The service account page and `hikyo` show, per credential, the last address that worked and the last that was refused, with times. The refused one is written together with the refusal event, because the refused request's own transaction is rolled back. A working address is written at most once a minute while it stays the same, and at most every five seconds when it changes.
- Refusals are counted in a table of their own, which revoking a credential and deleting an account never touch. Otherwise someone who keeps presenting a refused token could make both fail. Refusals that arrive together are written in one transaction over one database connection, and each still waits for its own record. Refusals of a deleted account that are still waiting for their summary get it within about a minute.
- **This signal is worth as much as the block.** A valid token used from outside its network means a theft or a workload that moved, and either needs a person. An account without a list gives no such signal.
- **No email in the first version.** An org admin sees it in the product. The event should feed the hosted fixed alerts ([#2095](https://github.com/Hikyo-Org/Hikyo/issues/2095)) and the alert delivery work ([#1038](https://github.com/Hikyo-Org/Hikyo/issues/1038)) when those exist.

### Hard cases

- **CI runners without fixed addresses.** Leave the list empty and use federation with pinned claims. GitHub [advises against allowlisting its runner ranges](https://docs.github.com/en/actions/reference/runners/github-hosted-runners): unrelated workloads share them, and the list is updated weekly. Self-hosted runners, or larger runners with static addresses, can use a list.
- **NAT.** Hikyo sees the outgoing address of the NAT. Everyone behind it passes, which on a shared cloud or carrier NAT includes strangers.
- **IPv6.** Hosts change addresses inside their prefix, so list the prefix, usually a `/64`. A workload with IPv4 and IPv6 needs both listed, or it fails when it switches.
- **Trusted proxies.** The check is only as good as `HIKYO_TRUSTED_PROXY_CIDRS`. If a proxy is missing there, or passes TLS through, [every caller has the proxy's address](../site/src/content/docs/docs/self-hosting.mdx). A list then refuses everyone or, if it contains the proxy, admits everyone. Hikyo cannot detect this, so the editor shows the address Hikyo sees for the person editing. If the trusted range also contains workloads, a list refuses them until the range is made smaller. Hosted needs real client addresses anyway, for its signup limits (SA2 to SA4).
- **Federation.** Nothing is stored, but a thief inside the CI job or cluster can request new tokens. The list applies to the caller's address, not the issuer's.
- **Locking out production.** A save asks for explicit confirmation if it would refuse the last working address of a live credential, or if a live credential has no known address yet. It knows one address per credential, so a workload on many hosts is only partly covered. Values already delivered stay in place, and the next fetch fails. Someone with mint rights can widen the list again from any network.

### What it does not stop

- Theft or misuse by anything inside an allowed network, including a compromised workload using its own token.
- A thief who can route traffic through an allowed network, or who shares its NAT.
- A forged address from inside a trusted proxy range.
- Use of values already delivered, or of a stolen browser, CLI or developer credential.
- Someone with production or database access, who can change the list or the server. In the first version the list is not part of the signed org policy (SY2).

### Companion amendments

The originating tickets are [#17](https://github.com/Hikyo-Org/Hikyo/issues/17) (this ADR), [#15](https://github.com/Hikyo-Org/Hikyo/issues/15) (a formula that depends on the direction of the change), [#23](https://github.com/Hikyo-Org/Hikyo/issues/23) (the two visible differences above), [#24](https://github.com/Hikyo-Org/Hikyo/issues/24) (the audit events: list changed, use refused, and the refusal summary), [#25](https://github.com/Hikyo-Org/Hikyo/issues/25) (the new operation and command) and [#32](https://github.com/Hikyo-Org/Hikyo/issues/32) (the limits of 20 entries and 30 separate refusal events a minute).

## Amendment: bindings are unique per project

**Status: accepted by the owner on 2026-12-23. Operative when the implementing change merges.**

### The problem

§ *Binding* said that an `(issuer, subject)` pair names exactly one service account, and the schema enforced that for the whole instance. § *Propagations* said that the lookup must not resolve across an org boundary. Both could not hold: with one binding per instance, one project's binding decided the answer for every other project.

### The decision

- **One live binding per identity in each project.** The unique key is org, project, issuer and subject, among bindings that are not revoked. Within a project the rule is unchanged: an expired binding, or one from before a restore, holds the pair until it is revoked or replaced.
- **The lookup takes the org and project from the request path.** A binding in another project does not exist for that request. There is no fallback to it, also when the project's own binding is revoked, expired or pinned differently.
- **An operation that names no project authenticates no federated caller.**
- **The binding row carries its org and project**, tied to its service account by a composite foreign key, so the two cannot disagree: they follow the account, and the insert reads them from it.
- **This applies to every deployment**, Standard and Sealed. It is the lookup rule of the hosted-service ADR's acceptance gate 10. Org-owned issuers and the required audience for Sealed orgs come on top of it.

*Rejected: one binding per org.* It satisfies the org boundary, but one project could still hold an identity against another one, while service accounts and their grants are already confined to a project. *Rejected: a required audience per org, or proof of control at creation.* Both change existing clients or scripts, and neither scopes the lookup.

### What changes for callers

- A federated token sent to a project that has not bound its identity gets the uniform 401 of an unbound identity. It used to get 404 when another project had bound the identity. The Kubernetes operator withdraws a delivered Secret on an authoritative 404 and keeps it on a 401, so a `HikyoSecret` that names the wrong project now keeps its last delivery and reports `Unauthenticated`. A missing environment inside a bound project is still the 404.
- That refusal is recorded in the instance trail as `identity.federation_refused`, now with the claimed org and project. No tenant trail records it, because the caller is not a principal there.
- Bearer credentials are unchanged.

### Accepted cost

When two projects bind the same identity with the same audience, one token authenticates in both, each time as that project's own service account. Each project chose that binding. A stolen token then reaches both, for as long as it is valid. Projects that want to rule this out use different audiences and never request a token that carries both. A `HikyoInstance` has one audience, so the operator then needs one for each project.
