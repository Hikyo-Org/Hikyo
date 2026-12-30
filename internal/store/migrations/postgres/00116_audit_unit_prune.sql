-- +goose Up
-- Audit pruning names one retention unit per call, so the work of a call follows
-- the size of that unit. The batch functions of 00111 are in no stable release.
DROP FUNCTION prune_tenant_audit(TEXT, TIMESTAMPTZ, TIMESTAMPTZ);
DROP FUNCTION prune_instance_audit(TEXT, TIMESTAMPTZ, TIMESTAMPTZ);

-- A unit goes only when every member has expired. audit_prune_limits applies the
-- owner's minimum ages as before. STRICT: a missing argument deletes nothing.
-- +goose StatementBegin
CREATE FUNCTION prune_tenant_audit(p_access_types TEXT, p_access_cutoff TIMESTAMPTZ, p_security_cutoff TIMESTAMPTZ, p_org TEXT, p_unit TEXT)
RETURNS SETOF audit_tenant_events
LANGUAGE plpgsql STRICT SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
DECLARE
    lim RECORD;
BEGIN
    SELECT * INTO lim FROM public.audit_prune_limits(p_access_types, p_access_cutoff, p_security_cutoff);
    RETURN QUERY
    DELETE FROM public.audit_tenant_events e
    WHERE e.org_id = p_org AND COALESCE(e.correlation_id, e.id) = p_unit
      AND NOT EXISTS (
        SELECT 1 FROM public.audit_tenant_events s
        WHERE s.org_id = p_org AND COALESCE(s.correlation_id, s.id) = p_unit
          AND s.recorded_at >= CASE WHEN s.type IN (SELECT jsonb_array_elements_text(lim.access_types::jsonb)) THEN lim.access_cutoff ELSE lim.security_cutoff END
      )
    RETURNING e.*;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION prune_instance_audit(p_access_types TEXT, p_access_cutoff TIMESTAMPTZ, p_security_cutoff TIMESTAMPTZ, p_unit TEXT)
RETURNS SETOF audit_instance_events
LANGUAGE plpgsql STRICT SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
DECLARE
    lim RECORD;
BEGIN
    SELECT * INTO lim FROM public.audit_prune_limits(p_access_types, p_access_cutoff, p_security_cutoff);
    RETURN QUERY
    DELETE FROM public.audit_instance_events e
    WHERE COALESCE(e.correlation_id, e.id) = p_unit
      AND NOT EXISTS (
        SELECT 1 FROM public.audit_instance_events s
        WHERE COALESCE(s.correlation_id, s.id) = p_unit
          AND s.recorded_at >= CASE WHEN s.type IN (SELECT jsonb_array_elements_text(lim.access_types::jsonb)) THEN lim.access_cutoff ELSE lim.security_cutoff END
      )
    RETURNING e.*;
END;
$$;
-- +goose StatementEnd

REVOKE EXECUTE ON FUNCTION prune_tenant_audit(TEXT, TIMESTAMPTZ, TIMESTAMPTZ, TEXT, TEXT) FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION prune_instance_audit(TEXT, TIMESTAMPTZ, TIMESTAMPTZ, TEXT) FROM PUBLIC;
