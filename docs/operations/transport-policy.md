# Post-quantum key-exchange policy for controlled hops (#1127)

Status: **implemented on this branch.** The owner authorized merge to `dev` on
2026-11-04 once required checks and reviews are green, which is the maintainer
security approval for this change, and accepted publication in the next nightly.
It is operative only after it merges and a build containing it is deployed and
applied. The stale-node fence (DEC-10) is not part of that authorization: the
owner amended DEC-10 so strict is per-process (see
[Strict is a per-process property](#strict-is-a-per-process-property-until-a-fence-exists)),
and the fence stays #1127 work. The
[decision register](../adr/post-quantum-migration.md#decision-register) (DEC-05,
DEC-06, DEC-10) carries the decisions, and the DEC-10 amendment and E-22 are
registered in #1155. The [handoff](../handoff/1127-transport-policy.md) records
evidence, the hop capability matrix and the remaining work.

## What strict does and does not claim

Strict is **handshake confidentiality only**. It makes a recording adversary who
stores the key exchange today unable to decrypt the session later with a quantum
computer, on the hops named below.

Strict says **nothing about who the peer is.** Certificate authentication is
reported separately. A hybrid group with a classical certificate is never
post-quantum authentication, and no output says otherwise. Pin-based clients
replace chain and hostname checks with a leaf public-key pin and get no
authenticity claim. Since #1654 strict CLI entries also refuse a pin on a
classical key; see [owned-client authentication](#owned-client-authentication-1654).

Strict also does not cover a proxy or ingress terminator in front of Hikyo, the
database, provider adapters, mail, federation or the update check. Those
stay at `compat` (see the matrix in the handoff).

No setting selects the TLS profile that an instance uses for its outgoing pairing
requests. Redemption and directory requests of
[pairing v2](../security/pqc/pairing-v2.md#channel-requirement) always use the strict
profile. v1 connections, static remote credentials, the identity probe and the TLS
connection to an egress proxy stay at `compat`. Pairing v2 is not yet qualified, so do
not call pairing PQ-protected.

## Install default (DEC-05 amended, 2026-12-04)

| Install | Default | Persisted as |
| --- | --- | --- |
| New: initialized by a build with this change | `strict` | `instance_identity.tls_default_profile`, written only by fresh initialization, which proves the datastore is empty |
| Existing: any datastore that ran migration 00101 without being freshly initialized | `compat` | the column default |

- Nothing is inferred at boot. An unset `HIKYO_TLS_PROFILE` takes the persisted
  default, and only on a listener with a certificate. This holds for the
  environment before adoption and for an absent managed value after it. A
  plaintext listener (loopback or trusted proxy) has no profile; if such a new
  install adopts managed configuration, the seed records no profile (adoption
  also records the current configuration migration, so a later upgrade does not
  write `compat` into it). Adding a certificate then yields `strict`.
- A new install that adopts while holding a certificate records `strict`
  explicitly. A node without a certificate pair can then neither join nor drop
  its certificate while `strict` is applied: it refuses with `the managed
  configuration selects strict, but this node has no TLS certificate pair`. Give
  that node a certificate pair.
- A `compat` TLS listener logs a warning at each activation. From 2027-06-02
  UTC (`tlspolicy.CompatDegradedAfter`) `hikyo doctor` reports
  `listener-tls-profile` with severity `warn` and a `Degraded:` message. The
  date is fixed until a first release exists, then moves to that release plus
  180 days. Nothing is refused.
- Selecting `compat` below `strict` is audited as
  `transport.tls_profile_downgraded`: `source=managed_apply` with the deciding
  principal (judged on effective profiles, so removing the key counts where the
  install default is `compat`, or where `strict` is in effect and an Apply
  without the key may remove a node's certificate, including by removing or introducing the node document), or `source=environment` (system actor) at each boot of an
  unadopted new install whose environment selects it. `cause` says what is
  known: `profile_selected` (the effective profile becomes or is selected
  `compat`), `certificate_removed` (a declared node loses its certificate while
  the key is absent) or `certificate_unproven` (the key is absent and the
  certificate cannot be proven kept: the node document was removed or introduced,
  or the previous policy could not be read and the candidate's effective profile
  is not `compat`).
  Host-authority recovery (`hikyo admin config recover`, E-21) follows the same
  rules with `source=host_recovery`, the `break-glass` actor and the `cli`
  origin, in the transaction that selects the revision. When the current revision
  cannot be read, recovery to a `compat` revision is recorded as a downgrade even
  if the profile was already `compat`. A deployment restore and a repair boot
  that run an older `compat` snapshot do not emit it.
- CLI trust entries: a new `https` entry is written `strict`
  (`--tls-profile compat` is the downgrade). An established entry, and a second
  name for an established origin, keeps what it records. The downgrade is local
  to the client and is not in the server audit trail.
- Operator: `HikyoInstance` has an optional `spec.tlsProfile`. Manifests for new
  instances set `strict`. An absent value is `compat`, so stored instances do not
  change; the CRD has no schema default, because the API server would apply it to
  stored objects too. A `compat` instance logs one warning per operator process,
  when a `HikyoSecret` that uses it is first reconciled.
  The choice is local to the cluster and is not in the server audit trail.

## The two profiles

| | `compat` (existing installs) | `strict` (new installs) |
| --- | --- | --- |
| TLS versions | 1.2 and 1.3, exactly as before | 1.3 only |
| Groups | Go's defaults, exactly as before | exactly `X25519MLKEM768` |
| Session tickets and resumption | unchanged | off |
| Classical-only or TLS 1.2 peer | served | refused during the handshake, before any request byte or credential |
| Claim | none | handshake confidentiality on this hop |

`compat` is the behavior existing installs keep. An upgrade records `compat` explicitly (migration 6) and never raises
the floor silently. Strict does not depend on `GODEBUG` or Go's defaults: it sets
the version bounds and the group list explicitly, so `GODEBUG=tlsmlkem=0` or a
toolchain change cannot widen what a strict hop accepts.

## Native listener

Setting: `HIKYO_TLS_PROFILE` = `compat` or `strict`. The value is matched
exactly; `Strict`, ` strict` or anything else is refused. The environment value
is only a bootstrap seed. It is validated when it seeds a first adoption and at
managed validation. Once an installation has adopted managed configuration the
environment value is not read for policy, so a stale or invalid value does not
stop startup; Hikyo logs a warning (`HIKYO_TLS_PROFILE in the environment is
ignored`) when it differs from the adopted profile, without echoing it.

Precedence: **managed > bootstrap > persisted install default.** The environment variable
only seeds the managed configuration at first adoption. After adoption, the
adopted managed value decides, and a process environment value, `GODEBUG` or a
per-request flag cannot relax it. Changing it is a managed change: edit the key
in the configuration project, publish and Apply, with the usual fresh
authentication and audit. Host-authority recovery can select an older published
revision, including one below strict (registered as E-21 in the migration
policy; not redesigned here).

Strict needs a TLS certificate pair. Selecting it on a listener that would serve
plaintext (trusted-proxy mode or loopback development) is refused at startup and
at managed Apply. The check reads the owner profile being applied together with
the node document's certificate, so a node document that drops the certificate is
refused while the applied profile is strict, and one Apply can downgrade to
`compat` and drop the certificate. Parser-only validation does not know a node's
certificate and accepts the value; the refusal happens when a node applies it.

Applying a profile change closes existing public connections even if the
certificate is unchanged, so a classical keep-alive cannot outlive strict. The
upgrade maintenance listener uses the same certificate and profile.

## Owned-client authentication (#1654)

DEC-23 (owner-confirmed 2026-12-05; the
[#1654 review additions](../adr/post-quantum-migration.md#review-derived-choices-from-1654-confirmed-2026-12-30)
confirmed by the owner on 2026-12-30). Operator guide:
[post-quantum server authentication](../site/src/content/docs/docs/configuration.mdx).

| Client trust | Strict | Compat |
| --- | --- | --- |
| CLI `pq-ca` (ML-DSA-65 roots) | requires a pure ML-DSA-65 chain | same |
| CLI `spki`, ML-DSA-65 leaf key | accepted | accepted |
| CLI `spki`, classical leaf key | refused before any request | served; `degraded` warning per command |
| CLI `system-ca`, classical server chain | served; `degraded` warning per command (E-20 exception) | served |
| Operator, `caBundle` of only ML-DSA-65 roots | requires a pure ML-DSA-65 chain | same |
| Operator, purely classical `caBundle` or system roots | unchanged, classical; `degraded` logged once per instance (E-20 exception) | same |
| Operator, mixed ML-DSA and classical bundle, or a non-certificate PEM block | refused | refused |

- The listener selects between its two chains per ClientHello. Adding or removing
  the ML-DSA pair closes existing connections.
- Client-side degraded state starts immediately, has no 180-day delay, and is not
  in the server audit trail, like the client profile downgrade.
- Remotes paired under protocol v1, and remotes added with a static credential,
  keep their classical pins. A listener that serves the ML-DSA chain for the name
  such a peer dials breaks that pin.
- Pairing protocol v2 (DEC-13) authenticates later connections with the pairing
  key. Redemption still checks the invitation's pin, and the invitation pins the
  chain the origin serves to Hikyo's own pairing client: the ML-DSA chain when it
  covers the origin name. An invitation created before that chain was added fails
  to redeem; create a new one.

## Reverse proxy in front of Hikyo

The proxy is a separate hop that Hikyo cannot enforce or observe. The reference
`deploy/mcp/nginx.conf`:

- client leg: `ssl_protocols TLSv1.3` and `ssl_ecdh_curve X25519MLKEM768`.
  This needs nginx built against **OpenSSL 3.5 or newer**. A client without
  ML-KEM is refused. The commented `X25519MLKEM768:X25519` line is the compat
  opt-in for such clients; their bearer tokens then cross a classical exchange.
- backend leg: TLS 1.3, `proxy_ssl_conf_command Groups X25519MLKEM768`,
  certificate verified against the supplied backend CA with the name `hikyo`.
  The CA file must hold the full chain: the trusted root and every intermediate
  (`proxy_ssl_verify_depth 4`).
  Hikyo runs it with `HIKYO_TLS_PROFILE=strict`.

If you run your own proxy and cannot give the backend TLS, keep the backend on a
loopback address reachable only from the proxy on the same host. A plaintext
backend on a shared network is outside the claim.

Do not let the proxy or a CDN compress `/api/v1` responses (`gzip`, `brotli` or
`zstd`). They can hold secrets beside text another user wrote, and the length of the
compressed body can then leak the secret even under TLS. Hikyo itself compresses the
few large responses that hold no secret.

## Clients that call Hikyo

- **CLI.** The trust entry or provisioned bundle carries `"tls_profile":
  "strict"`. It is applied on top of the entry's trust mode (`system-ca` or
  `spki`; `pq-ca` since #1654) and never replaces it. Changing an established entry's profile needs
  deliberate re-establishment, like a changed pin. For a new entry, `--tls-profile`
  on `hikyo login` and `hikyo context create` selects the profile. A CLI release since the system-CA
  trust change (the nightlies from 2026-10-19 and `v1.0.0`) decodes the trust
  store with unknown fields disallowed, so it refuses the store rather than
  reading a strict entry as `compat`. **Earlier CLI builds decode with
  `json.Unmarshal`, which silently drops the field: a strict entry then
  behaves as a `compat` entry.** Do not rely on `tls_profile` for a CLI older
  than that change. A local-socket entry cannot be strict because it is
  not a TLS connection. With `HTTPS_PROXY` naming an `https://` proxy the proxy
  leg shares the policy, so strict also refuses a classical-only proxy.
- **Operator client.** `client.NewClient(..., client.WithTLSProfile(...))`
  enforces the profile with the instance's CA bundle or system roots unchanged.
  The value comes from `spec.tlsProfile` of the `HikyoInstance`. The spec is
  immutable, so a change needs a new object. An operator older than the field
  ignores it and connects as `compat`, and an older CRD does not store it:
  upgrade both first.
- **MCP.** Hikyo serves MCP on the native listener, so MCP callers are covered
  by listener strictness. Hikyo contains no outbound MCP client.

## Strict is a per-process property until a fence exists

Strict is enforced by each process on its own listener. Hikyo does not yet fence
a node whose active configuration generation is below the desired one. #1155
amends DEC-10 so that strict is per-process and registers the gap as E-22; the
fence itself is not built and stays #1127 work (its criterion is HOLD). Until it
exists:

- A stale node keeps admitting credentials and data on the listener at the
  profile it last activated, including `compat`. Node status shows it as
  `pending`, but that state is derived from generation and revision data
  (`internal/service/self_config_status.go`), not from the node reporting what it
  enforces. A silent node is `pending` or `unknown` for the same reason. It is
  not a "not enforcing" report and it does not stop the node serving.
- **No fleet-wide claim can be made**, however many nodes are strict. A claim is
  only about one node, at one activated generation, on its own listener.
- Repair and recovery boots run the previous completed configuration snapshot
  (`ResolveRepairRuntimeBundle`) and host-authority recovery can select an older
  published revision (E-21). Those graphs use that snapshot's profile, which can
  be `compat` while a newer revision adopted strict. A joining node that is
  missing from the node document keeps the adopted profile and refuses to boot
  when it cannot serve it (no certificate); it does not fall back to `compat`.

## Evidence: configured, test and observed are different things

| Class | Where | Meaning |
| --- | --- | --- |
| Configured support | server log `native listener TLS policy ... evidence=configured` at each generation; `tls_profile` in the CLI trust entry; `spec.tlsProfile` of a `HikyoInstance` for the operator | What the hop is set to enforce. Not proof any connection used it |
| Test negotiation | `go test` evidence in the PR and handoff | A handshake in an isolated fixture. Not production |
| Observed negotiation | server debug log `native listener TLS negotiation ... evidence=observed`; CLI `-vv` line `TLS hop=cli-client profile=... version=... group=... evidence=observed` | A handshake that reached verification in this process, which runs before the handshake finishes, so it may still fail afterwards. Recorded with TLS version and `ConnectionState.CurveID` mapped to closed names. An unmapped or missing group is `unknown`, never inferred |

Observation is of this process's own connection. It is never used to infer the
group of a proxy, ingress or other terminator in front of or behind it. No peer
address, certificate, header, path or secret is logged. A metrics series for
negotiations is not added: the metric registry is pinned by the locked ops-spec
ADR and needs its own amendment (see remaining work).

## Rollout and rollback

1. Inventory the hops. Only the native listener and owned clients calling Hikyo
   can be strict; confirm every client of the listener is on a build whose TLS
   stack offers `X25519MLKEM768` (Go 1.24 and later does by default). A
   browser or tool that does not will be refused.
2. On an existing install keep `compat` while you inventory. Verify the new binary on every node. The offline upgrade gate
   runs migration 6, which writes `HIKYO_TLS_PROFILE=compat` into a new desired
   configuration revision; a binary older than this change refuses that revision
   because it does not know the key, as it does for earlier migrated keys. Binary
   rollback therefore uses the upgrade's backup restore, not an in-place downgrade.
3. Publish and Apply `HIKYO_TLS_PROFILE=strict` through managed configuration
   only after step 1 and 2. Watch node status until every node reports the new
   generation as active.
4. **A node still behind the desired generation keeps serving at its old
   profile and is only reported as pending.** Hikyo does not yet fence it. Do not
   treat the listener as strict until every node is active, and do not rely on
   strict for a node you cannot see.
5. Verify from a client with `-vv` that the observed line shows `tls1.3` and
   `x25519mlkem768`, and from a classical-only client that the connection is
   refused.
6. Roll back by publishing `compat` and applying it. Do not run an older binary
   that ignores the key: managed validation refuses an unknown key, which is the
   intended fail-closed behavior. Rollback is a downgrade of a security
   property and is audited as a managed change.

## Refusals and what they mean

| Message contains | Cause |
| --- | --- |
| `the strict TLS profile refuses a classical SPKI pin` | CLI strict entry or inspection met a classical leaf key. Serve the ML-DSA-65 chain and re-establish, or downgrade to `compat` deliberately |
| `server is not authenticated by an ML-DSA-65 chain` | `pq-ca` or operator ML-DSA trust met a chain containing a classical or weaker key or signature |
| `post-quantum TLS pair requires an ML-DSA-65 leaf` | `HIKYO_TLS_PQ_*` holds a classical or non-ML-DSA-65 certificate |
| `HIKYO_TLS_PROFILE: profile must be compat or strict` | Unknown or mis-cased value |
| `strict ... requires a TLS certificate pair` | Strict selected in the environment where the listener would serve plaintext |
| `nodes disagree only on HIKYO_TLS_PROFILE` | HA adoption where the nodes seed different profiles: they select different values, or only some nodes of a new install have a certificate pair. Set the same `HIKYO_TLS_PROFILE` explicitly on every node (`compat` if any node serves plaintext), or, if no node sets it, give every node a certificate pair, then restart the nodes |
| `the managed configuration selects strict, but this node has no TLS certificate pair` | An adopted or applied `strict` on a node without a certificate pair, including an HA node joining. Give the node a certificate pair |
| `tls: no key exchanges supported by both client and server` | A classical-only peer met a strict hop |
| `tls: client offered only unsupported versions` | A TLS 1.2 only peer met a strict hop |
| `... does not match the pin recorded` | The SPKI pin check, unchanged and still enforced under strict |
