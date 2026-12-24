-- +goose Up
-- Allowed networks for service accounts (machine-identities ADR, amendment
-- "allowed networks"). Empty means any network.
ALTER TABLE service_accounts ADD COLUMN allowed_networks TEXT NOT NULL DEFAULT '';
ALTER TABLE machine_credentials ADD COLUMN last_used_ip TEXT NOT NULL DEFAULT '';
-- The last refusal and the current minute's refusals per credential. Its own
-- table, without foreign keys: a flood of refusals must never write a row that
-- revoking the credential or deleting the account writes, or it could block
-- both. The sweep removes rows whose credential is gone.
-- hikyo:table network_refusals class=authn chain=-
CREATE TABLE network_refusals (
    credential_id TEXT PRIMARY KEY,
    service_account_id TEXT NOT NULL,
    org_id TEXT NOT NULL,
    project_id TEXT NOT NULL,
    last_refused_ip TEXT NOT NULL,
    last_refused_at TIMESTAMPTZ NOT NULL,
    window_start BIGINT NOT NULL,
    window_events BIGINT NOT NULL,
    window_total BIGINT NOT NULL,
    window_addresses TEXT NOT NULL
);
CREATE INDEX network_refusals_account ON network_refusals (service_account_id, window_start);
CREATE INDEX network_refusals_unsealed ON network_refusals (window_start)
    WHERE window_total > window_events;
