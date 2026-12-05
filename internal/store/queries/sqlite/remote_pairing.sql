-- Manual pairing metadata is authentication state; never a tenant lookup.
-- hikyo:reason Resolve and administer finite manual invitations only after capability or instance-config authorization.
-- hikyo:authn-resolution
-- name: CreateRemotePairingInvite :exec
INSERT INTO remote_pairing_invites(id,label,origin,spki_pin,capability_verifier,pake_sealed,credential_epoch,created_by,created_at,expires_at,credential_expires_at)
VALUES(sqlc.arg(id),sqlc.arg(label),sqlc.arg(origin),sqlc.arg(spki_pin),sqlc.arg(capability_verifier),sqlc.arg(pake_sealed),sqlc.arg(credential_epoch),sqlc.arg(created_by),sqlc.arg(created_at),sqlc.arg(expires_at),sqlc.arg(credential_expires_at));

-- hikyo:reason Resolve the unguessable invitation capability before touching sealed state.
-- hikyo:authn-resolution
-- name: RemotePairingInviteByCapability :one
SELECT * FROM remote_pairing_invites WHERE capability_verifier=sqlc.arg(verifier);

-- hikyo:reason Authorized instance custody listing returns metadata through its caller, never capability or code records.
-- hikyo:authn-resolution
-- name: ListRemotePairingInvites :many
SELECT id,label,origin,spki_pin,credential_epoch,created_by,created_at,expires_at,credential_expires_at,revoked_at,consumed_at FROM remote_pairing_invites ORDER BY created_at DESC,id LIMIT 100;

-- hikyo:reason Serialize finite invitation admission and bound storage under the instance census lock.
-- hikyo:authn-resolution
-- name: CountLiveRemotePairingInvites :one
SELECT COUNT(*) FROM remote_pairing_invites WHERE revoked_at IS NULL AND consumed_at IS NULL AND expires_at>sqlc.arg(now) AND credential_epoch=(SELECT credential_epoch FROM auth_instance_state WHERE id=1);

-- hikyo:reason Revoke the invitation atomically with its administrative audit record.
-- hikyo:authn-resolution
-- name: RevokeRemotePairingInvite :execrows
UPDATE remote_pairing_invites SET revoked_at=sqlc.arg(now) WHERE id=sqlc.arg(id) AND revoked_at IS NULL AND consumed_at IS NULL;

-- hikyo:reason Single-use consumption is part of the same transaction as connection principal, grant and key enrollment.
-- hikyo:authn-resolution
-- name: ConsumeRemotePairingInvite :execrows
UPDATE remote_pairing_invites SET consumed_at=sqlc.arg(now) WHERE id=sqlc.arg(id) AND revoked_at IS NULL AND consumed_at IS NULL AND expires_at>sqlc.arg(now) AND credential_epoch=sqlc.arg(epoch);

-- hikyo:reason Enrollment permanently marks this connection proof-bound; ordinary bearer resolution must reject it.
-- hikyo:authn-resolution
-- name: BindRemotePairedConnection :exec
INSERT INTO remote_paired_connections(connection_id,public_jwk,thumbprint,origin,protocol,pop_key_sealed) VALUES(sqlc.arg(connection_id),sqlc.arg(public_jwk),sqlc.arg(thumbprint),sqlc.arg(origin),sqlc.arg(protocol),sqlc.narg(pop_key_sealed));

-- hikyo:reason Authentication rechecks the enrolled public key inside every directory serve transaction.
-- hikyo:authn-resolution
-- name: RemotePairedConnectionByID :one
SELECT * FROM remote_paired_connections WHERE connection_id=sqlc.arg(id);

-- hikyo:reason Persist DPoP replay admission across nodes in the same transaction as directory authorization.
-- hikyo:authn-resolution
-- name: ClaimRemotePairingReplay :execrows
INSERT INTO remote_pairing_replays(thumbprint,jti_verifier,expires_at) VALUES(sqlc.arg(thumbprint),sqlc.arg(jti_verifier),sqlc.arg(expires_at)) ON CONFLICT DO NOTHING;

-- hikyo:reason Fail closed at the live replay cap rather than evicting proofs still replayable.
-- hikyo:authn-resolution
-- name: CountRemotePairingReplays :one
SELECT COUNT(*) FROM remote_pairing_replays;

-- hikyo:reason Bound one enrolled key's replay share before it can exhaust installation-wide admission for other peers.
-- hikyo:authn-resolution
-- name: CountRemotePairingReplaysForKey :one
SELECT COUNT(*) FROM remote_pairing_replays WHERE thumbprint=sqlc.arg(thumbprint);

