-- +goose Up
-- Pairing protocol v2 (#1130, DEC-13 amended, docs/security/pqc/pairing-v2.md).
-- Pending v1 invitations can no longer be redeemed and are removed with their
-- exchanges; they lived at most one hour. Enrolled v1 connections are untouched.
-- Used codes are remembered by verifier so no code opens a second invitation.
-- hikyo:table remote_pairing_codes class=authn chain=-
DELETE FROM remote_pairing_exchanges;
DELETE FROM remote_pairing_invites;
CREATE TABLE remote_pairing_codes (
 code_verifier BYTEA PRIMARY KEY
);
ALTER TABLE remote_paired_connections ADD COLUMN protocol BIGINT NOT NULL DEFAULT 1 CHECK (protocol IN (1, 2));
ALTER TABLE remote_paired_connections ADD COLUMN pop_key_sealed BYTEA;
ALTER TABLE remote_paired_connections ADD CONSTRAINT remote_paired_connections_pop CHECK ((protocol = 2) = (pop_key_sealed IS NOT NULL));
