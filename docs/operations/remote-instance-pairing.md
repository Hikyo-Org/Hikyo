# Pair remote instances with a pairing code

This describes [pairing protocol v2](../security/pqc/pairing-v2.md). The
[pairing ADR](../adr/remote-instance-pairing.md) records the original profile.

Pairing connects a viewing instance to a serving instance's directory. Each
operator needs `instance-config` on their own instance. A successful pairing
reveals directory metadata. Workspace access still requires human
authentication and origin consent on the serving instance.

The current browser and CLI flows use a local Hikyo server. Running the bundled
server with SQLite on a MacBook is supported by this deployment model; a
standalone client app is not required. Dedicated desktop and mobile clients
are future work. The invitation format and remote exchange are separate from
the local instance's storage and can be reused by those clients.

## Requirements

- Both instances must run a release with protocol v2.
- The requesting instance must reach the serving instance over TLS 1.3 with
  `X25519MLKEM768`, and that TLS connection must **end on the serving Hikyo
  listener**. A reverse proxy or load balancer that terminates TLS in front of the
  serving instance, or an egress proxy that intercepts TLS, breaks both pairing
  and later directory fetches. A proxy that re-encrypts to Hikyo with the strict
  profile also spends the invitation on the refused attempt. TCP (layer 4)
  passthrough and an HTTPS `CONNECT` egress proxy work; see
  [Remote pairing behind a proxy](../site/src/content/docs/docs/self-hosting.mdx).

## Browser flow

1. On the viewing instance, open **Remotes** and choose **Pair a remote**, then
   **Generate pairing code**. Keep that page open. Preparation does not contact the
   serving instance.
2. Share only the pairing code with the serving administrator outside Hikyo. Use a
   channel appropriate for granting this access. Never share the private local
   continuation.
3. On the serving instance, its administrator opens **Remotes** and creates an
   invitation using that code, a peer label, and expiry settings. Check the
   read-only **Connects to** address. Hikyo uses its configured public origin
   and resolves the certificate fingerprint automatically.
4. The administrator returns the invitation text or its QR encoding. In the
   original viewing page, choose **Scan QR with camera**, select a saved image
   under **Import QR image**, or paste the invitation text. Enter a remote name
   and review the destination, fingerprint, and expiry. Choose **Connect remote**.
   Confirm that the connected card shows the intended identity and directory.

Camera scanning requires a secure browser context, normally HTTPS, and camera
permission. If permission is refused or a camera is unavailable, use image
import or pasted text. **Stop camera** cancels scanning, and hiding or closing
the page also stops the camera. PNG and JPEG images stay in the browser; they
are never uploaded. Input images are limited to 8 MB and 16 million pixels.
Scanning or importing an invitation fills the form without redeeming it;
the connection starts only after **Connect remote**.

The code is 14 groups of 4 characters, generated from 256 random bits. Case,
spaces and hyphens do not matter, and `O`, `I` and `L` are read as `0` and `1`. A
checksum catches typing errors. Custom passwords and word phrases are not
accepted. A code opens one invitation, and an invitation admits exactly one
redemption attempt.

The code and invitation are separate artifacts. The invitation contains the
approved origin and fingerprint, so its authenticity matters. Hikyo verifies
that fingerprint before sending any pairing HTTP request. QR is an alternative
encoding of the invitation, with the same trust requirements.

## Automatic connection details

Configure the serving instance's public HTTPS address once in instance settings
using `HIKYO_EXTERNAL_ORIGIN`, for example `https://serving.example.com`. A
container's internal listening address or a listen-derived development default
does not establish the public address. Invitation forms and CLI create commands
do not accept a separate origin or fingerprint.

Hikyo verifies the configured public endpoint's certificate chain and hostname
over a bounded TLS connection and derives the fingerprint from the actual peer
certificate. Its currently loaded native certificates (primary and ML-DSA-65)
can also anchor trust when valid for that hostname, supporting self-signed native
HTTPS. This avoids assuming that an internal certificate identifies a
TLS-terminating proxy. No HTTP request or pairing secret
is sent during discovery. A configured directory egress proxy is honored.
Discovery runs only after an administrator creates an invitation; opening the
panel, listing invitations, preparing a request, or starting Hikyo does not probe.

Discovery and redemption are both made by Hikyo's own client, so a listener with
an [ML-DSA-65 chain](../site/src/content/docs/docs/configuration.mdx) covering
the origin name gives both that chain, and the invitation pins its key. An
invitation created before the chain was added fails to redeem; create a new one.

If the server cannot reach its own public endpoint to discover the certificate,
set `HIKYO_PAIRING_SPKI_PIN` in instance settings through the existing
configuration validation and Apply workflow. This optional setting is the trusted
fingerprint of the external HTTPS endpoint, applies to new invitations, and takes
precedence over automatic resolution. Remove it to resume discovery. It does not
make a TLS-terminating proxy pairable. When an ML-DSA-65 chain covers the origin
name, the fingerprint must be that of the ML-DSA-65 leaf. The fingerprint is
checked when the invitation is redeemed; later v2 directory fetches are
authenticated by the pairing key instead, so a changed certificate does not
require pairing again.

Upgrading an existing managed instance adds the optional fingerprint declaration
without setting a value. Automatic discovery remains the default, and any
existing operator-configured fingerprint is retained.

An administrator with the deployed endpoint's trusted public leaf certificate
can compute its SPKI fingerprint with OpenSSL. In Bash, from the directory
containing that certificate as `serving-certificate.pem`:

