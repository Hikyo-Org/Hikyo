-- hikyo:instance-scoped
-- name: GetAuditRetentionPolicy :one
SELECT access_days, security_days FROM audit_retention_policy WHERE singleton = 1;

-- hikyo:instance-scoped
-- name: SetAuditRetentionPolicy :exec
INSERT INTO audit_retention_policy (singleton, access_days, security_days)
VALUES (1, sqlc.arg(access_days), sqlc.arg(security_days))
ON CONFLICT (singleton) DO UPDATE SET access_days = excluded.access_days, security_days = excluded.security_days;

-- hikyo:reason the scheduled retention sweep walks the expired rows of the tenant trail for the whole instance
-- hikyo:instance-scoped
-- name: ListExpiredTenantAuditUnits :many
SELECT audit_tenant_events.org_id, CAST(COALESCE(audit_tenant_events.correlation_id, audit_tenant_events.id) AS TEXT) AS unit, audit_tenant_events.recorded_at, audit_tenant_events.id FROM audit_tenant_events
WHERE audit_tenant_events.recorded_at < CASE WHEN audit_tenant_events.type IN (SELECT jsonb_array_elements_text(sqlc.arg(access_types)::text::jsonb)) THEN sqlc.arg(access_cutoff_time)::timestamptz ELSE sqlc.arg(security_cutoff_time)::timestamptz END
  AND audit_tenant_events.recorded_at < sqlc.arg(access_cutoff_time)::timestamptz
  AND audit_tenant_events.recorded_at >= sqlc.arg(after_time)::timestamptz
  AND (audit_tenant_events.recorded_at > sqlc.arg(after_time)::timestamptz OR audit_tenant_events.id > sqlc.arg(after_id))
ORDER BY audit_tenant_events.recorded_at, audit_tenant_events.id LIMIT 500;

-- hikyo:instance-scoped
-- name: PruneTenantAuditRetention :many
SELECT type, recorded_at FROM prune_tenant_audit(sqlc.arg(access_types)::text, sqlc.arg(access_cutoff_time)::timestamptz, sqlc.arg(security_cutoff_time)::timestamptz, sqlc.arg(org_id)::text, sqlc.arg(unit)::text);

-- hikyo:reason the scheduled retention sweep walks the expired rows of the instance trail for the whole instance
-- hikyo:instance-scoped
-- name: ListExpiredInstanceAuditUnits :many
SELECT CAST(COALESCE(audit_instance_events.correlation_id, audit_instance_events.id) AS TEXT) AS unit, audit_instance_events.recorded_at, audit_instance_events.id FROM audit_instance_events
WHERE audit_instance_events.recorded_at < CASE WHEN audit_instance_events.type IN (SELECT jsonb_array_elements_text(sqlc.arg(access_types)::text::jsonb)) THEN sqlc.arg(access_cutoff_time)::timestamptz ELSE sqlc.arg(security_cutoff_time)::timestamptz END
  AND audit_instance_events.recorded_at < sqlc.arg(access_cutoff_time)::timestamptz
  AND audit_instance_events.recorded_at >= sqlc.arg(after_time)::timestamptz
  AND (audit_instance_events.recorded_at > sqlc.arg(after_time)::timestamptz OR audit_instance_events.id > sqlc.arg(after_id))
ORDER BY audit_instance_events.recorded_at, audit_instance_events.id LIMIT 500;

-- hikyo:instance-scoped
-- name: PruneInstanceAuditRetention :many
SELECT type, recorded_at FROM prune_instance_audit(sqlc.arg(access_types)::text, sqlc.arg(access_cutoff_time)::timestamptz, sqlc.arg(security_cutoff_time)::timestamptz, sqlc.arg(unit)::text);

-- A receipt names the trail it pruned: an organization id, or
-- 'instance_trail'. 'instance' is what earlier releases wrote for every trail.
-- hikyo:instance-scoped
-- name: AuditPrunedSince :one
SELECT EXISTS (SELECT 1 FROM audit_instance_events WHERE type = 'retention.audit_pruned' AND recorded_at >= sqlc.arg(since_time)
  AND COALESCE(object_id, 'instance') IN ('instance', CAST(sqlc.arg(trail) AS TEXT)));
