-- Public instance-wide aggregate metadata. No tenant identities or key blobs.
-- retiring_scopes starts from the projects: keys of missing ones do not count.
-- hikyo:instance-scoped
-- name: GetOpsDiagnostics :one
SELECT escrow_verified_at, escrow_instance_id, escrow_incarnation, escrow_root_epoch,
    last_reencrypt_success AS last_reencrypt_success_at,
    (SELECT COALESCE(MAX(root_key_epoch),0) FROM master_keys WHERE state='active')::bigint AS root_epoch,
    (SELECT COUNT(*) FROM master_keys WHERE state='active')::bigint AS root_wrappers,
    ((SELECT COUNT(DISTINCT i.purpose) FROM tier3_keys AS i WHERE i.purpose IN ('instance','token','scanning') AND i.state='retiring') + (SELECT COUNT(*) FROM projects AS p WHERE EXISTS (SELECT 1 FROM tier3_keys AS k WHERE k.purpose='project' AND k.org_id=p.org_id AND k.project_id=p.id AND k.state='retiring')))::bigint AS retiring_scopes,
    (SELECT COUNT(*) FROM remote_paired_connections AS p JOIN instance_connections AS c ON c.id=p.connection_id WHERE p.protocol=1 AND c.revoked_at IS NULL AND (c.expires_at IS NULL OR c.expires_at > sqlc.arg(now)::timestamptz) AND c.credential_epoch=(SELECT credential_epoch FROM auth_instance_state WHERE id=1))::bigint AS pairing_v1_live,
    (SELECT COUNT(*) FROM remotes WHERE connection_kind='pairing-v1')::bigint AS remotes_pairing_v1,
    (SELECT COUNT(*) FROM remotes WHERE connection_kind='unknown')::bigint AS remotes_kind_unknown,
    (SELECT COUNT(*) FROM revision_pins WHERE expires_at <= sqlc.arg(now)::timestamptz)::bigint AS pins_expired,
    (SELECT COUNT(*) FROM revision_pins WHERE expires_at > sqlc.arg(now)::timestamptz AND expires_at <= sqlc.arg(day_at)::timestamptz)::bigint AS pins_day,
    (SELECT COUNT(*) FROM revision_pins WHERE expires_at > sqlc.arg(day_at)::timestamptz AND expires_at <= sqlc.arg(week_at)::timestamptz)::bigint AS pins_week,
    (SELECT COUNT(*) FROM revision_pins WHERE expires_at > sqlc.arg(week_at)::timestamptz AND expires_at <= sqlc.arg(month_at)::timestamptz)::bigint AS pins_month
FROM ops_diagnostics WHERE singleton=1;

-- Local host escrow proof writes public metadata only under the hierarchy fence.
-- hikyo:instance-scoped
-- name: SetEscrowVerification :exec
UPDATE ops_diagnostics SET escrow_verified_at=sqlc.arg(verified_at),
    escrow_instance_id=sqlc.arg(instance_id), escrow_incarnation=sqlc.arg(incarnation),
    escrow_root_epoch=sqlc.arg(root_epoch) WHERE singleton=1;

-- A successful complete reencrypt operation records its own completion.
-- hikyo:instance-scoped
-- name: SetReencryptSuccess :exec
UPDATE ops_diagnostics SET last_reencrypt_success=sqlc.arg(completed_at) WHERE singleton=1;
