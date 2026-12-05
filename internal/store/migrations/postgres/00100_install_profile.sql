-- +goose Up
-- Install state for new-install defaults (post-quantum-migration ADR DEC-05
-- amended and DEC-25, #1128). The postgres twin of the sqlite migration: a
-- database with no root key wrapper when this runs has never been initialized.
-- The stamp records when the install first ran these rules; deadlines are
-- fixed dates, not counted from it.
-- Not the same marker as tls_default_profile (00101): this records that no root
-- key wrapper existed when this migration ran, however the instance is
-- initialized afterwards.
ALTER TABLE instance_identity ADD COLUMN fresh_install BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE instance_identity ADD COLUMN install_profile_at TIMESTAMPTZ;
UPDATE instance_identity SET
    fresh_install = NOT EXISTS (SELECT 1 FROM master_keys),
    install_profile_at = now()
WHERE id = 1;
