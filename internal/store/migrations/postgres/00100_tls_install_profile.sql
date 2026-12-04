-- +goose Up
-- TLS install default (#1127, post-quantum migration ADR DEC-05 amended). The
-- postgres twin of the sqlite migration. Every database that runs this keeps
-- 'compat'; only fresh initialization, which proves the instance is empty,
-- raises it to 'strict'.
ALTER TABLE instance_identity ADD COLUMN tls_default_profile TEXT NOT NULL DEFAULT 'compat' CHECK (tls_default_profile IN ('compat', 'strict'));
