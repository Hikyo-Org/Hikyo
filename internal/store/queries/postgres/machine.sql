-- Machine identities (#61). Structurally identical to the sqlite dialect;
-- see that file for the reasoning.

-- hikyo:authn-resolution
-- name: InsertServiceAccount :exec
INSERT INTO service_accounts (id, principal_id, org_id, project_id, name, kind, created_at, created_by)
VALUES (sqlc.arg(id), sqlc.arg(principal_id), sqlc.arg(org_id), sqlc.arg(project_id),
        sqlc.arg(name), sqlc.arg(kind), sqlc.arg(created_at), sqlc.arg(created_by));

-- hikyo:authn-resolution
-- name: GetServiceAccount :one
SELECT id, principal_id, org_id, project_id, name, kind, created_at, created_by
FROM service_accounts
WHERE org_id = sqlc.arg(org_id) AND project_id = sqlc.arg(project_id) AND id = sqlc.arg(id);

-- The authentication read; see the sqlite dialect for why it carries no
-- chain predicate.
-- hikyo:authn-resolution
-- name: GetServiceAccountByID :one
SELECT id, principal_id, org_id, project_id, name, kind, created_at, created_by
FROM service_accounts
WHERE id = sqlc.arg(id);

-- The OWNING project of a machine principal; see the sqlite dialect.
-- hikyo:authn-resolution
-- name: GetServiceAccountByPrincipal :one
SELECT id, principal_id, org_id, project_id, name, kind, created_at, created_by
FROM service_accounts
WHERE principal_id = sqlc.arg(principal_id);

-- hikyo:authn-resolution
-- name: ListServiceAccounts :many
SELECT id, principal_id, org_id, project_id, name, kind, created_at, created_by
FROM service_accounts
WHERE org_id = sqlc.arg(org_id) AND project_id = sqlc.arg(project_id)
ORDER BY name, id;

-- hikyo:authn-resolution
-- name: DeleteServiceAccount :execrows
DELETE FROM service_accounts
WHERE org_id = sqlc.arg(org_id) AND project_id = sqlc.arg(project_id) AND id = sqlc.arg(id);

-- The mint, writing both credential kinds; see the sqlite dialect.
-- hikyo:authn-resolution
-- name: InsertMachineCredential :exec
INSERT INTO machine_credentials (
    id, service_account_id, kind, verifier, prefix_hint, lifetime, expires_at,
    credential_epoch, created_at, created_by, revoked_at, last_used_at,
    issuer_id, subject, audience, required_claims, reactivated_at
) VALUES (sqlc.arg(id), sqlc.arg(service_account_id), sqlc.arg(kind), sqlc.arg(verifier),
          sqlc.arg(prefix_hint), sqlc.arg(lifetime), sqlc.arg(expires_at),
          sqlc.arg(credential_epoch), sqlc.arg(created_at), sqlc.arg(created_by), NULL, NULL,
          sqlc.arg(issuer_id), sqlc.arg(subject), sqlc.arg(audience),
          sqlc.arg(required_claims), NULL);

-- Authentication's single indexed read; see the sqlite dialect for why it
-- filters on nothing but the verifier.
-- hikyo:authn-resolution
-- name: MachineCredentialByVerifier :one
SELECT id, service_account_id, kind, verifier, prefix_hint, lifetime, expires_at,
       credential_epoch, created_at, created_by, revoked_at, last_used_at,
       issuer_id, subject, audience, required_claims, reactivated_at
FROM machine_credentials
WHERE verifier = sqlc.arg(verifier);

-- hikyo:authn-resolution
-- name: ListMachineCredentials :many
SELECT id, service_account_id, kind, prefix_hint, lifetime, expires_at,
       credential_epoch, created_at, created_by, revoked_at, last_used_at,
       issuer_id, subject, audience, required_claims, reactivated_at
FROM machine_credentials
WHERE service_account_id = sqlc.arg(service_account_id)
ORDER BY created_at, id;

-- hikyo:authn-resolution
-- name: CountLiveMachineCredentials :one
SELECT COUNT(*) FROM machine_credentials
WHERE service_account_id = sqlc.arg(service_account_id)
  AND revoked_at IS NULL
  AND credential_epoch = sqlc.arg(credential_epoch)
  AND (lifetime = 'indefinite' OR expires_at > sqlc.arg(now));

-- The project's live-credential census; see the sqlite dialect.
-- hikyo:authn-resolution
-- name: CountLiveMachineCredentialsInProject :many
SELECT service_account_id, COUNT(*) AS live FROM machine_credentials
WHERE service_account_id IN (
        SELECT id FROM service_accounts WHERE org_id = sqlc.arg(org_id) AND project_id = sqlc.arg(project_id)
    )
  AND revoked_at IS NULL
  AND credential_epoch = sqlc.arg(credential_epoch)
  AND (lifetime = 'indefinite' OR expires_at > sqlc.arg(now))
GROUP BY service_account_id;

-- hikyo:authn-resolution
-- name: RevokeMachineCredential :execrows
UPDATE machine_credentials SET revoked_at = sqlc.arg(revoked_at)
WHERE id = sqlc.arg(id) AND service_account_id = sqlc.arg(service_account_id) AND revoked_at IS NULL;

-- hikyo:authn-resolution
-- name: RevokeAllMachineCredentials :execrows
UPDATE machine_credentials SET revoked_at = sqlc.arg(revoked_at)
WHERE service_account_id = sqlc.arg(service_account_id) AND revoked_at IS NULL;

-- hikyo:authn-resolution
-- name: TouchMachineCredential :exec
UPDATE machine_credentials SET last_used_at = sqlc.arg(last_used_at) WHERE id = sqlc.arg(id);

-- hikyo:authn-resolution
-- name: ListCredentialsBeyondCeiling :many
SELECT id, service_account_id, expires_at FROM machine_credentials
WHERE revoked_at IS NULL AND lifetime = 'finite' AND expires_at > sqlc.arg(ceiling)
ORDER BY expires_at, id;

-- hikyo:authn-resolution
-- name: ListIndefiniteCredentials :many
SELECT id, service_account_id FROM machine_credentials
WHERE revoked_at IS NULL AND lifetime = 'indefinite'
ORDER BY id;

-- hikyo:authn-resolution
-- name: ClampCredentialExpiry :execrows
UPDATE machine_credentials SET expires_at = sqlc.arg(ceiling)
WHERE revoked_at IS NULL AND lifetime = 'finite' AND expires_at > sqlc.arg(ceiling);

-- The policy row lock; see the sqlite dialect.
-- hikyo:authn-resolution
-- name: LockCredentialPolicy :one
SELECT id FROM credential_policy WHERE id = 1 FOR UPDATE;

-- The indefinite withdrawal clamp; see the sqlite dialect.
-- hikyo:authn-resolution
-- name: ClampIndefiniteCredentials :execrows
UPDATE machine_credentials SET lifetime = 'finite', expires_at = sqlc.arg(ceiling)
WHERE revoked_at IS NULL AND lifetime = 'indefinite';

-- hikyo:authn-resolution
-- name: GetCredentialPolicy :one
SELECT max_finite_lifetime_seconds, allow_indefinite, max_live_credentials, updated_at, updated_by
FROM credential_policy WHERE id = 1;

-- hikyo:authn-resolution
-- name: SetCredentialPolicy :exec
UPDATE credential_policy
SET max_finite_lifetime_seconds = sqlc.arg(max_finite_lifetime_seconds),
    allow_indefinite = sqlc.arg(allow_indefinite),
    max_live_credentials = sqlc.arg(max_live_credentials),
    updated_at = sqlc.arg(updated_at), updated_by = sqlc.arg(updated_by)
WHERE id = 1;

-- hikyo:authn-resolution
-- name: DeleteGrantOriginsForPrincipal :execrows
DELETE FROM grant_origins
WHERE grant_id IN (SELECT id FROM grants WHERE principal_id = sqlc.arg(principal_id));

-- hikyo:authn-resolution
-- name: DeleteGrantsForPrincipal :execrows
DELETE FROM grants WHERE principal_id = sqlc.arg(principal_id);

-- hikyo:authn-resolution
-- name: DeletePrincipal :execrows
DELETE FROM principals WHERE id = sqlc.arg(id);

-- hikyo:authn-resolution
-- name: DeleteMachineCredentials :execrows
DELETE FROM machine_credentials WHERE service_account_id = sqlc.arg(service_account_id);

-- The universe the mint and widen reachability computations range over; see
-- the sqlite dialect.
-- hikyo:authn-resolution
-- name: ListEnvironmentIDsInProject :many
SELECT id FROM environments
WHERE org_id = sqlc.arg(org_id) AND project_id = sqlc.arg(project_id)
ORDER BY id;

-- Born reconciled to the current restore epoch, for the reason
-- InsertPrincipal states (#76).
-- hikyo:authn-resolution
-- name: InsertMachinePrincipal :exec
INSERT INTO principals (id, kind, class, session_generation, created_at, reconciled_epoch)
VALUES (sqlc.arg(id), 'machine', sqlc.arg(class), 1, sqlc.arg(created_at),
        (SELECT restore_epoch FROM auth_instance_state WHERE auth_instance_state.id = 1));

-- Issuance history retains the principal even after the certificate expires.
-- hikyo:authn-resolution
-- name: CountServiceAccountPKICertificates :one
SELECT COUNT(*) FROM pki_certificates AS c
WHERE c.principal_id = sqlc.arg(principal_id)
  AND EXISTS (SELECT 1 FROM service_accounts AS sa
    WHERE sa.org_id = sqlc.arg(org_id) AND sa.project_id = sqlc.arg(project_id)
      AND sa.principal_id = sqlc.arg(principal_id));

-- Incident enumeration of the created-by relation: the service accounts one
-- principal created, in id order and bounded by the limit, narrowed to one org
-- when the incident is org-bounded.
-- hikyo:reason Incident enumeration reads the service accounts one principal created after the operation authorized credential-reset at the incident scope; it returns metadata only, no credential, and the page is bounded.
-- hikyo:authn-resolution
-- name: ListServiceAccountsCreatedBy :many
SELECT id, principal_id, org_id, project_id, name, kind, created_at, created_by
FROM service_accounts
WHERE created_by = sqlc.arg(created_by) AND (sqlc.arg(org_id)::text = '' OR org_id = sqlc.arg(org_id)) AND id > sqlc.arg(after_id)
ORDER BY id LIMIT sqlc.arg(row_limit);

-- One credential of one project by id, so the incident path's cost does not grow
-- with the project's service accounts.
-- hikyo:reason Incident revoke confirmation reads one credential of one project by id behind the org credential-reset operation of the incident; no bearer can be recovered.
-- hikyo:authn-resolution
-- name: GetMachineCredentialInProject :one
SELECT mc.id, mc.service_account_id, mc.kind, mc.prefix_hint, mc.lifetime, mc.expires_at,
       mc.credential_epoch, mc.created_at, mc.created_by, mc.revoked_at, mc.last_used_at,
       mc.issuer_id, mc.subject, mc.audience, mc.required_claims, mc.reactivated_at
FROM machine_credentials mc
JOIN service_accounts sa ON sa.id = mc.service_account_id
WHERE sa.org_id = sqlc.arg(org_id) AND sa.project_id = sqlc.arg(project_id) AND mc.id = sqlc.arg(id);

-- Whether a credential id exists anywhere in the instance, so incident
-- confirmation tells one deleted apart from one held by any other service account.
-- hikyo:reason Incident revoke confirmation reads only whether one credential id exists in the instance behind the org credential-reset operation of the incident, or behind the instance operation when the placement org no longer resolves; an id found in any org keeps the item live (owner decision: gone means gone from the instance), and only a count is returned.
-- hikyo:authn-resolution
-- name: MachineCredentialExistsInInstance :one
SELECT COUNT(*) FROM machine_credentials WHERE id = sqlc.arg(id);
