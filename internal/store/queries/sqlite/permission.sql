-- Permission model, full (#55). The grant table and its origins live on the
-- enumerated resolution surface for the same reason the session lifecycle
-- does: authorize() reads grants to mint a proof, so a grant write cannot be
-- gated behind one. Every query here is annotated and pinned.
-- ASCII only: multibyte characters shift sqlite statement offsets.

-- hikyo:authn-resolution
-- name: ListGrantRowsForPrincipal :many
SELECT id, capability, org_id, project_id, env_id FROM grants
WHERE principal_id = ?;

-- The rows that can decide anything about one org: its own and the
-- instance-scope ones (#1691). Two arms so each seeks on the
-- (principal_id, org_id) index; a NULL org_id argument matches no second-arm row.
-- hikyo:reason Grant writers decide the grantor's authority over one org from one principal's instance-scope rows and its rows in that org; it is a subset of what ListGrantRowsForPrincipal already returns to the same writers and writes nothing.
-- hikyo:authn-resolution
-- name: ListGrantRowsForPrincipalInOrg :many
SELECT g.id, g.capability, g.org_id, g.project_id, g.env_id FROM grants g
WHERE g.principal_id = sqlc.arg(principal_id) AND g.org_id IS NULL
UNION ALL
SELECT g.id, g.capability, g.org_id, g.project_id, g.env_id FROM grants g
WHERE g.principal_id = sqlc.arg(principal_id) AND g.org_id = sqlc.arg(org_id);

-- hikyo:reason The cross-org footprint refusal reads one principal's rows for one capability, a subset of what ListGrantRowsForPrincipal already returns to the same writers; it writes nothing.
-- hikyo:authn-resolution
-- name: ListGrantRowsForPrincipalByCapability :many
SELECT g.id, g.capability, g.org_id, g.project_id, g.env_id FROM grants g
WHERE g.principal_id = sqlc.arg(principal_id) AND g.capability = sqlc.arg(capability);

-- The dedup read: one exact principal, capability and scope. The two org_id
-- arms mirror PostgreSQL, which cannot seek through IS NOT DISTINCT FROM.
-- hikyo:reason Grant creation deduplicates under the principal-row lock by reading the rows of one principal, capability and exact scope, a subset of what ListGrantRowsForPrincipal already returns to the same writers; the preview of an email invitation reads them without the lock for the signed-in person's own grants. It writes nothing.
-- hikyo:authn-resolution
-- name: FindGrantRows :many
SELECT g.id, g.capability, g.org_id, g.project_id, g.env_id FROM grants g
WHERE g.principal_id = sqlc.arg(principal_id) AND g.capability = sqlc.arg(capability)
  AND g.org_id IS NULL AND CAST(sqlc.narg(org_id) AS TEXT) IS NULL
  AND g.project_id IS sqlc.narg(project_id) AND g.env_id IS sqlc.narg(env_id)
UNION ALL
SELECT g.id, g.capability, g.org_id, g.project_id, g.env_id FROM grants g
WHERE g.principal_id = sqlc.arg(principal_id) AND g.capability = sqlc.arg(capability)
  AND g.org_id = CAST(sqlc.narg(org_id) AS TEXT)
  AND g.project_id IS sqlc.narg(project_id) AND g.env_id IS sqlc.narg(env_id);

-- A principal's footprint: every org that holds any row about it (grants, timed
-- access grants whether or not expired, member-access rules, its service
-- account, its developer credential, its SCIM provisioning). An instance-scope
-- grant yields a NULL org. Deliberately not gated on privacy state.
-- hikyo:reason Authorized grant and rule writers read only the distinct org ids in which the target principal already holds any row, to refuse a target outside the actor's administered orgs with the nonexistent-principal answer; it returns no tenant identifiers beyond those org ids and writes nothing. Network credential-reset classification reads the same set to count the target's orgs.
-- hikyo:authn-resolution
-- name: ListPrincipalFootprintOrgs :many
SELECT g.org_id FROM grants g WHERE g.principal_id = sqlc.arg(principal_id)
UNION
SELECT ag.org_id FROM access_grants ag WHERE ag.principal_id = sqlc.arg(principal_id)
UNION
SELECT r.org_id FROM rules r WHERE r.principal_id = sqlc.arg(principal_id)
UNION
SELECT sa.org_id FROM service_accounts sa WHERE sa.principal_id = sqlc.arg(principal_id)
UNION
SELECT dc.org_id FROM developer_credentials dc WHERE dc.principal_id = sqlc.arg(principal_id)
UNION
SELECT u.org_id FROM scim_users u JOIN accounts a ON a.id = u.account_id WHERE a.principal_id = sqlc.arg(principal_id);

-- hikyo:authn-resolution
-- name: InsertGrantOrigin :exec
INSERT INTO grant_origins (id, grant_id, kind, subject, created_at)
VALUES (?, ?, ?, ?, ?);

-- Releasing one origin. The grant row survives while another origin holds it;
-- only the last release deletes the row (permission-model ADR, scim amendment (a)).
-- hikyo:authn-resolution
-- name: DeleteGrantOrigin :execrows
DELETE FROM grant_origins WHERE grant_id = ? AND kind = ? AND subject = ?;

-- hikyo:authn-resolution
-- name: CountGrantOrigins :one
SELECT COUNT(*) FROM grant_origins WHERE grant_id = ?;

-- hikyo:authn-resolution
-- name: DeleteGrantRow :execrows
DELETE FROM grants WHERE id = ?;

-- Membership inspection, per capability line with its origin chips. The JOIN
-- means a grant with no origin cannot appear at all, which is the invariant
-- stated as a query.
-- hikyo:authn-resolution
-- name: ListGrantsWithOriginsForOrg :many
SELECT g.id, g.principal_id, g.capability, g.org_id, g.project_id, g.env_id,
       g.created_at, o.kind, o.subject
FROM grants AS g
INNER JOIN grant_origins AS o ON o.grant_id = g.id
WHERE g.org_id = ?
ORDER BY g.principal_id, g.capability, g.id, o.kind, o.subject;

-- The project-scoped membership surface. A project member manager authorizes
-- for ONE project, so the datastore must return one project's rows: filtering
-- the org's rows in Go afterwards makes the work scale with sibling-project
-- membership, which is a structural oracle, and materializes administrative
-- data from projects the caller was never authorized to see.
-- hikyo:authn-resolution
-- name: ListGrantsWithOriginsForProject :many
SELECT g.id, g.principal_id, g.capability, g.org_id, g.project_id, g.env_id,
       g.created_at, o.kind, o.subject
FROM grants AS g
INNER JOIN grant_origins AS o ON o.grant_id = g.id
WHERE g.org_id = ? AND g.project_id = ?
ORDER BY g.principal_id, g.capability, g.id, o.kind, o.subject;

-- hikyo:reason rule.resolve reads only the grant lines scoped AT one org (project_id IS NULL), filtered to the asked capability (the only line that can decide a principal's answer; See is read from the principal's own grants), so org-level holders reach the "Who can...?" population without reading sibling-project membership; instance grants and every project or env row stay out.
-- hikyo:authn-resolution
-- name: ListOrgLevelGrantsWithOriginsForCapability :many
SELECT g.id, g.principal_id, g.capability, g.org_id, g.project_id, g.env_id,
       g.created_at, o.kind, o.subject
FROM grants AS g
INNER JOIN grant_origins AS o ON o.grant_id = g.id
WHERE g.org_id = ? AND g.project_id IS NULL
  AND g.capability = ?
ORDER BY g.principal_id, g.capability, g.id, o.kind, o.subject;

-- hikyo:authn-resolution
-- name: ListGrantsWithOriginsAtInstance :many
SELECT g.id, g.principal_id, g.capability, g.org_id, g.project_id, g.env_id,
       g.created_at, o.kind, o.subject
FROM grants AS g
INNER JOIN grant_origins AS o ON o.grant_id = g.id
WHERE g.org_id IS NULL
ORDER BY g.principal_id, g.capability, g.id, o.kind, o.subject;

-- The lockout invariant's census. An org's manage-members holders are the
-- principals holding it AT that org or ABOVE it (instance scope inherits
-- downward), which is exactly what the grant evaluation would answer.
--
-- The project_id IS NULL conjunct is load-bearing: a project-scope
-- manage-members grant lives at org_id = ? too, and without it a project
-- member manager would count toward the org census. The permission-model ADR draws
-- the lockout line at org and instance scope, so a project-scope holder is
-- not one of the org's holders.
-- hikyo:authn-resolution
-- name: ListManageMembersHoldersForOrg :many
SELECT DISTINCT principal_id FROM grants
WHERE capability = 'manage-members'
  AND project_id IS NULL
  AND (org_id = ? OR org_id IS NULL)
AND EXISTS (SELECT 1 FROM principals WHERE principals.id = grants.principal_id AND principals.privacy_state = 'active' AND principals.containment_state = 'none')
ORDER BY principal_id;

-- hikyo:authn-resolution
-- name: ListManageMembersHoldersAtInstance :many
SELECT DISTINCT principal_id FROM grants
WHERE capability = 'manage-members' AND org_id IS NULL
AND EXISTS (SELECT 1 FROM principals WHERE principals.id = grants.principal_id AND principals.privacy_state = 'active' AND principals.containment_state = 'none')
ORDER BY principal_id;

-- The reveal guard reads the environment's own protection state and window.
-- It is a resolution read, not a store read: the reauthentication machinery
-- runs beside session resolution, before any operation proof exists.
-- hikyo:authn-resolution
-- name: EnvironmentReauthSettings :one
SELECT protected, reauth_window_seconds FROM environments WHERE id = ?;

-- The machine-reveal opt-in is read beside session resolution: the grant
-- writer's class check and the chokepoint's machine conjunct both need it
-- before (or while) an operation proof is minted.
-- hikyo:authn-resolution
-- name: ProjectMachineReveal :one
SELECT machine_reveal, machine_reveal_generation FROM projects WHERE id = ?;

-- The machine allowlists key on the principal's class; kind discriminates
-- human from machine. An unclassified machine principal fails closed in Go.
-- hikyo:authn-resolution
-- name: GetPrincipalClass :one
SELECT kind, class FROM principals WHERE id = ?;

-- The origins holding ONE grant row, for dedup (does this grantor already
-- hold it?) and for revocation (which origins may this surface release?).
-- hikyo:authn-resolution
-- name: ListGrantOriginsForGrant :many
SELECT kind, subject FROM grant_origins WHERE grant_id = ? ORDER BY kind, subject;

-- hikyo:authn-resolution
-- name: CountGrantsForOrg :one
SELECT COUNT(*) FROM grants WHERE org_id = ?;

-- Approval-mediated temporary access (#152). The time-bound grant rows are on
-- the resolution surface for the same reason `grants` is: authorize() reads
-- them. The writers take the principal-row lock like every grant writer.
-- hikyo:authn-resolution
-- name: InsertAccessGrant :exec
INSERT INTO access_grants (id, principal_id, capability, org_id, project_id, env_id, request_id, created_at, expires_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?);

-- Revocation and expiry release a request's rows together.
-- hikyo:authn-resolution
-- name: DeleteAccessGrantsForRequest :execrows
DELETE FROM access_grants WHERE request_id = ? AND principal_id = ?;

-- A principal's live temporary grants, for the membership surface.
-- hikyo:authn-resolution
-- name: ListLiveAccessGrantsForPrincipal :many
SELECT id, capability, org_id, project_id, env_id, request_id, created_at, expires_at
FROM access_grants
WHERE principal_id = ? AND expires_at > ?
ORDER BY expires_at, id;
