-- +goose Up
-- One live binding per external identity in each PROJECT, not in the whole
-- instance (machine-identities ADR, amendment "bindings are unique per
-- project"). The columns repeat the service account's project so the unique
-- index can cover it, and the composite foreign key keeps them equal to it. No
-- code moves an account to another project; the cascade only keeps the copy
-- right if a row is ever changed directly.
--
-- No existing row can collide: the old index was stricter.
ALTER TABLE machine_credentials ADD COLUMN org_id TEXT;
ALTER TABLE machine_credentials ADD COLUMN project_id TEXT;

UPDATE machine_credentials AS c SET org_id = a.org_id, project_id = a.project_id
FROM service_accounts AS a WHERE a.id = c.service_account_id;

ALTER TABLE machine_credentials ALTER COLUMN org_id SET NOT NULL;
ALTER TABLE machine_credentials ALTER COLUMN project_id SET NOT NULL;

CREATE UNIQUE INDEX service_accounts_scope ON service_accounts (id, org_id, project_id);

ALTER TABLE machine_credentials
    ADD CONSTRAINT machine_credentials_account_scope
    FOREIGN KEY (service_account_id, org_id, project_id)
    REFERENCES service_accounts (id, org_id, project_id) ON UPDATE CASCADE;

DROP INDEX machine_credentials_binding;

CREATE UNIQUE INDEX machine_credentials_binding
    ON machine_credentials (org_id, project_id, issuer_id, subject)
    WHERE revoked_at IS NULL;
