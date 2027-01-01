-- hikyo:reason Mint authenticated human delegation only after exact scope-bound reauthentication and tenant authorization in this transaction.
-- hikyo:authn-resolution
-- name: InsertDeveloperCredential :exec
INSERT INTO developer_credentials (id,principal_id,authority_principal_id,org_id,project_id,env_id,verifier,prefix_hint,parent_session_id,provider_id,oauth2_provider_id,saml_provider_id,auth_method,authority_generation,credential_epoch,created_at,expires_at,revoked_at,personal_consent) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19);

-- hikyo:reason Authentication resolves the presented verifier before any authorization proof can exist.
-- hikyo:authn-resolution
-- name: DeveloperCredentialByVerifier :one
SELECT id,principal_id,authority_principal_id,org_id,project_id,env_id,verifier,prefix_hint,parent_session_id,provider_id,oauth2_provider_id,saml_provider_id,auth_method,authority_generation,credential_epoch,created_at,expires_at,revoked_at,personal_consent FROM developer_credentials WHERE verifier = $1;

-- hikyo:reason Transaction-local lifecycle administration filters this metadata after self or project authorization; no bearer can be recovered.
-- hikyo:authn-resolution
-- name: ListDeveloperCredentials :many
SELECT id,principal_id,authority_principal_id,org_id,project_id,env_id,verifier,prefix_hint,parent_session_id,provider_id,oauth2_provider_id,saml_provider_id,auth_method,authority_generation,credential_epoch,created_at,expires_at,revoked_at,personal_consent FROM developer_credentials ORDER BY created_at,id;

-- A terminal invalidation of one person's delegations reads only that person's
-- rows (developer_credentials_authority), so its cost does not depend on the
-- table size and another person's row is never decoded.
-- hikyo:reason Terminal security invalidation reads one authority's delegation metadata atomically with its authorizing mutation; no bearer can be recovered.
-- hikyo:authn-resolution
-- name: ListDeveloperCredentialsByAuthority :many
SELECT id,principal_id,authority_principal_id,org_id,project_id,env_id,verifier,prefix_hint,parent_session_id,provider_id,oauth2_provider_id,saml_provider_id,auth_method,authority_generation,credential_epoch,created_at,expires_at,revoked_at,personal_consent FROM developer_credentials WHERE authority_principal_id = sqlc.arg(authority) ORDER BY created_at,id;

-- One project's delegations, revoked and expired included, so that another
-- project's row is never decoded (developer_credentials_project).
-- hikyo:reason Project administration and revocation read one project's delegation metadata after the operation authorized that project; no bearer can be recovered.
-- hikyo:authn-resolution
-- name: ListDeveloperCredentialsByProject :many
SELECT id,principal_id,authority_principal_id,org_id,project_id,env_id,verifier,prefix_hint,parent_session_id,provider_id,oauth2_provider_id,saml_provider_id,auth_method,authority_generation,credential_epoch,created_at,expires_at,revoked_at,personal_consent FROM developer_credentials WHERE org_id = sqlc.arg(org_id) AND project_id = sqlc.arg(project_id) ORDER BY created_at,id;

-- hikyo:reason Terminal security invalidation writes authentication state atomically with its authorizing mutation.
-- hikyo:authn-resolution
-- name: RevokeDeveloperCredential :exec
UPDATE developer_credentials SET revoked_at = $1 WHERE id = $2 AND revoked_at IS NULL;

-- hikyo:reason Environment read authorization precedes the non-locking lifetime ceiling affordance.
-- hikyo:authn-resolution
-- name: PeekDeveloperCredentialPolicy :one
SELECT max_lifetime_seconds FROM developer_credential_policy WHERE id=1;

-- hikyo:reason Mint and policy tightening serialize on this shared instance policy before changing delegation authority.
-- hikyo:authn-resolution
-- name: GetDeveloperCredentialPolicy :one
SELECT max_lifetime_seconds FROM developer_credential_policy WHERE id=1 FOR UPDATE;

-- hikyo:reason Instance-config authorization precedes the shared lifetime policy mutation in the same transaction.
-- hikyo:authn-resolution
-- name: SetDeveloperCredentialPolicy :exec
UPDATE developer_credential_policy SET max_lifetime_seconds = $1 WHERE id=1;

-- hikyo:reason Authorized instance policy lowering persists monotonic expiry reductions before commit.
-- hikyo:authn-resolution
-- name: ClampDeveloperCredentialExpiry :exec
UPDATE developer_credentials SET expires_at = sqlc.arg(ceiling) WHERE id = sqlc.arg(id) AND expires_at > sqlc.arg(ceiling);

