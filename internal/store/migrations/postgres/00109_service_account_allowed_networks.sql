-- +goose Up
-- Allowed networks for service accounts (machine-identities ADR, amendment
-- "allowed networks"). Empty means any network. The refusal window columns
-- hold the current minute's refusals per credential until they are sealed.
ALTER TABLE service_accounts ADD COLUMN allowed_networks TEXT NOT NULL DEFAULT '';
ALTER TABLE machine_credentials ADD COLUMN last_used_ip TEXT NOT NULL DEFAULT '';
ALTER TABLE machine_credentials ADD COLUMN last_refused_ip TEXT NOT NULL DEFAULT '';
ALTER TABLE machine_credentials ADD COLUMN last_refused_at TIMESTAMPTZ;
ALTER TABLE machine_credentials ADD COLUMN refusal_window_start BIGINT NOT NULL DEFAULT 0;
ALTER TABLE machine_credentials ADD COLUMN refusal_window_events BIGINT NOT NULL DEFAULT 0;
ALTER TABLE machine_credentials ADD COLUMN refusal_window_total BIGINT NOT NULL DEFAULT 0;
ALTER TABLE machine_credentials ADD COLUMN refusal_window_addresses TEXT NOT NULL DEFAULT '';
CREATE INDEX machine_credentials_unsealed_refusals ON machine_credentials (refusal_window_start)
    WHERE refusal_window_total > refusal_window_events;
