-- +goose Up
-- TLS install default (#1127, post-quantum migration ADR DEC-05 amended). The
-- sqlite twin of the postgres migration. Every database that runs this keeps
-- 'compat'; only fresh initialization, which proves the instance is empty,
-- raises it to 'strict'. tls_policy_since anchors the 180-day deadline after
-- which diagnostics report a compat listener as degraded.
ALTER TABLE instance_identity ADD COLUMN tls_default_profile TEXT NOT NULL DEFAULT 'compat' CHECK (tls_default_profile IN ('compat', 'strict'));
ALTER TABLE instance_identity ADD COLUMN tls_policy_since TEXT NOT NULL DEFAULT '';
UPDATE instance_identity SET tls_policy_since = strftime('%Y-%m-%dT%H:%M:%SZ', 'now');