-- Only untouched migration policy defaults may be replaced by a restore.
-- hikyo:reason restore target admission checks developer policy without exposing authentication verifiers
-- hikyo:authn-resolution
-- name: RestoreDeveloperPolicySeedOccupied :one
SELECT EXISTS (SELECT 1 FROM developer_credential_policy WHERE id <> 1 OR max_lifetime_seconds <> 28800);

-- Incident enumeration lists the live delegations minted inside one org, in id
-- order and bounded by the limit. A non-empty authority narrows it to one human.
-- hikyo:reason Incident enumeration reads delegation metadata of one org after the operation authorized credential-reset at that org, or at the instance for an instance-scope account incident; no bearer can be recovered and the page is bounded.
-- hikyo:authn-resolution
-- name: ListLiveDeveloperCredentialsInOrg :many
SELECT id,principal_id,authority_principal_id,org_id,project_id,env_id,verifier,prefix_hint,parent_session_id,provider_id,oauth2_provider_id,saml_provider_id,auth_method,authority_generation,credential_epoch,created_at,expires_at,revoked_at,personal_consent FROM developer_credentials
WHERE org_id = sqlc.arg(org_id) AND revoked_at IS NULL AND expires_at > sqlc.arg(now) AND credential_epoch = sqlc.arg(epoch) AND id > sqlc.arg(after_id)
  AND (sqlc.arg(authority)::text = '' OR authority_principal_id = sqlc.arg(authority))
ORDER BY id LIMIT sqlc.arg(row_limit);

-- The host listing of one person's live delegations: a grant change advances the
-- generation, which kills older ones without revoking them. Bounded by the limit.
-- hikyo:reason The host machine-access command reads one authority's live delegation metadata under break-glass host authority; no bearer can be recovered and the read is bounded.
-- hikyo:authn-resolution
-- name: ListLiveDeveloperCredentialsByAuthority :many
SELECT id,principal_id,authority_principal_id,org_id,project_id,env_id,verifier,prefix_hint,parent_session_id,provider_id,oauth2_provider_id,saml_provider_id,auth_method,authority_generation,credential_epoch,created_at,expires_at,revoked_at,personal_consent FROM developer_credentials
WHERE authority_principal_id = sqlc.arg(authority) AND authority_generation = sqlc.arg(generation) AND revoked_at IS NULL AND expires_at > sqlc.arg(now) AND credential_epoch = sqlc.arg(epoch)
ORDER BY created_at, id LIMIT sqlc.arg(row_limit);

-- Incident confirmation looks one delegation up by id inside its org, so its cost
-- does not depend on how many live delegations the org holds.
-- hikyo:reason Incident revoke confirmation reads one delegation of one org by id after the operation authorized credential-reset at that org, or at the instance for an instance-scope account incident, and manage-identities at the project for a delegation placed in one; no bearer can be recovered.
-- hikyo:authn-resolution
-- name: GetLiveDeveloperCredentialInOrg :one
SELECT id,principal_id,authority_principal_id,org_id,project_id,env_id,verifier,prefix_hint,parent_session_id,provider_id,oauth2_provider_id,saml_provider_id,auth_method,authority_generation,credential_epoch,created_at,expires_at,revoked_at,personal_consent FROM developer_credentials
WHERE org_id = sqlc.arg(org_id) AND id = sqlc.arg(id) AND revoked_at IS NULL AND expires_at > sqlc.arg(now) AND credential_epoch = sqlc.arg(epoch)
  AND (sqlc.arg(authority)::text = '' OR authority_principal_id = sqlc.arg(authority));

-- The incident revoke looks one delegation up by id at its exact placement, live
-- or not, so an item outside the incident is told apart from one already gone and
-- the cost does not depend on the table size.
-- hikyo:reason Incident revoke reads one delegation by id at its org, project and env placement after the operation authorized credential-reset at that org, or at the instance for an instance-scope account incident, and manage-identities at the project for a delegation placed in one; no bearer can be recovered.
-- hikyo:authn-resolution
-- name: GetDeveloperCredentialInScope :one
SELECT id,principal_id,authority_principal_id,org_id,project_id,env_id,verifier,prefix_hint,parent_session_id,provider_id,oauth2_provider_id,saml_provider_id,auth_method,authority_generation,credential_epoch,created_at,expires_at,revoked_at,personal_consent FROM developer_credentials
WHERE id = sqlc.arg(id) AND org_id = sqlc.arg(org_id) AND project_id = sqlc.arg(project_id) AND env_id = sqlc.arg(env_id)
  AND (sqlc.arg(authority)::text = '' OR authority_principal_id = sqlc.arg(authority));
