-- +goose Up
-- Install state for new-install defaults (post-quantum-migration ADR DEC-05
-- amended and DEC-25, #1128). New installs refuse deprecated profiles that
-- existing installs keep with a deadline, so the difference is recorded once,
-- here: a database that holds no root key wrapper when this migration runs has
-- never been initialized. Migrations run before first initialization, so every
-- new install is fresh and every upgraded install is not. The stamp records
-- when this install first ran a release with these rules; deadlines are fixed
-- dates, not counted from it. Both columns are written only by this migration and travel
-- with backup and restore, because a restored instance is the instance.
-- Not the same marker as tls_default_profile (00101): this records that no root
-- key wrapper existed when this migration ran, however the instance is
-- initialized afterwards.
ALTER TABLE instance_identity ADD COLUMN fresh_install INTEGER NOT NULL DEFAULT 0 CHECK (fresh_install IN (0, 1));
ALTER TABLE instance_identity ADD COLUMN install_profile_at TEXT;
UPDATE instance_identity SET
    fresh_install = CASE WHEN EXISTS (SELECT 1 FROM master_keys) THEN 0 ELSE 1 END,
    install_profile_at = strftime('%Y-%m-%dT%H:%M:%f000Z', 'now')
WHERE id = 1;
