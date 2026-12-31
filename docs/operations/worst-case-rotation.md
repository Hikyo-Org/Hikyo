# Worst-case exposure rotation runbook

For [#1652](https://github.com/Hikyo-Org/Hikyo/issues/1652), implementing DEC-22 of
the [post-quantum migration ADR](../adr/post-quantum-migration.md#worst-case-amendments-2026-12-04).

> **Not executed against a deployed instance.** Commands are checked against
> `internal/cli/testdata/help.txt` and the host usage strings.
> `admin revoke-sessions` and `backup rewrap` are covered by
> `TestBreakGlassRevokeAllSessions` and `TestBackupRewrapToHybrid`. Rehearse on a
> disposable instance with synthetic credentials first.

## The assumption

**Tier A (default):** curves and RSA are broken now; ML-KEM and ML-DSA hold.
Assume an adversary recorded everything protected only by X25519, P-256 or RSA
and can read it. **Tier B:** lattices are broken too.

- Rotation is the only fix. Re-encrypting is hygiene: it protects the copy you
  still control, never the one the adversary holds.
- Nothing proves a value was not recorded. Where Hikyo holds no evidence, treat
  the value as exposed.
- A rotated value sent over the same classical channel is exposed again. Close
  the channel first (step 0).

This runbook is planned rotation. If you have evidence of an actual intrusion, run
[incident containment](./incident-containment.md) first.

## 0. Close the channels before rotating anything

| Channel | Close it by | Evidence |
| --- | --- | --- |
| Clients to Hikyo | Set the native listener to `HIKYO_TLS_PROFILE=strict` and give clients a `strict` trust entry, following [transport policy](./transport-policy.md). Move each `HikyoInstance` that is not `strict` as the [operator page](../site/src/content/docs/docs/kubernetes-operator.mdx#tls-profile-of-the-connection) describes, with its upgrade order and side effects. Strict protects confidentiality only | CLI `-vv` prints `TLS hop=cli-client ... group=X25519MLKEM768 ... evidence=observed`. The operator does not report the negotiated group, so its evidence is configuration only: the check on that page prints `strict` for every `HikyoInstance`, and every running operator pod uses the image of the release that the installed CRDs came from, or a newer one |
| Server authenticity (DEC-23) | A classical server certificate does not stop active impersonation, even under strict TLS. Serve an [ML-DSA-65 chain](../site/src/content/docs/docs/configuration.mdx) and re-establish owned clients with [ML-DSA-65 trust](../site/src/content/docs/docs/contexts.mdx) (`--tls-mode pq-ca`), or reach Hikyo over WireGuard with a pre-shared key. Pair remotes again with [pairing protocol v2](./remote-instance-pairing.md#re-pairing-protocol-v1-connections), using invitations created after the ML-DSA-65 chain is served | `hikyo context show NAME`, or your own network configuration. Browsers on public web certificates remain a residual risk |
| Proxies and ingress in front of Hikyo | Require TLS 1.3 with a hybrid group on every terminator and on the hop behind it | The terminator's own logs. Hikyo cannot observe them |
| Encrypted webhook | Move every target off protocol 1: [protocol 2 migration](./encrypted-webhook-v2-migration.md), then [protocol 3](./encrypted-webhook-v3-migration.md) for the pre-shared key layer (DEC-25) | Target registry shows `"protocol": 2` or `3` and the receiver no longer serves `/hikyo/v1/sync` |
| Backups | Switch the backup policy to hybrid recipients: [hybrid recipients](../site/src/content/docs/docs/backup-and-restore.mdx) | A scheduled archive drills with the hybrid identity |
| Provider APIs (adapters, dynamic providers, mail, federation, database) | These hops stay at `compat`. Where the provider or database offers no hybrid group, the channel stays open: record it as a residual | Provider documentation or a packet capture |
| GitHub Actions secrets | **Cannot be closed.** GitHub requires a libsodium sealed box (X25519). Every re-upload is recordable again | See [section 4](#4-github-actions-sealed-boxes) |

Do all rotation below from a client that satisfies the first two rows.

### 0.1 Where a rotated value may travel

**Rule: a hybrid (post-quantum) TLS group alone is not enough for a rotated
secret.** Deliver it out of band; sealed so that only a receiver you have
authenticated can open it (encrypted webhook protocol 2 or 3 to a hybrid
recipient key you verified out of band; under Tier B only protocol 3 counts,
through its pre-shared key); or over a hybrid connection whose server
is authenticated in a way that survives Tier A (an ML-DSA-65 private CA, a
WireGuard tunnel with a pre-shared key, or a connection paired with
[pairing protocol v2](../security/pqc/pairing-v2.md), whose mutual HMAC is bound
to the TLS exporter, DEC-13). A paired connection carries directory metadata
only, so it never delivers a value by itself. A connection paired under protocol
v1 (a classical SPKI pin and Ed25519 proofs) does not qualify:
[pair it again](./remote-instance-pairing.md#re-pairing-protocol-v1-connections).
A hybrid hop to a server with an ECDSA or RSA certificate does not
qualify: an attacker who forges the certificate terminates the connection and
reads the value. A value pushed over such a hop, or a classical one, is exposed
again to that attacker (exception E-07 in the
[exception register](../security/pqc/migration.md#prior-exposure)).

Hikyo cannot enforce this on outbound hops. The
[hop table](../security/pqc/profiles.md#hop-starting-profiles) starts every one
below at `compat`, strict is not selectable for them, and no negotiated group has
been qualified with a real provider
([external compatibility](../security/pqc/external-compatibility.md)). Treat each
as classical unless you hold your own capture of the real path, including any
proxy. A capture showing a hybrid group speaks to recorded traffic only; it does
not meet the rule above.

| Hop that would carry the rotated value | Status | What to do |
| --- | --- | --- |
| `github-actions` adapter | Payload is an X25519 sealed box whatever TLS negotiates. No compliant path exists, including pasting into GitHub's web UI | Do not put the value back in GitHub. If you must, record it as exposed again ([section 4](#4-github-actions-sealed-boxes)) |
| `gitlab`, `forgejo`, `vault-kv` adapters | Peer group depends on the server build; unqualified. Server authenticity depends on its certificate | Reach your server through a WireGuard tunnel with a pre-shared key, or deliver out of band. An observed group alone does not qualify |
| `aws-secrets-manager` adapter, including STS for its credentials | AWS documents hybrid groups for some non-FIPS endpoints only; not observed by Hikyo. Server authenticity rests on its certificate | No path to the provider survives an active Tier A attacker. An observed hybrid group only stops later decryption of recorded traffic. Deliver out of band if the provider offers it; otherwise record the value as exposed again (E-07) |
| `cloudflare` adapter | Unknown group. Server authenticity rests on its certificate | As for `aws-secrets-manager` |
| Encrypted webhook, protocol 2 | The payload is sealed to the receiver's hybrid recipient key, so the value stays confidential even if the TLS leg is forged. Tier A only: no Tier B claim (E-24) | Allowed if you verified that key out of band. Protocol 1 is not |
| Encrypted webhook, protocol 3 | An outer layer under the pre-shared key keeps the value confidential even if the TLS leg is forged, including under Tier B when that key was delivered as DEC-21 requires | Allowed if you verified the recipient key out of band. A Tier B claim also needs that delivery of the pre-shared key |
| Mail relay (invitations, resets, notices carrying tokens) | Unqualified, and later relay hops are outside your control | Hand one-time tokens over out of band |
| PostgreSQL (dynamic providers and rotations) and other issuer APIs | Server-controlled; unqualified | Change the credential on the issuer's own host, or reach it through a WireGuard tunnel with a pre-shared key |

**Publishing pushes to adapters.** Before you publish rotated values, pause every
target you have not cleared, and resume only a cleared one:

```sh
hikyo adapter target pause TARGET
hikyo adapter target resume TARGET
```

Out of band means a path that never relies on classical public-key cryptography:
hand-carried media, console access on the target host, or a WireGuard tunnel with
a pre-shared key.

## 1. Secrets in X25519 `age` backups

**Identify.** Every archive written to an `age1...` recipient (not `age1pq1...`),
every pre-upgrade export, and every copy of those, including off-site and
deleted-but-retained copies. Upgrade receipts with an `age-x25519-sha256:`
fingerprint mark classical exports.

What an archive gives away: the metadata and the envelope ciphertext. Reading a
stored value also needs the matching root key. So:

- Root key never crossed a classical channel and was never in the same custody:
  stored values stay protected by symmetric encryption. Metadata (names, topology,
  accounts, audit trail) is disclosed.
- Root key may have crossed a classical channel, or you cannot show it did not:
  treat every value, credential and private key in the archive as disclosed.

**Passphrase archives.** An archive sealed only with an scrypt passphrase uses no
public key. It survives Tier A and Tier B, subject to the passphrase's entropy
and to the channel the passphrase itself travelled over. An archive written to
hybrid recipients survives Tier A only: it falls under Tier B.

**Rotate.** For every secret that existed when any exposed archive was taken, go
through [section 7](#7-rotate-the-values-themselves).

**Hygiene (not remediation).** Re-encrypt retained archives so the copies you
keep stop depending on X25519, and destroy classical copies wherever retention
allows (E-10). Do not rewrap a passphrase-only archive unless its passphrase is
weak or exposed: moving it to hybrid recipients gives up Tier B survival.

The first two commands need no server. A release up to and including 1.2.0 asks for
`HIKYO_DB` there: put `HIKYO_DB=sqlite:unused.db` in front of each of these two only. The
drill records its result in the live instance, so run it with the server's own settings.

```sh
hikyo backup keygen --hybrid --output-file /secure-custody/hikyo-backup-identity-pq
hikyo backup rewrap --from ARCHIVE --identity-file OLD_IDENTITY_FILE \
  --recipient age1pq1... --out DIR
hikyo restore drill --from DIR/NAME-hybrid.age --identity-file /secure-custody/hikyo-backup-identity-pq \
  --root-key-file ROOT_KEY_FILE --principal PRINCIPAL --project ORG/PROJECT \
  --target-sqlite NEW_EMPTY_FILE
```

If `rewrap` reports an error after it printed or created `DIR/NAME-hybrid.age`
(for example, the directory sync failed), a retry refuses to overwrite it. Drill
that file as above, or delete it and retry. Keep the original archive either way.

`rewrap` leaves the original in place. After the drill passes, delete the
original and its other copies yourself. The new file has a new digest, carries no
upgrade receipt, and is not pruned by scheduled retention: delete it when the
original would have expired. A PostgreSQL archive drills against
`--target-postgres-dsn-file`.

## 2. Values that crossed classical TLS

**Identify.** Hikyo does not record the negotiated group per request (the only
observation is a server debug log line and the CLI `-vv` line), so past traffic
cannot be sorted into hybrid and classical afterwards. A hop is closed only while
it has both:

- hybrid confidentiality (strict TLS, or WireGuard with a pre-shared key), and
- server authentication that survives Tier A: DEC-23 ML-DSA-65 trust or
  WireGuard with a pre-shared key, or for a paired remote the DEC-13 mutual HMAC
  of pairing protocol v2.

**Under Tier B** hybrid protections are worthless, ML-DSA-65 server
authentication included. Only a hop protected by a pre-shared key that was
delivered out of band, as DEC-21 requires, closes the window: WireGuard with a
pre-shared key, and encrypted webhook protocol 3. Everything else stays exposed
([E-24](../security/pqc/migration.md)). [Pairing protocol v2](../security/pqc/pairing-v2.md)
does not close a hop under Tier B: its pairing code authenticates the connection
but encrypts nothing, so values crossing a paired-remote connection stay exposed
(E-01, E-24). It keeps only the pairing code and the key derived from it
authenticated, and only when both DEC-21 delivery conditions hold.

Strict TLS with a classical certificate does not close a hop: an attacker who
forges the certificate terminates the connection and reads the traffic. Unless
you can show a hop was closed for the whole period, every value entered,
revealed, exported, imported or delivered before every hop was closed is exposed.

Use the audit trail to order the work, not to exclude anything:

```sh
hikyo audit query --org ORG --operation 'disclosure.*' --to CLOSED_SINCE -o json
hikyo audit query --org ORG --operation 'personal_value.*' --to CLOSED_SINCE -o json
hikyo audit query --org ORG --operation 'identity.delivery_fetched' --to CLOSED_SINCE -o json
hikyo audit query --org ORG --operation 'adapter.*' --to CLOSED_SINCE -o json
```

`CLOSED_SINCE` is the RFC3339 time from which every hop had both properties. If a
hop still lacks one, such as a browser on a classical certificate, the window has
not ended: leave out `--to`. Follow `next_after_seq` until `exhausted`.
Writes crossed the same channel. The key inventory
(`hikyo values list --env ENV` per environment) lists only keys that are set now,
so it is not an upper bound: a key cleared from Hikyo is absent from it but may
still be valid at its issuer. Add the cleared keys from the audit trail:

```sh
hikyo audit query --org ORG --operation 'value.*' --to CLOSED_SINCE -o json
```

The audit retention window is shorter than a recording adversary's memory, so
record any key that appears in neither source as residual exposure.

**Also exposed on the same hop.** Passwords, TOTP seeds, recovery codes, bearer
tokens, adapter and provider admin credentials you typed in, imported SSH CA or
PKI private keys, and generated private keys or data keys the server returned.

**Rotate.** Sections 5, 6 and 7.

## 3. Values delivered through encrypted webhook protocol 1

**Identify.** In the file named by `HIKYO_ENCRYPTED_WEBHOOK_FILE`, every target
without `"protocol": 2` or `"protocol": 3` speaks protocol 1. Include protocol 2
and 3 targets that were once protocol 1. `hikyo adapter list` and `hikyo adapter show ADAPTER` give the
keys each target delivered; `hikyo audit query --org ORG --operation 'adapter.*'`
gives the history.

**Rotate.** Move the target to protocol 2 or 3 first, then rotate every value it ever
delivered ([section 7](#7-rotate-the-values-themselves)), then
`hikyo adapter sync --target TARGET` (protocol 2 and 3 targets only, see
[0.1](#01-where-a-rotated-value-may-travel)). Replace the namespace binding credential
too: it was in the same protocol 1 payloads. Change receiver and sender keys as
the migration guide describes.

## 4. GitHub Actions sealed boxes

Exception E-06: delivery to GitHub is unchanged, so values already delivered are
rotation targets.

**Identify.** Every `github-actions` adapter, its targets and their keys:

```sh
hikyo adapter list -o json
hikyo adapter target list --adapter ADAPTER
hikyo adapter target show TARGET
```

Include secrets uploaded to GitHub by hand or by other tooling, and removed
targets: the upload was recorded when it happened.

**Rotate.** Pause each target, replace each value at its issuer, and publish.
Replace the adapter PAT at GitHub and set it with
`hikyo adapter credential set --adapter ADAPTER --value-file PRIVATE_FILE`.
Resume a target only after deciding that its values may be exposed again.

**The re-upload is recorded again.** For anything high-value, stop storing it in
GitHub: use short-lived credentials through GitHub OIDC federation (at the cloud
provider, or at Hikyo with `hikyo sa binding create`), and
`hikyo adapter target remove TARGET`. Note that under Tier A a GitHub OIDC token
(RSA) is itself forgeable by an active attacker; scope what a binding can read.
Short-lived values that GitHub must hold should be rotated on a schedule short
enough that a delayed decryption is worthless.

## 5. Sessions and bearer tokens

### 5.1 Human sessions and developer credentials

On the server host:

```sh
hikyo admin revoke-sessions --confirm
```

It ends every browser, CLI and workspace session and every developer credential
on the instance in one transaction, and records
`auth.instance_sessions_revoked`. It is not a lockdown: passwords and factors
are unchanged, so rotate them (5.3) right after people sign in again. It does not
revoke one-time invitations or establishment authorities. Those are bearer
tokens that were mailed over the classical hop, so revoke them too:

```sh
hikyo access invitation list --org ORG -o json
hikyo access invitation revoke ID --org ORG
hikyo remote-invite list -o json
hikyo remote-invite revoke --id ID
```

Re-send invitations only after step 0. Re-issue any unconsumed reset authority
out of band ([0.1](#01-where-a-rotated-value-may-travel)). For one person, use
`hikyo admin reset-credential --principal ID`. For instance admins, prefer it over
waiting for 5.3: after `revoke-sessions`, anyone holding a recorded password and
TOTP seed can sign in, and change the password, before the owner rotates them.

Run it again after step 0 is complete if any session was created in between.
Run it after upgrading to shortened lifetimes too: existing sessions keep the
absolute expiry they were created with.

### 5.2 Machine, SCIM and remote credentials

These are not sessions and are not touched by `revoke-sessions`.

```sh
hikyo sa list -o json
hikyo sa credential list --sa SA -o json
hikyo sa credential rotate --sa SA --id CREDENTIAL --output-file PRIVATE_FILE
hikyo scim binding list
hikyo scim credential mint BINDING --output-file PRIVATE_FILE
hikyo scim credential revoke BINDING CREDENTIAL
hikyo remote-credential list
hikyo remote-credential create --label PEER --output-file PRIVATE_FILE
hikyo remote-credential revoke --id CONNECTION
hikyo remote-invite list
hikyo remote-invite revoke --id INVITATION
```

`sa credential rotate` revokes the predecessor as soon as the replacement is
delivered, without waiting for adoption. For a workload that cannot take that,
mint, deploy, test, then revoke.

To put a deadline on every machine credential at once, lower the instance
ceiling. The first call lists what would be clamped; `--confirm` applies it:

```sh
hikyo instance-config credential-policy get
hikyo instance-config credential-policy set --max-lifetime 72h --allow-indefinite false
hikyo instance-config credential-policy set --max-lifetime 72h --allow-indefinite false --confirm
```

Clamping shortens, it does not revoke: a recorded token works until the new
expiry. Raising the ceiling later does not extend clamped credentials.

### 5.3 Passwords, TOTP seeds, recovery codes and passkeys

Each person, from a client that satisfies step 0:

1. `hikyo account password change`.
2. Re-enrol TOTP. Existing seeds were enrolled over classical TLS, so a recorded
   seed generates valid codes forever. Remove the authenticator under
   **Account & security** in the web app, reached over the DEC-23 channel (it asks
   for the password; the CLI has no removal verb), then
   `hikyo account factor enrol-totp --output-file ./hikyo-otpauth-uri` and
   `hikyo account factor confirm-totp`. Delete the file afterwards. Enrol the new
   seed only over WireGuard with a pre-shared key or a client that pins a
   post-quantum private CA.
3. `hikyo account recovery-codes regenerate --output-file PRIVATE_FILE`.
4. Passkeys are signature keys; no secret crossed the wire, but ES256 is forgeable
   under Tier A. DEC-24 covers what a passkey alone may authorize.

## 6. Root key and Hikyo-held keys

**Identify.** The root key is exposed if it, or a file containing it, ever
travelled over classical TLS, SSH with a classical key exchange, a classical VPN,
a secret store reached over those, or sat in an X25519-encrypted file. Upgrade
operator custody vaults and manual transfers count.

**Rotate.** Follow [encryption custody](./incident-containment.md#7-encryption-custody-only-when-key-material-may-be-exposed)
in order: root key, master key, data keys with re-encryption, then token and
scanning keys. Generate and move the new
root only over channels from step 0. Then take a fresh hybrid backup and drill it.

A new root does nothing for copies already held: an old archive still opens with
the old root. If the old root was exposed together with any archive, every value
in that archive is disclosed.

Replace other keys the same adversary could have recorded or can now forge:
transit keys (`hikyo transit key rotate`, or `compromise`), SSH CAs
(`hikyo ssh-ca rotate`), PKI issuers (`hikyo pki issuer rotate`). Rotating a
classical asymmetric key to another classical key does not survive Tier A,
because its private key is recoverable from the public key. Rotate those toward
ML-DSA or hybrid keys where the surface offers them (PKI issuers under the
offline ML-DSA root, DEC-19); record the rest, such as SSH CAs until E-02 closes,
as residual. Symmetric transit keys rotate normally.

## 7. Rotate the values themselves

Envelope rotation changes no value. For each exposed secret:

1. Replace it at its issuer and revoke the old one there. Editing it in Hikyo
   invalidates nothing upstream. Order and verification per credential type are in
   [replace upstream secrets](./incident-containment.md#5-replace-upstream-secrets).
2. Store the new value over a closed channel
   (`hikyo values set KEY --env ENV --value-file PRIVATE_FILE`) and publish it,
   with uncleared adapter targets paused. Every onward delivery follows
   [0.1](#01-where-a-rotated-value-may-travel).
3. Where a schedule exists, `hikyo rotation run-now ROTATION --env ENV --confirm-destructive`.
   For dynamic leases, `hikyo lease revoke LEASE --env ENV` and wait for a terminal
   state.
4. Redeploy consumers and confirm adoption
   ([consumer adoption](./incident-containment.md#6-consumer-adoption)).

### 7.1 Instance-level provider credentials

Steps 1 to 4 do not reach these, yet they crossed classical hops. Rotate each at
its issuer, then update Hikyo:

| Credential | Inventory | Rotate in Hikyo |
| --- | --- | --- |
| SMTP password | I16 | Before adoption: `HIKYO_MAIL_PASSWORD_FILE`, then restart. After adoption the managed snapshot owns it: set the managed `HIKYO_MAIL_PASSWORD` value, publish the revision, then `hikyo instance-config apply --revision R --expected-generation G`, where R is the published revision and G the current generation from `hikyo instance-config status` ([managed configuration](../site/src/content/docs/docs/managed-configuration.mdx)) |
| OIDC client secrets and lifecycle secrets | I17 | `hikyo instance-config provider update NAME --kind oidc --client-secret-file PATH` (and `--lifecycle-secret-file PATH`) |
| OAuth2 client secrets | I17 | `hikyo instance-config oauth2-provider update SLUG --client-secret-file PATH` |
| PostgreSQL datastore credential | I12 | Change the role password, update the DSN, restart |
| Vault and Kubernetes import tokens | I28, I30 | Revoke at the source, re-import with a new token |
| SOPS files encrypted to age X25519 | I28 | Treat every value in them as exposed wherever the files live (for example in Git). Rotate the values, then re-encrypt the files to a hybrid recipient |

A credential still used over a hop that does not meet
[0.1](#01-where-a-rotated-value-may-travel) stays exposed after
rotation. Record it as residual. SAML service provider signing keys are classical by design:
rotating one to another classical key does not survive Tier A, so record SAML
federation as residual rather than rotating it for this purpose.

Data that cannot be rotated (personal data, historical secrets that protect old
ciphertext) stays disclosed. Record it as residual.

## 8. Record the outcome

For each exposed item keep: what it was, the channel, when the channel was closed,
when the replacement was published, when the old value was revoked at its issuer,
and any consumer not confirmed. Report anything you could not rotate or verify as
open. Never write secret values into that record.
