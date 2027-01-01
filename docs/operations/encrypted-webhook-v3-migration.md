# Encrypted webhook protocol 3: pre-shared key migration and protocol 1 retirement

Status: protocol 3 of [#1128](https://github.com/Hikyo-Org/Hikyo/issues/1128)
(post-quantum-migration ADR DEC-25) is usable after the implementation merges,
when a target is explicitly configured for it. The protocol is
[section 12 of the encrypted webhook spec](../spec/encrypted-webhook.md#12-protocol-version-3-pre-shared-key-layer),
including its registered limits. Nothing here authorizes a production key change
or a push to a live receiver.

## What changes

Protocol 3 is the unchanged [protocol 2](encrypted-webhook-v2-migration.md)
message sealed inside a layer keyed by a 256-bit pre-shared key, on
`/hikyo/v3/sync`. All protocol 2 keys stay: the hybrid recipient, both
acknowledgement keys and both sender signing keys. What is new is one key file on
each side, the `swh3-` fingerprint, and an HMAC on every acknowledgement.
`max_response_bytes` must be at least 7168.

The
[limits of the reference tool](encrypted-webhook-v2-migration.md#read-this-first-the-reference-tool-is-not-production-software)
apply: `hikyo-receiver-example` is a test harness, not a production receiver. The
key commands below are part of the released `hikyo` binary and need no server.

## Steps (receiver first)

Start from a working protocol 2 setup; from protocol 1, complete steps 1 to 3 of
the protocol 2 guide first, in the same maintenance.

1. On the receiver host, create the key as the user that runs the receiver, in a
   directory that belongs to that user. Only its id is printed:

   ```sh
   hikyo adapter webhook psk-keygen --dir /etc/hikyo-receiver
   ```

2. Hand `psk.key` to the instance administrator over a confidential channel. A
   claim against an adversary who can break both curves and lattices needs
   delivery in person, on printed media, by voice with a known counterpart, or
   over an existing pre-shared-key channel (ADR DEC-21). A copy sent over
   ordinary TLS or SSH does not carry that claim.
3. Add the key to the receiver configuration and restart it. Protocol 1 and 2
   are refused from here on unless `allow_earlier_protocols` is `true`; set it
   only while senders migrate.

   ```json
   "psks": [{ "file": "psk.key" }],
   "allow_earlier_protocols": true
   ```

4. Compute the fingerprint and read it to the administrator out of band:

   ```sh
   hikyo adapter webhook fingerprint --protocol 3 --origin https://recv.example \
     --recipient age1pq1... --ack-key ed25519:... --ack-key-mldsa65 mldsa65:... --generation 1
   ```

5. Read the
   [warning about receivers that lock](encrypted-webhook-v2-migration.md#4-change-the-registry-entry-to-protocol-2)
   first: adding a target sends test messages with a wrong binding on purpose.

   On the instance, store the key with mode `0600` next to the registry, owned by
   the user that runs the server (`hikyo` in the shipped unit). Change that target
   to `"protocol": 3`, add `"psk_file": "payments.psk"`, set the new
   `confirmed_fingerprint`, and restart. The destination id changes, so re-bind
   the Hikyo targets, exactly as for protocol 2 (spec 11.8 steps 3 and 4). Pause
   each new target directly after you add it
   (`hikyo adapter target pause <target>`): the first name that the receiver confirms
   closes the way back ([Rollback](#rollback)), and every publish queues a push to a
   target that is not paused. Resume it when you accept that. With more than one Hikyo
   node, give all of them the new registry and key file, and restart all of them
   ([why](encrypted-webhook-v2-migration.md#rules-that-decide-the-plan)).
6. When no sender uses an earlier protocol, remove `allow_earlier_protocols`
   and restart the receiver: until the restart it still serves the earlier
   protocols. Then reset the receiver's applied-values and idempotency state, and
   resynchronize every sender (spec 11.8 step 6 and 11.10: entries written
   through an earlier path are not repaired otherwise).

## Rotating the pre-shared key

1. Create the new key in an empty directory (`psk-keygen` never overwrites) and
   deliver it as above.
2. On the receiver, pin both, giving the old key a `not_after` no more than 30
   days ahead, and restart. Replace `YYYY-MM-DD` with your date:

   ```json
   "psks": [
     { "file": "psk-new.key" },
     { "file": "psk.key", "not_after": "YYYY-MM-DDT00:00:00Z" }
   ]
   ```

3. On the instance, replace the content of `psk_file` and restart. Fingerprint,
   generation and bindings do not change.
4. Remove the old entry from the receiver and restart it: the receiver reads its
   keys only at startup, so until the restart it still accepts the old key. If
   the old key is suspected to be compromised, skip the overlap: remove it and
   restart at once.

## Rollback

You can go back only until the first confirmed protocol 3 delivery to that origin,
for any target or namespace. One confirmed name is enough, also in a push that
fails afterwards, and a confirmed deletion counts too: to remove a protocol 3 target
before you go back, use `--keep-remote`.
A successful `hikyo adapter test` does not count as a delivery. If the way back is
closed, Hikyo refuses to start with the older entry and names the target; put the
protocol 3 entry back and start it again. For an origin that was on protocol 3 before the
upgrade to a release with this rule, only a delivery confirmed after the upgrade counts.
With more than one Hikyo node, stop all of them first, and if one refuses to start, put the
protocol 3 entry back on every node. To go back, restore
the previous registry entry (protocol, fingerprint, no `psk_file`), set
`allow_earlier_protocols` on the receiver, and restart both. When that is a protocol
1 entry and no other target uses protocol 2 or 3, also remove
`signing_key_file_mldsa65`; otherwise keep it.
This removes the pre-shared key hedge, and spec 11.8 step 5 applies to re-bound
routes. Hikyo never makes this change by itself.

After the first confirmed protocol 3 delivery there is no way back: Hikyo refuses
to start with a protocol 1 or 2 entry for that origin, and names the target. If the
pre-shared key is lost, create a new one and give it to both sides
([rotation](#rotating-the-pre-shared-key)); do not go back to protocol 2. If the
receiver no longer has the old key either, pin only the new one there and skip the
overlap.

## Protocol 1 retirement

- A new installation refuses a protocol 1 target: startup, or configuration
  activation, fails and names it.
- An existing installation keeps working, logs a warning naming each protocol 1
  target at every activation, and shows the
  `encrypted-webhook-protocol-1` diagnostic as a warning. From 2027-06-02, the
  same fixed date for every installation, the diagnostic becomes an error and
  reads "degraded". Delivery is not cut off.
- Secrets that already crossed protocol 1 are rotation targets (ADR DEC-22).

## Troubleshooting

| Symptom | Cause |
|---|---|
| Boot refuses, `pre-shared key must be psk256: ...` | `psk_file` is not exactly one generated key |
| Boot refuses on the key file's mode | `chmod 600` the file |
| Boot refuses on the fingerprint | The registry still carries the protocol 1 or 2 fingerprint |
| Deliveries stay unknown after the switch | The receiver holds another key, retired this one, or does not serve protocol 3 yet. Hikyo keeps retrying as protocol 3 |
| `cannot go back to an older one` | The entry has an older protocol than the one that origin already confirmed: put the newer entry back, with `signing_key_file_mldsa65` if you removed it |
| `a new installation refuses it` | A protocol 1 target on a new installation: configure protocol 2 or 3 |
