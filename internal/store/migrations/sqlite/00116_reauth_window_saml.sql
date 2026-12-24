-- +goose Up
-- SAML reauthentication records a 'saml' window, which the 00006 CHECK refused.
-- SQLite cannot alter a CHECK, so the table is rebuilt; nothing references it.
CREATE TABLE reauth_windows_new (
    id TEXT PRIMARY KEY,
    session_id TEXT NOT NULL REFERENCES sessions (id) ON DELETE CASCADE,
    environment_id TEXT NOT NULL,
    ceremony_id TEXT NOT NULL,
    factor_class TEXT NOT NULL CHECK (factor_class IN ('webauthn', 'totp', 'oidc', 'saml')),
    single_decision INTEGER NOT NULL,
    authenticated_at TEXT NOT NULL,
    window_expires_at TEXT NOT NULL,
    hard_expires_at TEXT NOT NULL,
    credential_epoch INTEGER NOT NULL,
    consumed_at TEXT,
    created_at TEXT NOT NULL,
    bound_operation TEXT NOT NULL DEFAULT '',
    bound_key_set TEXT NOT NULL DEFAULT '',
    bound_purpose TEXT NOT NULL DEFAULT '',
    bound_environment_set TEXT NOT NULL DEFAULT '',
    UNIQUE (session_id, environment_id)
);
INSERT INTO reauth_windows_new SELECT * FROM reauth_windows;
DROP TABLE reauth_windows;
ALTER TABLE reauth_windows_new RENAME TO reauth_windows;
