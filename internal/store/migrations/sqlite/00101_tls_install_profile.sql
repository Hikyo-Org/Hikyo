-- +goose Up
-- TLS install default (#1127, post-quantum migration ADR DEC-05 amended). The
-- sqlite twin of the postgres migration. Every database that runs this keeps
-- 'compat'; only fresh initialization, which proves the instance is empty,
-- raises it to 'strict'.
-- Not derived from fresh_install (00100): a datastore that an older release
-- migrated but never initialized is fresh there, yet is initialized outside the
-- fresh-genesis transaction and keeps compat.
ALTER TABLE instance_identity ADD COLUMN tls_default_profile TEXT NOT NULL DEFAULT 'compat' CHECK (tls_default_profile IN ('compat', 'strict'));
