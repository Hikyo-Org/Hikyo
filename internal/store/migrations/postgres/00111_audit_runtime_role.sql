-- +goose Up
-- Lets a server role that does not own the schema append audit rows and prune
-- expired ones without UPDATE or DELETE on either trail (database-role-split ADR).
--
-- hikyo:table audit_prune_floor class=instance chain=-
-- Written only with the owner credential, from host settings, at every start.
CREATE TABLE audit_prune_floor (
    singleton INTEGER PRIMARY KEY CHECK (singleton = 1),
    access_days INTEGER NOT NULL CHECK (access_days BETWEEN 1 AND 3650),
    security_days INTEGER NOT NULL CHECK (security_days BETWEEN access_days AND 3650),
    access_types TEXT NOT NULL
);

-- The deferred triggers UPDATE commit_seq, so they run as the table owner.
ALTER FUNCTION assign_audit_tenant_commit_seq() SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp;
ALTER FUNCTION assign_audit_instance_commit_seq() SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp;

-- A login that is not the owner or a member of it, and may not DELETE from both trails itself, is a server
-- role. It gets the owner's class list, and cutoffs no newer than the owner's minimum ages. Without a floor
-- row it is refused. Ages are hours: a day's length follows the time zone, which the caller sets.
-- +goose StatementBegin
CREATE FUNCTION audit_prune_limits(INOUT access_types TEXT, INOUT access_cutoff TIMESTAMPTZ, INOUT security_cutoff TIMESTAMPTZ)
LANGUAGE plpgsql SET search_path = pg_catalog, public, pg_temp AS $$
DECLARE
    prune_floor public.audit_prune_floor%ROWTYPE;
BEGIN
    IF pg_has_role(session_user, current_user, 'MEMBER')
        OR (has_table_privilege(session_user, 'public.audit_tenant_events', 'DELETE')
            AND has_table_privilege(session_user, 'public.audit_instance_events', 'DELETE')) THEN
        RETURN;
    END IF;
    SELECT * INTO STRICT prune_floor FROM public.audit_prune_floor;
    access_types := prune_floor.access_types;
    access_cutoff := LEAST(access_cutoff, now() - make_interval(hours => 24 * prune_floor.access_days));
    security_cutoff := LEAST(security_cutoff, now() - make_interval(hours => 24 * prune_floor.security_days));
END;
$$;
-- +goose StatementEnd

-- At most 100 correlation units per call; a unit goes only when every member has expired.
-- +goose StatementBegin
CREATE FUNCTION prune_tenant_audit(p_access_types TEXT, p_access_cutoff TIMESTAMPTZ, p_security_cutoff TIMESTAMPTZ)
RETURNS SETOF audit_tenant_events
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
DECLARE
    lim RECORD;
BEGIN
    SELECT * INTO lim FROM public.audit_prune_limits(p_access_types, p_access_cutoff, p_security_cutoff);
    RETURN QUERY
    DELETE FROM public.audit_tenant_events e
    WHERE (e.org_id, COALESCE(e.correlation_id, e.id)) IN (
        SELECT c.org_id, COALESCE(c.correlation_id, c.id) FROM public.audit_tenant_events c
        WHERE c.recorded_at < CASE WHEN c.type IN (SELECT jsonb_array_elements_text(lim.access_types::jsonb)) THEN lim.access_cutoff ELSE lim.security_cutoff END
          AND NOT EXISTS (
            SELECT 1 FROM public.audit_tenant_events s
            WHERE s.org_id = c.org_id AND COALESCE(s.correlation_id, s.id) = COALESCE(c.correlation_id, c.id)
              AND s.recorded_at >= CASE WHEN s.type IN (SELECT jsonb_array_elements_text(lim.access_types::jsonb)) THEN lim.access_cutoff ELSE lim.security_cutoff END
          )
        GROUP BY c.org_id, COALESCE(c.correlation_id, c.id)
        ORDER BY MIN(c.recorded_at) LIMIT 100
    )
    RETURNING e.*;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION prune_instance_audit(p_access_types TEXT, p_access_cutoff TIMESTAMPTZ, p_security_cutoff TIMESTAMPTZ)
RETURNS SETOF audit_instance_events
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
DECLARE
    lim RECORD;
BEGIN
    SELECT * INTO lim FROM public.audit_prune_limits(p_access_types, p_access_cutoff, p_security_cutoff);
    RETURN QUERY
    DELETE FROM public.audit_instance_events e
    WHERE COALESCE(e.correlation_id, e.id) IN (
        SELECT COALESCE(c.correlation_id, c.id) FROM public.audit_instance_events c
        WHERE c.recorded_at < CASE WHEN c.type IN (SELECT jsonb_array_elements_text(lim.access_types::jsonb)) THEN lim.access_cutoff ELSE lim.security_cutoff END
          AND NOT EXISTS (
            SELECT 1 FROM public.audit_instance_events s
            WHERE COALESCE(s.correlation_id, s.id) = COALESCE(c.correlation_id, c.id)
              AND s.recorded_at >= CASE WHEN s.type IN (SELECT jsonb_array_elements_text(lim.access_types::jsonb)) THEN lim.access_cutoff ELSE lim.security_cutoff END
          )
        GROUP BY COALESCE(c.correlation_id, c.id)
        ORDER BY MIN(c.recorded_at) LIMIT 100
    )
    RETURNING e.*;
END;
$$;
-- +goose StatementEnd

-- PUBLIC may execute new functions by default. With EXECUTE a role could attach a
-- trigger function to its own temporary table and run a custom cast as the owner.
REVOKE EXECUTE ON FUNCTION assign_audit_tenant_commit_seq() FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION assign_audit_instance_commit_seq() FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION audit_prune_limits(TEXT, TIMESTAMPTZ, TIMESTAMPTZ) FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION prune_tenant_audit(TEXT, TIMESTAMPTZ, TIMESTAMPTZ) FROM PUBLIC;
REVOKE EXECUTE ON FUNCTION prune_instance_audit(TEXT, TIMESTAMPTZ, TIMESTAMPTZ) FROM PUBLIC;
