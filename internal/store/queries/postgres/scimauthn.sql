-- SCIM provisioning, authentication-resolution half (#73). See the sqlite
-- dialect for the reasoning behind each statement's placement on this surface.

-- hikyo:authn-resolution
-- name: InsertSCIMCredential :exec
INSERT INTO scim_credentials
    (id, org_id, binding_id, principal_id, verifier, credential_epoch, created_at, expires_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8);

-- hikyo:authn-resolution
-- name: GetSCIMCredentialByVerifier :one
SELECT id, org_id, binding_id, principal_id, verifier, credential_epoch, created_at,
       expires_at, revoked_at, last_used_at
FROM scim_credentials WHERE verifier = $1;

-- hikyo:authn-resolution
-- name: GetSCIMCredential :one
SELECT id, binding_id, principal_id, credential_epoch, created_at, expires_at,
       revoked_at, last_used_at
FROM scim_credentials WHERE org_id = $1 AND binding_id = $2 AND id = $3;

-- hikyo:authn-resolution
-- name: ListSCIMCredentials :many
SELECT id, binding_id, principal_id, credential_epoch, created_at, expires_at,
       revoked_at, last_used_at
FROM scim_credentials WHERE org_id = $1 AND binding_id = $2 ORDER BY created_at, id;

-- hikyo:authn-resolution
-- name: RevokeSCIMCredential :execrows
UPDATE scim_credentials SET revoked_at = $1
WHERE org_id = $2 AND binding_id = $3 AND id = $4 AND revoked_at IS NULL;

-- hikyo:authn-resolution
-- name: RevokeSCIMCredentialsForBinding :execrows
UPDATE scim_credentials SET revoked_at = $1
WHERE org_id = $2 AND binding_id = $3 AND revoked_at IS NULL;

-- hikyo:authn-resolution
-- name: TouchSCIMCredential :exec
UPDATE scim_credentials SET last_used_at = $1 WHERE id = $2;

-- hikyo:authn-resolution
-- name: DeleteSCIMCredentialsForBinding :exec
DELETE FROM scim_credentials WHERE org_id = $1 AND binding_id = $2;

-- hikyo:authn-resolution
-- name: ListGrantOriginsForPrincipal :many
SELECT g.id, g.capability, g.org_id, g.project_id, g.env_id, o.kind, o.subject
FROM grants AS g
INNER JOIN grant_origins AS o ON o.grant_id = g.id
WHERE g.principal_id = $1
ORDER BY g.id, o.kind, o.subject;

-- The group sync's read: which of these principals' grants in one org already
-- carry one of these scim origins. A sync skips exactly those, so it takes the
-- principal lock every grant writer takes: a reconciliation that dropped one of
-- them after this transaction began is then a conflict, and the sync runs again.
-- It locks EVERY principal, in id order, also those without such an origin (one
-- row, empty subject): the sync writes to those next, and two bindings that share
-- people would otherwise take the same locks in different orders. ANY(ARRAY(...))
-- keeps index lookups; IN (SELECT ...) reads the whole table for a small push.
-- hikyo:reason An authorized SCIM sync reads only its own binding's origin subjects, on its own members' grants, in the binding's own org, to decide which grants need no write.
-- hikyo:authn-resolution
-- name: ListSCIMOriginHolders :many
SELECT p.id AS principal_id, COALESCE(g.capability, '')::text AS capability, g.org_id, g.project_id, g.env_id,
  COALESCE(o.subject, '')::text AS subject
FROM principals AS p
LEFT JOIN (grants AS g INNER JOIN grant_origins AS o ON o.grant_id = g.id)
  ON g.principal_id = p.id AND g.org_id = sqlc.arg(org_id)
  AND o.kind = 'scim' AND o.subject = ANY(ARRAY(SELECT jsonb_array_elements_text(sqlc.arg(subjects)::text::jsonb)))
WHERE p.id = ANY(ARRAY(SELECT jsonb_array_elements_text(sqlc.arg(principal_ids)::text::jsonb)))
ORDER BY p.id
FOR UPDATE OF p;

-- Every lockout-retention origin in the instance, with the grant row it holds
-- (ADR section 2.4). The cure sweep is global rather than per-org because an
-- INSTANCE-scope manage-members grant cures every org at once, and a per-org
-- sweep would silently leave those retentions standing. Retention origins are
-- rare by construction -- one per grant the IdP withdrew from the last member
-- manager -- so the whole set is cheap to walk.
-- hikyo:authn-resolution
-- name: ListLockoutRetentionOrigins :many
SELECT g.id, g.principal_id, g.capability, g.org_id, g.project_id, g.env_id, o.subject
FROM grants AS g
INNER JOIN grant_origins AS o ON o.grant_id = g.id
WHERE o.kind = 'lockout-retention'
ORDER BY g.id, o.subject;

-- The cure sweep bounded to ONE org. An org-scope `manage-members` grant cures
-- that org and no other, so loading and locking every retention in the instance
-- to then discard all but one org's is both tenant-triggerable O(instance) work
-- and a cross-tenant timing signal. Only an INSTANCE-scope grant needs the
-- unbounded walk above.
-- hikyo:authn-resolution
-- name: ListLockoutRetentionOriginsInOrg :many
SELECT g.id, g.principal_id, g.capability, g.org_id, g.project_id, g.env_id, o.subject
FROM grants AS g
INNER JOIN grant_origins AS o ON o.grant_id = g.id
WHERE o.kind = 'lockout-retention' AND g.org_id = $1
ORDER BY g.id, o.subject;

-- Incident confirmation: one SCIM credential of one org by id, whatever its
-- binding, so the owner reads the credential it names and nothing else.
-- hikyo:reason Incident revoke confirmation reads one SCIM credential of one org by id behind the SCIM credential-revoke operation at that org; the org_id predicate comes from the proof, and no verifier or bearer is selected.
-- hikyo:authn-resolution
-- name: GetSCIMCredentialInOrg :one
SELECT id, binding_id, principal_id, credential_epoch, created_at, expires_at,
       revoked_at, last_used_at
FROM scim_credentials WHERE org_id = $1 AND id = $2;

-- Incident confirmation: whether a SCIM credential id exists anywhere in the instance, so
-- one absent from the item is confirmed only when it is gone.
-- hikyo:reason Incident revoke confirmation reads only whether one SCIM credential id exists in the instance behind the org credential-reset operation of the incident, or behind the instance operation when the placement org no longer resolves; an id found in any org keeps the item live (owner decision: gone means gone from the instance), and only a count is returned.
-- hikyo:authn-resolution
-- name: SCIMCredentialExistsInInstance :one
SELECT COUNT(*) FROM scim_credentials WHERE id = sqlc.arg(id);
