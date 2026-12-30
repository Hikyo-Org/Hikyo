-- Public instance-wide aggregate metadata. No tenant identities or key blobs.
-- retiring_scopes starts from the projects: keys of missing ones do not count.
-- hikyo:instance-scoped
-- name: GetOpsDiagnostics :one
SELECT escrow_verified_at, escrow_instance_id, escrow_incarnation, escrow_root_epoch,
    last_reencrypt_success AS last_reencrypt_success_at,
    CAST((SELECT COALESCE(MAX(root_key_epoch),0) FROM master_keys WHERE state='active') AS BIGINT) AS root_epoch,
    CAST((SELECT COUNT(*) FROM master_keys WHERE state='active') AS BIGINT) AS root_wrappers,
    CAST(((SELECT COUNT(DISTINCT i.purpose) FROM tier3_keys AS i WHERE i.purpose IN ('instance','token','scanning') AND i.state='retiring') + (SELECT COUNT(*) FROM projects AS p WHERE EXISTS (SELECT 1 FROM tier3_keys AS k WHERE k.purpose='project' AND k.org_id=p.org_id AND k.project_id=p.id AND k.state='retiring'))) AS BIGINT) AS retiring_scopes,
    CAST((SELECT COUNT(*) FROM remote_paired_connections AS p JOIN instance_connections AS c ON c.id=p.connection_id WHERE p.protocol=1 AND c.revoked_at IS NULL AND (c.expires_at IS NULL OR julianday(c.expires_at) > julianday(CAST(sqlc.arg(now) AS TEXT))) AND c.credential_epoch=(SELECT credential_epoch FROM auth_instance_state WHERE id=1)) AS BIGINT) AS pairing_v1_live,
    CAST((SELECT COUNT(*) FROM remotes WHERE connection_kind='pairing-v1') AS BIGINT) AS remotes_pairing_v1,
    CAST((SELECT COUNT(*) FROM remotes WHERE connection_kind='unknown') AS BIGINT) AS remotes_kind_unknown,
    CAST((SELECT COUNT(*) FROM revision_pins WHERE julianday(expires_at) <= julianday(CAST(sqlc.arg(now) AS TEXT))) AS BIGINT) AS pins_expired,
    CAST((SELECT COUNT(*) FROM revision_pins WHERE julianday(expires_at) > julianday(CAST(sqlc.arg(now) AS TEXT)) AND julianday(expires_at) <= julianday(CAST(sqlc.arg(day_at) AS TEXT))) AS BIGINT) AS pins_day,
    CAST((SELECT COUNT(*) FROM revision_pins WHERE julianday(expires_at) > julianday(CAST(sqlc.arg(day_at) AS TEXT)) AND julianday(expires_at) <= julianday(CAST(sqlc.arg(week_at) AS TEXT))) AS BIGINT) AS pins_week,
    CAST((SELECT COUNT(*) FROM revision_pins WHERE julianday(expires_at) > julianday(CAST(sqlc.arg(week_at) AS TEXT)) AND julianday(expires_at) <= julianday(CAST(sqlc.arg(month_at) AS TEXT))) AS BIGINT) AS pins_month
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
