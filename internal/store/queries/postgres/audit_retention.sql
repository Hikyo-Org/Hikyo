-- hikyo:instance-scoped
-- name: GetAuditRetentionPolicy :one
SELECT access_days, security_days FROM audit_retention_policy WHERE singleton = 1;

-- hikyo:instance-scoped
-- name: SetAuditRetentionPolicy :exec
INSERT INTO audit_retention_policy (singleton, access_days, security_days)
VALUES (1, sqlc.arg(access_days), sqlc.arg(security_days))
ON CONFLICT (singleton) DO UPDATE SET access_days = excluded.access_days, security_days = excluded.security_days;

-- hikyo:instance-scoped
-- name: PruneTenantAuditRetention :many
SELECT type, recorded_at FROM prune_tenant_audit(sqlc.arg(access_types)::text, sqlc.arg(access_cutoff_time)::timestamptz, sqlc.arg(security_cutoff_time)::timestamptz);

-- hikyo:instance-scoped
-- name: PruneInstanceAuditRetention :many
SELECT type, recorded_at FROM prune_instance_audit(sqlc.arg(access_types)::text, sqlc.arg(access_cutoff_time)::timestamptz, sqlc.arg(security_cutoff_time)::timestamptz);

-- hikyo:instance-scoped
-- name: AuditPrunedSince :one
SELECT EXISTS (SELECT 1 FROM audit_instance_events WHERE type = 'retention.audit_pruned' AND recorded_at >= sqlc.arg(since_time));
