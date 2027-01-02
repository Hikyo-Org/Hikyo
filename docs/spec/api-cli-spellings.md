# Hikyo — API & CLI spellings deferred to synthesis (2026-08-06)

> **Terminology amendment (2026-11-27, [#1334](https://github.com/Hikyo-Org/Hikyo/issues/1334)):** wording aligned to [GLOSSARY.md](../../GLOSSARY.md) ("organization" to organisation); no decision changed. Owner-authorized in place of the cross-model review in GOVERNANCE.md; see the governance ticket.

> **1.0 disposition sweep (2026-09-05, [#79](https://github.com/Hikyo-Org/Hikyo/issues/79)): section 9 is operative for the existing release surface and takes precedence over older shorthand examples in this document. Section 8 records registration spellings; release scope remains governed by its owning decision, not this spelling inventory. Retain current parser spellings, output classes and authority checks.**

[api-cli-surface.md](../adr/api-cli-surface.md) is the API/CLI spec's skeleton; several later ADRs joined its closed grammar at declared join points and delegated their **exact spellings** to this document. Every spelling here is bound by the locked grammar (noun-verb families, output classes, print triad, exit codes, parity rules) and by the delegating ADR's constraints; a spelling that would violate either is a defect here, not a licence to reinterpret the ADR. Nothing here adds a verb class, an output class, or an endpoint outside the declared join points.

Client trust and session files are private state, not checkout artifacts.
Unix reads require the current user's private directory and regular 0600
files, with ownership and inode checked on the opened file. Windows reads
require current-user ownership and a private DACL, reject reparse points,
and check security on the same handle used to read. Private Windows atomic
writes set their DACL at creation, before writing credentials. Unsafe existing
trust or session files are refused, not silently adopted. If credentials were
stored with broader access, revoke them and sign in again after restoring
private state custody; changing permissions cannot undo earlier exposure.

## 1. SCIM administration ([scim-provisioning.md](../adr/scim-provisioning.md))

Human-session verbs (full UI↔CLI parity: binding CRUD, mapping-table administration, credential mint/rotate/revoke, provisioned directory views; the *wire* endpoints under `/api/v1/orgs/{org}/scim/v2/{binding}/…` are fixed in the ADR and are parity-exempt protocol paths):

```
hikyo scim binding create --org <org> --provider <provider>
hikyo scim binding list   [--org <org>]
hikyo scim binding show   <binding>
hikyo scim binding delete <binding>            # runs the ADR's atomic 4-step teardown

hikyo scim mapping add    <binding> --group <idp-group-id> --template <template>
hikyo scim mapping update <binding> --group <idp-group-id> --template <template>
hikyo scim mapping remove <binding> --group <idp-group-id>
hikyo scim mapping list   <binding>

hikyo scim credential mint   <binding>                    # a NEW credential; several may be live
hikyo scim credential list   <binding>                    # ids + metadata, never token material
hikyo scim credential show   <binding> <credential-id>
hikyo scim credential revoke <binding> <credential-id>

hikyo scim user  list <binding>                           # provisioned directory views
hikyo scim group list <binding>
```

Credentials are **plural and id-addressable**: overlap rotation is mint-new → update IdP → revoke-old, identical authority throughout, per the machine-identity credential model the ADR inherits. `mint` is display-once under the print triad; formula `manage-members(org)` ∧ reauth.

Admin REST resources (ordinary `/api/v1` grammar, proof-carrying): `/api/v1/orgs/{org}/scim-bindings`, `…/{binding}`, `…/{binding}/mappings`, `…/{binding}/credentials`, `…/{binding}/credentials/{id}`, `…/{binding}/directory/users|groups`.

## 2. SAML provider configuration ([saml-sp.md](../adr/saml-sp.md))

Joins the **existing `instance-config` verb surface** — no new top-level verb family. Identity providers are a resource under that family (OIDC providers administer identically; `--kind` selects):

```
hikyo instance-config provider create --kind saml --name <name> \
    --entity-id <byte-exact-entityID> \
    (--metadata-file <xml> | --metadata-url <url>)    # URL fetch runs the fingerprint ceremony
hikyo instance-config provider list
hikyo instance-config provider show    <name>
hikyo instance-config provider update  <name> …
hikyo instance-config provider disable <name>
hikyo instance-config provider remove  <name>
hikyo instance-config provider refresh-metadata <name>   # diff-and-confirm ceremony

hikyo instance-config saml-sp-key list
hikyo instance-config saml-sp-key rotate                 # old active becomes retiring; both publish
hikyo instance-config saml-sp-key retire <fingerprint>   # retiring only; erases the private key
hikyo instance-config saml-sp-key compromise-retire <fingerprint> # active only; replace atomically
```

All under `instance-config` capability, grant-evaluated `InstanceProof`, network path — never the local-admin class. `refresh-metadata` is the ADR's "action on the provider resource". SP keys are instance-wide, so their noun is deliberately a sibling of `provider`, not a provider subresource. Fingerprints are `sha256:` plus URL-safe unpadded base64 of SubjectPublicKeyInfo, so the exact value is safe as one path segment. `rotate` atomically marks the active key retiring and mints its replacement. Ordinary `retire` accepts only a retiring fingerprint; `compromise-retire` accepts only the active fingerprint and atomically erases and replaces it without an overlap window.

Admin REST resources (ordinary `/api/v1` grammar, proof-carrying):

- `GET /api/v1/instance/saml-sp-keys`
- `POST /api/v1/instance/saml-sp-keys/rotate`
- `DELETE /api/v1/instance/saml-sp-keys/{fingerprint}`
- `POST /api/v1/instance/saml-sp-keys/{fingerprint}/compromise-retire`

Provider list/show responses carry a required `warnings` array. Its currently known warning codes are `metadata_expires_soon`, `metadata_expired`, `signing_certificate_not_yet_valid`, and `signing_certificate_expired`; each item carries `severity`, the relevant timestamp, a server-authored message, and a certificate fingerprint where applicable. The 30-day metadata threshold is server-authoritative. Provider table output names warnings, JSON preserves the structured array, and the existing top-level `hikyo doctor [--instance REF] [-o table|json]` reports the same server-authoritative items (no second warning calculation and no additional endpoint). Doctor returns success for no findings or warning-severity findings; metadata-expired is error severity and returns the stable refused exit code after rendering the findings.

Identity-protocol endpoints (exception class, per-provider, parity-exempt):

- Start: `POST /api/v1/auth/saml/{provider}/start` (server-mints the AuthnRequest, RelayState transaction and path-scoped initiator binding)
- ACS: `POST /api/v1/auth/saml/{provider}/acs`
- SP metadata: `GET /api/v1/auth/saml/{provider}/metadata` (unauthenticated, documentation-class, pre-auth admission)

Per-provider ACS paths satisfy the validation algorithm's per-provider `Destination`/ACS binding. The initiator cookie is path-scoped to `/api/v1/auth/saml/{provider}/acs`.

## 3. Import ([import-paths.md](../adr/import-paths.md))

One top-level human-only verb `import`; the ADR fixes **three entry modes** — the spellings:

```
hikyo import                                   # wizard: TTY, no source arguments
hikyo import --from <k8s|sops|vault|infisical> --project <p> --environment <e> [selectors]
hikyo import --mapping <mapping.json>          # replay, non-interactive
```

`import` without a TTY and without `--from`/`--mapping` is a hard error. Flag-mode selectors per connector: `--file <path>` (file mode, all connectors); live mode: `--live --namespace <ns> [--name <secret>]` (k8s), `--live --mount <m> [--path <prefix>] [--kv-version <1|2>]` (vault; version auto-detected from the mount when omitted); `--env <slug>` selects the source environment inside an Infisical export; SOPS and Infisical are file-only in v1. Flag mode targets exactly one `(project, environment)` and declares every value `string`. Common: `--out-dir <dir>` for the emitted artifacts (values files under the secret-file discipline: dirfd-parent-checked `O_EXCL`, `0600`).

Phase 2 is the existing pipeline, no new grammar: `definitions plan --file` → `definitions apply --plan`, then `values import --manifest <run-manifest.json> [--overwrite KEY,…]` (the one declared additive input: the run-manifest expected-state precondition; `--overwrite` names an enumerated list of `set`-bucket keys, skip-by-default otherwise).

**Wizard interaction states** (closed enumeration; the wizard is an authoring frontend for the mapping template):

1. Source select + mode (file/live) and credential-presence check (ambient only, never prompted for storage)
2. Source scope walk (connector selectors, bounded per the ops catalogue)
3. Environment mapping — including environments the session will create, declared up front
4. Folder mapping
5. Key review — renames (transform surfaced per rename; hard-stop names require explicit rename), classification (secret default; downgrades explicit per key), types (deterministic suggestions, applied only on accept)
6. Cross-environment reconciliation — one canonical identity/type/classification per key project-wide; conflicts resolved interactively (flag mode fails instead)
7. Collision review — `new | set` buckets; overwrite selection enumerated
8. Trim acknowledgements (values altered by TrimSpace refused unless acknowledged; recorded in the template)
9. Artifact emission + the plaintext-still-on-disk warning

**Mapping template** (`mapping.json`) — the portable record of every *choice*; names/paths/types only, **never values**; committable, replayable. Exact serialization (unknown fields reject loudly naming a version mismatch):

```json
{
  "format_version": 1,
  "connector_contract_version": 1,
  "source": "k8s | sops | vault | infisical",
  "scope": { "namespace": "…", "names": ["…"] },
  "project": "<project-id>",
  "environments": [ { "source": "<source-env-or-null>", "target": "<environment-id>", "create": false } ],
  "folders": [ { "source_path": "…", "target_path": "…" } ],
  "renames": [ { "from": "<source-name>", "to": "<KEY>", "transform": "auto | manual" } ],
  "classifications": [ { "key": "<KEY>", "class": "secret | config", "downgraded": false } ],
  "types": [ { "key": "<KEY>", "type": "string | integer | boolean | enum | url | json", "accepted": true } ],
  "overwrites": [ { "key": "<KEY>", "environment": "<environment-id>" } ],
  "trim_acknowledgements": [ { "key": "<KEY>", "environment": "<environment-id>" } ]
}
```

`scope` is connector-shaped: k8s `{namespace, names[]}` · vault `{mount, path_prefix, kv_version}` · sops/infisical `{file_digest}` (+ infisical `{env_slug}`).

**Run manifest** (`run-manifest.json`) — the bound record of one *run* and the phase-2 **precondition**; value-free, committable. `values import` verifies each occurrence token in-transaction; key movement rejects by name. Exact serialization:

```json
{
  "format_version": 2,
  "connector_contract_version": 1,
  "template": { "digest": "sha256:…" },
  "source_identity": { "kind": "k8s | sops | vault | infisical",
                       "context": "<cluster/context name | VAULT_ADDR origin | file-export | fully encrypted SOPS digest>" },
  "source_versions": [ { "key": "<KEY>", "environment": "<environment-id>",
                         "version": "<resourceVersion | secret_version>" } ],
  "target": { "project": "<project-id>", "environments": ["<environment-id>"],
              "created_environments": ["<environment-name>"],
              "keys": [ { "name": "<KEY>", "id": "<key-id-or-null>" } ] },
  "definitions_revision": 0,
  "occurrences": [ { "key": "<KEY>", "environment": "<environment-id>", "token": "<server-minted opaque>" } ],
  "values_digests": [ { "environment": "<environment-id-or-name>", "digest": "hmac-sha256:…" } ],
  "phase_completion": { "authored": true, "applied": false, "imported": { "<environment-id-or-name>": false } }
}
```

**`values_digests` binds each environment's values file to this run by content.** Occurrence tokens bind the reviewed server state, not the imported plaintext. Each protected values file now has `format_version: 2` and a fresh 256-bit hex `commitment_key`, stored only in that 0600 values file. The manifest records HMAC-SHA256 over the `hikyo-import-values-commitment-v2\0` domain prefix followed by the canonical values serialization with `commitment_key` omitted, keyed by that private material. The final prefix byte is NUL. Verification includes project, environment and every entry. The key never enters the committable template or manifest. Identical imports under independent keys have different public commitments, preventing offline password guessing from repository artifacts.

Mapping templates remain version 1. Plaintext file sources use the nonempty `file-export` marker in `scope.file_digest` and `source_identity.context`; this is informational file-mode provenance, not a content hash or an integrity proof. Only fully encrypted SOPS inputs retain their ciphertext digest; partially plaintext SOPS inputs also use the marker.

Version 1 run manifests and values files are refused with regeneration guidance. Re-run phase 1 into a fresh output directory, optionally replaying the unchanged version 1 mapping template, then review the new definitions, occurrences, and paired version 2 values files before phase 2. Existing artifacts are not modified or deleted. Previously published unkeyed secret hashes cannot be made private by regeneration; rotate affected low-entropy secrets if those old artifacts were exposed.

**Created environments are tokenless.** A wizard session may fan out across target environments including ones it will create (state 3), declared up front as `create environment` lines in the definitions bundle and named — not id'd — in `target.created_environments` (`omitempty`; absent when the session creates nothing). A created environment has no id at phase 1 (phase 1 never writes), so it carries **no occurrence row** and sits **outside the phase-2 precondition**: its per-environment values file carries `environment_name` in place of `environment`, and `values import` resolves the name to its id after `definitions apply`, binds by name, and attaches no precondition — a precondition that reviewed no occurrence for it would reject every key. Its safety rests on the locked manifest-less strict-import path (closed schema + skip-by-default); the accepted residual is that movement in the apply→import window is skipped-and-listed, not rejected-by-name. `phase_completion.imported` keys created environments by name and existing ones by id. Detail: [import-paths.md](../adr/import-paths.md), `docs/handoff/112-import-wizard.md`.

**Connector fixture contracts** (fixed here; byte content pinned when each connector is built): per connector, (a) true-positive mapping fixtures for its named capture format, (b) adversarial-parser fixtures (malformed/oversized/decompression-bomb inputs failing loudly at the named bound), (c) hostile-provider-error fixtures (errors sanitized structurally: keys/paths/bounds/codes, never content). Recorded in [open-items.md](./open-items.md) as an implementation-pinned moment.

## 4. Multi-instance ([multi-instance.md](../adr/multi-instance.md))

Verb spellings already fixed by that ADR's declared #25 amendment: `remote add|list|show|remove`, `remote-credential create|list|show|revoke`. The delegated handoff serialization, restating the locked **three-leg flow** exactly:

1. **Start** — the viewing UI opens the remote's authorization page in a popup with `noopener`: `GET {remote}/api/v1/auth/handoff/start?state=<opaque>&code_challenge=<S256>&redirect_uri=<exact pre-registered callback>&purpose=<establishment|step-up>`. The remote creates a short-lived server-side **transaction** binding state, the exact callback URI, the requesting origin, the PKCE challenge, the purpose, and — once authenticated — the target human. An **establishment** transaction additionally records that no prior session exists (purpose alone licenses issuance); a **step-up** transaction binds the initiating workspace-session id, the exact operation elevated, and (where key-scoped) the environment and enumerated key set. These bindings are server-side transaction state, never URL parameters. The human authenticates with the remote's own ceremonies.
2. **Callback** — on approval the remote redirects **code + state only** to the exact pre-registered callback (the allowlist entry is the `redirect_uri` authority) — a same-origin page of the viewing UI, which hands the result to the shell over a **nonce-named `BroadcastChannel`** and closes. The front channel never carries the artifact.
3. **Redemption** — the shell redeems cross-origin: `POST {remote}/api/v1/auth/handoff/token` with `{"code": "<code>", "code_verifier": "<pkce>"}` → the **workspace session** bearer in the response body (never a redirect fragment, never a cookie; JS memory only).

Transactions are single-use, atomically consumed, expiring per [ops-catalogue.md](./ops-catalogue.md); every handoff path (start, callback, redemption) is classified pre-authentication under the remote's admission limits.

**CORS** (remote side): allowed origins = exactly its configured requesting origins (no wildcard, no `null`); methods `GET POST PUT PATCH DELETE OPTIONS`; headers `Authorization, Content-Type, If-None-Match`; exposed response headers `X-Hikyo-Request-ID, ETag` (a workspace sends `If-None-Match` only after it read an `ETag`, so a remote that never allowed the header is not sent one); `Access-Control-Allow-Credentials: false` — the bearer rides the Authorization header, cookies never cross this channel, CSRF posture untouched.

Directory and workspace **UI states** are specified in [ui-spec.md](./ui-spec.md) § Multi-instance.

## 5. Canonical key grammar

Restated in [domain-model.md](./domain-model.md) § Canonical key grammar, satisfying import-paths.md's delegation.

## 6. Compose delivery ([compose-integration.md](../adr/compose-integration.md), #63)

The verbs the Compose delivery ticket wires. Both families are **machine-only**:
they accept a credential through `--token-file <path>` or `HIKYO_TOKEN` and
nothing else, and never fall back to the stored human session (`--token` does
not exist; `run`'s `--use-human-session` exception is the one human path, and it
discloses through `values export` rather than this route). Target resolution is the standard per-dimension chain
(`--instance/--org/--project/--env`, then `HIKYO_*`, then `./.hikyo.json`, then
`--context`) with `hikyo-compose.yaml` folded in **after** it: the config fills a
dimension the chain left unresolved, and a disagreement with an already-resolved
dimension is a hard error (exit 2) naming both sources.

### Verbs and flags

- `hikyo run [--config-only] [--allow-override KEY[,KEY…]] [--project-directory DIR] [--token-file PATH] -- <command> [args…]`
  — fetch, merge into the child environment (fetched wins; a differing collision
  is refused unless the key is named in `--allow-override`), and exec. The `--`
  separates hikyo's flags from the child command and its own flags.
- `hikyo compose render [--project-directory DIR] [--config-only] [--token-file PATH]`
- `hikyo compose sync [--project-directory DIR] [--token-file PATH]` — one-shot:
  the doctor checks, then a conditional render, then `docker compose up -d` only
  when a target's stamp moved.
- `hikyo compose doctor [--project-directory DIR] [-o table|json] [--token-file PATH]`

`hikyo-compose.yaml` gains a top-level `run:` block (`acknowledge_loader_control:
[NAME…]`, the stack-level counterpart of a target's acknowledgement, since `run`
has no target) and an optional `slug` (the state-dir / default-runtime-dir path
segment; `^[a-z0-9][a-z0-9-]*$`).

**Not a flag:** `HIKYO_COMPOSE_DOCKER` is a documented environment override of the
resolved `docker` executable for `compose sync|doctor`. It is listed under client
variables in the user docs and kept out of the help text.

### `sync` pre-render gate — interpretation of "same checks" (for human disposition)

The ADR says, unqualified, "`sync` runs the same checks before its first render."
This build reads that as: `sync` gates its render on the **local integrity**
findings only — the Compose version floor, `format: raw`, the required stamp-var
form and label, the managed-stamp grammar, generation presence/completeness, the
runtime-dir checks, the docker/catalogue/state fail-closed findings, and the
token/state-dir modes. It **excludes** the server-agreement family
(`server_manifest_drift`, `never_rendered`, `server_stamp_unknown`,
`server_unreachable`) from the gate, because those describe exactly the staleness
`sync` exists to repair — gating on them would brick `sync` on every publish and
on every freshly-provisioned box. The `doctor` **verb** keeps the whole family as
errors: it reports, it does not repair. This is an interpretation offered for a
human to ratify or amend in the ADR; it is not a defensible reading that the ADR
sentence dictates on its face.

The default runtime dir (`/run/hikyo/<slug>` or `$XDG_RUNTIME_DIR/hikyo/<slug>`)
MUST be tmpfs-backed on Linux (`compose.IsTmpfs`) or `render` refuses; an
**explicit** `runtime_dir` is the operator's call — `doctor` reports
`runtime_not_tmpfs` but the renderer does not block. Independently of tmpfs, every
runtime dir (default or explicit) must pass the Unix custody check: owned by the
effective uid, parent owned by that uid or root and not group/other-writable
without the sticky bit. The renderer refuses otherwise and `doctor` reports
`runtime_dir_custody`. (Orchestrator disposition.)

### Exit codes

The closed set (0 ok, 1 internal, 2 usage, 3 auth, 4 refused, 5 not-found,
6 unavailable, 7 rate-limited per the #806 amendment of the api-cli-surface
ADR) applies, plus the two child-side codes that `run` alone uses and
that are **not** hikyo's own:

| Code | Meaning |
|------|---------|
| 127  | the command after `--` was not found on `PATH` |
| 126  | the command was found but could not be executed |

On a successful exec there is no hikyo process at all (unix `syscall.Exec`;
Windows spawn-wait-and-exit-with-the-child-code), so the child's own exit status
and signals are the invocation's, untouched.

Notable mappings: a machine credential missing → **3**; the human-session
refusal → **3**; all-or-nothing over undeliverable secrets, loader-control
refusal, merge collision, ARG_MAX overage, an offline-serve refusal (snapshot
expired / rolled back / undecryptable), and a `compose` lock held by another
process → **4**; a transport/5xx fetch failure → **6**; a throttled (429)
fetch → **7**, which opt-in offline serve treats exactly like **6**; a snapshot save failure
(a silent stale fallback is forbidden) → **1**.

### Stderr strings that are stable surface

`run` and `compose render` print nothing on stdout (`compose doctor` prints its
findings report there; `-o json` is `{status, findings}`). These stderr lines
are part of the stable surface:

- `serving stale from <issued_at RFC3339>, generation <stamp>` — one per served
  target (or once for `run`), on every offline serve. `<issued_at>` is the
  server's issuance instant at sub-second (RFC3339Nano) precision: a snapshot's
  high-water mark distinguishes two issuances within the same wall-clock second
  by their content token, so second-truncation would spuriously refuse a
  publish-then-render inside one second.
- `rendered <target> generation <stamp> → <runtime path>` — a target whose stamp
  moved.
- `unchanged <target> generation <stamp>` — a target whose stamp held.
- `up to date (generation <stamp>)` — per target, when the presented cursor was
  current.
- `target: <resolved> [origin <o>, artifact machine-credential]` — the
  disclosure echo, as every other verb prints it.

## 7. Secret-change approvals ([mvp-boundary.md](../adr/mvp-boundary.md) declared amendment 3, #151)

Policy administration is project-scoped (`project-settings`); the review queue
is environment-scoped. Merge and bypass are NOT their own mutation: they call
the ordinary `values publish` path with the request id, so the reviewed change
set is what commits.

### Verbs and flags

- `approval policy list` — the project's policies.
- `approval policy create --min-approvals N --ttl SECONDS [--covers ENV] [--allow-self-approval] [--disabled] [--approver principal:<id>] [--approver group:<groupId>:<bindingId>] [--bypasser <principalId>]` — `--covers` empty means every environment in the project. `--approver` and `--bypasser` are repeatable.
- `approval policy update <policy> …same flags…` — replaces fields and member sets; bumps the version, invalidating requests pinned to the old one.
- `approval policy delete <policy>`.
- `approval request list` — the addressed environment's requests.
- `approval request approve <request>` / `approval request reject <request>` — cast one vote; consumes a purpose-bound reauthentication ceremony.
- `approval request merge <request>` — publish the reviewed change set (requester only).
- `approval request bypass <request> --reason R` — emergency-bypass the quorum (named bypasser only, requester-owned drafts, current reauthentication).

Creating a request is not a verb: publishing into a policy-covered environment
(`values publish`) with no completed approval answers `202` and stages the
request. All approval verbs are human-session only; a machine credential cannot
administer, vote, merge or bypass.

## 8. Social sign-in and open registration ([api-cli-surface.md](../adr/api-cli-surface.md) amendment 2026-09-03, [#589](https://github.com/Hikyo-Org/Hikyo/issues/589))

Semantics in [social-signin.md](./social-signin.md); this section fixes spellings only.

> **Amended 2026-09-23 ([#606](https://github.com/Hikyo-Org/Hikyo/issues/606), [#607](https://github.com/Hikyo-Org/Hikyo/issues/607)): the spellings as implemented.** `GET /api/v1/auth/methods` also carries `signup_paused: bool` (the addressed scope has a policy, but the door is not open; the public page says only "Sign-up is paused."), `signup_landing?: org-template | none | fresh-org` (the open door's landing, for the confirmation step), and, on each provider entry, `brand?: google | microsoft` (presentation only, derived from the pinned issuer). `signup_methods` entries are `ProviderRef {kind, slug}` or the string `"local"`. `RegistrationPolicy` responses add `org`, `inactive_precondition` (the failing precondition by name, with the provider when one is involved), `row_version`, `created_at`, `updated_at`, and `display_name` on each external entry; `PUT` and `DELETE` bodies carry the reauthentication `proof`. The OIDC `start` answers a `reauth` on a provider with no assurance policy with `409` naming the remedy. `GET /api/v1/orgs` answers `400` on an unknown `origin`. `hikyo org list --origin` renders an `ORIGIN` column.

### OAuth2 providers (mirror the SAML family; `instance-config@instance` ∧ reauth on write)

```
hikyo instance-config oauth2-provider create --slug <slug> --profile github \
    --origin https://github.com --display-name <name> --client-id <id> \
    --client-secret-file <path>            # sealed at rest; never printed back
hikyo instance-config oauth2-provider list
hikyo instance-config oauth2-provider show    <slug>
hikyo instance-config oauth2-provider update  <slug> [--display-name] [--client-id] [--client-secret-file] [--enabled=true|false]
hikyo instance-config oauth2-provider delete  <slug>
```

REST: `GET|PUT|DELETE /api/v1/instance/oauth2-providers/{slug}`, `GET /api/v1/instance/oauth2-providers`. Put validates the origin (`https`, host only, no path or query) and the profile; runs no discovery.

### Email invitation of an existing account ([email-invitations.md](./email-invitations.md), #1207)

```
hikyo access invitation send   <email> --template T [--org <org>] [-o table|json]
hikyo access invitation list   [--org <org>] [-o table|json]
hikyo access invitation revoke <id> [--org <org>]
hikyo access invitation accept [--yes] [-o table|json]     # token or full link on standard input
```

REST: `POST|GET /api/v1/orgs/{org}/email-invitations`, `DELETE /api/v1/orgs/{org}/email-invitations/{invitation}`, `POST /api/v1/me/invitations/preview|accept`. `accept` never takes the token as an argument (argv reaches shell history and process lists); it reads the bare token or the link `.../invitations/accept#token=...` from standard input, previews, and asks for confirmation on the terminal unless `--yes`. When the response has `signed_out: true` it deletes the stored session and tells the person to run `hikyo login`. Human session only.

### Registration policy (one per scope; `manage-members` at that scope ∧ reauth on write)

```
hikyo access registration show   [--org <org> | --instance-scope]
hikyo access registration set    [--org <org> | --instance-scope] --file <policy.json>   # full replacement; the caller becomes authority
hikyo access registration delete [--org <org> | --instance-scope]
```

REST: `GET|PUT|DELETE /api/v1/orgs/{org}/registration-policy` and `/api/v1/instance/registration-policy`. `PUT` body `RegistrationPolicy {external: [{provider, claim?, values?}], local?: {domains?: [...]}, landing: {kind: org-template, template} | {kind: none} | {kind: fresh-org, cap}}`; the response adds `authority_principal_id`, `state: active | inactive`, `inactive_cause?`, `inactive_precondition?` (the failing precondition by name when the cause is `precondition`, the provider as `<kind>:<slug>` where one is involved), `fresh_org_count?`. Write-time refusals are `400` naming the failing precondition (`no-public-origin`, `mailer-unconfigured`, `provider-disabled`, `provider-kind-unsupported`, `provider-missing-email-scope`, `cap-zero`, `template-not-org-applicable`).

### Public sign-up (pre-auth, admission-bounded, uniform responses)

```
POST /api/v1/auth/signup            {email, org?}                              → 202 always (org = the org id whose policy is addressed; absent = instance)
POST /api/v1/auth/signup/verify     {token, password, display_name, org_name?} → 204; then the login page
POST /api/v1/auth/oidc/{slug}/start    {purpose: login|link|reauth|establish|claim, intent?: sign-in|sign-up, signup_org?, environment_id?, proof?, browser?}
POST /api/v1/auth/oauth2/{slug}/start  {purpose: login|link|establish|claim, intent?, signup_org?, proof?, browser?}
GET  /api/v1/auth/oauth2/{slug}/callback
```

`intent` is valid only with purpose `login`; absent means `sign-in`; `signup_org` is valid only with `intent: sign-up`. `claim` starts carry the credential-establishment authority in the existing proof slot. `GET /api/v1/auth/methods[?org=<id>]` provider entries gain `kind` and, for `oauth2`, `profile`, plus the public `signup_open: bool` and `signup_methods: [{kind, slug} | "local"]` for the addressed scope. Providers are always referenced as `{kind, slug}`; slugs are unique per kind only.

### Account

```
hikyo account password set|change            # one verb family over PUT /api/v1/auth/password; refuses by name on a social-only account and prints the Settings › Security URL
hikyo login <url> [--provider <kind>:<slug>] # preselects the browser's method step only; a bare slug is accepted when unambiguous across kinds; unknown or ambiguous refused before the browser opens
```

`PUT /api/v1/auth/password {password, proof?}`: set-or-change; every session of the principal deleted, the acting session reissued. `POST /api/v1/auth/identities/link` stays the OIDC alias; `oauth2` links through its own start with purpose `link`.

`account password set` and `account password change` are aliases: either sets
the first password or replaces an existing password. The account's current
credential inventory selects the proof: the current password when one exists,
otherwise a confirmed TOTP code. Both refuse a social-only account before
prompting and print the Settings > Security URL.

### Org

`hikyo org rename <org> --name <new>` (`manage-members(org)`); `PATCH /api/v1/orgs/{org} {name}`. `Org` gains required `origin: manual | registration` and nullable `registration_policy_id`; `hikyo org list [--origin manual|registration]`.

### Mail

`hikyo instance-config mail test --to <address>` (`instance-config@instance` ∧ reauth; `POST /api/v1/instance/mail/test`; budget `mail-test` 5/h per principal, 1 concurrent per instance); `GET /api/v1/instance/mail` returns `{configured: bool}` only.

Not verbs, by locked rule: sign-up, claim, link and establish from the terminal ([#596](https://github.com/Hikyo-Org/Hikyo/issues/596)); the CLI prints the browser URL.

## 9. Confirmed pre-freeze spellings and dispositions (#79)

These confirmations settle the named freeze notes in handoffs #47, #48, #49, #50, #54, #55, #68, #69 and #73. They preserve existing behavior. The parser and reviewed golden help remain the executable spelling reference; older examples omitting mandatory scope selectors do not authorize a broader default.

### Hierarchy, catalogue and values

| Family | Confirmed subverbs / selectors | Source |
|---|---|---|
| `org` | `list`, `show`, `create`, `rename`, `delete`; rename addresses one org and takes `--name` | `internal/cli/verbs.go` |
| `project` | `list`, `show`, `create`, `rename`, `delete` | `internal/cli/hierarchy.go` |
| `env` | `list`, `show`, `create`, `rename`, `reorder`, `delete` | `internal/cli/hierarchy.go` |
| `env param` | `list`, `add --name --pattern`, `delete --name`; next-publication public declarations | `internal/cli/parameters.go` |
| `folder` | `list`, `show`, `create`, `rename`, `delete` | `internal/cli/hierarchy.go` |
| `key` | `list`, `show`, `create`, `rename`, `declare`, `reclassify`, `update`, `set-group`, `delete` | `internal/cli/keys.go` |
| `key group` | `list`, `show`, `create`, `rename`, `delete` | `internal/cli/keys.go` |
| `values` | Retain `declare` and `copy`; `declare --envs` names first-value destinations; `copy --from --to` names source and destinations; `set --clear` stages absence | `internal/cli/values.go` |
| `values export` | `--param NAME=value` is repeatable for public config inputs; `--format table/json/dotenv` selects the payload; it is not `-o`. Disclosure still uses the print triad | `internal/cli/values.go` |
| `definitions` | `export`, `check`, `plan`, `apply`, `scaffold`; `scaffold --from` consumes dotenv | `internal/cli/definitions.go` |
| `values import` | `--from-dotenv` is the strict declared-key path; `--file` names import-authored values, mutually exclusive | `internal/cli/importer.go` |

The reveal-gated catalogue routes remain `x-hikyo-class: tenant`: an unauthorized object has the uniform nonexistent response even when another permitted catalogue view lists its name. No new existence oracle or output class is introduced. `org.rename` moves to `manage-members` at the addressed org through #617; delete retains its separate formula.

### Authentication, environment settings and SCIM

`account establish-credential` is retained as confirmed in #54. The network administrator verb is `account reset-credential`; its endpoint is `/api/v1/accounts/{principal}/credential-reset`. The authority metadata spelling `credential-reset` does not create a top-level CLI verb. Recovery remains a sessionless credential-establishment authority, accepted in #54 and documented consistently by #617; no new issuer field is invented. Effective reauthentication window defaults to zero, retaining the previously accepted fail-closed policy.

`project-settings get/set --env E` addresses the environment's `protected` and `reauth-window-seconds` settings. This historical family name is retained; omitting `--env` does not create a project-wide mutation. `project-settings machine-reveal get/set --enabled true/false` is the distinct project-level opt-in.

Project key capacity uses the additive project subfamily
`project capacity get|set --org O --project P [-o table|json]`. Both are
human-session commands under `project-settings` authority. Set requires
exactly one of `--max-keys N` or `--inherit`; inheritance sends an explicit
null override. The REST resource is
`/api/v1/orgs/{org}/projects/{project}/capacity` with GET and PUT. The response
includes the saved override, inherited/capped flags, effective limit, instance
default and maximum, key/environment usage, and policy revision. The PUT
includes the read revision and instance bounds; a concurrent change conflicts
without an automatic retry. Actual changes are audited. The structural policy
and independent budgets are owned by [ops-spec.md](../adr/ops-spec.md#8-structural-bounds).

SCIM mappings are addressed by **binding, group and scope**, with the template as the value that update replaces. `add`, `update` and `remove` require `--group` plus either `--project` (optionally `--env`) or explicit `--org-scope`. They cannot silently choose the widest org scope. The group-only examples in section 1 are shorthand and are superseded by this scope requirement. Credentials retain `scim-credential` artifact eligibility, distinct from workload machine credentials. `scim.binding_updated` remains unregistered while no binding-update emitter exists; a future mutation must register its own complete audit contract.

### Import, delivery and rotation

`import --environment` selects the destination; `import --env` selects the Infisical source slice. These selectors are intentionally distinct. `--kube-context` selects the Kubernetes source context; it does not change the Hikyo context. The top-level import wizard remains the no-source-arguments TTY mode. Retain `run --use-human-session` as an explicit authenticated delivery choice; it does not turn a machine token into a human ceremony.

The rotation families are `rotate-token-key`, `rotate-scanning-key`, `rotate-dek`, `rotate-master-key` and `rotate-root-key`. `rotate-dek --instance-scope` addresses the instance; otherwise the resolved org/project. `--instance` keeps its shared meaning, the target instance reference, and never selects a scope; `--instance-scope` with explicit `--org` or `--project` is a usage error. Both `rotate-dek` and `reencrypt` refuse explicit `--env`, since a project DEK covers every environment and retained history. Instance scope ignores inherited tenant defaults; project scope follows normal per-dimension resolution. `rotate-root-key` takes exactly one of `--prepare`, `--verify`, `--finalize`, one phase per invocation, with operator confirmation. `reencrypt --instance-scope` or `reencrypt --org O --project P` completes the ciphertext walk separately. Doctor remains a read-only diagnostic verb; it does not silently rotate, repair or accept restored identities.

### Revision and enum baseline

**Source inventory, 2026-11-05, including chrome identity;
final freeze baseline pending.** The earlier revision-2 inventory is historical.
`api/spec.go` advertises **API revision 14** and `api/openapi.yaml` contains
414 operations:

| Minimum revision | Operation count |
| --- | ---: |
| 1 | 303 |
| 2 | 9 |
| 3 | 2 |
| 4 | 1 |
| 5 | 3 |
| 6 | 17 |
| 7 | 45 |
| 8 | 4 |
| 9 | 2 |
| 10 | 8 |
| 11 | 3 |
| 12 | 7 |
| 13 | 2 |
| 14 | 8 |

Revision 12 introduces only the seven manual pairing operations: authenticated
request preparation, invitation creation/list/revocation, local completion,
and the two capability-gated PAKE redemption endpoints. Existing operations
keep their original minimum revisions. New clients refuse these pairing
operations against a server advertising an earlier API revision.

Revision 13 introduces `queryInstanceAudit` and `exportInstanceAudit`, the
instance audit trail routes.

Revision 14 introduces the eight chrome identity operations: `setOrgIdentity`, `getOrgIdentityImage`, `setOrgIdentityImage`,
`clearOrgIdentityImage` and their four project twins. They are additive; the
optional `identity` member on `Org`, `MyOrg` and `Project` is likewise additive.

These are source counts, not a candidate test result. Refresh them after
outstanding API changes, including #805, land. Retain published minima rather
than lowering them for the freeze. `TestEveryOperationCarriesItsContractExtensions`
enforces that no operation requires a revision above the server's advertised
revision. Both-engine runtime client skew remains a separate S1 gate: before
`v1.0.0` it is a rehearsal; afterward it uses the tag's unmodified checked-in
client against the current server.

Marc already [approved `conflict` and `limit_exceeded` and accepted the SOPS/KMS size tradeoff](https://github.com/Hikyo-Org/Hikyo/issues/79#issuecomment-5353930183). Both errors enter the freeze baseline; the negative fixture forbidding later closed-response-enum growth remains. The binary must be remeasured at the final candidate, with all supported KMS sources retained.

Existing open contracts `ProtocolCapability`, `SessionArtifact`, `AuthMethod` and `FactorClass` remain open. #617 additionally opens identity-provider kind, OIDC/SAML purpose and grant origin, with unknown-consumer fixtures. Audit event types and adapter-plan warnings already use strings. Control/state enums are not widened merely to make a test pass. `AdapterProvider` and `SamlProviderWarning.code` already declare
`x-extensible-enum` in the inspected source. Their unknown-value handling is
covered by `api/pre_freeze_test.go`, `internal/cli/pre_freeze_test.go`,
`internal/cli/doctor_internal_test.go` and `clients/ts/src/contract.test.ts`.
The source has 12 extensible-enum declarations. This resolves the old source
inventory question, but fixture presence is not a fresh pass: the final
candidate still needs the complete response-enum audit and consumer execution
recorded in the [acceptance ledger](../release/acceptance-1.0.md). `DynamicProviderKind` remains deliberately closed to PostgreSQL under #147.

## 10. Generic file destinations ([#164](https://github.com/Hikyo-Org/Hikyo/issues/164), proposed amendment to [deployment-adapter.md](../adr/deployment-adapter.md))

Two nouns. `file-target` administers the pull-class target (human session,
`manage-adapters` on the project for `list` and `show`; `create`, `update`
and `delete` also require `manage-identities`). `file-sync` is the
client on the destination host (machine credential only, `--token-file` or
`HIKYO_TOKEN`), configured by a client-local `hikyo-file-sync.yaml` that names
the destination directory; the server never receives that path.

### Verbs and flags

- `hikyo file-target list [-o table|json]`
- `hikyo file-target create --env E --name <name> --sa <service-account> [--keys <id,...>] [--names ...] [--include ...] [--exclude ...] [--classification secret|config]`
- `hikyo file-target show <target> [-o table|json]`
- `hikyo file-target update <target> --expected-generation N [--keys ...] [--names ...] [--include ...] [--exclude ...] [--classification ...]`
  (a full replacement of the selection; a stale generation is exit 4)
- `hikyo file-target delete <target>` (exit 4 while the bound account holds a live credential)
- `hikyo file-sync render --config FILE [--token-file PATH]`
- `hikyo file-sync doctor --config FILE [-o table|json]` (local checks only; no network, no credential)

Target resolution folds `org`, `project`, `environment` and `instance` from
the config exactly as Compose folds `hikyo-compose.yaml`; the echo names the
source `hikyo-file-sync.yaml`. The config refuses `token`, `token_file` and
`credential` keys at any depth. There is no `watch` mode: `refresh.mode` is
`oneshot` or `poll` (fetch until the cursor is current, then exit), and
continuous refresh is a timer running it.

### Exit codes

The closed set applies. Notable mappings: a render refusal by key name (not
delivered, presence-only secret, unrepresentable value, unacknowledged
loader-control key), a foreign file or symlink at a configured name, a
directory bound to another target, a dropped file under `on_removed: refuse`,
`require_tmpfs` on a non-tmpfs or unverifiable directory, a concurrent client
holding the destination lock, and an expired or rolled-back offline snapshot
→ **4**; a transport failure with offline serve off, or a poll that never
reached current within `refresh.timeout` → **6**; a filesystem failure while
publishing → **1**. Failures before the `current` symlink swap preserve the
prior generation. Failures after the swap can leave the new generation current
and require inspection or repair. Repeating the same render completes owned-link
pruning and obsolete-generation collection even when the generation is unchanged.
Each new generation records its predecessor in private `.previous` metadata so
retry cleanup retains the actual current and previous generations. A legacy
generation without this metadata is republished once with identical content,
then uses the same bounded retry cleanup. Foreign files and symlinks remain untouched.

### Stderr strings that are stable surface

- `rendered revision <n> generation <stamp> into <directory>`
- `unchanged revision <n> generation <stamp>`
- `up to date: revision <n>, generation <stamp>`
- `serving stale from <issued_at RFC3339Nano>` followed by the `rendered`/`unchanged` line with `offline snapshot` in place of `revision <n>`
- `retained <name> as an unmanaged file`, `pruned <name>`

### Destination layout

Every binding publishes the same way, one file or many:
`<dir>/.hikyo-gen/<generation>/<name>` holds an immutable, fsynced generation
completed by a `.complete` marker; `<dir>/.hikyo-gen/current` is a symlink
renamed into place as the single commit point; `<dir>/<name>` is a stable
symlink to `.hikyo-gen/current/<name>`. A reader opening `<dir>/<name>` sees a
complete file of the old or the new generation; a reader that needs a
consistent SET resolves `<dir>/.hikyo-gen/current` once and reads the files
under it. The previous generation is kept for one publication.

## Doctor evidence collection

`hikyo doctor --instance REF --evidence -o json` wraps the existing findings in
a versioned collection record: UTC collection time, server origin and version,
API revision, client version, and explicit unassessed organizational boundaries.
It reads the existing metadata endpoint and retains existing refused exit status
for error findings. `--evidence` requires JSON; ordinary output is unchanged.
No session credentials or server configuration dump enter the report.

## Host-local privacy operations

`hikyo admin privacy export|restrict|erase|release --principal ID --output-file PATH`
uses the normal admin environment and root-key admission. Mutations additionally
require `--confirm`. `correct` also requires `--username HANDLE --display-name NAME`.
`hikyo admin privacy reapply --receipt PATH --output-file PATH --confirm` reapplies
an approved restriction/erasure after restoration to the same instance and account.
There is no network route or tenant-admin authority. Root custody covers the named
account across organisations. Outputs are new owner-only files; receipts exclude
direct identifying labels and must be retained separately from backups.

Exports contain account, linked identity, grant, session and actor-activity metadata;
credential material, value contents and audit payloads are excluded. Activity above
10,000 rows per trail refuses rather than truncating. Operators review residual
SCIM attributes, other audit references and customer content.

Restriction blocks account resolution and grant authorization and revokes sessions.
Release leaves erased principals blocked. Erasure removes direct identity and
authentication custody while retaining a pseudonymous tombstone for historical FKs.
Correction changes local labels only and preserves a restriction. All mutations
and export are audited; manager lockout checks serialize with grant writers.
Receipts for correction/release record the decision but are not replay instructions.

The public [privacy guide](../site/src/content/docs/docs/privacy.mdx) owns operator
examples, destructive-action warnings and residual limits.

## 8. Temporary access ([mvp-boundary.md](../adr/mvp-boundary.md) declared amendment 7, #152)

Policy administration is project-scoped (`manage-members`); requests and their
decisions address one environment. Every verb is human-session only.

### Verbs and flags

- `access policy list`: the project's access policies.
- `access policy create --capability C --approver principal:<id> [--covers ENV] [--max-duration 8h] [--min-approvals N] [--ttl SECONDS] [--allow-self-approval] [--disabled] [--bypasser <principalId>]`: `--capability` (read, reveal, reveal-history, edit, publish, pin), `--approver` and `--bypasser` are repeatable; `--covers` empty means every environment.
- `access policy update <policy> …same flags…`: replaces fields and member sets; bumps the version, invalidating open requests filed under the old one.
- `access policy delete <policy>`.
- `access request list`: the addressed environment's offer and requests.
- `access request create --capability C --duration 1h --reason R`: file an immutable request.
- `access request approve <request>` / `access request reject <request>`: cast one vote; the approve that reaches the quorum grants.
- `access request cancel <request>`: the requester withdraws an open request.
- `access request revoke <request>`: end granted access now (holder, approver or member manager).
- `access request emergency --capability C --reason R [--duration D]` (defaults to 1h, capped by the policy maximum): emergency access for a named principal; runs the environment's reauthentication ceremony (inline TOTP where the window slides).

## Member access rules ([member-access-rules.md](../adr/member-access-rules.md), proposed amendment)

The ADR leaves the spelling of `where` to this document. A rule is one
capability for one person; every verb is human-session only and needs
`manage-members` held as a grant on every project the rule names.

### HTTP

- `GET /orgs/{org}/rules` (`rule.list-org`, `manage-members@org`) and
  `GET /orgs/{org}/projects/{project}/rules` (`rule.list-project`,
  `manage-members@project`): the project listing reads and returns only that
  project's part of each rule and marks one that names other projects with
  `other_projects`. Environments are selected by name (#1447, revision 22):
  `environments.names`, with `items` the environment ids those names match
  now in each listed project. Keys are ids, folders paths. A rule the
  upgrade to names disabled carries `fault`, why.
- `POST /orgs/{org}/rules` (`rule.create`) with
  `{principal, capability, where: {projects[], environments: {mode, names[]?, items[{project, environment}]}, keys: {mode, items[{project, folder} | {project, key}]}}}`;
  `mode` is `all` (items are exceptions) or `only` (items are the list).
  `names` (revision 22) may come with `items` empty; a create without it
  names environments by `items`, whose names become the rule's.
- `DELETE /orgs/{org}/rules/{rule}` (`rule.revoke`). There is no PATCH: an
  edit is a revoke plus a create.
- A key folder move, or an environment create, clone, rename or delete
  (#1447), that gives principals access through their rules answers
  `409 conflict` with `error.widening = {count, gainers?}`; `gainers`
  (principal, capability, environments) is present only for a caller holding
  `manage-members` on the project. `confirm_widening: [principal ids]` on the
  key metadata update, the environment create, clone and rename, and
  definitions apply confirms it and must name exactly that set; the
  environment DELETE takes it as the `confirm_widening` query parameter.

### Verbs and flags

- `access rule list [--org O] [--project P]`: the org's rules, or the rules
  naming the resolved project.
- `access rule add --principal ID --capability C [--in-project P... | --all-projects] [--only-env E | --except-env E | --only-env-name N | --except-env-name N]... [--only-folder F | --only-key K]... | [--except-folder F | --except-key K]...`:
  `--org/--project/--env` stay the shared scope flags, so the rule's axes take
  distinct names. `--in-project` is repeatable and defaults to the resolved
  project. An environment or key id is qualified `PROJECT:ID` when the rule
  names several projects; a folder applies to every project unless qualified
  the same way. One axis takes only-items or except-items, never both.
  `--all-projects` (#1446) covers every project of the org, including later
  ones: the CLI lists the org's projects and sends exactly them with
  `where.project_mode: all`; a stale list is refused with a conflict. It takes
  unqualified folders only, never `--in-project`, environment ids or keys.
- `--only-env-name` and `--except-env-name` (#1447, revision 22) select
  environments by name in every project the rule covers, including later
  ones, sent as `where.environments.names`. They do not mix with
  `--only-env`/`--except-env`, whose ids the server turns into their names.
  Against a server before revision 22 the CLI refuses them without sending.
  `access rule list` shows names as `name:N`, and a rule the upgrade disabled
  as `disabled: <reason>`.
- `access rule remove <rule>`.
- `access who-can --env E --permission C [--key K]` (#1474): "Who can...?"
  (`rule.resolve`, `manage-members@project`) for one permission in one
  environment, optionally one key id. Without `--key`, a rule limited to some
  keys answers as `excepted`, "limited by a folder or key restriction, check a
  specific key with --key" (no claim that a current key matches, #1912; the
  hint is left off when an except also removes the environment). Table
  columns: `STATE` (`can`, `excepted`, `needs_see`, `none`), `PRINCIPAL`,
  `KIND`, `VIA`; `-o json` is the response body.
- An all-projects rule (#1446) reads back with `where.project_mode: all` and
  `projects` listing the org's current projects (a project listing: that
  project only), its folder items repeated
  under each; `access rule list` shows it once as `all projects (now ...)`.
  A create sends the same shape: the org's current projects, folders repeated
  under each (owner decision R2).
- `key update <key> --folder P --confirm-widening <principal>...` confirms a
  widening move. `definitions apply --plan ID --confirm-widening <principal>...`
  confirms the plan's widening moves and its widening environment renames,
  creates and deletes (#1447).
- `env create --name N [--clone-from E] --confirm-widening <principal>...` and
  `env rename <env> --name N --confirm-widening <principal>...` (#1447)
  confirm an environment name that gives principals access through their
  rules, sent as `confirm_widening`.
- `env delete <env> --confirm-widening <principal>...` (#1447, owner decision
  2026-11-27) confirms a delete that gives principals access through rules
  that excepted the environment's name. Wire: it is sent as the
  `confirm_widening` query parameter of the DELETE.
- `env delete <env> --confirm <env-name>` (#1805, owner decision 2026-12-30) is
  required when the environment holds values or history, or when the caller
  cannot read enough to tell. It is checked by the CLI and is not sent to the
  server.

## Local repository and CI secret scanning ([secret-scanning.md](../adr/secret-scanning.md) and [api-cli-surface.md](../adr/api-cli-surface.md) amendments 2026-09-26, [#153](https://github.com/Hikyo-Org/Hikyo/issues/153))

```
hikyo scan [PATH...]                 # files and directories; default: the working directory
hikyo scan --staged                  # the index: exactly what the next commit records
hikyo scan --unstaged                # unstaged working-tree changes plus untracked, non-ignored files
hikyo scan --history                 # every blob every reachable commit introduced
hikyo scan --range A..B              # the commits of an explicit revision range
    [--config FILE] [--suppressions FILE]
    [--exclude-path GLOB]... [--exclude-rule ID]...
    [--timeout DURATION] [-o table|json|sarif]
```

The modes are mutually exclusive and a Git mode takes no paths. The verb is
client-local: no context, no session, no request. Flag names avoid the SS3
blanket-override vocabulary (`TestNoBlanketScanOverrideFlag`): every narrowing
is a named, reviewable exclusion or a per-fingerprint suppression.

`-o json` is the `hikyo.scan/v1` document: `schema`, `mode`, `ruleset`
(`snapshot`, `rules[{id, semantic_digest}]`, `excluded_rules`), `findings[]`
(`rule_id`, `rule_digest`, `path`, `line`, `commit?`, `fingerprint`,
`suppressed?` = `inline|fingerprint`), and `summary` (scanned files, bytes and
commits, finding and suppression counts, expired suppressions, per-reason skip
counts, and the budgets). It is additive-only. `-o sarif` is SARIF 2.1.0 with
`partialFingerprints["hikyo/v1"]` and no snippet or content-derived message.

`.hikyo-scan.toml` (read from the repository top level, or from `--config`):

```toml
version = 1
exclude_paths = ["vendor/**", "**/*.golden"]
exclude_rules = ["slack-bot-token"]

[[suppressions]]
fingerprint = "<64 lowercase hex>"
reason = "fixture token, not live"
expires = 2026-12-31            # optional TOML date; inclusive
```

Exit codes: `0` clean, `1` unsuppressed findings, `2` usage or configuration,
`4` refused or failed, `6` `git` unavailable.


## Bounded developer delegation (#807)

The owner-locked [developer credential ADR](../adr/developer-credentials.md)
amends the machine-only run statement above with a separate online-only path.
`compose render`, `compose sync`, file-sync and snapshot operations retain their
machine-only admission. The interactive human-session exception remains gated.

- `hikyo dev session --env E [--ttl 8h] [-o table|json]`: human session only;
  controlling-terminal consent to all current and future published keys plus
  fresh exact-intent reauthentication. Bearer output is never printed.
- `hikyo dev session list [-o table|json]`: your credential metadata only.
- `hikyo dev session revoke --id ID | --all`: terminal revocation on the selected
  trusted instance and removal of corresponding private local custody.
- `hikyo instance-config developer-credential-policy get [-o table|json]`
- `hikyo instance-config developer-credential-policy set --max-lifetime 8h`

`run` discovers origin-and-environment-bound private developer custody only when
no explicit machine credential is supplied. The developer bearer is not accepted
through machine-token channels. Missing, expired or rejected developer authority
never falls back to a human session. No developer fetch serves or saves offline
material; loader-control, inherited collision and ARG_MAX checks still apply.