-- hikyo:reason Remove only expired replay records before bounded admission.
-- hikyo:authn-resolution
-- name: PruneRemotePairingReplays :exec
DELETE FROM remote_pairing_replays WHERE expires_at<=sqlc.arg(now);

-- hikyo:reason Remove expired finite invitation state after retaining its audit trail separately.
-- hikyo:authn-resolution
-- name: PruneRemotePairingInvites :exec
DELETE FROM remote_pairing_invites WHERE expires_at<=sqlc.arg(now);

-- hikyo:reason A restored archive cannot choose an epoch that reactivates a future-stamped pairing artifact.
-- hikyo:authn-resolution
-- name: RemotePairingMaxCredentialEpoch :one
SELECT MAX(epoch) FROM (SELECT COALESCE(MAX(credential_epoch),0) AS epoch FROM remote_pairing_invites) AS stamps;

-- Reencrypt preserves every retained pairing secret across instance-DEK retirement.
-- hikyo:reason Instance reencrypt authorization precedes this bounded ciphertext scan; the proof-gated repository verifies the exact transaction and operation.
-- hikyo:authn-resolution
-- name: ListPairingInvitesForReencrypt :many
SELECT id,pake_sealed FROM remote_pairing_invites WHERE id>sqlc.arg(cursor) ORDER BY id LIMIT sqlc.arg(page_limit);

-- hikyo:reason Instance reencrypt authorization precedes ciphertext replacement guarded by the old blob; no pairing consent or credential authority is widened.
-- hikyo:authn-resolution
-- name: ReencryptPairingInvites :execrows
UPDATE remote_pairing_invites SET pake_sealed=sqlc.arg(new_ct) WHERE id=sqlc.arg(id) AND pake_sealed=sqlc.arg(old_ct);

-- hikyo:reason A pairing code opens at most one invitation, ever; the verifier of a 256-bit random value is not reversible.
-- hikyo:authn-resolution
-- name: ClaimRemotePairingCode :execrows
INSERT INTO remote_pairing_codes(code_verifier) VALUES(sqlc.arg(verifier)) ON CONFLICT DO NOTHING;

-- hikyo:reason An authorized requester refuses a code that already paired before spending a peer's invitation on it.
-- hikyo:authn-resolution
-- name: CountRemotePairingCodeClaims :one
SELECT COUNT(*) FROM remote_pairing_codes WHERE code_verifier=sqlc.arg(verifier);

-- Reencrypt preserves every retained pairing secret across instance-DEK retirement.
-- hikyo:reason Instance reencrypt authorization precedes this bounded ciphertext scan; the proof-gated repository verifies the exact transaction and operation.
-- hikyo:authn-resolution
-- name: ListPairedConnectionsForReencrypt :many
SELECT connection_id,pop_key_sealed FROM remote_paired_connections WHERE pop_key_sealed IS NOT NULL AND connection_id>sqlc.arg(cursor) ORDER BY connection_id LIMIT sqlc.arg(page_limit);

-- hikyo:reason Instance reencrypt authorization precedes ciphertext replacement guarded by the old blob; no pairing consent or credential authority is widened.
-- hikyo:authn-resolution
-- name: ReencryptPairedConnections :execrows
UPDATE remote_paired_connections SET pop_key_sealed=sqlc.arg(new_ct) WHERE connection_id=sqlc.arg(id) AND pop_key_sealed=sqlc.arg(old_ct);

-- hikyo:reason Revocation destroys the sealed pairing key in the same transaction; a revoked connection never authenticates again.
-- hikyo:authn-resolution
-- name: ClearRemotePairedKey :exec
UPDATE remote_paired_connections SET pop_key_sealed=NULL WHERE connection_id=sqlc.arg(id);

-- hikyo:reason A connection that expired or predates the credential epoch never authenticates again, so its sealed pairing key is destroyed.
-- hikyo:authn-resolution
-- name: ClearDeadRemotePairedKeys :exec
UPDATE remote_paired_connections SET pop_key_sealed=NULL WHERE pop_key_sealed IS NOT NULL AND connection_id IN (SELECT id FROM instance_connections WHERE (expires_at IS NOT NULL AND julianday(expires_at) <= julianday(CAST(sqlc.arg(now) AS TEXT))) OR credential_epoch<>(SELECT credential_epoch FROM auth_instance_state WHERE id=1));
