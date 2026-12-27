-- +goose Up
-- What a remote's stored credential is, so that listing can say it without
-- unsealing anything. Information only: no access or trust decision reads it.
-- Existing entries stay 'unknown' until a fetch, which unseals the credential
-- anyway, fills them in. The set is defined in Go, so a later pairing protocol
-- needs no migration.
ALTER TABLE remotes ADD COLUMN connection_kind TEXT NOT NULL DEFAULT 'unknown';
