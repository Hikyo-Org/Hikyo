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
WHERE audit_tenant_events.recorded_at < CASE WHEN audit_tenant_events.type IN (SELECT value FROM json_each(CAST(sqlc.arg(access_types) AS TEXT))) THEN sqlc.arg(access_cutoff_time) ELSE sqlc.arg(security_cutoff_time) END
  AND audit_tenant_events.recorded_at < sqlc.arg(access_cutoff_time)
  AND audit_tenant_events.recorded_at >= sqlc.arg(after_time)
  AND (audit_tenant_events.recorded_at > sqlc.arg(after_time) OR audit_tenant_events.id > sqlc.arg(after_id))
ORDER BY audit_tenant_events.recorded_at, audit_tenant_events.id LIMIT 500;

-- The unary plus drops the CAST's type affinity. With it SQLite cannot use the
-- unit index on the correlation expression.
-- hikyo:instance-scoped
-- name: PruneTenantAuditRetention :many
DELETE FROM audit_tenant_events
WHERE audit_tenant_events.org_id = sqlc.arg(org_id)
  AND COALESCE(audit_tenant_events.correlation_id, audit_tenant_events.id) = +CAST(sqlc.arg(unit) AS TEXT)
  AND NOT EXISTS (
    SELECT 1 FROM audit_tenant_events sibling
    WHERE sibling.org_id = sqlc.arg(org_id) AND COALESCE(sibling.correlation_id, sibling.id) = +CAST(sqlc.arg(unit) AS TEXT)
      AND sibling.recorded_at >= CASE WHEN sibling.type IN (SELECT value FROM json_each(CAST(sqlc.arg(access_types) AS TEXT))) THEN sqlc.arg(access_cutoff_time) ELSE sqlc.arg(security_cutoff_time) END
  )
RETURNING type, recorded_at;

-- hikyo:reason the scheduled retention sweep walks the expired rows of the instance trail for the whole instance
-- hikyo:instance-scoped
-- name: ListExpiredInstanceAuditUnits :many
SELECT CAST(COALESCE(audit_instance_events.correlation_id, audit_instance_events.id) AS TEXT) AS unit, audit_instance_events.recorded_at, audit_instance_events.id FROM audit_instance_events
WHERE audit_instance_events.recorded_at < CASE WHEN audit_instance_events.type IN (SELECT value FROM json_each(CAST(sqlc.arg(access_types) AS TEXT))) THEN sqlc.arg(access_cutoff_time) ELSE sqlc.arg(security_cutoff_time) END
  AND audit_instance_events.recorded_at < sqlc.arg(access_cutoff_time)
  AND audit_instance_events.recorded_at >= sqlc.arg(after_time)
  AND (audit_instance_events.recorded_at > sqlc.arg(after_time) OR audit_instance_events.id > sqlc.arg(after_id))
ORDER BY audit_instance_events.recorded_at, audit_instance_events.id LIMIT 500;

-- hikyo:instance-scoped
-- name: PruneInstanceAuditRetention :many
DELETE FROM audit_instance_events
WHERE COALESCE(audit_instance_events.correlation_id, audit_instance_events.id) = +CAST(sqlc.arg(unit) AS TEXT)
  AND NOT EXISTS (
    SELECT 1 FROM audit_instance_events sibling
    WHERE COALESCE(sibling.correlation_id, sibling.id) = +CAST(sqlc.arg(unit) AS TEXT)
      AND sibling.recorded_at >= CASE WHEN sibling.type IN (SELECT value FROM json_each(CAST(sqlc.arg(access_types) AS TEXT))) THEN sqlc.arg(access_cutoff_time) ELSE sqlc.arg(security_cutoff_time) END
  )
RETURNING type, recorded_at;

-- A receipt names the trail it pruned: an organization id, or
-- 'instance_trail'. 'instance' is what earlier releases wrote for every trail.
-- hikyo:instance-scoped
-- name: AuditPrunedSince :one
SELECT EXISTS (SELECT 1 FROM audit_instance_events WHERE type = 'retention.audit_pruned' AND recorded_at >= sqlc.arg(since_time)
  AND COALESCE(object_id, 'instance') IN ('instance', CAST(sqlc.arg(trail) AS TEXT)));
