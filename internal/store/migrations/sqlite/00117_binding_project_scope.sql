-- +goose Up
-- One live binding per external identity in each PROJECT, not in the whole
-- instance (machine-identities ADR, amendment "bindings are unique per
-- project"). The columns repeat the service account's project so the unique
-- index can cover it, and the composite foreign key keeps them equal to it. No
-- code moves an account to another project; the cascade only keeps the copy
-- right if a row is ever changed directly.
-- SQLite cannot add that key to an existing table, so the table is rebuilt.
-- Nothing references it.
--
-- No existing row can collide: the old index was stricter.
CREATE UNIQUE INDEX service_accounts_scope ON service_accounts (id, org_id, project_id);

CREATE TABLE machine_credentials_new (
    id TEXT PRIMARY KEY,
    service_account_id TEXT NOT NULL REFERENCES service_accounts (id),
    kind TEXT NOT NULL CHECK (kind IN ('hikyo-token', 'oidc-federation')),
    verifier BLOB UNIQUE,
    prefix_hint TEXT,
    lifetime TEXT NOT NULL CHECK (lifetime IN ('finite', 'indefinite')),
    expires_at TEXT,
    credential_epoch INTEGER NOT NULL,
    created_at TEXT NOT NULL,
    created_by TEXT NOT NULL,
    revoked_at TEXT,
    last_used_at TEXT,
    issuer_id TEXT REFERENCES federation_issuers (id),
    subject TEXT,
    audience TEXT,
    required_claims TEXT,
    reactivated_at TEXT,
    last_used_ip TEXT NOT NULL DEFAULT '',
    org_id TEXT NOT NULL,
    project_id TEXT NOT NULL,
    CHECK (
        (lifetime = 'finite' AND expires_at IS NOT NULL)
        OR (lifetime = 'indefinite' AND expires_at IS NULL)
    ),
    CHECK (
        kind <> 'hikyo-token'
        OR (
            verifier IS NOT NULL AND prefix_hint IS NOT NULL
            AND issuer_id IS NULL AND subject IS NULL AND audience IS NULL
            AND required_claims IS NULL AND reactivated_at IS NULL
        )
    ),
    CHECK (
        kind <> 'oidc-federation'
        OR (
            verifier IS NULL AND prefix_hint IS NULL
            AND issuer_id IS NOT NULL AND subject IS NOT NULL
            AND audience IS NOT NULL AND required_claims IS NOT NULL
        )
    ),
    CONSTRAINT machine_credentials_account_scope
        FOREIGN KEY (service_account_id, org_id, project_id)
        REFERENCES service_accounts (id, org_id, project_id) ON UPDATE CASCADE
);

-- A LEFT JOIN, so a row without its account fails the NOT NULL instead of
-- disappearing.
INSERT INTO machine_credentials_new (
    id, service_account_id, kind, verifier, prefix_hint, lifetime, expires_at,
    credential_epoch, created_at, created_by, revoked_at, last_used_at,
    issuer_id, subject, audience, required_claims, reactivated_at, last_used_ip,
    org_id, project_id
)
SELECT c.id, c.service_account_id, c.kind, c.verifier, c.prefix_hint, c.lifetime, c.expires_at,
       c.credential_epoch, c.created_at, c.created_by, c.revoked_at, c.last_used_at,
       c.issuer_id, c.subject, c.audience, c.required_claims, c.reactivated_at, c.last_used_ip,
       a.org_id, a.project_id
FROM machine_credentials c LEFT JOIN service_accounts a ON a.id = c.service_account_id;

DROP TABLE machine_credentials;

ALTER TABLE machine_credentials_new RENAME TO machine_credentials;

CREATE INDEX machine_credentials_account ON machine_credentials (service_account_id);

CREATE UNIQUE INDEX machine_credentials_binding
    ON machine_credentials (org_id, project_id, issuer_id, subject)
    WHERE revoked_at IS NULL;
