-- +goose Up
-- Row-level security on the seven most sensitive tables, a second layer behind
-- the application's own org filter (tenant-isolation ADR). It binds only a server
-- login that does not own the tables, as with HIKYO_DB_RUNTIME. FORCE stays off: the
-- owner, and the functions that run as the owner, are exempt.
--
-- hikyo.org names the visible org until the transaction ends, and without it no row
-- is visible. hikyo.mode 'bypass' shows every row, for the pinned queries only.
-- CASE, unlike OR, keeps org_id an index condition: with OR a page read the whole trail.

ALTER TABLE audit_tenant_events ENABLE ROW LEVEL SECURITY;
CREATE POLICY hikyo_org ON audit_tenant_events USING (
    CASE WHEN current_setting('hikyo.mode', true) = 'bypass' THEN true
    ELSE org_id = NULLIF(current_setting('hikyo.org', true), '') END);

ALTER TABLE keys ENABLE ROW LEVEL SECURITY;
CREATE POLICY hikyo_org ON keys USING (
    CASE WHEN current_setting('hikyo.mode', true) = 'bypass' THEN true
    ELSE org_id = NULLIF(current_setting('hikyo.org', true), '') END);

ALTER TABLE pending_changes ENABLE ROW LEVEL SECURITY;
CREATE POLICY hikyo_org ON pending_changes USING (
    CASE WHEN current_setting('hikyo.mode', true) = 'bypass' THEN true
    ELSE org_id = NULLIF(current_setting('hikyo.org', true), '') END);

ALTER TABLE personal_values ENABLE ROW LEVEL SECURITY;
CREATE POLICY hikyo_org ON personal_values USING (
    CASE WHEN current_setting('hikyo.mode', true) = 'bypass' THEN true
    ELSE org_id = NULLIF(current_setting('hikyo.org', true), '') END);

ALTER TABLE snapshot_entries ENABLE ROW LEVEL SECURITY;
CREATE POLICY hikyo_org ON snapshot_entries USING (
    CASE WHEN current_setting('hikyo.mode', true) = 'bypass' THEN true
    ELSE org_id = NULLIF(current_setting('hikyo.org', true), '') END);

ALTER TABLE snapshots ENABLE ROW LEVEL SECURITY;
CREATE POLICY hikyo_org ON snapshots USING (
    CASE WHEN current_setting('hikyo.mode', true) = 'bypass' THEN true
    ELSE org_id = NULLIF(current_setting('hikyo.org', true), '') END);

ALTER TABLE value_entries ENABLE ROW LEVEL SECURITY;
CREATE POLICY hikyo_org ON value_entries USING (
    CASE WHEN current_setting('hikyo.mode', true) = 'bypass' THEN true
    ELSE org_id = NULLIF(current_setting('hikyo.org', true), '') END);