```bash
set -o pipefail
openssl x509 -in serving-certificate.pem -pubkey -noout |
  openssl pkey -pubin -outform DER |
  openssl dgst -sha256 -binary |
  openssl base64 -A
```

The result is a 44-character base64 fingerprint. Use the certificate deployed
at the HTTPS endpoint the requester will reach: with an ML-DSA-65 chain covering
that name, its leaf (this needs OpenSSL 3.5 or newer).

Browser pairing state is held in memory and clears when the page is closed,
the session changes, or preparation expires. Hidden disclosures can be shown
again while their pending state remains valid. A discarded or expired local
preparation requires a new code and invitation.

## CLI flow

Use a CLI and server built from this branch. Establish each local CLI context
and administrator session first, following the existing
[TLS trust guide](cli-tls-trust.md). These examples assume context names
`viewing` and `serving`, a controlling terminal, and a private working directory.
Files named below must not already exist; disclosure refuses to overwrite them.

On the requesting operator's machine:

```sh
hikyo remote-pairing prepare --context viewing --output-file pairing-request.json
```

The command writes a private JSON file containing the pairing code (in the
`phrase` field), encrypted `requester_state`, and expiry. Read it locally and
share only `phrase` with the serving administrator. Do not send the whole file.
The continuation is bound to the creating principal and viewing instance.

On the serving operator's machine, create an invitation using the serving
instance's configured public HTTPS address and automatic certificate identity:

```sh
hikyo remote-invite create --context serving \
  --label viewing-peer \
  --lifetime 10m --credential-lifetime 720h \
  --output-file pairing-invitation.txt
```

The pairing code is requested through a hidden terminal prompt. The command writes
the invitation to a private file and prints only metadata. Return the file
through an approved channel. On the requesting machine, preserve private file
ownership and permissions after transfer, then accept:

```sh
hikyo remote-pairing accept serving-peer --context viewing \
  --request-file pairing-request.json --invite-file pairing-invitation.txt
hikyo remote list --context viewing
```

The new remote should show a reachable directory and the serving identity.
Omitting either input-file option uses a hidden terminal prompt. Pairing codes,
continuations, and invitation values are never accepted as command arguments.
Remove temporary private files after successful pairing or abandonment.

List or revoke a pending invitation on the serving instance:

```sh
hikyo remote-invite list --context serving
hikyo remote-invite revoke --context serving --id INVITATION_ID
```

The list returns metadata only. Invitation lifetime is at most one hour and the
local preparation lasts one hour. Expiry, revocation or any redemption attempt
requires a new code and invitation. Connection credentials are finite and subject
to the existing credential policy.

## Delivering the pairing code

Anyone who reads both the code and the invitation before redemption can pair in
your place, so send them separately. If the pairing must also resist an attacker
who can break ML-KEM or ML-DSA, hand the code over in person, by voice with
someone you know, on printed media, or over an existing pre-shared-key channel.
The code also crosses each administrator's browser or CLI connection to their own
instance, so those connections must resist the same attacker, for example by
running over WireGuard with a pre-shared key. Otherwise the pairing carries no
such claim.

## Re-pairing protocol v1 connections

Connections paired before protocol v2 keep working, but their proofs are classical
(Ed25519). Each side logs a warning once per process. On the serving instance,
operational diagnostics report finding `pairing-protocol`: a warning while any
live v1 connection remains, and an error ("Degraded") from 2027-05-03. The viewing
instance reports `remote-pairing-protocol` the same way for its v1 remote entries,
and, while it knows of no v1 entry, `unknown` while an entry added by an earlier
release has not been listed yet. A `warn` or `error` message also counts those
entries. If an entry stays unknown after listing, pair it again.
`hikyo remote list` shows which entries are `pairing-v1`.

Upgrade both instances first. Pending v1 invitations are deleted by the upgrade
and pending v1 preparations are refused. Then, for each v1 connection:

1. On the viewing instance, remove the remote
   (`hikyo remote remove NAME --context viewing`, or **Remotes**).
2. Pair again with the browser or CLI flow above.
3. On the serving instance, revoke the old connection
   (`hikyo remote-credential list`, then
   `hikyo remote-credential revoke --id CONNECTION_ID --context serving`).
   `pairing-protocol` clears on the serving instance once no live v1 connection
   remains; `remote-pairing-protocol` clears on the viewing instance once no
   remote entry is `pairing-v1` or `unknown`.

If the serving instance is behind a TLS-terminating proxy, change the proxy to TCP
passthrough before removing the working v1 remote.

## Revocation and recovery

A redeemed invitation creates a normal directory connection entry, bound to a
pairing key that both instances derived and neither transmitted. Revoking the
connection also clears the serving instance's sealed copy of that key. The copy
of an expired or restore-invalidated connection is cleared by the next invitation
or paired directory request. Revoke that connection in the serving instance's
connection credential panel, or with `remote-credential revoke`. Revoking an invitation after consumption does not
revoke the connection it created. Removing a viewing-side remote deletes the local
credential and key; it does not revoke serving-side authority.

Losing the viewing side's stored credential requires pairing again. A supported
restore invalidates prior invitations and credentials, and discards stored foreign
remotes.

Someone who obtains both the code and invitation before redemption can pair first.
Once enrolled, the connection token alone is useless: each directory request must
also prove the pairing key on that very TLS connection, and the answer must prove
it back. Compromise of either host's keyring exposes the key.
