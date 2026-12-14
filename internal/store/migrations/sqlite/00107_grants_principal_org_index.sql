-- +goose Up
-- #1691: grant writes read one principal's rows in one org. The narrower
-- grants_principal stays: it is a prefix, but other reads plan on it.
CREATE INDEX grants_principal_org ON grants (principal_id, org_id);
-- The per-org grant cap counts by org_id on every grant write; without this it
-- scans every grant in the instance.
CREATE INDEX grants_org ON grants (org_id);
