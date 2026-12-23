-- +goose Up
-- One pending sign-up per canonical address AND signup scope, so a request
-- under one scope's policy cannot replace a pending row of another.
-- SQLite cannot drop a column constraint, so the table is rebuilt; nothing
-- references it.
CREATE TABLE registration_signups_new (
    id TEXT PRIMARY KEY,
    email TEXT NOT NULL,
    token_verifier BLOB NOT NULL UNIQUE,
    policy_id TEXT NOT NULL,
    signup_scope_org_id TEXT,
    credential_epoch INTEGER NOT NULL,
    created_at TEXT NOT NULL,
    expires_at TEXT NOT NULL
);
INSERT INTO registration_signups_new SELECT * FROM registration_signups;
DROP TABLE registration_signups;
ALTER TABLE registration_signups_new RENAME TO registration_signups;
CREATE INDEX registration_signups_expiry ON registration_signups (expires_at);
CREATE INDEX registration_signups_policy ON registration_signups (policy_id);
CREATE UNIQUE INDEX registration_signups_email_scope ON registration_signups (email, COALESCE(signup_scope_org_id, ''));
