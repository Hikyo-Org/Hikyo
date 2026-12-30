-- +goose Up
-- Incident items are ordered and paged on the first 28 characters of their id.
-- Unique, so that no two items of an incident share a page cursor (#2345).
CREATE UNIQUE INDEX incident_items_prefix ON incident_items (incident_id, (substr(id, 1, 28)) COLLATE "C");
-- A project's developer credentials are read on their own (#2180).
CREATE INDEX developer_credentials_project ON developer_credentials (org_id, project_id);
-- The valid certificate list reads newest first and stops at a page. With fewer
-- valid certificates than a page it would read the whole history (#2179).
CREATE INDEX pki_certificates_unended ON pki_certificates (org_id, project_id, environment_id, created_at)
WHERE state NOT IN ('revoked', 'failed', 'expired');
