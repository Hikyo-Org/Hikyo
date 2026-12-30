-- +goose Up
-- Incident items are ordered and paged on the first 28 characters of their id.
-- Unique, so that no two items of an incident share a page cursor (#2345).
CREATE UNIQUE INDEX incident_items_prefix ON incident_items (incident_id, (substr(id, 1, 28)) COLLATE "C");
-- A project's developer credentials are read on their own (#2180).
CREATE INDEX developer_credentials_project ON developer_credentials (org_id, project_id);
